package transfers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Split plans: transfers made automatically once a payment is captured. A payment created with a plan
// (directly, or through a checkout session, payment link, payment page or subscription that has one) keeps it in
// payment_transfer_plans; the minute job carries it out after the capture, with the same rules as
// POST /v1/payments/{id}/transfers, marking the plan done in the transaction that stores the transfers, so
// it is carried out once.

// EvPlanFailed: a payment's plan could not be carried out.
const EvPlanFailed = "transfer_plan.failed"

const (
	maxPlanItems  = 10
	maxHoldDays   = 365
	planEvery     = 5 * time.Minute     // a plan whose payment is not captured yet is looked at again
	planGiveUp    = 30 * 24 * time.Hour // and skipped when it never is
	planActorType = audit.ActorSystem
	planActorID   = "transfer_plan"
)

var _ payments.Plans = (*Service)(nil)

// bps is a percentage in hundredths of a percent; ok when it has at most two decimals.
func bps(percent float64) (int64, bool) {
	v := percent * 100
	r := math.Round(v)
	return int64(r), math.Abs(v-r) < 1e-6 && r > 0 && r <= 10000
}

// shareOf is bps hundredths of a percent of amount, rounded down; amount * bps would overflow for the
// largest amounts (10^15 minor units).
func shareOf(amount, bps int64) int64 {
	return amount/10000*bps + amount%10000*bps/10000
}

// CheckPlan implements payments.Plans.
func (s *Service) CheckPlan(ctx context.Context, sc db.Scope, items []payments.PlanItem, c payments.PlanCheck) (string, error) {
	if len(items) == 0 || len(items) > maxPlanItems {
		return "", apierr.Invalid("transfers", "transfers holds 1 to %d transfers", maxPlanItems)
	}
	var fixed, share int64
	connID := ""
	for i, it := range items {
		param := fmt.Sprintf("transfers[%d]", i)
		if !ids.Valid(it.RecipientID, ids.TransferRecipient) {
			return "", apierr.Invalid(param+".recipient_id", "recipient_id must be a trcp_ id")
		}
		var rc *recipient
		err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
			rc, err = scanRecipient(tx.QueryRow(ctx, `SELECT `+recipientCols+` FROM transfer_recipients WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				it.RecipientID, sc.TenantID, sc.Environment))
			return err
		})
		if errors.Is(err, db.ErrNotFound) {
			return "", apierr.Param("resource_missing", param+".recipient_id", "no such recipient: '%s'", it.RecipientID)
		}
		if err != nil {
			return "", err
		}
		if connID == "" {
			connID = rc.ConnectionID
		} else if rc.ConnectionID != connID {
			return "", apierr.Invalid(param+".recipient_id", "the recipients of a payment belong to one connection, where it is captured")
		}
		if c.Lenient {
			continue // a customer's payment: only where it must be captured
		}
		if rc.Status != "active" {
			return "", apierr.Invalid(param+".recipient_id", "the recipient is disabled")
		}
		switch {
		case it.Amount > 0 && it.Percent == 0:
			if c.PercentOnly {
				return "", apierr.Invalid(param+".amount", "the amount of these payments varies: give a percent")
			}
			if c.Amount > 0 && it.Amount > c.Amount-fixed { // also keeps the sum from overflowing
				return "", apierr.Invalid("transfers", "the transfers add up to more than the payment")
			}
			fixed += it.Amount
		case it.Amount == 0 && it.Percent != 0:
			b, ok := bps(it.Percent)
			if !ok {
				return "", apierr.Invalid(param+".percent", "percent is above 0, at most 100, with at most two decimals")
			}
			share += b
		default:
			return "", apierr.Invalid(param, "give either amount or percent")
		}
		if it.HoldDays < 0 || it.HoldDays > maxHoldDays || it.HoldDays > 0 && !it.OnHold {
			return "", apierr.Invalid(param+".hold_days", "hold_days is 0 to %d, with on_hold", maxHoldDays)
		}
		if err := cleanText(param+".description", it.Description, 255, false); err != nil {
			return "", err
		}
	}
	if c.Lenient {
		return connID, nil
	}
	conn, err := s.Registry.Get(ctx, sc, connID)
	if err != nil {
		return "", apierr.Invalid("transfers", "the recipients' connection is gone")
	}
	if conn.Status != "active" {
		// Payments are captured there: customers would find no way to pay.
		return "", apierr.Invalid("transfers", "the recipients' connection is %s", conn.Status)
	}
	_, caps, err := s.transferrer(ctx, conn)
	if err != nil {
		return "", apierr.Invalid("transfers", "the recipients' connection does not make transfers")
	}
	if c.Currency != "" && !containsFold(caps.Currencies, c.Currency) {
		return "", apierr.Invalid("transfers", "the recipients' connection makes transfers only in %v", caps.Currencies)
	}
	if c.Mandate && !caps.MandateDebits {
		return "", apierr.Invalid("transfers", "the recipients' connection does not transfer mandate debits")
	}
	if caps.MaxPerRequest > 0 && len(items) > caps.MaxPerRequest {
		return "", apierr.Invalid("transfers", "the recipients' connection takes at most %d transfers at once", caps.MaxPerRequest)
	}
	for i, it := range items {
		if it.OnHold && !caps.Hold {
			return "", apierr.Invalid(fmt.Sprintf("transfers[%d].on_hold", i), "the connection's provider does not hold transfers")
		}
	}
	if share > 10000 {
		return "", apierr.Invalid("transfers", "the percents add up to more than 100")
	}
	if c.Amount > 0 && fixed+shareOf(c.Amount, share) > c.Amount {
		return "", apierr.Invalid("transfers", "the transfers add up to more than the payment")
	}
	return connID, nil
}

func containsFold(list []string, v string) bool {
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

// SavePlan implements payments.Plans.
func (s *Service) SavePlan(ctx context.Context, tx db.Tx, sc db.Scope, paymentID string, items []payments.PlanItem) error {
	_, err := tx.Exec(ctx, `INSERT INTO payment_transfer_plans (payment_id, tenant_id, environment, items, check_at) VALUES ($1,$2,$3,$4,$5)`,
		paymentID, sc.TenantID, sc.Environment, items, s.now().Add(time.Minute))
	return err
}

// ReopenPlan implements payments.Plans: only a skipped plan, which made no transfers.
func (s *Service) ReopenPlan(ctx context.Context, tx db.Tx, sc db.Scope, paymentID string) error {
	_, err := tx.Exec(ctx, `UPDATE payment_transfer_plans SET status = 'pending', failure_message = NULL, check_at = $4, version = version + 1
		WHERE payment_id = $1 AND tenant_id = $2 AND environment = $3 AND status = 'skipped'`, paymentID, sc.TenantID, sc.Environment, s.now())
	return err
}

// Plan is GET /v1/payments/{id}/transfer_plan.
type Plan struct {
	Object         string              `json:"object"`
	PaymentID      string              `json:"payment_id"`
	Status         string              `json:"status"`
	Transfers      []payments.PlanItem `json:"transfers"`
	TransferIDs    []string            `json:"transfer_ids"`
	FailureMessage string              `json:"failure_message,omitempty"`
	Livemode       bool                `json:"livemode"`
	CreatedAt      stamp.Time          `json:"created_at"`
	UpdatedAt      stamp.Time          `json:"updated_at"`
}

type planRow struct {
	Plan
	tenantID, environment string
	version               int
}

const planCols = `payment_id, tenant_id, environment, items, status, coalesce(failure_message,''), coalesce(transfer_ids, '{}'), version, created_at, updated_at`

func scanPlan(row pgx.Row) (*planRow, error) {
	var p planRow
	var items []byte
	var created, updated time.Time
	err := row.Scan(&p.PaymentID, &p.tenantID, &p.environment, &items, &p.Status, &p.FailureMessage, &p.TransferIDs, &p.version, &created, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(items, &p.Transfers); err != nil {
		return nil, err
	}
	p.Object, p.Livemode, p.CreatedAt, p.UpdatedAt = "transfer_plan", p.environment == "live", stamp.At(created), stamp.At(updated)
	return &p, nil
}

func (s *Service) handleGetPlan(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Payment)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var p *planRow
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		p, err = scanPlan(tx.QueryRow(ctx, `SELECT `+planCols+` FROM payment_transfer_plans WHERE payment_id = $1 AND tenant_id = $2 AND environment = $3`,
			id, sc.TenantID, sc.Environment))
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return apierr.Missing("transfer_plan", id)
	}
	if err != nil {
		return err
	}
	httpx.OK(w, p.Plan)
	return nil
}

// checkPlans carries out the plans that are due, within the job's time budget.
func (s *Service) checkPlans(ctx context.Context, deadline time.Time) error {
	for time.Now().Before(deadline) {
		var due []*planRow
		err := s.DB.System(ctx, func(tx db.Tx) error {
			rows, err := tx.Query(ctx, `UPDATE payment_transfer_plans SET check_at = $2 WHERE payment_id IN (SELECT payment_id FROM payment_transfer_plans
				WHERE status = 'pending' AND check_at <= $1 ORDER BY check_at LIMIT $3 FOR UPDATE SKIP LOCKED) RETURNING `+planCols,
				s.now(), s.now().Add(checkLease), checkBatch)
			if err != nil {
				return err
			}
			due, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*planRow, error) { return scanPlan(row) })
			return err
		})
		if err != nil {
			return err
		}
		for _, p := range due {
			if err := s.carryOut(ctx, p); err != nil {
				s.log().Warn("transfer plan not carried out yet", "payment_id", p.PaymentID, "error", err)
			}
		}
		if len(due) < checkBatch {
			return nil
		}
	}
	return nil
}

// carryOut makes the plan's transfers once its payment is captured.
func (s *Service) carryOut(ctx context.Context, p *planRow) error {
	sc := db.Scope{TenantID: p.tenantID, Environment: p.environment}
	var status string
	var captured int64
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT status, amount_captured FROM payments WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			p.PaymentID, sc.TenantID, sc.Environment).Scan(&status, &captured)
	})
	if err != nil {
		return err
	}
	switch status {
	case "succeeded":
	case "failed", "cancelled", "expired":
		return s.endPlan(ctx, sc, p, "skipped", "the payment was not captured")
	default:
		if s.now().Sub(p.CreatedAt.Time) >= planGiveUp {
			return s.endPlan(ctx, sc, p, "skipped", "the payment was not captured within 30 days")
		}
		return s.reschedule(ctx, sc, p.PaymentID, planEvery)
	}
	now := s.now()
	inputs := make([]TransferInput, 0, len(p.Transfers))
	var total int64
	for _, it := range p.Transfers {
		amount := it.Amount
		if it.Percent != 0 {
			b, _ := bps(it.Percent)
			amount = shareOf(captured, b)
		}
		if amount <= 0 {
			continue // a share too small to transfer
		}
		total += amount
		in := TransferInput{RecipientID: it.RecipientID, Amount: amount, OnHold: it.OnHold, Description: it.Description,
			Metadata: map[string]string{"transfer_plan": p.PaymentID}}
		if it.OnHold && it.HoldDays > 0 {
			u := now.Add(time.Duration(it.HoldDays) * 24 * time.Hour)
			in.HoldUntil = &u
		}
		inputs = append(inputs, in)
	}
	if len(inputs) == 0 {
		return s.endPlan(ctx, sc, p, "done", "")
	}
	if total > captured {
		return s.endPlan(ctx, sc, p, "failed", "the plan's transfers add up to more than was captured")
	}
	actor := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: planActorType, ActorID: planActorID}
	rows, conn, pay, err := s.makeTransfers(ctx, sc, p.PaymentID, inputs, actor, func(ctx context.Context, tx db.Tx, rows []*transfer) error {
		ids := make([]string, len(rows))
		for i, t := range rows {
			ids[i] = t.ID
		}
		// Once: only a pending plan becomes done, in the transaction that stores its transfers.
		tag, err := tx.Exec(ctx, `UPDATE payment_transfer_plans SET status = 'done', transfer_ids = $3, check_at = NULL, version = version + 1
			WHERE payment_id = $1 AND tenant_id = $2 AND status = 'pending'`, p.PaymentID, sc.TenantID, ids)
		if err == nil && tag.RowsAffected() == 0 {
			err = errPlanTaken
		}
		return err
	})
	if errors.Is(err, errPlanTaken) {
		return nil
	}
	if te := (tooEarly{}); errors.As(err, &te) {
		// The provider takes the transfers a little after the capture: wait for it.
		return s.reschedule(ctx, sc, p.PaymentID, te.until.Sub(s.now())+5*time.Second)
	}
	if ae, ok := apierr.As(err); ok && ae.Status() < 500 {
		return s.endPlan(ctx, sc, p, "failed", ae.Message)
	}
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := s.send(call, conn, pay, rows, false); err != nil {
		s.log().Warn("planned transfers not confirmed by the provider yet", "payment_id", p.PaymentID, "error", err)
	}
	return nil
}

var errPlanTaken = errors.New("transfers: the plan was carried out already")

func (s *Service) reschedule(ctx context.Context, sc db.Scope, paymentID string, d time.Duration) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE payment_transfer_plans SET check_at = $3 WHERE payment_id = $1 AND tenant_id = $2 AND status = 'pending'`,
			paymentID, sc.TenantID, s.now().Add(d))
		return err
	})
}

// endPlan ends a pending plan; a failed one sends transfer_plan.failed.
func (s *Service) endPlan(ctx context.Context, sc db.Scope, p *planRow, status, msg string) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if status == "skipped" {
			// The payment may be succeeding right now (a late success, a capture): its transaction holds the
			// payment row and reopens only a plan already skipped, so look again once it is done.
			var st string
			if err := tx.QueryRow(ctx, `SELECT status FROM payments WHERE id = $1 AND tenant_id = $2 FOR SHARE`, p.PaymentID, sc.TenantID).
				Scan(&st); err != nil {
				return err
			}
			if st == "succeeded" {
				return nil // the next run carries the plan out
			}
		}
		fresh, err := scanPlan(tx.QueryRow(ctx, `UPDATE payment_transfer_plans SET status = $3, failure_message = NULLIF($4,''), check_at = NULL,
			version = version + 1 WHERE payment_id = $1 AND tenant_id = $2 AND status = 'pending' RETURNING `+planCols, p.PaymentID, sc.TenantID, status, msg))
		if errors.Is(err, db.ErrNotFound) {
			return nil
		}
		if err != nil || status != "failed" {
			return err
		}
		_, err = outbox.Emit(ctx, tx, sc, outbox.Event{Type: EvPlanFailed, ObjectType: "transfer_plan", ObjectID: fresh.PaymentID,
			Sequence: int64(fresh.version), Object: fresh.Plan})
		return err
	})
}
