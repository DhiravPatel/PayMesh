package subscriptions

import (
	"context"
	"net/http"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
)

// creditRefundedSQL is what refunds paid back of the credit of subscription s. A refund that failed,
// was cancelled or was reversed does not count: that part of the credit can be refunded again.
const creditRefundedSQL = `(SELECT coalesce(sum(c.amount),0) FROM subscription_credit_refunds c
	JOIN refunds r ON r.id = c.refund_id AND r.tenant_id = c.tenant_id
	WHERE c.subscription_id = s.id AND c.tenant_id = s.tenant_id AND r.status NOT IN ('failed','cancelled') AND NOT r.reversed)`

// refundableCredit is the credit an ended subscription had left that is not refunded yet.
func (x *sub) refundableCredit() int64 {
	if !x.ended() || x.PendingAmount >= 0 {
		return 0
	}
	return max(0, -x.PendingAmount-x.CreditRefunded)
}

// SetRefundControls implements api.RefundMaker: credit refunds are held to the limits of POST /v1/refunds.
func (s *Service) SetRefundControls(f func(r *http.Request, rp *payments.RefundParams) error) {
	s.refundControls = f
}

type creditRefundRequest struct {
	Amount *int64 `json:"amount"`
	Reason string `json:"reason"`
}

// CreditRefund is the answer of POST /v1/subscriptions/{id}/refund_credit.
type CreditRefund struct {
	Object           string                   `json:"object"`
	SubscriptionID   string                   `json:"subscription_id"`
	Amount           int64                    `json:"amount"`
	Currency         string                   `json:"currency"`
	Refunds          []*payments.RefundObject `json:"refunds"`
	RefundableCredit int64                    `json:"refundable_credit"`
}

// refundCredit pays back the credit an ended subscription had left, by refunding its paid charges,
// newest first, each as far as it can be refunded. Each refund is its own transaction and checks,
// under the subscription's lock, that it stays within the credit not refunded yet, so concurrent or
// repeated requests never refund more than the credit.
func (s *Service) refundCredit(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeRefundsWrite); err != nil {
		return err
	}
	if s.refundControls == nil {
		return apierr.New("permission_denied", "this server does not refund credits")
	}
	id, err := httpx.IDParam(r, "id", ids.Subscription)
	if err != nil {
		return err
	}
	var req creditRefundRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Amount != nil && *req.Amount <= 0 {
		return apierr.Param("amount_invalid", "amount", "amount must be a positive integer in minor units")
	}
	if req.Reason == "" {
		req.Reason = "requested_by_customer"
	}
	base := payments.RefundParams{Reason: req.Reason}
	if err := payments.CheckRefund(base); err != nil {
		return err
	}
	if err := s.refundControls(r, &base); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var x *sub
	var paymentIDs []string
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		if x, err = readSub(ctx, tx, sc, id); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT payment_id FROM subscription_charges WHERE subscription_id=$1 AND tenant_id=$2 AND environment=$3
			AND status='paid' AND payment_id IS NOT NULL ORDER BY cycle DESC, created_at DESC`, id, sc.TenantID, sc.Environment)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			paymentIDs = append(paymentIDs, p)
		}
		return rows.Err()
	}); err != nil {
		return missing(err, "subscription", id)
	}
	if !x.ended() {
		return apierr.Transition("subscription %s is %s; a credit pays its next payments until it ends", id, x.Status)
	}
	left := x.refundableCredit()
	if left <= 0 {
		return apierr.Transition("subscription %s has no credit to refund", id)
	}
	want := left
	if req.Amount != nil {
		if *req.Amount > left {
			return apierr.Param("refund_amount_exceeds_refundable", "amount", "amount %d exceeds the credit left to refund, %d", *req.Amount, left).
				WithDetails(map[string]any{"refundable": left})
		}
		want = *req.Amount
	}

	out := CreditRefund{Object: "subscription_credit_refund", SubscriptionID: id, Currency: strings.TrimSpace(x.Currency), Refunds: []*payments.RefundObject{}}
	var stop error
	for _, pid := range paymentIDs {
		if out.Amount >= want {
			break
		}
		rp := base
		rp.PaymentID, rp.UpTo = pid, want-out.Amount
		rp.Metadata = map[string]string{"subscription_id": id}
		rp.Within = func(ctx context.Context, tx db.Tx, refundID string) error {
			return s.recordCreditRefund(ctx, tx, r, id, refundID)
		}
		o, err := s.Engine.CreateRefund(ctx, sc, rp)
		if err != nil {
			if ae, ok := apierr.As(err); ok && (ae.Code == "payment_not_refundable" || ae.Code == "refund_window_expired") {
				continue // nothing (more) can be refunded on that payment
			}
			stop = err
			break
		}
		out.Refunds = append(out.Refunds, o)
		if o.Status != string(sdk.RefundFailed) && o.Status != "cancelled" { // a failed one pays nothing back
			out.Amount += o.Amount
		}
	}
	if len(out.Refunds) == 0 {
		if stop != nil {
			return stop
		}
		return apierr.New("payment_not_refundable", "nothing is left to refund on the payments of subscription %s", id)
	}
	if stop != nil {
		s.Log.Warn("a credit refund stopped part way", "subscription_id", id, "refunded", out.Amount, "error", stop)
	}
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		x, err = readSub(ctx, tx, sc, id)
		return err
	}); err != nil {
		return err
	}
	out.RefundableCredit = x.refundableCredit()
	httpx.OK(w, out)
	return nil
}

// recordCreditRefund counts refund refundID toward the credit of subscription id, in the transaction
// that creates the refund (the payment is locked). It refuses, and so drops the refund, when the
// refund is more than the credit not refunded yet.
func (s *Service) recordCreditRefund(ctx context.Context, tx db.Tx, r *http.Request, id, refundID string) error {
	sc := httpx.Scope(r)
	x, err := lockSub(ctx, tx, sc, id)
	if err != nil {
		return err
	}
	var amount int64
	var currency string
	if err := tx.QueryRow(ctx, `SELECT amount, currency FROM refunds WHERE id=$1 AND tenant_id=$2`, refundID, sc.TenantID).Scan(&amount, &currency); err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(currency), strings.TrimSpace(x.Currency)) {
		return apierr.New("payment_not_refundable", "the payment is in %s, the subscription in %s", currency, x.Currency)
	}
	if left := x.refundableCredit(); amount > left {
		return apierr.Transition("the credit left to refund changed meanwhile (%d left); try again", left)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO subscription_credit_refunds (refund_id, tenant_id, environment, subscription_id, amount, created_at)
		VALUES ($1,$2,$3,$4,$5,$6)`, refundID, sc.TenantID, sc.Environment, id, amount, s.now()); err != nil {
		return err
	}
	if err := writeAudit(ctx, tx, r, "subscription.credit_refund", "subscription", id,
		map[string]any{"refund_id": refundID, "amount": amount, "currency": x.Currency}); err != nil {
		return err
	}
	x.CreditRefunded += amount
	return s.emit(ctx, tx, x, "subscription.updated")
}
