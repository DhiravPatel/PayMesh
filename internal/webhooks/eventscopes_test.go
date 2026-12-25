package webhooks

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/paymesh/paymesh/internal/auth"
)

// Every catalogue event type names the scope that reads its resource: one without would be
// refused to every restricted key.
func TestEventReadScopesCoverCatalogue(t *testing.T) {
	for _, typ := range EventTypes {
		if eventReadScope(typ) == "" {
			t.Errorf("%s: no read scope in eventReadScopes", typ)
		}
	}
	// Dashboard roles that manage webhooks or read events read every resource, so they see and
	// subscribe to everything as before.
	for _, role := range auth.Roles {
		for _, env := range []string{"test", "live"} {
			p := &auth.Principal{Kind: auth.KindUser, Role: role, Environment: env}
			if (p.Can(auth.ScopeWebhooksWrite) || p.Can(auth.ScopeEventsRead)) && readableEventTypes(p) != nil {
				t.Errorf("%s (%s) cannot read every event type", role, env)
			}
		}
	}
}

// A restricted key with webhooks:write or events:read alone does not receive or list events of
// resources it cannot read.
func TestRestrictedKeyEventsLimitedToReadableResources(t *testing.T) {
	h := newHarness(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	t.Cleanup(srv.Close)
	key := func(scopes ...string) *auth.Principal {
		return &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", KeyID: "rk_1", TenantID: h.sc.TenantID,
			Environment: h.sc.Environment, Scopes: scopes}
	}
	errCode := func(out map[string]any) string {
		e, _ := out["error"].(map[string]any)
		c, _ := e["code"].(string)
		return c
	}
	wh := key(auth.ScopeWebhooksWrite, auth.ScopeEventsRead, auth.ScopePaymentsRead)
	for _, events := range [][]string{{"*"}, {"customer.updated"}, {"payment.*", "refund.*"}, {"subscription.created"}} {
		if code, out := h.call("POST", "/v1/admin/webhook_endpoints", map[string]any{"url": srv.URL, "events": events}, wh); code != 403 || errCode(out) != "permission_denied" {
			t.Fatalf("subscribe %v with payments:read only: %d %v", events, code, out)
		}
	}
	code, out := h.call("POST", "/v1/admin/webhook_endpoints", map[string]any{"url": srv.URL, "events": []string{"payment.*", "checkout_session.completed"}}, wh)
	if code != 201 {
		t.Fatalf("subscribe to payment events: %d %v", code, out)
	}
	ep := out["id"].(string)
	if code, out := h.call("PATCH", "/v1/admin/webhook_endpoints/"+ep, map[string]any{"events": []string{"*"}}, wh); code != 403 || errCode(out) != "permission_denied" {
		t.Fatalf("widen to *: %d %v", code, out)
	}
	// An endpoint subscribed to * by someone else cannot be pointed elsewhere by this key.
	all, _ := h.createEndpoint(srv.URL, "*")
	if code, out := h.call("PATCH", "/v1/admin/webhook_endpoints/"+all, map[string]any{"url": srv.URL + "/mine"}, wh); code != 403 || errCode(out) != "permission_denied" {
		t.Fatalf("redirect a * endpoint: %d %v", code, out)
	}
	if code, out := h.call("PATCH", "/v1/admin/webhook_endpoints/"+all, map[string]any{"description": "fine"}, wh); code != 200 {
		t.Fatalf("describe a * endpoint: %d %v", code, out)
	}
	// The full-scope secret key still subscribes to everything.
	if code, out := h.call("PATCH", "/v1/admin/webhook_endpoints/"+ep, map[string]any{"events": []string{"*"}}, nil); code != 200 {
		t.Fatalf("secret key widens to *: %d %v", code, out)
	}

	pay := h.emit("payment.succeeded", "pay_1", 1)
	cus := h.emit("customer.updated", "cus_1", 1)
	ev := key(auth.ScopeEventsRead, auth.ScopePaymentsRead)
	code, out = h.call("GET", "/v1/events", nil, ev)
	if code != 200 {
		t.Fatalf("list: %d %v", code, out)
	}
	for _, e := range out["data"].([]any) {
		if typ := e.(map[string]any)["type"]; typ != "payment.succeeded" {
			t.Fatalf("listed a %v event without its read scope", typ)
		}
	}
	if len(out["data"].([]any)) != 1 {
		t.Fatalf("list = %v", out["data"])
	}
	if code, out := h.call("GET", "/v1/events?type=customer.updated", nil, ev); code != 200 || len(out["data"].([]any)) != 0 {
		t.Fatalf("filtered list: %d %v", code, out)
	}
	if code, _ := h.call("GET", "/v1/events/"+pay, nil, ev); code != 200 {
		t.Fatalf("get payment event: %d", code)
	}
	if code, out := h.call("GET", "/v1/events/"+cus, nil, ev); code != 403 || errCode(out) != "permission_denied" {
		t.Fatalf("get customer event: %d %v", code, out)
	}
	if code, out := h.call("POST", "/v1/admin/events/"+cus+"/redeliver", map[string]any{"endpoint_id": ep}, wh); code != 403 || errCode(out) != "permission_denied" {
		t.Fatalf("redeliver customer event: %d %v", code, out)
	}
	// With customers:read as well, it sees both.
	if code, out := h.call("GET", "/v1/events", nil, key(auth.ScopeEventsRead, auth.ScopePaymentsRead, auth.ScopeCustomersRead)); code != 200 || len(out["data"].([]any)) != 2 {
		t.Fatalf("list with customers:read: %d %v", code, out)
	}
}
