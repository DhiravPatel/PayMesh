package checkout

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/tenant"
)

// Mandate approval page (a mandate's checkout_url). It shows what the customer agrees to and
// leads to the provider, where they approve it:
//
//	GET  /checkout/mandate/{mandate_id}[?token=]      terms, next step and result
//	POST /checkout/mandate/{mandate_id}/start         new set-up, when the provider's page has ended
//	GET  /checkout/mandate/{mandate_id}/status        status JSON polled by page.js
//	GET  /checkout/mandate/{mandate_id}/provider/open provider's browser SDK (provider.go)
//	GET  /checkout/mandate/{mandate_id}/done          return from the provider → 303
//	POST /checkout/mandate/{mandate_id}/done          the same (Cashfree posts); the body is not read
//
// The token works as on the payment page (access.go). The page never debits anything.

func (s *Service) mandatePage(id string) hostedPage {
	return hostedPage{id: id, path: s.basePath() + "/checkout/mandate/" + id, param: "token"}
}

type termView struct{ Label, Value string }

var frequencyLabels = map[string]string{
	"daily": "Every day", "weekly": "Every week", "monthly": "Every month", "quarterly": "Every 3 months",
	"half_yearly": "Every 6 months", "yearly": "Every year", "as_presented": "When payment is due",
}

// mandateView starts a view with the terms of a mandate.
func (s *Service) mandateView(t *tenant.Tenant, m *payments.Mandate) *pageView {
	v := s.newView(t, "", m.Environment)
	v.Mandate, v.Title = true, "Approve recurring payments"
	v.Amount = formatAmount(m.MaxAmount, m.Currency)
	v.AmountLabel = "Up to"
	if m.AmountRule == "fixed" {
		v.AmountLabel = "Each payment"
	}
	if l := frequencyLabels[m.Frequency]; l != "" {
		v.Terms = append(v.Terms, termView{"How often", l})
	}
	if m.StartAt != nil {
		v.Terms = append(v.Terms, termView{"From", formatDate(*m.StartAt, t)})
	}
	if m.EndAt != nil {
		v.Terms = append(v.Terms, termView{"Until", formatDate(*m.EndAt, t)})
	}
	return v
}

// handleMandatePage is GET /checkout/mandate/{mandate_id}.
func (s *Service) handleMandatePage(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("mandate_id")
	if !ids.Valid(id, ids.Mandate) {
		return notFoundPage()
	}
	page := s.mandatePage(id)
	acc, done, err := s.openPage(w, r, page, func(token string) error { return s.checkToken(id, token) })
	if err != nil || done {
		return err
	}
	acc.secret = s.engine.PageToken(id)
	m, t, err := s.loadMandatePage(r, id)
	if err != nil {
		return err
	}
	v := s.mandateView(t, m)
	v.ReloadURL = page.url(acc.secret, acc.cookie)
	v.Root = rootData{Kind: "payment", PaymentID: m.ID, PaymentStatus: string(m.Status), ReloadURL: v.ReloadURL, ClientSecret: acc.secret,
		PollURL: page.path + "/status"}
	age := time.Duration(0)
	result := func(state, heading, message string) {
		v.State, v.Heading, v.Message, v.Root.Done = state, heading, message, true
		v.ReturnURL = s.engine.MandateReturnURL(r.Context(), m)
	}
	switch m.Status {
	case sdk.MandateRequiresCustomerAction:
		age = confirmingPageCookie
		if m.RevokeRequestedAt != nil {
			result("closed", "This approval is no longer valid", "No payments will be taken. Please return to "+v.MerchantOr+" to start again.")
			break
		}
		if m.NextAction != nil {
			s.actionView(v, t, &payments.Object{NextAction: m.NextAction}, m.Environment, page.providerPath(acc))
			v.Root.ActionRef = mandateActionRef(m)
			break
		}
		if s.engine.CanRenew(m) {
			v.State, v.FormAction, v.ClientSecret, v.Heading = "start", page.path+"/start", acc.secret, "Approve recurring payments"
			if m.FailureCode != "" {
				v.Message = "The last try did not work. You can try again."
			}
			v.ReturnURL = s.engine.MandateReturnURL(r.Context(), m)
			break
		}
		v.State, v.Root.Poll, v.Heading = "waiting", "fast", "Preparing your approval"
	case sdk.MandateCreated:
		age = confirmingPageCookie
		v.State, v.Root.Poll, v.Heading = "waiting", "fast", "Preparing your approval"
	case sdk.MandatePendingConfirmation:
		age = confirmingPageCookie
		v.State, v.Root.Poll, v.Heading = "waiting", "slow", "Your bank is confirming"
		v.Message = "You approved the recurring payments. Your bank may need some time to confirm them. You can close this page."
		v.ReturnURL = s.engine.MandateReturnURL(r.Context(), m)
	case sdk.MandateActive:
		result("success", "Recurring payments approved", "You can cancel them at any time with "+v.MerchantOr+", in your UPI app or with your bank.")
		v.AutoReturn = v.ReturnURL != ""
	case sdk.MandatePaused:
		result("closed", "Recurring payments are paused", "No payment is taken while they are paused.")
	case sdk.MandateRevoked:
		result("closed", "Recurring payments were cancelled", "No more payments will be taken.")
	case sdk.MandateExpired:
		result("closed", "This approval is no longer valid", "No more payments will be taken. Please return to "+v.MerchantOr+" to start again.")
	default:
		result("failure", "Recurring payments were not approved", "Nothing was set up. Please return to "+v.MerchantOr+" to try again.")
	}
	s.setPageCookie(w, page, acc.secret, age)
	s.renderPage(w, v)
	return nil
}

// mandateActionRef names the customer's next step for page.js, which continues to the provider by
// itself once for each: a new set-up is a new step.
func mandateActionRef(m *payments.Mandate) string {
	if m.ProviderReference == m.ID {
		return m.NextAction.Type
	}
	return m.NextAction.Type + ":" + m.ProviderReference
}

// handleMandateStart is POST /checkout/mandate/{mandate_id}/start. The token in the form proves that
// our page sent it.
func (s *Service) handleMandateStart(w http.ResponseWriter, r *http.Request) error {
	id, token := r.PathValue("mandate_id"), r.PostFormValue("token")
	if !ids.Valid(id, ids.Mandate) {
		return notFoundPage()
	}
	if err := s.checkToken(id, token); err != nil {
		countWrongSecret(token, err)
		return err
	}
	if err := s.engine.RenewMandate(r.Context(), id); err != nil {
		if ae, ok := apierr.As(err); !ok || ae.Status() >= http.StatusInternalServerError {
			return err
		}
		s.log.Warn("mandate approval not started", "mandate_id", id, "error", err)
		return &pageError{status: http.StatusConflict, heading: "You cannot approve this right now",
			message: "Nothing was set up. Please contact the merchant for a new link."}
	}
	page := s.mandatePage(id)
	redirectPage(w, r, page.url(token, s.hasPageCookie(r, page, token)))
	return nil
}

func (s *Service) loadMandatePage(r *http.Request, id string) (*payments.Mandate, *tenant.Tenant, error) {
	sc, err := s.engine.MandateScope(r.Context(), id)
	if err != nil {
		return nil, nil, err
	}
	m, err := s.engine.LoadMandate(r.Context(), sc, id)
	if err != nil {
		return nil, nil, err
	}
	t, err := s.tenants.Get(r.Context(), sc.TenantID)
	return m, t, err
}

// handleMandateProvider is GET /checkout/mandate/{mandate_id}/provider/open.
func (s *Service) handleMandateProvider(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("mandate_id")
	if !ids.Valid(id, ids.Mandate) {
		return notFoundPage()
	}
	page := s.mandatePage(id)
	acc, err := s.providerAccess(r, page, func(token string) error { return s.checkToken(id, token) })
	if err != nil {
		return err
	}
	m, t, err := s.loadMandatePage(r, id)
	if err != nil {
		return err
	}
	back := page.url(acc.secret, acc.cookie)
	if _, ok := handoffOf(m.NextAction); !ok || m.Status != sdk.MandateRequiresCustomerAction {
		redirectPage(w, r, back)
		return nil
	}
	// The SDK's end goes to the signed return link, as for payments: a browser that keeps no page
	// cookie still gets back to the page with its secret.
	done := s.basePath() + strings.TrimPrefix(s.engine.MandateReturnLink(m.ID, m.ApproveBy), s.engine.BaseURL)
	return s.renderProvider(w, s.mandateView(t, m), m.NextAction, back, done)
}

// mandateStatus has the fields of a payment status that page.js compares.
type mandateStatus struct {
	ID         string            `json:"id"`
	Object     string            `json:"object"`
	Status     sdk.MandateState  `json:"status"`
	NextAction map[string]string `json:"next_action,omitempty"`
}

// handleMandateStatus is GET /checkout/mandate/{mandate_id}/status.
func (s *Service) handleMandateStatus(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("mandate_id")
	if !ids.Valid(id, ids.Mandate) {
		return apierr.Missing("mandate", id)
	}
	token := r.Header.Get("PayMesh-Client-Secret")
	if token == "" {
		token, _ = s.pageCookie(r, s.mandatePage(id), func(t string) error { return s.checkToken(id, t) })
	}
	if err := s.checkToken(id, token); err != nil {
		countWrongSecret(token, err)
		return apierr.Missing("mandate", id)
	}
	m, _, err := s.loadMandatePage(r, id)
	if err != nil {
		if isNotFound(err) {
			return apierr.Missing("mandate", id)
		}
		return err
	}
	out := mandateStatus{ID: m.ID, Object: "mandate_public", Status: m.Status}
	if m.Status == sdk.MandateRequiresCustomerAction && m.NextAction != nil {
		out.NextAction = map[string]string{"type": mandateActionRef(m)}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	httpx.OK(w, out)
	return nil
}

// handleMandateReturn is GET and POST /checkout/mandate/{mandate_id}/done: the engine asks the
// provider and says where the browser goes. As in handleReturn, only the signed return link
// opens the page without its cookie.
func (s *Service) handleMandateReturn(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("mandate_id")
	if !ids.Valid(id, ids.Mandate) {
		return notFoundPage()
	}
	to, err := s.engine.MandateReturn(r.Context(), id, r.URL.Query().Get(payments.ReturnParam))
	if err != nil {
		return err
	}
	// For our own page the cookie goes ahead, as in handleReturn.
	if query, ok := strings.CutPrefix(to, s.engine.BaseURL+"/checkout/mandate/"+id+"?"); ok {
		q, _ := url.ParseQuery(query)
		if token := q.Get("token"); s.checkToken(id, token) == nil {
			s.setPageCookie(w, s.mandatePage(id), token, 0)
		}
	}
	redirectPage(w, r, to)
	return nil
}
