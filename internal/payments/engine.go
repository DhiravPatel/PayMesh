package payments

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/messages"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/vault"
)

// SessionHook is called inside the transaction that changes a payment linked to a checkout
// session or payment link, so the session can complete or record the attempt.
type SessionHook func(ctx context.Context, tx db.Tx, p *Payment) error

// Engine is the payment engine.
type Engine struct {
	DB       *db.DB
	Vault    *vault.Vault
	Registry *registry.Registry
	Health   *health.Monitor
	Risk     *risk.Engine
	Facts    *risk.PGFacts
	Tenants  *tenant.Cache
	// Customers stores customers and saved payment methods (encrypted PII).
	Customers *customers.Store
	Log       *slog.Logger
	// Enterprise reports whether enterprise routing features are licensed (cost/success-rate
	// strategies, 06 §6.6). Nil means community edition.
	Enterprise func() bool
	// BaseURL is the public base URL (hosted pages, return endpoint, inbound webhooks).
	BaseURL string
	// TokenKey signs payment-page tokens (derived from the secret pepper).
	TokenKey []byte
	// PreviousTokenKey is TokenKey derived from the pepper being rotated away from
	// (PAYMESH_SECRET_PEPPER_PREVIOUS). Page tokens never expire and are already in customers'
	// hands (checkout URLs, e-mails), so they keep verifying with it while it is configured.
	PreviousTokenKey []byte
	// SessionHook links checkout sessions (set by the checkout package).
	SessionHook SessionHook
	// Plans checks and keeps split plans (internal/transfers); nil refuses payments with one.
	Plans Plans
	// DebitHook is called inside the transaction that changes the status of a mandate debit, and
	// MandateHook inside the one that changes the status of a mandate (set by the subscriptions
	// package). The payment or mandate row is locked.
	DebitHook SessionHook
	// Mail sends receipts (may be nil).
	Mail *notify.Mailer
	// Messages sends customer messages by SMS or WhatsApp through the merchant's endpoint (may be nil).
	Messages    *messages.Service
	MandateHook func(ctx context.Context, tx db.Tx, m *Mandate) error
	// Credentials, when set, is told that a provider refused a connection's credentials, or
	// accepted them again (connections.Service.CredentialsSeen).
	Credentials func(ctx context.Context, s db.Scope, connectionID string, accepted bool) error
	// Proved, when set, stores what a payment or refund proved about its connection
	// (connections.Service.Proved). It reports whether the proof counts.
	Proved func(ctx context.Context, s db.Scope, p Proof) (bool, error)
	proofs sync.Map // proofKey: already stored
	// Now is the clock (tests).
	Now func() time.Time
	// Deadlines for provider calls (05 §5.4).
	CreateDeadline  time.Duration
	InquiryDeadline time.Duration
}

// New returns an engine with defaults.
func New(d *db.DB, v *vault.Vault, reg *registry.Registry, h *health.Monitor, r *risk.Engine, facts *risk.PGFacts,
	tenants *tenant.Cache, baseURL string, tokenKey []byte, log *slog.Logger) *Engine {
	if log == nil {
		log = slog.Default()
	}
	initMetrics(reg)
	return &Engine{DB: d, Vault: v, Registry: reg, Health: h, Risk: r, Facts: facts, Tenants: tenants, Customers: &customers.Store{Vault: v},
		BaseURL:  strings.TrimRight(baseURL, "/"),
		TokenKey: tokenKey, Log: log.With("component", "payments"), CreateDeadline: 10 * time.Second, InquiryDeadline: 5 * time.Second}
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

// PageToken authorises the hosted payment page for one payment (no database state).
func (e *Engine) PageToken(paymentID string) string { return pageToken(e.TokenKey, paymentID) }

func pageToken(key []byte, paymentID string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("paymesh-payment-page\x00" + paymentID))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))[:32]
}

// CheckPageToken verifies a hosted payment page token in constant time: one signed with
// TokenKey or, during a pepper rotation, with PreviousTokenKey (both are always compared then).
func (e *Engine) CheckPageToken(paymentID, token string) bool {
	ok := hmac.Equal([]byte(e.PageToken(paymentID)), []byte(token))
	if len(e.PreviousTokenKey) > 0 {
		ok = hmac.Equal([]byte(pageToken(e.PreviousTokenKey, paymentID)), []byte(token)) || ok
	}
	return ok
}

// ReturnWindow is how long the signed link a provider sends the customer back to keeps opening
// the hosted page in any browser. After that it still lands, but only a browser with the page
// cookie gets in: a link from browser history or a provider's logs is no lasting key.
const ReturnWindow = 2 * time.Hour

// ReturnParam is the query parameter of the signed return link.
const ReturnParam = "rt"

// returnSig signs "the customer may come back to object id until exp" with key.
func returnSig(key []byte, id string, exp int64) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("paymesh-return\x00" + id + "\x00" + strconv.FormatInt(exp, 10)))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))[:32]
}

// mandateReturnSlack is how long after its approval deadline a mandate's return link still
// opens the page: the provider may send the customer back a little after it.
const mandateReturnSlack = time.Hour

// returnURL is path (a /checkout/…/done address of object id) with a return signature that
// lasts until exp.
func (e *Engine) returnURL(path, id string, exp time.Time) string {
	x := exp.Unix()
	rt := strconv.FormatInt(x, 10) + "." + returnSig(e.TokenKey, id, x)
	return e.BaseURL + path + "?" + url.Values{ReturnParam: {rt}}.Encode()
}

// ReturnLink is the signed return address for an attempt, lasting ReturnWindow: hosted pages
// give it to provider SDKs that report their end in the browser.
func (e *Engine) ReturnLink(attemptID string) string {
	return e.returnURL("/checkout/return/"+attemptID+"/done", attemptID, e.now().Add(ReturnWindow))
}

// MandateReturnLink is the signed address a provider sends the customer back to after approving
// mandate id. The customer may approve days after the set-up is sent: the link lasts until the
// approval deadline approveBy (at most MaxApproval away) and a little after, and at least
// ReturnWindow.
func (e *Engine) MandateReturnLink(id string, approveBy *time.Time) string {
	now := e.now()
	exp := now.Add(ReturnWindow)
	if approveBy != nil {
		until := approveBy.UTC()
		if limit := now.Add(MaxApproval); until.After(limit) {
			until = limit
		}
		if until = until.Add(mandateReturnSlack); until.After(exp) {
			exp = until
		}
	}
	return e.returnURL("/checkout/mandate/"+id+"/done", id, exp)
}

// returnWindowOf is the longest a return link of object id can be signed for.
func returnWindowOf(id string) time.Duration {
	if strings.HasPrefix(id, ids.Mandate) {
		return MaxApproval + mandateReturnSlack
	}
	return ReturnWindow
}

// CheckReturn reports whether rt is an unexpired return signature for id (constant time; a
// signature of PreviousTokenKey counts during a pepper rotation). Without one a return landing
// says where to go but hands out no page secret: ids are not secrets.
func (e *Engine) CheckReturn(id, rt string) bool {
	expS, sig, ok := strings.Cut(rt, ".")
	if !ok {
		return false
	}
	exp, err := strconv.ParseInt(expS, 10, 64)
	if err != nil || e.now().Unix() > exp || exp > e.now().Add(returnWindowOf(id)+time.Minute).Unix() {
		return false
	}
	good := hmac.Equal([]byte(returnSig(e.TokenKey, id, exp)), []byte(sig))
	if len(e.PreviousTokenKey) > 0 {
		good = hmac.Equal([]byte(returnSig(e.PreviousTokenKey, id, exp)), []byte(sig)) || good
	}
	return good
}

// ---------------- Rendering ----------------

// Render renders a payment. attempts/refunds are included when non-nil (expand).
func (e *Engine) Render(p *Payment, vpaMasked string, attempts []*Attempt, refunds []*Refund) Object {
	o := Object{ID: p.ID, Object: "payment", OrderID: p.OrderID, Amount: p.Amount, Currency: p.Currency, Status: string(p.Status),
		OutcomeUncertain: p.OutcomeUncertain, LateSuccess: p.LateSuccess, CaptureMethod: string(p.CaptureMethod),
		Provider: p.Provider, ConnectionID: p.SelectedConnectionID, NextAction: p.NextAction,
		AmountCapturable: p.AmountCapturable, AmountCaptured: p.AmountCaptured, AmountRefunded: p.AmountRefunded,
		AmountRefundPending: p.AmountRefundPending, RefundStatus: sm.RefundStatusOf(p.AmountRefunded, p.AmountCaptured),
		FailureCode: p.FailureCode, FailureMessage: p.FailureMessage, CancellationReason: p.CancellationReason,
		CustomerID: p.CustomerID, MandateID: p.MandateID, CheckoutSessionID: p.CheckoutSessionID, QRCodeID: p.QRCodeID, VirtualAccountID: p.VirtualAccountID, Description: p.Description,
		ReturnURL: p.ReturnURL, DuplicateDetected: p.DuplicateDetected, CaptureFailed: p.CaptureFailedAt != nil, ExpiredUnconfirmed: p.ExpiredWithoutConfirmation,
		Risk: riskSummary(p.Risk), ExpiresAt: stamp.At(p.ExpiresAt), CreatedAt: stamp.At(p.CreatedAt), UpdatedAt: stamp.At(p.UpdatedAt),
		Livemode: p.Environment == "live", Metadata: p.Metadata, CurrentAttemptID: p.CurrentAttemptID}
	if o.Metadata == nil {
		o.Metadata = map[string]string{}
	}
	if p.Method != nil {
		o.PaymentMethod = methodObject(*p.Method, vpaMasked, p.MethodDetails)
	}
	if p.Status == sm.PaymentRequiresCustomerAction && p.NextAction != nil && e.BaseURL != "" {
		o.CheckoutURL = e.BaseURL + "/checkout/pay/" + p.ID + "?token=" + e.PageToken(p.ID)
	}
	if p.Status == sm.PaymentSucceeded {
		o.ReceiptURL = e.ReceiptURL(p.ID)
	}
	if p.Provider == "sandbox" {
		o.Simulated = true
	}
	if attempts != nil {
		o.Attempts = make([]AttemptObject, 0, len(attempts))
		for _, a := range attempts {
			o.Attempts = append(o.Attempts, a.Object())
		}
	}
	if refunds != nil {
		o.Refunds = make([]RefundObject, 0, len(refunds))
		for _, r := range refunds {
			o.Refunds = append(o.Refunds, r.Object())
		}
	}
	return o
}

// details decrypts the payment's encrypted details.
func (e *Engine) details(ctx context.Context, tx db.Tx, p *Payment) (*Details, error) {
	d := &Details{}
	if len(p.DetailsEnc) == 0 {
		return d, nil
	}
	b, err := e.Vault.DecryptField(ctx, tx, p.Scope(), "payments", p.ID, "details_enc", p.DetailsEnc)
	if err != nil {
		return nil, fmt.Errorf("decrypt payment details: %w", err)
	}
	if err := json.Unmarshal(b, d); err != nil {
		return nil, err
	}
	return d, nil
}

func (e *Engine) sealDetails(ctx context.Context, tx db.Tx, p *Payment, d *Details) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	enc, err := e.Vault.EncryptField(ctx, tx, p.Scope(), "payments", p.ID, "details_enc", b)
	if err != nil {
		return err
	}
	p.DetailsEnc = enc
	return nil
}

func (e *Engine) maskedVPA(ctx context.Context, tx db.Tx, p *Payment) string {
	if p.Method == nil || p.Method.Type != sdk.MethodUPI || len(p.DetailsEnc) == 0 {
		return ""
	}
	d, err := e.details(ctx, tx, p)
	if err != nil {
		return ""
	}
	if d.VPA == "" {
		return d.VPAMasked
	}
	return sdk.MaskVPA(d.VPA)
}

// vpaFinal lists the statuses after which the payer VPA is no longer needed for sending
// (late successes, refunds and inquiries use provider references).
func vpaFinal(s sm.PaymentStatus) bool {
	switch s {
	case sm.PaymentSucceeded, sm.PaymentFailed, sm.PaymentCancelled, sm.PaymentExpired:
		return true
	}
	return false
}

// dropVPA keeps only the masked payer VPA once a UPI payment is final, unless the tenant
// enabled store_payer_vpa (10 §10.2.8).
func (e *Engine) dropVPA(ctx context.Context, tx db.Tx, p *Payment) error {
	if p.Method == nil || p.Method.Type != sdk.MethodUPI || len(p.DetailsEnc) == 0 || e.Tenants == nil {
		return nil
	}
	t, err := e.Tenants.Get(ctx, p.TenantID)
	if err != nil {
		return err
	}
	if t.Settings.StorePayerVPA {
		return nil
	}
	d, err := e.details(ctx, tx, p)
	if err != nil || d.VPA == "" {
		return err
	}
	d.VPAMasked, d.VPA = sdk.MaskVPA(d.VPA), ""
	return e.sealDetails(ctx, tx, p, d)
}

// ---------------- Transitions and events ----------------

// change accumulates the effects of one engine step on a payment.
type change struct {
	p          *Payment
	prevStatus sm.PaymentStatus
	events     []string
	extra      map[string]map[string]any // event type → extra data
}

func newChange(p *Payment) *change {
	return &change{p: p, prevStatus: p.Status, extra: map[string]map[string]any{}}
}

// move transitions the payment through the state machine and records the events.
func (c *change) move(to sm.PaymentStatus, g sm.PaymentGuard) error {
	g.CaptureMethod = c.p.CaptureMethod
	edges, err := sm.PlanPayment(c.p.Status, to, g)
	if err != nil && to == sm.PaymentSucceeded && c.p.CaptureMethod == sdk.CaptureManual {
		// A manual-capture payment reported captured without a separate authorization step:
		// authorized then succeeded within one step.
		if e1, err1 := sm.PlanPayment(c.p.Status, sm.PaymentAuthorized, g); err1 == nil {
			if e2, err2 := sm.TransitionPayment(sm.PaymentAuthorized, sm.PaymentSucceeded, g); err2 == nil {
				edges, err = append(e1, e2), nil
			}
		}
	}
	if err != nil {
		return err
	}
	if len(edges) == 0 {
		return nil
	}
	last := edges[len(edges)-1]
	c.events = append(c.events, last.Events...)
	c.p.Status = to
	return nil
}

// event adds an event that is not a status transition (duplicate_detected, capture_failed,
// requires_action with a new next action, processing with outcome_uncertain).
func (c *change) event(typ string, extra map[string]any) {
	for _, e := range c.events {
		if e == typ {
			if extra != nil {
				c.extra[typ] = extra
			}
			return
		}
	}
	c.events = append(c.events, typ)
	if extra != nil {
		c.extra[typ] = extra
	}
}

// commit saves the payment and writes its events to the outbox.
func (e *Engine) commit(ctx context.Context, tx db.Tx, c *change) error {
	p := c.p
	if c.prevStatus != p.Status && vpaFinal(p.Status) {
		if err := e.dropVPA(ctx, tx, p); err != nil {
			return err
		}
	}
	if err := savePayment(ctx, tx, p); err != nil {
		return err
	}
	countPaymentChange(tx, p, c.prevStatus)
	if e.SessionHook != nil && p.CheckoutSessionID != "" {
		if err := e.SessionHook(ctx, tx, p); err != nil {
			return err
		}
	}
	if p.MandateRole == "setup" && p.MandateID != "" && c.prevStatus != p.Status {
		if err := e.onSetupPayment(ctx, tx, p); err != nil {
			return err
		}
	}
	if e.DebitHook != nil && p.MandateRole == "execution" && c.prevStatus != p.Status {
		if err := e.DebitHook(ctx, tx, p); err != nil {
			return err
		}
	}
	if c.prevStatus != p.Status && p.Status == sm.PaymentSucceeded {
		e.mailReceipt(ctx, tx, p)
		if err := e.queueInvoice(ctx, tx, p, ""); err != nil {
			return err
		}
	}
	if len(c.events) == 0 {
		return nil
	}
	// Re-read derived fields (provider of the current attempt) for the event body.
	fresh, err := loadPayment(ctx, tx, p.Scope(), p.ID, false)
	if err != nil {
		return err
	}
	obj := e.Render(fresh, e.maskedVPA(ctx, tx, fresh), nil, nil)
	var prev map[string]any
	if c.prevStatus != p.Status {
		prev = map[string]any{"status": string(c.prevStatus)}
	}
	evs := make([]outbox.Event, 0, len(c.events))
	for _, t := range c.events {
		evs = append(evs, outbox.Event{Type: t, ObjectType: "payment", ObjectID: p.ID, Sequence: int64(p.Version),
			Object: obj, Previous: prev, Extra: c.extra[t]})
	}
	_, err = outbox.Emit(ctx, tx, p.Scope(), evs...)
	return err
}

// ---------------- Reads ----------------

// Expand options for Get.
type Expand struct {
	Attempts bool
	Refunds  bool
}

// Get returns a payment.
func (e *Engine) Get(ctx context.Context, s db.Scope, id string, ex Expand) (*Object, error) {
	var out Object
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		p, err := loadPayment(ctx, tx, s, id, false)
		if err != nil {
			return err
		}
		var atts []*Attempt
		var rfs []*Refund
		if ex.Attempts {
			if atts, err = loadAttempts(ctx, tx, s, p.ID); err != nil {
				return err
			}
			if atts == nil {
				atts = []*Attempt{}
			}
		}
		if ex.Refunds {
			if rfs, err = loadRefunds(ctx, tx, s, p.ID); err != nil {
				return err
			}
			if rfs == nil {
				rfs = []*Refund{}
			}
		}
		out = e.Render(p, e.maskedVPA(ctx, tx, p), atts, rfs)
		return nil
	})
	if errors.Is(err, ErrNotFound) {
		return nil, apierr.Missing("payment", id)
	}
	return &out, err
}

// Filter is the payments list filter (04 §4.3.4).
type Filter struct {
	Status           []string
	OrderID          string
	CustomerID       string
	MandateID        string
	PaymentLinkID    string
	QRCodeID         string
	VirtualAccountID string
	Provider         string
	ConnectionID     string
	MethodType       string
	Currency         string
	CreatedGTE       *time.Time
	CreatedLT        *time.Time
	AmountGTE        *int64
	AmountLTE        *int64
	OutcomeUncertain *bool
	// Query searches provider payment IDs, UTR/RRN/ARN and order IDs (dashboard explorer).
	Query         string
	Limit         int
	StartingAfter string
	EndingBefore  string
}

// List lists payments newest first with keyset pagination.
func (e *Engine) List(ctx context.Context, s db.Scope, f Filter) ([]Object, bool, error) {
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var out []Object
	var hasMore bool
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		q := `SELECT ` + paymentCols + paymentFrom + ` WHERE p.tenant_id = $1 AND p.environment = $2`
		args := []any{s.TenantID, s.Environment}
		add := func(cond string, v any) {
			args = append(args, v)
			q += " AND " + strings.ReplaceAll(cond, "?", fmt.Sprintf("$%d", len(args)))
		}
		if len(f.Status) > 0 {
			add("p.status = ANY(?)", f.Status)
		}
		if f.OrderID != "" {
			add("p.order_id = ?", f.OrderID)
		}
		if f.QRCodeID != "" {
			add("p.qr_code_id = ?", f.QRCodeID)
		}
		if f.VirtualAccountID != "" {
			add("p.virtual_account_id = ?", f.VirtualAccountID)
		}
		if f.CustomerID != "" {
			add("p.customer_id = ?", f.CustomerID)
		}
		if f.MandateID != "" {
			add("p.mandate_id = ?", f.MandateID)
		}
		if f.PaymentLinkID != "" {
			// The last payment of each checkout opened from the link.
			add("p.id IN (SELECT cs.payment_id FROM checkout_sessions cs WHERE cs.tenant_id = $1 AND cs.environment = $2 AND cs.payment_link_id = ?)", f.PaymentLinkID)
		}
		if f.ConnectionID != "" {
			add("EXISTS (SELECT 1 FROM payment_attempts x WHERE x.payment_id = p.id AND x.connection_id = ?)", f.ConnectionID)
		}
		if f.Provider != "" {
			add("EXISTS (SELECT 1 FROM payment_attempts x WHERE x.payment_id = p.id AND x.adapter_code = ?)", f.Provider)
		}
		if f.MethodType != "" {
			add("p.method_type = ?", f.MethodType)
		}
		if f.Currency != "" {
			add("p.currency = ?", strings.ToUpper(f.Currency))
		}
		if f.CreatedGTE != nil {
			add("p.created_at >= ?", *f.CreatedGTE)
		}
		if f.CreatedLT != nil {
			add("p.created_at < ?", *f.CreatedLT)
		}
		if f.AmountGTE != nil {
			add("p.amount >= ?", *f.AmountGTE)
		}
		if f.AmountLTE != nil {
			add("p.amount <= ?", *f.AmountLTE)
		}
		if f.OutcomeUncertain != nil {
			add("p.outcome_uncertain = ?", *f.OutcomeUncertain)
		}
		if f.Query != "" {
			found, err := searchPayments(ctx, tx, s, strings.TrimSpace(f.Query))
			if err != nil || len(found) == 0 {
				out = []Object{}
				return err
			}
			add("p.id = ANY(?)", found)
		}
		desc := true
		if f.StartingAfter != "" || f.EndingBefore != "" {
			cur := f.StartingAfter
			op := "<"
			if cur == "" {
				cur, op, desc = f.EndingBefore, ">", false
			}
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM payment_index WHERE payment_id = $1 AND tenant_id = $2`, cur, s.TenantID).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			args = append(args, at, cur)
			q += fmt.Sprintf(" AND (p.created_at, p.id) %s ($%d, $%d)", op, len(args)-1, len(args))
		}
		if desc {
			q += " ORDER BY p.created_at DESC, p.id DESC"
		} else {
			q += " ORDER BY p.created_at ASC, p.id ASC"
		}
		q += fmt.Sprintf(" LIMIT %d", limit+1)
		// Planned for these values every time (an unnamed statement): the plan PostgreSQL keeps for
		// any status reads all payments to find the few that are in a rare one.
		rows, err := tx.Query(ctx, q, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...)
		if err != nil {
			return err
		}
		var ps []*Payment
		for rows.Next() {
			p, err := scanPayment(rows)
			if err != nil {
				rows.Close()
				return err
			}
			ps = append(ps, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(ps) > limit {
			hasMore, ps = true, ps[:limit]
		}
		if !desc { // ending_before: present newest first
			for i, j := 0, len(ps)-1; i < j; i, j = i+1, j-1 {
				ps[i], ps[j] = ps[j], ps[i]
			}
		}
		out = make([]Object, 0, len(ps))
		for _, p := range ps {
			out = append(out, e.Render(p, e.maskedVPA(ctx, tx, p), nil, nil))
		}
		return nil
	})
	return out, hasMore, err
}

// searchPayments returns the payments that q identifies exactly: by payment or order ID, attempt
// ID, or a reference of the provider or bank. Each lookup has its own index.
func searchPayments(ctx context.Context, tx db.Tx, s db.Scope, q string) ([]string, error) {
	const conns = `connection_id IN (SELECT id FROM provider_connections WHERE tenant_id = $1 AND environment = $2)`
	const att = ` UNION (SELECT payment_id FROM payment_attempts WHERE tenant_id = $1 AND environment = $2 AND `
	const end = ` LIMIT 1000)`
	rows, err := tx.Query(ctx, `(SELECT payment_id FROM payment_index WHERE tenant_id = $1 AND environment = $2 AND payment_id = $3)
		UNION (SELECT id FROM payments WHERE tenant_id = $1 AND environment = $2 AND order_id = $3 ORDER BY created_at DESC`+end+
		att+`id = $3`+end+att+`utr = $3`+end+att+`rrn = $3`+end+att+`arn = $3`+end+
		att+conns+` AND provider_reference = $3`+end+att+conns+` AND provider_payment_id = $3`+end+att+conns+` AND provider_order_id = $3`+end,
		pgx.QueryExecModeCacheDescribe, s.TenantID, s.Environment, q)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Attempts returns a payment's attempts (timeline, expand).
func (e *Engine) Attempts(ctx context.Context, s db.Scope, paymentID string) ([]AttemptObject, error) {
	var out []AttemptObject
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		if _, err := loadPayment(ctx, tx, s, paymentID, false); err != nil {
			return err
		}
		atts, err := loadAttempts(ctx, tx, s, paymentID)
		for _, a := range atts {
			out = append(out, a.Object())
		}
		return err
	})
	if errors.Is(err, ErrNotFound) {
		return nil, apierr.Missing("payment", paymentID)
	}
	return out, err
}

// ScopeOf finds the tenant scope of a payment id (system lookup for jobs and hosted pages).
func (e *Engine) ScopeOf(ctx context.Context, paymentID string) (db.Scope, error) {
	var s db.Scope
	err := e.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT tenant_id, environment FROM payment_index WHERE payment_id = $1`, paymentID).
			Scan(&s.TenantID, &s.Environment)
	})
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return s, ErrNotFound
	}
	return s, err
}
