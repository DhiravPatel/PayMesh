package api

import (
	"fmt"
	"net/http"
	"net/netip"
	"testing"

	"github.com/paymesh/paymesh/internal/auth"
)

// Phase 59: a key's refund limit, IP allowlist and name can be changed. A roll shares the refund
// budget of the key it replaced, and a change of the newest key reaches the old one while it works.
func TestUpdateAPIKey(t *testing.T) {
	it := newITest(t)
	it.addConn()
	sk := bearerH(it.key(it.s.TenantID, "test", "secret"))
	call := func(h []string, method, path, body, idem string) resp {
		return it.call(method, path, body, with(h, HeaderIdempotencyKey, idem)...)
	}
	newKey := func(body, idem string) (string, []string) {
		r := call(sk, "POST", "/v1/admin/api_keys", body, idem)
		if r.code != http.StatusCreated {
			t.Fatalf("create key: %d %s", r.code, r.body)
		}
		return r.json(t)["id"].(string), bearerH(r.json(t)["secret"].(string))
	}
	patch := func(h []string, id, body, idem string) resp {
		return call(h, "PATCH", "/v1/admin/api_keys/"+id, body, idem)
	}
	refund := func(h []string, pay string, amount int, idem string) int {
		return call(h, "POST", "/v1/refunds", fmt.Sprintf(`{"payment_id":%q,"amount":%d}`, pay, amount), idem).code
	}

	rkID, rk := newKey(`{"name":"support bot","environment":"test","kind":"restricted","scopes":["refunds:write","payments:read"],"daily_refund_limit":1500}`, "upd-rk")
	pkID, _ := newKey(`{"name":"browser","environment":"test","kind":"publishable"}`, "upd-pk")
	for _, c := range []struct{ id, body, why string }{
		{rkID, `{}`, "nothing"},
		{rkID, `{"name":"  "}`, "blank name"},
		{rkID, `{"daily_refund_limit":-1}`, "negative limit"},
		{rkID, `{"daily_refund_limit":"10"}`, "limit as text"},
		{rkID, `{"ip_allowlist":["not an ip"]}`, "bad ip"},
		{rkID, `{"scopes":["refunds:write"]}`, "scopes"},
		{pkID, `{"daily_refund_limit":100}`, "publishable limit"},
	} {
		if r := patch(sk, c.id, c.body, "upd-bad-"+c.why); r.code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", c.why, r.code, r.body)
		}
	}
	if r := patch(sk, "key_missing0000000000000000", `{"name":"x"}`, "upd-missing"); r.code != http.StatusNotFound {
		t.Errorf("missing key: %d %s", r.code, r.body)
	}

	// Lower the limit after 1000 was refunded: refunds already made count towards it.
	p1, p2 := it.succeededPayment(sk, 5000, "upd-p1"), it.succeededPayment(sk, 5000, "upd-p2")
	if c := refund(rk, p1, 1000, "upd-r1"); c != http.StatusCreated {
		t.Fatalf("first refund: %d", c)
	}
	r := patch(sk, rkID, `{"daily_refund_limit":1200,"name":"support bot v2","ip_allowlist":["198.51.100.7","2001:db8::/32"]}`, "upd-1")
	if r.code != http.StatusOK || r.json(t)["daily_refund_limit"] != float64(1200) || r.json(t)["name"] != "support bot v2" {
		t.Fatalf("lower limit: %d %s", r.code, r.body)
	}
	if got := fmt.Sprint(r.json(t)["ip_allowlist"]); got != "[198.51.100.7/32 2001:db8::/32]" {
		t.Fatalf("allowlist %s", got)
	}
	// The test client calls from 192.0.2.1: drop the allowlist again so rk keeps working.
	if r := patch(sk, rkID, `{"ip_allowlist":[]}`, "upd-2"); r.code != http.StatusOK || fmt.Sprint(r.json(t)["ip_allowlist"]) != "[]" {
		t.Fatalf("clear allowlist: %d %s", r.code, r.body)
	}
	if c := refund(rk, p2, 300, "upd-r2"); c != http.StatusForbidden {
		t.Fatalf("refund above the lowered limit: %d", c)
	}
	if c := refund(rk, p2, 200, "upd-r3"); c != http.StatusCreated {
		t.Fatalf("refund up to the lowered limit: %d", c)
	}
	rows := it.auditRows("api_key.updated")
	if len(rows) != 2 || rows[0].ObjectID != rkID || fmt.Sprint(rows[0].Details["daily_refund_limit"]) != "map[from:1500 to:1200]" ||
		fmt.Sprint(rows[0].Details["name"]) != "map[from:support bot to:support bot v2]" {
		t.Fatalf("audit rows: %+v", rows)
	}
	// Sending the values the key has changes nothing and records nothing.
	if r := patch(sk, rkID, `{"daily_refund_limit":1200,"ip_allowlist":[]}`, "upd-same"); r.code != http.StatusOK || len(it.auditRows("api_key.updated")) != 2 {
		t.Fatalf("no-op update: %d %s", r.code, r.body)
	}

	// Rolling does not start a new budget: 1200 is used up for the old and the new key.
	r = call(sk, "POST", "/v1/admin/api_keys/"+rkID+"/roll", `{"expires_in_hours":1}`, "upd-roll")
	if r.code != http.StatusOK {
		t.Fatalf("roll: %d %s", r.code, r.body)
	}
	nkID, nk := r.json(t)["id"].(string), bearerH(r.json(t)["secret"].(string))
	if c := refund(nk, p2, 1, "upd-r4"); c != http.StatusForbidden {
		t.Fatalf("the rolled key started a new budget: %d", c)
	}
	if c := refund(rk, p2, 1, "upd-r5"); c != http.StatusForbidden {
		t.Fatalf("the old key during its overlap: %d", c)
	}
	// The old key cannot be changed; its replacement can, and the change reaches the old key.
	if r := patch(sk, rkID, `{"daily_refund_limit":null}`, "upd-old"); r.code != http.StatusConflict || r.errCode() != "state_transition_invalid" {
		t.Fatalf("update of a rolled key: %d %s", r.code, r.body)
	}
	if r := patch(sk, nkID, `{"daily_refund_limit":null}`, "upd-3"); r.code != http.StatusOK || r.json(t)["daily_refund_limit"] != nil {
		t.Fatalf("remove limit: %d %s", r.code, r.body)
	}
	if r := it.call("GET", "/v1/admin/api_keys/"+rkID, "", sk...); r.json(t)["daily_refund_limit"] != nil {
		t.Fatalf("old key kept its limit: %s", r.body)
	}
	if c := refund(rk, p2, 2000, "upd-r6"); c != http.StatusCreated {
		t.Fatalf("old key after the limit was removed: %d", c)
	}

	// A key with limits of its own cannot change limits; a developer cannot lift a secret key's.
	limitedID, limited := newKey(`{"name":"limited","environment":"test","daily_refund_limit":100}`, "upd-limited")
	if r := patch(limited, limitedID, `{"daily_refund_limit":null}`, "upd-4"); r.code != http.StatusForbidden {
		t.Fatalf("a limited key lifted its own limit: %d %s", r.code, r.body)
	}
	if r := patch(limited, nkID, `{"daily_refund_limit":5}`, "upd-5"); r.code != http.StatusForbidden {
		t.Fatalf("a limited key set another key's limit: %d %s", r.code, r.body)
	}
	ck, csrf := it.secLogin("upd-dev@example.com", authTestPassword, auth.RoleDeveloper, true)
	dev := with(ck, HeaderCSRF, csrf)
	if r := patch(dev, limitedID, `{"daily_refund_limit":50}`, "upd-6"); r.code != http.StatusOK {
		t.Fatalf("developer lowers a secret key's limit: %d %s", r.code, r.body)
	}
	for _, body := range []string{`{"daily_refund_limit":5000}`, `{"daily_refund_limit":null}`} {
		if r := patch(dev, limitedID, body, "upd-dev-"+body); r.code != http.StatusForbidden {
			t.Fatalf("developer lifts a secret key's limit with %s: %d %s", body, r.code, r.body)
		}
	}
	if r := patch(sk, limitedID, `{"daily_refund_limit":null}`, "upd-7"); r.code != http.StatusOK {
		t.Fatalf("secret key lifts the limit: %d %s", r.code, r.body)
	}
	// Revoked keys are not changed.
	if r := call(sk, "DELETE", "/v1/admin/api_keys/"+limitedID, "", "upd-revoke"); r.code != http.StatusOK {
		t.Fatalf("revoke: %d %s", r.code, r.body)
	}
	if r := patch(sk, limitedID, `{"name":"again"}`, "upd-8"); r.code != http.StatusConflict {
		t.Fatalf("update of a revoked key: %d %s", r.code, r.body)
	}
}

// Narrowing an allowlist needs no more than managing the key; anything else widens it.
func TestAllowlistNarrows(t *testing.T) {
	p := func(l ...string) []netip.Prefix { return prefixes(t, l...) }
	for _, c := range []struct {
		from, to []netip.Prefix
		want     bool
	}{
		{p(), p("10.0.0.0/8"), true},
		{p("10.0.0.0/8"), p("10.1.0.0/16", "10.2.3.4/32"), true},
		{p("10.0.0.0/8"), p(), false},
		{p("10.0.0.0/16"), p("10.0.0.0/8"), false},
		{p("10.0.0.0/8"), p("11.0.0.1/32"), false},
		{p("10.0.0.0/8"), p("2001:db8::/32"), false},
	} {
		if got := narrows(c.from, c.to); got != c.want {
			t.Errorf("narrows(%v, %v) = %v", c.from, c.to, got)
		}
	}
	if !samePrefixes(p("10.0.0.1/24", "10.0.0.0/24"), p("10.0.0.0/24")) || samePrefixes(p("10.0.0.0/24"), p()) {
		t.Error("samePrefixes")
	}
}

func prefixes(t *testing.T, l ...string) []netip.Prefix {
	t.Helper()
	out := []netip.Prefix{}
	for _, s := range l {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}
