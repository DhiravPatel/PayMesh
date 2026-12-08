package checkout

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
)

func TestIsPublicAPIPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/v1/checkout/sessions/cs_1/public":   true,
		"/v1/checkout/sessions/cs_1/pay":      true,
		"/v1/checkout/sessions/cs_1/otp":      true,
		"/v1/checkout/sessions/cs_1":          false,
		"/v1/checkout/sessions/cs_1/expire":   false,
		"/v1/checkout/sessions//pay":          false,
		"/v1/checkout/sessions/cs_1/pay/x":    false,
		"/v1/checkout/sessions":               false,
		"/v1/payments/pay_1/public":           false,
		"/checkout/cs_1/pay":                  false,
		"/v1/checkout/sessions/cs_1/publicly": false,
	} {
		if got := IsPublicAPIPath(path); got != want {
			t.Errorf("IsPublicAPIPath(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestCORS(t *testing.T) {
	called := 0
	h := CORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusTeapot)
	}))

	// Preflight on a public path: 204 with CORS headers, inner handler not called.
	r := httptest.NewRequest(http.MethodOptions, "/v1/checkout/sessions/cs_1/pay", nil)
	r.Header.Set("Origin", "https://shop.example")
	r.Header.Set("Access-Control-Request-Method", "POST")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || called != 0 {
		t.Fatalf("preflight: code %d called %d", w.Code, called)
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("allow-origin %q", got)
	}
	for _, hdr := range []string{"PayMesh-Client-Secret", "Idempotency-Key", "Authorization", "PayMesh-Client"} {
		if !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), hdr) {
			t.Errorf("allow-headers lacks %s", hdr)
		}
	}
	if w.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatal("credentials must not be allowed")
	}

	// Actual request on a public path: headers added, handler called.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/checkout/sessions/cs_1/public", nil))
	if w.Code != http.StatusTeapot || called != 1 || w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("public GET: code %d called %d headers %v", w.Code, called, w.Header())
	}
	if !strings.Contains(w.Header().Get("Access-Control-Expose-Headers"), "PayMesh-Request-Id") {
		t.Fatal("request id not exposed")
	}

	// Merchant routes get no CORS headers.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/checkout/sessions", nil))
	if called != 2 || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("merchant route: called %d headers %v", called, w.Header())
	}
}

func TestSessionIDFromSecret(t *testing.T) {
	sec := newClientSecret("cs_01JABCDEFGHJKMNPQRSTVWXYZ0")
	if got := SessionIDFromSecret(sec); got != "cs_01JABCDEFGHJKMNPQRSTVWXYZ0" {
		t.Fatalf("SessionIDFromSecret = %q", got)
	}
	if SessionIDFromSecret("garbage") != "" || SessionIDFromSecret("pk_test_x") != "" {
		t.Fatal("non-secrets must not yield an id")
	}
	if bytes.Equal(secretHash(sec), secretHash(sec+"x")) {
		t.Fatal("hash collision")
	}
}

func TestValidateSession(t *testing.T) {
	base := func() CreateSessionParams {
		return CreateSessionParams{Amount: 50000, Currency: "inr", OrderID: "order_1", ReturnURL: "https://shop.example/r"}
	}
	p := base()
	if err := validateSession(&p, "live", []string{"INR"}); err != nil {
		t.Fatal(err)
	}
	if p.Currency != "INR" || p.UI.Mode != "hosted" || p.ExpiresIn != 1800 {
		t.Fatalf("defaults: %+v", p)
	}
	if strings.Join(p.AllowedMethods, ",") != strings.Join(DefaultMethodOrder, ",") {
		t.Fatalf("allowed %v", p.AllowedMethods)
	}

	p = base()
	p.AllowedMethods, p.MethodOrder = []string{"card", "upi"}, []string{"card"}
	if err := validateSession(&p, "live", nil); err != nil {
		t.Fatal(err)
	}
	if strings.Join(p.MethodOrder, ",") != "card,upi" {
		t.Fatalf("method order %v", p.MethodOrder)
	}

	cases := map[string]struct {
		mut   func(*CreateSessionParams)
		param string
	}{
		"amount":       {func(p *CreateSessionParams) { p.Amount = 0 }, "amount"},
		"currency":     {func(p *CreateSessionParams) { p.Currency = "USD" }, "currency"},
		"order":        {func(p *CreateSessionParams) { p.OrderID = "" }, "order_id"},
		"return":       {func(p *CreateSessionParams) { p.ReturnURL = "" }, "return_url"},
		"return http":  {func(p *CreateSessionParams) { p.ReturnURL = "http://shop.example/r" }, "return_url"},
		"return js":    {func(p *CreateSessionParams) { p.ReturnURL = "javascript:alert(1)" }, "return_url"},
		"bad method":   {func(p *CreateSessionParams) { p.AllowedMethods = []string{"cash"} }, "allowed_methods"},
		"order subset": {func(p *CreateSessionParams) { p.AllowedMethods, p.MethodOrder = []string{"upi"}, []string{"card"} }, "method_order"},
		"color":        {func(p *CreateSessionParams) { p.UI = &UI{Theme: &Theme{PrimaryColor: "red;}"}} }, "ui.theme.primary_color"},
		"locale":       {func(p *CreateSessionParams) { p.UI = &UI{Locale: "<x>"} }, "ui.locale"},
		"mode":         {func(p *CreateSessionParams) { p.UI = &UI{Mode: "popup"} }, "ui.mode"},
		"expires":      {func(p *CreateSessionParams) { p.ExpiresIn = 30 }, "expires_in"},
		"customer":     {func(p *CreateSessionParams) { p.Customer = &CustomerInput{ID: "cus_x", Name: "A"} }, "customer.id"},
	}
	for name, c := range cases {
		p := base()
		c.mut(&p)
		err := validateSession(&p, "live", []string{"INR"})
		ae, ok := apierr.As(err)
		if !ok {
			t.Errorf("%s: err %v", name, err)
			continue
		}
		if ae.Param != c.param && (name != "customer" || ae.Param != "customer") {
			t.Errorf("%s: param %q want %q (%v)", name, ae.Param, c.param, ae)
		}
	}
	// PAN in description is refused.
	p = base()
	p.Description = "card 4111 1111 1111 1111"
	if err := validateSession(&p, "live", nil); err == nil {
		t.Fatal("PAN accepted")
	}
	// http://localhost is accepted in test mode only.
	p = base()
	p.ReturnURL = "http://localhost:3000/r"
	if err := validateSession(&p, "test", nil); err != nil {
		t.Fatal(err)
	}
}

func TestFormatAmount(t *testing.T) {
	for _, c := range []struct {
		amount int64
		cur    string
		want   string
	}{
		{50000, "INR", "₹500.00"},
		{12345650, "INR", "₹1,23,456.50"},
		{1000000000, "INR", "₹1,00,00,000.00"},
		{123456, "USD", "$1,234.56"},
		{99, "EUR", "€0.99"},
		{1234, "JPY", "JPY 1,234"},
		{100, "CHF", "CHF 1.00"},
	} {
		if got := formatAmount(c.amount, c.cur); got != c.want {
			t.Errorf("formatAmount(%d, %s) = %q, want %q", c.amount, c.cur, got, c.want)
		}
	}
}

func TestSafeURLs(t *testing.T) {
	if _, ok := safeAppURL("upi://pay?pa=m@bank&am=500.00", true); !ok {
		t.Fatal("upi URL rejected")
	}
	for _, bad := range []string{"javascript:alert(1)", "data:text/html,x", "https://x.example", "upi://pay?pa=a b", "UPI:\"x"} {
		if _, ok := safeAppURL(bad, true); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, ok := safeAppURL("phonepe://pay?pa=m@bank", false); !ok {
		t.Fatal("app scheme rejected")
	}
	if _, ok := safeAppURL("phonepe://pay", true); ok {
		t.Fatal("app scheme accepted where upi: is required")
	}
	if _, ok := safeRedirect(&sdk.RedirectAction{URL: "http://localhost:8080/sandbox/3ds/x"}, "test"); !ok {
		t.Fatal("sandbox redirect rejected in test")
	}
	for _, bad := range []string{"http://bank.example/x", "javascript:alert(1)", "https://user:pw@bank.example/", "/relative"} {
		if _, ok := safeRedirect(&sdk.RedirectAction{URL: bad}, "live"); ok {
			t.Errorf("redirect %q accepted", bad)
		}
	}
	got := returnWith("https://shop.example/r?a=1", "live", "cs_1", &payments.Object{ID: "pay_1"}, "complete")
	if got != "https://shop.example/r?a=1&checkout_session_id=cs_1&payment_id=pay_1&status=complete" {
		t.Fatalf("returnWith = %s", got)
	}
	if returnWith("http://shop.example/r", "live", "cs_1", nil, "") != "" {
		t.Fatal("unsafe return URL kept")
	}
}

func TestMethodViews(t *testing.T) {
	el := []EligibleMethod{
		{Type: "upi", Flows: []string{"intent", "qr", "collect"}},
		{Type: "card", Flows: []string{}},
		{Type: "netbanking", Banks: []Bank{{Code: "HDFC", Name: "HDFC Bank", Available: true}, {Code: "SBIN", Name: "State Bank of India"}}},
		{Type: "wallet", Providers: []string{"paytm", "phonepe"}},
		{Type: "international_apm"},
	}
	mv := methodViews(el, formSel{Method: "netbanking", Bank: "HDFC"})
	if len(mv) != 4 {
		t.Fatalf("international_apm must not be offered on the hosted page: %+v", mv)
	}
	if mv[0].Checked || !mv[2].Checked || !mv[2].Banks[0].Selected {
		t.Fatalf("selection lost: %+v", mv)
	}
	if !mv[0].ShowVPA || len(mv[0].UPIFlows) != 3 || !mv[0].UPIFlows[0].Checked {
		t.Fatalf("upi options: %+v", mv[0])
	}
	if mv[1].HasOptions {
		t.Fatal("card has no options")
	}
	if len(mv[3].Providers) != 2 || mv[3].Providers[1].Label != "PhonePe" || mv[3].Providers[0].Name != "provider_wallet" {
		t.Fatalf("wallet providers: %+v", mv[3].Providers)
	}
	if mv := methodViews(el, formSel{}); !mv[0].Checked {
		t.Fatal("first method must be preselected")
	}
	pm := methodFromForm(formSel{Method: "upi", Flow: "collect", VPA: " a@b "})
	if pm.UPI.Flow != "collect" || pm.UPI.VPA != "a@b" {
		t.Fatalf("collect: %+v", pm.UPI)
	}
	if pm := methodFromForm(formSel{Method: "upi", Flow: "intent", VPA: "a@b"}); pm.UPI.VPA != "" {
		t.Fatal("VPA sent for intent")
	}
	if pm := methodFromForm(formSel{Method: "card"}); !pm.Card.ProviderHosted {
		t.Fatal("card must be provider hosted")
	}
}

func TestResolveMethod(t *testing.T) {
	cs := &session{AllowedMethods: []string{"upi", "card", "netbanking", "wallet"}}
	el := []EligibleMethod{
		{Type: "upi", Flows: []string{"intent", "qr"}},
		{Type: "card", Flows: []string{}},
		{Type: "netbanking", Banks: []Bank{{Code: "HDFC", Name: "HDFC Bank", Available: true}, {Code: "SBIN", Name: "SBI"}}},
		{Type: "wallet", Providers: []string{"paytm"}},
	}
	pm := &sdk.PaymentMethod{Type: sdk.MethodUPI}
	if err := resolveMethod(cs, el, pm); err != nil || pm.UPI.Flow != "intent" {
		t.Fatalf("upi default flow: %v %+v", err, pm.UPI)
	}
	pm = &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: "a@b"}}
	if err := resolveMethod(cs, el, pm); err == nil {
		t.Fatal("collect accepted although not eligible")
	}
	pm = &sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{Token: "pmt_x"}}
	if err := resolveMethod(cs, el, pm); err == nil {
		t.Fatal("saved card accepted from checkout")
	}
	pm = &sdk.PaymentMethod{Type: sdk.MethodNetbanking, Netbanking: &sdk.NetbankingMethod{BankCode: "SBIN"}}
	if err := resolveMethod(cs, el, pm); err == nil {
		t.Fatal("unavailable bank accepted")
	}
	pm = &sdk.PaymentMethod{Type: sdk.MethodWallet}
	if err := resolveMethod(cs, el, pm); err != nil || pm.Wallet.Provider != "paytm" {
		t.Fatalf("wallet default provider: %v %+v", err, pm.Wallet)
	}
	pm = &sdk.PaymentMethod{Type: sdk.MethodEMI, EMI: &sdk.EMIMethod{Kind: "card"}}
	if err := resolveMethod(cs, el, pm); err == nil {
		t.Fatal("method outside allowed_methods accepted")
	}
}

func TestParseMethod(t *testing.T) {
	pm, err := parseMethod([]byte(`"upi"`))
	if err != nil || pm.Type != sdk.MethodUPI {
		t.Fatalf("shorthand: %v %+v", err, pm)
	}
	pm, err = parseMethod([]byte(`{"type":"netbanking","netbanking":{"bank_code":"HDFC"}}`))
	if err != nil || pm.Netbanking.BankCode != "HDFC" {
		t.Fatalf("object: %v %+v", err, pm)
	}
	if _, err := parseMethod([]byte(`{"type":"upi","unknown":1}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := parseMethod(nil); err == nil {
		t.Fatal("missing method accepted")
	}
}

// testService is a Service with only what page rendering needs.
func testService() *Service {
	return &Service{baseURL: "https://pay.example/pm", log: slog.New(slog.NewTextHandler(io.Discard, nil)), https: true}
}

var scriptRe = regexp.MustCompile(`<script nonce="([^"]+)" src="/pm/checkout/assets/page\.js\?v=[0-9a-f]{16}" defer></script>`)

func TestPageEscapingAndCSP(t *testing.T) {
	s := testService()
	evil := `"><script>alert(1)</script>`
	v := s.newView(nil, "en-IN", "test")
	v.Merchant, v.MerchantOr = evil, evil
	v.Amount, v.OrderID, v.Description, v.Alert = "₹500.00", evil, evil, evil
	v.State = "methods"
	v.FormAction, v.ClientSecret = "/pm/checkout/cs_1/pay", "cs_1_secret_"+evil
	v.ReturnURL = "javascript:alert(1)"
	v.PrimaryColor = "red;}</style><script>alert(1)</script>"
	v.Methods = methodViews([]EligibleMethod{{Type: "upi", Flows: []string{"intent", "collect"}},
		{Type: "wallet", Providers: []string{evil, "paytm"}}}, formSel{VPA: evil, Method: "upi"})
	w := httptest.NewRecorder()
	s.renderPage(w, v)
	body := w.Body.String()
	if strings.Contains(body, "<script>alert(1)</script>") || strings.Contains(body, `"><script`) {
		t.Fatalf("unescaped input in page:\n%s", body)
	}
	if strings.Contains(body, `href="javascript:`) {
		t.Fatal("javascript: URL rendered")
	}
	m := scriptRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("script tag missing:\n%s", body)
	}
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'nonce-"+m[1]+"'") || !strings.Contains(csp, "default-src 'none'") ||
		!strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("CSP %q", csp)
	}
	if strings.Count(body, "<script") != 1 {
		t.Fatal("inline script present")
	}
	for k, want := range map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "strict-origin", "X-Frame-Options": "DENY",
		"X-Content-Type-Options": "nosniff", "Strict-Transport-Security": "max-age=63072000; includeSubDomains"} {
		if got := w.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	for _, want := range []string{`lang="en-IN"`, `<label for="pm-m-upi">UPI</label>`, `<label for="pm-vpa">`, `role="alert"`,
		`Test mode`, `class="pm-skip" href="#pm-main"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	// Every form control has a label.
	for _, id := range regexp.MustCompile(`<input type="radio"[^>]* id="([^"]+)"`).FindAllStringSubmatch(body, -1) {
		if !strings.Contains(body, `for="`+id[1]+`"`) {
			t.Errorf("input %s has no label", id[1])
		}
	}
}

func TestPageNonceUnique(t *testing.T) {
	s := testService()
	a, b := s.newView(nil, "", "live"), s.newView(nil, "", "live")
	if a.Nonce == b.Nonce || len(a.Nonce) < 22 {
		t.Fatalf("nonces %q %q", a.Nonce, b.Nonce)
	}
	if a.Lang != "en" || a.TestMode {
		t.Fatalf("defaults %+v", a)
	}
	if s.newView(nil, "hi-IN", "live").Lang != "en" {
		t.Fatal("untranslated locale must render as en")
	}
}

func TestActionViewUPI(t *testing.T) {
	s := testService()
	v := s.newView(nil, "", "live")
	v.Amount = "₹500.00"
	p := &payments.Object{ID: "pay_1", Status: "requires_customer_action", ExpiresAt: stamp.At(time.Date(2026, 1, 2, 10, 4, 0, 0, time.UTC)),
		NextAction: &sdk.NextAction{Type: sdk.NextActionUPIIntent, UPIIntent: &sdk.UPIIntentAction{
			IntentURL:       "upi://pay?pa=merchant@bank&pn=Shop&am=500.00&cu=INR&tr=pay_1",
			AppSpecificURLs: map[string]string{"phonepe": "phonepe://pay?pa=merchant@bank", "evil": "javascript:alert(1)"}}}}
	s.actionView(v, nil, p, "live", "")
	if v.State != "action" || v.Root.Poll != "fast" || v.Root.ActionRef != "upi_intent" {
		t.Fatalf("state %+v", v.Root)
	}
	if v.Action.QR == nil || len(v.Action.AppLinks) != 1 || v.Action.ExpiresText != "10:04 AM UTC" {
		t.Fatalf("action %+v", v.Action)
	}
	w := httptest.NewRecorder()
	s.renderPage(w, v)
	body := w.Body.String()
	if !strings.Contains(body, `href="upi://pay?pa=merchant@bank&amp;pn=Shop`) {
		t.Fatalf("intent link missing:\n%s", body)
	}
	if strings.Contains(body, "javascript:") || !strings.Contains(body, `<svg class="pm-qr-svg"`) || !strings.Contains(body, `role="img"`) {
		t.Fatalf("qr/app links wrong:\n%s", body)
	}

	// POST redirect: form-action allows the provider and the hosts it redirects to.
	v = s.newView(nil, "", "live")
	p.NextAction = &sdk.NextAction{Type: sdk.NextActionRedirect, Redirect: &sdk.RedirectAction{URL: "https://bank.example/acs", Method: "POST",
		FormFields: map[string]string{"PaReq": `"><x`}}}
	s.actionView(v, nil, p, "live", "")
	w = httptest.NewRecorder()
	s.renderPage(w, v)
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "form-action 'self' https:;") {
		t.Fatalf("csp %q", w.Header().Get("Content-Security-Policy"))
	}
	if !strings.Contains(w.Body.String(), `name="PaReq" value="&#34;&gt;&lt;x"`) {
		t.Fatalf("form field:\n%s", w.Body.String())
	}
}

// TestActionViewSandboxSimulator: in test mode the hosted page links to the sandbox simulator
// that the sandbox adapter offers as its "sandbox" app link, as a path on this server only.
func TestActionViewSandboxSimulator(t *testing.T) {
	const sim = "/sandbox/upi/sbx_pay_0123456789abcdef"
	page := func(env, link string) (*pageView, string) {
		s := testService()
		v := s.newView(nil, "", env)
		v.Amount = "₹2,500.00"
		p := &payments.Object{ID: "pay_1", Status: "requires_customer_action", ExpiresAt: stamp.At(time.Date(2026, 1, 2, 10, 4, 0, 0, time.UTC)),
			NextAction: &sdk.NextAction{Type: sdk.NextActionUPIIntent, UPIIntent: &sdk.UPIIntentAction{
				IntentURL: "upi://pay?pa=merchant@sandbox&am=2500.00&cu=INR&tr=sbx_pay_0123456789abcdef", AppSpecificURLs: map[string]string{"sandbox": link}}}}
		s.actionView(v, nil, p, env, "")
		w := httptest.NewRecorder()
		s.renderPage(w, v)
		return v, w.Body.String()
	}
	v, body := page("test", "http://localhost:8080"+sim)
	if v.Action.Simulator != sim || !strings.Contains(body, `href="`+sim+`"`) || !strings.Contains(body, "Open the sandbox simulator") {
		t.Fatalf("test mode: simulator %q\n%s", v.Action.Simulator, body)
	}
	if len(v.Action.AppLinks) != 0 {
		t.Fatalf("an http link must never be rendered as a UPI app: %+v", v.Action.AppLinks)
	}
	if v, body := page("live", "https://pay.example.com"+sim); v.Action.Simulator != "" || strings.Contains(body, "/sandbox/") {
		t.Fatalf("live mode shows the simulator:\n%s", body)
	}
	for _, bad := range []string{
		"", "javascript:alert(1)", "upi://pay?pa=x", "/sandbox/upi/sbx_pay_0123456789abcdef",
		"https://evil.example/phish", "https://localhost/sandbox/3ds/sbx_pay_0123456789abcdef",
		"https://localhost/sandbox/upi/sbx_pay_0123456789abcdef?next=https://evil.example",
		"https://user:pw@localhost/sandbox/upi/sbx_pay_0123456789abcdef",
		"https://localhost/sandbox/upi/sbx_pay_0123456789abcdef#x", "https://localhost/sandbox/upi/../../admin",
	} {
		if got := sandboxSimulatorPath(bad); got != "" {
			t.Errorf("sandboxSimulatorPath(%q) = %q, want empty", bad, got)
		}
	}
}

// TestActionViewSandboxQRSimulator: a QR has no app links, so the simulator page comes from the
// sandbox's own UPI payload; without it a test QR payment could not be approved in a browser.
func TestActionViewSandboxQRSimulator(t *testing.T) {
	const sim = "/sandbox/upi/sbx_pay_0123456789abcdef"
	const payload = "upi://pay?am=2500.00&cu=INR&pa=merchant%40sandbox&pn=PayMesh+Sandbox&tr=sbx_pay_0123456789abcdef"
	page := func(env, qr string) string {
		s := testService()
		v := s.newView(nil, "", env)
		v.Amount = "₹2,500.00"
		p := &payments.Object{ID: "pay_1", Status: "requires_customer_action",
			NextAction: &sdk.NextAction{Type: sdk.NextActionUPIQR, UPIQR: &sdk.UPIQRAction{QRPayload: qr}}}
		s.actionView(v, nil, p, env, "")
		w := httptest.NewRecorder()
		s.renderPage(w, v)
		return w.Body.String()
	}
	if body := page("test", payload); !strings.Contains(body, `href="`+sim+`"`) || !strings.Contains(body, "Open the sandbox simulator") {
		t.Fatalf("test mode QR has no simulator link:\n%s", body)
	}
	if body := page("live", payload); strings.Contains(body, "/sandbox/") {
		t.Fatalf("live mode shows the simulator:\n%s", body)
	}
	for _, other := range []string{
		"upi://pay?pa=shop%40okbank&tr=sbx_pay_0123456789abcdef", "upi://pay?pa=merchant%40sandbox&tr=../../admin",
		"https://pay?pa=merchant%40sandbox&tr=sbx_pay_0123456789abcdef", "",
	} {
		if got := sandboxQRSimulatorPath(other); got != "" {
			t.Errorf("sandboxQRSimulatorPath(%q) = %q, want empty", other, got)
		}
	}
}

func TestAssets(t *testing.T) {
	h := assetHandler()
	mux := http.NewServeMux()
	mux.Handle("GET /checkout/assets/{file}", h)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/checkout/assets/page.js?v="+assets["page.js"].ver, nil))
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") ||
		!strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("js: %d %v", w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/checkout/assets/page.css", nil))
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("css: %d %v", w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/checkout/assets/missing.js", nil))
	if w.Code != 404 {
		t.Fatalf("missing: %d", w.Code)
	}
	// No third-party URL in any asset (14.4).
	for name, a := range assets {
		if regexp.MustCompile(`https?://`).Match(a.body) {
			t.Errorf("%s references an absolute URL", name)
		}
	}
}

func TestFailureTextNeverRevealsRisk(t *testing.T) {
	if txt := failureText("risk_blocked"); strings.Contains(strings.ToLower(txt), "risk") || strings.Contains(strings.ToLower(txt), "fraud") {
		t.Fatalf("risk revealed: %s", txt)
	}
}
