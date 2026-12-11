package subscriptions

import (
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/messages"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
)

// Defect (review 38): erasing a customer left the queued SMS or WhatsApp notices of its
// subscriptions (phone number and text) in customer_messages, still to be delivered.
func TestReview38ErasureDropsSubscriptionMessages(t *testing.T) {
	h := newHarness(t)
	h.e.Messages = &messages.Service{DB: h.d, Vault: h.e.Vault, Dest: webhooks.New(webhooks.Config{DB: h.d, Vault: h.e.Vault, AllowPrivate: true})}
	h.must(h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		enc, err := h.e.Vault.EncryptField(h.ctx, tx, h.sc, "customers", h.customer, "phone_enc", []byte("+919800000038"))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(h.ctx, `UPDATE customers SET phone_enc = $2 WHERE id = $1 AND tenant_id = $3`, h.customer, enc, h.sc.TenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(h.ctx, `INSERT INTO message_endpoints (id, tenant_id, environment, channel, target, kinds)
			VALUES ('mep_00000000000000000000000039',$1,$2,'sms','relay.example','{subscription_approval,subscription_started}')`,
			h.sc.TenantID, h.sc.Environment); err != nil {
			return err
		}
		return h.e.Vault.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.sc, OwnerType: "message_endpoint", OwnerID: "mep_00000000000000000000000039"},
			map[string][]byte{"url": []byte("http://127.0.0.1:1/relay"), "signing_secret": []byte("whsec_x")}, 0)
	}))
	id := h.subscribe(`,"notify_customer":true`)
	count := func() (n int) {
		h.must(h.d.TenantRead(h.ctx, h.sc, func(tx db.Tx) error {
			return tx.QueryRow(h.ctx, `SELECT count(*) FROM customer_messages WHERE object_id = $1 AND tenant_id = $2 AND (status = 'queued' OR payload_enc IS NOT NULL)`, id, h.sc.TenantID).Scan(&n)
		}))
		return n
	}
	if count() == 0 {
		t.Fatal("no message queued")
	}
	h.must(h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		_, _, err := h.e.Customers.Erase(h.ctx, tx, h.sc, h.customer)
		return err
	}))
	if _, err := h.e.EraseCustomerData(h.ctx, h.sc, h.customer); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Fatalf("%d messages of the erased customer still queued with content", n)
	}
}
