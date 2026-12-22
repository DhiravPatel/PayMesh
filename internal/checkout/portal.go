package checkout

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/tax"
	"github.com/paymesh/paymesh/internal/tenant"
)

// The customer portal: a link the merchant gives one customer (a "Manage billing" button in their
// app) to see their subscriptions, payments and invoices, and to remove saved payment methods. The
// link holds a random secret, of which only a hash is stored; it works until it expires (one hour by
// default, at most a day) or the merchant revokes it, and like every hosted page it moves its secret
// from the link to a cookie on the first visit (access.go). Each subscription, receipt and invoice
// opens on its own page, with its own token.

const (
	portalDefaultTTL = time.Hour
	portalMinTTL     = 5 * time.Minute
	portalMaxTTL     = 24 * time.Hour
	portalTokenLen   = 40
	portalRows       = 25 // newest payments and invoices shown
)

// PortalSessionObject is a customer portal session (API).
type PortalSessionObject struct {
	ID         string      `json:"id"`
	Object     string      `json:"object"`
	CustomerID string      `json:"customer_id"`
	URL        string      `json:"url,omitempty"` // only when created: the secret is not stored
	ReturnURL  string      `json:"return_url,omitempty"`
	ExpiresAt  stamp.Time  `json:"expires_at"`
	RevokedAt  *stamp.Time `json:"revoked_at"`
	// Status is open until the link expires or is revoked (expired, revoked).
	Status string `json:"status"`
	// AllowDetailsUpdate lets the customer change their name, contact and billing details on the page.
	AllowDetailsUpdate bool        `json:"allow_details_update"`
	LastUsedAt         *stamp.Time `json:"last_used_at"`
	Livemode           bool        `json:"livemode"`
	CreatedAt          stamp.Time  `json:"created_at"`
}

// CreatePortalParams is POST /v1/customer_portal/sessions.
type CreatePortalParams struct {
	Customer  string `json:"customer"`
	ReturnURL string `json:"return_url,omitempty"`
	ExpiresIn *int   `json:"expires_in,omitempty"` // seconds
	// AllowDetailsUpdate lets the customer change their name, e-mail, phone, tax number and
	// address on the page. Off by default: the e-mail may be how the merchant's app signs them in.
	AllowDetailsUpdate bool `json:"allow_details_update,omitempty"`
	// InvoiceLinks lets the page link each invoice and credit note to its own page, which shows
	// the buyer's name, tax number and address. The API sets it only for a caller who may see
	// them (customers:read_pii), as GET /v1/invoices hands out the page URL only to such callers.
	InvoiceLinks bool `json:"-"`
}

func portalHash(token string) []byte {
	h := sha256.Sum256([]byte("paymesh-portal\x00" + token))
	return h[:]
}

// CreatePortalSession opens a portal for one customer.
func (s *Service) CreatePortalSession(ctx context.Context, sc db.Scope, p CreatePortalParams, actor *audit.Event) (*PortalSessionObject, error) {
	if !ids.Valid(p.Customer, ids.Customer) {
		return nil, apierr.Invalid("customer", "customer must be a cus_ id")
	}
	ttl := portalDefaultTTL
	if p.ExpiresIn != nil {
		// Compare the seconds before converting: a huge value would overflow time.Duration and
		// could wrap into the allowed range.
		if n := *p.ExpiresIn; n < int(portalMinTTL/time.Second) || n > int(portalMaxTTL/time.Second) {
			return nil, apierr.Invalid("expires_in", "expires_in must be between %d and %d seconds", int(portalMinTTL.Seconds()), int(portalMaxTTL.Seconds()))
		}
		ttl = time.Duration(*p.ExpiresIn) * time.Second
	}
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return nil, err
	}
	if p.ReturnURL != "" {
		if !payments.ValidURL(p.ReturnURL, sc.Environment) {
			return nil, apierr.Invalid("return_url", "return_url must be an https URL")
		}
		if err := payments.CheckReturnDomain(t, p.ReturnURL, sc.Environment); err != nil {
			return nil, err
		}
	}
	now := s.now()
	token := ids.Random(portalTokenLen)
	o := &PortalSessionObject{ID: ids.New(ids.CustomerPortalSession), Object: "customer_portal_session", CustomerID: p.Customer,
		ReturnURL: p.ReturnURL, ExpiresAt: stamp.At(ms(now.Add(ttl))), Status: "open", AllowDetailsUpdate: p.AllowDetailsUpdate,
		Livemode: sc.Environment == "live", CreatedAt: stamp.At(ms(now))}
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		c, err := s.engine.Customers.Get(ctx, tx, sc, p.Customer)
		if errors.Is(err, customers.ErrNotFound) || err == nil && c.Anonymised {
			return apierr.Missing("customer", p.Customer)
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO customer_portal_sessions (id, tenant_id, environment, customer_id, token_hash, return_url, expires_at, created_at,
			invoice_links, allow_details_update) VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8,$9,$10)`, o.ID, sc.TenantID, sc.Environment, p.Customer,
			portalHash(token), p.ReturnURL, o.ExpiresAt.Time, o.CreatedAt.Time, p.InvoiceLinks, p.AllowDetailsUpdate); err != nil {
			return err
		}
		return writePortalAudit(ctx, tx, actor, "customer_portal_session.create", o.ID, map[string]any{"customer_id": p.Customer,
			"expires_in": int(ttl.Seconds()), "allow_details_update": p.AllowDetailsUpdate})
	})
	if err != nil {
		return nil, err
	}
	o.URL = s.baseURL + "/portal/" + o.ID + "?" + url.Values{"token": {token}}.Encode()
	return o, nil
}

// ExpirePortalSession revokes a portal session; its link stops working at once.
func (s *Service) ExpirePortalSession(ctx context.Context, sc db.Scope, id string, actor *audit.Event) (*PortalSessionObject, error) {
	var o *PortalSessionObject
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		if o, err = s.scanPortal(tx.QueryRow(ctx, `UPDATE customer_portal_sessions SET revoked_at = coalesce(revoked_at, $4)
			WHERE id = $1 AND tenant_id = $2 AND environment = $3 RETURNING `+portalCols, id, sc.TenantID, sc.Environment, s.now())); err != nil {
			return err
		}
		return writePortalAudit(ctx, tx, actor, "customer_portal_session.expire", id, map[string]any{"customer_id": o.CustomerID})
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("customer_portal_session", id)
	}
	return o, err
}

const portalCols = `id, environment, customer_id, coalesce(return_url,''), expires_at, revoked_at, created_at, allow_details_update, last_used_at`

func (s *Service) scanPortal(row pgx.Row) (*PortalSessionObject, error) {
	o := &PortalSessionObject{Object: "customer_portal_session"}
	var env string
	var exp, created time.Time
	var revoked, used *time.Time
	if err := row.Scan(&o.ID, &env, &o.CustomerID, &o.ReturnURL, &exp, &revoked, &created, &o.AllowDetailsUpdate, &used); err != nil {
		return nil, db.NotFound(err)
	}
	o.Livemode, o.ExpiresAt, o.CreatedAt, o.RevokedAt = env == "live", stamp.At(ms(exp)), stamp.At(ms(created)), stamp.Ptr(revoked)
	if used != nil {
		o.LastUsedAt = stamp.Ptr(used)
	}
	switch {
	case revoked != nil:
		o.Status = "revoked"
	case !s.now().Before(exp):
		o.Status = "expired"
	default:
		o.Status = "open"
	}
	return o, nil
}

// ListPortalSessions lists a customer's portal links, newest first; open ones only when open is set.
func (s *Service) ListPortalSessions(ctx context.Context, sc db.Scope, customerID string, open bool, pg httpx.Page) ([]*PortalSessionObject, bool, error) {
	var out []*PortalSessionObject
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		q := `SELECT ` + portalCols + ` FROM customer_portal_sessions WHERE tenant_id = $1 AND environment = $2 AND customer_id = $3`
		args := []any{sc.TenantID, sc.Environment, customerID}
		if open {
			args = append(args, s.now())
			q += fmt.Sprintf(` AND revoked_at IS NULL AND expires_at > $%d`, len(args))
		}
		if pg.StartingAfter != "" {
			args = append(args, pg.StartingAfter)
			n := len(args)
			q += fmt.Sprintf(` AND (created_at, id) < (SELECT created_at, id FROM customer_portal_sessions
				WHERE id = $%d AND tenant_id = $1 AND environment = $2)`, n)
		}
		args = append(args, pg.Limit+1)
		q += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d`, len(args))
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			o, err := s.scanPortal(rows)
			if err != nil {
				return err
			}
			out = append(out, o)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	more := len(out) > pg.Limit
	if more {
		out = out[:pg.Limit]
	}
	return out, more, nil
}

func writePortalAudit(ctx context.Context, tx db.Tx, actor *audit.Event, action, id string, details map[string]any) error {
	if actor == nil {
		return nil
	}
	e := *actor
	e.Action, e.ObjectType, e.ObjectID, e.Details = action, "customer_portal_session", id, details
	_, err := audit.Write(ctx, tx, e)
	return err
}

// ---------------- the page ----------------

// portalSession is an open portal, found by id and secret.
type portalSession struct {
	id, customerID, returnURL string
	scope                     db.Scope
	expiresAt                 time.Time
	invoiceLinks              bool
	allowDetailsUpdate        bool
}

func (s *Service) portalPage(id string) hostedPage {
	return hostedPage{id: id, path: s.basePath() + "/portal/" + id, param: "token"}
}

func portalGone() error {
	return &pageError{status: http.StatusGone, heading: "This link has expired",
		message: "For your security, this link works for a short time only. Please open your account page from the merchant again."}
}

// openPortal checks a portal's secret: unknown ids and wrong secrets are not found; expired or
// revoked sessions are gone.
func (s *Service) openPortal(ctx context.Context, id, token string) (*portalSession, error) {
	if !ids.Valid(id, ids.CustomerPortalSession) || token == "" || len(token) > 100 {
		return nil, notFoundPage()
	}
	ps := &portalSession{id: id}
	var hash []byte
	var revoked *time.Time
	err := s.db.System(ctx, func(tx db.Tx) error {
		return db.NotFound(tx.QueryRow(ctx, `SELECT tenant_id, environment, customer_id, coalesce(return_url,''), token_hash, expires_at, revoked_at,
			invoice_links, allow_details_update FROM customer_portal_sessions WHERE id = $1`, id).Scan(&ps.scope.TenantID, &ps.scope.Environment,
			&ps.customerID, &ps.returnURL, &hash, &ps.expiresAt, &revoked, &ps.invoiceLinks, &ps.allowDetailsUpdate))
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, notFoundPage()
	}
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(portalHash(token), hash) != 1 {
		return nil, notFoundPage()
	}
	if revoked != nil || !s.now().Before(ps.expiresAt) {
		return nil, portalGone()
	}
	return ps, nil
}

// portalView is what the portal page shows.
type portalView struct {
	Email         string // masked
	Subscriptions []portalSubscription
	Payments      []portalPayment
	Invoices      []portalInvoice
	Methods       []portalMethod
	// Details is the form for the customer's own details, when the link allows it.
	Details *portalDetails
	Notice  string
	// Problem is what was wrong with the details the customer sent.
	Problem   string
	Secret    string // posted back by the remove forms
	ExpiresOn string
}

type portalSubscription struct{ Plan, Status, Amount, Next, URL string }

type portalPayment struct{ Date, Amount, Description, Status, ReceiptURL string }

type portalInvoice struct{ Date, Number, Kind, Amount, URL string }

type portalMethod struct{ ID, Label, Expiry, Action string }

// portalDetails shows the customer's details masked, as the page shows their e-mail address: the
// link may have been passed on, and whoever holds it can replace the details but not read them.
type portalDetails struct {
	Action                             string
	Name, Email, Phone, TaxID, Address string
	Country                            string // preselected for a new address
}

// portalProblems are the messages for ?problem= after a refused change of details.
var portalProblems = map[string]string{
	"nothing": "Enter the details you want to change. Fields you leave empty stay as they are.",
	"name":    "Enter a name of at most 200 characters.",
	"email":   "Enter a valid e-mail address.",
	"phone":   "Enter a phone number with its country code, such as +91 98765 43210.",
	"tax_id":  "Enter a valid GSTIN: 15 characters, such as 27AAPFU0939F1ZV.",
	"address": "Enter the first line of the address, and a two-letter country code such as IN.",
	"other":   "Your details could not be saved. Check them and try again.",
}

var subscriptionStatusText = map[string]string{"incomplete": "Waiting for your approval", "active": "Active", "past_due": "Payment due",
	"unpaid": "On hold", "paused": "Paused", "cancelled": "Cancelled", "completed": "Completed"}

// handlePortal is GET /portal/{cps_id}.
func (s *Service) handlePortal(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("cps_id")
	page := s.portalPage(id)
	var ps *portalSession
	acc, done, err := s.openPage(w, r, page, func(token string) error {
		var err error
		ps, err = s.openPortal(r.Context(), id, token)
		return err
	})
	if pe := (*pageError)(nil); errors.As(err, &pe) && pe.root.Kind == "lost" {
		// No secret and no cookie (another browser, or the cookie expired): the payment wording of
		// lostPage does not fit.
		return &pageError{status: http.StatusNotFound, heading: "Open your account page again",
			message: "For your security, this page opens only in the browser where you opened its link, and only for a short time. Please open your account page from the merchant again."}
	}
	if err != nil || done {
		return err
	}
	if ps == nil {
		if ps, err = s.openPortal(r.Context(), id, acc.secret); err != nil {
			return err
		}
	}
	t, err := s.tenants.Get(r.Context(), ps.scope.TenantID)
	if err != nil {
		return err
	}
	pv := &portalView{Secret: acc.secret, ExpiresOn: formatDate(ps.expiresAt, t)}
	switch r.URL.Query().Get("done") {
	case "removed":
		pv.Notice = "The payment method was removed."
	case "gone":
		pv.Notice = "That payment method was already removed."
	case "details":
		pv.Notice = "Your details were saved."
	}
	if ps.allowDetailsUpdate {
		if p := r.URL.Query().Get("problem"); p != "" {
			if pv.Problem = portalProblems[p]; pv.Problem == "" {
				pv.Problem = portalProblems["other"]
			}
		}
	}
	if err := s.portalData(r.Context(), ps, t, pv); err != nil {
		return err
	}
	_ = s.db.System(context.WithoutCancel(r.Context()), func(tx db.Tx) error {
		_, err := tx.Exec(r.Context(), `UPDATE customer_portal_sessions SET last_used_at = $2 WHERE id = $1`, ps.id, s.now())
		return err
	})
	v := s.newView(t, "", ps.scope.Environment)
	v.State, v.Title, v.Heading, v.Wide = "portal", "Your account", "Your account with "+v.MerchantOr, true
	v.FormAction, v.Portal = page.path, pv
	v.ReturnURL = v.allowedReturn(ps.returnURL)
	v.Root = rootData{Kind: "portal"}
	s.setPageCookie(w, page, acc.secret, time.Until(ps.expiresAt))
	s.renderPage(w, v)
	return nil
}

// portalData reads what the customer may see: their own subscriptions, payments, invoices and saved
// payment methods, newest first.
func (s *Service) portalData(ctx context.Context, ps *portalSession, t *tenant.Tenant, pv *portalView) error {
	sc := ps.scope
	return s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		c, err := s.engine.Customers.Get(ctx, tx, sc, ps.customerID)
		if errors.Is(err, customers.ErrNotFound) || err == nil && c.Anonymised {
			return portalGone()
		}
		if err != nil {
			return err
		}
		if c.Email != "" {
			pv.Email = customers.MaskEmail(strings.ToLower(c.Email))
		}
		if ps.allowDetailsUpdate {
			d := &portalDetails{Action: s.portalPage(ps.id).path + "/details", Email: pv.Email, Phone: customers.MaskPhone(c.Phone),
				Country: "IN"}
			if c.Name != "" {
				d.Name = customers.MaskName(c.Name)
			}
			if c.TaxID != "" {
				d.TaxID = maskTaxID(c.TaxID)
			}
			if a := customers.MaskAddress(c.Address); a != nil {
				d.Address = strings.Join(nonEmpty(a.Line1, a.City, a.PostalCode, a.Country), ", ")
				if c.Address.Country != "" {
					d.Country = c.Address.Country
				}
			}
			pv.Details = d
		}
		rows, err := tx.Query(ctx, `SELECT s.id, p.name, s.status, s.amount, s.currency, s.next_billing_at FROM subscriptions s
			JOIN plans p ON p.id = s.plan_id AND p.tenant_id = s.tenant_id
			WHERE s.tenant_id = $1 AND s.environment = $2 AND s.customer_id = $3 ORDER BY s.created_at DESC LIMIT $4`,
			sc.TenantID, sc.Environment, ps.customerID, portalRows)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, plan, status, cur string
			var amount int64
			var next *time.Time
			if err := rows.Scan(&id, &plan, &status, &amount, &cur, &next); err != nil {
				rows.Close()
				return err
			}
			x := portalSubscription{Plan: plan, Status: subscriptionStatusText[status], Amount: formatAmount(amount, strings.TrimSpace(cur)),
				URL: s.baseURL + "/checkout/subscription/" + id + "?" + url.Values{"token": {s.engine.PageToken(id)}}.Encode()}
			if next != nil && (status == "active" || status == "past_due") {
				x.Next = formatDate(*next, t)
			}
			pv.Subscriptions = append(pv.Subscriptions, x)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		// A succeeded payment shows what was charged (a capture can be partial); an authorized one
		// is a hold that may still be released, so it is not "Paid" and has no receipt (the
		// receipt page opens for succeeded payments only).
		rows, err = tx.Query(ctx, `SELECT id, status, amount, amount_captured, currency, coalesce(description,''), created_at, amount_refunded
			FROM payments WHERE tenant_id = $1 AND environment = $2 AND customer_id = $3 AND status IN ('succeeded','authorized')
			ORDER BY created_at DESC LIMIT $4`, sc.TenantID, sc.Environment, ps.customerID, portalRows)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, status, cur, desc string
			var amount, captured, refunded int64
			var at time.Time
			if err := rows.Scan(&id, &status, &amount, &captured, &cur, &desc, &at, &refunded); err != nil {
				rows.Close()
				return err
			}
			cur = strings.TrimSpace(cur)
			if status != "succeeded" {
				pv.Payments = append(pv.Payments, portalPayment{Date: formatDate(at, t), Amount: formatAmount(amount, cur), Description: desc,
					Status: "Pending"})
				continue
			}
			amount = captured
			p := portalPayment{Date: formatDate(at, t), Amount: formatAmount(amount, cur), Description: desc, Status: "Paid",
				ReceiptURL: s.engine.ReceiptURL(id)}
			switch {
			case refunded >= amount && amount > 0:
				p.Status = "Refunded"
			case refunded > 0:
				p.Status = formatAmount(refunded, cur) + " refunded"
			}
			pv.Payments = append(pv.Payments, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT id, kind, status, coalesce(number,''), coalesce(issued_at, created_at), amount, currency FROM invoices
			WHERE tenant_id = $1 AND environment = $2 AND customer_id = $3 ORDER BY created_at DESC LIMIT $4`,
			sc.TenantID, sc.Environment, ps.customerID, portalRows)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, kind, status, number, cur string
			var at time.Time
			var amount int64
			if err := rows.Scan(&id, &kind, &status, &number, &at, &amount, &cur); err != nil {
				rows.Close()
				return err
			}
			inv := portalInvoice{Date: formatDate(at, t), Number: number, Kind: "Invoice", Amount: formatAmount(amount, strings.TrimSpace(cur))}
			if ps.invoiceLinks {
				inv.URL = s.baseURL + "/checkout/invoice/" + id + "?" + url.Values{"token": {s.engine.PageToken("invoice:" + id)}}.Encode()
			}
			if kind == "credit_note" {
				inv.Kind = "Credit note"
			}
			if status == "draft" {
				inv.Number = "Waiting for your details"
			}
			pv.Invoices = append(pv.Invoices, inv)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		toks, err := s.engine.Customers.Tokens(ctx, tx, sc, ps.customerID)
		if err != nil {
			return err
		}
		for _, k := range toks {
			m := portalMethod{ID: k.ID, Label: "Saved " + k.Type, Action: s.portalPage(ps.id).path + "/methods/" + k.ID + "/remove"}
			if k.Card != nil {
				brand := k.Card.Brand
				if brand == "" {
					brand = "Card"
				}
				m.Label = strings.ToUpper(brand[:1]) + brand[1:] + " ending " + k.Card.Last4
				if k.Card.ExpMonth > 0 {
					m.Expiry = time.Month(k.Card.ExpMonth).String()[:3] + " " + itoa(k.Card.ExpYear)
				}
			}
			pv.Methods = append(pv.Methods, m)
		}
		return nil
	})
}

// maskTaxID keeps the first two and last two characters of a tax number.
func maskTaxID(v string) string {
	if len(v) <= 4 {
		return strings.Repeat("•", len(v))
	}
	return v[:2] + strings.Repeat("•", len(v)-4) + v[len(v)-2:]
}

func nonEmpty(v ...string) []string {
	out := v[:0:0]
	for _, x := range v {
		if strings.TrimSpace(x) != "" {
			out = append(out, x)
		}
	}
	return out
}

func itoa(n int) string {
	if n <= 0 {
		return ""
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// handlePortalRemove is POST /portal/{cps_id}/methods/{pmt_id}/remove. The portal's secret in the
// form proves the page was opened from the link; the method must be the customer's own.
func (s *Service) handlePortalRemove(w http.ResponseWriter, r *http.Request) error {
	id, pmt, token := r.PathValue("cps_id"), r.PathValue("pmt_id"), r.PostFormValue("token")
	ps, err := s.openPortal(r.Context(), id, token)
	if err != nil {
		countWrongSecret(token, err)
		return err
	}
	if !ids.Valid(pmt, ids.PaymentMethod) {
		return notFoundPage()
	}
	done := "removed"
	err = s.db.Tenant(r.Context(), ps.scope, func(tx db.Tx) error {
		if err := s.engine.Customers.DetachToken(r.Context(), tx, ps.scope, ps.customerID, pmt); err != nil {
			return err
		}
		e := audit.Event{TenantID: ps.scope.TenantID, Environment: ps.scope.Environment, ActorType: audit.ActorSystem,
			ActorID: "customer_portal:" + ps.id, RequestID: httpx.RequestID(r.Context()), Action: "payment_method.detached",
			ObjectType: "payment_method", ObjectID: pmt, Details: map[string]any{"customer_id": ps.customerID, "via": "customer_portal"}}
		if a := httpx.ClientIP(r); a.IsValid() {
			e.IP = a.String()
		}
		_, err := audit.Write(r.Context(), tx, e)
		return err
	})
	if errors.Is(err, customers.ErrNotFound) {
		done, err = "gone", nil
	}
	if err != nil {
		return err
	}
	return s.portalBack(w, r, id, token, "done="+done)
}

// handlePortalDetails is POST /portal/{cps_id}/details: the customer replaces their own name, e-mail,
// phone, tax number or address, when the link allows it. Fields left empty stay as they are; a new
// address replaces the old one. The portal's secret in the form proves the page was opened from the link.
func (s *Service) handlePortalDetails(w http.ResponseWriter, r *http.Request) error {
	id, token := r.PathValue("cps_id"), r.PostFormValue("token")
	ps, err := s.openPortal(r.Context(), id, token)
	if err != nil {
		countWrongSecret(token, err)
		return err
	}
	if !ps.allowDetailsUpdate {
		return notFoundPage()
	}
	form := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
	var p customers.Params
	var fields []string
	for _, f := range []struct {
		name string
		dst  **string
	}{{"name", &p.Name}, {"email", &p.Email}, {"phone", &p.Phone}, {"tax_id", &p.TaxID}} {
		if v := form(f.name); v != "" {
			*f.dst, fields = &v, append(fields, f.name)
		}
	}
	addr := tax.Address{Line1: form("line1"), Line2: form("line2"), City: form("city"), State: form("state"), PostalCode: form("postal_code"),
		Country: strings.ToUpper(form("country"))}
	if addr.Line1 != "" || addr.Line2 != "" || addr.City != "" || addr.State != "" || addr.PostalCode != "" {
		if addr.Line1 == "" || len(addr.Country) != 2 {
			return s.portalBack(w, r, id, token, "problem=address")
		}
		p.Address, fields = &addr, append(fields, "address")
	}
	if len(fields) == 0 {
		return s.portalBack(w, r, id, token, "problem=nothing")
	}
	err = s.db.Tenant(r.Context(), ps.scope, func(tx db.Tx) error {
		ctx := r.Context()
		if p.TaxID != nil && p.Address == nil {
			// Params.Validate checks a GSTIN against a new address; without one, against the stored one.
			cur, err := s.engine.Customers.Get(ctx, tx, ps.scope, ps.customerID)
			if err != nil {
				return err
			}
			if (cur.Address == nil || cur.Address.Country == "" || cur.Address.Country == "IN") && !tax.ValidGSTIN(strings.ToUpper(*p.TaxID)) {
				return apierr.Invalid("tax_id", "tax_id is not a valid GSTIN")
			}
		}
		c, err := s.engine.Customers.Update(ctx, tx, ps.scope, ps.customerID, p)
		if err != nil {
			return err
		}
		e := audit.Event{TenantID: ps.scope.TenantID, Environment: ps.scope.Environment, ActorType: audit.ActorSystem,
			ActorID: "customer_portal:" + ps.id, RequestID: httpx.RequestID(ctx), Action: "customer.updated", ObjectType: "customer",
			ObjectID: ps.customerID, Details: map[string]any{"fields": fields, "via": "customer_portal"}}
		if a := httpx.ClientIP(r); a.IsValid() {
			e.IP = a.String()
		}
		if _, err := audit.Write(ctx, tx, e); err != nil {
			return err
		}
		return customers.EmitUpdated(ctx, tx, ps.scope, c, fields, "customer_portal")
	})
	if ae, ok := apierr.As(err); ok {
		switch {
		case ae.Code == "state_transition_invalid" || ae.Code == "resource_missing":
			return portalGone()
		case ae.Code == "invalid_request" && portalProblems[ae.Param] != "":
			return s.portalBack(w, r, id, token, "problem="+ae.Param)
		case ae.Code == "invalid_request":
			return s.portalBack(w, r, id, token, "problem=other")
		}
	}
	if errors.Is(err, customers.ErrNotFound) {
		return portalGone()
	}
	if err != nil {
		return err
	}
	return s.portalBack(w, r, id, token, "done=details")
}

// portalBack sends the customer back to the portal page with query appended.
func (s *Service) portalBack(w http.ResponseWriter, r *http.Request, id, token, query string) error {
	page := s.portalPage(id)
	target := page.url(token, s.hasPageCookie(r, page, token))
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	redirectPage(w, r, target+sep+query)
	return nil
}

// ---------------- API ----------------

// portalScopes are what a portal link hands its holder, so its creator must hold them too:
// removing saved methods (customers:write), the payments and their receipts (payments:read) and
// each subscription's page, where the customer can cancel (mandates:write: the subscriptions API
// gives manage_url only to such callers).
var portalScopes = []string{auth.ScopeCustomersWrite, auth.ScopePaymentsRead, auth.ScopeMandatesWrite}

func (s *Service) handleCreatePortal(w http.ResponseWriter, r *http.Request) error {
	for _, sc := range portalScopes {
		if err := httpx.Require(r, sc); err != nil {
			return err
		}
	}
	var p CreatePortalParams
	if err := httpx.Decode(w, r, &p); err != nil {
		return err
	}
	p.InvoiceLinks = httpx.Principal(r).Can(auth.ScopeCustomersPII)
	o, err := s.CreatePortalSession(r.Context(), httpx.Scope(r), p, actorOf(r))
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.Created(w, o)
	return nil
}

// handleListPortals is GET /v1/customer_portal/sessions?customer=cus_…[&status=open]: a customer's
// portal links, so that the merchant can see which still work and revoke them.
func (s *Service) handleListPortals(w http.ResponseWriter, r *http.Request) error {
	if err := requireAny(r, auth.ScopeCustomersRead); err != nil {
		return err
	}
	q := r.URL.Query()
	customer := q.Get("customer")
	if !ids.Valid(customer, ids.Customer) {
		return apierr.Invalid("customer", "customer is required: a cus_ id")
	}
	open := false
	switch q.Get("status") {
	case "":
	case "open":
		open = true
	default:
		return apierr.Invalid("status", "status must be open")
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	if pg.StartingAfter != "" && !ids.Valid(pg.StartingAfter, ids.CustomerPortalSession) {
		return apierr.Invalid("starting_after", "starting_after must be a cps_ id")
	}
	out, more, err := s.ListPortalSessions(r.Context(), httpx.Scope(r), customer, open, pg)
	if err != nil {
		return err
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	if out == nil {
		out = []*PortalSessionObject{}
	}
	httpx.List(w, out, more, next)
	return nil
}

func (s *Service) handleExpirePortal(w http.ResponseWriter, r *http.Request) error {
	if err := requireAny(r, auth.ScopeCustomersWrite); err != nil {
		return err
	}
	id, err := idParam(r, "id", ids.CustomerPortalSession, "customer_portal_session")
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	o, err := s.ExpirePortalSession(r.Context(), httpx.Scope(r), id, actorOf(r))
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}
