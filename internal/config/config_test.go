package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func valid() map[string]string {
	return map[string]string{
		"PAYMESH_DATABASE_URL":    "postgres://u:p@localhost/paymesh",
		"PAYMESH_PUBLIC_BASE_URL": "https://pay.example.com",
		"PAYMESH_MASTER_KEY_FILE": "/run/secrets/key",
		"PAYMESH_SECRET_PEPPER":   base64.StdEncoding.EncodeToString(make([]byte, 32)),
	}
}

func TestDefaults(t *testing.T) {
	_, err := Load(Options{File: "/nonexistent-but-explicit-is-error", Getenv: envOf(valid())})
	if err == nil {
		t.Fatal("explicit missing file must fail")
	}
	c, err := Load(Options{Getenv: envOf(valid())})
	if err != nil {
		t.Fatal(err)
	}
	if c.Mode != "all" || c.HTTPAddr != ":8080" || c.WebhookMaxAttempts != 9 || c.SandboxEnabled || !c.SessionSecureCookie ||
		c.IdempotencyRetention.Hours() != 720 || c.DatabaseMaxConns != 20 || c.WorkerConcurrency != 32 ||
		c.RateLimitStore != "memory" {
		t.Fatalf("defaults %+v", c)
	}
	if r := c.Redacted(); strings.Contains(r["DATABASE_URL"], ":p@") || r["SECRET_PEPPER"] != "[set]" || r["RATE_LIMIT_STORE"] != "memory" {
		t.Fatalf("redaction %v", r)
	}
}

// TestLocalAndPresetDefaults: Defaults and Local fill in only what is not configured, so a
// configuration file that says production is never overridden by the sandbox's defaults.
func TestLocalAndPresetDefaults(t *testing.T) {
	e := map[string]string{"HOME": "/home/dev", "PAYMESH_DATABASE_URL": "postgres://u:p@localhost/paymesh", "PAYMESH_HTTP_ADDR": "127.0.0.1:8099"}
	o := Options{Getenv: envOf(e), Local: true, Defaults: map[string]string{"ENVIRONMENT_MODE": "development"}}
	c, err := Load(o)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Development() || c.BaseURL() != "http://localhost:8099" || c.MasterKeyFile != "/home/dev/.paymesh/master.key" || c.DataDir != "/home/dev/.paymesh" {
		t.Fatalf("local defaults: mode %s, base %s, key %s, data %s", c.EnvironmentMode, c.BaseURL(), c.MasterKeyFile, c.DataDir)
	}
	o.File = filepath.Join(t.TempDir(), "paymesh.yaml")
	if err := os.WriteFile(o.File, []byte("environment_mode: production\nmaster_key_file: /etc/key\n"+
		"public_base_url: https://pay.example.com\nsecret_pepper: "+valid()["PAYMESH_SECRET_PEPPER"]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err = Load(o); err != nil {
		t.Fatal(err)
	}
	if c.Development() || c.MasterKeyFile != "/etc/key" || c.BaseURL() != "https://pay.example.com" {
		t.Fatalf("the file must win over defaults: %+v", c)
	}
}

func TestFailClosed(t *testing.T) {
	e := valid()
	delete(e, "PAYMESH_SECRET_PEPPER")
	e["PAYMESH_IDEMPOTENCY_RETENTION"] = "24h"
	e["PAYMESH_KEK_PROVIDER"] = "nope"
	e["PAYMESH_TRUSTED_PROXIES"] = "10.0.0.0/8, bogus"
	e["PAYMESH_PUBLIC_BASE_URL"] = "http://pay.example.com"
	e["PAYMESH_RATE_LIMIT_STORE"] = "redis"
	_, err := Load(Options{Getenv: envOf(e)})
	if err == nil {
		t.Fatal("expected failure")
	}
	msg := err.Error()
	for _, want := range []string{"SECRET_PEPPER", "minimum is 168h", "unknown provider", "invalid CIDR", "https is required",
		"PAYMESH_RATE_LIMIT_STORE: must be memory or postgres"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in %s", want, msg)
		}
	}
}

func TestDevelopmentAndFile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "paymesh.yaml")
	if err := os.WriteFile(f, []byte("environment_mode: development\npublic_base_url: http://localhost:8080\nworker_concurrency: 4\ntrusted_proxies: [\"10.0.0.0/8\", \"192.168.1.1\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := valid()
	delete(e, "PAYMESH_PUBLIC_BASE_URL")
	delete(e, "PAYMESH_SECRET_PEPPER")
	e["PAYMESH_WORKER_CONCURRENCY"] = "8" // env overrides file
	c, err := Load(Options{File: f, Getenv: envOf(e)})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Development() || !c.SandboxEnabled || c.WorkerConcurrency != 8 || c.SessionSecureCookie ||
		len(c.TrustedProxies) != 2 || c.Source["WORKER_CONCURRENCY"] != "env" || c.Source["PUBLIC_BASE_URL"] != "file" {
		t.Fatalf("%+v", c)
	}
}

func TestRateLimitValues(t *testing.T) {
	c, err := Load(Options{Getenv: envOf(valid())})
	if err != nil {
		t.Fatal(err)
	}
	// 04 §4.1.5 defaults: 100 req/s burst 200 for writes, 200 req/s for reads.
	if c.RateLimitWrite != (RateLimit{RPS: 100, Burst: 200}) || c.RateLimitRead != (RateLimit{RPS: 200, Burst: 400}) {
		t.Fatalf("defaults: write %+v read %+v", c.RateLimitWrite, c.RateLimitRead)
	}
	e := valid()
	e["PAYMESH_RATE_LIMIT_WRITE_RPS"], e["PAYMESH_RATE_LIMIT_WRITE_BURST"] = "250", "500"
	e["PAYMESH_RATE_LIMIT_READ_RPS"], e["PAYMESH_RATE_LIMIT_READ_BURST"] = "1000", "2000"
	if c, err = Load(Options{Getenv: envOf(e)}); err != nil {
		t.Fatal(err)
	}
	if c.RateLimitWrite != (RateLimit{RPS: 250, Burst: 500}) || c.RateLimitRead != (RateLimit{RPS: 1000, Burst: 2000}) ||
		c.Redacted()["RATE_LIMIT_READ_BURST"] != "2000" {
		t.Fatalf("configured: write %+v read %+v", c.RateLimitWrite, c.RateLimitRead)
	}
	for name, bad := range map[string]string{"PAYMESH_RATE_LIMIT_WRITE_RPS": "0", "PAYMESH_RATE_LIMIT_READ_BURST": "-1",
		"PAYMESH_RATE_LIMIT_READ_RPS": "1.5", "PAYMESH_RATE_LIMIT_WRITE_BURST": "lots"} {
		e := valid()
		e[name] = bad
		if _, err := Load(Options{Getenv: envOf(e)}); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s=%s: %v", name, bad, err)
		}
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "paymesh.yaml")
	if err := os.WriteFile(f, []byte("rate_limit_write_rps: 40\nrate_limit_write_burst: 80\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err = Load(Options{File: f, Getenv: envOf(valid())}); err != nil || c.RateLimitWrite != (RateLimit{RPS: 40, Burst: 80}) {
		t.Fatalf("from file: %+v %v", c, err)
	}
}

func TestRateLimitStore(t *testing.T) {
	e := valid()
	e["PAYMESH_RATE_LIMIT_STORE"] = "Postgres"
	c, err := Load(Options{Getenv: envOf(e)})
	if err != nil {
		t.Fatal(err)
	}
	if c.RateLimitStore != "postgres" || c.Source["RATE_LIMIT_STORE"] != "env" {
		t.Fatalf("store %q from %s", c.RateLimitStore, c.Source["RATE_LIMIT_STORE"])
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "paymesh.yaml")
	if err := os.WriteFile(f, []byte("rate_limit_store: postgres\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err = Load(Options{File: f, Getenv: envOf(valid())}); err != nil || c.RateLimitStore != "postgres" {
		t.Fatalf("from file: %v %v", c, err)
	}
}

// The heartbeat URL carries the monitor's token: https outside development, never logged.
func TestHeartbeatSettings(t *testing.T) {
	c, err := Load(Options{Getenv: envOf(valid())})
	if err != nil {
		t.Fatal(err)
	}
	if c.HeartbeatURL != "" || c.HeartbeatInterval != time.Minute || c.HeartbeatMaxLag != 5*time.Minute {
		t.Fatalf("defaults: %q %s %s", c.HeartbeatURL, c.HeartbeatInterval, c.HeartbeatMaxLag)
	}
	e := valid()
	e["PAYMESH_HEARTBEAT_URL"], e["PAYMESH_HEARTBEAT_FAIL_URL"] = "https://hc-ping.com/secret-uuid", "https://hc-ping.com/secret-uuid/fail"
	e["PAYMESH_HEARTBEAT_INTERVAL"], e["PAYMESH_HEARTBEAT_MAX_LAG"] = "30s", "10m"
	if c, err = Load(Options{Getenv: envOf(e)}); err != nil {
		t.Fatal(err)
	}
	r := c.Redacted()
	if c.HeartbeatInterval != 30*time.Second || c.HeartbeatMaxLag != 10*time.Minute || r["HEARTBEAT_URL"] != "[set]" || r["HEARTBEAT_FAIL_URL"] != "[set]" {
		t.Fatalf("configured: %+v %v", c, r)
	}
	for name, bad := range map[string]map[string]string{
		"plain http":       {"PAYMESH_HEARTBEAT_URL": "http://hc.example.com/x"},
		"no scheme":        {"PAYMESH_HEARTBEAT_URL": "hc-ping.com/x"},
		"credentials":      {"PAYMESH_HEARTBEAT_URL": "https://user:pw@hc.example.com/x"},
		"fail URL alone":   {"PAYMESH_HEARTBEAT_FAIL_URL": "https://hc-ping.com/x/fail"},
		"interval too low": {"PAYMESH_HEARTBEAT_URL": "https://hc-ping.com/x", "PAYMESH_HEARTBEAT_INTERVAL": "10s"},
		"lag too high":     {"PAYMESH_HEARTBEAT_URL": "https://hc-ping.com/x", "PAYMESH_HEARTBEAT_MAX_LAG": "2h"},
	} {
		e := valid()
		for k, v := range bad {
			e[k] = v
		}
		if _, err := Load(Options{Getenv: envOf(e)}); err == nil || !strings.Contains(err.Error(), "HEARTBEAT") {
			t.Errorf("%s: %v", name, err)
		}
	}
	e = valid()
	e["PAYMESH_HEARTBEAT_URL"] = "http://localhost:8000/ping" // a monitor on this host
	if _, err := Load(Options{Getenv: envOf(e)}); err != nil {
		t.Errorf("local http monitor: %v", err)
	}
}
