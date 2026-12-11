package checkout

import (
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/messages"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
)

// Defect (review 38): a reminder counted as sent (reminders_sent + 1) when nothing went out. With
// messages wired in, remind no longer skips on a server without e-mail, and a phone-only link
// passes reminder validation; when no message endpoint asks for payment_link_reminder (or the
// number is not international, or the hourly limit is reached) notifyCustomer sends nothing, yet the
// link reported the reminder as sent.
func TestReview38ReminderNotSentNotCounted(t *testing.T) {
	h := newHarness(t)
	h.e.Messages = &messages.Service{DB: h.d, Vault: h.v, Dest: webhooks.New(webhooks.Config{DB: h.d, Vault: h.v, AllowPrivate: true})}
	live := db.Scope{TenantID: h.s.TenantID, Environment: "live"}
	if err := h.d.Tenant(h.ctx, live, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO message_endpoints (id, tenant_id, environment, channel, target, kinds)
			VALUES ('mep_00000000000000000000000038',$1,'live','sms','relay.example','{payment_link}')`, live.TenantID); err != nil {
			return err
		}
		return h.v.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: live, OwnerType: "message_endpoint", OwnerID: "mep_00000000000000000000000038"},
			map[string][]byte{"url": []byte("https://relay.example/sms"), "signing_secret": []byte("whsec_x")}, 0)
	}); err != nil {
		t.Fatal(err)
	}
	ends := time.Now().Add(10 * 24 * time.Hour)
	l, err := h.svc.CreateLink(h.ctx, live, CreateLinkParams{Amount: 25000, Currency: "INR", ExpiresAt: &ends, ReminderDays: []int{1, 3},
		CustomerNotify: &NotifyInput{Phone: "+919800000038"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.offset.Store(int64(25 * time.Hour))
	if err := h.svc.SendReminders(h.ctx); err != nil {
		t.Fatal(err)
	}
	o, err := h.svc.GetLink(h.ctx, live, l.ID)
	if err != nil {
		t.Fatal(err)
	}
	var reminders int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM customer_messages WHERE kind = $1`, messages.KindPaymentLinkReminder).Scan(&reminders)
	}); err != nil {
		t.Fatal(err)
	}
	if reminders != 0 || o.RemindersSent != 0 {
		t.Fatalf("%d reminder messages, reminders_sent %d", reminders, o.RemindersSent)
	}
	if o.NextReminderAt == nil || o.NextReminderAt.Sub(o.CreatedAt.Time) != 3*24*time.Hour {
		t.Fatalf("the next reminder: %+v", o.NextReminderAt)
	}
}
