package subscriptions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Plan changes with proration. The unused time of the old plan is credited and the rest of the
// period on the new plan is charged. A mandate allows one debit a period, so both wait for the next
// payment, as lines of its charge. A credit larger than a charge pays it and the rest carries over.

// Proration choices of a plan change.
const (
	ProrateNone = "none"
	ProrateNext = "next_payment"
)

// Line is one part of a charge. Lines add up to its amount; a credit is negative.
type Line struct {
	Description string      `json:"description"`
	Amount      int64       `json:"amount"`
	PeriodStart *stamp.Time `json:"period_start,omitempty"`
	PeriodEnd   *stamp.Time `json:"period_end,omitempty"`
}

// share is amount times the part of [start, end) that lies after now, rounded half up.
func share(amount int64, start, end, now time.Time) int64 {
	whole, left := end.Sub(start), min(end.Sub(now), end.Sub(start))
	if whole <= 0 || left <= 0 {
		return 0
	}
	n := new(big.Int).Mul(big.NewInt(amount), big.NewInt(int64(left)))
	n.Mul(n, big.NewInt(2)).Add(n, big.NewInt(int64(whole)))
	return n.Div(n, big.NewInt(2*int64(whole))).Int64()
}

// paidAt is the price and plan the running period is paid at.
func (x *sub) paidAt() (int64, string) {
	if x.PeriodAmount != nil {
		return *x.PeriodAmount, cmp.Or(x.PeriodPlan, x.PlanName)
	}
	return x.Amount, x.PlanName
}

// proration is what changing x to the price of newPlan owes now: the lines, empty when nothing is
// running (a trial, or before the first period). A period billed early (UPI: a day before a bank cycle
// ends) counts as a whole.
func (x *sub) proration(newName string, newAmount int64, now time.Time) []Line {
	if x.Cycles == 0 || x.PeriodStart == nil || x.PeriodEnd == nil || !now.Before(*x.PeriodEnd) {
		return nil
	}
	if now.Before(*x.PeriodStart) {
		now = *x.PeriodStart
	}
	oldAmount, oldName := x.paidAt()
	from, to := stamp.At(now), stamp.At(*x.PeriodEnd)
	span := x.dates(now, *x.PeriodEnd)
	return []Line{
		{Description: fmt.Sprintf("Unused time on %s (%s)", oldName, span), Amount: -share(oldAmount, *x.PeriodStart, *x.PeriodEnd, now), PeriodStart: &from, PeriodEnd: &to},
		{Description: fmt.Sprintf("Remaining time on %s (%s)", newName, span), Amount: share(newAmount, *x.PeriodStart, *x.PeriodEnd, now), PeriodStart: &from, PeriodEnd: &to},
	}
}

// dates writes a period in the account's time zone: "15 Dec – 31 Dec 2026". The end is exclusive.
func (x *sub) dates(from, to time.Time) string {
	loc, err := time.LoadLocation(x.Timezone)
	if err != nil {
		loc = time.UTC
	}
	f, t := from.In(loc), to.In(loc).Add(-time.Nanosecond)
	// A daily period runs from the billing hour to the next day's: it is named by the day it starts.
	if f.Format("2006-01-02") == t.Format("2006-01-02") || (x.Frequency == "daily" && to.Sub(from) <= 25*time.Hour) {
		return f.Format("2 Jan 2006")
	}
	return f.Format("2 Jan") + " – " + t.Format("2 Jan 2006")
}

func sum(lines []Line) (n int64) {
	for _, l := range lines {
		n += l.Amount
	}
	return n
}

// chargeLines are the lines of the next charge of a period, with what is pending; carry is the credit
// left for later.
func (x *sub) chargeLines(start, end time.Time) (lines []Line, amount, carry int64) {
	s, e := stamp.At(start), stamp.At(end)
	lines = []Line{{Description: fmt.Sprintf("%s (%s)", x.PlanName, x.dates(start, end)), Amount: x.Amount, PeriodStart: &s, PeriodEnd: &e}}
	amount = x.Amount + x.PendingAmount
	if d := x.discount(x.Amount); d != nil {
		lines, amount = append(lines, *d), amount+d.Amount
	}
	lines = append(lines, x.PendingLines...)
	if amount < 0 {
		lines = append(lines, Line{Description: "Credit carried to the next payment", Amount: -amount})
		amount, carry = 0, amount
	}
	return lines, amount, carry
}

// Item is a part of a charge, for its invoice.
type Item struct {
	Description string
	Amount      int64
}

// ChargeItems returns the lines of the subscription charge that a payment paid, if it paid one.
func ChargeItems(ctx context.Context, tx db.Tx, sc db.Scope, paymentID string) ([]Item, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT lines FROM subscription_charges WHERE tenant_id=$1 AND environment=$2 AND payment_id=$3`,
		sc.TenantID, sc.Environment, paymentID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	var lines []Line
	if err == nil {
		err = json.Unmarshal(raw, &lines)
	}
	out := make([]Item, 0, len(lines))
	for _, l := range lines {
		out = append(out, Item{l.Description, l.Amount})
	}
	return out, err
}

// Preview is what a plan change would do.
type Preview struct {
	Object            string      `json:"object"`
	PlanID            string      `json:"plan_id"`
	Proration         []Line      `json:"proration"`
	ProrationAmount   int64       `json:"proration_amount"`
	NextPaymentAmount int64       `json:"next_payment_amount"`
	Currency          string      `json:"currency"`
	NextBillingAt     *stamp.Time `json:"next_billing_at,omitempty"`
	// Frequency is the subscription's frequency after the change: a new one starts at next_billing_at.
	Frequency string `json:"frequency"`
}

// previewChange is GET /v1/subscriptions/{id}/plan_change_preview?plan_id=: the lines a change with
// proration adds to the next payment. It refuses what the change would refuse.
func (s *Service) previewChange(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Subscription)
	if err != nil {
		return err
	}
	planID := r.URL.Query().Get("plan_id")
	if !ids.Valid(planID, ids.Plan) {
		return apierr.Invalid("plan_id", "plan_id must be a plan_ id")
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var out Preview
	err = s.locked(ctx, sc, id, func(tx db.Tx, x *sub, m *payments.Mandate) error {
		var p *Plan
		lines := []Line{}
		if planID == x.PlanID { // no change
			var err error
			if p, err = readPlan(ctx, tx, sc, planID); err != nil {
				return err
			}
		} else {
			target, err := readPlan(ctx, tx, sc, planID)
			if err != nil {
				return err
			}
			how := ProrateNext
			if target.Frequency != x.Frequency || x.PeriodFrequency != "" && x.PeriodFrequency != x.Frequency { // a new schedule: nothing to prorate
				how = ProrateNone
			}
			if p, lines, err = s.planChange(ctx, tx, x, m, planID, how); err != nil {
				return err
			}
			lines = nonNilLines(lines)
		}
		if err := x.loadCoupon(ctx, tx); err != nil {
			return err
		}
		next := p.Amount + x.PendingAmount + sum(lines)
		if d := x.discount(p.Amount); d != nil {
			next += d.Amount
		}
		out = Preview{Object: "plan_change_preview", PlanID: p.ID, Proration: lines, ProrationAmount: sum(lines), Currency: p.Currency,
			NextPaymentAmount: max(0, next), Frequency: p.Frequency}
		if x.billing() && !x.CancelAtPeriodEnd {
			out.NextBillingAt = stamp.Ptr(x.NextBillingAt)
		}
		return nil
	})
	if err != nil {
		return missing(err, "subscription", id)
	}
	httpx.OK(w, out)
	return nil
}
