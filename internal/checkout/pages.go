package checkout

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	sm "github.com/paymesh/paymesh/internal/statemachine"
	"github.com/paymesh/paymesh/internal/tenant"
)

// Hosted pages (13 §13.4, 14.4). Pages are server-rendered with html/template and work without
// JavaScript; assets/page.js only adds status polling, the automatic continue/return and the
// "try another method" link. The CSP allows no inline script or style except the nonce'd theme
// colour, and no third-party origin.

//go:embed templates/*.html
var templateFS embed.FS

//go:embed assets/*
var assetFS embed.FS

var pageTmpl = template.Must(template.New("").ParseFS(templateFS, "templates/*.html"))

// asset is an embedded static file with its content hash (cache busting).
type asset struct {
	body  []byte
	ctype string
	etag  string
	ver   string
}

var assets = func() map[string]*asset {
	out := map[string]*asset{}
	ents, err := assetFS.ReadDir("assets")
	if err != nil {
		panic(err)
	}
	for _, e := range ents {
		b, err := assetFS.ReadFile("assets/" + e.Name())
		if err != nil {
			panic(err)
		}
		sum := sha256.Sum256(b)
		ver := hex.EncodeToString(sum[:])[:16]
		ct := "application/octet-stream"
		switch path.Ext(e.Name()) {
		case ".css":
			ct = "text/css; charset=utf-8"
		case ".js":
			ct = "text/javascript; charset=utf-8"
		}
		out[e.Name()] = &asset{body: b, ctype: ct, etag: `"` + ver + `"`, ver: ver}
	}
	return out
}()

// assetHandler serves the embedded CSS/JS. Versioned URLs (?v=hash) are immutable.
func assetHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := assets[r.PathValue("file")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", a.ctype)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("ETag", a.etag)
		if r.URL.Query().Get("v") == a.ver {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		if r.Header.Get("If-None-Match") == a.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(a.body)
	})
}

// ---------------- view model (field names match templates/page.html) ----------------

type pageView struct {
	Lang, Title, CSSURL, JSURL, Nonce string
	PrimaryColor                      string
	TestMode                          bool
	Merchant, MerchantOr              string
	Amount, OrderID, Description      string
	AmountLabel                       string // "Amount" when empty
	Mandate                           bool   // approving recurring payments (mandate.go)
	Terms                             []termView
	Subscription                      *subscriptionView // subscription.go
	Invoice                           *invoiceView      // invoice.go
	Wide                              bool              // a page with a table
	Root                              rootData
	Alert                             string
	State                             string // methods | action | start | subscription | receipt | waiting | link | error | success | failure | closed
	Heading, Message                  string
	Methods                           []methodView
	FormAction, ClientSecret          string
	ReturnURL                         string
	ReceiptURL                        string
	AutoReturn                        bool
	AgainSessionID, AgainURL          string
	Action                            *actionView
	ReloadURL                         string
	Partial                           *partialView // a payment link paid in parts
	Choice                            *choiceView  // a payment link whose customer chooses the amount
	Portal                            *portalView  // the customer portal (portal.go)
	Page                              *formView    // a payment page (pageform.go)

	status     int
	tenant     *tenant.Tenant
	cookieAge  time.Duration // how long the page cookie is needed
	formOrigin string        // extra CSP form-action source (provider POST redirect)
}

// rootData drives page.js (data-* attributes on #pm-root).
type rootData struct {
	Kind          string // session | payment | link | error | lost
	Poll          string // fast | slow | ""
	PollURL       string
	ClientSecret  string // sent as PayMesh-Client-Secret by the status polls (page token on a payment page)
	SessionID     string
	SessionStatus string
	PaymentID     string
	PaymentStatus string
	ActionRef     string
	ReloadURL     string
	Done          bool // nothing left to do here: page.js forgets the secret
}

type methodView struct {
	Type, Label string
	Checked     bool
	HasOptions  bool
	UPIFlows    []choice
	ShowVPA     bool
	VPA         string
	VPAInvalid  bool
	Banks       []bankChoice
	BankInvalid bool
	Providers   []choice
	EMIKinds    []choice
}

type choice struct {
	Name, ID, Value, Label string
	Checked                bool
}

type bankChoice struct {
	Code, Name          string
	Available, Selected bool
}

type actionView struct {
	Type, Heading string
	IntentURL     template.URL // validated upi: URL
	AppLinks      []appLink
	Simulator     string // test mode only: path of the sandbox simulator page on this server
	QR            *qrView
	Payload       string
	VPAMasked     string
	Host          string
	URL           string
	FormPost      bool
	Fields        []formField
	Bank          *sdk.BankTransferAction
	ExpiresText   string
}

type appLink struct {
	Name string
	URL  template.URL
}

type formField struct{ Name, Value string }

type qrView struct {
	Size           int
	Path           string
	Label, Caption string
}

// pageError is an error page with a status (e.g. 410 for a closed payment link).
type pageError struct {
	status           int
	heading, message string
	root             rootData // page.js data (optional)
}

func (e *pageError) Error() string { return e.heading }

func notFoundPage() *pageError {
	return &pageError{status: http.StatusNotFound, heading: "This payment page is not available",
		message: "The link may be incomplete or no longer valid. Please return to the merchant and start again."}
}

// ---------------- rendering ----------------

type pageFunc func(w http.ResponseWriter, r *http.Request) error

// pageHandler runs a page handler and renders errors as HTML pages. Lookup and authentication
// failures all render the same 404 page so that ids and secrets cannot be probed.
func (s *Service) pageHandler(fn pageFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := fn(w, r)
		if err == nil {
			return
		}
		var pe *pageError
		switch {
		case errors.As(err, &pe):
		case isNotFound(err):
			pe = notFoundPage()
		default:
			s.log.Error("hosted page failed", "page", r.Pattern, "error", err)
			pe = &pageError{status: http.StatusInternalServerError, heading: "Something went wrong",
				message: "We could not load this page. Please wait a moment and reload it. If you already paid, do not pay again."}
		}
		v := s.newView(nil, "", "live")
		v.State, v.Heading, v.Message, v.status = "error", pe.heading, pe.message, pe.status
		if v.Root = pe.root; v.Root.Kind == "" {
			v.Root.Kind = "error"
		}
		s.renderPage(w, v)
	})
}

func isNotFound(err error) bool {
	if errors.Is(err, db.ErrNotFound) || errors.Is(err, payments.ErrNotFound) {
		return true
	}
	if ae, ok := apierr.As(err); ok {
		return ae.Code == "resource_missing" || ae.Status() == http.StatusUnauthorized || ae.Status() == http.StatusNotFound
	}
	return false
}

func newNonce() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// basePath is the path prefix of BaseURL ("" when served at the root), used for same-origin
// links so the pages also work behind a path-prefixing proxy.
func (s *Service) basePath() string {
	u, err := url.Parse(s.baseURL)
	if err != nil {
		return ""
	}
	return strings.TrimRight(u.Path, "/")
}

// newView starts a view with the tenant branding.
func (s *Service) newView(t *tenant.Tenant, locale, env string) *pageView {
	bp := s.basePath()
	v := &pageView{Lang: "en", Nonce: newNonce(), tenant: t, TestMode: env == "test", MerchantOr: "the merchant", status: http.StatusOK,
		CSSURL: bp + "/checkout/assets/page.css?v=" + assets["page.css"].ver,
		JSURL:  bp + "/checkout/assets/page.js?v=" + assets["page.js"].ver}
	if strings.HasPrefix(strings.ToLower(locale), "en") {
		v.Lang = locale
	}
	if t != nil && t.Name != "" {
		v.Merchant, v.MerchantOr = t.Name, t.Name
	}
	v.Title = "Payment"
	if v.Merchant != "" {
		v.Title = "Pay " + v.Merchant
	}
	return v
}

// setPageHeaders applies the hosted-page security headers (14.4).
func (s *Service) setPageHeaders(h http.Header, nonce, formOrigin string) {
	formAction := "'self'"
	if formOrigin != "" {
		formAction += " " + formOrigin
	}
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'self' 'nonce-"+nonce+"'; "+
		"img-src 'self'; connect-src 'self'; form-action "+formAction+"; frame-ancestors 'none'; base-uri 'none'")
	h.Set("Content-Type", "text/html; charset=utf-8")
	// The page depends on its cookie and embeds its secret: no cache may keep it, and one that
	// ignores no-store must not serve it to a browser with another cookie.
	h.Set("Cache-Control", "no-store")
	h.Add("Vary", "Cookie")
	// Only the origin, never the path: PhonePe refuses live payments from pages that hide where
	// the customer comes from.
	h.Set("Referrer-Policy", "strict-origin")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
	// The server-wide header (internal/api securityHeaders) already covers pages served behind
	// the API server; set the same value only when it is missing, never a weaker one.
	if s.https && h.Get("Strict-Transport-Security") == "" {
		h.Set("Strict-Transport-Security", hsts)
	}
}

// hsts matches the API server's Strict-Transport-Security value (internal/api middleware.go).
const hsts = "max-age=63072000; includeSubDomains"

// renderPage executes the template into a buffer first, so a template error never sends a
// half-written page.
func (s *Service) renderPage(w http.ResponseWriter, v *pageView) {
	var buf bytes.Buffer
	if err := pageTmpl.ExecuteTemplate(&buf, "page", v); err != nil {
		s.log.Error("hosted page template failed", "error", err)
		s.setPageHeaders(w.Header(), v.Nonce, "")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("<!DOCTYPE html><title>Error</title><p>Something went wrong. Please reload the page.</p>"))
		return
	}
	s.setPageHeaders(w.Header(), v.Nonce, v.formOrigin)
	w.WriteHeader(v.status)
	_, _ = w.Write(buf.Bytes())
}

// ---------------- checkout session page ----------------

// pageSession authenticates the client secret of a hosted session page.
func (s *Service) pageSession(r *http.Request, id, secret string) (db.Scope, error) {
	if !ids.Valid(id, ids.CheckoutSession) || secret == "" {
		return db.Scope{}, db.ErrNotFound
	}
	p, err := s.AuthenticateClientSecret(r.Context(), id, secret)
	if err != nil {
		return db.Scope{}, err
	}
	return db.Scope{TenantID: p.TenantID, Environment: p.Environment}, nil
}

// handleCheckoutPage is GET /checkout/{cs_id}, opened with ?client_secret= and then with the page
// cookie (access.go).
func (s *Service) handleCheckoutPage(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("cs_id")
	if !ids.Valid(id, ids.CheckoutSession) {
		return notFoundPage()
	}
	var sc db.Scope
	acc, done, err := s.openPage(w, r, s.sessionPage(id), func(secret string) (err error) {
		sc, err = s.pageSession(r, id, secret)
		return err
	})
	if err != nil || done {
		return err
	}
	v, err := s.sessionView(r, sc, id, acc, formSel{})
	if err != nil {
		return err
	}
	s.setPageCookie(w, s.sessionPage(id), acc.secret, v.cookieAge)
	s.renderPage(w, v)
	return nil
}

// formSel is the customer's selection on the methods form (kept when the form is re-shown).
type formSel struct {
	Method, Flow, VPA, Bank, Wallet, BNPL, EMI string
	VPAInvalid, BankInvalid                    bool
	Alert                                      string
}

// sessionView builds the session page for the session's current state.
func (s *Service) sessionView(r *http.Request, sc db.Scope, id string, acc pageAccess, sel formSel) (*pageView, error) {
	ctx := r.Context()
	st, err := s.loadState(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return nil, err
	}
	cs, p := st.cs, st.payment
	v := s.newView(t, cs.UI.Locale, cs.Environment)
	s.header(v, cs.Amount, cs.Currency, cs.OrderID, cs.Description, cs.UI)
	reload := s.sessionPage(id).url(acc.secret, acc.cookie)
	v.ReloadURL = reload
	v.Root = rootData{Kind: "session", ClientSecret: acc.secret, SessionID: cs.ID, SessionStatus: cs.Status, ReloadURL: reload,
		PollURL: s.basePath() + "/v1/checkout/sessions/" + cs.ID + "/public"}
	if p != nil {
		v.Root.PaymentID, v.Root.PaymentStatus = p.ID, p.Status
	}
	now := s.now()
	v.cookieAge = sessionCookieAge(cs, p, now)
	switch {
	case cs.Status == StatusComplete:
		s.successView(v, cs.ReturnURL, cs.ID, p, cs.Status)
		if cs.PaymentPageID != "" {
			return v, s.pageThanks(ctx, cs, v)
		}
		return v, nil
	case cs.Status != StatusOpen:
		s.closedView(v, cs.ReturnURL, cs.ID, p, cs.Status)
		return v, nil
	}
	if p != nil {
		switch sm.PaymentStatus(p.Status) {
		case sm.PaymentRequiresCustomerAction:
			if p.NextAction != nil {
				s.actionView(v, t, p, cs.Environment, s.sessionPage(id).providerPath(acc))
				return v, nil
			}
			s.waitingView(v, p)
			return v, nil
		case sm.PaymentProcessing, sm.PaymentRequiresReview, sm.PaymentAuthorized, sm.PaymentSucceeded:
			s.waitingView(v, p)
			return v, nil
		}
	}
	if cs.expiredAt(now) || st.linkClosed {
		s.closedView(v, cs.ReturnURL, cs.ID, p, StatusExpired)
		return v, nil
	}
	// Choose a method: first visit, a created payment, or after a failed payment.
	v.State, v.ReturnURL = "methods", safeReturn(v.allowedReturn(cs.ReturnURL), cs.Environment)
	v.FormAction = s.basePath() + "/checkout/" + cs.ID + "/pay"
	v.ClientSecret = acc.secret
	v.Alert = sel.Alert
	if v.Alert == "" && p != nil && terminalFailure(p.Status) {
		v.Alert = failureText(p.FailureCode) + " You can try again or choose another payment method."
	}
	v.Methods = methodViews(st.eligible, sel)
	return v, nil
}

// header fills the page header (merchant, amount, order).
func (s *Service) header(v *pageView, amount int64, currency, orderID, description string, ui UI) {
	v.Amount = formatAmount(amount, currency)
	v.OrderID, v.Description = orderID, description
	if ui.Theme != nil && colorRe.MatchString(ui.Theme.PrimaryColor) {
		v.PrimaryColor = ui.Theme.PrimaryColor
	}
}

func (s *Service) successView(v *pageView, returnURL, sessionID string, p *payments.Object, status string) {
	v.State, v.Heading = "success", "Payment successful"
	v.Message = "Your payment of " + v.Amount + " was received."
	if v.Merchant != "" {
		v.Message = "Your payment of " + v.Amount + " to " + v.Merchant + " was received."
	}
	v.ReturnURL = returnWith(v.allowedReturn(returnURL), envOf(v), sessionID, p, status)
	v.AutoReturn = v.ReturnURL != ""
	if p != nil {
		v.ReceiptURL = p.ReceiptURL
	}
	v.Root.Poll, v.Root.Done = "", true
}

func (s *Service) closedView(v *pageView, returnURL, sessionID string, p *payments.Object, status string) {
	v.State, v.Heading = "closed", "This payment session has expired"
	v.Message = "No payment was taken in this session. Please return to " + v.MerchantOr + " to start again."
	if status == StatusCancelled {
		v.Heading = "This payment session was cancelled"
	}
	v.ReturnURL = returnWith(v.allowedReturn(returnURL), envOf(v), sessionID, p, status)
	v.Root.Done = true
}

func (s *Service) waitingView(v *pageView, p *payments.Object) {
	v.State, v.Root.Poll = "waiting", "fast"
	v.Heading = "Confirming your payment"
	v.Message = "Please keep this page open. Do not pay again."
	if p.Status == string(sm.PaymentRequiresReview) {
		v.Root.Poll = "slow"
		v.Message = "Your payment is being reviewed. This can take a few minutes. Do not pay again."
	} else if p.OutcomeUncertain {
		v.Root.Poll = "slow"
		v.Message = "We are confirming your payment with your bank. This can take a few minutes. Do not pay again."
	}
}

func envOf(v *pageView) string {
	if v.TestMode {
		return "test"
	}
	return "live"
}

// actionView renders the customer step of a payment awaiting action. providerURL is the page that
// runs the provider's browser SDK (provider.go).
func (s *Service) actionView(v *pageView, t *tenant.Tenant, p *payments.Object, env, providerURL string) {
	na := p.NextAction
	v.State, v.Root.Poll, v.Root.ActionRef = "action", "fast", na.Type
	a := &actionView{Type: na.Type, Heading: "Complete your payment"}
	var exp time.Time
	switch na.Type {
	case sdk.NextActionUPIIntent:
		a.Heading = "Approve in your UPI app"
		if na.UPIIntent != nil {
			if u, ok := safeAppURL(na.UPIIntent.IntentURL, true); ok {
				a.IntentURL = u
				a.QR = upiQR(na.UPIIntent.IntentURL, v.Amount)
			}
			keys := make([]string, 0, len(na.UPIIntent.AppSpecificURLs))
			for k := range na.UPIIntent.AppSpecificURLs {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				if u, ok := safeAppURL(na.UPIIntent.AppSpecificURLs[k], false); ok {
					a.AppLinks = append(a.AppLinks, appLink{Name: displayName(k), URL: u})
				}
			}
			if env == "test" {
				a.Simulator = sandboxSimulatorPath(na.UPIIntent.AppSpecificURLs["sandbox"])
			}
		}
		exp = p.ExpiresAt.Time
	case sdk.NextActionUPIQR:
		a.Heading = "Scan to pay with UPI"
		if na.UPIQR != nil {
			a.Payload = na.UPIQR.QRPayload
			a.QR = upiQR(na.UPIQR.QRPayload, v.Amount)
			if u, ok := safeAppURL(na.UPIQR.QRPayload, true); ok {
				a.IntentURL = u
			}
			exp = na.UPIQR.ExpiresAt
			if env == "test" {
				a.Simulator = sandboxQRSimulatorPath(na.UPIQR.QRPayload)
			}
		}
	case sdk.NextActionUPICollectPending:
		a.Heading = "Approve the request in your UPI app"
		if na.UPICollectPending != nil {
			a.VPAMasked = na.UPICollectPending.VPAMasked
			exp = na.UPICollectPending.ExpiresAt
		}
	case sdk.NextActionRedirect:
		a.Heading = "Continue to your bank or provider"
		u, ok := safeRedirect(na.Redirect, env)
		if !ok {
			a.Type = ""
			break
		}
		a.URL, a.Host = u.String(), u.Host
		if strings.EqualFold(na.Redirect.Method, http.MethodPost) {
			a.FormPost = true
			// The scheme, not the host: browsers apply form-action to every redirect that answers
			// the form too, and providers move on to another host (PayU) or the bank's.
			v.formOrigin = u.Scheme + ":"
			keys := make([]string, 0, len(na.Redirect.FormFields))
			for k := range na.Redirect.FormFields {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				a.Fields = append(a.Fields, formField{Name: k, Value: na.Redirect.FormFields[k]})
			}
		}
	case sdk.NextActionDisplayBankTransfer:
		a.Heading = "Pay by bank transfer"
		if na.DisplayBankTransfer == nil {
			a.Type = ""
			break
		}
		a.Bank = na.DisplayBankTransfer
		exp = na.DisplayBankTransfer.ExpiresAt
	case sdk.NextActionSDKHandoff:
		hp, ok := handoffOf(na)
		if !ok {
			a.Heading = "Continue in the merchant's checkout"
			v.Root.Poll = "slow"
			break
		}
		a.Heading = "Continue to " + hp.name
		a.URL, a.Host = providerURL, hp.name
	case sdk.NextActionAwaitOTP:
		a.Heading = "Enter your one-time password"
	}
	if !exp.IsZero() {
		a.ExpiresText = formatTime(exp, t)
	}
	v.Action = a
}

// upiQR encodes a UPI payload as an SVG QR code; nil when it does not fit (the page then shows
// the payload as text).
func upiQR(payload, amount string) *qrView {
	if payload == "" {
		return nil
	}
	q, err := encodeQR([]byte(payload))
	if err != nil {
		return nil
	}
	p, size := q.svgPath()
	return &qrView{Size: size, Path: p, Label: "QR code to pay " + amount + " with UPI",
		Caption: "Scan with any UPI app"}
}

// upiAppSchemes are the URL schemes UPI apps register; anything else (javascript:, data:, ...)
// is never rendered as a link.
var upiAppSchemes = map[string]bool{"upi": true, "tez": true, "gpay": true, "phonepe": true, "paytmmp": true, "paytm": true,
	"bhim": true, "credpay": true, "mobikwik": true, "amazonpay": true, "whatsapp": true}

// safeAppURL validates a UPI deep link; upiOnly restricts the scheme to upi:.
func safeAppURL(raw string, upiOnly bool) (template.URL, bool) {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n<>\"'`") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if upiOnly && scheme != "upi" || !upiAppSchemes[scheme] {
		return "", false
	}
	return template.URL(raw), true //nolint:gosec // G203: scheme allow-listed above; attribute-escaped by html/template
}

// sandboxSimPathRe matches the sandbox adapter's UPI simulator page on this server.
var sandboxSimPathRe = regexp.MustCompile(`^/sandbox/upi/sbx_[a-z]+_[0-9a-f]{8,64}$`)

// sandboxSimulatorPath returns the path of the sandbox simulator page that the sandbox
// adapter offers as its "sandbox" app link, or "". In test mode there is no real UPI app to
// approve in, so the hosted page links to the simulator instead. Only the path is kept: the
// simulator is served by this server, so the link stays on this origin whatever host the
// adapter's base URL names, and nothing else (another host, a query, credentials) gets through.
func sandboxSimulatorPath(raw string) string {
	if raw == "" || len(raw) > 2048 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	if !sandboxSimPathRe.MatchString(u.Path) {
		return ""
	}
	return u.Path
}

// sandboxQRSimulatorPath returns the simulator page of a sandbox QR payment, or "". A QR has no
// app links, but the sandbox adapter's UPI payload names the simulated payment in tr.
func sandboxQRSimulatorPath(payload string) string {
	if len(payload) > 2048 {
		return ""
	}
	u, err := url.Parse(payload)
	if err != nil || u.Scheme != "upi" || u.Query().Get("pa") != "merchant@sandbox" {
		return ""
	}
	p := "/sandbox/upi/" + u.Query().Get("tr")
	if !sandboxSimPathRe.MatchString(p) {
		return ""
	}
	return p
}

// safeRedirect accepts provider redirect URLs over https (http only in test mode, for the
// sandbox on localhost).
func safeRedirect(r *sdk.RedirectAction, env string) (*url.URL, bool) {
	if r == nil || r.URL == "" || len(r.URL) > 4096 {
		return nil, false
	}
	u, err := url.Parse(r.URL)
	if err != nil || u.Host == "" || u.User != nil {
		return nil, false
	}
	if u.Scheme == "https" || (u.Scheme == "http" && env == "test") {
		return u, true
	}
	return nil, false
}

// safeReturn returns the merchant URL if it is still acceptable (validated at creation).
func safeReturn(raw, env string) string {
	if raw == "" || !payments.ValidURL(raw, env) {
		return ""
	}
	return raw
}

// allowedReturn returns the merchant URL unless the account no longer allows its domain
// (settings.return_url_domains, ASVS V5.1.5): the page then shows the result without a way on.
func (v *pageView) allowedReturn(raw string) string {
	if v.tenant != nil && !v.tenant.Settings.AllowsReturnURL(raw, envOf(v)) {
		return ""
	}
	return raw
}

// returnWith adds the outcome to the merchant return URL. The values are hints only: merchants
// must confirm the outcome server-side (REQ-API-007).
func returnWith(raw, env, sessionID string, p *payments.Object, status string) string {
	if safeReturn(raw, env) == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	q := u.Query()
	if sessionID != "" {
		q.Set("checkout_session_id", sessionID)
	}
	if p != nil {
		q.Set("payment_id", p.ID)
	}
	if status != "" {
		q.Set("status", status)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// ---------------- methods form ----------------

var methodLabels = map[string]string{
	"upi": "UPI", "card": "Credit or debit card", "netbanking": "Net banking", "wallet": "Wallet", "emi": "EMI",
	"bnpl": "Buy now, pay later", "paylater": "Pay later", "bank_transfer": "Bank transfer",
}

var flowLabels = map[string]string{
	"intent": "Pay with a UPI app on this device", "qr": "Scan a QR code with your phone", "collect": "Send a request to my UPI ID",
}

var providerNames = map[string]string{
	"paytm": "Paytm", "phonepe": "PhonePe", "amazonpay": "Amazon Pay", "amazon_pay": "Amazon Pay", "mobikwik": "MobiKwik",
	"freecharge": "Freecharge", "airtel_money": "Airtel Money", "airtelmoney": "Airtel Money", "jiomoney": "JioMoney",
	"olamoney": "Ola Money", "simpl": "Simpl", "lazypay": "LazyPay", "zestmoney": "ZestMoney", "gpay": "Google Pay",
	"tez": "Google Pay", "bhim": "BHIM", "credpay": "CRED", "cred": "CRED", "whatsapp": "WhatsApp", "paypal": "PayPal",
	"card": "Card EMI", "cardless": "Cardless EMI",
}

func displayName(code string) string {
	if n, ok := providerNames[strings.ToLower(code)]; ok {
		return n
	}
	s := strings.ReplaceAll(code, "_", " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// methodViews builds the radio list. Methods that need merchant-side integration
// (international APMs) are not offered on the hosted page.
func methodViews(eligible []EligibleMethod, sel formSel) []methodView {
	var out []methodView
	for _, em := range eligible {
		label, ok := methodLabels[em.Type]
		if !ok {
			continue
		}
		mv := methodView{Type: em.Type, Label: label, Checked: sel.Method == em.Type}
		switch em.Type {
		case "upi":
			if len(em.Flows) > 1 {
				for i, f := range em.Flows {
					mv.UPIFlows = append(mv.UPIFlows, choice{Name: "upi_flow", ID: "pm-f-" + f, Value: f, Label: flowLabels[f],
						Checked: sel.Flow == f || (sel.Flow == "" && i == 0)})
				}
			}
			if slices.Contains(em.Flows, "collect") {
				mv.ShowVPA, mv.VPA, mv.VPAInvalid = true, sel.VPA, sel.VPAInvalid
			}
		case "netbanking":
			for _, b := range em.Banks {
				mv.Banks = append(mv.Banks, bankChoice{Code: b.Code, Name: b.Name, Available: b.Available, Selected: sel.Bank == b.Code})
			}
			mv.BankInvalid = sel.BankInvalid
		case "wallet", "bnpl":
			cur := sel.Wallet
			if em.Type == "bnpl" {
				cur = sel.BNPL
			}
			if len(em.Providers) > 1 {
				for i, p := range em.Providers {
					mv.Providers = append(mv.Providers, choice{Name: "provider_" + em.Type, ID: "pm-p-" + em.Type + "-" + p, Value: p,
						Label: displayName(p), Checked: cur == p || (cur == "" && i == 0)})
				}
			}
		case "emi":
			var kinds []string
			for _, f := range em.Flows {
				if f == "card" || f == "cardless" {
					kinds = append(kinds, f)
				}
			}
			if len(kinds) > 1 {
				for i, k := range kinds {
					mv.EMIKinds = append(mv.EMIKinds, choice{Name: "emi_kind", ID: "pm-e-" + k, Value: k, Label: displayName(k),
						Checked: sel.EMI == k || (sel.EMI == "" && i == 0)})
				}
			}
		}
		mv.HasOptions = len(mv.UPIFlows) > 0 || mv.ShowVPA || len(mv.Banks) > 0 || len(mv.Providers) > 0 || len(mv.EMIKinds) > 0
		out = append(out, mv)
	}
	if len(out) > 0 && !slices.ContainsFunc(out, func(m methodView) bool { return m.Checked }) {
		out[0].Checked = true
	}
	return out
}

// methodFromForm turns the form selection into a payment method (resolveMethod fills defaults).
func methodFromForm(sel formSel) *sdk.PaymentMethod {
	pm := &sdk.PaymentMethod{Type: sdk.MethodType(sel.Method)}
	switch pm.Type {
	case sdk.MethodUPI:
		pm.UPI = &sdk.UPIMethod{Flow: sel.Flow}
		if sel.Flow == "collect" {
			pm.UPI.VPA = strings.TrimSpace(sel.VPA)
		}
	case sdk.MethodCard:
		pm.Card = &sdk.CardMethod{ProviderHosted: true}
	case sdk.MethodNetbanking:
		pm.Netbanking = &sdk.NetbankingMethod{BankCode: sel.Bank}
	case sdk.MethodWallet:
		pm.Wallet = &sdk.WalletMethod{Provider: sel.Wallet}
	case sdk.MethodBNPL:
		pm.BNPL = &sdk.BNPLMethod{Provider: sel.BNPL}
	case sdk.MethodEMI:
		pm.EMI = &sdk.EMIMethod{Kind: sel.EMI}
	}
	return pm
}

// handleCheckoutForm is POST /checkout/{cs_id}/pay (the no-JavaScript method form). It starts the
// payment and redirects back to the session page (POST/redirect/GET), which shows the next step.
func (s *Service) handleCheckoutForm(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		return &pageError{status: http.StatusBadRequest, heading: "The form could not be read", message: "Please go back and try again."}
	}
	// Only the secret in the body authorises the payment. The cookie just says whether the
	// browser can be sent back to the clean URL.
	id, secret := r.PathValue("cs_id"), r.PostForm.Get("client_secret")
	sc, err := s.pageSession(r, id, secret)
	if err != nil {
		countWrongSecret(secret, err)
		return err
	}
	page := s.sessionPage(id)
	acc := pageAccess{secret: secret, cookie: s.hasPageCookie(r, page, secret)}
	f := r.PostForm
	sel := formSel{Method: f.Get("method"), Flow: f.Get("upi_flow"), VPA: truncate(f.Get("vpa"), 256), Bank: f.Get("bank"),
		Wallet: f.Get("provider_wallet"), BNPL: f.Get("provider_bnpl"), EMI: f.Get("emi_kind")}
	goBack := func() {
		if !acc.cookie {
			s.setPageCookie(w, page, secret, 0) // the page itself sets the real lifetime
		}
		redirectPage(w, r, page.url(secret, acc.cookie))
	}
	status := http.StatusUnprocessableEntity
	if sel.Method == "" {
		sel.Alert = "Choose a payment method."
	} else {
		_, err = s.Pay(r.Context(), sc, id, methodFromForm(sel), payOptions(r))
		if err == nil {
			goBack()
			return nil
		}
		ae, ok := apierr.As(err)
		if !ok || ae.Status() >= 500 {
			s.log.Error("hosted checkout payment failed", "checkout_session_id", id, "error", err)
			sel.Alert, status = "We could not start the payment. Please try again in a moment.", http.StatusServiceUnavailable
		} else {
			switch ae.Code {
			case "checkout_session_closed", "idempotency_request_in_progress", "state_transition_invalid":
				// The page shows the session's actual state.
				goBack()
				return nil
			case "resource_missing", "authentication_failed", "authentication_required":
				return err
			}
			sel.Alert = formAlert(ae, &sel)
		}
	}
	v, err := s.sessionView(r, sc, id, acc, sel)
	if err != nil {
		return err
	}
	s.setPageCookie(w, page, secret, v.cookieAge)
	if v.State == "methods" {
		v.status = status
	}
	s.renderPage(w, v)
	return nil
}

// formAlert turns a validation error into customer text (API messages are written for developers).
func formAlert(ae *apierr.Error, sel *formSel) string {
	switch {
	case strings.HasSuffix(ae.Param, ".vpa"):
		sel.VPAInvalid = true
		return "Enter a valid UPI ID, for example name@bank."
	case strings.HasSuffix(ae.Param, ".bank_code"):
		sel.BankInvalid = true
		if ae.Code == "payment_method_not_enabled" && sel.Bank != "" {
			return "Your bank is not available right now. Choose another bank or payment method."
		}
		return "Choose your bank."
	case ae.Param == "items": // a payment page's items ran out
		return "Sorry, " + ae.Message + ". Open the page again to change what you buy."
	case ae.Code == "payment_method_not_enabled":
		return "This payment method is not available right now. Choose another payment method."
	case ae.Code == "routing_no_eligible_provider":
		return "This payment method is not available right now. Choose another payment method."
	}
	return "We could not start the payment with this method. Check your details or choose another payment method."
}

// ---------------- payment page ----------------

// checkToken verifies a page token without database access.
func (s *Service) checkToken(id, token string) error {
	if !s.engine.CheckPageToken(id, token) {
		return payments.ErrNotFound
	}
	return nil
}

// handlePaymentPage is GET /checkout/pay/{payment_id}, opened with ?token= and then with the page
// cookie (access.go): the next action of a payment (also where provider returns land for
// checkout-session payments).
func (s *Service) handlePaymentPage(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("payment_id")
	if !ids.Valid(id, ids.Payment) {
		return notFoundPage()
	}
	page := s.paymentPage(id)
	acc, done, err := s.openPage(w, r, page, func(token string) error { return s.checkToken(id, token) })
	if err != nil || done {
		return err
	}
	// After a pepper rotation the browser moves on to a token signed with the current key.
	acc.secret = s.engine.PageToken(id)
	sc, err := s.engine.ScopeOf(r.Context(), id)
	if err != nil {
		return err
	}
	ctx := r.Context()
	p, err := s.engine.Get(ctx, sc, id, payments.Expand{})
	if err != nil {
		return err
	}
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	var cs *session
	if p.CheckoutSessionID != "" {
		err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
			var err error
			cs, err = loadSession(ctx, tx, sc, p.CheckoutSessionID, false)
			return err
		})
		if err != nil && !errors.Is(err, db.ErrNotFound) {
			return err
		}
	}
	locale, ui, returnURL, sessionID, desc := "", UI{}, p.ReturnURL, "", p.Description
	if cs != nil {
		locale, ui, returnURL, sessionID = cs.UI.Locale, cs.UI, cs.ReturnURL, cs.ID
	}
	v := s.newView(t, locale, sc.Environment)
	s.header(v, p.Amount, p.Currency, p.OrderID, desc, ui)
	reload := page.url(acc.secret, acc.cookie)
	v.ReloadURL = reload
	v.Root = rootData{Kind: "payment", PaymentID: p.ID, PaymentStatus: p.Status, ReloadURL: reload, ClientSecret: acc.secret,
		PollURL: page.path + "/status"}
	switch sm.PaymentStatus(p.Status) {
	case sm.PaymentSucceeded, sm.PaymentAuthorized:
		status := string(p.Status)
		if cs != nil {
			status = cs.Status
		}
		s.successView(v, returnURL, sessionID, p, status)
	case sm.PaymentFailed, sm.PaymentCancelled, sm.PaymentExpired:
		v.State, v.Heading, v.Root.Done = "failure", "Payment not completed", true
		v.Message = failureText(p.FailureCode)
		status := p.Status
		if cs != nil {
			status = cs.Status
			if cs.Status == StatusOpen && !cs.expiredAt(s.now()) {
				// page.js reveals the link when this tab opened the session page.
				v.AgainSessionID, v.AgainURL = cs.ID, s.basePath()+"/checkout/"+cs.ID
				v.Message += " You can try again with another payment method."
			}
		}
		v.ReturnURL = returnWith(v.allowedReturn(returnURL), sc.Environment, sessionID, p, status)
	case sm.PaymentRequiresCustomerAction:
		if p.NextAction != nil {
			s.actionView(v, t, p, sc.Environment, page.providerPath(acc))
		} else {
			s.waitingView(v, p)
		}
	default:
		s.waitingView(v, p)
	}
	s.setPageCookie(w, page, acc.secret, paymentCookieAge(p, s.now()))
	s.renderPage(w, v)
	return nil
}

// handlePaymentStatus is GET /checkout/pay/{payment_id}/status, polled by page.js with the page
// token in the PayMesh-Client-Secret header. The page cookie and the token query parameter (pages
// opened before the header existed) work too.
func (s *Service) handlePaymentStatus(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("payment_id")
	if !ids.Valid(id, ids.Payment) {
		return apierr.Missing("payment", id)
	}
	token := r.Header.Get("PayMesh-Client-Secret")
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if token == "" {
		token, _ = s.pageCookie(r, s.paymentPage(id), func(t string) error { return s.checkToken(id, t) })
	}
	if err := s.checkToken(id, token); err != nil {
		countWrongSecret(token, err)
		return apierr.Missing("payment", id)
	}
	sc, err := s.engine.ScopeOf(r.Context(), id)
	if err != nil {
		return apierr.Missing("payment", id)
	}
	p, err := s.engine.Get(r.Context(), sc, id, payments.Expand{})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	pp := publicPayment(p)
	httpx.OK(w, pp)
	return nil
}

// handleReturn is GET and POST /checkout/return/{attempt_id}/done: the provider redirect back. What the
// browser brings (PayU posts its result) is not read: it proves nothing. The engine
// queries the provider and returns where to send the customer. Only the signed return link
// (its rt query parameter) opens the hosted page in a browser without the page cookie: an
// attempt id alone is no key.
func (s *Service) handleReturn(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("attempt_id")
	if !ids.Valid(id, ids.Attempt) {
		return notFoundPage()
	}
	to, err := s.engine.Return(r.Context(), id, r.URL.Query().Get(payments.ReturnParam))
	if err != nil {
		return err
	}
	// The engine returns the hosted payment page, or the merchant return_url if the account still
	// allows its domain. For our own page the cookie goes ahead, which saves the cookie check. The
	// URL must prove itself with a valid token: a return_url is merchant input and may name the
	// payment page of somebody else's payment.
	if rest, ok := strings.CutPrefix(to, s.engine.BaseURL+"/checkout/pay/"); ok {
		paymentID, query, _ := strings.Cut(rest, "?")
		q, _ := url.ParseQuery(query)
		if token := q.Get("token"); ids.Valid(paymentID, ids.Payment) && s.checkToken(paymentID, token) == nil {
			s.setPageCookie(w, s.paymentPage(paymentID), token, 0)
		}
	}
	redirectPage(w, r, to)
	return nil
}

// ---------------- payment link landing ----------------

// handleLinkLanding is GET /pay/{token}. It shows the link and a form that opens a session on
// POST: link-preview bots (chat apps unfurl URLs with GET) never create sessions. page.js
// submits the form automatically for people.
func (s *Service) handleLinkLanding(w http.ResponseWriter, r *http.Request) error {
	l, err := s.linkByToken(r.Context(), r.PathValue("token"))
	if errors.Is(err, db.ErrNotFound) {
		c, cerr := s.chargeByToken(r.Context(), r.PathValue("token"))
		if cerr != nil {
			return cerr
		}
		l, err = &link{TenantID: c.Scope.TenantID, Environment: c.Scope.Environment, Token: r.PathValue("token"), Status: LinkActive,
			Amount: c.Amount, Currency: c.Currency, Description: c.Description}, nil
	}
	if err != nil {
		return err
	}
	if st := l.effectiveStatus(s.now()); st != LinkActive {
		return &pageError{status: http.StatusGone, heading: "This payment link is no longer available", message: linkClosedText(st)}
	}
	return s.linkPage(w, r, l, "", "")
}

// linkPage shows a link before its session opens. A link paid in parts asks how much to pay (value,
// with alert after a refused amount); the others continue at once.
func (s *Service) linkPage(w http.ResponseWriter, r *http.Request, l *link, alert, value string) error {
	t, err := s.tenants.Get(r.Context(), l.TenantID)
	if err != nil {
		return err
	}
	v := s.newView(t, "", l.Environment)
	s.header(v, l.Amount, l.Currency, "", l.Description, UI{})
	v.State, v.Heading = "link", "Pay "+v.MerchantOr
	v.FormAction = s.basePath() + "/pay/" + l.Token
	v.Root = rootData{Kind: "link"}
	if l.AcceptPartial {
		due, _ := sdk.FormatDecimal(l.due(), l.Currency)
		if value == "" {
			value = due
		}
		p := &partialView{Due: formatAmount(l.due(), l.Currency), Value: value, Currency: l.Currency}
		if l.AmountPaid > 0 {
			p.Paid = formatAmount(l.AmountPaid, l.Currency)
		}
		if l.MinPartial != nil && *l.MinPartial < l.due() {
			p.Min = formatAmount(*l.MinPartial, l.Currency)
		}
		v.Partial, v.Alert = p, alert
		v.AmountLabel = "Total"
	}
	if l.chosen() {
		suggested, _ := sdk.FormatDecimal(l.Amount, l.Currency)
		if value == "" {
			value = suggested
		}
		c := &choiceView{Value: value, Currency: l.Currency}
		for _, p := range l.Presets {
			dec, _ := sdk.FormatDecimal(p, l.Currency)
			c.Presets = append(c.Presets, choice{Value: dec, Label: formatAmount(p, l.Currency)})
		}
		c.Help = amountHelp(l)
		v.Choice, v.Alert, v.AmountLabel = c, alert, "Suggested"
	}
	if alert != "" {
		v.status = http.StatusUnprocessableEntity
	}
	s.renderPage(w, v)
	return nil
}

// choiceView is the amount field of a link whose customer chooses the amount.
type choiceView struct {
	Presets  []choice // Value in major units, Label formatted
	Value    string
	Currency string
	Help     string
}

// partialView is the amount field of a link paid in parts.
type partialView struct {
	Due, Paid, Min string // formatted
	Value          string // the input's value, in major units
	Currency       string
}

// handleLinkStart is POST /pay/{token}: opens a checkout session and redirects to it.
func (s *Service) handleLinkStart(w http.ResponseWriter, r *http.Request) error {
	o, err := s.startLinkSession(r.Context(), r.PathValue("token"), r.PostFormValue("amount"))
	var bad linkAmountError
	if errors.As(err, &bad) {
		l, lerr := s.linkByToken(r.Context(), r.PathValue("token"))
		if lerr != nil {
			return lerr
		}
		return s.linkPage(w, r, l, string(bad), r.PostFormValue("amount"))
	}
	if errors.Is(err, db.ErrNotFound) {
		var page string
		if o, page, err = s.startCharge(r.Context(), r.PathValue("token")); page != "" {
			redirectPage(w, r, page)
			return nil
		}
	}
	if err != nil {
		return err
	}
	// The cookie goes ahead, so the session page need not check for cookies first.
	s.setPageCookie(w, s.sessionPage(o.ID), o.ClientSecret, o.ExpiresAt.Sub(s.now()))
	redirectPage(w, r, o.URL)
	return nil
}

// ---------------- text helpers ----------------

// failureText is the customer-facing reason for a failed payment. Risk outcomes are never
// described (14.4).
func failureText(code string) string {
	switch sdk.FailureCode(code) {
	case sdk.FailCardDeclined, sdk.FailDoNotHonor:
		return "Your card was declined."
	case sdk.FailInsufficientFunds, sdk.FailWalletInsufficientBalance:
		return "The payment was declined because of insufficient funds."
	case sdk.FailExpiredCard:
		return "Your card has expired."
	case sdk.FailIncorrectCVC:
		return "The card security code was incorrect."
	case sdk.FailAuthenticationFailed, sdk.FailAuthenticationRequired:
		return "Verification with your bank was not completed."
	case sdk.FailUPIVPAInvalid:
		return "The UPI ID was not recognised."
	case sdk.FailUPICustomerDeclined:
		return "The payment was declined in your UPI app."
	case sdk.FailUPITimeoutCustomer, sdk.FailExpired:
		return "The payment was not approved in time."
	case sdk.FailUPIBankUnavailable, sdk.FailNetbankingBankUnavailable:
		return "Your bank is temporarily unavailable."
	case sdk.FailUPIDailyLimitExceeded:
		return "Your daily UPI limit has been reached."
	case sdk.FailAmountLimitExceeded:
		return "The amount is above the limit for this payment method."
	case sdk.FailCancelled:
		return "The payment was cancelled."
	}
	return "The payment could not be completed."
}

// currencySymbols are shown before the amount; other currencies use the ISO code.
var currencySymbols = map[string]string{"INR": "₹", "USD": "$", "EUR": "€", "GBP": "£", "SGD": "S$", "AED": "AED "}

// formatAmount renders minor units for display: ₹1,23,456.50 (Indian grouping for INR),
// $1,234.50, or "JPY 1,234".
// FormatAmount renders an amount for people, such as ₹1,50,000.00 or $1,500.00.
func FormatAmount(amount int64, currency string) string { return formatAmount(amount, currency) }

func formatAmount(amount int64, currency string) string {
	dec, err := sdk.FormatDecimal(amount, currency)
	if err != nil {
		return ""
	}
	neg := strings.HasPrefix(dec, "-")
	dec = strings.TrimPrefix(dec, "-")
	intPart, frac, _ := strings.Cut(dec, ".")
	intPart = groupDigits(intPart, currency == "INR")
	out := intPart
	if frac != "" {
		out += "." + frac
	}
	sym, ok := currencySymbols[currency]
	if !ok {
		sym = currency + " "
	}
	if neg {
		return "-" + sym + out
	}
	return sym + out
}

func groupDigits(s string, indian bool) string {
	if len(s) <= 3 {
		return s
	}
	head, tail := s[:len(s)-3], s[len(s)-3:]
	step := 3
	if indian {
		step = 2
	}
	var parts []string
	for len(head) > step {
		parts = append([]string{head[len(head)-step:]}, parts...)
		head = head[:len(head)-step]
	}
	parts = append([]string{head}, parts...)
	return strings.Join(parts, ",") + "," + tail
}

var locCache sync.Map // timezone name → *time.Location

// formatTime renders a time in the tenant's timezone, e.g. "3:04 PM IST".
func formatTime(t time.Time, ten *tenant.Tenant) string {
	return t.In(location(ten)).Format("3:04 PM MST")
}

func formatDate(t time.Time, ten *tenant.Tenant) string {
	return t.In(location(ten)).Format("2 January 2006")
}

func location(ten *tenant.Tenant) *time.Location {
	loc := time.UTC
	if ten != nil && ten.Timezone != "" {
		if l, ok := locCache.Load(ten.Timezone); ok {
			if cached, ok := l.(*time.Location); ok {
				loc = cached
			}
		} else if l, err := time.LoadLocation(ten.Timezone); err == nil {
			locCache.Store(ten.Timezone, l)
			loc = l
		}
	}
	return loc
}
