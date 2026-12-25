package invoices

import (
	"net/url"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/payments"
)

// The receipt link goes to payments:read keys, webhooks, the portal and subscription pages, so the
// receipt page links no invoice: a draft's form would issue it with anybody's details, and an issued
// invoice shows the buyer's details unmasked.
func TestReceiptLinksNoInvoice(t *testing.T) {
	h := newHarness(t, indianSeller)
	receipt := func(p *payments.Object, inv *Invoice) {
		t.Helper()
		got, err := h.e.Get(h.ctx, h.s, p.ID, payments.Expand{})
		h.must(err)
		if got.ReceiptURL == "" {
			t.Fatal("no receipt_url")
		}
		page := h.page(got.ReceiptURL, nil)
		if !strings.Contains(page, "not a tax invoice") || !strings.Contains(page, p.ID) {
			t.Fatalf("not the receipt: %s", page)
		}
		token := h.svc.Token(inv.ID)
		for _, leak := range []string{"/checkout/invoice/", inv.ID, token, url.QueryEscape(token), "View the invoice"} {
			if strings.Contains(page, leak) {
				t.Errorf("%s receipt shows %q", inv.Status, leak)
			}
		}
	}
	// A draft: no link, no token that could complete it.
	draft := h.paid(59000, nil)
	inv, err := h.svc.Make(h.ctx, h.s, draft.ID, nil, false, "system")
	h.must(err)
	if inv.Status != StatusDraft {
		t.Fatalf("%+v", inv)
	}
	receipt(draft, inv)
	// Issued: still no link to the buyer's invoice.
	issued := h.paid(118000, &payments.Address{Line1: "4 Church St", City: "Bengaluru", State: "KA", Country: "IN"})
	if inv, err = h.svc.Make(h.ctx, h.s, issued.ID, nil, false, "system"); err != nil || inv.Status == StatusDraft || inv.Number == "" {
		t.Fatalf("%+v %v", inv, err)
	}
	receipt(issued, inv)
}
