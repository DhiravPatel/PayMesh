// Package subscriptions bills customers on a schedule through their mandates.
//
// A plan has an amount and a frequency. A subscription binds a customer and a mandate to a plan.
// Every billed period is one charge, and every charge is one or more debits: the first, and the
// retries after a debit failed. A debit is written to subscription_debits before it is sent and
// carries a fixed order id that is never reused, so a crash or a second worker cannot debit the
// customer twice. A new debit starts only after the previous one definitely failed.
//
// Lock order: payment or mandate row, then subscription row. A subscription's charges and debits
// are only changed with the subscription row locked.
package subscriptions

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Subscription states.
const (
	StatusIncomplete = "incomplete" // the customer has not approved the mandate yet
	StatusActive     = "active"
	StatusPastDue    = "past_due" // a debit failed and is tried again
	StatusUnpaid     = "unpaid"   // every try failed: billing is stopped
	StatusPaused     = "paused"
	StatusCancelled  = "cancelled"
	StatusCompleted  = "completed" // total_cycles are settled
)

// Charge states.
const (
	ChargeProcessing = "processing"
	ChargeRetrying   = "retrying"
	ChargePaid       = "paid"
	ChargeUnpaid     = "unpaid"
	ChargeVoid       = "void"
)

// Service is the subscriptions service and API module.
type Service struct {
	DB     *db.DB
	Engine *payments.Engine
	Mail   *notify.Mailer // may be nil
	Log    *slog.Logger
	Now    func() time.Time // tests

	// refundControls holds credit refunds to the refund limits of the caller (api.RefundMaker).
	refundControls func(r *http.Request, rp *payments.RefundParams) error
}

// New returns the service and installs its hooks on the engine.
func New(d *db.DB, e *payments.Engine, mail *notify.Mailer, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{DB: d, Engine: e, Mail: mail, Log: log.With("component", "subscriptions")}
	e.DebitHook, e.MandateHook = s.onDebit, s.onMandate
	return s
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Plan is a plans row and its API representation.
type Plan struct {
	ID          string            `json:"id"`
	Object      string            `json:"object"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Amount      int64             `json:"amount"`
	Currency    string            `json:"currency"`
	Frequency   string            `json:"frequency"`
	TrialDays   int               `json:"trial_days"`
	Active      bool              `json:"active"`
	Metadata    map[string]string `json:"metadata"`
	Livemode    bool              `json:"livemode"`
	CreatedAt   stamp.Time        `json:"created_at"`
}

const planCols = `id, environment, name, coalesce(description,''), amount, currency, frequency, trial_days, active, metadata, created_at`

func scanPlan(row pgx.Row) (*Plan, error) {
	p := Plan{Object: "plan"}
	var env string
	var meta []byte
	if err := row.Scan(&p.ID, &env, &p.Name, &p.Description, &p.Amount, &p.Currency, &p.Frequency, &p.TrialDays, &p.Active, &meta, &p.CreatedAt); err != nil {
		return nil, db.NotFound(err)
	}
	p.Livemode, p.Metadata = env == "live", metadata(meta)
	return &p, nil
}

func metadata(b []byte) map[string]string {
	m := map[string]string{}
	_ = json.Unmarshal(b, &m)
	if m == nil {
		m = map[string]string{}
	}
	return m
}

// sub is a subscriptions row.
type sub struct {
	ID, TenantID, Environment     string
	CustomerID, PlanID, MandateID string
	OwnsMandate                   bool
	BankCycles                    bool // see closesCycle
	Status                        string
	Amount                        int64
	Currency, Frequency, Timezone string
	StartAt                       *time.Time
	TrialDays                     int
	AnchorAt                      *time.Time
	NextPeriod                    int
	NextBillingAt                 *time.Time
	PeriodStart, PeriodEnd        *time.Time
	TotalCycles                   *int
	Cycles                        int
	CancelAtPeriodEnd             bool
	CancelledAt                   *time.Time
	CancelReason, PauseReason     string
	Notify                        bool
	EmailedAt                     *time.Time
	NextRunAt                     *time.Time
	Metadata                      map[string]string
	Version                       int
	CreatedAt, UpdatedAt          time.Time
	PlanName                      string // join
	// PendingAmount and PendingLines wait for the next payment (prorate.go).
	PendingAmount int64
	PendingLines  []Line
	// PeriodAmount and PeriodPlan are what the running period is paid at (nil: x.Amount, x.PlanName).
	PeriodAmount *int64
	PeriodPlan   string
	// PeriodFrequency is the frequency the running period was billed at (empty: Frequency).
	PeriodFrequency string
	// CouponID reduces the next payments; CouponLeft is how many (nil: all). See coupons.go.
	CouponID   string
	CouponLeft *int
	coupon     *Coupon // loaded on demand
	// MRR is what the subscription contributed to monthly recurring revenue when last saved (mrr.go).
	MRR int64
	// mrrMove is the movement this transaction wrote for x, from mrrBase, the MRR before it (mrr.go).
	mrrMove string
	mrrBase int64

	// TransferPlan splits each payment once it is captured; a payment takes the plan of when it starts.
	TransferPlan []payments.PlanItem

	// PendingMandateID replaces MandateID once the customer approves it, until PendingUntil;
	// PendingOwns: PayMesh created it for the move (mandatechange.go).
	PendingMandateID string
	PendingOwns      bool
	PendingUntil     *time.Time

	// CreditRefunded is what refunds paid back of the credit of an ended subscription (credit.go; not stored).
	CreditRefunded int64

	hold *time.Time // the billing job does not look at it earlier (not stored)
}

func (x *sub) scope() db.Scope { return db.Scope{TenantID: x.TenantID, Environment: x.Environment} }

func (x *sub) ended() bool { return x.Status == StatusCancelled || x.Status == StatusCompleted }

// billing reports whether new periods are billed.
func (x *sub) billing() bool { return x.Status == StatusActive || x.Status == StatusPastDue }

const subCols = `s.id, s.tenant_id, s.environment, s.customer_id, s.plan_id, s.mandate_id, s.owns_mandate, s.bank_cycles, s.status, s.amount, s.currency,
	s.frequency, s.timezone, s.start_at, s.trial_days, s.anchor_at, s.next_period, s.next_billing_at, s.current_period_start, s.current_period_end,
	s.total_cycles, s.cycles, s.cancel_at_period_end, s.cancelled_at, coalesce(s.cancellation_reason,''), coalesce(s.pause_reason,''),
	s.notify_customer, s.emailed_at, s.next_run_at, s.metadata, s.version, s.created_at, s.updated_at, p.name, s.pending_amount, s.pending_lines, s.period_amount, coalesce(s.period_plan,''),
	coalesce(s.coupon_id,''), s.coupon_periods_left, s.mrr, s.transfer_plan, coalesce(s.pending_mandate_id,''), s.pending_owns_mandate, s.pending_mandate_until, coalesce(s.period_frequency,''),
	CASE WHEN s.status IN ('cancelled','completed') AND s.pending_amount < 0 THEN ` + creditRefundedSQL + ` ELSE 0 END`

const subFrom = ` FROM subscriptions s JOIN plans p ON p.id = s.plan_id AND p.tenant_id = s.tenant_id `

func scanSub(row pgx.Row) (*sub, error) {
	var x sub
	var meta, pending, plan []byte
	if err := row.Scan(&x.ID, &x.TenantID, &x.Environment, &x.CustomerID, &x.PlanID, &x.MandateID, &x.OwnsMandate, &x.BankCycles, &x.Status, &x.Amount, &x.Currency,
		&x.Frequency, &x.Timezone, &x.StartAt, &x.TrialDays, &x.AnchorAt, &x.NextPeriod, &x.NextBillingAt, &x.PeriodStart, &x.PeriodEnd,
		&x.TotalCycles, &x.Cycles, &x.CancelAtPeriodEnd, &x.CancelledAt, &x.CancelReason, &x.PauseReason,
		&x.Notify, &x.EmailedAt, &x.NextRunAt, &meta, &x.Version, &x.CreatedAt, &x.UpdatedAt, &x.PlanName, &x.PendingAmount, &pending, &x.PeriodAmount, &x.PeriodPlan, &x.CouponID, &x.CouponLeft, &x.MRR, &plan,
		&x.PendingMandateID, &x.PendingOwns, &x.PendingUntil, &x.PeriodFrequency, &x.CreditRefunded); err != nil {
		return nil, db.NotFound(err)
	}
	if err := json.Unmarshal(pending, &x.PendingLines); err != nil {
		return nil, err
	}
	if len(plan) > 0 {
		if err := json.Unmarshal(plan, &x.TransferPlan); err != nil {
			return nil, err
		}
	}
	x.Metadata = metadata(meta)
	return &x, nil
}

// lockSub loads a subscription and locks its row.
func lockSub(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*sub, error) {
	return scanSub(tx.QueryRow(ctx, `SELECT `+subCols+subFrom+`WHERE s.id = $1 AND s.tenant_id = $2 AND s.environment = $3 FOR UPDATE OF s`,
		id, sc.TenantID, sc.Environment))
}

func readSub(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*sub, error) {
	return scanSub(tx.QueryRow(ctx, `SELECT `+subCols+subFrom+`WHERE s.id = $1 AND s.tenant_id = $2 AND s.environment = $3`,
		id, sc.TenantID, sc.Environment))
}

// save writes the subscription and, in the same step, when the billing job looks at it next: its
// next billing date or the next retry of a charge, whichever is first.
func (s *Service) save(ctx context.Context, tx db.Tx, x *sub) error {
	x.NextRunAt = nil
	earliest := func(t *time.Time) {
		if t != nil && (x.NextRunAt == nil || t.Before(*x.NextRunAt)) {
			x.NextRunAt = t
		}
	}
	if x.Status == StatusIncomplete {
		t := x.CreatedAt.Add(approvalWindow)
		earliest(&t)
	}
	if x.billing() || x.Status == StatusPaused && x.CancelAtPeriodEnd {
		earliest(x.NextBillingAt)
	}
	earliest(x.PendingUntil) // the move to another mandate runs out
	if x.Status != StatusPaused {
		var t *time.Time
		if err := tx.QueryRow(ctx, `SELECT min(next_attempt_at) FROM subscription_charges WHERE subscription_id = $1 AND tenant_id = $2
			AND (status <> 'retrying' OR $3)`, x.ID, x.TenantID, x.Status != StatusUnpaid).Scan(&t); err != nil {
			return err
		}
		earliest(t)
	}
	if x.NextRunAt != nil && x.hold != nil && x.NextRunAt.Before(*x.hold) {
		x.NextRunAt = x.hold
	}
	if err := s.trackMRR(ctx, tx, x); err != nil {
		return err
	}
	x.Version++
	tag, err := tx.Exec(ctx, `UPDATE subscriptions SET plan_id=$3, status=$4, amount=$5, anchor_at=$6, next_period=$7, next_billing_at=$8,
		current_period_start=$9, current_period_end=$10, cycles=$11, cancel_at_period_end=$12, cancelled_at=$13, cancellation_reason=NULLIF($14,''),
		pause_reason=NULLIF($15,''), emailed_at=$16, next_run_at=$17, metadata=$18, version=$19, total_cycles=$20, pending_amount=$21, pending_lines=$22, period_amount=$23,
		period_plan=NULLIF($24,''), coupon_id=NULLIF($25,''), coupon_periods_left=$26, mrr=$27, transfer_plan=$28,
		mandate_id=$29, owns_mandate=$30, bank_cycles=$31, pending_mandate_id=NULLIF($32,''), pending_owns_mandate=$33, pending_mandate_until=$34,
		frequency=$35, period_frequency=NULLIF($36,'')
		WHERE id=$1 AND tenant_id=$2`, x.ID, x.TenantID, x.PlanID, x.Status, x.Amount, x.AnchorAt, x.NextPeriod, x.NextBillingAt, x.PeriodStart,
		x.PeriodEnd, x.Cycles, x.CancelAtPeriodEnd, x.CancelledAt, x.CancelReason, x.PauseReason, x.EmailedAt, x.NextRunAt,
		mustJSON(x.Metadata), x.Version, x.TotalCycles, x.PendingAmount, mustJSON(nonNilLines(x.PendingLines)), x.PeriodAmount, x.PeriodPlan,
		x.CouponID, x.CouponLeft, x.MRR, planJSON(x.TransferPlan), x.MandateID, x.OwnsMandate, x.BankCycles, x.PendingMandateID, x.PendingOwns, x.PendingUntil,
		x.Frequency, x.PeriodFrequency)
	if err == nil && tag.RowsAffected() != 1 {
		err = errors.New("subscription row not found")
	}
	return err
}

// emit saves the subscription and sends an event about it.
func (s *Service) emit(ctx context.Context, tx db.Tx, x *sub, typ string) error {
	if err := s.save(ctx, tx, x); err != nil {
		return err
	}
	fresh, err := readSub(ctx, tx, x.scope(), x.ID) // plan_name, updated_at
	if err != nil {
		return err
	}
	_, err = outbox.Emit(ctx, tx, x.scope(), outbox.Event{Type: typ, ObjectType: "subscription", ObjectID: x.ID,
		Sequence: int64(x.Version), Object: fresh.object("")})
	return err
}

// setStatus moves the subscription to a status; nothing happens when it already has it, except
// that the other changes of x are saved.
func (s *Service) setStatus(ctx context.Context, tx db.Tx, x *sub, status string) error {
	if x.Status == status {
		return s.save(ctx, tx, x)
	}
	x.Status = status
	return s.emit(ctx, tx, x, statusEvents[status])
}

var statusEvents = map[string]string{StatusActive: "subscription.active", StatusPastDue: "subscription.past_due",
	StatusUnpaid: "subscription.unpaid", StatusPaused: "subscription.paused", StatusCancelled: "subscription.cancelled",
	StatusCompleted: "subscription.completed"}

// Object is the subscription representation.
type Object struct {
	ID                 string            `json:"id"`
	Object             string            `json:"object"`
	CustomerID         string            `json:"customer_id"`
	PlanID             string            `json:"plan_id"`
	PlanName           string            `json:"plan_name"`
	MandateID          string            `json:"mandate_id"`
	Status             string            `json:"status"`
	Amount             int64             `json:"amount"`
	Currency           string            `json:"currency"`
	Frequency          string            `json:"frequency"`
	StartAt            *stamp.Time       `json:"start_at,omitempty"`
	TrialDays          int               `json:"trial_days"`
	CurrentPeriodStart *stamp.Time       `json:"current_period_start,omitempty"`
	CurrentPeriodEnd   *stamp.Time       `json:"current_period_end,omitempty"`
	NextBillingAt      *stamp.Time       `json:"next_billing_at,omitempty"`
	TotalCycles        *int              `json:"total_cycles,omitempty"`
	Cycles             int               `json:"cycles"`
	CancelAtPeriodEnd  bool              `json:"cancel_at_period_end"`
	CancelledAt        *stamp.Time       `json:"cancelled_at,omitempty"`
	CancellationReason string            `json:"cancellation_reason,omitempty"`
	PauseReason        string            `json:"pause_reason,omitempty"`
	NotifyCustomer     bool              `json:"notify_customer"`
	CheckoutURL        string            `json:"checkout_url,omitempty"` // where the customer approves the mandate
	ManageURL          string            `json:"manage_url,omitempty"`   // the customer's page
	Metadata           map[string]string `json:"metadata"`
	// PendingAmount is added to the next payment (a credit when negative); PendingLines say why.
	PendingAmount int64  `json:"pending_amount"`
	PendingLines  []Line `json:"pending_lines"`
	// RefundableCredit is the credit of an ended subscription not refunded yet (credit.go); 0 otherwise.
	RefundableCredit int64 `json:"refundable_credit"`
	// CouponID reduces the next payments: CouponPeriodsLeft of them, or all when it is absent.
	CouponID          string     `json:"coupon_id,omitempty"`
	CouponPeriodsLeft *int       `json:"coupon_periods_left,omitempty"`
	Livemode          bool       `json:"livemode"`
	CreatedAt         stamp.Time `json:"created_at"`
	UpdatedAt         stamp.Time `json:"updated_at"`
	// Transfers splits each payment once it is captured (a split plan), by percent.
	Transfers []payments.PlanItem `json:"transfers,omitempty"`
	// PendingMandate is the mandate the subscription moves to once the customer approves it.
	PendingMandate *PendingMandate `json:"pending_mandate,omitempty"`
}

// PendingMandate is a mandate a subscription moves to (POST /v1/subscriptions/{id}/mandate_change).
type PendingMandate struct {
	ID string `json:"id"`
	// ApproveBy: the move is given up when the customer has not approved it by then.
	ApproveBy stamp.Time `json:"approve_by"`
	// CheckoutURL is where the customer approves it (on reads, not in events).
	CheckoutURL string `json:"checkout_url,omitempty"`
}

func nonNilLines(l []Line) []Line {
	if l == nil {
		return []Line{}
	}
	return l
}

func (x *sub) object(checkoutURL string) Object {
	o := Object{ID: x.ID, Object: "subscription", CustomerID: x.CustomerID, PlanID: x.PlanID, PlanName: x.PlanName, MandateID: x.MandateID,
		Status: x.Status, Amount: x.Amount, Currency: strings.TrimSpace(x.Currency), Frequency: x.Frequency, StartAt: stamp.Ptr(x.StartAt),
		TrialDays: x.TrialDays, CurrentPeriodStart: stamp.Ptr(x.PeriodStart), CurrentPeriodEnd: stamp.Ptr(x.PeriodEnd),
		TotalCycles: x.TotalCycles, Cycles: x.Cycles, CancelAtPeriodEnd: x.CancelAtPeriodEnd, CancelledAt: stamp.Ptr(x.CancelledAt),
		CancellationReason: x.CancelReason, PauseReason: x.PauseReason, NotifyCustomer: x.Notify, CheckoutURL: checkoutURL,
		Metadata: x.Metadata, PendingAmount: x.PendingAmount, PendingLines: nonNilLines(x.PendingLines), CouponID: x.CouponID, CouponPeriodsLeft: x.CouponLeft, Livemode: x.Environment == "live",
		CreatedAt: stamp.At(x.CreatedAt), UpdatedAt: stamp.At(x.UpdatedAt), Transfers: x.TransferPlan}
	o.RefundableCredit = x.refundableCredit()
	if x.PendingMandateID != "" && x.PendingUntil != nil {
		o.PendingMandate = &PendingMandate{ID: x.PendingMandateID, ApproveBy: stamp.At(*x.PendingUntil)}
	}
	if x.billing() && !x.CancelAtPeriodEnd {
		o.NextBillingAt = stamp.Ptr(x.NextBillingAt)
	}
	return o
}

// Charge is a subscription_charges row and its API representation.
type Charge struct {
	ID                 string      `json:"id"`
	Object             string      `json:"object"`
	SubscriptionID     string      `json:"subscription_id"`
	PlanID             string      `json:"plan_id"`
	Cycle              int         `json:"cycle"`
	PeriodStart        stamp.Time  `json:"period_start"`
	PeriodEnd          stamp.Time  `json:"period_end"`
	Amount             int64       `json:"amount"`
	Currency           string      `json:"currency"`
	Lines              []Line      `json:"lines"`
	Status             string      `json:"status"`
	Attempts           int         `json:"attempts"`
	NextAttemptAt      *stamp.Time `json:"next_attempt_at,omitempty"`
	PaymentID          string      `json:"payment_id,omitempty"`
	DuplicatePaymentID string      `json:"duplicate_payment_id,omitempty"`
	FailureCode        string      `json:"failure_code,omitempty"`
	FailureMessage     string      `json:"failure_message,omitempty"`
	PaidAt             *stamp.Time `json:"paid_at,omitempty"`
	PayURL             string      `json:"pay_url,omitempty"` // where the customer can pay it themselves
	Livemode           bool        `json:"livemode"`
	CreatedAt          stamp.Time  `json:"created_at"`

	payToken    string
	nextAttempt *time.Time // next_attempt_at; also set while a debit is being sent
	version     int
}

const chargeCols = `id, environment, subscription_id, plan_id, cycle, period_start, period_end, amount, currency, status, attempts, next_attempt_at,
	coalesce(payment_id,''), coalesce(duplicate_payment_id,''), coalesce(failure_code,''), coalesce(failure_message,''), paid_at, created_at, version, coalesce(pay_token,''), lines`

func scanCharge(row pgx.Row) (*Charge, error) {
	c := Charge{Object: "subscription_charge"}
	var env string
	var paid *time.Time
	var lines []byte
	if err := row.Scan(&c.ID, &env, &c.SubscriptionID, &c.PlanID, &c.Cycle, &c.PeriodStart, &c.PeriodEnd, &c.Amount, &c.Currency, &c.Status,
		&c.Attempts, &c.nextAttempt, &c.PaymentID, &c.DuplicatePaymentID, &c.FailureCode, &c.FailureMessage, &paid, &c.CreatedAt, &c.version, &c.payToken, &lines); err != nil {
		return nil, db.NotFound(err)
	}
	if err := json.Unmarshal(lines, &c.Lines); err != nil {
		return nil, err
	}
	c.Lines = nonNilLines(c.Lines)
	c.Livemode, c.PaidAt = env == "live", stamp.Ptr(paid)
	c.render()
	return &c, nil
}

func (c *Charge) render() {
	c.NextAttemptAt = nil
	if c.Status == ChargeRetrying {
		c.NextAttemptAt = stamp.Ptr(c.nextAttempt)
	}
}

func saveCharge(ctx context.Context, tx db.Tx, sc db.Scope, c *Charge) error {
	c.version++
	c.render()
	_, err := tx.Exec(ctx, `UPDATE subscription_charges SET status=$3, attempts=$4, next_attempt_at=$5, payment_id=NULLIF($6,''),
		duplicate_payment_id=NULLIF($7,''), failure_code=NULLIF($8,''), failure_message=NULLIF($9,''), paid_at=$10, version=$11, pay_token=NULLIF($12,'')
		WHERE id=$1 AND tenant_id=$2`, c.ID, sc.TenantID, c.Status, c.Attempts, c.nextAttempt, c.PaymentID, c.DuplicatePaymentID,
		c.FailureCode, c.FailureMessage, c.PaidAt.Std(), c.version, c.payToken)
	return err
}

// emitCharge saves the charge and sends an event about it.
func (s *Service) emitCharge(ctx context.Context, tx db.Tx, x *sub, c *Charge, typ string) error {
	sc := x.scope()
	if err := saveCharge(ctx, tx, sc, c); err != nil {
		return err
	}
	_, err := outbox.Emit(ctx, tx, sc, outbox.Event{Type: typ, ObjectType: "subscription_charge", ObjectID: c.ID,
		Sequence: int64(c.version), Object: s.show(x, c)})
	return err
}

// charges loads the subscription's charges matching cond, oldest first.
func charges(ctx context.Context, tx db.Tx, x *sub, cond string, args ...any) ([]*Charge, error) {
	rows, err := tx.Query(ctx, `SELECT `+chargeCols+` FROM subscription_charges WHERE subscription_id = $1 AND tenant_id = $2 AND `+cond+` ORDER BY cycle`,
		append([]any{x.ID, x.TenantID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Charge
	for rows.Next() {
		c, err := scanCharge(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// planJSON stores a split plan, NULL without one.
func planJSON(p []payments.PlanItem) any {
	if len(p) == 0 {
		return nil
	}
	return mustJSON(p)
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
