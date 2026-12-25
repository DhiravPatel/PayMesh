package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// EvPageOrderPaid is the event of a paid order of a payment page (07 §7.2.4).
const EvPageOrderPaid = "payment_page_order.paid"

// Order states. An open order's session may still be paid, or may have expired unpaid.
const (
	OrderOpen = "open"
	OrderPaid = "paid"
)

// OrderLine is what the customer chose of one item, as it was when they chose it.
type OrderLine struct {
	ItemID     string `json:"item_id"`
	Name       string `json:"name"`
	UnitAmount int64  `json:"unit_amount"`
	Quantity   int    `json:"quantity"`
	Amount     int64  `json:"amount"`
	// Restocked is how many of Quantity were put back into the item's stock.
	Restocked int `json:"restocked"`
}

// Answer is the customer's answer to one of the page's fields.
type Answer struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
}

// orderDetails is the encrypted part of an order.
type orderDetails struct {
	Name    string   `json:"name,omitempty"`
	Email   string   `json:"email,omitempty"`
	Phone   string   `json:"phone,omitempty"`
	Answers []Answer `json:"answers,omitempty"`
}

// OrderCustomer is who ordered.
type OrderCustomer struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	Phone string `json:"phone,omitempty"`
}

// OrderObject is the payment_page_order representation. The customer is masked and the answers are
// left out unless the caller asks for personal data (expand[]=customer_pii).
type OrderObject struct {
	ID                string         `json:"id"`
	Object            string         `json:"object"`
	PaymentPageID     string         `json:"payment_page_id"`
	CheckoutSessionID string         `json:"checkout_session_id"`
	PaymentID         string         `json:"payment_id,omitempty"`
	Status            string         `json:"status"`
	Amount            int64          `json:"amount"`
	Currency          string         `json:"currency"`
	Lines             []OrderLine    `json:"lines"`
	Discount          *OrderDiscount `json:"discount,omitempty"`
	Customer          *OrderCustomer `json:"customer,omitempty"`
	Answers           []Answer       `json:"answers,omitempty"`
	PaidAt            *stamp.Time    `json:"paid_at"`
	Livemode          bool           `json:"livemode"`
	CreatedAt         stamp.Time     `json:"created_at"`
}

// OrderDiscount is what a discount code took off an order. The order's amount is after it.
type OrderDiscount struct {
	CouponID string `json:"coupon_id"`
	Code     string `json:"code"`
	Amount   int64  `json:"amount"`
}

// insertOrder saves what the customer chose, in the transaction that creates session cs.
func (s *Service) insertOrder(ctx context.Context, tx db.Tx, p *payPage, cs *session, lines []OrderLine, d orderDetails, disc *OrderDiscount) error {
	id := ids.New(ids.PaymentPageOrder)
	var enc []byte
	if d.Name != "" || d.Email != "" || d.Phone != "" || len(d.Answers) > 0 {
		var err error
		if enc, err = s.vault.EncryptField(ctx, tx, p.scope(), "payment_page_orders", id, "details_enc", mustJSON(d)); err != nil {
			return err
		}
	}
	var coupon any
	var off int64
	if disc != nil {
		coupon, off = disc.CouponID, disc.Amount
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payment_page_orders (id, tenant_id, environment, page_id, session_id, amount, currency, details_enc, created_at,
		coupon_id, discount) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, id, p.TenantID, p.Environment, p.ID, cs.ID, cs.Amount, cs.Currency, enc,
		cs.CreatedAt, coupon, off); err != nil {
		return err
	}
	for _, l := range lines {
		if _, err := tx.Exec(ctx, `INSERT INTO payment_page_order_lines (order_id, tenant_id, environment, item_id, name, unit_amount, quantity, amount)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, id, p.TenantID, p.Environment, l.ItemID, l.Name, l.UnitAmount, l.Quantity, l.Amount); err != nil {
			return err
		}
	}
	return nil
}

// ---------------- stock ----------------

// heldStock is how many of each item payments in progress hold, except those of session notOf.
func heldStock(ctx context.Context, tx db.Tx, sc db.Scope, pageID, notOf string) (map[string]int64, error) {
	rows, err := tx.Query(ctx, `SELECT l.item_id, sum(l.quantity)::bigint FROM payment_page_orders o
		JOIN payment_page_order_lines l ON l.order_id = o.id AND l.tenant_id = o.tenant_id
		JOIN checkout_sessions cs ON cs.id = o.session_id AND cs.status IN ('open','complete')
		WHERE o.tenant_id = $1 AND o.environment = $2 AND o.page_id = $3 AND o.reserved AND o.session_id <> $4
		GROUP BY l.item_id`, sc.TenantID, sc.Environment, pageID, notOf)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := map[string]int64{}
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		held[id] = n
	}
	return held, rows.Err()
}

// reservePageStock holds what session cs ordered before its payment starts, so that customers paying
// at once cannot buy more than there is between them. The items are locked: what is sold and what
// other payments hold must leave enough. An order holds its items until it is paid, its payment
// fails (releasePageStock) or its session closes. Items without a stock are not locked.
func (s *Service) reservePageStock(ctx context.Context, sc db.Scope, cs *session) error {
	if cs.PaymentPageID == "" {
		return nil
	}
	return s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		// The session first, then the items in id order, as the payment hook locks them.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM checkout_sessions WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR NO KEY UPDATE`,
			cs.ID, sc.TenantID, sc.Environment); err != nil {
			return err
		}
		lines, err := orderLines(ctx, tx, sc, `o.session_id = $3`, cs.ID)
		if err != nil {
			return err
		}
		want := map[string]int{}
		var list []string
		for _, l := range lines[cs.ID] {
			want[l.ItemID] = l.Quantity
			list = append(list, l.ItemID)
		}
		rows, err := tx.Query(ctx, `SELECT `+itemCols+` FROM payment_page_items WHERE tenant_id = $1 AND environment = $2 AND id = ANY($3)
			AND stock IS NOT NULL ORDER BY id FOR NO KEY UPDATE`, sc.TenantID, sc.Environment, list)
		if err != nil {
			return err
		}
		items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*PageItem, error) { return scanItem(row) })
		if err != nil {
			return err
		}
		var coupon string
		if err := tx.QueryRow(ctx, `SELECT coalesce(coupon_id,'') FROM payment_page_orders WHERE session_id = $1 AND tenant_id = $2 AND environment = $3`,
			cs.ID, sc.TenantID, sc.Environment).Scan(&coupon); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if len(items) == 0 && coupon == "" {
			return nil
		}
		held, err := heldStock(ctx, tx, sc, cs.PaymentPageID, cs.ID)
		if err != nil {
			return err
		}
		for _, it := range items {
			if left := *it.Stock - it.Sold - held[it.ID]; int64(want[it.ID]) > left {
				if left <= 0 {
					return apierr.Invalid("items", "%s is sold out", it.Name)
				}
				return apierr.Invalid("items", "only %d of %s are left", left, it.Name)
			}
		}
		if coupon != "" { // after the items, in the order the payment hook locks them
			if err := reserveCoupon(ctx, tx, sc, cs, coupon); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE payment_page_orders SET reserved = true WHERE session_id = $1 AND tenant_id = $2 AND environment = $3
			AND status = 'open'`, cs.ID, sc.TenantID, sc.Environment)
		return err
	})
}

// releasePageStock gives back what session cs held.
func releasePageStock(ctx context.Context, tx db.Tx, cs *session) error {
	if cs.PaymentPageID == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE payment_page_orders SET reserved = false WHERE session_id = $1 AND tenant_id = $2 AND environment = $3 AND reserved`,
		cs.ID, cs.TenantID, cs.Environment)
	return err
}

// pageClosed reports whether the payment page session cs came from takes no more payments.
func pageClosed(ctx context.Context, tx db.Tx, cs *session, now time.Time) (bool, error) {
	var status string
	var expires *time.Time
	err := tx.QueryRow(ctx, `SELECT status, expires_at FROM payment_pages WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
		cs.PaymentPageID, cs.TenantID, cs.Environment).Scan(&status, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return (&payPage{Status: status, ExpiresAt: expires}).effectiveStatus(now) != PageActive, err
}

// ---------------- paid ----------------

// countPageOrder marks the order of session cs as paid by p, once: it counts the sale on the items
// and the page, and sends payment_page_order.paid. Only captured money counts, as for links
// (countLinkPayment); the hook sees the capture of an authorized payment later.
func (s *Service) countPageOrder(ctx context.Context, tx db.Tx, cs *session, p *payments.Payment) error {
	if p.Status != sm.PaymentSucceeded {
		return nil
	}
	sc := cs.scope()
	var id string
	err := tx.QueryRow(ctx, `UPDATE payment_page_orders SET status = 'paid', payment_id = $4, paid_at = $5, reserved = false
		WHERE session_id = $1 AND tenant_id = $2 AND environment = $3 AND status = 'open' RETURNING id`,
		cs.ID, sc.TenantID, sc.Environment, p.ID, s.now()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// The page before its items, as a change of the page locks them (UpdatePage), and the items in id
	// order, so that two orders of the same items cannot deadlock.
	if _, err := tx.Exec(ctx, `UPDATE payment_pages SET orders_paid = orders_paid + 1, amount_paid = amount_paid + $4
		WHERE id = $1 AND tenant_id = $2 AND environment = $3`, cs.PaymentPageID, sc.TenantID, sc.Environment, p.Amount); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT i.id, l.quantity FROM payment_page_items i JOIN payment_page_order_lines l
			ON l.item_id = i.id AND l.tenant_id = i.tenant_id
		WHERE l.order_id = $1 AND i.tenant_id = $2 AND i.environment = $3 ORDER BY i.id FOR NO KEY UPDATE OF i`, id, sc.TenantID, sc.Environment)
	if err != nil {
		return err
	}
	type sale struct {
		ID       string
		Quantity int
	}
	sales, err := pgx.CollectRows(rows, pgx.RowToStructByPos[sale])
	if err != nil {
		return err
	}
	for _, x := range sales {
		var stock *int64
		var sold int64
		if err := tx.QueryRow(ctx, `UPDATE payment_page_items SET sold = sold + $4 WHERE id = $1 AND tenant_id = $2 AND environment = $3
			RETURNING stock, sold`, x.ID, sc.TenantID, sc.Environment, x.Quantity).Scan(&stock, &sold); err != nil {
			return err
		}
		if stock != nil && sold > *stock {
			s.log.Warn("payment page item oversold: a payment succeeded after its session had closed", "item_id", x.ID, "stock", *stock,
				"sold", sold, "payment_id", p.ID)
		}
	}
	list, err := loadOrders(ctx, tx, sc, `o.id = $3`, id)
	if err != nil || len(list) == 0 {
		return err
	}
	if d := list[0].discount; d != nil { // after the items, as when the payment started
		if err := s.redeemCoupon(ctx, tx, sc, d.CouponID, p.ID); err != nil {
			return err
		}
	}
	list[0].enc = nil // events carry no personal data, masked or not
	o, err := s.renderOrder(ctx, tx, list[0], false)
	if err != nil {
		return err
	}
	_, err = outbox.Emit(ctx, tx, sc, outbox.Event{Type: EvPageOrderPaid, ObjectType: "payment_page_order", ObjectID: id, Sequence: 1, Object: o})
	return err
}

// PageItems returns what a payment of a payment page paid for, for its invoice. A discount is a line
// with a negative amount and no item.
func PageItems(ctx context.Context, tx db.Tx, sc db.Scope, paymentID string) ([]OrderLine, error) {
	list, err := loadOrders(ctx, tx, sc, `o.payment_id = $3`, paymentID)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	out := list[0].lines
	if d := list[0].discount; d != nil && d.Amount > 0 {
		out = append(out, OrderLine{Name: "Discount (" + d.Code + ")", Quantity: 1, UnitAmount: -d.Amount, Amount: -d.Amount})
	}
	return out, nil
}

// ---------------- reading orders ----------------

type order struct {
	id, pageID, sessionID, status, currency, paymentID string
	sc                                                 db.Scope
	amount                                             int64
	enc                                                []byte
	paidAt                                             *time.Time
	createdAt                                          time.Time
	lines                                              []OrderLine
	discount                                           *OrderDiscount
}

// orderLines reads the lines of the orders that cond (over o, $3) picks, by session id.
func orderLines(ctx context.Context, tx db.Tx, sc db.Scope, cond string, arg any) (map[string][]OrderLine, error) {
	rows, err := tx.Query(ctx, `SELECT o.session_id, l.item_id, l.name, l.unit_amount, l.quantity, l.amount, l.restocked
		FROM payment_page_orders o JOIN payment_page_order_lines l ON l.order_id = o.id AND l.tenant_id = o.tenant_id
		JOIN payment_page_items i ON i.id = l.item_id AND i.tenant_id = l.tenant_id
		WHERE o.tenant_id = $1 AND o.environment = $2 AND `+cond+` ORDER BY i.position, i.id`, sc.TenantID, sc.Environment, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]OrderLine{}
	for rows.Next() {
		var session string
		var l OrderLine
		if err := rows.Scan(&session, &l.ItemID, &l.Name, &l.UnitAmount, &l.Quantity, &l.Amount, &l.Restocked); err != nil {
			return nil, err
		}
		out[session] = append(out[session], l)
	}
	return out, rows.Err()
}

// loadOrders reads the orders that cond (over o, $3...) picks, with their lines.
func loadOrders(ctx context.Context, tx db.Tx, sc db.Scope, cond string, args ...any) ([]*order, error) {
	rows, err := tx.Query(ctx, `SELECT o.id, o.page_id, o.session_id, o.status, o.amount, o.currency, o.details_enc, coalesce(o.payment_id,''),
		o.paid_at, o.created_at, coalesce(o.coupon_id,''), coalesce(c.code,''), o.discount
		FROM payment_page_orders o LEFT JOIN coupons c ON c.id = o.coupon_id AND c.tenant_id = o.tenant_id WHERE o.tenant_id = $1 AND o.environment = $2 AND `+cond,
		append([]any{sc.TenantID, sc.Environment}, args...)...)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*order, error) {
		o := &order{sc: sc}
		var d OrderDiscount
		err := row.Scan(&o.id, &o.pageID, &o.sessionID, &o.status, &o.amount, &o.currency, &o.enc, &o.paymentID, &o.paidAt, &o.createdAt,
			&d.CouponID, &d.Code, &d.Amount)
		o.currency = strings.TrimSpace(o.currency)
		if d.CouponID != "" {
			o.discount = &d
		}
		return o, err
	})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	var all []string
	for _, o := range list {
		all = append(all, o.id)
	}
	lines, err := orderLines(ctx, tx, sc, `o.id = ANY($3)`, all)
	if err != nil {
		return nil, err
	}
	for _, o := range list {
		o.lines = lines[o.sessionID]
	}
	return list, nil
}

// renderOrder builds the API representation; full shows the customer and their answers.
func (s *Service) renderOrder(ctx context.Context, tx db.Tx, o *order, full bool) (*OrderObject, error) {
	out := &OrderObject{ID: o.id, Object: "payment_page_order", PaymentPageID: o.pageID, CheckoutSessionID: o.sessionID, PaymentID: o.paymentID,
		Status: o.status, Amount: o.amount, Currency: o.currency, Lines: o.lines, Discount: o.discount, Livemode: o.sc.Environment == "live",
		CreatedAt: stamp.At(ms(o.createdAt))}
	if o.paidAt != nil {
		t := ms(*o.paidAt)
		out.PaidAt = stamp.Ptr(&t)
	}
	if len(o.enc) == 0 {
		return out, nil
	}
	raw, err := s.vault.DecryptField(ctx, tx, o.sc, "payment_page_orders", o.id, "details_enc", o.enc)
	if err != nil {
		return nil, err
	}
	var d orderDetails
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	c := &OrderCustomer{Name: d.Name, Email: d.Email, Phone: d.Phone}
	if full {
		out.Answers = d.Answers
	} else {
		c = &OrderCustomer{Name: customers.MaskName(d.Name), Email: customers.MaskEmail(d.Email), Phone: customers.MaskPhone(d.Phone)}
	}
	if *c != (OrderCustomer{}) {
		out.Customer = c
	}
	return out, nil
}

// OrderFilter narrows GET /v1/payment_page_orders.
type OrderFilter struct {
	PageID, PaymentID, Status string
	CreatedFrom, CreatedTo    *time.Time
}

// readOrders runs fn in a transaction that also records that personal data was read, when full.
func (s *Service) readOrders(r *http.Request, full bool, fn func(tx db.Tx) ([]*OrderObject, error)) ([]*OrderObject, error) {
	var out []*OrderObject
	ctx, sc := r.Context(), httpx.Scope(r)
	run := s.db.TenantRead
	if full {
		run = s.db.Tenant
	}
	err := run(ctx, sc, func(tx db.Tx) (err error) {
		if out, err = fn(tx); err != nil || !full || len(out) == 0 {
			return err
		}
		e := actorOf(r)
		if e == nil {
			return nil
		}
		list := make([]string, len(out))
		for i, o := range out {
			list[i] = o.ID
		}
		e.Action, e.ObjectType, e.Details = "customer.pii_read", "payment_page_order", map[string]any{"order_ids": list, "count": len(list)}
		if len(list) == 1 {
			e.ObjectID, e.Details = list[0], nil
		}
		_, err = audit.Write(ctx, tx, *e)
		return err
	})
	return out, err
}

// showOrderPII reports whether the caller asks for, and may see, the customers of orders.
func showOrderPII(r *http.Request) (bool, error) {
	if !httpx.Expand(r)["customer_pii"] {
		return false, nil
	}
	return true, httpx.Require(r, auth.ScopeCustomersPII)
}

func (s *Service) handleListOrders(w http.ResponseWriter, r *http.Request) error {
	if err := requirePageRead(r); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	full, err := showOrderPII(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	f := OrderFilter{PageID: q.Get("payment_page_id"), PaymentID: q.Get("payment_id"), Status: q.Get("status")}
	if f.CreatedFrom, f.CreatedTo, err = httpx.TimeRange(r, "created"); err != nil {
		return err
	}
	if f.Status != "" && f.Status != OrderOpen && f.Status != OrderPaid {
		return apierr.Invalid("status", "status must be open or paid")
	}
	sc := httpx.Scope(r)
	out, err := s.readOrders(r, full, func(tx db.Tx) ([]*OrderObject, error) { return s.listOrders(r.Context(), tx, sc, pg, f, full) })
	if err != nil {
		return err
	}
	more := len(out) > pg.Limit
	if more {
		out = out[:pg.Limit]
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

// listOrders returns up to one order more than a page.
func (s *Service) listOrders(ctx context.Context, tx db.Tx, sc db.Scope, pg httpx.Page, f OrderFilter, full bool) ([]*OrderObject, error) {
	cond, args := `true`, []any{}
	add := func(c string, v any) {
		args = append(args, v)
		cond += fmt.Sprintf(" AND "+c, len(args)+2)
	}
	if f.PageID != "" {
		add(`o.page_id = $%d`, f.PageID)
	}
	if f.PaymentID != "" {
		add(`o.payment_id = $%d`, f.PaymentID)
	}
	if f.Status != "" {
		add(`o.status = $%d`, f.Status)
	}
	if f.CreatedFrom != nil {
		add(`o.created_at >= $%d`, *f.CreatedFrom)
	}
	if f.CreatedTo != nil {
		add(`o.created_at <= $%d`, *f.CreatedTo)
	}
	if pg.StartingAfter != "" {
		var at time.Time
		if err := tx.QueryRow(ctx, `SELECT created_at FROM payment_page_orders WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
			return nil, apierr.Invalid("starting_after", "unknown cursor")
		}
		args = append(args, at, pg.StartingAfter)
		cond += fmt.Sprintf(` AND (o.created_at, o.id) < ($%d, $%d)`, len(args)+1, len(args)+2)
	}
	list, err := loadOrders(ctx, tx, sc, cond+fmt.Sprintf(` ORDER BY o.created_at DESC, o.id DESC LIMIT %d`, pg.Limit+1), args...)
	if err != nil {
		return nil, err
	}
	out := make([]*OrderObject, 0, len(list))
	for _, o := range list {
		x, err := s.renderOrder(ctx, tx, o, full)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

func (s *Service) handleGetOrder(w http.ResponseWriter, r *http.Request) error {
	if err := requirePageRead(r); err != nil {
		return err
	}
	id, err := idParam(r, "id", ids.PaymentPageOrder, "payment_page_order")
	if err != nil {
		return err
	}
	full, err := showOrderPII(r)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	out, err := s.readOrders(r, full, func(tx db.Tx) ([]*OrderObject, error) {
		list, err := loadOrders(ctx, tx, sc, `o.id = $3`, id)
		if err != nil {
			return nil, err
		}
		if len(list) == 0 {
			return nil, apierr.Missing("payment_page_order", id)
		}
		o, err := s.renderOrder(ctx, tx, list[0], full)
		return []*OrderObject{o}, err
	})
	if err != nil {
		return err
	}
	httpx.OK(w, out[0])
	return nil
}
