package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// Spec 12.5.1 (TST-PAY) and 12.5.2 (TST-IDM) test plans, exercised through the HTTP API.
//
// planEnv is the newITest harness (real engine, throwaway database, sandbox adapter) with two
// test-only additions: the sandbox is wrapped by countingSandbox, which counts provider calls
// per connection and operation and records create requests as the adapter receives them, and
// the engine clock can be moved with the sandbox clock (POST /v1/admin/sandbox/clock/advance
// moves both here, as the scenario runner does). Each subtest works in its own tenant, so its
// connections, risk rules and counters are isolated.

// countingSandbox wraps the sandbox adapter (embedding keeps every optional interface).
type countingSandbox struct {
	*all.Sandbox

	mu      sync.Mutex
	calls   map[string]int                        // "conn_id.op" → calls
	creates map[string][]sdk.CreatePaymentRequest // conn_id → create requests received
}

func (c *countingSandbox) count(connID, op string) {
	c.mu.Lock()
	c.calls[connID+"."+op]++
	c.mu.Unlock()
}

// Calls returns the number of op calls on a connection.
func (c *countingSandbox) Calls(connID, op string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[connID+"."+op]
}

func (c *countingSandbox) lastCreate(connID string) (sdk.CreatePaymentRequest, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.creates[connID]
	if len(l) == 0 {
		return sdk.CreatePaymentRequest{}, false
	}
	return l[len(l)-1], true
}

// CreatePayment implements sdk.Provider.
func (c *countingSandbox) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	c.mu.Lock()
	c.calls[conn.ID+".create"]++
	c.creates[conn.ID] = append(c.creates[conn.ID], req)
	c.mu.Unlock()
	return c.Sandbox.CreatePayment(ctx, conn, req)
}

// Capabilities implements sdk.Provider. The sandbox's currency list gains JPY (exponent 0)
// and KWD (exponent 3) so TST-PAY-006/007 can enable them on a connection.
func (c *countingSandbox) Capabilities(ctx context.Context, conn sdk.Connection) (sdk.Capabilities, error) {
	caps, err := c.Sandbox.Capabilities(ctx, conn)
	caps.Currencies = append(append([]string{}, caps.Currencies...), "JPY", "KWD")
	return caps, err
}

// GetPayment implements sdk.Provider.
func (c *countingSandbox) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	c.count(conn.ID, "status")
	return c.Sandbox.GetPayment(ctx, conn, ref)
}

// CancelPending implements sdk.Canceller.
func (c *countingSandbox) CancelPending(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	c.count(conn.ID, "cancel")
	return c.Sandbox.CancelPending(ctx, conn, ref)
}

// Capture implements sdk.Capturer.
func (c *countingSandbox) Capture(ctx context.Context, conn sdk.Connection, req sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	c.count(conn.ID, "capture")
	return c.Sandbox.Capture(ctx, conn, req)
}

// Void implements sdk.Voider.
func (c *countingSandbox) Void(ctx context.Context, conn sdk.Connection, req sdk.VoidRequest) (sdk.PaymentObservation, error) {
	c.count(conn.ID, "void")
	return c.Sandbox.Void(ctx, conn, req)
}

// Provider calls of every kind made on a connection.
func (c *countingSandbox) total(connID string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for k, v := range c.calls {
		if strings.HasPrefix(k, connID+".") {
			n += v
		}
	}
	return n
}

// lockedBuffer collects log output from concurrent handlers.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type planEnv struct {
	*itest
	cs   *countingSandbox
	off  atomic.Int64 // engine clock offset (ns)
	logs *lockedBuffer
	idem *idempotency.Store
}

// idemRetention is the spec default retention (04 §4.1.3: 30 days).
const idemRetention = 30 * 24 * time.Hour

func newPlanEnv(t *testing.T) *planEnv {
	t.Helper()
	d := testdb.New(t)
	contract.Events(t, d)
	ctx := context.Background()
	pe := &planEnv{itest: &itest{t: t, ctx: ctx, d: d}, logs: &lockedBuffer{}}
	it := pe.itest
	it.s = db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_plan"), Environment: "test"}
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	it.v = vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(pe.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	it.sbx = all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: "http://localhost:8080"})
	pe.cs = &countingSandbox{Sandbox: it.sbx, calls: map[string]int{}, creates: map[string][]sdk.CreatePaymentRequest{}}
	it.reg, err = registry.New(d, it.v, append(all.Providers(), pe.cs), "http://localhost:8080", true, log)
	if err != nil {
		t.Fatal(err)
	}
	it.sbx.SetHooks(it.deliver, func(ctx context.Context, id string) (sdk.Connection, error) {
		c, err := it.reg.GetAny(ctx, id)
		if err != nil {
			return sdk.Connection{}, err
		}
		return it.reg.SDKConn(c), nil
	})
	facts := &risk.PGFacts{DB: d, Pepper: []byte("test-pepper-0123456789abcdef")}
	tc := &tenant.Cache{DB: d, TTL: time.Millisecond}
	it.e = payments.New(d, it.v, it.reg, health.New(health.Config{}, nil), &risk.Engine{Facts: facts}, facts, tc,
		"http://localhost:8080", []byte("page-token-key-0123456789abcdef"), log)
	it.e.CreateDeadline, it.e.InquiryDeadline = 5*time.Second, 3*time.Second
	it.e.Now = func() time.Time { return time.Now().Add(time.Duration(pe.off.Load())) }
	pe.idem = &idempotency.Store{DB: d, Retention: idemRetention, Lock: 30 * time.Second}
	it.srv, err = New(Config{
		DB: d, Keys: auth.NewKeys(d, []byte("api-test-pepper-0123456789abcdef")), Users: &auth.Users{DB: d},
		Idempotency: pe.idem, Payments: it.e, Tenants: tc, Sandbox: it.sbx, SandboxEnabled: true,
		Logger: log, Metrics: metrics.NewRegistry(), BaseURL: "http://localhost:8080",
		PageKey: []byte("api-test-page-key-0123456789abcdef"),
		// The sandbox clock moved (and its due webhooks were delivered); PayMesh's own clock
		// follows and its timers run, as in the scenario runner (IMPLEMENTATION_NOTES §10.2).
		OnSandboxClockAdvance: func(ctx context.Context, _ string, d time.Duration) error {
			pe.off.Add(int64(d))
			if err := it.e.ExpireDue(ctx); err != nil {
				return err
			}
			return it.e.PollAttempts(ctx)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { it.srv.Close(context.Background()) })
	it.h = it.srv.Handler()
	return pe
}

// planTenant is one tenant/environment with a secret API key.
type planTenant struct {
	s  db.Scope
	ah []string
}

// tenant seeds a fresh tenant with a secret key for env.
func (pe *planEnv) tenant(t *testing.T, env string) *planTenant {
	t.Helper()
	id := testdb.SeedTenant(t, pe.d, ids.New("ten_"))
	return pe.tenantEnv(t, id, env)
}

func (pe *planEnv) tenantEnv(t *testing.T, id, env string) *planTenant {
	t.Helper()
	return &planTenant{s: db.Scope{TenantID: id, Environment: env}, ah: bearerH(pe.key(id, env, "secret"))}
}

// hdr returns the tenant's auth header plus an Idempotency-Key (when key is not empty).
func (tn *planTenant) hdr(key string, more ...string) []string {
	h := with(tn.ah, more...)
	if key != "" {
		h = with(h, HeaderIdempotencyKey, key)
	}
	return h
}

type connSpec struct {
	methods    string // enabled_methods JSON
	currencies string // currencies array literal
	order      int
	settings   map[string]any
}

const upiOnly = `{"upi":["intent","qr","collect"]}`

// conn inserts an active sandbox connection for the tenant.
func (pe *planEnv) conn(t *testing.T, tn *planTenant, cs connSpec) string {
	t.Helper()
	if cs.methods == "" {
		cs.methods = `{"upi":["intent","qr","collect"],"card":[],"netbanking":[],"wallet":[]}`
	}
	if cs.currencies == "" {
		cs.currencies = "{INR}"
	}
	if cs.settings == nil {
		cs.settings = map[string]any{}
	}
	settings, _ := json.Marshal(cs.settings)
	id := ids.New(ids.Connection)
	err := pe.d.Tenant(pe.ctx, tn.s, func(tx db.Tx) error {
		if _, err := tx.Exec(pe.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies, settings, routing_order)
			VALUES ($1,$2,$3,'sandbox',$4,'active',$5,$6,$7,$8)`, id, tn.s.TenantID, tn.s.Environment, "Sandbox "+id[len(id)-4:],
			cs.methods, cs.currencies, settings, cs.order); err != nil {
			return err
		}
		return pe.v.PutSecrets(pe.ctx, tx, vault.SecretRef{Scope: tn.s, OwnerType: "connection", OwnerID: id},
			map[string][]byte{"webhook_secret": []byte("whsec_test_0123456789abcdef0123456789")}, 0)
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// sysCount runs a count query in a system transaction.
func (pe *planEnv) sysCount(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pe.d.System(pe.ctx, func(tx db.Tx) error { return tx.QueryRow(pe.ctx, q, args...).Scan(&n) }); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (pe *planEnv) paymentRows(t *testing.T, tn *planTenant) int {
	t.Helper()
	return pe.sysCount(t, `SELECT count(*) FROM payments WHERE tenant_id = $1 AND environment = $2`, tn.s.TenantID, tn.s.Environment)
}

func (pe *planEnv) attemptRows(t *testing.T, paymentID string) int {
	t.Helper()
	return pe.sysCount(t, `SELECT count(*) FROM payment_attempts WHERE payment_id = $1`, paymentID)
}

func (pe *planEnv) decisionRows(t *testing.T, paymentID string) int {
	t.Helper()
	return pe.sysCount(t, `SELECT count(*) FROM routing_decisions WHERE payment_id = $1`, paymentID)
}

// events returns the outbox event types of an object in emission order.
func (pe *planEnv) events(t *testing.T, objectID string) []string {
	t.Helper()
	var out []string
	err := pe.d.System(pe.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(pe.ctx, `SELECT type FROM outbox_events WHERE object_id = $1 ORDER BY sequence, created_at, id`, objectID)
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
		t.Fatal(err)
	}
	return out
}

func countOf(xs []string, s string) int {
	n := 0
	for _, x := range xs {
		if x == s {
			n++
		}
	}
	return n
}

// payBody builds a create-payment body; extra is spliced in as additional top-level fields.
func payBody(amount int64, currency, orderID, method, extra string) string {
	b := fmt.Sprintf(`{"amount":%d,"currency":%q,"order_id":%q,"payment_method":%s,"return_url":"https://merchant.example/return"`,
		amount, currency, orderID, method)
	if extra != "" {
		b += "," + extra
	}
	return b + "}"
}

const (
	upiIntent = `{"type":"upi","upi":{"flow":"intent"}}`
	cardM     = `{"type":"card","card":{"provider_hosted":true}}`
)

func (pe *planEnv) get(t *testing.T, tn *planTenant, id string) map[string]any {
	t.Helper()
	r := pe.call("GET", "/v1/payments/"+id, "", tn.ah...)
	if r.code != 200 {
		t.Fatalf("get %s: %d %s", id, r.code, r.body)
	}
	return r.json(t)
}

// wantCreated asserts a 201 and returns the payment.
func wantCreated(t *testing.T, r resp) map[string]any {
	t.Helper()
	if r.code != 201 {
		t.Fatalf("create: %d %s", r.code, r.body)
	}
	return r.json(t)
}

// planErr is the error envelope with details.
type planErr struct {
	Error struct {
		Type    string         `json:"type"`
		Code    string         `json:"code"`
		Param   string         `json:"param"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

// wantErr asserts an error response (param "-" skips the param check).
func wantErr(t *testing.T, r resp, status int, code, param string) planErr {
	t.Helper()
	var e planErr
	if err := json.Unmarshal(r.body, &e); err != nil {
		t.Fatalf("error body (%d): %s", r.code, r.body)
	}
	if r.code != status || e.Error.Code != code || (param != "-" && e.Error.Param != param) {
		t.Fatalf("got %d %s (param %q), want %d %s (param %q): %s", r.code, e.Error.Code, e.Error.Param, status, code, param, r.body)
	}
	return e
}

// sbxObject is the simulated provider payment of a payment's latest attempt.
func (pe *planEnv) sbxObject(t *testing.T, paymentID string) string {
	t.Helper()
	var id string
	if err := pe.d.System(pe.ctx, func(tx db.Tx) error {
		return tx.QueryRow(pe.ctx, `SELECT o.id FROM sandbox_objects o JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
			WHERE a.payment_id = $1 AND o.kind = 'payment' ORDER BY o.created_at DESC LIMIT 1`, paymentID).Scan(&id)
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

var simTokenRe = regexp.MustCompile(`name="token" value="([^"]+)"`)

// simApprove plays the customer approving on a sandbox simulator page (kind upi, 3ds, checkout).
func (pe *planEnv) simApprove(t *testing.T, kind, sbxID string) {
	t.Helper()
	page := pe.call("GET", "/sandbox/"+kind+"/"+sbxID, "")
	m := simTokenRe.FindSubmatch(page.body)
	if page.code != 200 || m == nil {
		t.Fatalf("simulator page %s/%s: %d %s", kind, sbxID, page.code, page.body)
	}
	form := url.Values{"token": {string(m[1])}, "action": {"approve"}}.Encode()
	r := httptest.NewRequest("POST", "/sandbox/"+kind+"/"+sbxID, strings.NewReader(form))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	pe.h.ServeHTTP(w, r)
	if w.Code != 303 {
		t.Fatalf("approve %s/%s: %d %s", kind, sbxID, w.Code, w.Body.String())
	}
}

// advance moves the sandbox and engine clocks through the API (and runs due work).
func (pe *planEnv) advance(t *testing.T, tn *planTenant, d time.Duration) {
	t.Helper()
	r := pe.call("POST", "/v1/admin/sandbox/clock/advance", fmt.Sprintf(`{"duration":%q}`, d.String()), tn.hdr(ids.New("clk_"))...)
	if r.code != 200 {
		t.Fatalf("advance: %d %s", r.code, r.body)
	}
}

func str(m map[string]any, path ...string) string {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[p]
	}
	s, _ := cur.(string)
	return s
}

func TestPlanPaymentCreation(t *testing.T) {
	pe := newPlanEnv(t)

	t.Run("TST-PAY-001 UPI intent create", func(t *testing.T) {
		// TST-PAY-001: create UPI intent 250000 INR → 201 requires_customer_action with
		// next_action.upi_intent, one attempt, one routing decision, events payment.created and
		// payment.requires_action.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		r := pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_pay001", upiIntent, ""), tn.hdr("k-pay-001")...)
		p := wantCreated(t, r)
		id := str(p, "id")
		if p["status"] != "requires_customer_action" || str(p, "next_action", "type") != "upi_intent" ||
			!strings.HasPrefix(str(p, "next_action", "upi_intent", "intent_url"), "upi://pay?") {
			t.Fatalf("payment %s", r.body)
		}
		if n := pe.attemptRows(t, id); n != 1 {
			t.Fatalf("attempts %d", n)
		}
		if n := pe.decisionRows(t, id); n != 1 {
			t.Fatalf("routing decisions %d", n)
		}
		if ev := pe.events(t, id); strings.Join(ev, ",") != "payment.created,payment.requires_action" {
			t.Fatalf("events %v", ev)
		}
		if n := pe.cs.Calls(conn, "create"); n != 1 {
			t.Fatalf("provider creates %d", n)
		}
	})

	invalid := []struct {
		id, name, amount, currency string
		code, param                string
	}{
		// TST-PAY-002: amount = 0 → 400 amount_invalid, no rows.
		{"TST-PAY-002", "amount zero", "0", `"INR"`, "amount_invalid", "amount"},
		// TST-PAY-003: amount = 1.5 (JSON number with a fraction) → 400 amount_invalid.
		{"TST-PAY-003", "fractional amount", "1.5", `"INR"`, "amount_invalid", "amount"},
		// TST-PAY-004: amount = 10^15 + 1 → 400 amount_invalid.
		{"TST-PAY-004", "amount above the maximum", "1000000000000001", `"INR"`, "amount_invalid", "amount"},
		// TST-PAY-005: currency = "inr" (lower case) → 400 currency_invalid.
		{"TST-PAY-005", "lower-case currency", "250000", `"inr"`, "currency_invalid", "currency"},
	}
	for _, c := range invalid {
		t.Run(c.id+" "+c.name, func(t *testing.T) {
			tn := pe.tenant(t, "test")
			conn := pe.conn(t, tn, connSpec{})
			body := fmt.Sprintf(`{"amount":%s,"currency":%s,"order_id":"ord_inv","payment_method":"upi"}`, c.amount, c.currency)
			wantErr(t, pe.call("POST", "/v1/payments", body, tn.hdr("k-"+c.id)...), 400, c.code, c.param)
			if n := pe.paymentRows(t, tn); n != 0 {
				t.Fatalf("%d payment rows written", n)
			}
			if n := pe.cs.total(conn); n != 0 {
				t.Fatalf("%d provider calls", n)
			}
		})
	}

	exponents := []struct {
		id, currency string
		amount       int64
		exp          int
		decimal      string
	}{
		// TST-PAY-006: JPY enabled, amount 500 JPY → the adapter receives 500 with exponent 0.
		{"TST-PAY-006", "JPY", 500, 0, "500"},
		// TST-PAY-007: KWD enabled, amount 1234 KWD → the adapter receives exactly 1.234.
		{"TST-PAY-007", "KWD", 1234, 3, "1.234"},
	}
	for _, c := range exponents {
		t.Run(c.id+" "+c.currency+" exponent", func(t *testing.T) {
			tn := pe.tenant(t, "test")
			conn := pe.conn(t, tn, connSpec{currencies: "{" + c.currency + "}"})
			p := wantCreated(t, pe.call("POST", "/v1/payments", payBody(c.amount, c.currency, "ord_"+c.currency, cardM, ""), tn.hdr("k-"+c.id)...))
			if p["amount"] != float64(c.amount) || p["currency"] != c.currency || p["status"] != "requires_customer_action" {
				t.Fatalf("payment %v", p)
			}
			req, ok := pe.cs.lastCreate(conn)
			if !ok {
				t.Fatal("the adapter received no create request")
			}
			exp, err := sdk.CurrencyExponent(req.Amount.Currency)
			if err != nil {
				t.Fatal(err)
			}
			dec, _ := sdk.FormatDecimal(req.Amount.Amount, req.Amount.Currency)
			if req.Amount != (sdk.Money{Amount: c.amount, Currency: c.currency}) || exp != c.exp || dec != c.decimal {
				t.Fatalf("adapter received %+v (exponent %d, decimal %s), want %d %s exponent %d = %s",
					req.Amount, exp, dec, c.amount, c.currency, c.exp, c.decimal)
			}
		})
	}

	t.Run("TST-PAY-008 unknown field", func(t *testing.T) {
		// TST-PAY-008: unknown field "amout" → 400 unknown_field with param amout.
		tn := pe.tenant(t, "test")
		pe.conn(t, tn, connSpec{})
		body := `{"amout":250000,"amount":250000,"currency":"INR","order_id":"ord_pay008","payment_method":"upi"}`
		wantErr(t, pe.call("POST", "/v1/payments", body, tn.hdr("k-pay-008")...), 400, "unknown_field", "amout")
		if n := pe.paymentRows(t, tn); n != 0 {
			t.Fatalf("%d payment rows written", n)
		}
	})

	t.Run("TST-PAY-009 order_id uniqueness", func(t *testing.T) {
		// TST-PAY-009: order uniqueness on (default); two payments with the same order_id and
		// different idempotency keys → the second is 409 order_id_duplicate.
		tn := pe.tenant(t, "test")
		pe.conn(t, tn, connSpec{})
		first := wantCreated(t, pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_dup", upiIntent, ""), tn.hdr("k-pay-009a")...))
		r := pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_dup", upiIntent, ""), tn.hdr("k-pay-009b")...)
		e := wantErr(t, r, 409, "order_id_duplicate", "order_id")
		if e.Error.Details["payment_id"] != first["id"] {
			t.Fatalf("details %v, want payment_id %v", e.Error.Details, first["id"])
		}
		if n := pe.paymentRows(t, tn); n != 1 {
			t.Fatalf("%d payment rows", n)
		}
	})

	t.Run("TST-PAY-010 missing Idempotency-Key", func(t *testing.T) {
		// TST-PAY-010: missing Idempotency-Key → 400 idempotency_key_required.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		wantErr(t, pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_pay010", upiIntent, ""), tn.ah...),
			400, "idempotency_key_required", HeaderIdempotencyKey)
		if n := pe.paymentRows(t, tn); n != 0 || pe.cs.total(conn) != 0 {
			t.Fatalf("%d payment rows, %d provider calls", n, pe.cs.total(conn))
		}
	})

	t.Run("TST-PAY-011 card number in metadata", func(t *testing.T) {
		// TST-PAY-011: metadata with a Luhn-valid 16-digit string → 400 invalid_request; the
		// value is never logged (REQ-PCI-001).
		tn := pe.tenant(t, "test")
		pe.conn(t, tn, connSpec{})
		const pan = "4111111111111111"
		r := pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_pay011", upiIntent, `"metadata":{"note":"`+pan+`"}`),
			tn.hdr("k-pay-011")...)
		wantErr(t, r, 400, "invalid_request", "metadata.note")
		if strings.Contains(string(r.body), pan) {
			t.Fatalf("error echoes the card number: %s", r.body)
		}
		if n := pe.paymentRows(t, tn); n != 0 {
			t.Fatalf("%d payment rows written", n)
		}
		logs := pe.logs.String()
		if !strings.Contains(logs, "card data rejected") {
			t.Fatal("the rejection was not logged")
		}
		if strings.Contains(logs, pan) || strings.Contains(logs, "411111") {
			t.Fatal("the card number reached the log")
		}
	})

	t.Run("TST-PAY-012 confirm false", func(t *testing.T) {
		// TST-PAY-012: confirm: false → created, no provider call.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		p := wantCreated(t, pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_pay012", upiIntent, `"confirm":false`), tn.hdr("k-pay-012")...))
		if p["status"] != "created" || p["next_action"] != nil {
			t.Fatalf("payment %v", p)
		}
		if n := pe.cs.total(conn); n != 0 {
			t.Fatalf("%d provider calls", n)
		}
		if n := pe.attemptRows(t, str(p, "id")); n != 0 {
			t.Fatalf("%d attempts", n)
		}
	})

	t.Run("TST-PAY-013 confirm created payment", func(t *testing.T) {
		// TST-PAY-013: confirm a created payment → routed, attempt created.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		p := wantCreated(t, pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_pay013", upiIntent, `"confirm":false`), tn.hdr("k-pay-013")...))
		id := str(p, "id")
		r := pe.call("POST", "/v1/payments/"+id+"/confirm", `{}`, tn.hdr("k-pay-013-confirm")...)
		if r.code != 200 {
			t.Fatalf("confirm: %d %s", r.code, r.body)
		}
		c := r.json(t)
		if c["status"] != "requires_customer_action" || c["connection_id"] != conn || str(c, "next_action", "type") != "upi_intent" {
			t.Fatalf("confirmed %s", r.body)
		}
		if pe.attemptRows(t, id) != 1 || pe.decisionRows(t, id) != 1 || pe.cs.Calls(conn, "create") != 1 {
			t.Fatalf("attempts %d decisions %d creates %d", pe.attemptRows(t, id), pe.decisionRows(t, id), pe.cs.Calls(conn, "create"))
		}
	})

	t.Run("TST-PAY-014 forced connection", func(t *testing.T) {
		// TST-PAY-014: two connections, routing.connection_id forces the second → the second is
		// used and the routing decision records forced_by_request.
		tn := pe.tenant(t, "test")
		first := pe.conn(t, tn, connSpec{order: 0})
		second := pe.conn(t, tn, connSpec{order: 1})
		p := wantCreated(t, pe.call("POST", "/v1/payments",
			payBody(250000, "INR", "ord_pay014", upiIntent, `"routing":{"connection_id":"`+second+`"}`), tn.hdr("k-pay-014")...))
		id := str(p, "id")
		if p["connection_id"] != second {
			t.Fatalf("routed to %v, want %s", p["connection_id"], second)
		}
		if pe.cs.Calls(first, "create") != 0 || pe.cs.Calls(second, "create") != 1 {
			t.Fatalf("creates first=%d second=%d", pe.cs.Calls(first, "create"), pe.cs.Calls(second, "create"))
		}
		forced := pe.sysCount(t, `SELECT count(*) FROM routing_decisions WHERE payment_id = $1 AND (result->>'forced_by_request')::boolean
			AND result->>'selected_connection_id' = $2`, id, second)
		if forced != 1 {
			var raw string
			_ = pe.d.System(pe.ctx, func(tx db.Tx) error {
				return tx.QueryRow(pe.ctx, `SELECT result::text FROM routing_decisions WHERE payment_id = $1`, id).Scan(&raw)
			})
			t.Fatalf("decision does not record forced_by_request for %s: %s", second, raw)
		}
	})

	t.Run("TST-PAY-015 no eligible provider", func(t *testing.T) {
		// TST-PAY-015: no connection supports netbanking → 422 routing_no_eligible_provider with
		// one exclusion per connection.
		tn := pe.tenant(t, "test")
		a := pe.conn(t, tn, connSpec{methods: upiOnly, order: 0})
		b := pe.conn(t, tn, connSpec{methods: upiOnly, order: 1})
		r := pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_pay015", `{"type":"netbanking","netbanking":{"bank_code":"HDFC"}}`, ""),
			tn.hdr("k-pay-015")...)
		e := wantErr(t, r, 422, "routing_no_eligible_provider", "-")
		ex, _ := e.Error.Details["exclusions"].([]any)
		got := map[string]string{}
		for _, x := range ex {
			m, _ := x.(map[string]any)
			got[str(m, "connection_id")] = str(m, "reason")
		}
		if len(got) != 2 || got[a] == "" || got[b] == "" {
			t.Fatalf("exclusions %v, want one per connection (%s, %s)", ex, a, b)
		}
		if pe.cs.total(a)+pe.cs.total(b) != 0 {
			t.Fatal("a provider was called")
		}
	})

	t.Run("TST-PAY-016 manual capture on UPI", func(t *testing.T) {
		// TST-PAY-016: capture_method manual on UPI → 422 capability_not_supported.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		r := pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_pay016", upiIntent, `"capture_method":"manual"`), tn.hdr("k-pay-016")...)
		wantErr(t, r, 422, "capability_not_supported", "capture_method")
		if pe.paymentRows(t, tn) != 0 || pe.cs.total(conn) != 0 {
			t.Fatal("rows written or provider called")
		}
	})

	t.Run("TST-PAY-017 decline is a result", func(t *testing.T) {
		// TST-PAY-017: magic 250001 → 201 failed with failure_code; not an HTTP error.
		tn := pe.tenant(t, "test")
		pe.conn(t, tn, connSpec{})
		p := wantCreated(t, pe.call("POST", "/v1/payments", payBody(250001, "INR", "ord_pay017", upiIntent, ""), tn.hdr("k-pay-017")...))
		if p["status"] != "failed" || p["failure_code"] != "upi_customer_declined" {
			t.Fatalf("payment %v", p)
		}
		if ev := pe.events(t, str(p, "id")); countOf(ev, "payment.failed") != 1 {
			t.Fatalf("events %v", ev)
		}
	})

	t.Run("TST-PAY-018 3DS challenge", func(t *testing.T) {
		// TST-PAY-018: magic 250016 → next_action.redirect to the challenge; after approval the
		// payment succeeds.
		tn := pe.tenant(t, "test")
		pe.conn(t, tn, connSpec{})
		p := wantCreated(t, pe.call("POST", "/v1/payments", payBody(250016, "INR", "ord_pay018", cardM, ""), tn.hdr("k-pay-018")...))
		id := str(p, "id")
		sbx := pe.sbxObject(t, id)
		if p["status"] != "requires_customer_action" || str(p, "next_action", "type") != "redirect" ||
			str(p, "next_action", "redirect", "url") != "http://localhost:8080/sandbox/3ds/"+sbx {
			t.Fatalf("payment %v", p)
		}
		pe.simApprove(t, "3ds", sbx)
		pe.advance(t, tn, 5*time.Second) // simulated webhook delivery
		if g := pe.get(t, tn, id); g["status"] != "succeeded" {
			t.Fatalf("after 3DS approval: %v", g)
		}
		if ev := pe.events(t, id); countOf(ev, "payment.succeeded") != 1 {
			t.Fatalf("events %v", ev)
		}
	})

	t.Run("TST-PAY-021 cancel awaiting customer", func(t *testing.T) {
		// TST-PAY-021: cancel requires_customer_action → cancelled; the provider's
		// CancelPending is called once.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		id := str(wantCreated(t, pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_pay021", upiIntent, ""), tn.hdr("k-pay-021")...)), "id")
		r := pe.call("POST", "/v1/payments/"+id+"/cancel", `{"reason":"requested_by_customer"}`, tn.hdr("k-pay-021-cancel")...)
		if r.code != 200 || r.json(t)["status"] != "cancelled" {
			t.Fatalf("cancel: %d %s", r.code, r.body)
		}
		if n := pe.cs.Calls(conn, "cancel"); n != 1 {
			t.Fatalf("CancelPending calls %d", n)
		}
		if ev := pe.events(t, id); countOf(ev, "payment.cancelled") != 1 {
			t.Fatalf("events %v", ev)
		}
	})

	t.Run("TST-PAY-022 cancel succeeded", func(t *testing.T) {
		// TST-PAY-022: cancel a succeeded payment → 409 state_transition_invalid.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		p := wantCreated(t, pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_pay022", upiIntent, ""),
			tn.hdr("k-pay-022", HeaderSandboxScenario, "instant_success")...))
		if p["status"] != "succeeded" {
			t.Fatalf("payment %v", p)
		}
		id := str(p, "id")
		wantErr(t, pe.call("POST", "/v1/payments/"+id+"/cancel", `{}`, tn.hdr("k-pay-022-cancel")...), 409, "state_transition_invalid", "-")
		if pe.get(t, tn, id)["status"] != "succeeded" || pe.cs.Calls(conn, "cancel") != 0 || pe.cs.Calls(conn, "void") != 0 {
			t.Fatal("the succeeded payment was touched")
		}
	})

	t.Run("TST-PAY-023 sync rate limit", func(t *testing.T) {
		// TST-PAY-023: sync twice within 10 s → the second is 429.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		id := str(wantCreated(t, pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_pay023", upiIntent, ""), tn.hdr("k-pay-023")...)), "id")
		if r := pe.call("POST", "/v1/payments/"+id+"/sync", "", tn.ah...); r.code != 200 {
			t.Fatalf("first sync: %d %s", r.code, r.body)
		}
		inquiries := pe.cs.Calls(conn, "status")
		if inquiries != 1 {
			t.Fatalf("first sync made %d status inquiries", inquiries)
		}
		r := pe.call("POST", "/v1/payments/"+id+"/sync", "", tn.ah...)
		wantErr(t, r, 429, "rate_limited", "-")
		if r.hdr.Get("Retry-After") == "" {
			t.Fatal("429 without Retry-After")
		}
		if n := pe.cs.Calls(conn, "status"); n != inquiries {
			t.Fatalf("the refused sync called the provider (%d inquiries)", n)
		}
	})

	riskCases := []struct {
		id, name, action string
		amount           int64
	}{
		// TST-PAY-024: risk rule review → requires_review, no provider call; approve → routed.
		{"TST-PAY-024", "risk review", "review", 777700},
		// TST-PAY-025: risk rule block → failed (risk_blocked), no provider call.
		{"TST-PAY-025", "risk block", "block", 888800},
	}
	for _, c := range riskCases {
		t.Run(c.id+" "+c.name, func(t *testing.T) {
			tn := pe.tenant(t, "test")
			conn := pe.conn(t, tn, connSpec{})
			doc := fmt.Sprintf(`{"rules":[{"id":"r_%s","when":{"field":"amount","op":"eq","value":%d},"action":%q,"reason":"plan test"}]}`,
				c.action, c.amount, c.action)
			if err := pe.d.Tenant(pe.ctx, tn.s, func(tx db.Tx) error {
				_, issues, err := risk.SaveRuleSet(pe.ctx, tx, tn.s, []byte(doc), "test")
				if len(issues) > 0 {
					return fmt.Errorf("rule set issues: %v", issues)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			p := wantCreated(t, pe.call("POST", "/v1/payments", payBody(c.amount, "INR", "ord_"+c.action, upiIntent, ""), tn.hdr("k-"+c.id)...))
			id := str(p, "id")
			if n := pe.cs.total(conn); n != 0 {
				t.Fatalf("%d provider calls", n)
			}
			if n := pe.attemptRows(t, id); n != 0 {
				t.Fatalf("%d attempts", n)
			}
			if c.action == "block" {
				if p["status"] != "failed" || p["failure_code"] != "risk_blocked" {
					t.Fatalf("payment %v", p)
				}
				return
			}
			if p["status"] != "requires_review" {
				t.Fatalf("payment %v", p)
			}
			r := pe.call("POST", "/v1/payments/"+id+"/review", `{"decision":"approve"}`, tn.hdr("k-"+c.id+"-review")...)
			if r.code != 200 {
				t.Fatalf("approve: %d %s", r.code, r.body)
			}
			if a := r.json(t); a["status"] != "requires_customer_action" || a["connection_id"] != conn {
				t.Fatalf("approved %s", r.body)
			}
			if pe.attemptRows(t, id) != 1 || pe.decisionRows(t, id) != 1 || pe.cs.Calls(conn, "create") != 1 {
				t.Fatalf("after approval: attempts %d decisions %d creates %d", pe.attemptRows(t, id), pe.decisionRows(t, id),
					pe.cs.Calls(conn, "create"))
			}
		})
	}
}

// TestPlanPaymentExpiry runs the clock-driven items in their own environment: moving the
// engine clock would otherwise age the other subtests' payments.
func TestPlanPaymentExpiry(t *testing.T) {
	pe := newPlanEnv(t)

	// expireUnpaid creates a UPI intent with the default lifetime and moves both clocks 16 min.
	expireUnpaid := func(t *testing.T, tn *planTenant, conn, key string) string {
		t.Helper()
		p := wantCreated(t, pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_"+key, upiIntent, ""), tn.hdr(key)...))
		id := str(p, "id")
		created, _ := time.Parse(time.RFC3339Nano, str(p, "created_at"))
		expires, _ := time.Parse(time.RFC3339Nano, str(p, "expires_at"))
		if p["status"] != "requires_customer_action" || expires.Sub(created) != 15*time.Minute {
			t.Fatalf("payment %v (lifetime %s, want the UPI default 15m)", p, expires.Sub(created))
		}
		pe.advance(t, tn, 16*time.Minute)
		g := pe.get(t, tn, id)
		if g["status"] != "expired" || g["failure_code"] != "expired" {
			t.Fatalf("after 16 min: %v", g)
		}
		// The provider was asked before expiring: it closed the unpaid order (CancelPending,
		// 03 §3.10) and confirmed it was not paid.
		if n := pe.cs.Calls(conn, "cancel"); n != 1 {
			t.Fatalf("CancelPending calls %d, want 1", n)
		}
		if n := pe.cs.Calls(conn, "create"); n != 1 {
			t.Fatalf("provider creates %d", n)
		}
		return id
	}

	t.Run("TST-PAY-019 UPI expiry", func(t *testing.T) {
		// TST-PAY-019: UPI default lifetime 15 min; clock +16 min, the provider says not paid →
		// expired.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		id := expireUnpaid(t, tn, conn, "k-pay-019")
		if ev := pe.events(t, id); countOf(ev, "payment.expired") != 1 || countOf(ev, "payment.succeeded") != 0 {
			t.Fatalf("events %v", ev)
		}
	})

	t.Run("TST-PAY-020 late success after expiry", func(t *testing.T) {
		// TST-PAY-020: as TST-PAY-019, then a provider success webhook → succeeded,
		// late_success true, exactly one payment.succeeded event.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		id := expireUnpaid(t, tn, conn, "k-pay-020")
		// The customer had paid just before the provider closed the order: the provider
		// reopens it as paid and sends its (signed) success webhook.
		sbx := pe.sbxObject(t, id)
		if err := pe.d.System(pe.ctx, func(tx db.Tx) error {
			_, err := tx.Exec(pe.ctx, `UPDATE sandbox_objects SET state = 'requires_action' WHERE id = $1`, sbx)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		pe.simApprove(t, "upi", sbx)
		pe.advance(t, tn, 5*time.Second)
		g := pe.get(t, tn, id)
		if g["status"] != "succeeded" || g["late_success"] != true {
			t.Fatalf("after the late webhook: %v", g)
		}
		ev := pe.events(t, id)
		if countOf(ev, "payment.succeeded") != 1 {
			t.Fatalf("events %v", ev)
		}
		// A duplicate delivery of the same webhook changes nothing.
		pe.advance(t, tn, time.Minute)
		if ev2 := pe.events(t, id); countOf(ev2, "payment.succeeded") != 1 {
			t.Fatalf("events after redelivery %v", ev2)
		}
	})
}
