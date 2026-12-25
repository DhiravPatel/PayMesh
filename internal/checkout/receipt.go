package checkout

import (
	"net/http"
	"strings"

	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

func (s *Service) receiptPage(id string) hostedPage {
	return hostedPage{id: id, path: s.basePath() + "/checkout/receipt/" + id, param: "token"}
}

// handleReceipt is GET /checkout/receipt/{payment_id}[?token=]: the receipt of a succeeded payment
// (receipt_url), to print or keep. Its token opens no other page. The receipt link goes to API keys,
// webhooks, the portal and subscription pages, so it links no invoice: an invoice shows the buyer's
// details unmasked, and a draft's form issues it.
func (s *Service) handleReceipt(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("payment_id")
	if !ids.Valid(id, ids.Payment) {
		return notFoundPage()
	}
	page := s.receiptPage(id)
	_, done, err := s.openPage(w, r, page, func(token string) error {
		if !s.engine.CheckReceiptToken(id, token) {
			return payments.ErrNotFound
		}
		return nil
	})
	if err != nil || done {
		return err
	}
	ctx := r.Context()
	sc, err := s.engine.ScopeOf(ctx, id)
	if err != nil {
		return err
	}
	p, err := s.engine.Get(ctx, sc, id, payments.Expand{})
	if err != nil {
		return err
	}
	if p.Status != string(sm.PaymentSucceeded) {
		return notFoundPage()
	}
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	at, err := s.engine.PaidAt(ctx, sc, id)
	if err != nil {
		return err
	}
	v := s.newView(t, "", sc.Environment)
	v.State, v.Title, v.Heading, v.Amount, v.AmountLabel = "receipt", "Receipt", "Receipt", formatAmount(p.AmountCaptured, p.Currency), "Paid"
	v.Root = rootData{Kind: "payment", PaymentID: id, ClientSecret: s.engine.ReceiptToken(id)}
	add := func(label, value string) {
		if value != "" {
			v.Terms = append(v.Terms, termView{label, value})
		}
	}
	if !at.IsZero() {
		add("Date", formatDate(at, t))
	}
	add("For", p.Description)
	add("Order", p.OrderID)
	add("Paid with", methodText(p.PaymentMethod))
	add("Payment", p.ID)
	if p.AmountRefunded > 0 {
		add("Refunded", formatAmount(p.AmountRefunded, p.Currency))
	}
	s.setPageCookie(w, page, v.Root.ClientSecret, confirmingPageCookie)
	s.renderPage(w, v)
	return nil
}

func methodText(m *payments.MethodObject) string {
	if m == nil {
		return ""
	}
	text := map[string]string{"upi": "UPI", "card": "Card", "netbanking": "Net banking", "wallet": "Wallet", "emi": "EMI"}[string(m.Type)]
	if text == "" {
		text = displayName(string(m.Type))
	}
	if m.Details != nil && m.Details.Card != nil && m.Details.Card.Last4 != "" {
		text += " " + strings.TrimSpace(displayName(m.Details.Card.Brand)+" ending in "+m.Details.Card.Last4)
	}
	return text
}
