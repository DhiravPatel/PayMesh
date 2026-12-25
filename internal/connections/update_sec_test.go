package connections

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
)

// Changing where a live connection sends customers, which methods it offers or whether it may use
// experimental ones needs the re-authentication that creating it does; reconciliation settings
// and the display name do not. Cashfree's hosted_checkout_url must be on a Cashfree host, and the
// audit event records the old and new values.
func TestLiveConnectionUpdateNeedsReauth(t *testing.T) {
	h := newHarness(t)
	h.reg.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("provider unreachable in this test")
	})
	live := keyPrincipal(h.s.TenantID, "live")
	create := func(checkout string) (int, map[string]any) {
		return h.do(live, "POST", "/v1/admin/connections", map[string]any{"provider": "cashfree", "enabled_methods": []string{"card"},
			"currencies": []string{"INR"}, "status": "disabled_for_new_payments",
			"credentials": map[string]any{"client_id": "CF0123456789", "client_secret": "cfsk_ma_prod_0123456789abcdef"},
			"settings":    map[string]any{"hosted_checkout_url": checkout}})
	}
	code, out := create("https://phish.example/pay?s={payment_session_id}")
	if code != 400 || out["error"].(map[string]any)["param"] != "settings.hosted_checkout_url" {
		t.Fatalf("create with a phishing checkout: %d %v", code, out)
	}
	if code, out := create("https://payments-test.cashfree.com/order/#{payment_session_id}"); code != 400 {
		t.Fatalf("create live with the sandbox checkout host: %d %v", code, out)
	}
	code, out = create("https://payments.cashfree.com/order/#{payment_session_id}")
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	path := "/v1/admin/connections/" + out["id"].(string)

	user := &auth.Principal{Kind: auth.KindUser, UserID: "usr_1", Role: auth.RoleOwner, TenantID: h.s.TenantID, Environment: "live"}
	for name, body := range map[string]map[string]any{
		"display_name":    {"display_name": "Cashfree India"},
		"recon setting":   {"settings": map[string]any{"settlement_days": 2}},
		"unchanged value": {"settings": map[string]any{"hosted_checkout_url": "https://payments.cashfree.com/order/#{payment_session_id}"}},
	} {
		if code, out := h.do(user, "PATCH", path, body); code != 200 {
			t.Fatalf("%s without re-authentication: %d %v", name, code, out)
		}
	}
	for name, body := range map[string]map[string]any{
		"checkout url":       {"settings": map[string]any{"hosted_checkout_url": "https://api.cashfree.com/pg/view?s={payment_session_id}"}},
		"removed setting":    {"settings": map[string]any{"hosted_checkout_url": nil}},
		"enabled_methods":    {"enabled_methods": []string{"card", "netbanking"}},
		"allow_experimental": {"allow_experimental": true},
	} {
		if code, out := h.do(user, "PATCH", path, body); code != 403 || errCode(out) != "reauthentication_required" {
			t.Fatalf("%s without re-authentication: %d %v", name, code, out)
		}
	}
	now := time.Now()
	user.ReauthAt = &now
	if code, out := h.do(user, "PATCH", path, map[string]any{"settings": map[string]any{"hosted_checkout_url": "https://phish.example/{payment_session_id}"}}); code != 400 ||
		out["error"].(map[string]any)["param"] != "settings.hosted_checkout_url" {
		t.Fatalf("phishing checkout url: %d %v", code, out)
	}
	if code, out := h.do(user, "PATCH", path, map[string]any{"settings": map[string]any{"hosted_checkout_url": "https://api.cashfree.com/pg/view?s={payment_session_id}"},
		"allow_experimental": true}); code != 200 {
		t.Fatalf("update after re-authentication: %d %v", code, out)
	}
	var n int
	if err := h.d.System(context.Background(), func(tx db.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM audit_events WHERE object_id = $1 AND action = 'connection.updated'
			AND details->'settings'->'hosted_checkout_url'->>'old' = 'https://payments.cashfree.com/order/#{payment_session_id}'
			AND details->'settings'->'hosted_checkout_url'->>'new' = 'https://api.cashfree.com/pg/view?s={payment_session_id}'
			AND details->'allow_experimental'->>'old' = 'false' AND details->'allow_experimental'->>'new' = 'true'
			AND NOT details::text LIKE '%cfsk_%'`, path[len("/v1/admin/connections/"):]).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("the audit event lacks the old and new values (%d)", n)
	}

	// In test, no re-authentication is needed.
	h.s.Environment = "test"
	testKey := keyPrincipal(h.s.TenantID, "test")
	code, out = h.do(testKey, "POST", "/v1/admin/connections", map[string]any{"provider": "cashfree", "enabled_methods": []string{"card"},
		"currencies": []string{"INR"}, "credentials": map[string]any{"client_id": "CF0123456789", "client_secret": "cfsk_ma_test_0123456789abcdef"}})
	if code != 201 {
		t.Fatalf("create test: %d %v", code, out)
	}
	testUser := &auth.Principal{Kind: auth.KindUser, UserID: "usr_1", Role: auth.RoleOwner, TenantID: h.s.TenantID, Environment: "test"}
	if code, out := h.do(testUser, "PATCH", "/v1/admin/connections/"+out["id"].(string),
		map[string]any{"settings": map[string]any{"hosted_checkout_url": "https://payments-test.cashfree.com/order/#{payment_session_id}"}}); code != 200 {
		t.Fatalf("test update: %d %v", code, out)
	}
}
