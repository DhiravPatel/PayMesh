package checkout

import (
	"context"
	"net/http"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// The customer's subscription page (a subscription's manage_url):
//
//	GET  /checkout/subscription/{sub_id}[?token=]  status, payments, approve, pay, cancel
//	POST /checkout/subscription/{sub_id}/cancel    cancel, now or at the end of the period
//	POST /checkout/subscription/{sub_id}/keep      take the cancellation back
//
// The token works as on the payment page (access.go).

// How the customer's cancellation works.
const (
	CancelNow   = "now"
	CancelLater = "later" // at the end of the period
)

// Subscription is what the customer sees of their subscription.
type Subscription struct {
	Scope               db.Scope
	Plan                string
	Status, PauseReason string
	Amount              int64
	Currency, Frequency string
	NextPayment, EndsAt *time.Time
	ApproveURL          string
	Discount            string // the coupon's name, while it reduces payments
	Cancel              string // CancelNow, CancelLater or "": they cannot cancel
	CanKeep             bool   // they can take their cancellation back
	Charges             []SubscriptionCharge
}

// SubscriptionCharge is one billed period.
type SubscriptionCharge struct {
	Date      time.Time
	Amount    int64
	Status    string
	Uncertain bool // the provider has not reported the result
	RetryAt   *time.Time
	PayURL    string
	// ReceiptURL is set for a paid charge.
	ReceiptURL string
}

// Subscriptions is implemented by the subscriptions package.
type Subscriptions interface {
	Subscription(ctx context.Context, id string) (*Subscription, error)
	CustomerCancel(ctx context.Context, id, how string) error
	CustomerKeep(ctx context.Context, id string) error
}

type subscriptionView struct {
	*Subscription
	EndsOn  string
	Charges []chargeView
}

type chargeView struct{ Date, Amount, Status, PayURL, ReceiptURL string }

func (s *Service) subscriptionPage(id string) hostedPage {
	return hostedPage{id: id, path: s.basePath() + "/checkout/subscription/" + id, param: "token"}
}

func (s *Service) handleSubscriptionPage(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("sub_id")
	if s.Subscriptions == nil || !ids.Valid(id, ids.Subscription) {
		return notFoundPage()
	}
	page := s.subscriptionPage(id)
	acc, done, err := s.openPage(w, r, page, func(token string) error { return s.checkToken(id, token) })
	if err != nil || done {
		return err
	}
	x, err := s.Subscriptions.Subscription(r.Context(), id)
	if err != nil {
		return err
	}
	t, err := s.tenants.Get(r.Context(), x.Scope.TenantID)
	if err != nil {
		return err
	}
	v := s.newView(t, "", x.Scope.Environment)
	v.State, v.Title, v.Heading, v.Amount, v.AmountLabel = "subscription", "Your subscription", "Your subscription", formatAmount(x.Amount, x.Currency), x.Plan
	v.FormAction, v.ClientSecret = page.path, s.engine.PageToken(id)
	if l := frequencyLabels[x.Frequency]; l != "" {
		v.Terms = append(v.Terms, termView{"How often", l})
	}
	if x.Discount != "" {
		v.Terms = append(v.Terms, termView{"Discount", x.Discount})
	}
	// page.js keeps the token for the case that the cookie gets lost.
	v.Root = rootData{Kind: "payment", PaymentID: id, ClientSecret: v.ClientSecret, ReloadURL: page.url(v.ClientSecret, acc.cookie)}
	sv := &subscriptionView{Subscription: x}
	switch x.Status {
	case "incomplete":
		v.Message = "Your subscription starts when you approve the payments."
	case "active":
		v.Message = "Your subscription is active."
	case "past_due":
		v.Message = "Your last payment did not go through."
	case "unpaid":
		v.Message = "Your payment did not go through, so your subscription is on hold."
	case "paused":
		v.Message = "Your subscription is paused. No payment is taken while it is paused."
		if x.PauseReason == "mandate" {
			v.Message = "The payments were paused in your UPI app or by your bank. Resume them there to continue."
		}
	default:
		v.Message = "This subscription has ended. No more payments are taken."
	}
	if x.EndsAt != nil {
		sv.EndsOn = formatDate(*x.EndsAt, t)
		v.Message += " It ends on " + sv.EndsOn + ", and no new payment is taken."
	} else if x.NextPayment != nil {
		v.Terms = append(v.Terms, termView{"Next payment", formatDate(*x.NextPayment, t)})
	}
	for _, c := range x.Charges {
		cv := chargeView{Date: formatDate(c.Date, t), Amount: formatAmount(c.Amount, x.Currency), Status: "Not paid", PayURL: c.PayURL}
		switch {
		case c.Status == "paid" && c.Amount == 0:
			cv.Status = "Paid by a credit or discount"
		case c.Status == "paid":
			cv.Status, cv.ReceiptURL = "Paid", c.ReceiptURL
		case c.Status == "void":
			cv.Status = "Not charged"
		case c.Uncertain:
			cv.Status = "Waiting for your bank. Please do not pay again."
		case c.Status == "processing":
			cv.Status = "In progress"
		case c.RetryAt != nil:
			cv.Status = "Did not go through. Next try: " + formatDate(*c.RetryAt, t)
		}
		sv.Charges = append(sv.Charges, cv)
	}
	v.Subscription = sv
	s.setPageCookie(w, page, v.ClientSecret, confirmingPageCookie)
	s.renderPage(w, v)
	return nil
}

// handleSubscriptionChange is POST .../cancel and .../keep. The token in the form proves that our
// page sent it.
func (s *Service) handleSubscriptionChange(w http.ResponseWriter, r *http.Request) error {
	id, token, action := r.PathValue("sub_id"), r.PostFormValue("token"), r.PathValue("action")
	if s.Subscriptions == nil || !ids.Valid(id, ids.Subscription) || (action != "cancel" && action != "keep") {
		return notFoundPage()
	}
	if err := s.checkToken(id, token); err != nil {
		countWrongSecret(token, err)
		return err
	}
	var err error
	if action == "keep" {
		err = s.Subscriptions.CustomerKeep(r.Context(), id)
	} else {
		err = s.Subscriptions.CustomerCancel(r.Context(), id, r.PostFormValue("how"))
	}
	if ae, ok := apierr.As(err); ok && ae.Status() < http.StatusInternalServerError && !isNotFound(err) {
		return &pageError{status: http.StatusConflict, heading: "This cannot be changed here", message: "Nothing was changed. Please contact the merchant."}
	}
	if err != nil {
		return err
	}
	page := s.subscriptionPage(id)
	redirectPage(w, r, page.url(token, s.hasPageCookie(r, page, token)))
	return nil
}
