package payments

import (
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/messages"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
)

type noTransport struct{ notify.Transport }

func TestReceiptMail(t *testing.T) {
	h := newHarness(t)
	h.e.Mail = &notify.Mailer{From: "PayMesh <no-reply@paymesh.test>", Transport: noTransport{}, Sealer: h.e.Vault}
	live := db.Scope{TenantID: h.s.TenantID, Environment: "live"}
	send := func(s db.Scope, email string) int {
		t.Helper()
		o, err := h.e.Create(h.ctx, s, CreateParams{Amount: 5000, Currency: "INR", OrderID: "o-" + s.Environment + email, Customer: &CustomerParams{Email: email, Name: "Asha"}})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		if err := h.d.Tenant(h.ctx, s, func(tx db.Tx) error {
			p, err := loadPayment(h.ctx, tx, s, o.ID, true)
			if err == nil {
				h.e.mailReceipt(h.ctx, tx, p)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := h.d.System(h.ctx, func(tx db.Tx) error {
			return tx.QueryRow(h.ctx, `SELECT count(*) FROM jobs WHERE kind=$1`, notify.JobKind).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := send(live, "a@example.com"); n != 0 {
		t.Fatalf("%d e-mails although receipts are off", n)
	}
	h.sql(`UPDATE tenants SET settings = settings || '{"email_receipts": true}' WHERE id=$1`, h.s.TenantID)
	h.e.Tenants.Invalidate(h.s.TenantID)
	if n := send(h.s, "b@example.com"); n != 0 {
		t.Fatalf("%d e-mails in test mode", n)
	}
	if n := send(live, "c@example.com"); n != 1 {
		t.Fatalf("%d e-mails, want 1", n)
	}
	if n := send(live, ""); n != 1 {
		t.Fatalf("%d e-mails, want 1", n)
	}
}

// A receipt goes by SMS or WhatsApp when the merchant's message endpoint asks for receipts and the
// payment has the customer's phone number, whatever the e-mail setting.
func TestReceiptMessage(t *testing.T) {
	h := newHarness(t)
	h.e.Messages = &messages.Service{DB: h.d, Vault: h.e.Vault, Dest: webhooks.New(webhooks.Config{DB: h.d, Vault: h.e.Vault, AllowPrivate: true})}
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO message_endpoints (id, tenant_id, environment, channel, target, kinds)
			VALUES ('mep_00000000000000000000000003',$1,$2,'sms','relay.example','{receipt}')`, h.s.TenantID, h.s.Environment); err != nil {
			return err
		}
		return h.e.Vault.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.s, OwnerType: "message_endpoint", OwnerID: "mep_00000000000000000000000003"},
			map[string][]byte{"url": []byte("http://127.0.0.1:1/relay"), "signing_secret": []byte("whsec_x")}, 0)
	}); err != nil {
		t.Fatal(err)
	}
	for i, phone := range []string{"+919800000011", ""} {
		o, err := h.e.Create(h.ctx, h.s, CreateParams{Amount: 5000, Currency: "INR", OrderID: "o-msg-" + string(rune('a'+i)),
			Customer: &CustomerParams{Phone: phone, Name: "Asha"}})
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
	}
	if n := h.num(`SELECT count(*) FROM customer_messages WHERE kind = 'receipt'`); n != 1 {
		t.Fatalf("%d receipt messages, want 1", n)
	}
}
