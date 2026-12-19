package payments

import (
	"context"
	"math"
	"slices"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
)

// PlanItem is one transfer of a split plan: made automatically once the payment is captured
// (internal/transfers carries plans out).
type PlanItem struct {
	RecipientID string `json:"recipient_id"`
	// Amount in minor units, or Percent of the captured amount (up to two decimals, rounded down to the
	// minor unit). Exactly one of them.
	Amount  int64   `json:"amount,omitempty"`
	Percent float64 `json:"percent,omitempty"`
	OnHold  bool    `json:"on_hold,omitempty"`
	// HoldDays releases a held transfer after this many days; 0 holds it until released.
	HoldDays    int    `json:"hold_days,omitempty"`
	Description string `json:"description,omitempty"`
}

// Bps is a percentage in hundredths of a percent; ok when it has at most two decimals.
func Bps(percent float64) (n int64, ok bool) {
	v := percent * 100
	r := math.Round(v)
	return int64(r), math.Abs(v-r) < 1e-6 && r > 0 && r <= 10000
}

// ShareOf is bps hundredths of a percent of amount, rounded down; amount * bps would overflow for the
// largest amounts (10^15 minor units).
func ShareOf(amount, bps int64) int64 {
	return amount/10000*bps + amount%10000*bps/10000
}

// Of is what the transfer of it comes to for a payment of amount.
func (it PlanItem) Of(amount int64) int64 {
	if it.Percent == 0 {
		return it.Amount
	}
	b, _ := Bps(it.Percent)
	return ShareOf(amount, b)
}

// PlanCheck describes the payments a plan is for.
type PlanCheck struct {
	Amount      int64 // the least a payment can be; 0 when unknown
	Currency    string
	PercentOnly bool // the amount varies: fixed amounts are refused
	Mandate     bool // they are debits of a mandate
	// InUse accepts recipients and a connection disabled since the plan was set.
	InUse bool
	// Lenient only finds the connection: a customer's payment is never refused for its plan, which fails
	// later instead.
	Lenient bool
}

// Plans checks and keeps split plans. Implemented by internal/transfers.
type Plans interface {
	// CheckPlan validates a plan for the payments c describes and returns the connection its recipients
	// belong to, where such payments must be captured.
	CheckPlan(ctx context.Context, sc db.Scope, items []PlanItem, c PlanCheck) (connectionID string, err error)
	// SavePlan keeps the plan of a new payment, in its transaction.
	SavePlan(ctx context.Context, tx db.Tx, sc db.Scope, paymentID string, items []PlanItem) error
	// ReopenPlan makes a plan skipped while its payment looked failed (or was not captured in time) due again,
	// in the transaction that records the payment's success: a late success is split too.
	ReopenPlan(ctx context.Context, tx db.Tx, sc db.Scope, paymentID string) error
	// SaveRefundReversal keeps, in the transaction creating a refund, that the refund takes the payment's
	// transfers back in proportion once it has succeeded; it refuses a payment without transfers to reverse.
	SaveRefundReversal(ctx context.Context, tx db.Tx, sc db.Scope, paymentID, refundID string) error
	// RefundSettled makes a refund's pending reversal due, in the transaction recording the refund's end.
	RefundSettled(ctx context.Context, tx db.Tx, sc db.Scope, refundID string) error
	// CarryOutRefundReversal reverses a refund's transfers now if it has succeeded (best effort; the job
	// does it otherwise).
	CarryOutRefundReversal(ctx context.Context, sc db.Scope, refundID string)
}

// pinPlan checks a payment's split plan and routes the payment to its recipients' connection: transfers
// are made at the connection that captured the money. A payment from a checkout session (whose plan was
// checked when the session or its link was made) is not refused for a recipient disabled since.
func (e *Engine) pinPlan(ctx context.Context, s db.Scope, p *CreateParams) error {
	if len(p.TransferPlan) == 0 {
		return nil
	}
	if e.Plans == nil {
		return apierr.Invalid("transfers", "this server does not make transfers")
	}
	if p.PlanChecked {
		return nil // what changed since it was set fails the plan, never the payment
	}
	if p.MandateID != "" { // bound to the mandate's connection already
		return e.CheckMandatePlan(ctx, s, p.TransferPlan, p.MandateConnection, PlanCheck{Amount: p.Amount, Currency: p.Currency})
	}
	if p.Mandate != nil {
		return apierr.Invalid("transfers", "a payment that sets up a mandate cannot be split")
	}
	connID, err := e.Plans.CheckPlan(ctx, s, p.TransferPlan, PlanCheck{Amount: p.Amount, Currency: p.Currency, Lenient: p.CheckoutSessionID != ""})
	if err != nil {
		return err
	}
	if r := p.Routing; r != nil {
		if r.ConnectionID != "" && r.ConnectionID != connID {
			return apierr.Invalid("routing.connection_id", "a split payment is captured at its recipients' connection (%s)", connID)
		}
		if slices.Contains(r.Exclude, connID) {
			return apierr.Invalid("routing.exclude", "a split payment is captured at its recipients' connection (%s)", connID)
		}
		pinned := *r
		pinned.ConnectionID = connID
		p.Routing = &pinned
		return nil
	}
	p.Routing = &RoutingOverride{ConnectionID: connID}
	return nil
}

// CheckMandatePlan checks the split plan of debits of a mandate at connection connID: they are captured
// there, so the plan's recipients must belong to it.
func (e *Engine) CheckMandatePlan(ctx context.Context, s db.Scope, items []PlanItem, connID string, c PlanCheck) error {
	if e.Plans == nil {
		return apierr.Invalid("transfers", "this server does not make transfers")
	}
	if connID == "" {
		return apierr.Invalid("transfers", "the mandate is not set up at a provider connection yet")
	}
	c.Mandate = true
	at, err := e.Plans.CheckPlan(ctx, s, items, c)
	if err != nil {
		return err
	}
	if at != connID {
		return apierr.Invalid("transfers", "the mandate is debited at connection %s, but the recipients belong to %s", connID, at)
	}
	return nil
}
