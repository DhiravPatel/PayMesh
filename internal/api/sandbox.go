package api

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/httpx"
)

// Sandbox routes (12.1): the test clock API and the simulator pages the sandbox provider sends
// customers to (3-D Secure, UPI approval, hosted provider checkout). Registered only when the
// sandbox is enabled; every handler also refuses live objects and principals.
func (s *Server) sandboxRoutes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/sandbox/clock", s.sandboxClock)
	httpx.Route(m, "POST /v1/admin/sandbox/clock/advance", s.advanceSandboxClock)
	m.Handle("GET /sandbox/{kind}/{id}", http.HandlerFunc(s.simPage))
	m.Handle("POST /sandbox/{kind}/{id}", http.HandlerFunc(s.simAction))
}

// sandboxPrincipal returns the caller when it acts in the test environment; live callers get
// resource_missing (the sandbox does not exist in live, 04 §4.3).
func sandboxPrincipal(r *http.Request) (*auth.Principal, error) {
	p, err := requireMerchant(r)
	if err != nil {
		return nil, err
	}
	if p.Environment != "test" {
		return nil, apierr.New("resource_missing", "the sandbox exists only in the test environment")
	}
	return p, nil
}

type sandboxClockOut struct {
	Now               Time  `json:"now"`
	OffsetSeconds     int64 `json:"offset_seconds"`
	AdvancedBySeconds int64 `json:"advanced_by_seconds,omitempty"`
}

func (s *Server) sandboxClock(w http.ResponseWriter, r *http.Request) error {
	p, err := sandboxPrincipal(r)
	if err != nil {
		return err
	}
	now, off, err := s.cfg.Sandbox.Clock(r.Context(), p.TenantID)
	if err != nil {
		return err
	}
	httpx.OK(w, sandboxClockOut{Now: Time(now), OffsetSeconds: int64(off / time.Second)})
	return nil
}

var durationRe = regexp.MustCompile(`^([0-9]+(ns|us|µs|ms|s|m|h))+$`)

// maxClockAdvance is the sandbox adapter's limit per call.
const maxClockAdvance = 400 * 24 * time.Hour

func (s *Server) advanceSandboxClock(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Duration string `json:"duration"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	p, err := sandboxPrincipal(r)
	if err != nil {
		return err
	}
	if err := httpx.Require(r, auth.ScopeSandbox); err != nil {
		return err
	}
	d, perr := time.ParseDuration(req.Duration)
	if !durationRe.MatchString(req.Duration) || perr != nil || d < time.Second || d > maxClockAdvance {
		return apierr.Invalid("duration", "duration must be a Go duration between 1s and 9600h, e.g. 10m or 24h")
	}
	now, err := s.cfg.Sandbox.AdvanceClock(r.Context(), p.TenantID, d)
	if err != nil {
		return err
	}
	if s.cfg.OnSandboxClockAdvance != nil {
		// The clock already moved; a failing job run is retried by the workers' own schedule.
		if err := s.cfg.OnSandboxClockAdvance(r.Context(), p.TenantID, d); err != nil {
			httpx.Logger(r.Context()).Warn("sandbox: due-work run after clock advance failed", "error", err)
		}
	}
	_, off, err := s.cfg.Sandbox.Clock(r.Context(), p.TenantID)
	if err != nil {
		return err
	}
	s.audit(r, "sandbox.clock_advanced", "sandbox_clock", p.TenantID, map[string]any{"duration": req.Duration,
		"offset_seconds": int64(off / time.Second)})
	httpx.OK(w, sandboxClockOut{Now: Time(now), OffsetSeconds: int64(off / time.Second), AdvancedBySeconds: int64(d / time.Second)})
	return nil
}

// ---------------------------------------------------------------- simulator pages

var simKinds = map[string]string{
	"checkout": "Sandbox provider checkout",
	"3ds":      "Sandbox 3-D Secure authentication",
	"upi":      "Sandbox UPI approval",
	"object":   "Sandbox object",
}

var simIDRe = regexp.MustCompile(`^sbx_[a-z]+_[0-9a-f]{8,64}$`)

// simToken binds a page's forms to the object: HMAC(page key, kind|id). Forms rendered by this
// server carry it; a cross-site page cannot compute it, so it works as the CSRF token of the
// (cookie-less) simulator pages.
func (s *Server) simToken(kind, id string) string { return simTokenWith(s.pageKey, kind, id) }

func simTokenWith(key []byte, kind, id string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("paymesh-sim\x00" + kind + "\x00" + id))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// checkSimToken accepts a token signed with the page key or, during a pepper rotation, the
// previous one (a page rendered before the rotation). Both are compared whenever a previous key
// is set.
func (s *Server) checkSimToken(kind, id, token string) bool {
	ok := hmac.Equal([]byte(token), []byte(s.simToken(kind, id)))
	if len(s.prevPageKey) > 0 {
		ok = hmac.Equal([]byte(token), []byte(simTokenWith(s.prevPageKey, kind, id))) || ok
	}
	return ok
}

type simView struct {
	Title   string
	Kind    string
	Obj     *all.SandboxObject
	Amount  string
	Token   string
	Nonce   string
	Message string
	Error   bool
	Actions []simActionView
}

type simActionView struct {
	Name, Label string
	Primary     bool
}

var simActionLabels = map[string]string{
	"approve":         "Approve",
	"decline":         "Decline",
	"abandon":         "Abandon (close without answering)",
	"dispute":         "Open a dispute (chargeback)",
	"provider_refund": "Refund at the provider",
	"pause":           "Pause mandate",
	"resume":          "Resume mandate",
	"revoke":          "Revoke mandate",
}

var simTemplate = template.Must(template.New("sim").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex"><title>{{.Title}}</title>
<style nonce="{{.Nonce}}">
body{font-family:system-ui,-apple-system,Segoe UI,Roboto,sans-serif;background:#f5f6f8;color:#1d2433;margin:0}
main{max-width:34rem;margin:3rem auto;background:#fff;border:1px solid #d9dde5;border-radius:10px;padding:1.5rem 2rem}
.banner{background:#fff4d6;border:1px solid #f0c75e;color:#6b4e00;border-radius:6px;padding:.5rem .75rem;font-size:.85rem;margin-bottom:1rem}
h1{font-size:1.25rem;margin:.25rem 0 1rem}
dl{display:grid;grid-template-columns:max-content 1fr;gap:.35rem 1rem;font-size:.9rem;margin:0 0 1.25rem}
dt{color:#5b6478}dd{margin:0;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;word-break:break-all}
.msg{border-radius:6px;padding:.5rem .75rem;margin-bottom:1rem;font-size:.9rem;background:#e8f3ff;border:1px solid #9cc4f0}
.msg.err{background:#fdecec;border-color:#eea3a3}
form{display:inline}button{font:inherit;padding:.5rem .9rem;margin:0 .4rem .5rem 0;border-radius:6px;border:1px solid #b8bfcc;background:#fff;cursor:pointer}
button.primary{background:#1d4ed8;border-color:#1d4ed8;color:#fff}
p.none{color:#5b6478;font-size:.9rem}
</style></head><body><main>
<div class="banner">Test mode: this page simulates the provider. No real payment takes place.</div>
<h1>{{.Title}}</h1>
{{if .Message}}<div class="msg{{if .Error}} err{{end}}" role="status">{{.Message}}</div>{{end}}
{{with .Obj}}<dl>
<dt>Reference</dt><dd>{{.ID}}</dd>
<dt>Type</dt><dd>{{.Kind}}</dd>
<dt>State</dt><dd>{{.State}}</dd>
<dt>Amount</dt><dd>{{$.Amount}}</dd>
{{if .Method}}<dt>Method</dt><dd>{{.Method}}{{if .Flow}} ({{.Flow}}){{end}}</dd>{{end}}
{{if .VPAMasked}}<dt>Payer VPA</dt><dd>{{.VPAMasked}}</dd>{{end}}
{{if .ThreeDS}}<dt>3-D Secure</dt><dd>challenge</dd>{{end}}
{{if .Scenario}}<dt>Scenario</dt><dd>{{.Scenario}}</dd>{{end}}
</dl>{{end}}
{{if .Actions}}{{range .Actions}}<form method="post"><input type="hidden" name="token" value="{{$.Token}}"><input type="hidden" name="action" value="{{.Name}}"><button type="submit"{{if .Primary}} class="primary"{{end}}>{{.Label}}</button></form>{{end}}
{{else}}<p class="none">No customer actions are available in this state.</p>{{end}}
</main></body></html>`))

// simCSP: no scripts at all; only the nonce'd inline style; forms may post to this page and
// follow the redirect to the merchant's return URL; framing limited to this origin (hosted
// checkout may embed the 3-D Secure step).
func simCSP(nonce string) string {
	return "default-src 'none'; style-src 'nonce-" + nonce + "'; form-action 'self' https: http:; frame-ancestors 'self'; base-uri 'none'"
}

func (s *Server) renderSim(w http.ResponseWriter, status int, v simView) {
	nb := make([]byte, 16)
	_, _ = rand.Read(nb)
	v.Nonce = base64.RawStdEncoding.EncodeToString(nb)
	var buf bytes.Buffer
	if err := simTemplate.Execute(&buf, v); err != nil {
		s.log.Error("sandbox: render simulator page", "error", err)
		status = http.StatusInternalServerError
		buf.Reset()
		buf.WriteString("simulator page error")
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", simCSP(v.Nonce))
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Cache-Control", "no-store")
	// The server-wide no-referrer makes browsers post this page's forms with "Origin: null",
	// which sameOrigin rightly refuses. same-origin keeps the real Origin on the page's own
	// posts and still sends no Referer to any other site (such as the merchant's return URL
	// the action redirects to). The page URL holds no client secret.
	h.Set("Referrer-Policy", "same-origin")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func simPageErr(kind, msg string) simView {
	title := simKinds[kind]
	if title == "" {
		title = "Sandbox"
	}
	return simView{Title: title, Kind: kind, Message: msg, Error: true}
}

// simTarget validates the path and loads the simulated object.
func (s *Server) simTarget(w http.ResponseWriter, r *http.Request) (string, *all.SandboxObject, bool) {
	kind, id := r.PathValue("kind"), r.PathValue("id")
	if _, ok := simKinds[kind]; !ok || !simIDRe.MatchString(id) {
		s.renderSim(w, http.StatusNotFound, simPageErr(kind, "This simulator page does not exist."))
		return "", nil, false
	}
	o, err := s.cfg.Sandbox.SimObject(r.Context(), id)
	if errors.Is(err, all.ErrSandboxNotFound) {
		s.renderSim(w, http.StatusNotFound, simPageErr(kind, "This simulated payment does not exist or has expired."))
		return "", nil, false
	}
	if err != nil {
		httpx.Logger(r.Context()).Error("sandbox: load simulated object", "error", err)
		s.renderSim(w, http.StatusInternalServerError, simPageErr(kind, "The sandbox is unavailable; try again."))
		return "", nil, false
	}
	return kind, o, true
}

func (s *Server) simView(kind string, o *all.SandboxObject) simView {
	v := simView{Title: simKinds[kind], Kind: kind, Obj: o, Amount: formatMinor(o.Amount, o.Currency), Token: s.simToken(kind, o.ID)}
	for i, a := range o.Actions {
		label := simActionLabels[a]
		if label == "" {
			label = humanize(a)
		}
		v.Actions = append(v.Actions, simActionView{Name: a, Label: label, Primary: i == 0})
	}
	return v
}

func (s *Server) simPage(w http.ResponseWriter, r *http.Request) {
	kind, o, ok := s.simTarget(w, r)
	if !ok {
		return
	}
	v := s.simView(kind, o)
	switch r.URL.Query().Get("done") {
	case "1":
		v.Message = "Done. The provider will notify PayMesh as it would in production."
	}
	s.renderSim(w, http.StatusOK, v)
}

// simAction performs a simulator action submitted by the page's form, then redirects (303)
// to the merchant's return URL or back to the page.
func (s *Server) simAction(w http.ResponseWriter, r *http.Request) {
	kind, o, ok := s.simTarget(w, r)
	if !ok {
		return
	}
	// Browsers label cross-site form posts; reject them even before checking the token.
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" || !s.sameOrigin(r) {
		v := s.simView(kind, o)
		v.Message, v.Error = "This form must be submitted from the simulator page.", true
		s.renderSim(w, http.StatusForbidden, v)
		return
	}
	if err := r.ParseForm(); err != nil {
		v := s.simView(kind, o)
		v.Message, v.Error = "The form could not be read.", true
		s.renderSim(w, http.StatusBadRequest, v)
		return
	}
	if !s.checkSimToken(kind, o.ID, r.PostForm.Get("token")) {
		v := s.simView(kind, o)
		v.Message, v.Error = "This page has expired; reload it and try again.", true
		s.renderSim(w, http.StatusForbidden, v)
		return
	}
	action := r.PostForm.Get("action")
	if !slices.Contains(o.Actions, action) {
		v := s.simView(kind, o)
		v.Message, v.Error = fmt.Sprintf("%q is not available in state %s.", action, o.State), true
		s.renderSim(w, http.StatusConflict, v)
		return
	}
	redirect, err := s.cfg.Sandbox.SimAct(r.Context(), o.ID, action)
	switch {
	case err == nil:
	case errors.Is(err, all.ErrSandboxAction):
		if cur, lerr := s.cfg.Sandbox.SimObject(r.Context(), o.ID); lerr == nil {
			o = cur
		}
		v := s.simView(kind, o)
		v.Message, v.Error = fmt.Sprintf("%q is not available in state %s.", action, o.State), true
		s.renderSim(w, http.StatusConflict, v)
		return
	case errors.Is(err, all.ErrSandboxNotFound):
		s.renderSim(w, http.StatusNotFound, simPageErr(kind, "This simulated payment does not exist or has expired."))
		return
	default:
		httpx.Logger(r.Context()).Error("sandbox: simulator action failed", "action", action, "error", err)
		v := s.simView(kind, o)
		v.Message, v.Error = "The sandbox could not perform the action; try again.", true
		s.renderSim(w, http.StatusInternalServerError, v)
		return
	}
	httpx.Logger(r.Context()).Info("sandbox: simulator action", "object", o.ID, "action", action)
	if u, err := url.Parse(redirect); err == nil && redirect != "" && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		// The payment's own return URL (validated http/https at payment creation), test mode only.
		http.Redirect(w, r, u.String(), http.StatusSeeOther) //nolint:gosec // G710: see above
		return
	}
	http.Redirect(w, r, "/sandbox/"+kind+"/"+o.ID+"?done=1", http.StatusSeeOther) //nolint:gosec // G710: same-origin path built from a looked-up object id
}

// sameOrigin accepts a form post whose Origin (when sent) is this server: the configured
// public base URL or the request's own host.
func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" || origin == "null" {
		// Older browsers omit Origin on same-origin posts; the HMAC token still applies.
		return origin == ""
	}
	o, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if s.cfg.BaseURL != "" {
		if b, err := url.Parse(s.cfg.BaseURL); err == nil && strings.EqualFold(b.Scheme, o.Scheme) && strings.EqualFold(b.Host, o.Host) {
			return true
		}
	}
	return strings.EqualFold(o.Host, r.Host)
}

// zeroDecimal lists ISO 4217 currencies without minor units.
var zeroDecimal = map[string]bool{"JPY": true, "KRW": true, "VND": true, "CLP": true, "ISK": true, "UGX": true, "XAF": true, "XOF": true, "PYG": true}

// formatMinor renders an amount in minor units ("INR 1,234.50" style without grouping).
func formatMinor(amount int64, currency string) string {
	cur := strings.ToUpper(currency)
	if zeroDecimal[cur] {
		return fmt.Sprintf("%s %d", cur, amount)
	}
	sign := ""
	if amount < 0 {
		sign, amount = "-", -amount
	}
	return fmt.Sprintf("%s %s%d.%02d", cur, sign, amount/100, amount%100)
}
