package payments

import (
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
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
