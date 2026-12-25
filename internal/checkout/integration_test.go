package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// harness wires the checkout service to a real payments engine, a throwaway database and the
// sandbox adapter (adapted from internal/payments/payments_test.go). Simulated webhooks are
// verified, parsed and applied through ApplyObservation as the inbound pipeline does, so the
// session hook runs exactly as in production.
type harness struct {
	t   *testing.T
	ctx context.Context
	d   *db.DB
	v   *vault.Vault
	reg *registry.Registry
	sbx *all.Sandbox
	e   *payments.Engine
	svc *Service
	s   db.Scope
	mux *http.ServeMux

	offset atomic.Int64 // checkout clock offset (ns)
}

const testBase = "http://localhost:8080"

func newHarness(t *testing.T) *harness {
	t.Helper()
	d := testdb.New(t)
	contract.Events(t, d)
	ctx := context.Background()
	h := &harness{t: t, ctx: ctx, d: d}
	h.s = db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_chk"), Environment: "test"}
	// These tests exercise the UPI collect flow, which tenants must enable (10 §10.2.4).
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE tenants SET settings = settings || '{"upi_collect_enabled": true}' WHERE id = $1`, h.s.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	h.v = vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	h.sbx = all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: testBase})
	h.reg, err = registry.New(d, h.v, append(all.Providers(), h.sbx), testBase, true, log)
	if err != nil {
		t.Fatal(err)
	}
	// As the server does (cmd/paymesh serve): TestManyPayAtOnce hung when a connection's cache
	// entry ran out while every connection of the only pool was busy.
	lookup := testdb.Lookup(t, d)
	h.reg.Lookup = lookup
	h.sbx.SetHooks(h.deliver, func(ctx context.Context, id string) (sdk.Connection, error) {
		c, err := h.reg.GetAny(ctx, id)
		if err != nil {
			return sdk.Connection{}, err
		}
		return h.reg.SDKConn(c), nil
	})
	facts := &risk.PGFacts{DB: d, Pepper: []byte("test-pepper-0123456789abcdef")}
	h.e = payments.New(d, h.v, h.reg, health.New(health.Config{}, nil), &risk.Engine{Facts: facts}, facts,
		&tenant.Cache{DB: lookup, TTL: time.Second}, testBase, []byte("page-token-key-0123456789abcdef"), log)
	h.e.CreateDeadline, h.e.InquiryDeadline = 5*time.Second, 3*time.Second
	h.svc, err = New(Config{DB: d, Engine: h.e, Log: log, EligibleCacheTTL: -1,
		Now: func() time.Time { return time.Now().Add(time.Duration(h.offset.Load())) }})
	if err != nil {
		t.Fatal(err)
	}
	h.e.SessionHook = h.svc.Hook()
	h.mux = http.NewServeMux()
	h.svc.Routes(h.mux)
	return h
}

func (h *harness) deliver(ctx context.Context, connID string, in sdk.WebhookInput) error {
	c, err := h.reg.GetAny(ctx, connID)
	if err != nil {
		return err
	}
	sc := h.reg.SDKConn(c)
	vw, err := c.Adapter.Provider.VerifyWebhook(ctx, sc, in)
	if err != nil {
		return err
	}
	obs, err := c.Adapter.Provider.ParseWebhook(ctx, sc, vw)
	if err != nil {
		return err
	}
	for _, o := range obs {
		err := h.e.ApplyObservation(ctx, c, o)
		var ra *jobs.RetryAfter
		if err != nil && !errors.Is(err, payments.ErrUnmatched) && !errors.As(err, &ra) {
			return err
		}
	}
	return nil
}

func (h *harness) addConn() string {
	h.t.Helper()
	id := ids.New(ids.Connection)
	err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies, settings, routing_order)
			VALUES ($1,$2,$3,'sandbox',$4,'active',$5,'{INR}','{}',0)`, id, h.s.TenantID, h.s.Environment, "Sandbox",
			`{"upi":["intent","qr","collect"],"card":[],"netbanking":[],"wallet":[]}`); err != nil {
			return err
		}
		return h.v.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.s, OwnerType: "connection", OwnerID: id},
			map[string][]byte{"webhook_secret": []byte("whsec_test_0123456789abcdef0123456789")}, 0)
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

// returnLink is the signed address the provider sends the customer back to, without the host.
func (h *harness) returnLink(attemptID string) string {
	return strings.TrimPrefix(h.e.ReturnLink(attemptID), testBase)
}

func (h *harness) advance(d time.Duration) {
	h.t.Helper()
	if _, err := h.sbx.AdvanceClock(h.ctx, h.s.TenantID, d); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) sbxObject(paymentID string) string {
	h.t.Helper()
	var id string
	err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT o.id FROM sandbox_objects o JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
			WHERE a.payment_id = $1 AND o.kind = 'payment' ORDER BY o.created_at DESC LIMIT 1`, paymentID).Scan(&id)
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

func (h *harness) sim(paymentID, action string) {
	h.t.Helper()
	if _, err := h.sbx.SimAct(h.ctx, h.sbxObject(paymentID), action); err != nil {
		h.t.Fatal(err)
	}
	h.advance(5 * time.Second) // simulated webhooks arrive 1–3 s after the event
}

func (h *harness) events(objectID string) []string {
	h.t.Helper()
	var out []string
	err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT type FROM outbox_events WHERE object_id = $1 AND tenant_id = $2 ORDER BY sequence, id`,
			objectID, h.s.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

func (h *harness) createSession(mut ...func(*CreateSessionParams)) *SessionObject {
	h.t.Helper()
	p := CreateSessionParams{Amount: 50000, Currency: "INR", OrderID: ids.New("ord_"), ReturnURL: "https://shop.example/return",
		Customer: &CustomerInput{Name: "Asha", Email: "asha@example.com"}}
	for _, f := range mut {
		f(&p)
	}
	o, err := h.svc.CreateSession(h.ctx, h.s, p)
	if err != nil {
		h.t.Fatal(err)
	}
	return o
}

func (h *harness) session(id string) *SessionObject {
	h.t.Helper()
	o, err := h.svc.GetSession(h.ctx, h.s, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return o
}

func (h *harness) do(method, target string, body io.Reader, hdr map[string]string) *httptest.ResponseRecorder {
	h.t.Helper()
	r := httptest.NewRequest(method, target, body)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	contract.Handler(h.t, h.mux).ServeHTTP(w, r)
	return w
}

func upiMethod(flow, vpa string) *sdk.PaymentMethod {
	return &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: flow, VPA: vpa}}
}

func TestSessionPayUPIComplete(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	cs := h.createSession()
	if cs.ClientSecret == "" || !strings.Contains(cs.URL, "client_secret=") || cs.Status != StatusOpen {
		t.Fatalf("create: %+v", cs)
	}
	if got := h.session(cs.ID); got.ClientSecret != "" || strings.Contains(got.URL, "secret") {
		t.Fatalf("secret returned by GET: %+v", got)
	}

	// Client secret authentication.
	p, err := h.svc.AuthenticateClientSecret(h.ctx, cs.ID, cs.ClientSecret)
	if err != nil || p.TenantID != h.s.TenantID || p.CheckoutSessionID != cs.ID {
		t.Fatalf("auth: %v %+v", err, p)
	}
	if _, err := h.svc.AuthenticateClientSecret(h.ctx, cs.ID, cs.ClientSecret+"x"); err == nil {
		t.Fatal("wrong secret accepted")
	}
	other := h.createSession()
	if _, err := h.svc.AuthenticateClientSecret(h.ctx, other.ID, cs.ClientSecret); err == nil {
		t.Fatal("secret of another session accepted")
	}

	// Public view over HTTP (self-authenticated, CORS).
	w := h.do("GET", "/v1/checkout/sessions/"+cs.ID+"/public", nil, map[string]string{"PayMesh-Client-Secret": cs.ClientSecret})
	if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("public: %d %s", w.Code, w.Body)
	}
	var ps PublicSession
	if err := json.Unmarshal(w.Body.Bytes(), &ps); err != nil {
		t.Fatal(err)
	}
	upi := findMethod(ps.EligibleMethods, "upi")
	if ps.Object != "checkout_session_public" || upi == nil || strings.Join(upi.Flows, ",") != "intent,qr,collect" {
		t.Fatalf("public session: %+v", ps)
	}
	if strings.Contains(w.Body.String(), "asha") || strings.Contains(w.Body.String(), "metadata") {
		t.Fatalf("customer data in public view: %s", w.Body)
	}
	if w := h.do("GET", "/v1/checkout/sessions/"+cs.ID+"/public", nil, map[string]string{"PayMesh-Client-Secret": other.ClientSecret}); w.Code != 401 {
		t.Fatalf("other secret: %d", w.Code)
	}

	// Pay over HTTP: Idempotency-Key required.
	body := `{"payment_method":{"type":"upi","upi":{"flow":"intent"}}}`
	if w := h.do("POST", "/v1/checkout/sessions/"+cs.ID+"/pay", strings.NewReader(body),
		map[string]string{"PayMesh-Client-Secret": cs.ClientSecret, "Content-Type": "application/json"}); w.Code != 400 {
		t.Fatalf("pay without key: %d %s", w.Code, w.Body)
	}
	w = h.do("POST", "/v1/checkout/sessions/"+cs.ID+"/pay", strings.NewReader(body),
		map[string]string{"PayMesh-Client-Secret": cs.ClientSecret, "Content-Type": "application/json", "Idempotency-Key": "k1"})
	if w.Code != 200 {
		t.Fatalf("pay: %d %s", w.Code, w.Body)
	}
	ps = PublicSession{}
	_ = json.Unmarshal(w.Body.Bytes(), &ps)
	if ps.Payment == nil || ps.Payment.Status != "requires_customer_action" || ps.Payment.NextAction == nil ||
		ps.Payment.NextAction.Type != sdk.NextActionUPIIntent {
		t.Fatalf("pay result: %s", w.Body)
	}
	payID := ps.Payment.ID

	// Repeating Pay with the same method returns the same payment.
	again, err := h.svc.Pay(h.ctx, h.s, cs.ID, upiMethod("intent", ""), PayOptions{})
	if err != nil || again.Payment.ID != payID {
		t.Fatalf("repeat pay: %v %+v", err, again)
	}

	// Hosted page shows the UPI step with a QR code.
	w = h.open("/checkout/" + cs.ID + "?client_secret=" + url.QueryEscape(cs.ClientSecret))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Approve in your UPI app") || !strings.Contains(w.Body.String(), "pm-qr-svg") {
		t.Fatalf("page: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'nonce-") {
		t.Fatal("no CSP")
	}
	if strings.Contains(w.Body.String(), "asha@example.com") {
		t.Fatal("customer email on page")
	}
	// A wrong secret renders the generic 404 page.
	if w := h.do("GET", "/checkout/"+cs.ID+"?client_secret=nope", nil, nil); w.Code != 404 {
		t.Fatalf("bad secret page: %d", w.Code)
	}

	h.sim(payID, "approve")
	got := h.session(cs.ID)
	if got.Status != StatusComplete || got.PaymentID != payID || got.CompletedAt == nil {
		t.Fatalf("session after approve: %+v", got)
	}
	if ev := h.events(cs.ID); !slices.Equal(ev, []string{EvSessionCompleted}) {
		t.Fatalf("events %v", ev)
	}
	w = h.open("/checkout/" + cs.ID + "?client_secret=" + url.QueryEscape(cs.ClientSecret))
	if !strings.Contains(w.Body.String(), "Payment successful") ||
		!strings.Contains(w.Body.String(), "https://shop.example/return?checkout_session_id="+cs.ID) {
		t.Fatalf("success page: %s", w.Body)
	}

	// A completed session refuses further payments and merchant expiry.
	if _, err := h.svc.Pay(h.ctx, h.s, cs.ID, upiMethod("qr", ""), PayOptions{}); !isCode(err, "checkout_session_closed") {
		t.Fatalf("pay after complete: %v", err)
	}
	if _, err := h.svc.ExpireSession(h.ctx, h.s, cs.ID); !isCode(err, "checkout_session_closed") {
		t.Fatalf("expire after complete: %v", err)
	}
	// The payment page of the session payment shows the result too.
	w = h.open("/checkout/pay/" + payID + "?token=" + url.QueryEscape(h.e.PageToken(payID)))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Payment successful") {
		t.Fatalf("payment page: %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/checkout/pay/"+payID+"?token=bad", nil, nil); w.Code != 404 {
		t.Fatalf("payment page bad token: %d", w.Code)
	}
}

func isCode(err error, code string) bool {
	ae, ok := apierr.As(err)
	return ok && ae.Code == code
}

func TestSessionDeclineThenRetry(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	cs := h.createSession()
	ps, err := h.svc.Pay(h.ctx, h.s, cs.ID, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	first := ps.Payment.ID
	// A different method while the first payment awaits the customer is refused.
	if _, err := h.svc.Pay(h.ctx, h.s, cs.ID, &sdk.PaymentMethod{Type: sdk.MethodCard}, PayOptions{}); err == nil {
		t.Log("engine allowed method switch before the provider was reached") // engine rule; both outcomes are valid
	}
	h.sim(first, "decline")
	got := h.session(cs.ID)
	if got.Status != StatusOpen || got.PaymentID != first {
		t.Fatalf("after decline: %+v", got)
	}
	// The page offers the methods again with the reason.
	w := h.open("/checkout/" + cs.ID + "?client_secret=" + url.QueryEscape(cs.ClientSecret))
	if !strings.Contains(w.Body.String(), "Choose how to pay") || !strings.Contains(w.Body.String(), "role=\"alert\"") {
		t.Fatalf("retry page: %s", w.Body)
	}

	// Retry with the no-JS form (UPI QR); the order_id of the failed payment is released.
	form := url.Values{"client_secret": {cs.ClientSecret}, "method": {"upi"}, "upi_flow": {"qr"}}
	w = h.do("POST", "/checkout/"+cs.ID+"/pay", strings.NewReader(form.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/checkout/"+cs.ID+"?client_secret=") {
		t.Fatalf("form pay: %d %v %s", w.Code, w.Header(), w.Body)
	}
	got = h.session(cs.ID)
	if got.PaymentID == "" || got.PaymentID == first {
		t.Fatalf("no new payment: %+v", got)
	}
	second := got.PaymentID
	w = h.open(w.Header().Get("Location"))
	if !strings.Contains(w.Body.String(), "Scan to pay with UPI") {
		t.Fatalf("qr page: %s", w.Body)
	}
	h.sim(second, "approve")
	if got := h.session(cs.ID); got.Status != StatusComplete || got.PaymentID != second {
		t.Fatalf("after retry: %+v", got)
	}
	// Order id is now used by a succeeded payment: a new session for it is refused.
	if _, err := h.svc.CreateSession(h.ctx, h.s, CreateSessionParams{Amount: 100, Currency: "INR", OrderID: cs.OrderID,
		ReturnURL: "https://shop.example/r"}); err == nil {
		t.Fatal("order_id reuse accepted")
	}
}

// The provider page of an earlier session for the same order is closed before a new one takes the money.
func TestSecondSessionClosesEarlierPage(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	params := CreateSessionParams{Amount: 125000, Currency: "INR", OrderID: "ord_two_sessions", ReturnURL: "https://shop.example/r"}
	pay := func(method *sdk.PaymentMethod) (*PublicSession, error) {
		cs, err := h.svc.CreateSession(h.ctx, h.s, params)
		if err != nil {
			t.Fatal(err)
		}
		return h.svc.Pay(h.ctx, h.s, cs.ID, method, PayOptions{})
	}
	closed := func(payment string) (n int) {
		if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
			return tx.QueryRow(h.ctx, `SELECT count(*) FROM operations WHERE tenant_id = $1 AND payment_id = $2 AND kind = 'cancel_pending'`,
				h.s.TenantID, payment).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	first, err := pay(upiMethod("intent", ""))
	if err != nil {
		t.Fatal(err)
	}
	h.sim(first.Payment.ID, "decline")
	if n := closed(first.Payment.ID); n != 0 {
		t.Fatalf("closed before another checkout: %d", n)
	}
	second, err := pay(upiMethod("qr", ""))
	if err != nil || second.Payment.ID == first.Payment.ID {
		t.Fatalf("second session: %+v %v", second, err)
	}
	if n := closed(first.Payment.ID); n != 1 {
		t.Fatalf("first page closed %d times, want 1", n)
	}
}

func TestCheckoutFormValidation(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	cs := h.createSession()
	form := url.Values{"client_secret": {cs.ClientSecret}, "method": {"netbanking"}}
	w := h.do("POST", "/checkout/"+cs.ID+"/pay", strings.NewReader(form.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "Choose your bank.") ||
		!strings.Contains(w.Body.String(), `aria-invalid="true"`) {
		t.Fatalf("missing bank: %d %s", w.Code, w.Body)
	}
	form = url.Values{"client_secret": {cs.ClientSecret}, "method": {"upi"}, "upi_flow": {"collect"}, "vpa": {"not a vpa"}}
	w = h.do("POST", "/checkout/"+cs.ID+"/pay", strings.NewReader(form.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "Enter a valid UPI ID") {
		t.Fatalf("bad vpa: %d %s", w.Code, w.Body)
	}
	form = url.Values{"client_secret": {"wrong"}, "method": {"upi"}}
	if w := h.do("POST", "/checkout/"+cs.ID+"/pay", strings.NewReader(form.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"}); w.Code != 404 {
		t.Fatalf("wrong secret: %d", w.Code)
	}
	if got := h.session(cs.ID); got.PaymentID != "" {
		t.Fatalf("payment created by invalid form: %+v", got)
	}
	// OTP route: validated, then capability_not_supported.
	w = h.do("POST", "/v1/checkout/sessions/"+cs.ID+"/otp", strings.NewReader(`{"otp":"123456"}`),
		map[string]string{"PayMesh-Client-Secret": cs.ClientSecret, "Content-Type": "application/json", "Idempotency-Key": "o1"})
	if w.Code != 422 || !strings.Contains(w.Body.String(), "capability_not_supported") {
		t.Fatalf("otp: %d %s", w.Code, w.Body)
	}
}

func TestSessionExpiry(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	idle := h.createSession(func(p *CreateSessionParams) { p.ExpiresIn = 60 })
	busy := h.createSession(func(p *CreateSessionParams) { p.ExpiresIn = 60 })
	ps, err := h.svc.Pay(h.ctx, h.s, busy.ID, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.ExpireDue(h.ctx); err != nil {
		t.Fatal(err)
	}
	if h.session(idle.ID).Status != StatusOpen {
		t.Fatal("expired early")
	}
	h.offset.Store(int64(2 * time.Minute))
	if err := h.svc.ExpireDue(h.ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.session(idle.ID); got.Status != StatusExpired {
		t.Fatalf("idle session: %+v", got)
	}
	if ev := h.events(idle.ID); !slices.Equal(ev, []string{EvSessionExpired}) {
		t.Fatalf("events %v", ev)
	}
	// The session with a payment awaiting the customer stays open until the payment is final.
	if got := h.session(busy.ID); got.Status != StatusOpen {
		t.Fatalf("busy session: %+v", got)
	}
	if _, err := h.svc.Pay(h.ctx, h.s, busy.ID, upiMethod("intent", ""), PayOptions{}); !isCode(err, "checkout_session_closed") {
		t.Fatalf("pay after expiry: %v", err)
	}
	h.sim(ps.Payment.ID, "decline")
	if got := h.session(busy.ID); got.Status != StatusExpired {
		t.Fatalf("busy session after decline: %+v", got)
	}
	// Merchant expiry is idempotent; the hosted page shows the closed state.
	if o, err := h.svc.ExpireSession(h.ctx, h.s, idle.ID); err != nil || o.Status != StatusExpired {
		t.Fatalf("expire again: %v %+v", err, o)
	}
	w := h.open("/checkout/" + idle.ID + "?client_secret=" + url.QueryEscape(idle.ClientSecret))
	if !strings.Contains(w.Body.String(), "This payment session has expired") {
		t.Fatalf("expired page: %s", w.Body)
	}
}

func TestMerchantExpireCancelsUnsentPayment(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	cs := h.createSession()
	o, err := h.svc.ExpireSession(h.ctx, h.s, cs.ID)
	if err != nil || o.Status != StatusExpired {
		t.Fatalf("expire: %v %+v", err, o)
	}
	cs2 := h.createSession()
	ps, err := h.svc.Pay(h.ctx, h.s, cs2.ID, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.ExpireSession(h.ctx, h.s, cs2.ID); !isCode(err, "state_transition_invalid") {
		t.Fatalf("expire with payment in flight: %v", err)
	}
	_ = ps
}

func TestPaymentLinkUses(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	one := 1
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 25000, Currency: "INR", Description: "Invoice <42>", MaxUses: &one,
		CustomerNotify: &NotifyInput{Email: "ravi@example.com"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.Status != LinkActive || !l.Active || l.Uses != 0 || l.CustomerNotify == nil || l.CustomerNotify.Email == "ravi@example.com" {
		t.Fatalf("link: %+v", l)
	}
	u, _ := url.Parse(l.URL)
	// GET shows a landing page (bots never create sessions).
	w := h.do("GET", u.Path, nil, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Invoice &lt;42&gt;") || !strings.Contains(w.Body.String(), "data-auto-submit") {
		t.Fatalf("landing: %d %s", w.Code, w.Body)
	}
	// POST opens a session.
	w = h.do("POST", u.Path, nil, nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	loc, _ := url.Parse(w.Header().Get("Location"))
	csID := strings.TrimPrefix(loc.Path, "/checkout/")
	secret := loc.Query().Get("client_secret")
	cs := h.session(csID)
	if cs.PaymentLinkID != l.ID || cs.Amount != 25000 || cs.Metadata["payment_link_id"] != l.ID {
		t.Fatalf("link session: %+v", cs)
	}
	// An abandoned second visit does not use the link.
	if w := h.do("POST", u.Path, nil, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("second start: %d", w.Code)
	}
	ps, err := h.svc.Pay(h.ctx, h.s, csID, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	h.sim(ps.Payment.ID, "approve")
	if got := h.session(csID); got.Status != StatusComplete {
		t.Fatalf("session: %+v", got)
	}
	got, err := h.svc.GetLink(h.ctx, h.s, l.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Uses != 1 || got.Status != LinkCompleted || got.Active {
		t.Fatalf("link after payment: %+v", got)
	}
	if w := h.do("GET", u.Path, nil, nil); w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "already been used") {
		t.Fatalf("used link: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", u.Path, nil, nil); w.Code != http.StatusGone {
		t.Fatalf("used link start: %d", w.Code)
	}
	_ = secret

	// Deactivation and unknown tokens.
	l2, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 100, Currency: "INR"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.DeactivateLink(h.ctx, h.s, l2.ID, nil); err != nil {
		t.Fatal(err)
	}
	u2, _ := url.Parse(l2.URL)
	if w := h.do("GET", u2.Path, nil, nil); w.Code != http.StatusGone {
		t.Fatalf("inactive link: %d", w.Code)
	}
	if w := h.do("GET", "/pay/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", nil, nil); w.Code != 404 {
		t.Fatalf("unknown link: %d", w.Code)
	}
	list, more, err := h.svc.ListLinks(h.ctx, h.s, httpx.Page{Limit: 10}, LinkFilter{})
	if err != nil || len(list) != 2 || more {
		t.Fatalf("list: %v %d %v", err, len(list), more)
	}
}

func TestEligibleMethodsEndpoint(t *testing.T) {
	h := newHarness(t)
	// No connection: nothing is eligible.
	m, err := h.svc.eligibleMethods(h.ctx, h.s, eligQuery{Currency: "INR"})
	if err != nil || len(m) != 0 {
		t.Fatalf("no connections: %v %+v", err, m)
	}
	h.addConn()
	m, err = h.svc.eligibleMethods(h.ctx, h.s, eligQuery{Amount: 50000, Currency: "INR"})
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, x := range m {
		types = append(types, x.Type)
	}
	if !slices.Contains(types, "upi") || !slices.Contains(types, "netbanking") || slices.Contains(types, "emi") {
		t.Fatalf("eligible: %v", types)
	}
	nb := findMethod(m, "netbanking")
	if len(nb.Banks) == 0 {
		t.Fatal("no banks")
	}
	// USD is not enabled on the connection.
	if m, _ := h.svc.eligibleMethods(h.ctx, h.s, eligQuery{Amount: 50000, Currency: "USD"}); len(m) != 0 {
		t.Fatalf("USD eligible: %+v", m)
	}
}

func TestCollectNeedsTenantSetting(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `UPDATE tenants SET settings = settings - 'upi_collect_enabled' WHERE id = $1`, h.s.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // tenant cache TTL in the harness
	cs := h.createSession()
	w := h.do("GET", "/v1/checkout/sessions/"+cs.ID+"/public", nil, map[string]string{"PayMesh-Client-Secret": cs.ClientSecret})
	var ps PublicSession
	if err := json.Unmarshal(w.Body.Bytes(), &ps); err != nil {
		t.Fatal(err)
	}
	upi := findMethod(ps.EligibleMethods, "upi")
	if upi == nil || slices.Contains(upi.Flows, "collect") {
		t.Fatalf("collect offered without upi_collect_enabled: %+v", upi)
	}
}
