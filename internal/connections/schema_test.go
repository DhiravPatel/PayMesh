package connections

import (
	"encoding/json"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/routing"
)

func schemaFromYAMLLike() map[string]any {
	// The shape yaml.v3 produces for a manifest settings_schema.
	return map[string]any{
		"type":     "object",
		"required": []any{"merchant_account"},
		"properties": map[string]any{
			"merchant_account": map[string]any{"type": "string"},
			"capture_mode":     map[string]any{"enum": []any{"automatic", "manual"}},
			"upi_collect":      map[string]any{"type": "string", "enum": []any{"true", "false"}},
			"prefix":           map[string]any{"type": "string", "pattern": "^[a-z]+$"},
			"profile": map[string]any{"type": "object", "properties": map[string]any{
				"rate": map[string]any{"type": "number", "minimum": 0, "maximum": 1},
				"mode": map[string]any{"type": "string", "enum": []any{"none", "weak"}},
			}},
		},
	}
}

func codes(iss []issue) map[string]string {
	out := map[string]string{}
	for _, i := range iss {
		out[i.Path] = i.Code
	}
	return out
}

func TestValidateSettings(t *testing.T) {
	sc := schemaFromYAMLLike()
	ok := map[string]any{"merchant_account": "Acme", "capture_mode": "manual", "upi_collect": true,
		"profile": `{"rate":0.5,"mode":"weak"}`, "wallets": []any{"paytm"}, "settlement_days": 5.0, "recon_fee_tolerance": 100.0}
	if iss := validateSettings(sc, ok); len(iss) != 0 {
		t.Fatalf("valid settings rejected: %+v", iss)
	}
	bad := map[string]any{"capture_mode": "later", "upi_collect": "yes", "prefix": "ABC", "typo": 1,
		"profile": map[string]any{"rate": 2.0, "extra": true}, "wallets": "paytm",
		"settlement_days": 0.0, "recon_fee_tolerance_bps": "ten"}
	got := codes(validateSettings(sc, bad))
	want := map[string]string{
		"settings.merchant_account": "required", "settings.capture_mode": "invalid_value", "settings.upi_collect": "invalid_value",
		"settings.prefix": "invalid_value", "settings.typo": "unknown_setting", "settings.profile.rate": "out_of_range",
		"settings.profile.extra": "unknown_setting", "settings.wallets": "invalid_type",
		"settings.settlement_days": "out_of_range", "settings.recon_fee_tolerance_bps": "invalid_type",
	}
	for p, c := range want {
		if got[p] != c {
			t.Errorf("%s: got %q want %q (all: %v)", p, got[p], c, got)
		}
	}
	if providerSettings(map[string]any{"a": 1, "settlement_days": 3}) != providerSettings(map[string]any{"a": 1}) {
		t.Error("a reconciliation setting must not count as a provider change")
	}
	if iss := validateSettings(map[string]any{"type": "object", "additionalProperties": true}, map[string]any{"x": 1}); len(iss) != 0 {
		t.Fatalf("additionalProperties: true must accept unknown keys: %+v", iss)
	}
	if got := codes(validateSettings(sc, map[string]any{"merchant_account": "A", "profile": "not json"})); got["settings.profile"] != "invalid_type" {
		t.Fatalf("object setting given as a non-JSON string: %v", got)
	}
}

func TestParseEnabledMethods(t *testing.T) {
	m, iss := parseEnabledMethods(json.RawMessage(`["upi","card"]`))
	if len(iss) != 0 || len(m) != 2 || len(m["upi"]) != 0 {
		t.Fatalf("array form: %v %v", m, iss)
	}
	m, iss = parseEnabledMethods(json.RawMessage(`{"upi":["intent"],"card":null}`))
	if len(iss) != 0 || m["upi"][0] != "intent" || m["card"] == nil {
		t.Fatalf("object form: %v %v", m, iss)
	}
	if _, iss = parseEnabledMethods(json.RawMessage(`["upi","upi"]`)); len(iss) == 0 {
		t.Fatal("duplicate method accepted")
	}
	if _, iss = parseEnabledMethods(json.RawMessage(`"upi"`)); len(iss) == 0 {
		t.Fatal("string accepted")
	}
}

func TestCheckConfig(t *testing.T) {
	caps := sdk.Capabilities{Currencies: []string{"INR", "USD"}, Methods: []sdk.MethodCapability{
		{Type: sdk.MethodUPI, Flows: []string{"intent", "qr"}}, {Type: sdk.MethodCard, Flows: []string{"hosted"}}}}
	a := &registry.Adapter{Info: sdk.AdapterInfo{Code: "x"}}
	good := config{EnabledMethods: map[sdk.MethodType][]string{"upi": {"qr"}, "card": {}}, Currencies: []string{"inr"},
		Limits: map[sdk.MethodType]routing.AmountLimit{"upi": {MaxAmount: 100}}, Fees: []routing.FeeRule{{Method: "upi", PercentBPS: 100}}}
	if iss := checkConfig(a, caps, &good); len(iss) != 0 {
		t.Fatalf("good config rejected: %+v", iss)
	}
	if good.Currencies[0] != "INR" {
		t.Fatalf("currency not normalised: %v", good.Currencies)
	}
	bad := config{EnabledMethods: map[sdk.MethodType][]string{"upi": {"collect"}, "emi": {}, "bogus": {}},
		Currencies: []string{"EUR", "XX"}, Limits: map[sdk.MethodType]routing.AmountLimit{"card": {MinAmount: 10, MaxAmount: 5}},
		Fees: []routing.FeeRule{{PercentBPS: 20000}}}
	got := codes(checkConfig(a, caps, &bad))
	for p, c := range map[string]string{"enabled_methods.upi": "flow_not_supported", "enabled_methods.emi": "method_not_supported",
		"enabled_methods.bogus": "unknown_method", "currencies[0]": "currency_not_supported", "currencies[1]": "currency_invalid",
		"limits.card": "invalid_range", "fees[0]": "out_of_range"} {
		if got[p] != c {
			t.Errorf("%s: got %q want %q (all %v)", p, got[p], c, got)
		}
	}
}

func TestCheckCredentialFields(t *testing.T) {
	m := sdk.Manifest{Credentials: []sdk.CredentialField{{Name: "key_id", Fingerprint: true}, {Name: "key_secret", Secret: true},
		{Name: "extra", Optional: true}}}
	a := &registry.Adapter{Info: sdk.AdapterInfo{Code: "x"}, Manifest: &m}
	got := codes(checkCredentialFields(a, sdk.EnvTest, map[string]string{"key_id": "", "nope": "v"}, true))
	if got["credentials.key_id"] != "required" || got["credentials.nope"] != "unknown_credential" || got["credentials.key_secret"] != "required" {
		t.Fatalf("issues: %v", got)
	}
	if _, ok := got["credentials.extra"]; ok {
		t.Fatal("optional credential reported missing")
	}
	if iss := checkCredentialFields(a, sdk.EnvTest, map[string]string{"key_secret": "s"}, false); len(iss) != 0 {
		t.Fatalf("partial rotation rejected: %v", iss)
	}
	fp, ok := fingerprintOf(a, map[string]string{"key_id": "rzp_test_abc"})
	if !ok || fp != registry.Fingerprint("rzp_test_abc") || len(fp) != 8 {
		t.Fatalf("fingerprint %q %v", fp, ok)
	}
}

func TestCredentialFormats(t *testing.T) {
	m := sdk.Manifest{Credentials: []sdk.CredentialField{
		{Name: "key", Label: "Secret key", Secret: true, Prefixes: map[sdk.Environment][]string{sdk.EnvTest: {"sk_test_", "rk_test_"}, sdk.EnvLive: {"sk_live_"}}},
		{Name: "hook", Label: "Webhook secret", Secret: true, Webhook: true, AfterWebhook: true, Pattern: "^whsec_"}}}
	a := &registry.Adapter{Info: sdk.AdapterInfo{Code: "x"}, Manifest: &m}
	if iss := checkCredentialFields(a, sdk.EnvTest, map[string]string{"key": "rk_test_1"}, true); len(iss) != 0 {
		t.Fatalf("a webhook secret issued later must not be required: %v", iss)
	}
	for name, c := range map[string]struct {
		env   sdk.Environment
		creds map[string]string
		want  string
	}{
		"live key in test": {sdk.EnvTest, map[string]string{"key": "sk_live_SECRET"}, "Secret key is for the live environment, but this is a test connection"},
		"test key in live": {sdk.EnvLive, map[string]string{"key": "sk_test_SECRET"}, "Secret key is for the test environment, but this is a live connection"},
		"another key":      {sdk.EnvTest, map[string]string{"key": "SECRET"}, "Secret key must begin with sk_test_ or rk_test_"},
		"pasted line":      {sdk.EnvTest, map[string]string{"key": "sk_test_SECRET\n"}, "Secret key begins or ends with a space or line break"},
		"wrong format":     {sdk.EnvTest, map[string]string{"hook": "SECRET"}, "Webhook secret does not have the provider's format"},
	} {
		iss := checkCredentialFields(a, c.env, c.creds, false)
		if len(iss) != 1 || iss[0].Code != "invalid_format" || iss[0].Message != c.want {
			t.Errorf("%s: %+v", name, iss)
		}
	}
}
