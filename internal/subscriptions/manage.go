package subscriptions

import (
	"context"
	"net/url"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/payments"
)

// The customer's subscription page (manage_url, internal/checkout/subscription.go). Whoever has the
// link can open it: it shows no personal data, and takes no money by itself.

const (
	reasonCustomer = "requested_by_customer"
	pageCharges    = 24 // newest charges on the page
)

func (s *Service) manageURL(id string) string {
	if s.Engine.BaseURL == "" {
		return ""
	}
	return s.Engine.BaseURL + "/checkout/subscription/" + id + "?token=" + url.QueryEscape(s.Engine.PageToken(id))
}

// selfCancel is what "cancel" does for the customer: checkout.CancelLater keeps the period they paid
// for. With a failed payment it ends now, or that payment would be tried again. "" when there is
// nothing to cancel.
func selfCancel(x *sub) string {
	switch {
	case x.ended() || x.CancelAtPeriodEnd, x.Status == StatusActive && x.NextBillingAt == nil: // the last period is paid
		return ""
	case x.Status == StatusActive && x.Cycles > 0:
		return checkout.CancelLater
	}
	return checkout.CancelNow
}

func (s *Service) scopeOf(ctx context.Context, id string) (sc db.Scope, err error) {
	err = s.DB.System(ctx, func(tx db.Tx) error {
		return db.NotFound(tx.QueryRow(ctx, `SELECT tenant_id, environment FROM subscriptions WHERE id=$1`, id).Scan(&sc.TenantID, &sc.Environment))
	})
	return sc, err
}

// Subscription implements checkout.Subscriptions.
func (s *Service) Subscription(ctx context.Context, id string) (*checkout.Subscription, error) {
	sc, err := s.scopeOf(ctx, id)
	if err != nil {
		return nil, err
	}
	o, err := s.Get(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	t, err := s.Engine.Tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return nil, err
	}
	out := &checkout.Subscription{Scope: sc, Plan: o.PlanName, Status: o.Status, PauseReason: o.PauseReason, Amount: o.Amount, Currency: o.Currency,
		Frequency: o.Frequency, NextPayment: o.NextBillingAt.Std(), ApproveURL: o.CheckoutURL}
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		x, err := readSub(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		if err := x.loadCoupon(ctx, tx); err != nil {
			return err
		}
		if x.coupon != nil {
			out.Discount = x.coupon.Name
		}
		if x.CancelAtPeriodEnd && !x.ended() {
			out.EndsAt = x.NextBillingAt
		}
		if t.Settings.SelfCancelOn() {
			out.Cancel, out.CanKeep = selfCancel(x), x.CancelAtPeriodEnd && x.billing() && !x.closing() && x.CancelReason == reasonCustomer
		}
		list, err := charges(ctx, tx, x, `true`)
		if err != nil {
			return err
		}
		for i := len(list) - 1; i >= 0 && len(out.Charges) < pageCharges; i-- {
			c := s.show(x, list[i])
			v := checkout.SubscriptionCharge{Date: *c.PeriodStart.Std(), Amount: c.Amount, Status: c.Status,
				Uncertain: c.FailureCode == codeUncertain, RetryAt: c.NextAttemptAt.Std(), PayURL: c.PayURL}
			if c.Status == ChargePaid && c.PaymentID != "" { // one that a credit paid has no payment
				v.ReceiptURL = s.Engine.ReceiptURL(c.PaymentID)
			}
			out.Charges = append(out.Charges, v)
		}
		return nil
	})
	return out, err
}

// CustomerCancel implements checkout.Subscriptions. how is what the page offered: if that has changed,
// nothing happens and the page shows the new state.
func (s *Service) CustomerCancel(ctx context.Context, id, how string) error {
	return s.byCustomer(ctx, id, "subscription.cancelled", func(tx db.Tx, x *sub) (bool, error) {
		if how == "" || selfCancel(x) != how {
			return false, nil
		}
		x.CancelReason = reasonCustomer
		ends := s.now()
		if how == checkout.CancelNow {
			if err := s.end(ctx, tx, x, StatusCancelled, reasonCustomer); err != nil {
				return false, err
			}
		} else {
			x.CancelAtPeriodEnd, ends = true, *x.NextBillingAt
			if err := s.emit(ctx, tx, x, "subscription.updated"); err != nil {
				return false, err
			}
		}
		return true, s.mail(ctx, tx, x, notify.Subscription{Amount: x.Amount, EndsAt: &ends, Owed: max(x.PendingAmount, 0), ManageURL: s.manageURL(x.ID)})
	})
}

// CustomerKeep implements checkout.Subscriptions: it takes back the customer's own cancellation.
func (s *Service) CustomerKeep(ctx context.Context, id string) error {
	return s.byCustomer(ctx, id, "subscription.kept", func(tx db.Tx, x *sub) (bool, error) {
		if !x.CancelAtPeriodEnd || x.CancelReason != reasonCustomer || !x.billing() || x.closing() {
			return false, nil
		}
		x.CancelAtPeriodEnd, x.CancelReason = false, ""
		return true, s.emit(ctx, tx, x, "subscription.updated")
	})
}

// byCustomer does not record the customer's IP address: audit entries outlive an erasure.
func (s *Service) byCustomer(ctx context.Context, id, action string, fn func(tx db.Tx, x *sub) (bool, error)) error {
	sc, err := s.scopeOf(ctx, id)
	if err != nil {
		return err
	}
	t, err := s.Engine.Tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	if !t.Settings.SelfCancelOn() {
		return apierr.New("permission_denied", "customers cannot cancel their subscriptions here")
	}
	return s.locked(ctx, sc, id, func(tx db.Tx, x *sub, _ *payments.Mandate) error {
		changed, err := fn(tx, x)
		if err != nil || !changed {
			return err
		}
		_, err = audit.Write(ctx, tx, audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: audit.ActorSystem, Action: action,
			ObjectType: "subscription", ObjectID: id, Details: map[string]any{"by": "customer", "status": x.Status}})
		return err
	})
}
