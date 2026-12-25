package subscriptions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Coupons reduce the plan's price on a subscription's payments: once, for a number of payments, or
// for all. A discount only ever lowers a debit, so the mandate always allows it; a mandate for a fixed
// amount cannot take one. Its terms never change once created.

// Coupon durations.
const (
	DurationOnce      = "once"
	DurationRepeating = "repeating"
	DurationForever   = "forever"
)

// Where a coupon can be used (applies_to).
const (
	AppliesSubscriptions = "subscriptions"
	AppliesPaymentPages  = "payment_pages" // internal/checkout/pagecoupon.go
)

// allowPages refuses a coupon for payment pages to a caller that cannot change payment pages: such a
// code reduces what anyone pays on them.
func allowPages(r *http.Request, appliesTo ...[]string) error {
	for _, a := range appliesTo {
		if slices.Contains(a, AppliesPaymentPages) && httpx.Require(r, auth.ScopePaymentsWrite) != nil && httpx.Require(r, auth.ScopePaymentLinksWrite) != nil {
			return apierr.New("permission_denied", "a coupon for payment pages also needs payments:write or payment_links:write")
		}
	}
	return nil
}

// checkAppliesTo validates applies_to and returns it without repeats.
func checkAppliesTo(in []string) ([]string, error) {
	var out []string
	for _, a := range in {
		if a != AppliesSubscriptions && a != AppliesPaymentPages {
			return nil, apierr.Invalid("applies_to", "applies_to may list subscriptions and payment_pages")
		}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return nil, apierr.Invalid("applies_to", "applies_to must list where the coupon can be used")
	}
	return out, nil
}

var codeRe = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]{2,39}$`)

// Coupon is a coupons row and its API representation.
type Coupon struct {
	ID              string            `json:"id"`
	Object          string            `json:"object"`
	Code            string            `json:"code,omitempty"`
	Name            string            `json:"name"`
	PercentOff      *int              `json:"percent_off,omitempty"` // basis points: 1000 is 10%
	AmountOff       *int64            `json:"amount_off,omitempty"`
	Currency        string            `json:"currency,omitempty"`
	Duration        string            `json:"duration"`
	DurationPeriods *int              `json:"duration_periods,omitempty"`
	MaxRedemptions  *int              `json:"max_redemptions,omitempty"`
	RedeemBy        *stamp.Time       `json:"redeem_by,omitempty"`
	TimesRedeemed   int               `json:"times_redeemed"`
	Active          bool              `json:"active"`
	AppliesTo       []string          `json:"applies_to"` // subscriptions, payment_pages
	Metadata        map[string]string `json:"metadata"`
	Livemode        bool              `json:"livemode"`
	CreatedAt       stamp.Time        `json:"created_at"`
}

const couponCols = `id, environment, coalesce(code,''), name, percent_off, amount_off, coalesce(currency,''), duration, duration_periods,
	max_redemptions, redeem_by, times_redeemed, active, metadata, created_at, applies_to`

func scanCoupon(row pgx.Row) (*Coupon, error) {
	c := Coupon{Object: "coupon"}
	var env string
	var redeem *time.Time
	var meta []byte
	if err := row.Scan(&c.ID, &env, &c.Code, &c.Name, &c.PercentOff, &c.AmountOff, &c.Currency, &c.Duration, &c.DurationPeriods,
		&c.MaxRedemptions, &redeem, &c.TimesRedeemed, &c.Active, &meta, &c.CreatedAt, &c.AppliesTo); err != nil {
		return nil, db.NotFound(err)
	}
	c.Livemode, c.RedeemBy, c.Currency = env == "live", stamp.Ptr(redeem), strings.TrimSpace(c.Currency)
	if err := json.Unmarshal(meta, &c.Metadata); err != nil {
		return nil, err
	}
	return &c, nil
}

// off is the discount on a price, never more than the price.
func (c *Coupon) off(price int64) int64 {
	if c.AmountOff != nil {
		return min(*c.AmountOff, price)
	}
	n := new(big.Int).Mul(big.NewInt(price), big.NewInt(int64(*c.PercentOff)))
	n.Mul(n, big.NewInt(2)).Add(n, big.NewInt(10000))
	return n.Div(n, big.NewInt(20000)).Int64()
}

// usable reports why a coupon cannot be given to a subscription in currency, or "".
func (c *Coupon) usable(currency string, now time.Time) string {
	switch {
	case !c.Active:
		return "the coupon is no longer active"
	case c.RedeemBy != nil && !now.Before(*c.RedeemBy.Std()):
		return "the coupon could only be redeemed until " + c.RedeemBy.Std().Format(time.RFC3339)
	case c.MaxRedemptions != nil && c.TimesRedeemed >= *c.MaxRedemptions:
		return "the coupon has been used up"
	case !slices.Contains(c.AppliesTo, AppliesSubscriptions):
		return "the coupon is not for subscriptions (applies_to)"
	case c.Currency != "" && c.Currency != currency:
		return fmt.Sprintf("the coupon takes %s off, the subscription is in %s", c.Currency, currency)
	}
	return ""
}

func readCoupon(ctx context.Context, tx db.Tx, sc db.Scope, idOrCode string, lock bool) (*Coupon, error) {
	q := `SELECT ` + couponCols + ` FROM coupons WHERE tenant_id=$1 AND environment=$2 AND `
	if ids.Valid(idOrCode, ids.Coupon) { // a code can start with CPN_ too
		q += `id=$3`
	} else {
		q += `code=upper($3)`
	}
	if lock {
		q += ` FOR UPDATE`
	}
	return scanCoupon(tx.QueryRow(ctx, q, sc.TenantID, sc.Environment, idOrCode))
}

// redeem gives the coupon idOrCode to x and counts the redemption; the subscription is locked.
func (s *Service) redeem(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate, idOrCode string) error {
	c, err := readCoupon(ctx, tx, x.scope(), strings.TrimSpace(idOrCode), true)
	if errors.Is(err, db.ErrNotFound) {
		return apierr.Invalid("coupon", "unknown coupon %q", idOrCode)
	}
	if err != nil {
		return err
	}
	if c.ID == x.CouponID {
		return apierr.Invalid("coupon", "the subscription has this coupon already")
	}
	if why := c.usable(x.Currency, s.now()); why != "" {
		return apierr.Invalid("coupon", "%s", why)
	}
	if m != nil && m.AmountRule == "fixed" {
		return apierr.Invalid("coupon", "the mandate debits a fixed amount: it cannot take a discount")
	}
	if c.MaxRedemptions != nil { // payments on payment pages hold uses of it, like stock
		held, err := checkout.HeldCoupon(ctx, tx, x.scope(), c.ID)
		if err != nil {
			return err
		}
		if c.TimesRedeemed+held >= *c.MaxRedemptions {
			return apierr.Invalid("coupon", "the coupon has been used up: payments on payment pages hold its last uses")
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE coupons SET times_redeemed = times_redeemed + 1 WHERE id=$1 AND tenant_id=$2`, c.ID, x.TenantID); err != nil {
		return err
	}
	x.CouponID, x.coupon = c.ID, c
	x.CouponLeft = nil
	switch c.Duration {
	case DurationOnce:
		x.CouponLeft = ptr(1)
	case DurationRepeating:
		x.CouponLeft = ptr(*c.DurationPeriods)
	}
	return nil
}

func ptr[T any](v T) *T { return &v }

// loadCoupon reads the coupon of x, if it has one.
func (x *sub) loadCoupon(ctx context.Context, tx db.Tx) error {
	if x.CouponID == "" || x.coupon != nil {
		return nil
	}
	c, err := readCoupon(ctx, tx, x.scope(), x.CouponID, false)
	x.coupon = c
	return err
}

// discount is the coupon's line for a payment of price, or nil.
func (x *sub) discount(price int64) *Line {
	if x.coupon == nil || x.CouponLeft != nil && *x.CouponLeft <= 0 {
		return nil
	}
	off := x.coupon.off(price)
	if off <= 0 {
		return nil
	}
	return &Line{Description: "Discount: " + x.coupon.Name, Amount: -off}
}

// nextPayment is what the next charge will take, as chargeLines works it out: the price less the
// coupon's discount plus anything pending, never below zero. Customer e-mails quote it.
func (x *sub) nextPayment(ctx context.Context, tx db.Tx) (*int64, error) {
	if err := x.loadCoupon(ctx, tx); err != nil {
		return nil, err
	}
	amount := x.Amount + x.PendingAmount
	if d := x.discount(x.Amount); d != nil {
		amount += d.Amount
	}
	return ptr(max(amount, 0)), nil
}

// useCoupon counts a payment the coupon reduced; it ends after the last one.
func (x *sub) useCoupon() {
	if x.CouponLeft == nil {
		return
	}
	if *x.CouponLeft--; *x.CouponLeft <= 0 {
		x.CouponID, x.CouponLeft, x.coupon = "", nil, nil
	}
}

// ---------------- API ----------------

func (s *Service) createCoupon(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesWrite); err != nil {
		return err
	}
	var req struct {
		Code            string            `json:"code"`
		Name            string            `json:"name"`
		PercentOff      *int              `json:"percent_off"`
		AmountOff       *int64            `json:"amount_off"`
		Currency        string            `json:"currency"`
		Duration        string            `json:"duration"`
		DurationPeriods *int              `json:"duration_periods"`
		MaxRedemptions  *int              `json:"max_redemptions"`
		RedeemBy        *time.Time        `json:"redeem_by"`
		Metadata        map[string]string `json:"metadata"`
		AppliesTo       []string          `json:"applies_to"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.AppliesTo == nil {
		req.AppliesTo = []string{AppliesSubscriptions}
	}
	appliesTo, err := checkAppliesTo(req.AppliesTo)
	if err != nil {
		return err
	}
	if err := allowPages(r, appliesTo); err != nil {
		return err
	}
	if slices.Contains(appliesTo, AppliesPaymentPages) && strings.TrimSpace(req.Code) == "" {
		return apierr.Invalid("code", "customers type a code on payment pages: give the coupon a code")
	}
	req.Name, req.Code, req.Currency = strings.TrimSpace(req.Name), strings.ToUpper(strings.TrimSpace(req.Code)), strings.ToUpper(req.Currency)
	switch {
	case utf8.RuneCountInString(req.Name) == 0 || utf8.RuneCountInString(req.Name) > 100 || sdk.ContainsPAN(req.Name):
		return apierr.Invalid("name", "name must be 1–100 characters")
	case req.Code != "" && !codeRe.MatchString(req.Code):
		return apierr.Invalid("code", "code must be 3–40 letters, digits, - or _")
	case (req.PercentOff == nil) == (req.AmountOff == nil):
		return apierr.Invalid("percent_off", "give either percent_off (basis points: 1000 is 10%%) or amount_off")
	case req.PercentOff != nil && (*req.PercentOff < 1 || *req.PercentOff > 10000):
		return apierr.Invalid("percent_off", "percent_off must be 1 to 10000 basis points")
	case req.AmountOff != nil && (*req.AmountOff <= 0 || sdk.ValidateAmount(*req.AmountOff) != nil):
		return apierr.Param("amount_invalid", "amount_off", "amount_off must be a positive integer in minor units")
	case req.AmountOff != nil && !sdk.ValidCurrency(req.Currency):
		return apierr.Param("currency_invalid", "currency", "an amount_off needs its currency")
	case req.AmountOff == nil && req.Currency != "":
		return apierr.Invalid("currency", "currency goes with amount_off")
	case req.Duration != DurationOnce && req.Duration != DurationRepeating && req.Duration != DurationForever:
		return apierr.Invalid("duration", "duration must be once, repeating or forever")
	case (req.Duration == DurationRepeating) != (req.DurationPeriods != nil):
		return apierr.Invalid("duration_periods", "duration_periods goes with duration repeating, and only with it")
	case req.DurationPeriods != nil && (*req.DurationPeriods < 1 || *req.DurationPeriods > maxTotalCycles):
		return apierr.Invalid("duration_periods", "duration_periods must be 1 to %d", maxTotalCycles)
	case req.MaxRedemptions != nil && (*req.MaxRedemptions < 1 || *req.MaxRedemptions > math.MaxInt32):
		return apierr.Invalid("max_redemptions", "max_redemptions must be 1 to %d", math.MaxInt32)
	case req.RedeemBy != nil && !req.RedeemBy.After(s.now()):
		return apierr.Invalid("redeem_by", "redeem_by must be in the future")
	}
	if err := customers.ValidateMetadata(req.Metadata); err != nil {
		return err
	}
	if req.Metadata == nil {
		req.Metadata = map[string]string{}
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var c *Coupon
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		c, err = scanCoupon(tx.QueryRow(ctx, `INSERT INTO coupons (id, tenant_id, environment, code, name, percent_off, amount_off, currency, duration,
				duration_periods, max_redemptions, redeem_by, metadata, applies_to)
			VALUES ($1,$2,$3,NULLIF($4,''),$5,$6,$7,NULLIF($8,''),$9,$10,$11,$12,$13,$14) RETURNING `+couponCols, ids.New(ids.Coupon), sc.TenantID,
			sc.Environment, req.Code, req.Name, req.PercentOff, req.AmountOff, req.Currency, req.Duration, req.DurationPeriods, req.MaxRedemptions,
			req.RedeemBy, mustJSON(req.Metadata), appliesTo))
		if db.IsUniqueViolation(err) {
			return apierr.Invalid("code", "another coupon has the code %s", req.Code)
		}
		if err != nil {
			return err
		}
		return writeAudit(ctx, tx, r, "coupon.created", "coupon", c.ID, map[string]any{"percent_off": c.PercentOff, "amount_off": c.AmountOff,
			"duration": c.Duration})
	})
	if err != nil {
		return err
	}
	httpx.Created(w, c)
	return nil
}

func (s *Service) getCoupon(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Coupon)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var c *Coupon
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		c, err = readCoupon(ctx, tx, sc, id, false)
		return err
	})
	if err != nil {
		return missing(err, "coupon", id)
	}
	httpx.OK(w, c)
	return nil
}

func (s *Service) listCoupons(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	active, err := httpx.Bool(r, "active")
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var out []*Coupon
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		q, args := `SELECT `+couponCols+` FROM coupons t WHERE t.tenant_id=$1 AND t.environment=$2`, []any{sc.TenantID, sc.Environment}
		if active != nil {
			args = append(args, *active)
			q += fmt.Sprintf(` AND t.active=$%d`, len(args))
		}
		if code := r.URL.Query().Get("code"); code != "" {
			args = append(args, strings.ToUpper(strings.TrimSpace(code)))
			q += fmt.Sprintf(` AND t.code=$%d`, len(args))
		}
		q, args, err := page(ctx, tx, sc, "coupons", "t", q, args, pg)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			c, err := scanCoupon(rows)
			if err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	writeList(w, out, pg.Limit, func(c *Coupon) string { return c.ID })
	return nil
}

// updateCoupon changes the name, stops new redemptions or changes the metadata. The terms stay.
func (s *Service) updateCoupon(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Coupon)
	if err != nil {
		return err
	}
	var req struct {
		Name      *string           `json:"name"`
		Active    *bool             `json:"active"`
		Metadata  map[string]string `json:"metadata"`
		AppliesTo []string          `json:"applies_to"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Name != nil {
		if *req.Name = strings.TrimSpace(*req.Name); *req.Name == "" || utf8.RuneCountInString(*req.Name) > 100 || sdk.ContainsPAN(*req.Name) {
			return apierr.Invalid("name", "name must be 1–100 characters")
		}
	}
	if err := customers.ValidateMetadata(req.Metadata); err != nil {
		return err
	}
	var meta []byte
	if req.Metadata != nil {
		meta = mustJSON(req.Metadata)
	}
	var appliesTo []string
	if req.AppliesTo != nil {
		if appliesTo, err = checkAppliesTo(req.AppliesTo); err != nil {
			return err
		}
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var c *Coupon
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var before []string
		if err := tx.QueryRow(ctx, `SELECT applies_to FROM coupons WHERE id=$1 AND tenant_id=$2 AND environment=$3 FOR UPDATE`,
			id, sc.TenantID, sc.Environment).Scan(&before); err != nil {
			return err
		}
		if err := allowPages(r, before, appliesTo); err != nil {
			return err
		}
		var err error
		if c, err = scanCoupon(tx.QueryRow(ctx, `UPDATE coupons SET name=coalesce($4,name), active=coalesce($5,active), metadata=coalesce($6::jsonb,metadata),
			applies_to=coalesce($7::text[],applies_to) WHERE id=$1 AND tenant_id=$2 AND environment=$3 RETURNING `+couponCols,
			id, sc.TenantID, sc.Environment, req.Name, req.Active, meta, appliesTo)); err != nil {
			return err
		}
		if slices.Contains(c.AppliesTo, AppliesPaymentPages) && c.Code == "" {
			return apierr.Invalid("applies_to", "a coupon without a code cannot be used on payment pages")
		}
		return writeAudit(ctx, tx, r, "coupon.updated", "coupon", id, map[string]any{"active": c.Active})
	})
	if err != nil {
		return missing(err, "coupon", id)
	}
	httpx.OK(w, c)
	return nil
}
