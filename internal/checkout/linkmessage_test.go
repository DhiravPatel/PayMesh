package checkout

import (
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/messages"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
)

// A link with customer_notify.phone goes out by SMS or WhatsApp when the merchant's endpoint asks for
// payment links, also in test mode (the endpoint is the merchant's own), and Send works with a phone
// number alone.
func TestPaymentLinkMessage(t *testing.T) {
	h := newHarness(t)
	h.e.Messages = &messages.Service{DB: h.d, Vault: h.v, Dest: webhooks.New(webhooks.Config{DB: h.d, Vault: h.v, AllowPrivate: true})}
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO message_endpoints (id, tenant_id, environment, channel, target, kinds)
			VALUES ('mep_00000000000000000000000001',$1,$2,'whatsapp','relay.example','{payment_link}')`, h.s.TenantID, h.s.Environment); err != nil {
			return err
		}
		return h.v.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.s, OwnerType: "message_endpoint", OwnerID: "mep_00000000000000000000000001"},
			map[string][]byte{"url": []byte("http://127.0.0.1:1/relay"), "signing_secret": []byte("whsec_x")}, 0)
	}); err != nil {
		t.Fatal(err)
	}
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 50000, Currency: "INR", Description: "Rent",
		CustomerNotify: &NotifyInput{Phone: "+919800000009"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var kind, object, to string
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT kind, object_id, to_masked FROM customer_messages WHERE tenant_id = $1`, h.s.TenantID).Scan(&kind, &object, &to)
	}); err != nil {
		t.Fatalf("no message: %v", err)
	}
	if kind != messages.KindPaymentLink || object != l.ID || strings.Contains(to, "98000000") {
		t.Fatalf("message %s %s %s", kind, object, to)
	}
	if got := h.link(l.ID); got.MessagedAt == nil || got.EmailedAt != nil {
		t.Fatal("the link does not record that it was messaged (and not e-mailed)")
	}
	// Sending again within the hour is refused, as for e-mail.
	if _, err := h.svc.SendLink(h.ctx, h.s, l.ID, nil); !isCode(err, "rate_limited") {
		t.Fatalf("send again at once: %v", err)
	}
}
