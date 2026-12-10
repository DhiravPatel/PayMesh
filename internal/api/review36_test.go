package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// Review 36, defect: the response of POST /v1/customer_portal/sessions was stored for idempotent
// replay with its url, whose ?token= is the portal's secret (the session keeps only its hash).
// The idempotency record kept a working portal link, and a replay with the same key (scoped to the
// tenant and environment, retained for 30 days) returned it again, unlike checkout client secrets.
func TestReview36ScrubStoredPortalSecret(t *testing.T) {
	in := `{"id":"cps_1","object":"customer_portal_session","customer_id":"cus_1","url":"https://pay.example/portal/cps_1?token=Zq7secretsecret","livemode":false}`
	out := string(scrubStored([]byte(in)))
	if strings.Contains(out, "Zq7secretsecret") {
		t.Fatalf("portal secret kept for replay: %s", out)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatal(err)
	}
	if m["url"] != "https://pay.example/portal/cps_1" || m["id"] != "cps_1" || m["customer_id"] != "cus_1" {
		t.Fatalf("scrubbed object %v", m)
	}
	// A merchant URL with a token parameter in another object (a webhook endpoint) is replayed as sent.
	hook := `{"id":"whe_1","object":"webhook_endpoint","url":"https://merchant.example/hook?token=abc"}`
	if got := string(scrubStored([]byte(hook))); got != hook {
		t.Fatalf("webhook endpoint changed: %s", got)
	}
}
