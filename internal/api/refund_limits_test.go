package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
)

// succeededPayment creates a test payment the sandbox captures at once and returns its id.
func (it *itest) succeededPayment(h []string, amount int64, idem string) string {
	it.t.Helper()
	r := it.call("POST", "/v1/payments", fmt.Sprintf(`{"amount":%d,"currency":"INR","order_id":%q,"payment_method":{"type":"upi","upi":{"flow":"intent"}},
		"return_url":"https://merchant.example/return","confirm":true}`, amount, "ord_"+idem),
		with(h, HeaderIdempotencyKey, idem, HeaderSandboxScenario, "instant_success")...)
	if r.code != 201 || r.json(it.t)["status"] != "succeeded" {
		it.t.Fatalf("payment: %d %s", r.code, r.body)
	}
	return r.json(it.t)["id"].(string)
}

// 09 §9.3 "refund limits per day per key": an API key's daily_refund_limit caps the refunds it
// creates over any 24 hours, also when they are split across payments. Set at creation, shown
// on the key and kept by a roll.
func TestAPIKeyDailyRefundLimit(t *testing.T) {
	it := newITest(t)
	it.addConn()
	sk := bearerH(it.key(it.s.TenantID, "test", "secret"))
	create := func(body, idem string) resp {
		return it.call("POST", "/v1/admin/api_keys", body, with(sk, HeaderIdempotencyKey, idem)...)
	}
	for _, c := range []struct{ body, why string }{
		{`{"name":"pk","environment":"test","kind":"publishable","daily_refund_limit":100}`, "publishable"},
		{`{"name":"neg","environment":"test","kind":"restricted","scopes":["refunds:write"],"daily_refund_limit":-1}`, "negative"},
	} {
		if r := create(c.body, "drl-"+c.why); r.code != http.StatusBadRequest || r.errCode() != "invalid_request" {
			t.Fatalf("%s daily_refund_limit: %d %s", c.why, r.code, r.body)
		}
	}
	r := create(`{"name":"support bot","environment":"test","kind":"restricted","scopes":["refunds:write","payments:read"],"daily_refund_limit":1500}`, "drl-ok")
	if r.code != http.StatusCreated || r.json(t)["daily_refund_limit"] != float64(1500) {
		t.Fatalf("create key with daily_refund_limit: %d %s", r.code, r.body)
	}
	keyID, rk := r.json(t)["id"].(string), bearerH(r.json(t)["secret"].(string))
	if r := it.call("GET", "/v1/admin/api_keys/"+keyID, "", sk...); r.json(t)["daily_refund_limit"] != float64(1500) {
		t.Fatalf("get key: %s", r.body)
	}
	if r := create(`{"name":"plain","environment":"test"}`, "drl-none"); !strings.Contains(string(r.body), `"daily_refund_limit":null`) {
		t.Fatalf("key without a limit: %s", r.body)
	}

	p1, p2 := it.succeededPayment(sk, 5000, "drl-p1"), it.succeededPayment(sk, 5000, "drl-p2")
	refund := func(h []string, pay string, amount int, idem string) resp {
		return it.call("POST", "/v1/refunds", fmt.Sprintf(`{"payment_id":%q,"amount":%d}`, pay, amount), with(h, HeaderIdempotencyKey, idem)...)
	}
	if r := refund(rk, p1, 1501, "drl-r0"); r.code != http.StatusForbidden || r.errCode() != "permission_denied" {
		t.Fatalf("single refund above the key's limit: %d %s", r.code, r.body)
	}
	if r := refund(rk, p1, 1000, "drl-r1"); r.code != http.StatusCreated {
		t.Fatalf("refund within the limit: %d %s", r.code, r.body)
	}
	r = refund(rk, p2, 600, "drl-r2")
	if r.code != http.StatusForbidden || r.errCode() != "permission_denied" || !strings.Contains(string(r.body), "this API key's refund limit of 1500 per 24 hours") {
		t.Fatalf("split refund above the key's limit: %d %s", r.code, r.body)
	}
	if r := refund(rk, p2, 500, "drl-r3"); r.code != http.StatusCreated {
		t.Fatalf("refund up to the limit: %d %s", r.code, r.body)
	}
	// Keys without a limit are not bounded.
	if r := refund(sk, p2, 3000, "drl-r4"); r.code != http.StatusCreated {
		t.Fatalf("secret key without a limit: %d %s", r.code, r.body)
	}
	// A secret key with a limit cannot make one without.
	r = create(`{"name":"limited","environment":"test","daily_refund_limit":100}`, "drl-secret")
	if r.code != http.StatusCreated {
		t.Fatalf("limited secret key: %d %s", r.code, r.body)
	}
	limited := bearerH(r.json(t)["secret"].(string))
	if r := it.call("POST", "/v1/admin/api_keys", `{"name":"free","environment":"test"}`, with(limited, HeaderIdempotencyKey, "drl-escape")...); r.code != http.StatusForbidden {
		t.Fatalf("a limited key made another key: %d %s", r.code, r.body)
	}
	// Rolling keeps the limit on the replacement.
	r = it.call("POST", "/v1/admin/api_keys/"+keyID+"/roll", `{"expires_in_hours":0}`, with(sk, HeaderIdempotencyKey, "drl-roll")...)
	if r.code != http.StatusOK || r.json(t)["daily_refund_limit"] != float64(1500) {
		t.Fatalf("rolled key: %d %s", r.code, r.body)
	}
}

// A-12: rolling an already rolled key is refused, so repeated rolls cannot push the old key's
// expiry out again.
func TestRollAPIKeyTwiceRefused(t *testing.T) {
	it := newITest(t)
	sk := bearerH(it.key(it.s.TenantID, "test", "secret"))
	r := it.call("POST", "/v1/admin/api_keys", `{"name":"server","environment":"test"}`, with(sk, HeaderIdempotencyKey, "roll2-create")...)
	if r.code != http.StatusCreated {
		t.Fatalf("create: %d %s", r.code, r.body)
	}
	id := r.json(t)["id"].(string)
	if r := it.call("POST", "/v1/admin/api_keys/"+id+"/roll", `{"expires_in_hours":1}`, with(sk, HeaderIdempotencyKey, "roll2-a")...); r.code != http.StatusOK {
		t.Fatalf("first roll: %d %s", r.code, r.body)
	}
	before := it.call("GET", "/v1/admin/api_keys/"+id, "", sk...).json(t)["revoked_at"]
	r = it.call("POST", "/v1/admin/api_keys/"+id+"/roll", `{"expires_in_hours":168}`, with(sk, HeaderIdempotencyKey, "roll2-b")...)
	if r.code != http.StatusConflict || r.errCode() != "state_transition_invalid" {
		t.Fatalf("second roll: %d %s", r.code, r.body)
	}
	if after := it.call("GET", "/v1/admin/api_keys/"+id, "", sk...).json(t)["revoked_at"]; after != before || before == nil {
		t.Fatalf("old key expiry moved: %v → %v", before, after)
	}
}

// A-3: API key and request-log statements carry the environment predicate themselves (checked by
// the tenant guard, which also rejects statements that rely on RLS alone), and a test key sees
// neither live keys nor live request logs; a live key id is a plain resource_missing.
func TestKeyAndRequestLogQueriesFilterEnvironment(t *testing.T) {
	t.Setenv(testdb.GuardEnv, "1")
	it := newITest(t)
	g := testdb.GuardOf(it.d)
	if g == nil {
		t.Fatal("tenant guard not installed")
	}
	sk := bearerH(it.key(it.s.TenantID, "test", "secret"))
	live := bearerH(it.key(it.s.TenantID, "live", "secret"))
	r := it.call("POST", "/v1/admin/api_keys", `{"name":"live-only","environment":"live"}`, with(live, HeaderIdempotencyKey, "env-live")...)
	if r.code != http.StatusCreated {
		t.Fatalf("live key: %d %s", r.code, r.body)
	}
	liveID := r.json(t)["id"].(string)
	// One request log row per environment (the writer is asynchronous; seed directly).
	for _, env := range []string{"test", "live"} {
		if err := it.d.System(it.ctx, func(tx db.Tx) error {
			_, err := tx.Exec(it.ctx, `INSERT INTO request_logs (id, tenant_id, environment, method, path, status, duration_ms, created_at)
				VALUES ($1,$2,$3,'GET','/v1/`+env+`-marker',200,1,now())`, ids.New("req_"), it.s.TenantID, env)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	g.Reset()
	before := g.Checked()

	r = it.call("GET", "/v1/admin/api_keys?limit=100", "", sk...)
	if r.code != http.StatusOK || strings.Contains(string(r.body), `"live"`) || strings.Contains(string(r.body), liveID) {
		t.Fatalf("test key lists live keys: %d %s", r.code, r.body)
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/v1/admin/api_keys/" + liveID, ""},
		{"POST", "/v1/admin/api_keys/" + liveID + "/roll", `{}`},
		{"DELETE", "/v1/admin/api_keys/" + liveID, ""},
	} {
		r := it.call(c.method, c.path, c.body, with(sk, HeaderIdempotencyKey, "env-"+c.method)...)
		if r.code != http.StatusNotFound || r.errCode() != "resource_missing" {
			t.Fatalf("%s %s with a test key: %d %s", c.method, c.path, r.code, r.body)
		}
	}
	r = it.call("GET", "/v1/admin/request_logs?limit=100", "", sk...)
	if r.code != http.StatusOK || !strings.Contains(string(r.body), "/v1/test-marker") || strings.Contains(string(r.body), "live-marker") {
		t.Fatalf("test key request logs: %d %s", r.code, r.body)
	}
	if g.Checked() == before {
		t.Fatal("the tenant guard inspected no statement")
	}
	for _, v := range g.Violations() {
		t.Errorf("statement without its scope predicate: %s", v)
	}
	g.Reset()
	if r := it.call("GET", "/v1/admin/api_keys/"+liveID, "", live...); r.code != http.StatusOK || r.json(t)["revoked_at"] != nil {
		t.Fatalf("live key after test-key attempts: %d %s", r.code, r.body)
	}
}
