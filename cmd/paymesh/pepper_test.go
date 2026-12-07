package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	pepperids "github.com/paymesh/paymesh/internal/pepper"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// ASVS V1.6.3: `paymesh keys pepper-status` counts what each secret pepper keys, and --check
// exits 1 until nothing depends on the previous one; the doctor warning says the same.
func TestKeysPepperStatusCLI(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenant := testdb.SeedTenant(t, d, "ten_pepper_cli")
	sc := db.Scope{TenantID: tenant, Environment: "test"}
	oldPep, newPep := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	raw, _ := vault.GenerateKey()
	keyFile := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(keyFile, raw, 0o400); err != nil {
		t.Fatal(err)
	}
	sys := func(sql string, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, sql, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	create := func(p []byte) *auth.APIKey {
		t.Helper()
		var k *auth.APIKey
		if err := d.Tenant(ctx, sc, func(tx db.Tx) error {
			var err error
			k, err = auth.NewKeys(d, p).Create(ctx, tx, auth.NewKeySpec{TenantID: tenant, Environment: "test", Kind: "secret", Name: "k"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return k
	}
	oldKey := create(oldPep)
	create(newPep)
	// One password keyed by the old pepper, one unpeppered (legacy format).
	sys(`INSERT INTO users (id, email, password_hash, password_pepper_id, status) VALUES
		('usr_old', 'old@example.com', '$argon2id-hmac1$v=19$m=65536,t=3,p=2$AAAA$AAAA', $1, 'active'),
		('usr_legacy', 'legacy@example.com', '$argon2id$v=19$m=65536,t=3,p=2$AAAA$AAAA', NULL, 'active')`, pepperids.ID(oldPep))
	sys(`INSERT INTO blocklists (id, tenant_id, environment, name, kind) VALUES ('bl_cli', $1, 'test', 'vpa', 'vpa')`, tenant)
	sys(`INSERT INTO blocklist_entries (list_id, tenant_id, environment, value, value_hash, pepper_id) VALUES ('bl_cli', $1, 'test', 'mu****@okbank', $2, NULL)`,
		tenant, risk.ListValueHash(oldPep, tenant, "test", risk.KindVPA, "mule@okbank"))

	env := map[string]string{
		"PAYMESH_ENVIRONMENT_MODE": "development",
		"PAYMESH_DATABASE_URL":     d.Pool.Config().ConnString(),
		"PAYMESH_HTTP_ADDR":        "127.0.0.1:0",
		"PAYMESH_PUBLIC_BASE_URL":  "http://localhost:8080",
		"PAYMESH_MASTER_KEY_FILE":  keyFile,
		"PAYMESH_SECRET_PEPPER":    base64.StdEncoding.EncodeToString(newPep),
	}
	row := func(out, kind string) string {
		t.Helper()
		m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(kind) + `\s+(.*)$`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("no %q row in:\n%s", kind, out)
		}
		return strings.Join(strings.Fields(m[1]), " ")
	}

	code, out := runPaymesh(t, "keys pepper-status --check", env)
	if code != 0 || !strings.Contains(out, "no rotation in progress") || !strings.Contains(out, "current pepper   "+pepperids.ID(newPep)) {
		t.Fatalf("without a previous pepper: exit %d:\n%s", code, out)
	}
	env["PAYMESH_SECRET_PEPPER_PREVIOUS"] = base64.StdEncoding.EncodeToString(oldPep)
	code, out = runPaymesh(t, "keys pepper-status", env)
	if code != 0 || !strings.Contains(out, "previous pepper  "+pepperids.ID(oldPep)) || !strings.Contains(out, "keep it at least 24h") {
		t.Fatalf("pepper-status: exit %d:\n%s", code, out)
	}
	// current previous unknown n/a other
	for kind, want := range map[string]string{"active API keys": "1 1 0 - 0", "dashboard passwords": "0 1 0 1 0",
		"hashed blocklist entries": "0 0 1 - 0"} {
		if got := row(out, kind); got != want {
			t.Errorf("%s: %q, want %q", kind, got, want)
		}
	}
	code, out = runPaymesh(t, "keys pepper-status --check", env)
	if code != 1 || !strings.Contains(out, "3 value(s) still depend on the previous pepper") {
		t.Fatalf("--check while values depend on the previous pepper: exit %d:\n%s", code, out)
	}
	c := &config.Config{SecretPepper: newPep, SecretPepperPrevious: oldPep}
	if err := pepperRotationProblem(ctx, c, d); err == nil || !strings.Contains(err.Error(), "active API keys (1)") {
		t.Fatalf("doctor: %v", err)
	}

	// Use moves every value to the current pepper.
	rotated := auth.NewKeys(d, newPep)
	rotated.Previous = oldPep
	if _, err := rotated.Authenticate(ctx, oldKey.Secret, netip.MustParseAddr("192.0.2.1")); err != nil {
		t.Fatal(err)
	}
	facts := &risk.PGFacts{DB: d, Pepper: newPep, PreviousPepper: oldPep}
	if member, _, err := facts.InList(ctx, tenant, sdk.EnvTest, "vpa", "", "mule@okbank"); err != nil || !member {
		t.Fatalf("blocklist match: %v %v", member, err)
	}
	sys(`UPDATE users SET password_pepper_id = $1 WHERE id = 'usr_old'`, pepperids.ID(newPep)) // what a sign-in writes
	code, out = runPaymesh(t, "keys pepper-status --check", env)
	if code != 0 || !strings.Contains(out, "No stored value depends on the previous pepper.") || row(out, "active API keys") != "2 0 0 - 0" ||
		row(out, "hashed blocklist entries") != "1 0 0 - 0" {
		t.Fatalf("--check after the rotation: exit %d:\n%s", code, out)
	}
	if err := pepperRotationProblem(ctx, c, d); err == nil || !strings.Contains(err.Error(), "no stored value depends on it") {
		t.Fatalf("doctor after the rotation: %v", err)
	}
	if pepperRotationProblem(ctx, &config.Config{SecretPepper: newPep}, d) != nil {
		t.Fatal("doctor warns about a rotation without a previous pepper")
	}
	if code, out := runPaymesh(t, "keys pepper-status extra", env); code == 0 {
		t.Fatalf("pepper-status with an argument succeeded:\n%s", out)
	}
}

// Startup records fingerprints on values stored before they were kept only outside a rotation:
// during one, such a value may be keyed by either pepper.
func TestPepperFingerprintBackfillOutsideRotation(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenant := testdb.SeedTenant(t, d, "ten_pepper_start")
	sc := db.Scope{TenantID: tenant, Environment: "test"}
	oldPep, newPep := bytes.Repeat([]byte{3}, 32), bytes.Repeat([]byte{4}, 32)
	if err := d.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := auth.NewKeys(d, oldPep).Create(ctx, tx, auth.NewKeySpec{TenantID: tenant, Environment: "test", Kind: "secret", Name: "k"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sys := func(sql string, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, sql, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	sys(`UPDATE api_keys SET pepper_id = NULL`)
	sys(`INSERT INTO users (id, email, password_hash, status) VALUES ('usr_p', 'p@example.com', '$argon2id-hmac1$v=19$m=65536,t=3,p=2$AAAA$AAAA', 'active')`)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	check := func(stage string, c *config.Config, wantKnown int64) {
		t.Helper()
		backfillPepperIDs(ctx, c, d, pepperids.Set{Current: c.SecretPepper, Previous: c.SecretPepperPrevious}, log)
		keys, err := auth.APIKeyPepperCounts(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		passwords, err := auth.PasswordPepperCounts(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		if got := keys.ByID[pepperids.ID(c.SecretPepper)] + passwords.ByID[pepperids.ID(c.SecretPepper)]; got != wantKnown ||
			keys.Unknown+passwords.Unknown != 2-wantKnown {
			t.Fatalf("%s: keys %+v passwords %+v", stage, keys, passwords)
		}
	}
	check("during a rotation", &config.Config{SecretPepper: newPep, SecretPepperPrevious: oldPep}, 0)
	check("outside a rotation", &config.Config{SecretPepper: oldPep}, 2)
}

// The database TLS check fails when verified TLS is required (the production default) and only
// warns when the operator turned that off or in development.
func TestDoctorDatabaseTLSCheck(t *testing.T) {
	const name = "database connection verifies the server certificate"
	problem := "connection to db.example.com does not verify the server certificate"
	for _, tc := range []struct {
		mode       string
		require    bool
		warnOnly   bool
		wantSuffix string
	}{
		{"production", true, false, ""},
		{"production", false, true, "(accepted because PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS=false)"},
		{"development", false, true, ""},
	} {
		r := runConfigChecks(&config.Config{EnvironmentMode: tc.mode, DatabaseTLSProblem: problem, DatabaseRequireVerifiedTLS: tc.require})[name]
		if r.err == nil || r.warnOnly != tc.warnOnly || !strings.HasSuffix(r.err.Error(), tc.wantSuffix) {
			t.Errorf("%s, require %v: %+v", tc.mode, tc.require, r)
		}
	}
	if r := runConfigChecks(&config.Config{EnvironmentMode: "production", DatabaseRequireVerifiedTLS: true})[name]; r.err != nil {
		t.Errorf("verified connection: %v", r.err)
	}
}
