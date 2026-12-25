package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/failover"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
	"github.com/paymesh/paymesh/internal/tracing"
)

// Refund is a refunds row.
type Refund struct {
	ID                string
	TenantID          string
	Environment       string
	PaymentID         string
	AttemptID         string
	ConnectionID      string
	Amount            int64
	Currency          string
	Status            sdk.RefundState
	Reason            string
	RefundReference   string
	ProviderReference string
	ProviderRefundID  string
	ProviderStatusRaw string
	SpeedRequested    string
	SpeedProcessed    string
	Origin            string
	Reversed          bool
	ARN, UTR, RRN     string
	FailureCode       string
	FailureMessage    string
	StatusCheckCount  int
	NextStatusCheckAt *time.Time
	NotFoundCount     int
	FirstNotFoundAt   *time.Time
	ManualReview      bool
	Metadata          map[string]string
	Version           int
	CreatedBy         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	CompletedAt       *time.Time

	// DuplicatePaymentID is the duplicate provider payment this refund returns ("": the payment).
	DuplicatePaymentID string

	Provider string // adapter code (join)
}

// Scope of the refund.
func (r *Refund) Scope() db.Scope { return db.Scope{TenantID: r.TenantID, Environment: r.Environment} }

const refundCols = `r.id, r.tenant_id, r.environment, r.payment_id, r.attempt_id, r.connection_id, r.amount, r.currency, r.status,
	coalesce(r.reason,''), coalesce(r.refund_reference,''), r.provider_reference, coalesce(r.provider_refund_id,''),
	coalesce(r.provider_status_raw,''), coalesce(r.speed_requested,''), coalesce(r.speed_processed,''), r.origin, r.reversed,
	coalesce(r.arn,''), coalesce(r.utr,''), coalesce(r.rrn,''), coalesce(r.failure_code,''), coalesce(r.failure_message,''),
	r.status_check_count, r.next_status_check_at, r.not_found_count, r.first_not_found_at, r.manual_review, r.metadata, r.version,
	coalesce(r.created_by,''), r.created_at, r.updated_at, r.completed_at, coalesce(a.adapter_code,''),
	coalesce(r.provider_payment_id,'')`

const refundFrom = ` FROM refunds r LEFT JOIN payment_attempts a ON a.id = r.attempt_id `

func scanRefund(row interface{ Scan(...any) error }) (*Refund, error) {
	var r Refund
	var status string
	var meta []byte
	err := row.Scan(&r.ID, &r.TenantID, &r.Environment, &r.PaymentID, &r.AttemptID, &r.ConnectionID, &r.Amount, &r.Currency, &status,
		&r.Reason, &r.RefundReference, &r.ProviderReference, &r.ProviderRefundID, &r.ProviderStatusRaw, &r.SpeedRequested,
		&r.SpeedProcessed, &r.Origin, &r.Reversed, &r.ARN, &r.UTR, &r.RRN, &r.FailureCode, &r.FailureMessage,
		&r.StatusCheckCount, &r.NextStatusCheckAt, &r.NotFoundCount, &r.FirstNotFoundAt, &r.ManualReview, &meta, &r.Version,
		&r.CreatedBy, &r.CreatedAt, &r.UpdatedAt, &r.CompletedAt, &r.Provider, &r.DuplicatePaymentID)
	if err != nil {
		return nil, err
	}
	r.Status = sdk.RefundState(status)
	_ = json.Unmarshal(meta, &r.Metadata)
	return &r, nil
}

func loadRefund(ctx context.Context, tx db.Tx, s db.Scope, id string) (*Refund, error) {
	r, err := scanRefund(tx.QueryRow(ctx, `SELECT `+refundCols+refundFrom+` WHERE r.id=$1 AND r.tenant_id=$2 AND r.environment=$3`,
		id, s.TenantID, s.Environment))
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, ErrNotFound
	}
	return r, err
}

func loadRefunds(ctx context.Context, tx db.Tx, s db.Scope, paymentID string) ([]*Refund, error) {
	rows, err := tx.Query(ctx, `SELECT `+refundCols+refundFrom+` WHERE r.payment_id=$1 AND r.tenant_id=$2 ORDER BY r.created_at`,
		paymentID, s.TenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Refund
	for rows.Next() {
		r, err := scanRefund(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func saveRefund(ctx context.Context, tx db.Tx, r *Refund) error {
	tag, err := tx.Exec(ctx, `UPDATE refunds SET status=$3, provider_refund_id=NULLIF($4,''), provider_status_raw=NULLIF($5,''),
		speed_processed=NULLIF($6,''), reversed=$7, arn=NULLIF($8,''), utr=NULLIF($9,''), rrn=NULLIF($10,''), failure_code=NULLIF($11,''),
		failure_message=NULLIF($12,''), status_check_count=$13, next_status_check_at=$14, not_found_count=$15, first_not_found_at=$16,
		manual_review=$17, completed_at=$18, version=version+1 WHERE id=$1 AND version=$2 AND tenant_id=$19`,
		r.ID, r.Version, string(r.Status), r.ProviderRefundID, truncate(r.ProviderStatusRaw, 200), r.SpeedProcessed, r.Reversed,
		r.ARN, r.UTR, r.RRN, r.FailureCode, r.FailureMessage, r.StatusCheckCount, r.NextStatusCheckAt, r.NotFoundCount,
		r.FirstNotFoundAt, r.ManualReview, r.CompletedAt, r.TenantID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("refund version conflict")
	}
	r.Version++
	return nil
}

// RefundObject is the refund representation (04 §4.5.1).
type RefundObject struct {
	ID               string `json:"id"`
	Object           string `json:"object"`
	PaymentID        string `json:"payment_id"`
	Amount           int64  `json:"amount"`
	Currency         string `json:"currency"`
	Status           string `json:"status"`
	Provider         string `json:"provider"`
	ConnectionID     string `json:"connection_id"`
	ProviderRefundID string `json:"provider_refund_id,omitempty"`
	// ProviderPaymentID is set when the refund returns a duplicate charge, which is not part of
	// the payment's amounts.
	ProviderPaymentID string            `json:"provider_payment_id,omitempty"`
	SpeedRequested    string            `json:"speed_requested,omitempty"`
	SpeedProcessed    string            `json:"speed_processed,omitempty"`
	Reason            string            `json:"reason,omitempty"`
	RefundReference   string            `json:"refund_reference,omitempty"`
	FailureCode       string            `json:"failure_code,omitempty"`
	FailureMessage    string            `json:"failure_message,omitempty"`
	Origin            string            `json:"origin"`
	Reversed          bool              `json:"reversed,omitempty"`
	ARN               *string           `json:"arn"`
	UTR               string            `json:"utr,omitempty"`
	RRN               string            `json:"rrn,omitempty"`
	Metadata          map[string]string `json:"metadata"`
	Livemode          bool              `json:"livemode"`
	Simulated         bool              `json:"simulated,omitempty"`
	CreatedAt         stamp.Time        `json:"created_at"`
	UpdatedAt         stamp.Time        `json:"updated_at"`
	CompletedAt       *stamp.Time       `json:"completed_at,omitempty"`
}

// Object renders a refund.
func (r *Refund) Object() RefundObject {
	o := RefundObject{ID: r.ID, Object: "refund", PaymentID: r.PaymentID, Amount: r.Amount, Currency: r.Currency,
		Status: string(r.Status), Provider: r.Provider, ConnectionID: r.ConnectionID, ProviderRefundID: r.ProviderRefundID,
		ProviderPaymentID: r.DuplicatePaymentID, SpeedRequested: r.SpeedRequested, SpeedProcessed: r.SpeedProcessed, Reason: r.Reason, RefundReference: r.RefundReference,
		FailureCode: r.FailureCode, FailureMessage: r.FailureMessage, Origin: r.Origin, Reversed: r.Reversed, UTR: r.UTR, RRN: r.RRN,
		Metadata: r.Metadata, Livemode: r.Environment == "live", Simulated: r.Provider == "sandbox",
		CreatedAt: stamp.At(r.CreatedAt), UpdatedAt: stamp.At(r.UpdatedAt), CompletedAt: stamp.Ptr(r.CompletedAt)}
	if r.ARN != "" {
		arn := r.ARN
		o.ARN = &arn
	}
	if o.Metadata == nil {
		o.Metadata = map[string]string{}
	}
	return o
}

// RefundParams is a refund request (04 §4.5.1).
type RefundParams struct {
	PaymentID       string
	Amount          *int64
	Reason          string
	Speed           string
	RefundReference string
	Metadata        map[string]string
	IdempotencyKey  string
	// ProviderPaymentID picks one charge of a payment the customer paid twice: the id of a
	// duplicate reported in payment.duplicate_detected. Empty refunds the payment itself.
	ProviderPaymentID string
	// ActorID is the user or API key creating the refund (refunds.created_by).
	ActorID string
	// RefundLimit caps what ActorID may refund over any 24 hours (RefundWindow), per environment,
	// in minor units summed across every currency (one budget, not one per currency): the membership's refund_limit for a support user (09 §9.4) or the
	// key's daily_refund_limit (09 §9.3). Nil means no limit.
	RefundLimit *int64
	// RefundLimitHolder names whose limit it is in the error message ("your", "this API key's").
	RefundLimitHolder string
	// RefundBudgetActors, when set, are the actors whose refunds count towards ActorID's limit,
	// oldest first: an API key and the keys it was rolled from (auth.KeyFamily). Empty: ActorID alone.
	RefundBudgetActors []string
	// ReauthThreshold, when positive and Reauthenticated is false, refuses with
	// reauthentication_required once ActorID's refunds over the window plus this one exceed it
	// (09 §9.4 "refunds above threshold"), so splitting a refund does not avoid re-authentication.
	ReauthThreshold int64
	Reauthenticated bool
	// ReverseTransfers takes the payment's transfers back in proportion to the refund once it has
	// succeeded (internal/transfers). The payment must have transfers; a duplicate charge has none.
	ReverseTransfers bool
	// UpTo, with Amount nil and when positive, refunds what is refundable but at most UpTo
	// (internal/subscriptions refunds a credit over several payments).
	UpTo int64
	// Within, when set, runs in the transaction that creates the refund, before anything is sent:
	// the refund exists only if it succeeds (internal/batches).
	Within func(ctx context.Context, tx db.Tx, refundID string) error
}

// RefundWindow is the rolling period over which per-actor refund limits add up.
const RefundWindow = 24 * time.Hour

var refundReasons = map[string]bool{"requested_by_customer": true, "duplicate": true, "fraudulent": true, "order_cancelled": true, "other": true}

func (e *Engine) emitRefund(ctx context.Context, tx db.Tx, r *Refund, types ...string) error {
	if len(types) == 0 {
		return nil
	}
	fresh, err := loadRefund(ctx, tx, r.Scope(), r.ID)
	if err != nil {
		return err
	}
	obj := fresh.Object()
	evs := make([]outbox.Event, 0, len(types))
	for _, t := range types {
		if t == "" {
			continue
		}
		evs = append(evs, outbox.Event{Type: t, ObjectType: "refund", ObjectID: r.ID, Sequence: int64(fresh.Version), Object: obj})
	}
	_, err = outbox.Emit(ctx, tx, r.Scope(), evs...)
	return err
}

// CreateRefund creates and sends a refund on the connection that captured the payment
// (REQ-RFD-001..009). Refunds never fail over.
func (e *Engine) CreateRefund(ctx context.Context, s db.Scope, rp RefundParams) (*RefundObject, error) {
	if err := CheckRefund(rp); err != nil {
		return nil, err
	}
	var refundID string
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		p, err := loadPayment(ctx, tx, s, rp.PaymentID, true)
		if errors.Is(err, ErrNotFound) {
			return apierr.Param("resource_missing", "payment_id", "no such payment: '%s'", rp.PaymentID)
		}
		if err != nil {
			return err
		}
		att, rp, err := pickCharge(ctx, tx, p, rp)
		if err != nil {
			return err
		}
		r, err := e.newRefund(ctx, tx, p, att, rp, "merchant")
		if err != nil {
			return err
		}
		refundID = r.ID
		if rp.ReverseTransfers {
			if e.Plans == nil {
				return apierr.Invalid("reverse_transfers", "this server does not make transfers")
			}
			if r.DuplicatePaymentID != "" || att != nil && att.DuplicateCapture {
				return apierr.Invalid("reverse_transfers", "a duplicate charge was never transferred: refund it without reverse_transfers")
			}
			if err := e.Plans.SaveRefundReversal(ctx, tx, s, p.ID, r.ID); err != nil {
				return err
			}
		}
		if rp.Within != nil {
			if err := rp.Within(ctx, tx, r.ID); err != nil {
				return err
			}
		}
		if rp.IdempotencyKey != "" {
			return idempotency.AttachResource(ctx, tx, s, rp.IdempotencyKey, r.ID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := e.sendRefund(ctx, s, refundID); err != nil {
		return nil, err
	}
	if rp.ReverseTransfers {
		e.Plans.CarryOutRefundReversal(ctx, s, refundID)
	}
	return e.GetRefund(ctx, s, refundID)
}

// CheckRefund validates the fields of a refund, without looking at its payment.
func CheckRefund(rp RefundParams) error {
	if rp.Reason != "" && !refundReasons[rp.Reason] {
		return apierr.Invalid("reason", "reason must be one of requested_by_customer, duplicate, fraudulent, order_cancelled, other")
	}
	switch rp.Speed {
	case "", "normal", "instant":
	default:
		return apierr.Invalid("speed", "speed must be normal or instant")
	}
	if len(rp.RefundReference) > 64 {
		return apierr.Invalid("refund_reference", "refund_reference must be at most 64 characters")
	}
	if err := customers.ValidateMetadata(rp.Metadata); err != nil {
		return err
	}
	if rp.Amount != nil && *rp.Amount <= 0 {
		return apierr.Param("amount_invalid", "amount", "amount must be a positive integer in minor units")
	}
	return nil
}

// disputesWithMoney are the dispute statuses in which the provider has taken the money from the
// merchant: a chargeback open, lost or accepted. Early warnings and won disputes take none.
const disputesWithMoney = `('needs_response','under_review','lost','accepted')`

// pickCharge resolves RefundParams.ProviderPaymentID to the attempt that took that charge. The
// payment's own charge is refunded like a request without an id.
func pickCharge(ctx context.Context, tx db.Tx, p *Payment, rp RefundParams) (*Attempt, RefundParams, error) {
	if rp.ProviderPaymentID == "" {
		return nil, rp, nil
	}
	atts, err := loadAttempts(ctx, tx, p.Scope(), p.ID)
	if err != nil {
		return nil, rp, err
	}
	for _, a := range atts {
		if a.Status != sdk.AttemptSucceeded {
			continue
		}
		if slices.Contains(a.DuplicateIDs, rp.ProviderPaymentID) {
			return a, rp, nil
		}
		if a.ProviderPaymentID == rp.ProviderPaymentID {
			if !a.DuplicateCapture {
				rp.ProviderPaymentID = ""
			}
			return a, rp, nil
		}
	}
	return nil, rp, apierr.Invalid("provider_payment_id", "payment %s has no captured provider payment %q", p.ID, rp.ProviderPaymentID)
}

// refundRef is what the provider is told to refund. A duplicate of the same order is named by its
// own id alone: our reference would lead to the order's first payment.
func refundRef(a *Attempt, duplicateID string) sdk.PaymentRef {
	ref := paymentRef(a)
	if duplicateID != "" && duplicateID != a.ProviderPaymentID {
		ref.AttemptID, ref.ProviderReference, ref.ProviderPaymentID = "", "", duplicateID
	}
	return ref
}

// newRefund validates and reserves a refund inside the payment-locking transaction. With
// rp.ProviderPaymentID it refunds that duplicate charge of att; duplicates are outside the
// payment's own amounts.
func (e *Engine) newRefund(ctx context.Context, tx db.Tx, p *Payment, att *Attempt, rp RefundParams, origin string) (*Refund, error) {
	if p.Status != sm.PaymentSucceeded {
		return nil, apierr.New("payment_not_refundable", "payment %s is %s; only succeeded payments can be refunded", p.ID, p.Status)
	}
	if att == nil {
		var err error
		if att, err = loadAttempt(ctx, tx, p.Scope(), p.CurrentAttemptID); err != nil {
			return nil, err
		}
	}
	if att.Status != sdk.AttemptSucceeded {
		return nil, apierr.New("payment_not_refundable", "the payment has no captured attempt")
	}
	conn, err := e.Registry.Get(ctx, p.Scope(), att.ConnectionID)
	if err != nil {
		return nil, err
	}
	if err := moneyMovementAllowed(conn); err != nil {
		return nil, err
	}
	caps, err := e.Registry.Capabilities(ctx, conn)
	if err != nil {
		return nil, apierr.New("provider_unavailable", "connection capabilities unavailable").Wrap(err)
	}
	if !caps.Refund.Supported {
		return nil, apierr.New("capability_not_supported", "connection %s does not support refunds", conn.ID)
	}
	dupID := rp.ProviderPaymentID
	if slices.Contains(att.DuplicateIDs, dupID) && !caps.Refund.ByPayment {
		return nil, apierr.Param("capability_not_supported", "provider_payment_id",
			"connection %s refunds orders, not single payments of an order; refund the duplicate in the provider's dashboard", conn.ID)
	}
	duplicate := att.DuplicateCapture || dupID != ""
	captured := p.AmountCaptured
	if duplicate {
		captured = att.Amount
	}
	var already int64
	var activeCount int
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount) FILTER (WHERE status NOT IN ('failed','cancelled')),0),
		count(*) FILTER (WHERE status NOT IN ('failed','cancelled')) FROM refunds WHERE payment_id=$3 AND attempt_id=$1 AND tenant_id=$2
		AND ($5 OR coalesce(provider_payment_id,'')=$4)`,
		att.ID, att.TenantID, att.PaymentID, dupID, att.DuplicateCapture && !slices.Contains(att.DuplicateIDs, dupID)).
		Scan(&already, &activeCount); err != nil {
		return nil, err
	}
	refundable := captured - already
	if !duplicate {
		refundable = p.AmountCaptured - p.AmountRefunded - p.AmountRefundPending
	}
	// A chargeback the merchant lost or accepted has given the customer the money back already;
	// one still open has taken it from the merchant for now (where the provider allows refunds on
	// disputed payments at all). Neither part can be refunded again. An early warning (an inquiry,
	// warning_*) takes no money, and refunding then is what the networks advise. Each charge
	// counts the disputes of its own money: the payment's own charge, a duplicate attempt, or a
	// duplicate provider payment of the attempt. A dispute reported in another currency than the
	// charge's (a provider using its settlement currency, say) cannot be compared with the charge,
	// so it counts as the whole captured amount of that charge: refunding again could pay the
	// customer twice. The caller holds the payment row, which a dispute that takes money locks too.
	charge := "payment"
	switch {
	case dupID != "" && slices.Contains(att.DuplicateIDs, dupID):
		charge = "provider_payment"
	case duplicate:
		charge = "attempt"
	}
	var chargedBack int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(CASE WHEN upper(d.currency)=upper($3) THEN d.amount ELSE $7::bigint END),0) FROM disputes d
		LEFT JOIN payment_attempts a ON a.id = d.attempt_id AND a.tenant_id = d.tenant_id
		WHERE d.payment_id=$1 AND d.tenant_id=$2 AND d.status IN `+disputesWithMoney+`
		AND CASE $4::text
			WHEN 'payment' THEN NOT coalesce(a.duplicate_capture, false)
				AND NOT coalesce(d.metadata->>'provider_payment_id','') = ANY(coalesce(a.duplicate_provider_payment_ids, '{}'))
			WHEN 'provider_payment' THEN d.metadata->>'provider_payment_id' = $5
			ELSE d.attempt_id = $6
				AND NOT coalesce(d.metadata->>'provider_payment_id','') = ANY(coalesce(a.duplicate_provider_payment_ids, '{}')) END`,
		p.ID, p.TenantID, att.Currency, charge, dupID, att.ID, captured).Scan(&chargedBack); err != nil {
		return nil, err
	}
	refundable -= chargedBack
	amount := refundable
	if rp.Amount != nil {
		amount = *rp.Amount
	} else if rp.UpTo > 0 && amount > rp.UpTo {
		amount = rp.UpTo
	}
	if (amount <= 0 || refundable <= 0) && chargedBack > 0 {
		return nil, apierr.New("payment_not_refundable", "payment %s was charged back: the customer has the money already", p.ID).
			WithDetails(map[string]any{"reason": "charged_back"})
	}
	if amount <= 0 || refundable <= 0 {
		return nil, apierr.New("payment_not_refundable", "nothing left to refund on payment %s", p.ID)
	}
	if amount > refundable {
		return nil, apierr.Param("refund_amount_exceeds_refundable", "amount", "amount %d exceeds the refundable amount %d", amount, refundable).
			WithDetails(map[string]any{"refundable": refundable})
	}
	if amount < captured && !caps.Refund.Partial {
		return nil, apierr.New("capability_not_supported", "connection %s does not support partial refunds", conn.ID)
	}
	if activeCount > 0 && !caps.Refund.Multiple {
		return nil, apierr.New("capability_not_supported", "connection %s supports only one refund per payment", conn.ID)
	}
	if rp.Speed == "instant" && !caps.Refund.Instant {
		return nil, apierr.Param("capability_not_supported", "speed", "connection %s does not support instant refunds", conn.ID)
	}
	if caps.Refund.WindowDays > 0 && att.CompletedAt != nil && e.now().After(att.CompletedAt.AddDate(0, 0, caps.Refund.WindowDays)) {
		return nil, apierr.New("refund_window_expired", "the provider refund window of %d days has passed", caps.Refund.WindowDays)
	}
	var disputed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM disputes WHERE payment_id=$1 AND tenant_id=$2
		AND status IN ('needs_response','under_review'))`, p.ID, p.TenantID).Scan(&disputed); err != nil {
		return nil, err
	}
	if disputed && !caps.Refund.OnDisputed {
		return nil, apierr.New("payment_not_refundable", "payment %s is disputed and the provider does not allow refunds on disputed payments", p.ID).
			WithDetails(map[string]any{"reason": "disputed"})
	}
	if err := checkActorRefunds(ctx, tx, p, rp, amount); err != nil {
		return nil, err
	}
	r := &Refund{ID: ids.New(ids.Refund), TenantID: p.TenantID, Environment: p.Environment, PaymentID: p.ID, AttemptID: att.ID,
		ConnectionID: conn.ID, Amount: amount, Currency: p.Currency, Status: sdk.RefundPending, Reason: rp.Reason,
		RefundReference: rp.RefundReference, SpeedRequested: rp.Speed, Origin: origin, Metadata: rp.Metadata, CreatedBy: rp.ActorID,
		DuplicatePaymentID: dupID}
	if r.SpeedRequested == "" {
		r.SpeedRequested = "normal"
	}
	r.ProviderReference = ProviderReference(r.ID, caps.Payment)
	meta, _ := json.Marshal(nonNilMap(r.Metadata))
	if _, err := tx.Exec(ctx, `INSERT INTO refunds (id, tenant_id, environment, payment_id, attempt_id, connection_id, amount, currency, status,
		reason, refund_reference, provider_reference, speed_requested, origin, metadata, created_by, provider_payment_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'pending',NULLIF($9,''),NULLIF($10,''),$11,$12,$13,$14,NULLIF($15,''),NULLIF($16,''))`,
		r.ID, r.TenantID, r.Environment, r.PaymentID, r.AttemptID, r.ConnectionID, r.Amount, r.Currency, r.Reason,
		r.RefundReference, r.ProviderReference, r.SpeedRequested, r.Origin, meta, r.CreatedBy, dupID); err != nil {
		if db.IsUniqueViolation(err, "refund_reference") {
			return nil, apierr.Param("invalid_request", "refund_reference", "refund_reference %q was already used", r.RefundReference)
		}
		return nil, err
	}
	hash := requestHash(opRefundCreate, r.ProviderReference, r.Amount, r.Currency, refundRef(att, dupID).ProviderPaymentID)
	if _, err := insertOp(ctx, tx, p.Scope(), opRefundCreate, r.ID, p.ID, conn.ID, caps.Idempotency.CreateRefund, caps.Idempotency.KeyMaxLen, hash, nil); err != nil {
		return nil, err
	}
	// INV-02: refunded + pending ≤ captured (CHECK on payments enforces it in this transaction).
	if !duplicate {
		p.AmountRefundPending += amount
		if err := savePayment(ctx, tx, p); err != nil {
			if db.IsCheckViolation(err) {
				return nil, apierr.Param("refund_amount_exceeds_refundable", "amount", "amount exceeds the refundable amount")
			}
			return nil, err
		}
	}
	if err := e.emitRefund(ctx, tx, r, sm.EvRefundCreated); err != nil {
		return nil, err
	}
	countRefundCreated(tx, r)
	return r, nil
}

// checkActorRefunds enforces the actor's rolling refund limit and re-authentication threshold
// (RefundParams) in the payment-locking transaction. The payment row lock covers one payment
// only, so the actor's refunds are serialised with a transaction-scoped advisory lock before
// they are summed: parallel refunds on different payments cannot both fit in the same budget.
// The sum counts every refund the actor created in the window, in any currency, that is not
// failed or cancelled (pending, processing, unknown and succeeded all hold money): the limit is
// one budget in minor units whatever the currency, so a second currency gets no fresh budget, and
// the lock is per actor and environment, not per currency.
func checkActorRefunds(ctx context.Context, tx db.Tx, p *Payment, rp RefundParams, amount int64) error {
	reauth := rp.ReauthThreshold > 0 && !rp.Reauthenticated
	if rp.ActorID == "" || (rp.RefundLimit == nil && !reauth) {
		return nil
	}
	holder := rp.RefundLimitHolder
	if holder == "" {
		holder = "your"
	}
	if rp.RefundLimit != nil && amount > *rp.RefundLimit {
		return apierr.New("permission_denied", "amount exceeds %s refund limit of %d per 24 hours", holder, *rp.RefundLimit).
			WithDetails(map[string]any{"refund_limit": *rp.RefundLimit, "window_hours": int(RefundWindow / time.Hour)})
	}
	// Keys of one roll share a budget, so they share the lock too: the oldest key's, which a later
	// roll does not change.
	actors := rp.RefundBudgetActors
	if !slices.Contains(actors, rp.ActorID) {
		actors = append(slices.Clone(actors), rp.ActorID)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('refund_limit:' || $1 || ':' || $2 || ':' || $3, 0))`,
		p.TenantID, p.Environment, actors[0]); err != nil {
		return err
	}
	// Read committed: this statement runs after the lock is held, so it sees every refund a
	// transaction that held the lock before committed.
	var recent int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount),0) FROM refunds
		WHERE tenant_id = $1 AND environment = $2 AND created_by = ANY($3)
		AND status NOT IN ('failed','cancelled') AND created_at > now() - make_interval(secs => $4)`,
		p.TenantID, p.Environment, actors, RefundWindow.Seconds()).Scan(&recent); err != nil {
		return err
	}
	if rp.RefundLimit != nil && recent+amount > *rp.RefundLimit {
		return apierr.New("permission_denied", "amount exceeds %s refund limit of %d per 24 hours: refunds created in the last 24 hours already total %d, %d left (minor units, all currencies together)",
			holder, *rp.RefundLimit, recent, max(0, *rp.RefundLimit-recent)).
			WithDetails(map[string]any{"refund_limit": *rp.RefundLimit, "window_hours": int(RefundWindow / time.Hour),
				"refunded_in_window": recent})
	}
	if reauth && recent+amount > rp.ReauthThreshold {
		return apierr.New("reauthentication_required", "confirm your password to continue: your refunds in the last 24 hours would exceed the re-authentication threshold")
	}
	return nil
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// createDuplicateRefund refunds a duplicate capture (REQ-SM-003, auto_refund_duplicates): the
// attempt dup or, with dupID, a duplicate provider payment of that attempt. It enqueues the send.
func (e *Engine) createDuplicateRefund(ctx context.Context, tx db.Tx, p *Payment, dup *Attempt, dupID string) (string, error) {
	if dupID == "" {
		dupID = dup.ProviderPaymentID
	}
	saved := p.Status
	p.Status = sm.PaymentSucceeded // the payment is (or is becoming) succeeded with the first attempt
	r, err := e.newRefund(ctx, tx, p, dup, RefundParams{Reason: "duplicate", ProviderPaymentID: dupID}, "duplicate_auto")
	p.Status = saved
	if err != nil {
		return "", err
	}
	return r.ID, jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobRefundSend, TenantID: p.TenantID, Environment: p.Environment,
		Payload: map[string]string{"refund_id": r.ID}, UniqueKey: "refund.send:" + r.ID})
}

// sendRefund dispatches a pending refund.
func (e *Engine) sendRefund(ctx context.Context, s db.Scope, id string) error {
	ctx = context.WithoutCancel(ctx)
	var req sdk.CreateRefundRequest
	var opID string
	var conn connRef
	deadline := 10 * time.Second
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		r, err := loadRefund(ctx, tx, s, id)
		if err != nil {
			return err
		}
		if _, err := loadPayment(ctx, tx, s, r.PaymentID, true); err != nil {
			return err
		}
		if r, err = loadRefund(ctx, tx, s, id); err != nil {
			return err
		}
		if r.Status != sdk.RefundPending {
			return nil
		}
		op, err := latestOp(ctx, tx, s, r.ID, opRefundCreate)
		if err != nil || op == nil || op.Status != opPending {
			return err
		}
		att, err := loadAttempt(ctx, tx, s, r.AttemptID)
		if err != nil {
			return err
		}
		c, err := e.Registry.Get(ctx, s, r.ConnectionID)
		if err != nil {
			return err
		}
		if c.Adapter == nil {
			return fmt.Errorf("adapter %q not available", c.AdapterCode)
		}
		if m := c.Adapter.Manifest; m != nil {
			deadline = m.Deadline("create_refund", deadline)
		}
		now := e.now()
		req = sdk.CreateRefundRequest{OperationID: op.ID, RefundID: r.ID, ProviderReference: r.ProviderReference,
			IdempotencyKey: op.IdempotencyKey, Payment: refundRef(att, r.DuplicatePaymentID), Amount: sdk.Money{Amount: r.Amount, Currency: r.Currency},
			PaymentAmount: sdk.Money{Amount: att.Amount, Currency: att.Currency}, Reason: r.Reason, Speed: r.SpeedRequested,
			Deadline: now.Add(deadline)}
		if err := mandateOf(ctx, tx, att, &req.Payment); err != nil {
			return err
		}
		if err := markSent(ctx, tx, op, now); err != nil {
			return err
		}
		opID, conn = op.ID, connRef{id: c.ID}
		return nil
	})
	if err != nil || opID == "" {
		return err
	}
	c, err := e.Registry.Get(ctx, s, conn.id)
	if err != nil {
		return err
	}
	sctx, call := startAdapterCall(ctx, c, "create_refund", tracing.String(tracing.AttrRefundID, id))
	cctx, cancel := context.WithTimeout(sctx, deadline)
	obs, callErr := c.Adapter.Provider.CreateRefund(cctx, e.Registry.SDKConn(c), req)
	cancel()
	call.end(callErr)
	return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		r, err := loadRefund(ctx, tx, s, id)
		if err != nil {
			return err
		}
		p, err := loadPayment(ctx, tx, s, r.PaymentID, true)
		if err != nil {
			return err
		}
		if r, err = loadRefund(ctx, tx, s, id); err != nil {
			return err
		}
		op, err := loadOp(ctx, tx, s, opID)
		if err != nil {
			return err
		}
		if callErr == nil {
			if obs.Source == "" {
				obs.Source = sdk.SourceSyncResponse
			}
			if err := finishOp(ctx, tx, op, opSucceeded, sdk.ReachYes, "", opResult{State: string(obs.State)}, e.now()); err != nil {
				return err
			}
			return e.applyRefund(ctx, tx, p, r, obs)
		}
		ae := sdk.AsAdapterError(callErr)
		res := failover.Result{State: sdk.AttemptUnknown, Reach: sdk.ReachMaybe, Err: ae}
		if ae.Definitive() {
			res = failover.Result{State: sdk.AttemptFailed, Reach: ae.ReachedProvider, Err: ae, Failure: definitive(ae)}
		}
		caps, _ := e.Registry.Capabilities(ctx, c)
		d := failover.Decide(failover.Input{Operation: failover.OpRefundCreate, Result: res, Idempotency: caps.Idempotency.CreateRefund,
			SameOpRetries: max(0, op.Attempts-1), PreSendRetries: max(0, op.Attempts-1)})
		switch d.Outcome {
		case failover.RetrySameConnection:
			// Provably not processed: same reference and key on the same connection
			// (REQ-RFD-010). The refund stays pending (undispatched, still cancellable).
			// RetrySameOperation (reached = maybe) is not retried here: the provider may hold
			// the refund, so it becomes unknown below (08 §8.1.2, REQ-RFD-007).
			if err := finishOp(ctx, tx, op, opPending, res.Reach, errString(callErr), opResult{ErrorClass: errClass(callErr)}, e.now()); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE operations SET status='pending' WHERE id=$1 AND tenant_id=$2`, op.ID, op.TenantID); err != nil {
				return err
			}
			return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobRefundSend, TenantID: s.TenantID, Environment: s.Environment,
				Payload: map[string]string{"refund_id": r.ID}, RunAt: e.now().Add(d.Backoff), UniqueKey: "refund.send:" + r.ID})
		case failover.NoFailover:
			if err := finishOp(ctx, tx, op, opFailed, res.Reach, errString(callErr), opResult{ErrorClass: errClass(callErr)}, e.now()); err != nil {
				return err
			}
			f := d.Failure
			return e.applyRefund(ctx, tx, p, r, sdk.RefundObservation{State: sdk.RefundFailed, Failure: f, Source: sdk.SourceSyncResponse})
		default: // unknown: keep the reservation, resolve by inquiry (REQ-RFD-007)
			if err := finishOp(ctx, tx, op, opUnknown, sdk.ReachMaybe, errString(callErr), opResult{ErrorClass: errClass(callErr)}, e.now()); err != nil {
				return err
			}
			return e.applyRefund(ctx, tx, p, r, sdk.RefundObservation{State: sdk.RefundUnknown, Source: sdk.SourceSyncResponse})
		}
	})
}

type connRef struct{ id string }

func definitive(ae *sdk.AdapterError) *sdk.Failure {
	r := failover.Classify(sdk.PaymentObservation{}, ae)
	if r.Failure != nil {
		return r.Failure
	}
	return sdk.NewFailure(sdk.FailProviderUnavailable, ae.ProviderCode, "the provider did not process the request")
}

func paymentRef(a *Attempt) sdk.PaymentRef {
	return sdk.PaymentRef{AttemptID: a.ID, ProviderReference: a.ProviderReference, ProviderPaymentID: a.ProviderPaymentID,
		ProviderOrderID: a.ProviderOrderID, Amount: sdk.Money{Amount: a.Amount, Currency: a.Currency}}
}

// refundPoll is the inquiry schedule for refunds: the unknown schedule for unknown refunds,
// and a slower one for refunds the provider is processing (they can take days).
func scheduleRefundCheck(r *Refund, now time.Time, reset bool) {
	if reset {
		r.StatusCheckCount = 0
	}
	r.NextStatusCheckAt = nil
	switch r.Status {
	case sdk.RefundUnknown:
		if d, ok := failover.NextInquiry(r.StatusCheckCount); ok {
			t := r.CreatedAt.Add(d)
			if t.Before(now) {
				t = now
			}
			r.NextStatusCheckAt = &t
		} else {
			r.ManualReview = true
		}
	case sdk.RefundProcessing:
		steps := []time.Duration{10 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour, 48 * time.Hour, 72 * time.Hour}
		if r.StatusCheckCount < len(steps) {
			t := now.Add(steps[r.StatusCheckCount])
			r.NextStatusCheckAt = &t
		} else if r.StatusCheckCount < len(steps)+10 { // then daily for ten days
			t := now.Add(24 * time.Hour)
			r.NextStatusCheckAt = &t
		}
	}
}

// applyRefund applies a refund observation with amount bookkeeping (08 §8.1.2) in the
// payment-locking transaction.
func (e *Engine) applyRefund(ctx context.Context, tx db.Tx, p *Payment, r *Refund, obs sdk.RefundObservation) error {
	now := e.now()
	merge := func() {
		if obs.ProviderRefundID != "" {
			r.ProviderRefundID = obs.ProviderRefundID
		}
		if obs.ProviderStatusRaw != "" {
			r.ProviderStatusRaw = obs.ProviderStatusRaw
		}
		if obs.SpeedProcessed != "" {
			r.SpeedProcessed = obs.SpeedProcessed
		}
		if obs.ARN != "" {
			r.ARN = obs.ARN
		}
		if obs.UTR != "" {
			r.UTR = obs.UTR
		}
		if obs.RRN != "" {
			r.RRN = obs.RRN
		}
	}
	if obs.State == r.Status || obs.State == "" {
		merge()
		return saveRefund(ctx, tx, r)
	}
	ev, delta, err := sm.RefundTransition(r.Status, obs.State, r.Amount)
	found := e.refundFound(p, r, obs)
	if found != nil {
		ev, delta, err = found.event, found.delta, nil
	}
	if err != nil {
		e.Log.Warn("refund observation ignored", "refund_id", r.ID, "from", r.Status, "to", obs.State, "source", obs.Source)
		merge()
		return saveRefund(ctx, tx, r)
	}
	prev := r.Status
	r.Status = obs.State
	merge()
	if obs.State == sdk.RefundFailed {
		if obs.Failure != nil {
			r.FailureCode, r.FailureMessage = string(obs.Failure.Code), obs.Failure.Message
		}
		if prev == sdk.RefundSucceeded {
			r.Reversed = true
		}
	}
	if sm.RefundTerminal(r.Status) {
		r.CompletedAt, r.NextStatusCheckAt = &now, nil
	} else {
		scheduleRefundCheck(r, now, prev != r.Status)
	}
	if err := saveRefund(ctx, tx, r); err != nil {
		return err
	}
	e.proveRefund(ctx, tx, p, r, obs.Source)
	att, err := loadAttempt(ctx, tx, p.Scope(), r.AttemptID)
	if err != nil {
		return err
	}
	countRefundChange(tx, r, att.AdapterCode, obs.Failure)
	if !att.DuplicateCapture && r.DuplicatePaymentID == "" && (delta.Pending != 0 || delta.Refunded != 0) {
		p.AmountRefundPending += delta.Pending
		p.AmountRefunded += delta.Refunded
		if err := savePayment(ctx, tx, p); err != nil {
			return err
		}
	}
	if err := e.emitRefund(ctx, tx, r, ev); err != nil {
		return err
	}
	if sm.RefundTerminal(r.Status) && e.Plans != nil {
		if err := e.Plans.RefundSettled(ctx, tx, p.Scope(), r.ID); err != nil {
			return err
		}
	}
	if r.Status == sdk.RefundSucceeded && !att.DuplicateCapture && r.DuplicatePaymentID == "" {
		if err := e.queueInvoice(ctx, tx, p, r.ID); err != nil {
			return err
		}
	}
	if found == nil {
		return nil
	}
	twice, err := madeAgain(ctx, tx, r)
	if err != nil || !twice {
		return err
	}
	return e.incident(ctx, tx, p, actionRefundedTwice, "refund", r.ID)
}

// madeAgain reports whether the merchant repeated a refund that had been given up: one of the same
// amount was made after it.
func madeAgain(ctx context.Context, tx db.Tx, r *Refund) (bool, error) {
	var again bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM refunds WHERE tenant_id = $1 AND environment = $2 AND payment_id = $3 AND id <> $4
		AND amount = $5 AND created_at > $6 AND status NOT IN ('failed','cancelled'))`, r.TenantID, r.Environment, r.PaymentID, r.ID, r.Amount, r.CreatedAt).Scan(&again)
	return again, err
}

type foundRefund struct {
	event string
	delta sm.RefundAmountDelta
}

// refundFound handles a refund that was given up because the provider did not know it, and that the
// provider carries out after all.
func (e *Engine) refundFound(p *Payment, r *Refund, obs sdk.RefundObservation) *foundRefund {
	if r.Status != sdk.RefundFailed || r.Reversed || r.FailureCode != string(sdk.FailNotFoundAtProvider) || !obs.Source.IsVerifiedProviderSource() {
		return nil
	}
	f := &foundRefund{}
	switch obs.State {
	case sdk.RefundSucceeded:
		f.event, f.delta.Refunded = sm.EvRefundSucceeded, r.Amount
	case sdk.RefundProcessing:
		f.event, f.delta.Pending = sm.EvRefundProcessing, r.Amount
	default:
		return nil
	}
	if p.AmountRefunded+p.AmountRefundPending+r.Amount > p.AmountCaptured {
		f.delta = sm.RefundAmountDelta{}
	}
	r.FailureCode, r.FailureMessage, r.CompletedAt = "", "", nil
	return f
}

// GetRefund returns a refund.
func (e *Engine) GetRefund(ctx context.Context, s db.Scope, id string) (*RefundObject, error) {
	var out RefundObject
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		r, err := loadRefund(ctx, tx, s, id)
		if err != nil {
			return err
		}
		out = r.Object()
		return nil
	})
	if errors.Is(err, ErrNotFound) {
		return nil, apierr.Missing("refund", id)
	}
	return &out, err
}

// RefundFilter filters refunds.
type RefundFilter struct {
	PaymentID     string
	Status        []string
	CreatedGTE    *time.Time
	CreatedLT     *time.Time
	Limit         int
	StartingAfter string
}

// ListRefunds lists refunds newest first.
func (e *Engine) ListRefunds(ctx context.Context, s db.Scope, f RefundFilter) ([]RefundObject, bool, error) {
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var out []RefundObject
	var more bool
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		q := `SELECT ` + refundCols + refundFrom + ` WHERE r.tenant_id=$1 AND r.environment=$2`
		args := []any{s.TenantID, s.Environment}
		add := func(cond string, v any) {
			args = append(args, v)
			q += " AND " + strings.ReplaceAll(cond, "?", fmt.Sprintf("$%d", len(args)))
		}
		if f.PaymentID != "" {
			add("r.payment_id = ?", f.PaymentID)
		}
		if len(f.Status) > 0 {
			add("r.status = ANY(?)", f.Status)
		}
		if f.CreatedGTE != nil {
			add("r.created_at >= ?", *f.CreatedGTE)
		}
		if f.CreatedLT != nil {
			add("r.created_at < ?", *f.CreatedLT)
		}
		if f.StartingAfter != "" {
			add("(r.created_at, r.id) < (SELECT created_at, id FROM refunds WHERE id = ?)", f.StartingAfter)
		}
		q += fmt.Sprintf(" ORDER BY r.created_at DESC, r.id DESC LIMIT %d", limit+1)
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanRefund(rows)
			if err != nil {
				return err
			}
			out = append(out, r.Object())
		}
		if len(out) > limit {
			out, more = out[:limit], true
		}
		return rows.Err()
	})
	return out, more, err
}

// SyncRefund forces a refund status inquiry (04 §4.5.2).
func (e *Engine) SyncRefund(ctx context.Context, s db.Scope, id string) (*RefundObject, error) {
	if err := e.inquireRefund(ctx, s, id); err != nil && !errors.Is(err, errNoInfo) {
		if errors.Is(err, ErrNotFound) {
			return nil, apierr.Missing("refund", id)
		}
		return nil, err
	}
	return e.GetRefund(ctx, s, id)
}

var errNoInfo = errors.New("provider gave no information")

// inquireRefund asks the provider for a refund's status.
func (e *Engine) inquireRefund(ctx context.Context, s db.Scope, id string) error {
	var ref sdk.RefundRef
	var connID string
	var status sdk.RefundState
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		r, err := loadRefund(ctx, tx, s, id)
		if err != nil {
			return err
		}
		att, err := loadAttempt(ctx, tx, s, r.AttemptID)
		if err != nil {
			return err
		}
		ref = sdk.RefundRef{RefundID: r.ID, ProviderReference: r.ProviderReference, ProviderRefundID: r.ProviderRefundID, Payment: refundRef(att, r.DuplicatePaymentID)}
		connID, status = r.ConnectionID, r.Status
		return mandateOf(ctx, tx, att, &ref.Payment)
	})
	if err != nil {
		return err
	}
	if sm.RefundTerminal(status) && status != sdk.RefundSucceeded {
		return nil
	}
	if status == sdk.RefundPending {
		return nil // not sent yet (the send path owns it)
	}
	c, err := e.Registry.Get(ctx, s, connID)
	if err != nil {
		return err
	}
	if c.Adapter == nil {
		return errNoInfo
	}
	sctx, call := startAdapterCall(ctx, c, "get_refund", tracing.String(tracing.AttrRefundID, id))
	cctx, cancel := context.WithTimeout(sctx, e.InquiryDeadline)
	obs, callErr := c.Adapter.Provider.GetRefund(cctx, e.Registry.SDKConn(c), ref)
	cancel()
	call.end(callErr)
	caps, _ := e.Registry.Capabilities(ctx, c)
	return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		r, err := loadRefund(ctx, tx, s, id)
		if err != nil {
			return err
		}
		p, err := loadPayment(ctx, tx, s, r.PaymentID, true)
		if err != nil {
			return err
		}
		if r, err = loadRefund(ctx, tx, s, id); err != nil {
			return err
		}
		r.StatusCheckCount++
		now := e.now()
		if callErr != nil {
			scheduleRefundCheck(r, now, false)
			if err := saveRefund(ctx, tx, r); err != nil {
				return err
			}
			return errNoInfo
		}
		if obs.NotFound {
			if r.Status != sdk.RefundUnknown {
				scheduleRefundCheck(r, now, false)
				return saveRefund(ctx, tx, r)
			}
			r.NotFoundCount++
			if r.FirstNotFoundAt == nil {
				r.FirstNotFoundAt = &now
			}
			var first time.Time
			if r.FirstNotFoundAt != nil {
				first = *r.FirstNotFoundAt
			}
			sent := r.CreatedAt
			if op, err := latestOp(ctx, tx, s, r.ID, opRefundCreate); err != nil {
				return err
			} else if op != nil && op.SentAt != nil {
				sent = *op.SentAt
			}
			if failover.NotFoundTrusted(sent, now, caps.Status.VisibilityDelay, r.NotFoundCount, first) {
				return e.applyRefund(ctx, tx, p, r, sdk.RefundObservation{State: sdk.RefundFailed, Source: sdk.SourceStatusInquiry,
					Failure: sdk.NewFailure(sdk.FailNotFoundAtProvider, "", "the provider has no record of this refund")})
			}
			scheduleRefundCheck(r, now, false)
			if r.NextStatusCheckAt != nil && r.NextStatusCheckAt.Sub(now) > 30*time.Second {
				t := now.Add(30 * time.Second)
				r.NextStatusCheckAt = &t
			}
			return saveRefund(ctx, tx, r)
		}
		r.NotFoundCount, r.FirstNotFoundAt = 0, nil
		if obs.Source == "" {
			obs.Source = sdk.SourceStatusInquiry
		}
		if obs.State == r.Status {
			scheduleRefundCheck(r, now, false)
		}
		return e.applyRefund(ctx, tx, p, r, obs)
	})
}

// moneyMovementAllowed refuses new refunds and captures on a fully disabled connection.
// disabled_for_new_payments stays usable for them (08 §8.1.4); status inquiries and inbound
// webhooks are never refused, so money already in flight is always resolved.
func moneyMovementAllowed(conn *registry.Conn) error {
	if conn.Adapter == nil {
		return apierr.New("connection_disabled", "the adapter of connection %s is not available", conn.ID)
	}
	if conn.Status == "disabled" {
		return apierr.New("connection_disabled", "connection %s is disabled; enable it (or set it to disabled_for_new_payments) to refund or capture", conn.ID)
	}
	return nil
}

// CancelRefund cancels a refund that has not been dispatched (03 §3.11 "pending → cancelled:
// merchant cancel before dispatch"). A refund waiting for a same-connection retry is still
// undispatched: such retries happen only after provably pre-processing failures (REQ-RFD-010).
// Once the provider call is in flight or has happened, the refund can no longer be cancelled.
// The reservation is released; no event is emitted (the catalogue has none for this, and the
// merchant receives the result synchronously).
func (e *Engine) CancelRefund(ctx context.Context, s db.Scope, id string) (*RefundObject, error) {
	var out RefundObject
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		r, err := loadRefund(ctx, tx, s, id)
		if err != nil {
			return err
		}
		// Lock order as everywhere else: payment, then refund.
		p, err := loadPayment(ctx, tx, s, r.PaymentID, true)
		if err != nil {
			return err
		}
		if r, err = loadRefund(ctx, tx, s, id); err != nil {
			return err
		}
		if r.Status == sdk.RefundCancelled {
			out = r.Object()
			return nil
		}
		if r.Status != sdk.RefundPending {
			return apierr.New("state_transition_invalid", "refund %s is %s; only refunds not yet sent to the provider can be cancelled", r.ID, r.Status)
		}
		op, err := latestOp(ctx, tx, s, r.ID, opRefundCreate)
		if err != nil {
			return err
		}
		if op != nil && op.Status != opPending {
			return apierr.New("state_transition_invalid", "refund %s is being sent to the provider and can no longer be cancelled", r.ID)
		}
		if op != nil {
			if err := finishOp(ctx, tx, op, opFailed, sdk.ReachNo, "cancelled by the merchant before dispatch", nil, e.now()); err != nil {
				return err
			}
		}
		if err := e.applyRefund(ctx, tx, p, r, sdk.RefundObservation{State: sdk.RefundCancelled, Source: sdk.SourceManual}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM jobs WHERE unique_key = $1 AND (claimed_until IS NULL OR claimed_until < now())`, "refund.send:"+r.ID); err != nil {
			return err
		}
		fresh, err := loadRefund(ctx, tx, s, id)
		if err != nil {
			return err
		}
		out = fresh.Object()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}
