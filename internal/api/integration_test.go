package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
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
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// itest wires the API server to a real engine, a throwaway database and the sandbox adapter
// (the harness of internal/payments, plus the HTTP layer).
type itest struct {
	t   *testing.T
	ctx context.Context
	d   *db.DB
	v   *vault.Vault
	reg *registry.Registry
	sbx *all.Sandbox
	e   *payments.Engine
	s   db.Scope
	srv *Server
	h   http.Handler
}

func newITest(t *testing.T) *itest {
	t.Helper()
	d := testdb.New(t)
	contract.Events(t, d)
	ctx := context.Background()
	it := &itest{t: t, ctx: ctx, d: d}
	it.s = db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_api"), Environment: "test"}
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	it.v = vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	it.sbx = all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: "http://localhost:8080"})
	it.reg, err = registry.New(d, it.v, append(all.Providers(), it.sbx), "http://localhost:8080", true, log)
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
	tc := &tenant.Cache{DB: d, TTL: time.Second}
	it.e = payments.New(d, it.v, it.reg, health.New(health.Config{}, nil), &risk.Engine{Facts: facts}, facts, tc,
		"http://localhost:8080", []byte("page-token-key-0123456789abcdef"), log)
	it.e.CreateDeadline, it.e.InquiryDeadline = 5*time.Second, 3*time.Second

	it.srv, err = New(Config{
		DB: d, Keys: auth.NewKeys(d, []byte("api-test-pepper-0123456789abcdef")), Users: &auth.Users{DB: d},
		Idempotency: &idempotency.Store{DB: d, Retention: 24 * time.Hour, Lock: 30 * time.Second, Sealer: it.v},
		Payments:    it.e, Tenants: tc, Sandbox: it.sbx, SandboxEnabled: true,
		Logger: log, Metrics: metrics.NewRegistry(), BaseURL: "http://localhost:8080",
		PageKey: []byte("api-test-page-key-0123456789abcdef"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { it.srv.Close(context.Background()) })
	it.h = contract.Handler(t, it.srv.Handler())
	return it
}

func (it *itest) deliver(ctx context.Context, connID string, in sdk.WebhookInput) error {
	c, err := it.reg.GetAny(ctx, connID)
	if err != nil {
		return err
	}
	sc := it.reg.SDKConn(c)
	vw, err := c.Adapter.Provider.VerifyWebhook(ctx, sc, in)
	if err != nil {
		return err
	}
	obs, err := c.Adapter.Provider.ParseWebhook(ctx, sc, vw)
	if err != nil {
		return err
	}
	for _, o := range obs {
		err := it.e.ApplyObservation(ctx, c, o)
		var ra *jobs.RetryAfter
		if err != nil && !errors.Is(err, payments.ErrUnmatched) && !errors.As(err, &ra) {
			return err
		}
	}
	return nil
}

func (it *itest) addConn() string {
	it.t.Helper()
	id := ids.New(ids.Connection)
	err := it.d.Tenant(it.ctx, it.s, func(tx db.Tx) error {
		if _, err := tx.Exec(it.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies, settings, routing_order)
			VALUES ($1,$2,$3,'sandbox','Sandbox','active',$4,'{INR}','{}',0)`, id, it.s.TenantID, it.s.Environment,
			`{"upi":["intent","qr","collect"],"card":[],"netbanking":[],"wallet":[]}`); err != nil {
			return err
		}
		return it.v.PutSecrets(it.ctx, tx, vault.SecretRef{Scope: it.s, OwnerType: "connection", OwnerID: id},
			map[string][]byte{"webhook_secret": []byte("whsec_test_0123456789abcdef0123456789")}, 0)
	})
	if err != nil {
		it.t.Fatal(err)
	}
	return id
}

// key creates an API key directly (bootstrap) and returns its secret.
func (it *itest) key(tenantID, env, kind string, scopes ...string) string {
	it.t.Helper()
	var k *auth.APIKey
	err := it.d.Tenant(it.ctx, db.Scope{TenantID: tenantID, Environment: env}, func(tx db.Tx) error {
		var err error
		k, err = it.srv.cfg.Keys.Create(it.ctx, tx, auth.NewKeySpec{TenantID: tenantID, Environment: env, Kind: kind,
			Name: "test", Scopes: scopes})
		return err
	})
	if err != nil {
		it.t.Fatal(err)
	}
	return k.Secret
}

type resp struct {
	code int
	hdr  http.Header
	body []byte
	raw  *httptest.ResponseRecorder
}

func (r resp) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("decode (%d): %s", r.code, r.body)
	}
	return m
}

func (r resp) errCode() string {
	var e envelope
	_ = json.Unmarshal(r.body, &e)
	return e.Error.Code
}

// call sends a request; hdr are header name/value pairs.
func (it *itest) call(method, target, body string, hdr ...string) resp {
	it.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, rd)
	r.RemoteAddr = "198.51.100.7:5000"
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i] == "Cookie" {
			r.Header.Add("Cookie", hdr[i+1])
			continue
		}
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	it.h.ServeHTTP(w, r)
	return resp{code: w.Code, hdr: w.Header(), body: w.Body.Bytes(), raw: w}
}

func bearerH(k string) []string { return []string{"Authorization", "Bearer " + k} }

func with(h []string, more ...string) []string { return append(append([]string{}, h...), more...) }

func TestPaymentLifecycleOverHTTP(t *testing.T) {
	it := newITest(t)
	it.addConn()
	sk := it.key(it.s.TenantID, "test", "secret")
	ah := bearerH(sk)
	body := `{"amount":50000,"currency":"INR","order_id":"ord_http_1","payment_method":{"type":"upi","upi":{"flow":"intent"}},
		"return_url":"https://merchant.example/return","confirm":true}`

	if r := it.call("POST", "/v1/payments", body, ah...); r.code != 400 || r.errCode() != "idempotency_key_required" {
		t.Fatalf("no key: %d %s", r.code, r.body)
	}
	r := it.call("POST", "/v1/payments", body, with(ah, HeaderIdempotencyKey, "idem-1")...)
	if r.code != 201 {
		t.Fatalf("create: %d %s", r.code, r.body)
	}
	pay := r.json(t)
	id, _ := pay["id"].(string)
	if !strings.HasPrefix(id, "pay_") || pay["status"] != "requires_customer_action" || r.hdr.Get(HeaderVersion) != CurrentAPIVersion {
		t.Fatalf("payment %v version %q", pay, r.hdr.Get(HeaderVersion))
	}
	if r.hdr.Get("RateLimit-Limit") == "" {
		t.Fatal("no rate limit headers")
	}

	// Same key, same request: replayed. Same key, different request: rejected.
	r2 := it.call("POST", "/v1/payments", body, with(ah, HeaderIdempotencyKey, "idem-1")...)
	if r2.code != 201 || r2.hdr.Get(HeaderReplayed) != "true" || r2.json(t)["id"] != id {
		t.Fatalf("replay: %d %v %s", r2.code, r2.hdr, r2.body)
	}
	other := strings.Replace(body, "50000", "50001", 1)
	if r := it.call("POST", "/v1/payments", other, with(ah, HeaderIdempotencyKey, "idem-1")...); r.code != 422 ||
		r.errCode() != "idempotency_key_reused" {
		t.Fatalf("reuse: %d %s", r.code, r.body)
	}

	if r := it.call("GET", "/v1/payments/"+id, "", ah...); r.code != 200 || r.json(t)["id"] != id {
		t.Fatalf("get: %d %s", r.code, r.body)
	}
	if r := it.call("GET", "/v1/payments?limit=5", "", ah...); r.code != 200 || !strings.Contains(string(r.body), id) {
		t.Fatalf("list: %d %s", r.code, r.body)
	}

	// The customer approves on the sandbox UPI page.
	var sbx string
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		return tx.QueryRow(it.ctx, `SELECT o.id FROM sandbox_objects o JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
			WHERE a.payment_id = $1 AND o.kind = 'payment'`, id).Scan(&sbx)
	}); err != nil {
		t.Fatal(err)
	}
	page := it.call("GET", "/sandbox/upi/"+sbx, "")
	if page.code != 200 || !strings.Contains(page.hdr.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("sim page: %d %v", page.code, page.hdr)
	}
	m := regexp.MustCompile(`name="token" value="([^"]+)"`).FindSubmatch(page.body)
	if m == nil {
		t.Fatalf("no token in page: %s", page.body)
	}
	form := url.Values{"token": {string(m[1])}, "action": {"approve"}}.Encode()
	post := func(tok, site string) resp {
		r := httptest.NewRequest("POST", "/sandbox/upi/"+sbx, strings.NewReader(strings.Replace(form, url.QueryEscape(string(m[1])), tok, 1)))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		w := httptest.NewRecorder()
		it.h.ServeHTTP(w, r)
		return resp{code: w.Code, hdr: w.Header(), body: w.Body.Bytes()}
	}
	if r := post("forged", ""); r.code != 403 {
		t.Fatalf("forged token: %d", r.code)
	}
	if r := post(url.QueryEscape(string(m[1])), "cross-site"); r.code != 403 {
		t.Fatalf("cross-site post: %d", r.code)
	}
	// The page must not inherit the server-wide no-referrer: under it browsers post the forms
	// with "Origin: null", which sameOrigin refuses (the button then fails in every browser).
	if rp := page.hdr.Get("Referrer-Policy"); rp != "same-origin" {
		t.Fatalf("sim page Referrer-Policy %q, want same-origin", rp)
	}
	withOrigin := func(origin string) resp {
		r := httptest.NewRequest("POST", "/sandbox/upi/"+sbx, strings.NewReader(form))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		it.h.ServeHTTP(w, r)
		return resp{code: w.Code, hdr: w.Header(), body: w.Body.Bytes()}
	}
	for _, o := range []string{"null", "https://attacker.example"} {
		if r := withOrigin(o); r.code != 403 {
			t.Fatalf("Origin %s: %d", o, r.code)
		}
	}
	// What a browser sends from the page now: the page's own origin.
	if r := withOrigin("http://example.com"); r.code != 303 || !strings.HasPrefix(r.hdr.Get("Location"), "http") {
		t.Fatalf("approve: %d %v %s", r.code, r.hdr, r.body)
	}

	// Simulated webhooks arrive after the (sandbox) clock moves.
	if r := it.call("GET", "/v1/admin/sandbox/clock", "", ah...); r.code != 200 {
		t.Fatalf("clock: %d %s", r.code, r.body)
	}
	if r := it.call("POST", "/v1/admin/sandbox/clock/advance", `{"duration":"5s"}`, with(ah, HeaderIdempotencyKey, "clk-1")...); r.code != 200 ||
		r.json(t)["offset_seconds"].(float64) < 5 {
		t.Fatalf("advance: %d %s", r.code, r.body)
	}
	r = it.call("GET", "/v1/payments/"+id, "", ah...)
	if r.json(t)["status"] != "succeeded" {
		t.Fatalf("after approval: %s", r.body)
	}

	// Refund through the payment sub-resource.
	r = it.call("POST", "/v1/payments/"+id+"/refunds", `{"amount":20000,"reason":"requested_by_customer"}`,
		with(ah, HeaderIdempotencyKey, "rfd-1")...)
	if r.code != 201 {
		t.Fatalf("refund: %d %s", r.code, r.body)
	}
	rf := r.json(t)
	if st := rf["status"]; st != "pending" && st != "processing" && st != "succeeded" {
		t.Fatalf("refund status %v", st)
	}
	rid := rf["id"].(string)
	if r := it.call("GET", "/v1/refunds/"+rid, "", ah...); r.code != 200 {
		t.Fatalf("get refund: %d %s", r.code, r.body)
	}

	// Timeline: routing, attempt, observation, events and the refund, in time order.
	r = it.call("GET", "/v1/payments/"+id+"/timeline", "", ah...)
	if r.code != 200 {
		t.Fatalf("timeline: %d %s", r.code, r.body)
	}
	var tl struct {
		PaymentID string `json:"payment_id"`
		Entries   []struct {
			At, Kind, Message string
		} `json:"entries"`
	}
	if err := json.Unmarshal(r.body, &tl); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for i, e := range tl.Entries {
		kinds[e.Kind] = true
		if i > 0 && e.At < tl.Entries[i-1].At {
			t.Fatalf("timeline out of order at %d: %s", i, r.body)
		}
	}
	for _, k := range []string{"routing", "attempt", "event", "refund"} {
		if !kinds[k] {
			t.Errorf("timeline lacks %s entries: %s", k, r.body)
		}
	}

	// Request logs are written asynchronously.
	deadline := time.Now().Add(5 * time.Second)
	for {
		r = it.call("GET", "/v1/admin/request_logs?path=/v1/payments&limit=100", "", ah...)
		if r.code != 200 {
			t.Fatalf("request logs: %d %s", r.code, r.body)
		}
		if strings.Contains(string(r.body), `"idempotency_key":"idem-1"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("request log rows missing: %s", r.body)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if strings.Contains(string(r.body), "ord_http_1") {
		t.Fatal("request logs must not contain bodies")
	}
}

func TestEnvironmentAndTenantIsolation(t *testing.T) {
	it := newITest(t)
	it.addConn()
	test := bearerH(it.key(it.s.TenantID, "test", "secret"))
	live := bearerH(it.key(it.s.TenantID, "live", "secret"))
	otherTenant := testdb.SeedTenant(t, it.d, "ten_other")
	other := bearerH(it.key(otherTenant, "test", "secret"))

	r := it.call("POST", "/v1/customers", `{"name":"Asha","email":"asha@example.com"}`, with(live, HeaderIdempotencyKey, "cus-live")...)
	if r.code != 201 {
		t.Fatalf("live customer: %d %s", r.code, r.body)
	}
	liveCus := r.json(t)["id"].(string)
	if r := it.call("GET", "/v1/customers/"+liveCus, "", test...); r.code != 404 || r.errCode() != "resource_missing" {
		t.Fatalf("test key read a live customer: %d %s", r.code, r.body)
	}
	if r := it.call("GET", "/v1/customers/"+liveCus, "", other...); r.code != 404 || r.errCode() != "resource_missing" {
		t.Fatalf("other tenant read the customer: %d %s", r.code, r.body)
	}
	if r := it.call("GET", "/v1/customers/"+liveCus, "", live...); r.code != 200 {
		t.Fatalf("owner read: %d %s", r.code, r.body)
	}

	r = it.call("POST", "/v1/payments", `{"amount":1000,"currency":"INR","order_id":"ord_iso","payment_method":"upi","confirm":false}`,
		with(test, HeaderIdempotencyKey, "pay-iso")...)
	if r.code != 201 {
		t.Fatalf("test payment: %d %s", r.code, r.body)
	}
	pid := r.json(t)["id"].(string)
	for name, h := range map[string][]string{"live key": live, "other tenant": other} {
		if r := it.call("GET", "/v1/payments/"+pid, "", h...); r.code != 404 || r.errCode() != "resource_missing" {
			t.Fatalf("%s read the test payment: %d %s", name, r.code, r.body)
		}
	}
	// Keys carry their environment; the header cannot switch it.
	if r := it.call("GET", "/v1/payments/"+pid, "", with(live, HeaderEnvironment, "test")...); r.code != 400 {
		t.Fatalf("environment override: %d %s", r.code, r.body)
	}
	// Tenant switching needs platform:act_as on a child tenant.
	if r := it.call("GET", "/v1/payments", "", with(test, HeaderTenant, otherTenant)...); r.code != 403 {
		t.Fatalf("act-as without scope: %d %s", r.code, r.body)
	}
	// Sandbox clock does not exist in live.
	if r := it.call("GET", "/v1/admin/sandbox/clock", "", live...); r.code != 404 {
		t.Fatalf("live sandbox clock: %d %s", r.code, r.body)
	}
	// Publishable keys cannot use the merchant API; restricted keys need their scope.
	pk := bearerH(it.key(it.s.TenantID, "test", "publishable"))
	if r := it.call("GET", "/v1/payments", "", pk...); r.code != 403 {
		t.Fatalf("publishable key: %d %s", r.code, r.body)
	}
	rk := bearerH(it.key(it.s.TenantID, "test", "restricted", auth.ScopeCustomersRead))
	if r := it.call("GET", "/v1/payments", "", rk...); r.code != 403 || r.errCode() != "permission_denied" {
		t.Fatalf("restricted key: %d %s", r.code, r.body)
	}
	if r := it.call("POST", "/v1/admin/api_keys", `{"name":"x","environment":"test"}`, with(rk, HeaderIdempotencyKey, "k-rk")...); r.code != 403 {
		t.Fatalf("restricted key minted a key: %d %s", r.code, r.body)
	}
}

func TestDashboardSessionCSRFAndAdmin(t *testing.T) {
	it := newITest(t)
	const email, pw = "owner@example.com", "correct horse battery staple"
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		_, err := auth.CreateUser(it.ctx, tx, email, "Owner", pw, it.s.TenantID, auth.RoleOwner)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := it.call("POST", "/v1/auth/login", `{"email":"owner@example.com","password":"wrong password!!"}`); r.code != 401 ||
		r.errCode() != "authentication_failed" {
		t.Fatalf("bad login: %d %s", r.code, r.body)
	}
	r := it.call("POST", "/v1/auth/login", `{"email":"owner@example.com","password":"`+pw+`"}`)
	if r.code != 200 {
		t.Fatalf("login: %d %s", r.code, r.body)
	}
	var cookie *http.Cookie
	res := r.raw.Result()
	_ = res.Body.Close()
	for _, c := range res.Cookies() {
		if c.Name == auth.CookieName {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" {
		t.Fatalf("cookie %+v", cookie)
	}
	sess := r.json(t)
	csrf, _ := sess["csrf_token"].(string)
	ms, _ := sess["memberships"].([]any)
	if csrf == "" || len(ms) != 1 || ms[0].(map[string]any)["tenant_id"] != it.s.TenantID {
		t.Fatalf("session %s", r.body)
	}
	ck := []string{"Cookie", auth.CookieName + "=" + cookie.Value}

	if r := it.call("GET", "/v1/payments", "", ck...); r.code != 200 {
		t.Fatalf("session read: %d %s", r.code, r.body)
	}
	if r := it.call("POST", "/v1/customers", `{"name":"A"}`, with(ck, HeaderIdempotencyKey, "c1")...); r.code != 403 ||
		r.errCode() != "csrf_token_invalid" {
		t.Fatalf("missing csrf: %d %s", r.code, r.body)
	}
	if r := it.call("POST", "/v1/customers", `{"name":"A"}`, with(ck, HeaderIdempotencyKey, "c1", HeaderCSRF, "nope")...); r.code != 403 {
		t.Fatalf("bad csrf: %d %s", r.code, r.body)
	}
	if r := it.call("POST", "/v1/customers", `{"name":"A"}`, with(ck, HeaderIdempotencyKey, "c1", HeaderCSRF, csrf)...); r.code != 201 {
		t.Fatalf("with csrf: %d %s", r.code, r.body)
	}
	// GET /v1/auth/session returns the same (session-bound) token, so tabs do not clash.
	r = it.call("GET", "/v1/auth/session", "", ck...)
	if r.code != 200 || r.json(t)["csrf_token"] != csrf {
		t.Fatalf("session: %d %s", r.code, r.body)
	}
	// Session-only endpoints refuse API keys.
	sk := bearerH(it.key(it.s.TenantID, "test", "secret"))
	if r := it.call("GET", "/v1/auth/session", "", sk...); r.code != 401 {
		t.Fatalf("auth endpoint with api key: %d", r.code)
	}

	mut := func(method, path, body, idem string) resp {
		return it.call(method, path, body, with(ck, HeaderIdempotencyKey, idem, HeaderCSRF, csrf)...)
	}
	// API keys: create (live works right after login: the login counts as re-authentication), roll, revoke.
	r = mut("POST", "/v1/admin/api_keys", `{"name":"server","environment":"live"}`, "ak1")
	if r.code != 201 || !strings.HasPrefix(r.json(t)["secret"].(string), "sk_live_") || len(r.json(t)["prefix"].(string)) != 12 {
		t.Fatalf("create key: %d %s", r.code, r.body)
	}
	kid := r.json(t)["id"].(string)
	if rp := mut("POST", "/v1/admin/api_keys", `{"name":"server","environment":"live"}`, "ak1"); rp.hdr.Get(HeaderReplayed) != "true" ||
		rp.json(t)["secret"] != nil {
		t.Fatalf("replayed key creation must not reveal the secret again: %v %s", rp.hdr, rp.body)
	}
	r = mut("POST", "/v1/admin/api_keys/"+kid+"/roll", `{"overlap_hours":1}`, "ak2")
	if r.code != 200 || r.json(t)["id"] == kid {
		t.Fatalf("roll: %d %s", r.code, r.body)
	}
	if r := it.call("GET", "/v1/admin/api_keys?environment=live", "", ck...); r.code != 200 || !strings.Contains(string(r.body), `"status":"expiring"`) {
		t.Fatalf("list keys: %d %s", r.code, r.body)
	}
	if r := mut("DELETE", "/v1/admin/api_keys/"+kid, "", "ak3"); r.code != 200 || r.json(t)["status"] != "revoked" {
		t.Fatalf("revoke: %d %s", r.code, r.body)
	}

	// Users: invite, change role, remove; the last owner is protected.
	r = mut("POST", "/v1/admin/users", `{"email":"dev@example.com","role":"developer"}`, "u1")
	if r.code != 201 || !strings.Contains(r.json(t)["invite_url"].(string), "#token=") || r.json(t)["status"] != "invited" {
		t.Fatalf("invite: %d %s", r.code, r.body)
	}
	uid := r.json(t)["id"].(string)
	if r := mut("PATCH", "/v1/admin/users/"+uid, `{"role":"admin"}`, "u2"); r.code != 200 || r.json(t)["role"] != "admin" {
		t.Fatalf("role: %d %s", r.code, r.body)
	}
	var ownerID string
	_ = it.d.System(it.ctx, func(tx db.Tx) error {
		return tx.QueryRow(it.ctx, `SELECT id FROM users WHERE email = $1`, email).Scan(&ownerID)
	})
	if r := mut("PATCH", "/v1/admin/users/"+ownerID, `{"role":"admin"}`, "u3"); r.code != 409 {
		t.Fatalf("last owner demoted: %d %s", r.code, r.body)
	}
	if r := mut("DELETE", "/v1/admin/users/"+uid, "", "u4"); r.code != 200 {
		t.Fatalf("remove: %d %s", r.code, r.body)
	}

	// Tenant settings: strict validation, audited.
	if r := mut("PATCH", "/v1/admin/tenant", `{"settings":{"bogus":true}}`, "t1"); r.code != 400 {
		t.Fatalf("bogus setting: %d %s", r.code, r.body)
	}
	if r := mut("PATCH", "/v1/admin/tenant", `{"timezone":"Europe/Berlin","settings":{"decline_as_error":true}}`, "t2"); r.code != 200 ||
		r.json(t)["timezone"] != "Europe/Berlin" {
		t.Fatalf("tenant update: %d %s", r.code, r.body)
	}

	// Audit trail and chain verification.
	r = it.call("GET", "/v1/admin/audit_events?limit=100", "", ck...)
	for _, a := range []string{"user.login", "api_key.created", "api_key.rolled", "api_key.revoked", "user.invited", "user.role_changed",
		"user.removed", "tenant.updated"} {
		if !strings.Contains(string(r.body), `"action":"`+a+`"`) {
			t.Errorf("audit lacks %s", a)
		}
	}
	if r := mut("POST", "/v1/admin/audit/verify", `{}`, "v1"); r.code != 200 || r.json(t)["valid"] != true {
		t.Fatalf("verify: %d %s", r.code, r.body)
	}

	// Logout ends the session.
	if r := it.call("POST", "/v1/auth/logout", "", with(ck, HeaderCSRF, csrf)...); r.code != 204 {
		t.Fatalf("logout: %d %s", r.code, r.body)
	}
	if r := it.call("GET", "/v1/payments", "", ck...); r.code != 401 {
		t.Fatalf("after logout: %d", r.code)
	}
}
