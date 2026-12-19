package checkout

import (
	"context"
	"net/http"
	"net/url"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
)

// What a customer can do with a subscription charge.
const (
	ChargeOpen   = "open"
	ChargeBusy   = "busy" // a debit is under way, or its result is not known
	ChargePaid   = "paid"
	ChargeClosed = "closed"
)

// Charge is a failed subscription charge the customer can pay through its link.
type Charge struct {
	ID          string
	Scope       db.Scope
	State       string
	PaymentID   string // open: the payment the customer has already started
	CustomerID  string
	Amount      int64
	Currency    string
	Description string
	Metadata    map[string]string
	Transfers   []payments.PlanItem // the subscription's split plan
}

// Charges is implemented by the subscriptions package.
type Charges interface {
	// ChargeByToken finds a charge by the token of its link (db.ErrNotFound).
	ChargeByToken(ctx context.Context, token string) (*Charge, error)
	// ChargeOpen reports whether the customer may start paying the charge.
	ChargeOpen(ctx context.Context, tx db.Tx, sc db.Scope, id string) (bool, error)
	// ClaimCharge is ChargeOpen under the subscription's lock. The caller links the payment to
	// the checkout session in the same transaction, which keeps the charge from being debited.
	ClaimCharge(ctx context.Context, tx db.Tx, sc db.Scope, id string) (bool, error)
	// OnChargePayment takes the state of a customer's payment.
	OnChargePayment(ctx context.Context, tx db.Tx, id string, p *payments.Payment) error
}

func errChargeClosed() error {
	return apierr.New("checkout_session_closed", "this payment is no longer due, or a debit for it is under way")
}

// chargeByToken finds the charge of a /pay/ link and explains when it cannot be paid.
func (s *Service) chargeByToken(ctx context.Context, token string) (*Charge, error) {
	if s.Charges == nil || !linkTokenRe.MatchString(token) {
		return nil, db.ErrNotFound
	}
	c, err := s.Charges.ChargeByToken(ctx, token)
	if err != nil {
		return nil, err
	}
	switch c.State {
	case ChargeOpen:
		return c, nil
	case ChargeBusy:
		return nil, &pageError{status: http.StatusConflict, heading: "Your payment is being processed",
			message: "An automatic payment is under way, or your bank has not confirmed it yet. Please do not pay again."}
	case ChargePaid:
		return nil, &pageError{status: http.StatusGone, heading: "This payment is already paid", message: "Thank you. There is nothing left to pay here."}
	}
	return nil, &pageError{status: http.StatusGone, heading: "This payment is no longer due", message: "Please contact the merchant if you have a question."}
}

// startCharge opens a checkout session for a charge, or returns the page of the payment the
// customer has already started.
func (s *Service) startCharge(ctx context.Context, token string) (*SessionObject, string, error) {
	c, err := s.chargeByToken(ctx, token)
	if err != nil {
		return nil, "", err
	}
	if c.PaymentID != "" {
		return nil, s.baseURL + "/checkout/pay/" + c.PaymentID + "?token=" + url.QueryEscape(s.engine.PageToken(c.PaymentID)), nil
	}
	// One order id for all sessions of the charge: only one of them can have a payment.
	o, err := s.CreateSession(ctx, c.Scope, CreateSessionParams{Amount: c.Amount, Currency: c.Currency, OrderID: c.ID + "-pay",
		Description: c.Description, Customer: &CustomerInput{ID: c.CustomerID}, Metadata: c.Metadata, Transfers: c.Transfers, chargeID: c.ID})
	if ae, ok := apierr.As(err); ok && ae.Status() < http.StatusInternalServerError {
		// A second tab started paying just now, or the customer or currency was removed.
		s.log.Warn("subscription charge cannot be paid", "charge_id", c.ID, "error", err)
		return nil, "", &pageError{status: http.StatusConflict, heading: "You cannot pay here right now",
			message: "If you have just paid, please do not pay again. Otherwise open the link again in a moment, or contact the merchant."}
	}
	return o, "", err
}
