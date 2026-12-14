package checkout

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
)

// Discount codes on payment pages. They are the account's coupons (internal/subscriptions/coupons.go)
// that list payment_pages in applies_to. A code takes its percentage or amount off the order's total,
// once per order; how long it lasts on a subscription does not matter here. A coupon with
// max_redemptions is held by the orders whose payment runs, like stock, so customers paying at once
// cannot use it more often than allowed. Its use is counted when the order is paid.

// AppliesPaymentPages is the applies_to value of coupons that payment pages accept.
const AppliesPaymentPages = "payment_pages"

// pageCoupon is what a page needs of a coupon.
type pageCoupon struct {
	ID, Code, Name, Currency string
	PercentOff               *int
	AmountOff                *int64
	MaxRedemptions           *int
	TimesRedeemed            int
	RedeemBy                 *time.Time
	Active                   bool
	AppliesTo                []string
}

const pageCouponCols = `id, coalesce(code,''), name, coalesce(currency,''), percent_off, amount_off, max_redemptions, times_redeemed, redeem_by, active, applies_to`

func scanPageCoupon(row pgx.Row) (*pageCoupon, error) {
	var c pageCoupon
	err := row.Scan(&c.ID, &c.Code, &c.Name, &c.Currency, &c.PercentOff, &c.AmountOff, &c.MaxRedemptions, &c.TimesRedeemed, &c.RedeemBy,
		&c.Active, &c.AppliesTo)
	c.Currency = strings.TrimSpace(c.Currency)
	return &c, db.NotFound(err)
}

// off is the discount on total, rounded half up, never more than total (as for subscriptions).
func (c *pageCoupon) off(total int64) int64 {
	if c.AmountOff != nil {
		return min(*c.AmountOff, total)
	}
	n := new(big.Int).Mul(big.NewInt(total), big.NewInt(int64(*c.PercentOff)))
	n.Mul(n, big.NewInt(2)).Add(n, big.NewInt(10000))
	return min(n.Div(n, big.NewInt(20000)).Int64(), total)
}

// couponByCode finds the coupon a customer typed on page p, with how many orders in progress hold it.
// It answers in words for the customer.
func (s *Service) couponByCode(ctx context.Context, p *payPage, code string) (*pageCoupon, int, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	var c *pageCoupon
	var held int
	err := s.db.TenantRead(ctx, p.scope(), func(tx db.Tx) (err error) {
		if c, err = scanPageCoupon(tx.QueryRow(ctx, `SELECT `+pageCouponCols+` FROM coupons WHERE tenant_id = $1 AND environment = $2 AND code = $3`,
			p.TenantID, p.Environment, code)); err != nil {
			return err
		}
		held, err = heldCoupon(ctx, tx, p.scope(), c.ID, "")
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, 0, errCode("This discount code is not valid.")
	}
	if err != nil {
		return nil, 0, err
	}
	if why := c.usable(p.Currency, s.now(), held); why != "" {
		return nil, 0, errCode(why)
	}
	return c, held, nil
}

// usable says why the customer cannot use c now on an order in currency, or "".
func (c *pageCoupon) usable(currency string, now time.Time, held int) string {
	switch {
	case !c.Active || !hasString(c.AppliesTo, AppliesPaymentPages):
		return "This discount code is not valid."
	case c.RedeemBy != nil && !now.Before(*c.RedeemBy):
		return "This discount code has expired."
	case c.MaxRedemptions != nil && c.TimesRedeemed+held >= *c.MaxRedemptions:
		return "This discount code has been used up."
	case c.Currency != "" && c.Currency != currency:
		return "This discount code is for payments in " + c.Currency + "."
	}
	return ""
}

func hasString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// errCode is a problem with a discount code, shown next to its field.
type errCode string

func (e errCode) Error() string { return string(e) }

// HeldCoupon counts the uses of coupon id that payments of payment pages hold while they run. A
// subscription given the coupon must leave them room under max_redemptions; the caller has locked
// the coupon row, as reserveCoupon does.
func HeldCoupon(ctx context.Context, tx db.Tx, sc db.Scope, id string) (int, error) {
	return heldCoupon(ctx, tx, sc, id, "")
}

// heldCoupon counts the orders whose payment runs with coupon id, except those of session notOf.
func heldCoupon(ctx context.Context, tx db.Tx, sc db.Scope, id, notOf string) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM payment_page_orders o JOIN checkout_sessions cs ON cs.id = o.session_id
			AND cs.status IN ('open','complete')
		WHERE o.tenant_id = $1 AND o.environment = $2 AND o.coupon_id = $3 AND o.reserved AND o.session_id <> $4`,
		sc.TenantID, sc.Environment, id, notOf).Scan(&n)
	return n, err
}

// reserveCoupon checks, with the coupon locked, that an order of session cs may still use its coupon.
// It runs after the items are locked. The customer saw the price, so a coupon deactivated or expired
// since is still honoured; only one used up is refused.
func reserveCoupon(ctx context.Context, tx db.Tx, sc db.Scope, cs *session, couponID string) error {
	c, err := scanPageCoupon(tx.QueryRow(ctx, `SELECT `+pageCouponCols+` FROM coupons WHERE id = $1 AND tenant_id = $2 AND environment = $3
		FOR NO KEY UPDATE`, couponID, sc.TenantID, sc.Environment))
	if err != nil || c.MaxRedemptions == nil {
		return err
	}
	held, err := heldCoupon(ctx, tx, sc, c.ID, cs.ID)
	if err != nil {
		return err
	}
	if c.TimesRedeemed+held >= *c.MaxRedemptions {
		return apierr.Invalid("coupon", "the discount code %s has just been used up", c.Code)
	}
	return nil
}

// redeemCoupon counts the use of a coupon by a paid order. A payment that succeeds after PayMesh gave
// up on it can go beyond max_redemptions; it is logged, not counted.
func (s *Service) redeemCoupon(ctx context.Context, tx db.Tx, sc db.Scope, couponID, paymentID string) error {
	tag, err := tx.Exec(ctx, `UPDATE coupons SET times_redeemed = times_redeemed + 1 WHERE id = $1 AND tenant_id = $2 AND environment = $3
		AND (max_redemptions IS NULL OR times_redeemed < max_redemptions)`, couponID, sc.TenantID, sc.Environment)
	if err == nil && tag.RowsAffected() == 0 {
		s.log.Warn("coupon used beyond max_redemptions: a payment succeeded after its session had closed", "coupon_id", couponID, "payment_id", paymentID)
	}
	return err
}
