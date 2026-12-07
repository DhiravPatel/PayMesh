package checkout

import (
	"crypto/subtle"
	"net/http"
	"net/url"
	"time"

	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/payments"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// Secrets of the hosted pages and the address bar (ASVS V8.3.1, V13.1.3).
//
// The links merchants hand out carry a capability (client_secret for a session, token for a
// payment). It must not stay in the address bar or the browser history, so the page moves it to
// a cookie and redirects to the same URL without it. A browser that refuses cookies must still
// be able to pay, and the server cannot tell in advance, so it asks once:
//
//  1. ?client_secret=…                  no cookie yet: set it, 303 to the same URL + cookie_check=1
//  2. ?client_secret=…&cookie_check=1   cookie came back: 303 to the clean URL
//     .                                 no cookie: render here, as before; never redirect again
//  3. (clean URL)                       reads the cookie
//
// Step 1 is skipped when the cookie is already there (a link opened again). PayMesh's own
// redirects (payment link, provider return, method form) set the cookie themselves and start at
// step 2 or 3. No step depends on state in one server process.
//
// The cookie only opens the page. The method form carries the client secret in its body and the
// status polls in a header, so a cookie alone, which a browser attaches on its own, never starts
// a payment (CSRF), and both work without cookies.

// cookieCheckParam marks the redirect that tests whether the browser keeps the page cookie.
const cookieCheckParam = "cookie_check"

const (
	// minPageCookie keeps the cookie long enough to load the page and reload a result, also for
	// an object that has already expired: its secret then only shows the outcome.
	minPageCookie = 15 * time.Minute
	// confirmingPageCookie applies while a provider or a reviewer decides about a payment, which
	// can end well after expires_at; the customer must still be able to see the outcome.
	confirmingPageCookie = 24 * time.Hour
	// maxPageCookie bounds payments with a very long expiry (settings.expiry_seconds).
	maxPageCookie = 7 * 24 * time.Hour
	// maxPageCookies bounds how many same-named cookies are tried (a sibling host of the same
	// site can plant extra ones).
	maxPageCookies = 4
)

// hostedPage is one hosted page: a checkout session or a payment.
type hostedPage struct {
	id    string // validated object id
	path  string // public path, with the base path prefix
	param string // query parameter of the secret
}

func (s *Service) sessionPage(id string) hostedPage {
	return hostedPage{id: id, path: s.basePath() + "/checkout/" + id, param: "client_secret"}
}

func (s *Service) paymentPage(id string) hostedPage {
	return hostedPage{id: id, path: s.basePath() + "/checkout/pay/" + id, param: "token"}
}

// url is where the browser comes back to this page: the clean URL when it returned the cookie,
// otherwise the URL with the secret (rendered in place if cookies are still refused).
func (p hostedPage) url(secret string, hasCookie bool) string {
	if hasCookie {
		return p.path
	}
	return p.path + "?" + url.Values{p.param: {secret}, cookieCheckParam: {"1"}}.Encode()
}

// cookieName is per object, so several payments open in several tabs do not replace each
// other's cookie.
func (s *Service) cookieName(p hostedPage) string {
	if s.https {
		return "__Secure-pm_" + p.id
	}
	return "pm_" + p.id
}

// setPageCookie stores the page's secret. The path limits it to this page, so a browser sends
// one such cookie per request however many payments it has open. SameSite=Lax: the customer
// arrives from the merchant's or the bank's site.
func (s *Service) setPageCookie(w http.ResponseWriter, p hostedPage, secret string, maxAge time.Duration) {
	maxAge = min(max(maxAge, minPageCookie), maxPageCookie)
	//nolint:gosec // G124: Secure follows the public URL; plain http is development only
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(p), Value: secret, Path: p.path, MaxAge: int(maxAge / time.Second),
		HttpOnly: true, Secure: s.https, SameSite: http.SameSiteLaxMode})
}

// authFailures is the API's counter of failed authentications. The hosted pages check their own
// secrets, so they count wrong ones themselves; a request without any secret is no attempt.
var authFailures = metrics.Default.NewCounterVec(metrics.AuthFailuresTotal, "Failed authentications, by credential or flow and reason.", "kind", "reason")

func countWrongSecret(secret string, err error) {
	if secret != "" && isNotFound(err) {
		authFailures.With("client_secret", "invalid_secret").Inc()
	}
}

// pageCookie returns the first cookie value of the page that verify accepts ("" when none does;
// cookies that are all wrong count as one failed authentication).
// Only failures other than a wrong secret are returned as errors.
func (s *Service) pageCookie(r *http.Request, p hostedPage, verify func(string) error) (string, error) {
	var wrong string
	var err error
	for i, c := range r.CookiesNamed(s.cookieName(p)) {
		if i == maxPageCookies {
			break
		}
		err = verify(c.Value)
		if err == nil {
			return c.Value, nil
		}
		if !isNotFound(err) {
			return "", err
		}
		if c.Value != "" {
			wrong = c.Value
		}
	}
	countWrongSecret(wrong, err)
	return "", nil
}

// hasPageCookie reports whether the browser returned the page cookie holding secret, which the
// caller has verified.
func (s *Service) hasPageCookie(r *http.Request, p hostedPage, secret string) bool {
	for _, c := range r.CookiesNamed(s.cookieName(p)) {
		if subtle.ConstantTimeCompare([]byte(c.Value), []byte(secret)) == 1 {
			return true
		}
	}
	return false
}

// pageAccess is how a request proved it may open a hosted page.
type pageAccess struct {
	secret string
	cookie bool // the browser returned the page cookie
}

// openPage authorises GET on a hosted page. verify returns a not-found error for a wrong secret.
// done means the response (a redirect that takes the secret out of the URL) has been written.
func (s *Service) openPage(w http.ResponseWriter, r *http.Request, p hostedPage, verify func(string) error) (acc pageAccess, done bool, err error) {
	q := r.URL.Query()
	secret, checked := q.Get(p.param), q.Has(cookieCheckParam)
	q.Del(p.param)
	q.Del(cookieCheckParam)
	clean := withQuery(p.path, q)
	if secret == "" {
		secret, err = s.pageCookie(r, p, verify)
		if err != nil {
			return acc, false, err
		}
		if secret == "" {
			return acc, false, lostPage(p, clean)
		}
		return pageAccess{secret: secret, cookie: true}, false, nil
	}
	if err := verify(secret); err != nil {
		countWrongSecret(secret, err)
		return acc, false, err
	}
	switch {
	case s.hasPageCookie(r, p, secret):
		redirectPage(w, r, clean)
		return acc, true, nil
	case checked:
		return pageAccess{secret: secret}, false, nil
	}
	s.setPageCookie(w, p, secret, 0) // the page itself sets the real lifetime
	q.Set(p.param, secret)
	q.Set(cookieCheckParam, "1")
	redirectPage(w, r, withQuery(p.path, q))
	return acc, true, nil
}

func withQuery(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

// redirectPage sends the browser to a hosted page. The response may carry a secret (Set-Cookie,
// Location): no cache may keep it and no Referer may repeat the URL it came from.
func redirectPage(w http.ResponseWriter, r *http.Request, to string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, to, http.StatusSeeOther) //nolint:gosec // G710: our own page or a validated merchant return_url, chosen by the caller
}

// lostPage answers a clean URL without a usable cookie: the address was copied to another
// browser, or the cookie expired or was deleted. The text does not depend on whether the object
// exists. page.js reopens the page when this tab still remembers the secret.
func lostPage(p hostedPage, clean string) *pageError {
	pe := &pageError{status: http.StatusNotFound, heading: "Open your payment link again",
		message: "For your security, this page opens only in the browser where you started the payment. Go back to that browser, " +
			"or open the payment link or the merchant's checkout again. If you already paid, do not pay again: the merchant can confirm your payment."}
	pe.root = rootData{Kind: "lost", ReloadURL: clean}
	if p.param == "token" {
		pe.root.PaymentID = p.id
	} else {
		pe.root.SessionID = p.id
	}
	return pe
}

// sessionCookieAge is the cookie lifetime for a session page: until the session expires or,
// when later, until its current payment does.
func sessionCookieAge(cs *session, p *payments.Object, now time.Time) time.Duration {
	age := cs.ExpiresAt.Sub(now)
	if cs.Status != StatusOpen {
		age = 0
	}
	if p != nil {
		age = max(age, paymentCookieAge(p, now))
	}
	return age
}

func paymentCookieAge(p *payments.Object, now time.Time) time.Duration {
	switch sm.PaymentStatus(p.Status) {
	case sm.PaymentCreated, sm.PaymentRequiresCustomerAction:
		return p.ExpiresAt.Sub(now)
	case sm.PaymentProcessing, sm.PaymentRequiresReview:
		return max(p.ExpiresAt.Sub(now), confirmingPageCookie)
	}
	return 0
}
