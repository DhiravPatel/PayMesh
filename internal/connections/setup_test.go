package connections

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Every real provider tells the merchant where each credential is, what to do in its dashboard and
// which webhook events to choose.
func TestAdaptersExplainTheirSetup(t *testing.T) {
	h := newHarness(t)
	code, out := h.do(keyPrincipal(h.s.TenantID, "test"), "GET", "/v1/admin/adapters", nil)
	if code != 200 {
		t.Fatalf("adapters: %d %v", code, out)
	}
	seen := 0
	for _, x := range out["data"].([]any) {
		a := x.(map[string]any)
		if a["code"] == "sandbox" {
			continue
		}
		seen++
		if len(a["setup"].([]any)) == 0 || len(a["webhook_events"].([]any)) == 0 {
			t.Errorf("%v has no setup steps or webhook events", a["code"])
		}
		for _, y := range a["credentials"].([]any) {
			c := y.(map[string]any)
			if c["help"] == nil {
				t.Errorf("%v: %v has no help", a["code"], c["name"])
			}
			for _, p := range asList(c["prefixes"]) {
				if strings.Contains(p.(string), "live") {
					t.Errorf("%v: %v shows the live prefix %v in test", a["code"], c["name"], p)
				}
			}
		}
	}
	if seen != 6 {
		t.Fatalf("checked %d providers, want 6", seen)
	}
}

func asList(v any) []any { l, _ := v.([]any); return l }

// Stripe shows the signing secret only after it has the webhook URL: the connection is created
// without it, says so, and takes it later without the other keys.
func TestWebhookSecretAddedAfterTheConnection(t *testing.T) {
	h := newHarness(t)
	h.reg.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
			Body: io.NopCloser(strings.NewReader(`{"object":"list","data":[],"has_more":false}`))}, nil
	})
	p := keyPrincipal(h.s.TenantID, "test")
	_, out := h.do(p, "GET", "/v1/admin/adapters", nil)
	creds := map[string]any{}
	for _, x := range out["data"].([]any) {
		if a := x.(map[string]any); a["code"] == "stripe" {
			for _, y := range a["credentials"].([]any) {
				c := y.(map[string]any)
				if c["after_webhook"] == true {
					continue
				}
				v := "value"
				if ps := asList(c["prefixes"]); len(ps) > 0 {
					v = ps[0].(string) + "0123456789abcdef"
				}
				creds[c["name"].(string)] = v
			}
		}
	}
	body := map[string]any{"provider": "stripe", "display_name": "Stripe", "credentials": creds,
		"enabled_methods": []string{"card"}, "currencies": []string{"INR"}, "allow_experimental": true}
	code, out := h.do(p, "POST", "/v1/admin/connections", body)
	if code != 201 {
		t.Fatalf("create without the webhook secret: %d %v", code, out)
	}
	id := out["id"].(string)
	message := func() string {
		t.Helper()
		code, out := h.do(p, "GET", "/v1/admin/connections/"+id+"/verification", nil)
		if code != 200 {
			t.Fatalf("verification: %d %v", code, out)
		}
		for _, x := range out["checks"].([]any) {
			if c := x.(map[string]any); c["name"] == "webhook" {
				s, _ := c["message"].(string)
				return s
			}
		}
		t.Fatal("no webhook check")
		return ""
	}
	if m := message(); !strings.Contains(m, "add its secret here") {
		t.Fatalf("the missing secret is not mentioned: %q", m)
	}
	rotate := func(v string) (int, map[string]any) {
		return h.do(p, "POST", "/v1/admin/connections/"+id+"/rotate_credentials", map[string]any{"credentials": map[string]any{"webhook_secret": v}})
	}
	if code, out := rotate("not-a-signing-secret"); code != 400 || !strings.Contains(fmt.Sprint(out), "invalid_format") {
		t.Fatalf("a wrong secret was not refused: %d %v", code, out)
	}
	if code, out := rotate("whsec_0123456789"); code != 200 {
		t.Fatalf("add the secret: %d %v", code, out)
	}
	if m := message(); strings.Contains(m, "add its secret here") {
		t.Fatalf("still asks for the secret: %q", m)
	}
}
