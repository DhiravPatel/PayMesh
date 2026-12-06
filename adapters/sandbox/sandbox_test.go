package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Database-backed behaviour (scenarios, clock, simulated webhooks) is exercised end to end by
// internal/payments' integration tests; these tests cover the pure parts.

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

const secret = "whsec_test_0123456789abcdef0123456789"

func conn(env sdk.Environment, settings map[string]string) (sdk.Connection, *testkit.FakeClock) {
	clk := testkit.NewFakeClock(t0)
	return testkit.Conn(env, map[string]string{credWebhookSecret: secret}, settings, nil, clk), clk
}

func TestManifestValid(t *testing.T) {
	m := New(Config{}).Manifest()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if m.LiveAllowed == nil || *m.LiveAllowed {
		t.Fatal("the sandbox must never be allowed on live connections")
	}
	if m.WebhookCredential() != credWebhookSecret {
		t.Fatalf("webhook credential %q", m.WebhookCredential())
	}
}

func TestCapabilitiesMatchInterfaces(t *testing.T) {
	a := New(Config{})
	c, _ := conn(sdk.EnvTest, nil)
	caps, err := a.Capabilities(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if err := sdk.CheckInterfaces(a, caps); err != nil {
		t.Fatal(err)
	}
	weak, _ := conn(sdk.EnvTest, map[string]string{"sandbox_profile": `{"idempotency":"weak","status_by_reference":false}`})
	caps, _ = a.Capabilities(context.Background(), weak)
	if caps.Idempotency.CreatePayment != sdk.IdempotencyStrength("weak") || caps.Status.ByProviderReference {
		t.Fatalf("profile not reflected: %+v %+v", caps.Idempotency, caps.Status)
	}
}

func TestLiveRejected(t *testing.T) {
	a := New(Config{})
	live, _ := conn(sdk.EnvLive, nil)
	if err := a.ValidateCredentials(context.Background(), live); err == nil {
		t.Fatal("live connection accepted")
	}
	if _, err := a.CreatePayment(context.Background(), live, sdk.CreatePaymentRequest{ProviderReference: "att_1"}); err == nil {
		t.Fatal("live create accepted")
	}
}

func TestValidateCredentials(t *testing.T) {
	a := New(Config{})
	ok, _ := conn(sdk.EnvTest, nil)
	if err := a.ValidateCredentials(context.Background(), ok); err != nil {
		t.Fatal(err)
	}
	none := testkit.Conn(sdk.EnvTest, nil, nil, nil, testkit.NewFakeClock(t0))
	if err := a.ValidateCredentials(context.Background(), none); err == nil {
		t.Fatal("missing webhook secret accepted")
	}
	bad, _ := conn(sdk.EnvTest, map[string]string{"sandbox_profile": `{"error_rate_5xx": 2}`})
	if err := a.ValidateCredentials(context.Background(), bad); err == nil {
		t.Fatal("invalid profile accepted")
	}
}

func TestParseProfile(t *testing.T) {
	p, err := ParseProfile(`{"webhook_delay":"2s..10s","visibility_delay":"5s","idempotency":"none","webhook_duplicate_rate":0.5}`)
	if err != nil {
		t.Fatal(err)
	}
	if p.WebhookDelayMin != 2*time.Second || p.WebhookDelayMax != 10*time.Second || p.VisibilityDelay != 5*time.Second ||
		p.Idempotency != "none" || p.WebhookDuplicateRate != 0.5 {
		t.Fatalf("%+v", p)
	}
	for i := range 50 {
		d := p.webhookDelay(strconv.Itoa(i))
		if d < p.WebhookDelayMin || d > p.WebhookDelayMax {
			t.Fatalf("delay %v out of range", d)
		}
	}
	for _, bad := range []string{`{"idempotency":"maybe"}`, `{"webhook_delay":"10s..2s"}`, `{"visibility_delay":"-1s"}`,
		`{"webhook_reorder_rate":-0.1}`, `not json`} {
		if _, err := ParseProfile(bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	d, err := ParseProfile("")
	if err != nil || d.Idempotency != "strong" || !d.byReference() {
		t.Fatalf("defaults %+v %v", d, err)
	}
}

func TestScenarioSelection(t *testing.T) {
	cases := []struct {
		header string
		amount int64
		want   string
	}{
		{"", 10001, "01"}, {"", 50000, "00"}, {"", 12345, "45"}, {"decline", 50000, "01"},
		{"timeout_after_accept_success", 1, "06"}, {"7", 50000, "07"}, {"instant_success", 10001, "IS"},
		{"unknown_name", 10002, "02"}, {"100", 10003, "03"},
	}
	for _, c := range cases {
		if got := scenarioFor(c.header, c.amount); got != c.want {
			t.Errorf("scenarioFor(%q, %d) = %s, want %s", c.header, c.amount, got, c.want)
		}
	}
	if len(Scenarios()) != len(scenarioNames) {
		t.Fatal("Scenarios must list every named scenario")
	}
}

func TestFracDeterministic(t *testing.T) {
	if frac("a", "b") != frac("a", "b") {
		t.Fatal("frac not deterministic")
	}
	if frac("a", "b") == frac("ab", "") {
		t.Fatal("frac parts not separated")
	}
}

func signed(body []byte, ts time.Time, key string) sdk.WebhookInput {
	s := strconv.FormatInt(ts.Unix(), 10)
	h := http.Header{}
	h.Set(HeaderTimestamp, s)
	h.Set(HeaderSignature, Sign([]byte(key), s, body))
	return sdk.WebhookInput{RawBody: body, Headers: h, ReceivedAt: ts}
}

func paymentEvent(status string) []byte {
	b, _ := json.Marshal(event{ID: "sbxevt_1", Type: "payment." + status, Created: t0.Unix(), Data: eventData{
		Object: "payment", ID: "sbx_pay_1", Reference: "att_1", AttemptID: "att_1", Amount: 50000, Currency: "INR",
		Status: status, Sequence: 3, Captured: 50000, UTR: "123456789012", VPAMasked: "s*****@okbank", Fee: 1000, Tax: 180,
		ObservedAt: t0.Format(time.RFC3339Nano)}})
	return b
}

func TestWebhookVerifyAndParse(t *testing.T) {
	a := New(Config{})
	c, clk := conn(sdk.EnvTest, nil)
	ctx := context.Background()
	body := paymentEvent("succeeded")

	v, err := a.VerifyWebhook(ctx, c, signed(body, t0, secret))
	if err != nil {
		t.Fatal(err)
	}
	if v.DedupeKey != "sbxevt_1" || v.EventType != "payment.succeeded" {
		t.Fatalf("%+v", v)
	}
	obs, err := a.ParseWebhook(ctx, c, v)
	if err != nil {
		t.Fatal(err)
	}
	if len(obs) != 1 || obs[0].Kind != sdk.ObsPayment || obs[0].Payment == nil {
		t.Fatalf("%+v", obs)
	}
	p := obs[0].Payment
	if p.State != sdk.AttemptSucceeded || p.AmountCaptured != 50000 || p.Sequence != 3 || p.ProviderFee == nil ||
		p.ProviderFee.Amount != 1000 || p.Source != sdk.SourceWebhook || obs[0].PaymentRef.AttemptID != "att_1" {
		t.Fatalf("%+v", p)
	}

	// Wrong secret, tampered body, missing headers, stale timestamp.
	if _, err := a.VerifyWebhook(ctx, c, signed(body, t0, "other")); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("wrong secret: %v", err)
	}
	in := signed(body, t0, secret)
	in.RawBody = paymentEvent("failed")
	if _, err := a.VerifyWebhook(ctx, c, in); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("tampered: %v", err)
	}
	if _, err := a.VerifyWebhook(ctx, c, sdk.WebhookInput{RawBody: body, Headers: http.Header{}}); err == nil {
		t.Fatal("unsigned accepted")
	}
	clk.Advance(10 * time.Minute)
	if _, err := a.VerifyWebhook(ctx, c, signed(body, t0, secret)); err == nil {
		t.Fatal("replayed webhook accepted outside the window")
	}
	// Rotation: several signatures, one valid.
	in = signed(body, clk.Now(), secret)
	in.Headers.Set(HeaderSignature, "v1=00,"+in.Headers.Get(HeaderSignature))
	if _, err := a.VerifyWebhook(ctx, c, in); err != nil {
		t.Fatalf("multi-signature: %v", err)
	}
}

func TestParseUnknownStateIgnored(t *testing.T) {
	a := New(Config{})
	c, _ := conn(sdk.EnvTest, nil)
	obs, err := a.ParseWebhook(context.Background(), c, sdk.VerifiedWebhook{RawBody: paymentEvent("teleported")})
	if err != nil {
		t.Fatal(err)
	}
	if len(obs) != 1 || !obs[0].Ignored {
		t.Fatalf("%+v", obs)
	}
	obs, err = a.ParseWebhook(context.Background(), c, sdk.VerifiedWebhook{RawBody: []byte(`{"id":"x","type":"ping","data":{"object":"ping"}}`)})
	if err != nil || len(obs) != 1 || !obs[0].Ignored {
		t.Fatalf("%+v %v", obs, err)
	}
	if _, err := a.ParseWebhook(context.Background(), c, sdk.VerifiedWebhook{RawBody: []byte(`{`)}); err == nil {
		t.Fatal("malformed body accepted")
	}
}

func TestStoreNotConfigured(t *testing.T) {
	a := New(Config{})
	c, _ := conn(sdk.EnvTest, nil)
	_, err := a.CreatePayment(context.Background(), c, sdk.CreatePaymentRequest{ProviderReference: "att_1",
		Amount: sdk.Money{Amount: 50000, Currency: "INR"}, Method: sdk.PaymentMethod{Type: sdk.MethodUPI}})
	var ae *sdk.AdapterError
	if !errors.As(err, &ae) || !ae.NotProcessed {
		t.Fatalf("want a not-processed adapter error, got %v", err)
	}
}
