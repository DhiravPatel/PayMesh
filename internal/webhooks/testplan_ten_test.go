package webhooks

import (
	"bytes"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// addRazorpayConn adds an active Razorpay connection with the given webhook secret to scope sc.
func (h *harness) addRazorpayConn(sc db.Scope, webhookSecret string) string {
	h.t.Helper()
	id := ids.New(ids.Connection)
	err := h.d.Tenant(h.ctx, sc, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies) VALUES ($1,$2,$3,'razorpay','Razorpay','active','{"upi":["intent"]}','{INR}')`,
			id, sc.TenantID, sc.Environment); err != nil {
			return err
		}
		return h.v.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: sc, OwnerType: "connection", OwnerID: id},
			map[string][]byte{"key_id": []byte("rzp_test_tenant"), "key_secret": []byte("key-secret-" + sc.TenantID),
				"webhook_secret": []byte(webhookSecret)}, 0)
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

func razorpayHook(connID, eventID string, body []byte, secret string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/hooks/razorpay/"+connID, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Razorpay-Event-Id", eventID)
	r.Header.Set("X-Razorpay-Signature", hex.EncodeToString(sdk.HMACSHA256([]byte(secret), body)))
	return r
}

// TST-TEN-006: a webhook to /hooks/razorpay/{tenant B connection} signed with tenant A's
// webhook secret is rejected with 401 and nothing is stored or processed for B.
func TestInboundWebhookSignedWithOtherTenantSecret(t *testing.T) {
	h := newHarness(t)
	const secretA, secretB = "whsec_rzp_tenant_a_0123456789abcdef", "whsec_rzp_tenant_b_fedcba9876543210"
	connA := h.addRazorpayConn(h.sc, secretA)
	sb := db.Scope{TenantID: testdb.SeedTenant(t, h.d, "ten_whk_b"), Environment: "test"}
	connB := h.addRazorpayConn(sb, secretB)

	body := []byte(`{"entity":"event","event":"payment.captured","contains":["payment"],"created_at":1767225600,
		"payload":{"payment":{"entity":{"id":"pay_RzpB000000001","entity":"payment","amount":5000,"currency":"INR","status":"captured",
		"order_id":"order_RzpB00000001","method":"upi","notes":{}}}}}`)

	// Tenant A's secret on B's URL: 401, no row for either connection.
	if code := h.hook(razorpayHook(connB, "evt_cross_1", body, secretA)); code != http.StatusUnauthorized {
		t.Fatalf("B's endpoint accepted a webhook signed with A's secret: %d", code)
	}
	// A webhook addressed to A's URL but signed with B's secret is rejected the same way.
	if code := h.hook(razorpayHook(connA, "evt_cross_2", body, secretB)); code != http.StatusUnauthorized {
		t.Fatalf("A's endpoint accepted a webhook signed with B's secret: %d", code)
	}
	if n := h.count(`SELECT count(*) FROM inbound_webhooks`); n != 0 {
		t.Fatalf("forged webhooks stored: %d rows", n)
	}
	if len(h.applied) != 0 {
		t.Fatalf("forged webhook applied: %v", h.applied)
	}

	// Control: B's own secret on B's URL is accepted and stored under tenant B only.
	if code := h.hook(razorpayHook(connB, "evt_ok_1", body, secretB)); code != http.StatusOK {
		t.Fatalf("genuine webhook: %d", code)
	}
	if n := h.count(`SELECT count(*) FROM inbound_webhooks WHERE connection_id = $1 AND tenant_id = $2`, connB, sb.TenantID); n != 1 {
		t.Fatalf("genuine webhook rows for B: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM inbound_webhooks WHERE tenant_id <> $1`, sb.TenantID); n != 0 {
		t.Fatalf("rows for another tenant: %d", n)
	}
}
