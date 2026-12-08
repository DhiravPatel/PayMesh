package checkout

import (
	"net/http"
	"strings"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/payments"
)

type nowhere struct{ notify.Transport }

func TestReceipt(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 250000, Currency: "INR", OrderID: "inv-7", Description: "Blue <b>shoes</b>",
		Method: &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: "success@sandbox"}}, Confirm: true,
		Customer: &payments.CustomerParams{Email: "asha@example.com", Name: "Asha"}, ReturnURL: "https://shop.example/r"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/checkout/receipt/" + p.ID
	token := "?token=" + h.e.ReceiptToken(p.ID)
	if w := h.browser(true).get(path + token); p.ReceiptURL != "" || w.Code != http.StatusNotFound {
		t.Fatalf("receipt before the payment: %q %d", p.ReceiptURL, w.Code)
	}
	h.e.Mail = &notify.Mailer{From: "PayMesh <no-reply@paymesh.test>", Transport: nowhere{}, Sealer: h.e.Vault}
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `UPDATE tenants SET settings = settings || '{"email_receipts": true}' WHERE id=$1`, h.s.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.e.Tenants.Invalidate(h.s.TenantID)
	h.advance(10e9)
	if _, err := h.e.Sync(h.ctx, h.s, p.ID); err != nil {
		t.Fatal(err)
	}
	if p, err = h.e.Get(h.ctx, h.s, p.ID, payments.Expand{}); err != nil || p.Status != "succeeded" || p.ReceiptURL != testBase+path+token {
		t.Fatalf("%+v %v", p, err)
	}
	b := h.browser(true)
	w := b.get(path + token)
	b.wantPage(w, path, "not a tax invoice")
	for _, want := range []string{"2,500.00", "inv-7", "UPI", p.ID, "Blue &lt;b&gt;shoes&lt;/b&gt;", "Date"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("receipt without %q: %s", want, w.Body)
		}
	}
	if strings.Contains(w.Body.String(), "asha") || strings.Contains(w.Body.String(), "success@sandbox") {
		t.Error("personal data on the receipt")
	}
	// Each token opens its own page only.
	if w := h.browser(true).get(path + "?token=" + h.e.PageToken(p.ID)); w.Code != http.StatusNotFound {
		t.Errorf("payment token: %d", w.Code)
	}
	if w := h.browser(true).get("/checkout/pay/" + p.ID + token); w.Code != http.StatusNotFound {
		t.Errorf("receipt token: %d", w.Code)
	}
	var n int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM jobs WHERE kind=$1`, notify.JobKind).Scan(&n)
	}); err != nil || n != 0 {
		t.Errorf("%d e-mails for a test payment, %v", n, err)
	}
}
