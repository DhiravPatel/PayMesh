package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		c.IdempotencyRetention.Hours() != 720 || c.DatabaseMaxConns != 20 || c.WorkerConcurrency != 32 {
		t.Fatalf("defaults %+v", c)
	}
	if r := c.Redacted(); strings.Contains(r["DATABASE_URL"], ":p@") || r["SECRET_PEPPER"] != "[set]" {
		t.Fatalf("redaction %v", r)
	}
}

func TestFailClosed(t *testing.T) {
	e := valid()
	delete(e, "PAYMESH_SECRET_PEPPER")
	e["PAYMESH_IDEMPOTENCY_RETENTION"] = "24h"
	e["PAYMESH_KEK_PROVIDER"] = "nope"
	e["PAYMESH_TRUSTED_PROXIES"] = "10.0.0.0/8, bogus"
	e["PAYMESH_PUBLIC_BASE_URL"] = "http://pay.example.com"
	_, err := Load(Options{Getenv: envOf(e)})
	if err == nil {
		t.Fatal("expected failure")
	}
	msg := err.Error()
	for _, want := range []string{"SECRET_PEPPER", "minimum is 168h", "unknown provider", "invalid CIDR", "https is required"} {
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
