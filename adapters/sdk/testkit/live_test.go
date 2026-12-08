package testkit

import (
	"strings"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// The names the adapter development guide shows.
func TestLiveEnv(t *testing.T) {
	for name, want := range map[string]string{
		"key_id":         "PAYMESH_RAZORPAY_KEY_ID",
		"key_secret":     "PAYMESH_RAZORPAY_KEY_SECRET",
		"webhook_secret": "PAYMESH_RAZORPAY_WEBHOOK_SECRET",
	} {
		if got := LiveEnv("razorpay", name); got != want {
			t.Errorf("%s: got %s, want %s", name, got, want)
		}
	}
}

func TestLiveConfig(t *testing.T) {
	m := sdk.Manifest{Code: "acme", Credentials: []sdk.CredentialField{{Name: "key_id"}, {Name: "extra", Optional: true}},
		SettingsSchema: map[string]any{"properties": map[string]any{"account": map[string]any{}, "mode": map[string]any{}}}}
	config := func(env map[string]string) (map[string]string, map[string]string, string) {
		return liveConfig(m, func(k string) string { return env[k] })
	}
	creds, settings, problem := config(map[string]string{"PAYMESH_ACME_KEY_ID": "key_test_1", "PAYMESH_ACME_ACCOUNT": "a"})
	if problem != "" || len(creds) != 1 || creds["key_id"] != "key_test_1" || len(settings) != 1 || settings["account"] != "a" {
		t.Fatalf("%v %v %q", creds, settings, problem)
	}
	if _, _, problem := config(nil); !strings.Contains(problem, "PAYMESH_ACME_KEY_ID") {
		t.Fatalf("missing key: %q", problem)
	}
	if _, _, problem := config(map[string]string{"PAYMESH_ACME_KEY_ID": "key_live_1"}); !strings.Contains(problem, "live key") || strings.Contains(problem, "key_live_1") {
		t.Fatalf("live key: %q", problem)
	}
}
