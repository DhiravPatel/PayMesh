package transfers

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Refunds that take transfers back. A refund created with reverse_transfers keeps a row in
// refund_transfer_reversals; once the refund has succeeded (never before: a refund that fails takes nothing
// from the sellers) the job reverses each transfer of the payment in proportion to the refund, all that is
// left of it when the payment is refunded in full. The reversals are stored in the transaction that moves
// the row from pending to reversing, so they are made once, and then go through the usual reversal path.
// The row ends done when every reversal succeeded, failed (with refund_transfer_reversal.failed) when one
// could not be made, or skipped when the refund did not succeed.

// EvRefundReversalFailed: some transfers of a refunded payment could not be taken back.
const EvRefundReversalFailed = "refund_transfer_reversal.failed"

const (
	refundReversalEvery  = 5 * time.Minute     // a refund still in progress is looked at again
	refundReversalGiveUp = 30 * 24 * time.Hour // and the reversal fails if it never ends
	refundReversalActor  = "refund_transfer_reversal"
)

// RefundReversal is GET /v1/refunds/{id}/transfer_reversal.
type RefundReversal struct {
	Object         string     `json:"object"` // refund_transfer_reversal
	RefundID       string     `json:"refund_id"`
	PaymentID      string     `json:"payment_id"`
	Status         string     `json:"status"` // pending, reversing, done, failed or skipped
	ReversalIDs    []string   `json:"reversal_ids"`
	FailureMessage string     `json:"failure_message,omitempty"`
	Livemode       bool       `json:"livemode"`
	CreatedAt      stamp.Time `json:"created_at"`
	UpdatedAt      stamp.Time `json:"updated_at"`

	tenantID, environment string
	version               int
	created               time.Time
}

const refundReversalCols = `refund_id, payment_id, tenant_id, environment, status, coalesce(failure_message,''), coalesce(reversal_ids, '{}'),
	version, created_at, updated_at`

func scanRefundReversal(row pgx.Row) (*RefundReversal, error) {
	var rr RefundReversal
	var updated time.Time
	err := row.Scan(&rr.RefundID, &rr.PaymentID, &rr.tenantID, &rr.environment, &rr.Status, &rr.FailureMessage, &rr.ReversalIDs,
		&rr.version, &rr.created, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rr.Object, rr.Livemode, rr.CreatedAt, rr.UpdatedAt = "refund_transfer_reversal", rr.environment == "live", stamp.At(rr.created), stamp.At(updated)
	return &rr, nil
}

func (rr *RefundReversal) scope() db.Scope {
	return db.Scope{TenantID: rr.tenantID, Environment: rr.environment}
}

// SaveRefundReversal implements payments.Plans.
func (s *Service) SaveRefundReversal(ctx context.Context, tx db.Tx, sc db.Scope, paymentID, refundID string) error {
	var open int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM transfers WHERE payment_id = $1 AND tenant_id = $2 AND environment = $3
		AND status NOT IN ('failed', 'reversed')`, paymentID, sc.TenantID, sc.Environment).Scan(&open); err != nil {
		return err
	}
	if open == 0 {
		return apierr.Invalid("reverse_transfers", "the payment has no transfers left to reverse")
	}
	_, err := tx.Exec(ctx, `INSERT INTO refund_transfer_reversals (refund_id, tenant_id, environment, payment_id, check_at) VALUES ($1,$2,$3,$4,$5)`,
		refundID, sc.TenantID, sc.Environment, paymentID, s.now().Add(refundReversalEvery))
	return err
}

// RefundSettled implements payments.Plans. A row skipped because the refund had failed is pending again
// when the refund succeeds after all (a refund given up as unknown to the provider that the provider then
// reports made): it took nothing back, so it can be carried out once now.
func (s *Service) RefundSettled(ctx context.Context, tx db.Tx, sc db.Scope, refundID string) error {
	_, err := tx.Exec(ctx, `UPDATE refund_transfer_reversals SET check_at = $3, status = 'pending', failure_message = NULL,
		version = version + CASE WHEN status = 'skipped' THEN 1 ELSE 0 END
		WHERE refund_id = $1 AND tenant_id = $2 AND (status = 'pending' OR status = 'skipped'
			AND EXISTS (SELECT 1 FROM refunds WHERE id = $1 AND tenant_id = $2 AND status = 'succeeded'))`,
		refundID, sc.TenantID, s.now())
	return err
}

// CarryOutRefundReversal implements payments.Plans.
func (s *Service) CarryOutRefundReversal(ctx context.Context, sc db.Scope, refundID string) {
	rr, err := s.loadRefundReversal(ctx, sc, refundID)
	if err == nil && rr.Status == "pending" {
		err = s.reverseForRefund(context.WithoutCancel(ctx), rr)
	}
	if err != nil {
		s.log().Warn("refund's transfers not reversed yet", "refund_id", refundID, "error", err)
	}
}

func (s *Service) loadRefundReversal(ctx context.Context, sc db.Scope, refundID string) (rr *RefundReversal, err error) {
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rr, err = scanRefundReversal(tx.QueryRow(ctx, `SELECT `+refundReversalCols+` FROM refund_transfer_reversals
			WHERE refund_id = $1 AND tenant_id = $2 AND environment = $3`, refundID, sc.TenantID, sc.Environment))
		return err
	})
	return rr, err
}

func (s *Service) handleGetRefundReversal(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Refund)
	if err != nil {
		return err
	}
	rr, err := s.loadRefundReversal(r.Context(), httpx.Scope(r), id)
	if errors.Is(err, db.ErrNotFound) {
		return apierr.Missing("refund_transfer_reversal", id)
	}
	if err != nil {
		return err
	}
	httpx.OK(w, rr)
	return nil
}

// checkRefundReversals handles the refund reversals that are due, within the job's time budget.
func (s *Service) checkRefundReversals(ctx context.Context, deadline time.Time) error {
	for time.Now().Before(deadline) {
		var due []*RefundReversal
		err := s.DB.System(ctx, func(tx db.Tx) error {
			rows, err := tx.Query(ctx, `UPDATE refund_transfer_reversals SET check_at = $2 WHERE refund_id IN (SELECT refund_id
				FROM refund_transfer_reversals WHERE status IN ('pending','reversing') AND check_at <= $1 ORDER BY check_at LIMIT $3
				FOR UPDATE SKIP LOCKED) RETURNING `+refundReversalCols, s.now(), s.now().Add(checkLease), checkBatch)
			if err != nil {
				return err
			}
			due, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*RefundReversal, error) { return scanRefundReversal(row) })
			return err
		})
		if err != nil {
			return err
		}
		for _, rr := range due {
			var err error
			if rr.Status == "pending" {
				err = s.reverseForRefund(ctx, rr)
			} else {
				err = s.settleRefundReversal(ctx, rr)
			}
			if err != nil {
				s.log().Warn("refund's transfers not reversed yet", "refund_id", rr.RefundID, "error", err)
			}
		}
		if len(due) < checkBatch {
			return nil
		}
	}
	return nil
}

// shareOfRefund is the part of a transfer a refund takes back when the refunds before it that took
// transfers back total before: floor(transfer * (before + refund) / captured) - floor(transfer * before /
// captured). The shares of a payment's refunds add up to floor(transfer * their total / captured), so
// rounding down does not pile up over many small refunds (each rounding down on its own left up to one
// minor unit per transfer per refund with the recipient), and each refund's share depends only on the
// refunds before it, not on when the job comes by. Never more than the transfer.
func shareOfRefund(transfer, before, refund, captured int64) int64 {
	if captured <= 0 || refund <= 0 || transfer <= 0 {
		return 0
	}
	before = max(before, 0)
	upTo := func(refunded int64) *big.Int {
		v := new(big.Int).Mul(big.NewInt(transfer), big.NewInt(min(refunded, captured)))
		return v.Quo(v, big.NewInt(captured))
	}
	if before >= captured {
		return 0
	}
	return new(big.Int).Sub(upTo(before+refund), upTo(before)).Int64()
}

var errRefundReversalTaken = errors.New("transfers: the refund's reversal was carried out already")

// errTransfersUnsettled: a transfer of the payment is still being made, so what to take back is not known.
var errTransfersUnsettled = errors.New("transfers: a transfer of the payment is still being made")

type plannedReversal struct {
	t      *transfer
	id     string
	amount int64
}

// errRefundChanged: the refund was no longer succeeded once its transfers were locked (reversed meanwhile).
var errRefundChanged = errors.New("transfers: the refund changed while its reversal was prepared")

// refundForReversal reads a refund for its reversal: its status, amount, the payment's captured amount, and
// whether the payment was refunded in full once this refund succeeded. That counts the refunds of the
// payment's own charge that succeeded up to this one (in completion order), not those that succeeded
// later: the outcome must not depend on when the job comes by (a later refund without reverse_transfers
// would otherwise make an earlier partial one take everything back). The last column says whether every one
// of those refunds asked for reverse_transfers: only then does the recipient owe all that is left (a final
// refund taking transfers back after refunds that did not must not take back their shares too). The
// last-but-one column totals the refunds before this one (same order, same charge) that asked for
// reverse_transfers too, from which shareOfRefund works out this refund's share.
const refundForReversal = `SELECT r.status, r.amount, p.amount_captured,
	(SELECT coalesce(sum(o.amount), 0) FROM refunds o JOIN payment_attempts a ON a.id = o.attempt_id AND a.tenant_id = o.tenant_id
		WHERE o.payment_id = r.payment_id AND o.tenant_id = r.tenant_id AND o.status = 'succeeded' AND o.provider_payment_id IS NULL
		AND NOT a.duplicate_capture AND (coalesce(o.completed_at, o.created_at), o.id) <= (coalesce(r.completed_at, r.created_at), r.id)),
	NOT EXISTS (SELECT 1 FROM refunds o JOIN payment_attempts a ON a.id = o.attempt_id AND a.tenant_id = o.tenant_id
		WHERE o.payment_id = r.payment_id AND o.tenant_id = r.tenant_id AND o.status = 'succeeded' AND o.provider_payment_id IS NULL
		AND NOT a.duplicate_capture AND (coalesce(o.completed_at, o.created_at), o.id) <= (coalesce(r.completed_at, r.created_at), r.id)
		AND NOT EXISTS (SELECT 1 FROM refund_transfer_reversals x WHERE x.refund_id = o.id AND x.tenant_id = o.tenant_id)),
	(SELECT coalesce(sum(o.amount), 0) FROM refunds o JOIN payment_attempts a ON a.id = o.attempt_id AND a.tenant_id = o.tenant_id
		WHERE o.payment_id = r.payment_id AND o.tenant_id = r.tenant_id AND o.status = 'succeeded' AND o.provider_payment_id IS NULL
		AND NOT a.duplicate_capture AND (coalesce(o.completed_at, o.created_at), o.id) < (coalesce(r.completed_at, r.created_at), r.id)
		AND EXISTS (SELECT 1 FROM refund_transfer_reversals x WHERE x.refund_id = o.id AND x.tenant_id = o.tenant_id))
	FROM refunds r JOIN payments p ON p.id = r.payment_id AND p.tenant_id = r.tenant_id WHERE r.id = $1 AND r.tenant_id = $2`

// reverseForRefund stores the reversals of a succeeded refund and asks the provider for them.
func (s *Service) reverseForRefund(ctx context.Context, rr *RefundReversal) error {
	sc := rr.scope()
	var status string
	var amount, captured, upTo, askedBefore int64
	var allAsked bool
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, refundForReversal, rr.RefundID, sc.TenantID).Scan(&status, &amount, &captured, &upTo, &allAsked, &askedBefore)
	})
	if err != nil {
		return err
	}
	switch sdk.RefundState(status) {
	case sdk.RefundSucceeded:
	case sdk.RefundFailed, sdk.RefundCancelled:
		return s.endRefundReversal(ctx, rr, "skipped", "the refund did not succeed")
	default:
		if s.now().Sub(rr.created) >= refundReversalGiveUp {
			return s.endRefundReversal(ctx, rr, "failed", "the refund did not succeed within 30 days: reverse the transfers yourself once it does")
		}
		return s.rescheduleRefundReversal(ctx, rr, refundReversalEvery)
	}
	actor := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: audit.ActorSystem, ActorID: refundReversalActor}
	var planned []plannedReversal
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		// The transfers are locked as POST /v1/transfers/{id}/reversals locks them, so what is left of each is
		// counted once against every other reversal.
		rows, err := tx.Query(ctx, `SELECT `+transferCols+` FROM transfers WHERE payment_id = $1 AND tenant_id = $2 ORDER BY id FOR UPDATE`,
			rr.PaymentID, sc.TenantID)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*transfer, error) { return scanTransfer(row) })
		if err != nil {
			return err
		}
		// Read again under a share lock: a refund reversed by the bank since the read above (succeeded, then
		// failed) takes nothing back, and cannot be reversed until these reversals are stored.
		if err := tx.QueryRow(ctx, refundForReversal+` FOR SHARE OF r`, rr.RefundID, sc.TenantID).Scan(&status, &amount, &captured, &upTo,
			&allAsked, &askedBefore); err != nil {
			return err
		}
		if sdk.RefundState(status) != sdk.RefundSucceeded {
			return errRefundChanged
		}
		full := upTo >= captured && allAsked
		now := s.now()
		var made []string
		for _, t := range list {
			switch t.Status {
			case StatusCreating, sdk.TransferPending:
				return errTransfersUnsettled
			case sdk.TransferProcessed, sdk.TransferPartiallyReversed:
			default:
				continue // failed or reversed already
			}
			var pending int64
			if err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount), 0) FROM transfer_reversals WHERE transfer_id = $1 AND tenant_id = $2
				AND status = 'creating'`, t.ID, sc.TenantID).Scan(&pending); err != nil {
				return err
			}
			left := t.Amount - t.AmountReversed - pending
			share := left
			if !full {
				share = min(shareOfRefund(t.Amount, askedBefore, amount, captured), left)
			}
			if share <= 0 {
				continue
			}
			id := ids.New(ids.TransferReversal)
			if _, err := tx.Exec(ctx, `INSERT INTO transfer_reversals (id, tenant_id, environment, transfer_id, amount, create_tries, check_at,
				created_by, created_at, refund_id) VALUES ($1,$2,$3,$4,$5,1,$6,$7,$8,$9)`, id, sc.TenantID, sc.Environment, t.ID, share,
				now.Add(recoverAfter), refundReversalActor, now, rr.RefundID); err != nil {
				return err
			}
			if err := writeAudit(ctx, tx, actor, "transfer.reverse", "transfer", t.ID, map[string]any{"reversal_id": id, "amount": share,
				"refund_id": rr.RefundID}); err != nil {
				return err
			}
			planned = append(planned, plannedReversal{t: t, id: id, amount: share})
			made = append(made, id)
		}
		next, checkAt := "reversing", any(now.Add(recoverAfter))
		if len(made) == 0 {
			next, checkAt = "done", nil // nothing left to take back
		}
		// Once: only a pending row moves on, in the transaction that stores its reversals.
		tag, err := tx.Exec(ctx, `UPDATE refund_transfer_reversals SET status = $3, reversal_ids = $4, check_at = $5, version = version + 1
			WHERE refund_id = $1 AND tenant_id = $2 AND status = 'pending'`, rr.RefundID, sc.TenantID, next, made, checkAt)
		if err == nil && tag.RowsAffected() == 0 {
			err = errRefundReversalTaken
		}
		return err
	})
	if errors.Is(err, errRefundReversalTaken) {
		return nil
	}
	if errors.Is(err, errRefundChanged) {
		return s.rescheduleRefundReversal(ctx, rr, 0) // looked at again: skipped, as the refund did not stand
	}
	if errors.Is(err, errTransfersUnsettled) {
		if s.now().Sub(rr.created) >= refundReversalGiveUp {
			return s.endRefundReversal(ctx, rr, "failed", "a transfer of the payment was still being made after 30 days")
		}
		return s.rescheduleRefundReversal(ctx, rr, recoverAfter)
	}
	if err != nil {
		return err
	}
	for _, p := range planned {
		conn, err := s.Registry.Get(ctx, sc, p.t.ConnectionID)
		if err != nil {
			continue // the reversal job asks once the connection is back
		}
		call, cancel := context.WithTimeout(ctx, callTimeout)
		err = s.reverse(call, conn, p.t, p.id, p.amount, false)
		cancel()
		if err != nil {
			s.log().Warn("reversal not confirmed by the provider yet", "reversal_id", p.id, "refund_id", rr.RefundID, "error", err)
		}
	}
	if len(planned) == 0 {
		return nil
	}
	fresh, err := s.loadRefundReversal(ctx, sc, rr.RefundID)
	if err != nil {
		return err
	}
	return s.settleRefundReversal(ctx, fresh)
}

// settleRefundReversal ends a reversing row once none of its reversals is still being made.
func (s *Service) settleRefundReversal(ctx context.Context, rr *RefundReversal) error {
	sc := rr.scope()
	var creating, failed int
	var firstFailure string
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'creating'), count(*) FILTER (WHERE status = 'failed'),
			coalesce(min(failure_message) FILTER (WHERE status = 'failed'), '') FROM transfer_reversals WHERE refund_id = $1 AND tenant_id = $2`,
			rr.RefundID, sc.TenantID).Scan(&creating, &failed, &firstFailure)
	})
	if err != nil {
		return err
	}
	switch {
	case creating > 0:
		return s.rescheduleRefundReversal(ctx, rr, recoverAfter)
	case failed > 0:
		msg := fmt.Sprintf("%d of %d reversals failed", failed, len(rr.ReversalIDs))
		if firstFailure != "" {
			msg += ": " + firstFailure
		}
		return s.endRefundReversal(ctx, rr, "failed", msg)
	}
	return s.endRefundReversal(ctx, rr, "done", "")
}

func (s *Service) rescheduleRefundReversal(ctx context.Context, rr *RefundReversal, d time.Duration) error {
	return s.DB.Tenant(ctx, rr.scope(), func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE refund_transfer_reversals SET check_at = $4 WHERE refund_id = $1 AND tenant_id = $2 AND status = $3`,
			rr.RefundID, rr.tenantID, rr.Status, s.now().Add(d))
		return err
	})
}

// endRefundReversal ends a row still in the status it was read in; a failed one sends
// refund_transfer_reversal.failed.
func (s *Service) endRefundReversal(ctx context.Context, rr *RefundReversal, status, msg string) error {
	sc := rr.scope()
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if status == "skipped" {
			// The refund may be succeeding right now: its transaction makes this row due again, so look then.
			var st string
			if err := tx.QueryRow(ctx, `SELECT status FROM refunds WHERE id = $1 AND tenant_id = $2 FOR SHARE`, rr.RefundID, sc.TenantID).
				Scan(&st); err != nil {
				return err
			}
			if sdk.RefundState(st) == sdk.RefundSucceeded {
				return nil
			}
		}
		fresh, err := scanRefundReversal(tx.QueryRow(ctx, `UPDATE refund_transfer_reversals SET status = $4, failure_message = NULLIF($5,''),
			check_at = NULL, version = version + 1 WHERE refund_id = $1 AND tenant_id = $2 AND status = $3 RETURNING `+refundReversalCols,
			rr.RefundID, sc.TenantID, rr.Status, status, msg))
		if errors.Is(err, db.ErrNotFound) {
			return nil
		}
		if err != nil || status != "failed" {
			return err
		}
		_, err = outbox.Emit(ctx, tx, sc, outbox.Event{Type: EvRefundReversalFailed, ObjectType: "refund_transfer_reversal", ObjectID: fresh.RefundID,
			Sequence: int64(fresh.version), Object: fresh})
		return err
	})
}
