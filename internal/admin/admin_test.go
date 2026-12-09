package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// fake is a minimal adapter supporting UPI and hosted cards in INR.
type fake struct{ code string }

var errUnused = errors.New("not used in admin tests")

func (f *fake) Code() string { return f.code }
func (f *fake) Info() sdk.AdapterInfo {
	return sdk.AdapterInfo{Code: f.code, DisplayName: f.code, Version: "1.0.0", ContractVersion: sdk.ContractVersion, Maturity: sdk.MaturityExperimental}
}
func (f *fake) Capabilities(context.Context, sdk.Connection) (sdk.Capabilities, error) {
	return sdk.Capabilities{Methods: []sdk.MethodCapability{{Type: sdk.MethodUPI, Flows: []string{"intent", "collect"}},
		{Type: sdk.MethodCard, Flows: []string{"hosted"}}}, Currencies: []string{"INR"}}, nil
}
func (f *fake) ValidateCredentials(context.Context, sdk.Connection) error { return nil }
func (f *fake) CreatePayment(context.Context, sdk.Connection, sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	return sdk.PaymentObservation{}, errUnused
}
func (f *fake) GetPayment(context.Context, sdk.Connection, sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return sdk.PaymentObservation{}, errUnused
}
func (f *fake) CreateRefund(context.Context, sdk.Connection, sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	return sdk.RefundObservation{}, errUnused
}
func (f *fake) GetRefund(context.Context, sdk.Connection, sdk.RefundRef) (sdk.RefundObservation, error) {
	return sdk.RefundObservation{}, errUnused
}
func (f *fake) VerifyWebhook(context.Context, sdk.Connection, sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	return sdk.VerifiedWebhook{}, errUnused
}
func (f *fake) ParseWebhook(context.Context, sdk.Connection, sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	return nil, errUnused
}

type harness struct {
	t      *testing.T
	ctx    context.Context
	d      *db.DB
	svc    *Service
	mon    *health.Monitor
	mux    *http.ServeMux
	s      db.Scope
	key    *auth.Principal
	connA  string
	connB  string
	nowVal time.Time
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	d := testdb.New(t)
	h := &harness{t: t, ctx: context.Background(), d: d, nowVal: time.Now().UTC(),
		s: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_adm"), Environment: "test"}}
	testdb.SeedTenant(t, d, "ten_adm_other")
	h.key = &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", KeyID: "key_adm", TenantID: h.s.TenantID, Environment: "test"}
	key, _ := vault.GenerateKey()
	kek, _ := vault.NewLocalKEK(key)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg, err := registry.New(d, vault.New(d, kek), []sdk.Provider{&fake{"fakea"}, &fake{"fakeb"}}, "http://localhost", false, log)
	if err != nil {
		t.Fatal(err)
	}
	h.mon = health.New(health.Config{}, nil)
	h.svc = New(Config{DB: d, Registry: reg, Health: h.mon, Facts: &risk.PGFacts{DB: d, Pepper: []byte("pepper")},
		Now: func() time.Time { return h.nowVal }, Log: log})
	h.mux = http.NewServeMux()
	h.svc.Routes(h.mux)
	h.connA, h.connB = h.conn("fakea"), h.conn("fakeb")
	return h
}

func (h *harness) conn(adapter string) string {
	h.t.Helper()
	id := ids.New(ids.Connection)
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
			VALUES ($1,$2,'test',$3,$3,'active','{"upi":[],"card":[]}','{INR}')`, id, h.s.TenantID, adapter)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond) // distinct created_at → stable creation order
	return id
}

func (h *harness) do(p *auth.Principal, method, path string, body any) (int, map[string]any) {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req = req.WithContext(httpx.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	contract.Handler(h.t, h.mux).ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (h *harness) count(sql string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.d.System(h.ctx, func(tx db.Tx) error { return tx.QueryRow(h.ctx, sql, args...).Scan(&n) }); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func errCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func ids2(v any) []string {
	var out []string
	for _, c := range v.([]any) {
		out = append(out, c.(map[string]any)["connection_id"].(string))
	}
	return out
}

func (h *harness) policyDoc(name string, upiOrder ...string) map[string]any {
	return map[string]any{"name": name, "rules": []any{
		map[string]any{"id": "upi", "when": map[string]any{"field": "payment_method.type", "op": "eq", "value": "upi"},
			"strategy": map[string]any{"type": "priority", "connections": upiOrder}},
	}, "fallback": map[string]any{"type": "priority", "connections": []string{h.connA}}}
}

func upiPayment() map[string]any {
	return map[string]any{"amount": 50000, "currency": "inr", "payment_method": map[string]any{"type": "upi", "upi": map[string]any{"flow": "intent"}}}
}

func TestRoutingPolicies(t *testing.T) {
	h := newHarness(t)
	k := h.key

	// SDK shape.
	code, pol := h.do(k, "POST", "/v1/admin/routing_policies", map[string]any{"name": "Main", "draft": h.policyDoc("Main", h.connB, h.connA)})
	if code != 201 || pol["object"] != "routing_policy" || pol["is_default"] != true || pol["active_version"] != nil {
		t.Fatalf("create: %d %v", code, pol)
	}
	id := pol["id"].(string)
	// Dashboard shape: the document is the body.
	code, pol2 := h.do(k, "POST", "/v1/admin/routing_policies", h.policyDoc("Second", h.connA))
	if code != 201 || pol2["name"] != "Second" || pol2["is_default"] != false {
		t.Fatalf("create (document body): %d %v", code, pol2)
	}
	if code, out := h.do(k, "POST", "/v1/admin/routing_policies", map[string]any{"name": "x", "draft": map[string]any{"rulez": 1}}); code != 400 {
		t.Fatalf("bad draft: %d %v", code, out)
	}
	if code, out := h.do(k, "POST", "/v1/admin/routing_policies", map[string]any{"draft": h.policyDoc("", h.connA)}); code != 400 || out["error"].(map[string]any)["param"] != "name" {
		t.Fatalf("missing name: %d %v", code, out)
	}

	// Validate: stored draft, then an inline document with an unknown connection.
	if code, out := h.do(k, "POST", "/v1/admin/routing_policies/"+id+"/validate", nil); code != 200 || out["valid"] != true {
		t.Fatalf("validate: %d %v", code, out)
	}
	code, out := h.do(k, "POST", "/v1/admin/routing_policies/"+id+"/validate", map[string]any{"document": h.policyDoc("Main", "conn_nope")})
	if code != 200 || out["valid"] != false || len(out["issues"].([]any)) == 0 {
		t.Fatalf("validate invalid: %d %v", code, out)
	}

	// Activate v1; an invalid activation keeps v1 active.
	if code, out = h.do(k, "POST", "/v1/admin/routing_policies/"+id+"/activate", map[string]any{}); code != 200 || out["active_version"].(float64) != 1 {
		t.Fatalf("activate: %d %v", code, out)
	}
	code, out = h.do(k, "POST", "/v1/admin/routing_policies/"+id+"/activate", map[string]any{"document": h.policyDoc("Main", "conn_nope")})
	if code != 422 || errCode(out) != "routing_policy_invalid" || out["error"].(map[string]any)["details"].(map[string]any)["issues"] == nil {
		t.Fatalf("invalid activation: %d %v", code, out)
	}
	// Save a new draft (PUT, SDK shape) and activate v2; then roll back to v1.
	if code, out = h.do(k, "PUT", "/v1/admin/routing_policies/"+id, map[string]any{"draft": h.policyDoc("Main", h.connA, h.connB), "description": "flip"}); code != 200 ||
		out["description"] != "flip" || out["active_version"].(float64) != 1 {
		t.Fatalf("update: %d %v", code, out)
	}
	if code, out = h.do(k, "POST", "/v1/admin/routing_policies/"+id+"/activate", nil); code != 200 || out["active_version"].(float64) != 2 {
		t.Fatalf("activate v2: %d %v", code, out)
	}
	if code, out = h.do(k, "POST", "/v1/admin/routing_policies/"+id+"/rollback", map[string]any{"version": 9}); code != 400 {
		t.Fatalf("rollback to missing version: %d %v", code, out)
	}
	if code, out = h.do(k, "POST", "/v1/admin/routing_policies/"+id+"/rollback", map[string]any{"version": 1}); code != 200 || out["active_version"].(float64) != 1 {
		t.Fatalf("rollback: %d %v", code, out)
	}
	code, out = h.do(k, "GET", "/v1/admin/routing_policies/"+id+"/versions", nil)
	if code != 200 || len(out["data"].([]any)) != 2 || out["data"].([]any)[0].(map[string]any)["document"] == nil {
		t.Fatalf("versions: %d %v", code, out)
	}
	code, out = h.do(k, "GET", "/v1/admin/routing_policies?limit=1", nil)
	if code != 200 || len(out["data"].([]any)) != 1 || out["has_more"] != true {
		t.Fatalf("list: %d %v", code, out)
	}
	if code, out = h.do(k, "GET", "/v1/admin/routing_policies?limit=1&starting_after="+out["next_cursor"].(string), nil); code != 200 ||
		len(out["data"].([]any)) != 1 || out["has_more"] != false {
		t.Fatalf("list page 2: %d %v", code, out)
	}

	// Tenant isolation.
	other := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", KeyID: "key_o", TenantID: "ten_adm_other", Environment: "test"}
	if code, _ := h.do(other, "GET", "/v1/admin/routing_policies/"+id, nil); code != 404 {
		t.Fatalf("cross-tenant read: %d", code)
	}
	// Scopes and live re-authentication.
	restricted := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", KeyID: "key_r", TenantID: h.s.TenantID, Environment: "test",
		Scopes: []string{auth.ScopeRoutingRead}}
	if code, _ := h.do(restricted, "POST", "/v1/admin/routing_policies/"+id+"/activate", nil); code != 403 {
		t.Fatalf("read-only key activated: %d", code)
	}
	if code, _ := h.do(restricted, "GET", "/v1/admin/routing_policies/"+id, nil); code != 200 {
		t.Fatalf("read-only key read: %d", code)
	}
	stale := time.Now().Add(-time.Hour)
	user := &auth.Principal{Kind: auth.KindUser, UserID: "usr_1", Role: "owner", TenantID: h.s.TenantID, Environment: "live", ReauthAt: &stale}
	if code, out := h.do(user, "POST", "/v1/admin/routing_policies/"+id+"/activate", nil); code != 403 || errCode(out) != "reauthentication_required" {
		t.Fatalf("live activation without re-auth: %d %v", code, out)
	}
	if n := h.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND object_type='routing_policy'`, h.s.TenantID); n != 6 {
		t.Fatalf("audit events: %d", n)
	}
}

func TestSimulateAndReplay(t *testing.T) {
	h := newHarness(t)
	k := h.key

	// No policy: all eligible connections in creation order.
	code, out := h.do(k, "POST", "/v1/admin/routing/simulate", map[string]any{"payment": upiPayment()})
	if code != 200 || out["simulated"] != true || strings.Join(ids2(out["candidates"]), ",") != h.connA+","+h.connB || len(out["explanation"].([]any)) == 0 {
		t.Fatalf("simulate without policy: %d %v", code, out)
	}
	if out["selected_connection_id"] != h.connA {
		t.Fatalf("selected: %v", out)
	}

	_, pol := h.do(k, "POST", "/v1/admin/routing_policies", map[string]any{"name": "Main", "draft": h.policyDoc("Main", h.connB, h.connA)})
	pid := pol["id"].(string)
	// policy_id without an active version is refused (simulate its draft as document instead).
	if code, out = h.do(k, "POST", "/v1/admin/routing/simulate", map[string]any{"payment": upiPayment(), "policy_id": pid}); code != 400 {
		t.Fatalf("simulate inactive policy: %d %v", code, out)
	}
	h.do(k, "POST", "/v1/admin/routing_policies/"+pid+"/activate", nil)
	code, out = h.do(k, "POST", "/v1/admin/routing/simulate", map[string]any{"payment": upiPayment()})
	if code != 200 || out["matched_rule"] != "upi" || out["policy_id"] != pid || strings.Join(ids2(out["candidates"]), ",") != h.connB+","+h.connA {
		t.Fatalf("simulate default policy: %d %v", code, out)
	}
	card := map[string]any{"amount": 1000, "currency": "INR", "payment_method": map[string]any{"type": "card"}}
	if code, out = h.do(k, "POST", "/v1/admin/routing/simulate", map[string]any{"payment": card}); code != 200 || out["matched_rule"] != "fallback" {
		t.Fatalf("simulate fallback: %d %v", code, out)
	}
	// Breaker state is honoured: forced open B is excluded.
	h.mon.Override(h.connB, sdk.MethodUPI, routing.HealthForcedOpen)
	code, out = h.do(k, "POST", "/v1/admin/routing/simulate", map[string]any{"payment": upiPayment()})
	if code != 200 || strings.Join(ids2(out["candidates"]), ",") != h.connA || len(out["excluded"].([]any)) == 0 {
		t.Fatalf("simulate with open breaker: %d %v", code, out)
	}
	h.mon.Override(h.connB, sdk.MethodUPI, "")
	// Inline document; invalid inline documents are refused like activation.
	code, out = h.do(k, "POST", "/v1/admin/routing/simulate", map[string]any{"payment": upiPayment(), "document": h.policyDoc("X", h.connA)})
	if code != 200 || out["policy_id"] != nil || ids2(out["candidates"])[0] != h.connA {
		t.Fatalf("simulate document: %d %v", code, out)
	}
	if code, out = h.do(k, "POST", "/v1/admin/routing/simulate", map[string]any{"payment": upiPayment(), "document": h.policyDoc("X", "conn_zz")}); code != 422 {
		t.Fatalf("simulate invalid document: %d %v", code, out)
	}
	if code, out = h.do(k, "POST", "/v1/admin/routing/simulate", map[string]any{"payment": map[string]any{"amount": 1, "currency": "INR"}}); code != 400 {
		t.Fatalf("simulate without method: %d %v", code, out)
	}
	if n := h.count(`SELECT count(*) FROM routing_decisions`); n != 0 {
		t.Fatalf("simulation stored %d decisions", n)
	}

	// Store a decision the way the payment engine does, with a personal-field condition.
	vipDoc := map[string]any{"name": "VIP", "rules": []any{
		map[string]any{"id": "vip", "when": map[string]any{"field": "customer.id", "op": "eq", "value": "cus_vip"},
			"strategy": map[string]any{"type": "priority", "connections": []string{h.connB}}},
	}, "fallback": map[string]any{"type": "priority", "connections": "all_eligible"}}
	h.do(k, "PUT", "/v1/admin/routing_policies/"+pid, map[string]any{"draft": vipDoc})
	h.do(k, "POST", "/v1/admin/routing_policies/"+pid+"/activate", nil)
	payID := ids.New(ids.Payment)
	decID := h.storeDecision(payID, pid, 2, "cus_vip")

	code, out = h.do(k, "GET", "/v1/admin/routing/decisions?payment_id="+payID, nil)
	if code != 200 || len(out["data"].([]any)) != 1 || out["data"].([]any)[0].(map[string]any)["inputs"] != nil {
		t.Fatalf("decisions list: %d %v", code, out)
	}
	code, out = h.do(k, "GET", "/v1/admin/routing/decisions/"+decID+"?expand[]=inputs", nil)
	if code != 200 || out["matched_rule"] != "vip" || out["inputs"] == nil {
		t.Fatalf("decision: %d %v", code, out)
	}
	if strings.Contains(mustJSON(out), "cus_vip") {
		t.Fatalf("decision exposes the customer id: %v", out)
	}
	// Replay reproduces the decision from stored inputs (customer id was never stored).
	code, out = h.do(k, "POST", "/v1/admin/routing/decisions/"+decID+"/replay", map[string]any{})
	rp, _ := out["replay"].(map[string]any)
	if code != 200 || out["decision_id"] != decID || out["reproduced"] != true || rp["identical"] != true || len(rp["differences"].([]any)) != 0 || out["matched_rule"] != "vip" {
		t.Fatalf("replay: %d %v", code, out)
	}
	// What-if replay against another document shows the difference.
	code, out = h.do(k, "POST", "/v1/admin/routing/decisions/"+decID+"/replay", map[string]any{"document": h.policyDoc("Y", h.connA)})
	rp, _ = out["replay"].(map[string]any)
	if code != 200 || rp["identical"] != false || rp["document_override"] != true {
		t.Fatalf("replay with document: %d %v", code, out)
	}
	if code, _ = h.do(k, "GET", "/v1/admin/routing/decisions/rtd_missing", nil); code != 404 {
		t.Fatalf("missing decision: %d", code)
	}
	if code, _ = h.do(k, "GET", "/v1/admin/routing/decisions?payment_id=bad", nil); code != 400 {
		t.Fatalf("bad payment_id: %d", code)
	}
}

// storeDecision evaluates and stores a decision like payments.Engine.route.
func (h *harness) storeDecision(paymentID, policyID string, version int, customerID string) string {
	h.t.Helper()
	var decID string
	err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		p := SamplePayment{Amount: 50000, Currency: "INR", PaymentMethod: &sdk.PaymentMethod{Type: sdk.MethodUPI}, Customer: &SampleCustomer{ID: customerID}}
		rc := p.routingContext("test", h.nowVal, "Asia/Kolkata")
		rc.PaymentID = paymentID
		pol, id, ver, err := h.svc.simulationPolicy(h.ctx, tx, h.s, policyID, nil)
		if err != nil {
			return err
		}
		if id != policyID || ver != version {
			h.t.Fatalf("policy %s v%d", id, ver)
		}
		snap, err := h.svc.snapshot(h.ctx, tx, h.s, rc, pol)
		if err != nil {
			return err
		}
		d := routing.Evaluate(rc, pol, id, ver, snap, nil)
		decID = ids.New(ids.RoutingDecision)
		rec := payments.DecisionRecord{ID: decID, Object: "routing_decision", PaymentID: paymentID, Decision: d, Selected: d.Candidates[0].ConnectionID,
			EvaluatedAt: stamp.At(h.nowVal), Livemode: false}
		_, err = tx.Exec(h.ctx, `INSERT INTO routing_decisions (id, tenant_id, environment, payment_id, policy_id, policy_version, inputs, result, evaluation_ms)
			VALUES ($1,$2,'test',$3,$4,$5,$6,$7,0.1)`, decID, h.s.TenantID, paymentID, id, ver,
			httpx.MustJSON(payments.DecisionInputs{Context: rc, Snapshot: snap}), httpx.MustJSON(rec))
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return decID
}

func mustJSON(v any) string { return string(httpx.MustJSON(v)) }

func TestRiskRulesAndBlocklists(t *testing.T) {
	h := newHarness(t)
	k := h.key

	code, out := h.do(k, "GET", "/v1/admin/risk_rules", nil)
	if code != 200 || out["version"].(float64) != 0 || out["fail_mode"] != nil || out["effective_fail_mode"] != "open" || len(out["rules"].([]any)) != 0 {
		t.Fatalf("empty rules: %d %v", code, out)
	}
	if code, out = h.do(k, "PUT", "/v1/admin/risk_rules", map[string]any{"rules": []any{map[string]any{"id": "x", "action": "explode",
		"when": map[string]any{"field": "amount", "op": "gt", "value": 1}}}}); code != 400 || out["error"].(map[string]any)["details"] == nil {
		t.Fatalf("invalid rules: %d %v", code, out)
	}
	rules := map[string]any{"rules": []any{
		map[string]any{"id": "blocked-vpa", "when": map[string]any{"field": "upi.vpa", "op": "in_list", "value": "vpa"}, "action": "block", "reason": "vpa_blocked"},
		map[string]any{"id": "big", "when": map[string]any{"field": "amount", "op": "gt", "value": 1000000}, "action": "review"},
	}, "fail_mode": "open", "timeout_ms": 2000} // generous bound: the test must not depend on machine load
	code, out = h.do(k, "PUT", "/v1/admin/risk_rules", rules)
	if code != 200 || out["version"].(float64) != 1 || out["object"] != "risk_rule_set" {
		t.Fatalf("put rules: %d %v", code, out)
	}
	// Read-modify-write: echoing the read object works; a stale version is refused.
	out["fail_mode"] = "closed"
	if code, out2 := h.do(k, "PUT", "/v1/admin/risk_rules", out); code != 200 || out2["version"].(float64) != 2 || out2["fail_mode"] != "closed" {
		t.Fatalf("put echoed rules: %d %v", code, out2)
	}
	out["version"] = 1
	if code, out2 := h.do(k, "PUT", "/v1/admin/risk_rules", out); code != 409 {
		t.Fatalf("stale put: %d %v", code, out2)
	}

	// Blocklists: kind-named lists need no setup; values are normalised; re-adding is idempotent.
	// VPAs (like emails and phones) are personal data: only a hash and a masked value are kept.
	code, e1 := h.do(k, "POST", "/v1/admin/blocklists/vpa/entries", map[string]any{"value": " Fraud@OkBank ", "note": "chargeback ring"})
	if code != 201 || e1["value_masked"] != "fr****@okbank" || e1["value"] != "fr****@okbank" || !strings.HasPrefix(e1["id"].(string), "ble_") || e1["kind"] != "vpa" {
		t.Fatalf("add vpa: %d %v", code, e1)
	}
	if n := h.count(`SELECT count(*) FROM blocklist_entries WHERE tenant_id=$1 AND (value ILIKE '%fraud%' OR value_hash IS NULL)`, h.s.TenantID); n != 0 {
		t.Fatalf("a vpa entry is stored in clear or without a hash")
	}
	if code, again := h.do(k, "POST", "/v1/admin/blocklists/vpa/entries", map[string]any{"value": "fraud@okbank"}); code != 201 || again["id"] != e1["id"] ||
		again["note"] != "chargeback ring" {
		t.Fatalf("re-add: %d %v", code, again)
	}
	h.do(k, "POST", "/v1/admin/blocklists/vpa/entries", map[string]any{"value": "mule@okbank"})
	// An entry stored in clear before value hashes is converted in place when re-added.
	if n := h.count(`WITH l AS (SELECT list_id FROM blocklist_entries WHERE id = $1)
		INSERT INTO blocklist_entries (list_id, tenant_id, environment, value) SELECT list_id, $2, 'test', 'legacy@okbank' FROM l RETURNING 1`,
		strings.TrimPrefix(e1["id"].(string), "ble_"), h.s.TenantID); n != 1 {
		t.Fatal("legacy entry not inserted")
	}
	if code, legacy := h.do(k, "POST", "/v1/admin/blocklists/vpa/entries", map[string]any{"value": "Legacy@OkBank"}); code != 201 ||
		legacy["value_masked"] != "le****@okbank" || h.count(`SELECT count(*) FROM blocklist_entries WHERE value = 'legacy@okbank' OR value_hash IS NULL`) != 0 {
		t.Fatalf("legacy re-add: %d %v", code, legacy)
	}
	if code, out = h.do(k, "POST", "/v1/admin/blocklists/vpa/entries", map[string]any{"value": "no-handle"}); code != 400 {
		t.Fatalf("bad vpa: %d %v", code, out)
	}
	if code, out = h.do(k, "POST", "/v1/admin/blocklists/card_bin/entries", map[string]any{"value": "4111111111111111"}); code != 400 {
		t.Fatalf("PAN accepted as BIN: %d %v", code, out)
	}
	if code, out = h.do(k, "POST", "/v1/admin/blocklists/bad_ips/entries", map[string]any{"value": "10.1.2.3"}); code != 400 || out["error"].(map[string]any)["param"] != "kind" {
		t.Fatalf("custom list without kind: %d %v", code, out)
	}
	if code, out = h.do(k, "POST", "/v1/admin/blocklists/bad_ips/entries", map[string]any{"value": "10.1.2.3", "kind": "ip"}); code != 201 || out["value"] != "10.1.2.3/32" {
		t.Fatalf("custom ip list: %d %v", code, out)
	}
	if code, out = h.do(k, "POST", "/v1/admin/blocklists/bad_ips/entries", map[string]any{"value": "10.9.0.0/16", "kind": "vpa"}); code != 400 {
		t.Fatalf("kind mismatch: %d %v", code, out)
	}
	code, out = h.do(k, "GET", "/v1/admin/blocklists/vpa/entries?limit=1", nil)
	if code != 200 || len(out["data"].([]any)) != 1 || out["has_more"] != true {
		t.Fatalf("list entries: %d %v", code, out)
	}
	if code, out = h.do(k, "GET", "/v1/admin/blocklists/vpa/entries?limit=2&starting_after="+out["next_cursor"].(string), nil); code != 200 ||
		len(out["data"].([]any)) != 2 || out["has_more"] != false {
		t.Fatalf("list entries page 2: %d %v", code, out)
	}
	if code, out = h.do(k, "GET", "/v1/admin/blocklists/vpa/entries?value=FRAUD@okbank", nil); code != 200 || len(out["data"].([]any)) != 1 {
		t.Fatalf("value filter: %d %v", code, out)
	}
	if code, out = h.do(k, "GET", "/v1/admin/blocklists/card_bin/entries", nil); code != 200 || len(out["data"].([]any)) != 0 {
		t.Fatalf("empty kind list: %d %v", code, out)
	}
	if code, _ = h.do(k, "GET", "/v1/admin/blocklists/nope/entries", nil); code != 404 {
		t.Fatalf("unknown list: %d", code)
	}

	// Risk simulation uses the stored rules and the lists; nothing is recorded.
	vpaPay := func(vpa string, amount int) map[string]any {
		return map[string]any{"amount": amount, "currency": "INR", "payment_method": map[string]any{"type": "upi", "upi": map[string]any{"flow": "collect", "vpa": vpa}}}
	}
	code, out = h.do(k, "POST", "/v1/admin/risk/simulate", map[string]any{"payment": vpaPay("Fraud@okbank", 100)})
	if code != 200 || out["outcome"] != "block" || out["rule_id"] != "blocked-vpa" || out["rule_set_version"].(float64) != 2 {
		t.Fatalf("simulate block: %d %v", code, out)
	}
	if code, out = h.do(k, "POST", "/v1/admin/risk/simulate", map[string]any{"payment": vpaPay("good@okbank", 2000000)}); code != 200 || out["outcome"] != "review" {
		t.Fatalf("simulate review: %d %v", code, out)
	}
	inline := map[string]any{"rules": []any{map[string]any{"id": "all", "when": map[string]any{"field": "amount", "op": "gt", "value": 0}, "action": "block"}}}
	if code, out = h.do(k, "POST", "/v1/admin/risk/simulate", map[string]any{"payment": vpaPay("good@okbank", 5), "rules": inline}); code != 200 ||
		out["outcome"] != "block" || out["rule_set_version"].(float64) != 0 {
		t.Fatalf("simulate inline: %d %v", code, out)
	}
	if code, out = h.do(k, "POST", "/v1/admin/risk/simulate", map[string]any{"payment": vpaPay("good@okbank", 5), "external": true}); code != 400 {
		t.Fatalf("external without provider: %d %v", code, out)
	}
	if n := h.count(`SELECT count(*) FROM velocity_events`); n != 0 {
		t.Fatalf("simulation recorded %d velocity events", n)
	}

	// Delete, then the VPA passes.
	if code, out = h.do(k, "DELETE", "/v1/admin/blocklists/vpa/entries/"+e1["id"].(string), nil); code != 200 || out["deleted"] != true {
		t.Fatalf("delete: %d %v", code, out)
	}
	if code, _ = h.do(k, "DELETE", "/v1/admin/blocklists/vpa/entries/"+e1["id"].(string), nil); code != 404 {
		t.Fatalf("delete twice: %d", code)
	}
	if code, out = h.do(k, "POST", "/v1/admin/risk/simulate", map[string]any{"payment": vpaPay("fraud@okbank", 100)}); out["outcome"] != "allow" {
		t.Fatalf("after delete: %d %v", code, out)
	}
	// Audit rows never carry list values.
	if n := h.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND details::text ILIKE '%okbank%'`, h.s.TenantID); n != 0 {
		t.Fatalf("audit log holds list values")
	}
	if n := h.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action LIKE 'blocklist.%'`, h.s.TenantID); n != 6 {
		t.Fatalf("blocklist audit events: %d", n)
	}
	// Live rule changes need re-authentication.
	user := &auth.Principal{Kind: auth.KindUser, UserID: "usr_1", Role: "owner", TenantID: h.s.TenantID, Environment: "live"}
	if code, out = h.do(user, "PUT", "/v1/admin/risk_rules", rules); code != 403 || errCode(out) != "reauthentication_required" {
		t.Fatalf("live put without re-auth: %d %v", code, out)
	}
}

// 06 §6.9.4 and 09 §9.4: enabling allow_parallel_on_unknown needs the owner (tenant:dangerous)
// and is audited; a refused activation leaves the previous version active.
func TestParallelOnUnknownActivationOwnerOnly(t *testing.T) {
	h := newHarness(t)
	k := h.key
	doc := h.policyDoc("Parallel", h.connA, h.connB)
	doc["defaults"] = map[string]any{"failover": map[string]any{"allow_parallel_on_unknown": true}}
	code, pol := h.do(k, "POST", "/v1/admin/routing_policies", map[string]any{"name": "Parallel", "draft": h.policyDoc("Parallel", h.connA)})
	if code != 201 {
		t.Fatalf("create: %d %v", code, pol)
	}
	id := pol["id"].(string)
	activate := "/v1/admin/routing_policies/" + id + "/activate"
	if code, out := h.do(k, "POST", activate, map[string]any{}); code != 200 || out["active_version"].(float64) != 1 {
		t.Fatalf("activate v1 (parallel off): %d %v", code, out)
	}
	admin := &auth.Principal{Kind: auth.KindUser, UserID: "usr_adm", Role: "admin", TenantID: h.s.TenantID, Environment: "test"}
	owner := &auth.Principal{Kind: auth.KindUser, UserID: "usr_own", Role: "owner", TenantID: h.s.TenantID, Environment: "test"}
	for name, p := range map[string]*auth.Principal{"secret key": k, "admin": admin} {
		code, out := h.do(p, "POST", activate, map[string]any{"document": doc})
		if code != 403 || errCode(out) != "permission_denied" {
			t.Fatalf("%s enabled parallel-on-unknown: %d %v", name, code, out)
		}
	}
	if code, out := h.do(k, "GET", "/v1/admin/routing_policies/"+id, nil); code != 200 || out["active_version"].(float64) != 1 {
		t.Fatalf("a refused activation changed the active version: %d %v", code, out)
	}
	if code, out := h.do(owner, "POST", activate, map[string]any{"document": doc}); code != 200 || out["active_version"].(float64) != 2 {
		t.Fatalf("owner activation: %d %v", code, out)
	}
	if n := h.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='routing_policy.parallel_on_unknown_enabled' AND object_id=$2`,
		h.s.TenantID, id); n != 1 {
		t.Fatalf("parallel_on_unknown_enabled audit events: %d", n)
	}
	// Keeping it on is not enabling it: an admin may activate another edit.
	doc["description"] = "still parallel"
	if code, out := h.do(admin, "POST", activate, map[string]any{"document": doc}); code != 200 || out["active_version"].(float64) != 3 {
		t.Fatalf("admin activation with parallel already on: %d %v", code, out)
	}
	// Rolling back from off to on enables it again: owner only.
	if code, out := h.do(admin, "POST", "/v1/admin/routing_policies/"+id+"/rollback", map[string]any{"version": 1}); code != 200 {
		t.Fatalf("rollback to v1: %d %v", code, out)
	}
	if code, out := h.do(admin, "POST", "/v1/admin/routing_policies/"+id+"/rollback", map[string]any{"version": 2}); code != 403 || errCode(out) != "permission_denied" {
		t.Fatalf("admin rollback onto a parallel version: %d %v", code, out)
	}
	if code, out := h.do(owner, "POST", "/v1/admin/routing_policies/"+id+"/rollback", map[string]any{"version": 2}); code != 200 {
		t.Fatalf("owner rollback onto a parallel version: %d %v", code, out)
	}
	if n := h.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='routing_policy.parallel_on_unknown_enabled' AND object_id=$2`,
		h.s.TenantID, id); n != 2 {
		t.Fatalf("parallel_on_unknown_enabled audit events after rollback: %d", n)
	}
}
