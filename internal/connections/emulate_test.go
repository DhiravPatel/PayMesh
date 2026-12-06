package connections

import (
	"strings"
	"testing"
)

// TestSandboxEmulateValidation: the sandbox profile's emulate setting (12 §12.2.3, "status
// vocabulary and webhook shape only, not branding") names a supported provider family. Connection
// create and update reject any other value with a clear error listing the supported families;
// a supported family, or the empty value (the sandbox's own vocabulary), is accepted.
func TestSandboxEmulateValidation(t *testing.T) {
	h := newHarness(t)
	p := keyPrincipal(h.s.TenantID, "test")
	families := []string{"razorpay-like", "cashfree-like", "stripe-like", "adyen-like", "payu-like"}
	settings := func(v string) map[string]any {
		return map[string]any{"sandbox_profile": map[string]any{"emulate": v, "idempotency": "weak"}}
	}
	rejected := func(what string, code int, out map[string]any) {
		t.Helper()
		e, _ := out["error"].(map[string]any)
		msg, _ := e["message"].(string)
		if code != 400 || errCode(out) != "invalid_request" || !strings.Contains(msg, "emulate") {
			t.Fatalf("%s: %d %v", what, code, out)
		}
		for _, f := range families {
			if !strings.Contains(msg, f) {
				t.Errorf("%s: the error does not list %s: %q", what, f, msg)
			}
		}
	}

	for _, bad := range []string{"acme-like", "razorpay", "Stripe-Like"} {
		code, out := h.do(p, "POST", "/v1/admin/connections", map[string]any{"provider": "sandbox", "settings": settings(bad)})
		rejected("create emulate="+bad, code, out)
	}

	var id string
	for _, ok := range append(families, "") {
		code, conn := h.do(p, "POST", "/v1/admin/connections", map[string]any{"provider": "sandbox", "settings": settings(ok)})
		if code != 201 {
			t.Fatalf("create emulate=%q: %d %v", ok, code, conn)
		}
		prof := conn["settings"].(map[string]any)["sandbox_profile"].(map[string]any)
		if prof["emulate"] != ok {
			t.Fatalf("create emulate=%q stored %v", ok, prof)
		}
		id = conn["id"].(string)
	}

	code, out := h.do(p, "PATCH", "/v1/admin/connections/"+id, map[string]any{"settings": settings("acme-like")})
	rejected("update emulate=acme-like", code, out)
	code, out = h.do(p, "PATCH", "/v1/admin/connections/"+id, map[string]any{"settings": settings("adyen-like")})
	if code != 200 || out["settings"].(map[string]any)["sandbox_profile"].(map[string]any)["emulate"] != "adyen-like" {
		t.Fatalf("update emulate=adyen-like: %d %v", code, out)
	}
	code, out = h.do(p, "POST", "/v1/admin/connections/"+id+"/validate", nil)
	if code != 200 || out["valid"] != true {
		t.Fatalf("validate: %d %v", code, out)
	}
}
