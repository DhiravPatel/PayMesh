package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// composePepper is the public placeholder of deploy/compose/.env.example.
const composePepper = "ZGV2LW9ubHktcGVwcGVyLWRvLW5vdC11c2UtaW4tcHJvZA=="

// captureStdout runs fn and returns what it printed with stdout().
func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	out := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		out <- string(b)
	}()
	ferr := fn()
	os.Stdout = saved
	_ = w.Close()
	return <-out, ferr
}

// C-7 / D-6: doctor fails in production on the published pepper and on a plain-http Vault
// Transit address (the configuration itself is refused, before any connection is made).
func TestDoctorFailsOnPublishedPepperAndPlainHTTPVault(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "paymesh.yaml")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"PAYMESH_CONFIG_FILE":       empty,
		"PAYMESH_ENVIRONMENT_MODE":  "production",
		"PAYMESH_DATABASE_URL":      "postgres://u@127.0.0.1:1/paymesh?sslmode=disable",
		"PAYMESH_PUBLIC_BASE_URL":   "https://pay.example.com",
		"PAYMESH_KEK_PROVIDER":      "vault_transit",
		"PAYMESH_VAULT_ADDR":        "http://vault.example.com:8200",
		"PAYMESH_VAULT_TRANSIT_KEY": "paymesh",
		"PAYMESH_VAULT_TOKEN":       "hvs.example",
		"PAYMESH_SECRET_PEPPER":     composePepper,
	} {
		t.Setenv(k, v)
	}
	out, err := captureStdout(t, func() error { return cmdDoctor(context.Background(), nil) })
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Fatalf("doctor returned %v, want exit code 1\n%s", err, out)
	}
	for _, want := range []string{"FAIL  configuration", "PAYMESH_SECRET_PEPPER: this is an example value published",
		"PAYMESH_VAULT_ADDR: https is required in production"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
}

type checkResult struct {
	err      error
	warnOnly bool
}

func runConfigChecks(c *config.Config) map[string]checkResult {
	got := map[string]checkResult{}
	configChecks(c, func(name string, err error, warnOnly ...bool) {
		got[name] = checkResult{err, len(warnOnly) > 0 && warnOnly[0]}
	})
	return got
}

func loadTestConfig(t *testing.T, env map[string]string) *config.Config {
	t.Helper()
	base := map[string]string{
		"PAYMESH_DATABASE_URL":    "postgres://u@localhost/paymesh",
		"PAYMESH_PUBLIC_BASE_URL": "https://pay.example.com",
		"PAYMESH_MASTER_KEY_FILE": "/run/secrets/key",
		"PAYMESH_SECRET_PEPPER":   base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)),
		"PAYMESH_METRICS_TOKEN":   "0123456789abcdef0123456789abcdef",
	}
	for k, v := range env {
		base[k] = v
	}
	c, err := config.Load(config.Options{File: os.DevNull, Getenv: func(k string) string { return base[k] }})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The configuration checks: warnings in development (the sandbox quick start uses the published
// pepper), failures in production, and C-6/C-10/A-9 warnings.
func TestDoctorConfigChecks(t *testing.T) {
	clean := runConfigChecks(loadTestConfig(t, nil))
	for name, r := range clean {
		if r.err != nil {
			t.Errorf("clean production configuration: %s: %v", name, r.err)
		}
	}
	if _, ok := clean["database connection verifies the server certificate"]; !ok {
		t.Fatalf("checks run: %v", clean)
	}

	dev := runConfigChecks(loadTestConfig(t, map[string]string{
		"PAYMESH_ENVIRONMENT_MODE":      "development",
		"PAYMESH_SECRET_PEPPER":         composePepper,
		"PAYMESH_KEK_PROVIDER":          "vault_transit",
		"PAYMESH_VAULT_ADDR":            "http://vault:8200",
		"PAYMESH_VAULT_TRANSIT_KEY":     "paymesh",
		"PAYMESH_VAULT_TOKEN":           "hvs.example",
		"PAYMESH_SESSION_SECURE_COOKIE": "false",
		"PAYMESH_METRICS_TOKEN":         "",
		"PAYMESH_DATABASE_URL":          "postgres://u@db.example.com/paymesh?sslmode=require",
	}))
	for _, name := range []string{"secret pepper is not a published example", "Vault Transit address uses https",
		"session cookie is Secure on https", "metrics endpoint requires a token", "database connection verifies the server certificate"} {
		if r := dev[name]; r.err == nil || !r.warnOnly {
			t.Errorf("development: %s = %+v, want a warning", name, r)
		}
	}

	// Production never loads these values; the checks still fail if a Config carries them.
	pep, _ := base64.StdEncoding.DecodeString(composePepper)
	u, _ := url.Parse("https://pay.example.com")
	prod := runConfigChecks(&config.Config{EnvironmentMode: "production", PublicBaseURL: u, SessionSecureCookie: true,
		SecretPepper: pep, KEKProvider: "vault_transit", VaultAddr: "http://vault.example.com:8200"})
	for _, name := range []string{"secret pepper is not a published example", "Vault Transit address uses https"} {
		if r := prod[name]; r.err == nil || r.warnOnly {
			t.Errorf("production: %s = %+v, want a failure", name, r)
		}
	}
}

// C-6: a worker's /metrics honours PAYMESH_METRICS_TOKEN like the API listener's.
func TestWorkerMetricsRequireToken(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef"
	h := metricsHandler(tok)
	for _, auth := range []string{"", "Bearer wrong-token-0123456789", "Basic " + tok, "Bearer"} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("Authorization %q: %d", auth, w.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "bearer "+tok)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("with token: %d %v", w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	metricsHandler("").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("without a configured token: %d", w.Code)
	}
}

// A-3: doctor fails (and serve logs an ERROR in production) when the database role bypasses
// row-level security; it warns when the role owns the tables.
func TestDoctorDatabaseRoleChecks(t *testing.T) {
	ctx := context.Background()
	app := testdb.New(t) // NOSUPERUSER NOBYPASSRLS role that owns its test database
	if err := databaseRoleProblem(ctx, app.Pool); err != nil {
		t.Fatalf("restricted role reported: %v", err)
	}
	if err := databaseOwnerProblem(ctx, app.Pool); err == nil || !strings.Contains(err.Error(), "owner of the PayMesh tables") {
		t.Fatalf("owner role not reported: %v", err)
	}

	// The administrative DSN of the test server, pointed at the same database.
	u, err := url.Parse(testdb.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + app.Pool.Config().ConnConfig.Database
	admin, err := db.Open(ctx, db.Options{URL: u.String(), MaxConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	var privileged bool
	if err := admin.Pool.QueryRow(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&privileged); err != nil {
		t.Fatal(err)
	}
	if !privileged {
		t.Skip("PAYMESH_TEST_DATABASE_URL is not a superuser or BYPASSRLS role")
	}
	err = databaseRoleProblem(ctx, admin.Pool)
	if !errors.Is(err, errPrivilegedRole) {
		t.Fatalf("privileged role: %v", err)
	}

	for mode, level := range map[string]slog.Level{"production": slog.LevelError, "development": slog.LevelWarn} {
		var buf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&buf, nil))
		_ = checkDatabaseSecurity(ctx, &config.Config{EnvironmentMode: mode}, admin, log)
		if !strings.Contains(buf.String(), "level="+level.String()) || !strings.Contains(buf.String(), "row-level security") {
			t.Errorf("%s: startup log %q", mode, buf.String())
		}
		buf.Reset()
		_ = checkDatabaseSecurity(ctx, &config.Config{EnvironmentMode: mode}, app, log)
		if buf.Len() != 0 {
			t.Errorf("%s: restricted role logged %q", mode, buf.String())
		}
	}
	var buf bytes.Buffer
	enforced := &config.Config{EnvironmentMode: "production", DatabaseRequireRestrictedRole: true}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := checkDatabaseSecurity(ctx, enforced, admin, quiet); err == nil {
		t.Error("production served with a superuser role")
	}
	if err := checkDatabaseSecurity(ctx, enforced, app, quiet); err != nil {
		t.Errorf("the application role was refused: %v", err)
	}
	_ = checkDatabaseSecurity(ctx, &config.Config{EnvironmentMode: "production", DatabaseTLSProblem: "the database connection to db.example.com ..."},
		app, slog.New(slog.NewTextHandler(&buf, nil)))
	if !strings.Contains(buf.String(), "level=WARN") || !strings.Contains(buf.String(), "database TLS") {
		t.Errorf("TLS warning not logged: %q", buf.String())
	}
}

// The doctor check that the configured KEK opens the audit key every event is signed with.
func TestDoctorAuditKeyCheck(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	newKEK := func() *vault.LocalKEK {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			t.Fatal(err)
		}
		k, err := vault.NewLocalKEK(raw)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	current, other := newKEK(), newKEK()
	if exists, err := auditKeyProblem(ctx, d.Pool, current); exists || err != nil {
		t.Fatalf("no audit key yet: exists=%v err=%v", exists, err)
	}
	wrapped, err := current.Wrap(ctx, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pool.Exec(ctx, `INSERT INTO audit_keys (version, wrapped_key, kek_id) VALUES (1, $1, $2)`, wrapped, current.ID()); err != nil {
		t.Fatal(err)
	}
	if exists, err := auditKeyProblem(ctx, d.Pool, current); !exists || err != nil {
		t.Fatalf("configured KEK: exists=%v err=%v", exists, err)
	}
	if _, err := auditKeyProblem(ctx, d.Pool, other); err == nil || !strings.Contains(err.Error(), "keys rewrap") {
		t.Fatalf("other KEK: %v", err)
	}
	// Same id, wrong key material (a tampered or corrupted row): the unwrap itself fails.
	if _, err := d.Pool.Exec(ctx, `UPDATE audit_keys SET wrapped_key = $1 WHERE version = 1`, append([]byte{}, wrapped[:len(wrapped)-1]...)); err != nil {
		t.Fatal(err)
	}
	if _, err := auditKeyProblem(ctx, d.Pool, current); err == nil || !strings.Contains(err.Error(), "unwrap") {
		t.Fatalf("corrupt key: %v", err)
	}
}
