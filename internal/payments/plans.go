package payments

import (
	"context"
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

// Plans checks and keeps split plans. Implemented by internal/transfers.
type Plans interface {
	// CheckPlan validates a plan for payments of amount (the least a payment can be; 0 when unknown) in a
	// currency and returns the connection its recipients belong to, where such payments must be captured.
	// percentOnly refuses fixed amounts (payments whose amount varies). strict also refuses disabled
	// recipients: a customer's payment is never refused for its plan, which fails later instead.
	CheckPlan(ctx context.Context, sc db.Scope, items []PlanItem, amount int64, currency string, percentOnly, strict bool) (connectionID string, err error)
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
	if p.MandateID != "" || p.Mandate != nil {
		return apierr.Invalid("transfers", "a mandate payment cannot be split")
	}
	connID, err := e.Plans.CheckPlan(ctx, s, p.TransferPlan, p.Amount, p.Currency, false, p.CheckoutSessionID == "")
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
