package payments

import (
	"testing"

	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/messages"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
)

// Defect (review 38): erasing a customer (DELETE /v1/customers/{id}) left the queued receipt
// messages of its payments in customer_messages, phone number and text included, and their job
// still delivered them to the erased customer's phone (an endpoint that is down is retried for
// about a day). EraseCustomerData removes every other copy of the phone number.
func TestReview38ErasureDropsQueuedMessages(t *testing.T) {
	h := newHarness(t)
	h.e.Messages = &messages.Service{DB: h.d, Vault: h.e.Vault, Dest: webhooks.New(webhooks.Config{DB: h.d, Vault: h.e.Vault, AllowPrivate: true})}
	name, phone := "Erased Subject", "+919800000038"
	var cus *customers.Customer
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO message_endpoints (id, tenant_id, environment, channel, target, kinds)
			VALUES ('mep_00000000000000000000000038',$1,$2,'sms','relay.example','{receipt}')`, h.s.TenantID, h.s.Environment); err != nil {
			return err
		}
		if err := h.e.Vault.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.s, OwnerType: "message_endpoint", OwnerID: "mep_00000000000000000000000038"},
			map[string][]byte{"url": []byte("http://127.0.0.1:1/relay"), "signing_secret": []byte("whsec_x")}, 0); err != nil {
			return err
		}
		var err error
		cus, err = h.e.Customers.Create(h.ctx, tx, h.s, customers.Params{Name: &name, Phone: &phone})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	o, err := h.e.Create(h.ctx, h.s, CreateParams{Amount: 5000, Currency: "INR", OrderID: "o-erase-msg", Customer: &CustomerParams{ID: cus.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		p, err := loadPayment(h.ctx, tx, h.s, o.ID, true)
		if err == nil {
			h.e.mailReceipt(h.ctx, tx, p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := h.num(`SELECT count(*) FROM customer_messages WHERE object_id = $1 AND status = 'queued' AND payload_enc IS NOT NULL`, o.ID); n != 1 {
		t.Fatalf("%d queued receipt messages, want 1", n)
	}
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, _, err := h.e.Customers.Erase(h.ctx, tx, h.s, cus.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sum, err := h.e.EraseCustomerData(h.ctx, h.s, cus.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n := h.num(`SELECT count(*) FROM customer_messages WHERE object_id = $1 AND (status = 'queued' OR payload_enc IS NOT NULL)`, o.ID); n != 0 || sum.Messages != 1 {
		t.Fatalf("%d messages of the erased customer still queued with content (summary %+v)", n, sum)
	}
	if n := h.num(`SELECT count(*) FROM customer_messages WHERE object_id = $1 AND to_masked LIKE '%0038'`, o.ID); n != 1 {
		t.Fatal("the record of the message is gone")
	}
}
