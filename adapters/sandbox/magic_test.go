package sandbox

import (
	"reflect"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// TestMagicValueTable keeps the table of 12.2.2 / 12.2.3 consistent with the code that
// implements it: every payment code 00–22 is present once and has a header name, and every
// profile row names a setting ParseProfile understands.
func TestMagicValueTable(t *testing.T) {
	seen := map[string]bool{}
	codes := 0
	for _, v := range MagicValues() {
		k := v.Trigger + ":" + v.Value
		if seen[k] {
			t.Errorf("duplicate row %s", k)
		}
		seen[k] = true
		if v.Outcome == "" {
			t.Errorf("%s has no outcome", k)
		}
		switch v.Trigger {
		case TriggerAmount:
			codes++
			if v.Name == "" || scenarioFor(v.Name, 99) != v.Value || magic(250000+int64(codes-1)) != v.Value {
				t.Errorf("amount row %s: name %q does not select it (or rows are out of order)", v.Value, v.Name)
			}
		case TriggerScenario:
			if scenarioFor(v.Name, 1) != v.Value {
				t.Errorf("scenario row %s not selectable by name %q", v.Value, v.Name)
			}
		case TriggerVPA:
			if !strings.HasSuffix(v.Value, "@sandbox") {
				t.Errorf("vpa row %s", v.Value)
			}
		case TriggerRefundAmount, TriggerHeader:
		case TriggerProfile:
			sample, ok := profileSamples[v.Value]
			if !ok {
				t.Errorf("profile row %s has no sample in profileSamples", v.Value)
				continue
			}
			p, err := ParseProfile(sample)
			if err != nil {
				t.Errorf("profile row %s: %v", v.Value, err)
				continue
			}
			if reflect.DeepEqual(p, defaultProfile()) && v.Value != "idempotency=strong" {
				t.Errorf("profile row %s: sample %s changes nothing", v.Value, sample)
			}
		default:
			t.Errorf("unknown trigger %s", v.Trigger)
		}
	}
	if codes != 23 {
		t.Fatalf("%d payment amount codes, want 00..22", codes)
	}
	if len(Scenarios()) != codes+1 {
		t.Fatalf("named scenarios %d", len(Scenarios()))
	}
	// The returned table is a copy.
	MagicValues()[0].Value = "zz"
	if magicValues[0].Value != "00" {
		t.Fatal("MagicValues exposes the table")
	}
}

var profileSamples = map[string]string{
	"emulate":                   `{"emulate":"razorpay-like"}`,
	"emulate=razorpay-like":     `{"emulate":"razorpay-like"}`,
	"emulate=cashfree-like":     `{"emulate":"cashfree-like"}`,
	"emulate=stripe-like":       `{"emulate":"stripe-like"}`,
	"emulate=adyen-like":        `{"emulate":"adyen-like"}`,
	"emulate=payu-like":         `{"emulate":"payu-like"}`,
	"idempotency=none":          `{"idempotency":"none"}`,
	"idempotency=weak":          `{"idempotency":"weak"}`,
	"idempotency=strong":        `{"idempotency":"strong"}`,
	"status_by_reference=false": `{"status_by_reference":false}`,
	"visibility_delay":          `{"visibility_delay":"30s"}`,
	"webhook_delay":             `{"webhook_delay":"2s..10s"}`,
	"webhook_duplicate_rate":    `{"webhook_duplicate_rate":0.05}`,
	"webhook_reorder_rate":      `{"webhook_reorder_rate":0.02}`,
	"error_rate_5xx":            `{"error_rate_5xx":0.1}`,
	"latency_p50":               `{"latency_p50":"300ms"}`,
	"latency_p99":               `{"latency_p99":"2s"}`,
}

// TestMagicErrorsReach: the error-returning magic codes carry the reach semantics the
// failover procedure relies on (05 §5.3.2): 05 never reached the provider; 08 and 09 were
// answered by it and documented as not processed.
func TestMagicErrorsReach(t *testing.T) {
	a := New(Config{})
	c, _ := conn(sdk.EnvTest, nil)
	for code, want := range map[string]sdk.Reach{"05": sdk.ReachNo, "08": sdk.ReachYes} {
		_, err := a.CreatePayment(t.Context(), c, sdk.CreatePaymentRequest{ProviderReference: "att_" + code, Scenario: code,
			Amount: sdk.Money{Amount: 250000, Currency: "INR"}})
		ae := sdk.AsAdapterError(err)
		if ae == nil || ae.ReachedProvider != want || !ae.NotProcessed {
			t.Errorf("%s: %v, want reach %s and not processed", code, err, want)
		}
	}
	if ae := notProcessed(429, "rate_limited", 0, "x"); ae.ReachedProvider != sdk.ReachYes || !ae.NotProcessed {
		t.Fatalf("429: %+v", ae)
	}
	if ae := notProcessed(503, "x", 0, "x"); ae.ReachedProvider != sdk.ReachYes || ae.Class != sdk.ErrProviderUnavailable {
		t.Fatalf("503: %+v", ae)
	}
}

// TestMagic17AuthenticationRequired (12.2.2 code 17): a card create without 3DS data is an
// authentication_required soft decline; the same create with CreatePaymentRequest.RequestThreeDS
// (the core's 3DS re-attempt, 06 §6.9.5) or with browser_info returns a 3DS challenge redirect.
// The simulator "approve" step is exercised end to end by test/scenarios/magic-17-*.yaml.
func TestMagic17AuthenticationRequired(t *testing.T) {
	a := New(Config{BaseURL: "https://sbx.test"})
	c, _ := conn(sdk.EnvTest, nil)
	card := sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{Flow: "sdk"}}
	amt := sdk.Money{Amount: 250017, Currency: "INR"}
	sc := magic(amt.Amount)
	if sc != "17" {
		t.Fatalf("magic(%d) = %s", amt.Amount, sc)
	}
	soft := a.newPayment(c, t0, "att_a", amt, card, sdk.CaptureAutomatic, "https://r", time.Time{}, nil, false, "", sc)
	if soft.State != string(sdk.AttemptFailed) || soft.Data.FailureCode != string(sdk.FailAuthenticationRequired) || soft.Data.ThreeDS {
		t.Fatalf("without 3DS: state %s failure %s 3ds %v", soft.State, soft.Data.FailureCode, soft.Data.ThreeDS)
	}
	for name, o := range map[string]*object{
		"RequestThreeDS": a.newPayment(c, t0, "att_b", amt, card, sdk.CaptureAutomatic, "https://r", time.Time{}, nil, true, "", sc),
		"browser_info": a.newPayment(c, t0, "att_c", amt, card, sdk.CaptureAutomatic, "https://r", time.Time{},
			&sdk.BrowserInfo{UserAgent: "ua", AcceptHeader: "*/*"}, false, "", sc),
	} {
		obs := o.paymentObs(sdk.SourceSyncResponse, nil)
		if obs.State != sdk.AttemptRequiresAction || !o.Data.ThreeDS || obs.NextAction == nil ||
			obs.NextAction.Type != sdk.NextActionRedirect || obs.NextAction.Redirect.URL != "https://sbx.test/sandbox/3ds/"+o.ID {
			t.Fatalf("%s: want a 3DS challenge redirect, got state %s next %+v", name, obs.State, obs.NextAction)
		}
	}
}
