package paymesh

import (
	"context"
	"encoding/json"
	"testing"
)

const liveConnJSON = `{"id":"conn_1","object":"provider_connection","provider":"stripe","display_name":"Stripe","environment":"live","status":"active","enabled_methods":["card"],"currencies":["USD"],"webhook_url":"https://pay.example/hooks/stripe/conn_1","livemode":true,"created_at":"2026-12-22T00:00:00.000Z","updated_at":"2026-12-22T00:00:00.000Z"}`

// A live connection enabled before its check passed carries the reason in the request body.
func TestEnableSkippingCheck(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: liveConnJSON}, fakeResponse{status: 200, body: liveConnJSON})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	if _, err := c.Admin.Connections.Enable(ctx, "conn_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Admin.Connections.EnableSkippingCheck(ctx, "conn_1", "Took payments for years"); err != nil {
		t.Fatal(err)
	}
	r := f.reqs()
	if r[0].Path != "/v1/admin/connections/conn_1/enable" || (r[0].Body != "" && r[0].Body != "{}") {
		t.Fatalf("enable: %+v", r[0])
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(r[1].Body), &body); err != nil || body["skip_check"] != true || body["skip_check_reason"] != "Took payments for years" {
		t.Fatalf("enable skipping the check: %s %v", r[1].Body, err)
	}
}
