package admin

import (
	"testing"

	"github.com/paymesh/paymesh/internal/db"
)

// Reading and saving the rules must not turn the tenant's risk_fail_mode into "open".
func TestRiskFailModeFollowsSetting(t *testing.T) {
	h := newHarness(t)
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `UPDATE tenants SET settings='{"risk_fail_mode":"closed"}' WHERE id=$1`, h.s.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, out := h.do(h.key, "GET", "/v1/admin/risk_rules", nil)
	code, out := h.do(h.key, "PUT", "/v1/admin/risk_rules", out)
	if code != 200 || out["fail_mode"] != nil || out["effective_fail_mode"] != "closed" {
		t.Fatalf("%d %v", code, out)
	}
	rule := func(field string) any {
		return map[string]any{"rules": []any{map[string]any{"id": "r", "action": "block",
			"when": map[string]any{"field": field, "op": "in_list", "value": "ip"}}}}
	}
	if code, out := h.do(h.key, "PUT", "/v1/admin/risk_rules", rule("customer.email")); code != 400 {
		t.Fatalf("an e-mail in an IP list: %d %v", code, out)
	}
	if code, out := h.do(h.key, "PUT", "/v1/admin/risk_rules", rule("ip")); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
}

func TestStaleDraftIsRefused(t *testing.T) {
	h := newHarness(t)
	doc := func(n int) map[string]any {
		return map[string]any{"name": "p", "defaults": map[string]any{"max_attempts": n}, "rules": []any{},
			"fallback": map[string]any{"type": "priority", "connections": "all_eligible"}}
	}
	_, p := h.do(h.key, "POST", "/v1/admin/routing_policies", map[string]any{"name": "p", "draft": doc(1)})
	path := "/v1/admin/routing_policies/" + p["id"].(string)
	if p["draft_version"] != 1.0 {
		t.Fatalf("%v", p)
	}
	code, out := h.do(h.key, "PUT", path, map[string]any{"draft": doc(2), "draft_version": 1})
	if code != 200 || out["draft_version"] != 2.0 {
		t.Fatalf("%d %v", code, out)
	}
	if code, out := h.do(h.key, "PUT", path, map[string]any{"draft": doc(3), "draft_version": 1}); code != 409 {
		t.Fatalf("stale save: %d %v", code, out)
	}
	if code, out := h.do(h.key, "POST", path+"/activate", map[string]any{"draft_version": 1}); code != 409 {
		t.Fatalf("stale activation: %d %v", code, out)
	}
	code, out = h.do(h.key, "POST", path+"/activate", map[string]any{"draft_version": 2})
	if code != 200 || out["active_version"] != 1.0 {
		t.Fatalf("%d %v", code, out)
	}
	if code, out := h.do(h.key, "PUT", path, doc(4)); code != 200 { // without a version, as before
		t.Fatalf("%d %v", code, out)
	}
}
