package subscriptions

import (
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/messages"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
)

// With notify_customer, a customer with a phone number gets the subscription's notices by SMS or
// WhatsApp, for the kinds the merchant's endpoint asks for; the approval and its start here.
func TestSubscriptionMessages(t *testing.T) {
	h := newHarness(t)
	h.e.Messages = &messages.Service{DB: h.d, Vault: h.e.Vault, Dest: webhooks.New(webhooks.Config{DB: h.d, Vault: h.e.Vault, AllowPrivate: true})}
	h.system(`UPDATE customers SET phone_enc = NULL WHERE id = $1`, h.customer)
	phone := "+919800000010"
	h.must(h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		c, err := h.e.Customers.Get(h.ctx, tx, h.sc, h.customer)
		if err != nil {
			return err
		}
		enc, err := h.e.Vault.EncryptField(h.ctx, tx, h.sc, "customers", c.ID, "phone_enc", []byte(phone))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(h.ctx, `UPDATE customers SET phone_enc = $2 WHERE id = $1 AND tenant_id = $3`, c.ID, enc, h.sc.TenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(h.ctx, `INSERT INTO message_endpoints (id, tenant_id, environment, channel, target, kinds)
			VALUES ('mep_00000000000000000000000002',$1,$2,'sms','relay.example','{subscription_approval,subscription_started}')`,
			h.sc.TenantID, h.sc.Environment); err != nil {
			return err
		}
		return h.e.Vault.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.sc, OwnerType: "message_endpoint", OwnerID: "mep_00000000000000000000000002"},
			map[string][]byte{"url": []byte("http://127.0.0.1:1/relay"), "signing_secret": []byte("whsec_x")}, 0)
	}))
	id := h.subscribe(`,"notify_customer":true`)
	var kinds []string
	h.must(h.d.TenantRead(h.ctx, h.sc, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT kind FROM customer_messages WHERE object_id = $1 AND tenant_id = $2 ORDER BY created_at, id`, id, h.sc.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			kinds = append(kinds, k)
		}
		return rows.Err()
	}))
	if strings.Join(kinds, ",") != "subscription_approval,subscription_started" {
		t.Fatalf("messages %v", kinds)
	}
}
