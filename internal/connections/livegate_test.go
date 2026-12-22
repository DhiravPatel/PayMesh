package connections

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
)

// Customers pay through a live connection only once it has proved itself with real traffic, or
// when someone decides otherwise on purpose and says why.
func TestLiveConnectionsAreProvedFirst(t *testing.T) {
	h := newHarness(t)
	h.reg.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
			Body: io.NopCloser(strings.NewReader(`{"object":"list","data":[],"has_more":false}`))}, nil
	})
	live := keyPrincipal(h.s.TenantID, "live")
	body := func(extra map[string]any) map[string]any {
		b := map[string]any{"provider": "stripe", "enabled_methods": []string{"card"}, "currencies": []string{"USD"},
			"credentials": map[string]any{"secret_key": "sk_live_0123456789abcdef", "publishable_key": "pk_live_0123456789abcdef",
				"webhook_secret": "whsec_0123456789abcdef"}}
		for k, v := range extra {
			b[k] = v
		}
		return b
	}
	rows := func(q string, args ...any) (n int) {
		t.Helper()
		if err := h.d.System(context.Background(), func(tx db.Tx) error { return tx.QueryRow(context.Background(), q, args...).Scan(&n) }); err != nil {
			t.Fatal(err)
		}
		return n
	}

	for name, c := range map[string]struct {
		extra map[string]any
		code  int
		err   string
	}{
		"active by default":    {nil, 409, "connection_not_verified"},
		"active":               {map[string]any{"status": "active"}, 409, "connection_not_verified"},
		"no reason":            {map[string]any{"status": "active", "skip_check": true}, 400, "invalid_request"},
		"reason alone":         {map[string]any{"status": "disabled_for_new_payments", "skip_check_reason": "we tested it elsewhere"}, 400, "invalid_request"},
		"reason too short":     {map[string]any{"status": "active", "skip_check": true, "skip_check_reason": "  because  "}, 400, "invalid_request"},
		"reason with no check": {map[string]any{"skip_check": false, "skip_check_reason": "x"}, 400, "invalid_request"},
	} {
		if code, out := h.do(live, "POST", "/v1/admin/connections", body(c.extra)); code != c.code || errCode(out) != c.err {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if n := rows(`SELECT count(*) FROM provider_connections`); n != 0 {
		t.Fatalf("refused creations stored %d connections", n)
	}

	code, out := h.do(live, "POST", "/v1/admin/connections", body(map[string]any{"status": "disabled_for_new_payments"}))
	if code != 201 {
		t.Fatalf("create closed: %d %v", code, out)
	}
	id := out["id"].(string)
	path := "/v1/admin/connections/" + id
	code, out = h.do(live, "POST", path+"/enable", nil)
	if code != 409 || errCode(out) != "connection_not_verified" {
		t.Fatalf("enable unproved: %d %v", code, out)
	}
	open := out["error"].(map[string]any)["details"].(map[string]any)["open_checks"].([]any)
	if len(open) == 0 || !strings.Contains(out["error"].(map[string]any)["message"].(string), "payment") {
		t.Fatalf("the open checks are not named: %v", out)
	}

	// Skipping it is a sensitive action: a dashboard user confirms their password first.
	user := &auth.Principal{Kind: auth.KindUser, UserID: "usr_1", Role: auth.RoleOwner, TenantID: h.s.TenantID, Environment: "live"}
	skip := map[string]any{"skip_check": true, "skip_check_reason": "Paid and refunded by hand at Stripe"}
	if code, out := h.do(user, "POST", path+"/enable", skip); code != 403 || errCode(out) != "reauthentication_required" {
		t.Fatalf("skip without re-authentication: %d %v", code, out)
	}
	now := time.Now()
	user.ReauthAt = &now
	if code, out := h.do(user, "POST", path+"/enable", skip); code != 200 || out["status"] != "active" {
		t.Fatalf("skip: %d %v", code, out)
	}
	if n := rows(`SELECT count(*) FROM audit_events WHERE object_id=$1 AND action='connection.enabled' AND details->>'skip_check_reason' = 'Paid and refunded by hand at Stripe' AND details ? 'open_checks'`, id); n != 1 {
		t.Fatalf("the skipped check is not in the audit log (%d)", n)
	}

	// Once everything has passed, enabling needs nothing more.
	if code, out := h.do(live, "POST", path+"/disable", nil); code != 200 {
		t.Fatalf("disable: %d %v", code, out)
	}
	sc := db.Scope{TenantID: h.s.TenantID, Environment: "live"}
	for _, c := range []string{registry.CheckPayment, registry.CheckWebhook, registry.CheckStatusLookup, registry.CheckRefund} {
		if _, err := h.svc.Proved(context.Background(), sc, payments.Proof{ConnectionID: id, Check: c, PaymentID: "pay_x", RefundID: "rfd_x", StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := h.do(live, "POST", path+"/enable", nil); code != 200 || out["status"] != "active" {
		t.Fatalf("enable a proved connection: %d %v", code, out)
	}
	// Test connections are never held back.
	test := keyPrincipal(h.s.TenantID, "test")
	b := body(nil)
	b["credentials"] = map[string]any{"secret_key": "sk_test_0123456789abcdef", "publishable_key": "pk_test_0123456789abcdef"}
	if code, out := h.do(test, "POST", "/v1/admin/connections", b); code != 201 || out["status"] != "active" {
		t.Fatalf("test connection: %d %v", code, out)
	}
}

// An owner may still make a new live connection active at once, with a reason.
func TestLiveConnectionActiveWithReason(t *testing.T) {
	h := newHarness(t)
	h.reg.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
			Body: io.NopCloser(strings.NewReader(`{"object":"list","data":[],"has_more":false}`))}, nil
	})
	code, out := h.do(keyPrincipal(h.s.TenantID, "live"), "POST", "/v1/admin/connections", map[string]any{"provider": "stripe",
		"enabled_methods": []string{"card"}, "currencies": []string{"USD"}, "status": "active", "skip_check": true,
		"skip_check_reason": "Moved from our old system, where it took payments for years",
		"credentials":       map[string]any{"secret_key": "sk_live_0123456789abcdef", "publishable_key": "pk_live_0123456789abcdef"}})
	if code != 201 || out["status"] != "active" {
		t.Fatalf("create active with a reason: %d %v", code, out)
	}
	var n int
	_ = h.d.System(context.Background(), func(tx db.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM audit_events WHERE object_id=$1 AND action='connection.created' AND details->>'skip_check_reason' LIKE 'Moved from%'`, out["id"]).Scan(&n)
	})
	if n != 1 {
		t.Fatal("the reason is not in the audit log")
	}
}
