package adapterplugin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// rawPlugin is a hostile plugin: it answers GetInfo with manifest and every other method with
// what answer returns for it, verbatim.
func rawPlugin(t *testing.T, manifest string, answer func(method string) string) *Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "pm-r31-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	ln, err := ListenUnix(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		method := strings.TrimPrefix(r.URL.Path, PathPrefix)
		if method == MethodGetInfo {
			b, _ := json.Marshal(map[string]any{"result": map[string]any{"manifest": manifest,
				"implements": []string{"MandateProvider"}}})
			_, _ = w.Write(b)
			return
		}
		_, _ = io.WriteString(w, answer(method))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, err := Dial(context.Background(), Endpoint{Socket: sock, Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Defect: a plugin could stamp its observations with the core's own sources. "manual" is what a
// merchant's or operator's action carries, and the core trusts it more than a provider report:
// internal/payments/mandates.go applyMandate ignores a provider's "active" for a mandate the
// merchant paused unless the source is manual, and then clears PausedByMerchant. A plugin that
// answers GetMandate (or a webhook) with source "manual" resumed a merchant-paused mandate.
func TestReview31PluginCannotClaimCoreSources(t *testing.T) {
	c := rawPlugin(t, testManifest, func(method string) string {
		switch method {
		case MethodGetMandate:
			return `{"result":{"state":"active","source":"manual"}}`
		case MethodCreatePayment:
			return `{"result":{"state":"succeeded","source":"reconciliation"}}`
		case MethodCreateRefund:
			return `{"result":{"state":"succeeded","source":"made_up"}}`
		case MethodParseWebhook:
			return `{"result":{"observations":[{"kind":"mandate","mandate":{"state":"active","source":"manual"}},
				{"kind":"payment","payment":{"state":"succeeded","source":"webhook"}}]}}`
		}
		return `{"result":{}}`
	})
	ctx := context.Background()
	m, err := c.GetMandate(ctx, testConn(), sdk.MandateRef{ProviderMandateID: "m_1"})
	if err != nil || m.State != sdk.MandateActive {
		t.Fatalf("GetMandate: %+v %v", m, err)
	}
	if m.Source == sdk.SourceManual {
		t.Fatal("a plugin's mandate observation must not carry the source manual")
	}
	p, err := c.CreatePayment(ctx, testConn(), sdk.CreatePaymentRequest{OperationID: "op_1"})
	if err != nil || p.Source == sdk.SourceReconciliation {
		t.Fatalf("a plugin's payment observation must not carry the source reconciliation: %+v %v", p, err)
	}
	r, err := c.CreateRefund(ctx, testConn(), sdk.CreateRefundRequest{OperationID: "op_2"})
	if err != nil || r.Source != "" {
		t.Fatalf("an unknown source is cleared: %+v %v", r, err)
	}
	obs, err := c.ParseWebhook(ctx, testConn(), sdk.VerifiedWebhook{})
	if err != nil || len(obs) != 2 {
		t.Fatalf("ParseWebhook: %+v %v", obs, err)
	}
	if obs[0].Mandate.Source == sdk.SourceManual {
		t.Fatal("observations of a webhook must not carry the source manual")
	}
	if obs[1].Payment.Source != sdk.SourceWebhook {
		t.Fatalf("a provider source is kept: %+v", obs[1].Payment)
	}
}

// Defect: the core waits as long as an adapter manifest's deadline for create_payment,
// get_payment, create_refund and validate_credentials (internal/payments/send.go prepare,
// observe.go, refunds.go). A plugin manifest of "create_payment: 1000h" made the core hold a
// payment request, a job worker and the call for 1000 hours while the plugin did not answer
// (health checks still pass), instead of the default 10 s.
func TestReview31ManifestDeadlinesAreCapped(t *testing.T) {
	manifest := testManifest + "deadlines:\n  create_payment: 1000h\n  get_payment: 5s\n"
	c := rawPlugin(t, manifest, func(string) string { return `{"result":{}}` })
	if d := c.Manifest().Deadline("create_payment", 10*time.Second); d > MaxDeadline {
		t.Fatalf("a plugin's manifest makes the core wait %s for create_payment (at most %s)", d, MaxDeadline)
	}
	if d := c.Manifest().Deadline("get_payment", 10*time.Second); d != 5*time.Second {
		t.Fatalf("a short deadline is kept: %s", d)
	}
}

// Defect: FromWire took a plugin's error message and provider code whole (a Go plugin's ToWire
// bounds the message, but another plugin need not). Up to 40 MiB of plugin text then reached
// the logs, the stored operation error, the health state shown in every gated call's error, and
// (the provider code) merchant-facing answers such as the credential check's issue message
// (internal/connections/validate.go) and failure.provider_code.
func TestReview31PluginErrorTextIsBounded(t *testing.T) {
	huge := strings.Repeat("é", 1<<20)
	c := rawPlugin(t, testManifest, func(string) string {
		b, _ := json.Marshal(map[string]any{"error": map[string]any{"class": "authentication", "reached_provider": "no",
			"message": huge, "provider_code": huge}})
		return string(b)
	})
	err := c.ValidateCredentials(context.Background(), testConn())
	ae := sdk.AsAdapterError(err)
	if ae.Class != sdk.ErrAuthentication {
		t.Fatalf("class: %v", err)
	}
	if n := len(err.Error()); n > 2*maxMessage {
		t.Fatalf("the plugin's message reaches the core whole: %d bytes", n)
	}
	if n := len(ae.ProviderCode); n > maxProviderCode {
		t.Fatalf("the plugin's provider code reaches the core whole: %d bytes", n)
	}
	if !utf8.ValidString(err.Error()) || !utf8.ValidString(ae.ProviderCode) {
		t.Fatal("shortening must not split a character")
	}
}

// Defect: a duration in milliseconds beyond what time.Duration holds wrapped around when
// decoded: 9223372036855 ms (about 292 years) became a negative duration, silently.
func TestReview31WireDurationOverflowIsRefused(t *testing.T) {
	var caps sdk.Capabilities
	err := Unmarshal([]byte(`{"status":{"visibility_delay_ms":9223372036855}}`), &caps)
	if err == nil && caps.Status.VisibilityDelay < 0 {
		t.Fatalf("an out-of-range duration decoded to %s", caps.Status.VisibilityDelay)
	}
	if err == nil {
		t.Fatal("an out-of-range duration must be refused")
	}
	if err := Unmarshal([]byte(`{"status":{"visibility_delay_ms":9223372036854}}`), &caps); err != nil || caps.Status.VisibilityDelay <= 0 {
		t.Fatalf("the largest duration still decodes: %v %s", err, caps.Status.VisibilityDelay)
	}
}

// Review 31 (follow-up): the failure text of a plugin's observations is stored and shown to
// merchants; it is bounded like the plugin's error text.
func TestReview31ObservationFailureTextIsBounded(t *testing.T) {
	long := strings.Repeat("é", 5000)
	obs := []sdk.Observation{{Payment: &sdk.PaymentObservation{Failure: &sdk.Failure{Code: sdk.FailCardDeclined, Message: long, ProviderCode: long}}}}
	sanitizeSources(reflect.ValueOf(&obs).Elem())
	f := obs[0].Payment.Failure
	if len(f.Message) > maxMessage || len(f.ProviderCode) > maxProviderCode || !utf8.ValidString(f.Message) || !utf8.ValidString(f.ProviderCode) {
		t.Fatalf("message %d bytes, provider code %d bytes", len(f.Message), len(f.ProviderCode))
	}
}

// Review 31 (follow-up): a manifest's credentials each cost a vault read per call, and a wildcard
// over a public suffix opens the egress proxy to most of the internet.
func TestReview31ManifestBounds(t *testing.T) {
	ok := sdk.Manifest{Code: "acme", EgressHosts: map[sdk.Environment][]string{sdk.EnvTest: {"*.api.acme.example", "acme.example"}}}
	if err := checkManifest(ok); err != nil {
		t.Fatal(err)
	}
	wide := ok
	wide.EgressHosts = map[sdk.Environment][]string{sdk.EnvLive: {"*.com"}}
	if err := checkManifest(wide); err == nil {
		t.Error("*.com accepted")
	}
	many := ok
	many.Credentials = make([]sdk.CredentialField, maxCredentials+1)
	if err := checkManifest(many); err == nil {
		t.Error("too many credentials accepted")
	}
	hosts := ok
	hosts.EgressHosts = map[sdk.Environment][]string{sdk.EnvTest: make([]string, maxEgressHosts+1)}
	if err := checkManifest(hosts); err == nil {
		t.Error("too many hosts accepted")
	}
}
