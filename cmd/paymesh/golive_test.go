package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/golive"
)

func goLiveReport(status string, failed, warnings int) golive.Report {
	r := golive.Report{Object: "go_live_report", Status: status, Ready: failed == 0, Failed: failed, Warnings: warnings, Passed: 1,
		ChecklistURL: golive.ChecklistURL, Items: []golive.Item{
			{ID: "public_url", Group: "instance", Title: "Public address", Status: golive.Pass, Message: "Providers can reach it."},
			{ID: "connections_checked", Group: "providers", Title: "Connection check", Status: golive.Warn, Fix: "/providers",
				Message: "A live connection was enabled without passing its connection check.",
				Objects: []golive.Object{{ID: "conn_ok", Name: "Stripe", Status: golive.Pass}, {ID: "conn_new", Name: "Razorpay", Status: golive.Warn, Detail: "Still open: refund."}}},
			{ID: "future", Group: "billing", Title: "Something new", Status: golive.Fail, Message: "A newer server checks this."},
		}}
	return r
}

// A deploy pipeline can stop on the exit status: 3 when the account is not ready.
func TestGoLiveCommandExitStatus(t *testing.T) {
	var body []byte
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/admin/go_live" || r.Header.Get("Authorization") != "Bearer sk_live_cli" {
			t.Errorf("request: %s %s %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	for _, c := range []struct {
		name   string
		report golive.Report
		flags  []string
		want   int
	}{
		{"not ready", goLiveReport("not_ready", 1, 1), nil, 3},
		{"warnings", goLiveReport("ready_with_warnings", 0, 1), nil, 0},
		{"warnings, strict", goLiveReport("ready_with_warnings", 0, 1), []string{"--strict"}, 3},
		{"ready, strict", goLiveReport("ready", 0, 0), []string{"--strict", "--json"}, 0},
	} {
		body, _ = json.Marshal(c.report)
		args := append([]string{"go-live", "--api-base", srv.URL, "--api-key", "sk_live_cli"}, c.flags...)
		if got := run(args); got != c.want {
			t.Errorf("%s: exit %d, want %d", c.name, got, c.want)
		}
	}
	status, body = http.StatusForbidden, []byte(`{"error":{"code":"permission_denied","message":"the go-live report reads the live environment: use a live secret key or a dashboard session"}}`)
	if got := run([]string{"go-live", "--api-base", srv.URL, "--api-key", "sk_live_cli"}); got != 1 {
		t.Errorf("refused key: exit %d, want 1", got)
	}
	if got := run([]string{"go-live", "extra"}); got != 2 {
		t.Errorf("stray argument: exit %d, want 2", got)
	}
}

func TestGoLiveCommandOutput(t *testing.T) {
	var b bytes.Buffer
	r := goLiveReport("not_ready", 1, 1)
	printGoLive(&b, &r)
	out := b.String()
	for _, want := range []string{
		"Go-live report: NOT READY (1 must fix, 1 worth fixing, 1 ready)",
		"\nProviders\n  warn  Connection check: A live connection",
		"          - Razorpay (conn_new): Still open: refund.\n          fix in the dashboard: /providers",
		"\nThis server\n  ok    Public address: Providers can reach it.\n",
		"\nOther\n  FAIL  Something new",
		golive.ChecklistURL,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "conn_ok") || strings.Contains(out, "Operations") {
		t.Errorf("a passing object or an empty section is printed:\n%s", out)
	}
}

// doctor reports the server items of the go-live report, as warnings only.
func TestDoctorGoLiveChecks(t *testing.T) {
	u, _ := url.Parse("http://localhost:8080")
	c := &config.Config{PublicBaseURL: u, EnvironmentMode: "development", EmailTransport: "off", SandboxEnabled: true}
	got := map[string]bool{}
	goLiveChecks(c, func(name string, err error, warnOnly ...bool) {
		if len(warnOnly) == 0 || !warnOnly[0] {
			t.Errorf("%s fails doctor", name)
		}
		got[name] = err != nil
	})
	for _, name := range []string{"public address", "production mode", "email", "sandbox", "outside monitoring"} {
		if !got["ready for live payments: "+name] {
			t.Errorf("%s: no warning (%v)", name, got)
		}
	}
	u, _ = url.Parse("https://pay.example.com")
	c = &config.Config{PublicBaseURL: u, EnvironmentMode: "production", EmailTransport: "smtp", HeartbeatURL: "https://hc-ping.com/x"}
	goLiveChecks(c, func(name string, err error, _ ...bool) {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	})
}
