package checkout

import (
	"encoding/json"
	"net/http"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
)

// Provider page (next action sdk_handoff). Razorpay, Cashfree, Stripe and Adyen collect some
// payments in their own browser SDK. Their scripts run on a page of their own, never on the page
// that holds the client secret:
//
//	GET /checkout/{cs_id}/provider/open           (session page)
//	GET /checkout/pay/{payment_id}/provider/open  (payment page)
//
// The page cookie opens it and it embeds no secret. Its CSP lets scripts talk only to the
// provider, not to PayMesh (connect-src and frame-src name no 'self'). provider.js (web/checkout/src/hosted.ts)
// starts the SDK. When the SDK reports an end the browser leaves for /checkout/return/…, which
// asks the provider for the result: what the browser reports is never trusted.

// handoffProvider is a provider whose browser SDK the hosted pages can run.
type handoffProvider struct {
	name    string
	sources string // CSP host sources of its scripts, frames, requests and forms
}

var handoffProviders = map[string]handoffProvider{
	"razorpay": {"Razorpay", "https://*.razorpay.com"},
	"cashfree": {"Cashfree", "https://*.cashfree.com"},
	"stripe":   {"Stripe", "https://js.stripe.com https://*.js.stripe.com https://api.stripe.com https://hooks.stripe.com https://pay.google.com https://google.com/pay"},
	"adyen":    {"Adyen", "https://*.adyen.com https://pay.google.com https://google.com/pay https://applepay.cdn-apple.com"},
}

// handoffOf returns the provider of an sdk_handoff the hosted pages can run.
func handoffOf(na *sdk.NextAction) (handoffProvider, bool) {
	if na == nil || na.Type != sdk.NextActionSDKHandoff || na.SDKHandoff == nil {
		return handoffProvider{}, false
	}
	p, ok := handoffProviders[na.SDKHandoff.Provider]
	return p, ok
}

// providerPath is the provider page that belongs to a hosted page.
func (p hostedPage) providerPath(acc pageAccess) string {
	sub := p
	sub.path += "/provider/open"
	return sub.url(acc.secret, acc.cookie)
}

type providerView struct {
	Lang, Title, CSSURL, JSURL, Nonce string
	TestMode                          bool
	Merchant, MerchantOr              string
	Amount, AmountLabel               string
	Provider                          string
	Handoff                           string // sdk_handoff as JSON
	BackURL, DoneURL                  string
}

// renderProvider renders the provider page of na. backURL is the hosted page, doneURL the return
// route that asks the provider.
func (s *Service) renderProvider(w http.ResponseWriter, v *pageView, na *sdk.NextAction, backURL, doneURL string) error {
	hp, ok := handoffOf(na)
	if !ok {
		return notFoundPage()
	}
	b, err := json.Marshal(na.SDKHandoff)
	if err != nil {
		return err
	}
	pv := providerView{Lang: v.Lang, Title: v.Title, CSSURL: v.CSSURL, JSURL: s.basePath() + "/checkout/v1/provider.js", Nonce: v.Nonce, TestMode: v.TestMode,
		Merchant: v.Merchant, MerchantOr: v.MerchantOr, Amount: v.Amount, AmountLabel: v.AmountLabel, Provider: hp.name, Handoff: string(b), BackURL: backURL, DoneURL: doneURL}
	var buf strings.Builder
	if err := pageTmpl.ExecuteTemplate(&buf, "provider", pv); err != nil {
		return err
	}
	h := w.Header()
	s.setPageHeaders(h, v.Nonce, "")
	// 'unsafe-inline' is for styles only: the SDKs style their own elements.
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+v.Nonce+"' "+hp.sources+"; style-src 'self' 'unsafe-inline' "+hp.sources+
		"; img-src https: data:; font-src https: data:; connect-src "+hp.sources+"; frame-src "+hp.sources+"; form-action "+hp.sources+
		"; frame-ancestors 'none'; base-uri 'none'")
	// Bank and 3-D Secure windows report back to the page that opened them.
	h.Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=*")
	_, err = w.Write([]byte(buf.String()))
	return err
}

// handleSessionProvider is GET /checkout/{cs_id}/provider/open.
func (s *Service) handleSessionProvider(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("cs_id")
	if !ids.Valid(id, ids.CheckoutSession) {
		return notFoundPage()
	}
	page := s.sessionPage(id)
	acc, err := s.providerAccess(r, page, func(secret string) error {
		_, err := s.pageSession(r, id, secret)
		return err
	})
	if err != nil {
		return err
	}
	sc, err := s.pageSession(r, id, acc.secret)
	if err != nil {
		return err
	}
	st, err := s.loadState(r.Context(), sc, id)
	if err != nil {
		return err
	}
	t, err := s.tenants.Get(r.Context(), sc.TenantID)
	if err != nil {
		return err
	}
	back := page.url(acc.secret, acc.cookie)
	if st.payment == nil {
		redirectPage(w, r, back)
		return nil
	}
	v := s.newView(t, st.cs.UI.Locale, sc.Environment)
	v.Amount = formatAmount(st.cs.Amount, st.cs.Currency)
	return s.paymentProvider(w, r, v, st.payment, back)
}

// handlePaymentProvider is GET /checkout/pay/{payment_id}/provider/open.
func (s *Service) handlePaymentProvider(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("payment_id")
	if !ids.Valid(id, ids.Payment) {
		return notFoundPage()
	}
	page := s.paymentPage(id)
	acc, err := s.providerAccess(r, page, func(token string) error { return s.checkToken(id, token) })
	if err != nil {
		return err
	}
	sc, err := s.engine.ScopeOf(r.Context(), id)
	if err != nil {
		return err
	}
	p, err := s.engine.Get(r.Context(), sc, id, payments.Expand{})
	if err != nil {
		return err
	}
	t, err := s.tenants.Get(r.Context(), sc.TenantID)
	if err != nil {
		return err
	}
	v := s.newView(t, "", sc.Environment)
	v.Amount = formatAmount(p.Amount, p.Currency)
	return s.paymentProvider(w, r, v, p, page.url(acc.secret, acc.cookie))
}

// paymentProvider runs the provider's SDK while the payment waits for it, and otherwise goes back
// to the hosted page, which shows what happened.
func (s *Service) paymentProvider(w http.ResponseWriter, r *http.Request, v *pageView, p *payments.Object, back string) error {
	if _, ok := handoffOf(p.NextAction); !ok || p.Status != "requires_customer_action" || p.CurrentAttemptID == "" {
		redirectPage(w, r, back)
		return nil
	}
	// The SDK's end goes to the signed return link: the customer here holds the page secret already.
	done := s.basePath() + strings.TrimPrefix(s.engine.ReturnLink(p.CurrentAttemptID), s.engine.BaseURL)
	return s.renderProvider(w, v, p.NextAction, back, done)
}

// providerAccess authorises a provider page with the cookie or, when the browser keeps none, the
// secret in the URL (provider.js takes it out of the address before it loads the SDK).
func (s *Service) providerAccess(r *http.Request, p hostedPage, verify func(string) error) (pageAccess, error) {
	if secret := r.URL.Query().Get(p.param); secret != "" {
		if err := verify(secret); err != nil {
			countWrongSecret(secret, err)
			return pageAccess{}, err
		}
		return pageAccess{secret: secret, cookie: s.hasPageCookie(r, p, secret)}, nil
	}
	secret, err := s.pageCookie(r, p, verify)
	if err != nil {
		return pageAccess{}, err
	}
	if secret == "" {
		return pageAccess{}, lostPage(p, p.path)
	}
	return pageAccess{secret: secret, cookie: true}, nil
}
