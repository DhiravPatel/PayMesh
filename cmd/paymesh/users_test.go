package main

import (
	"context"
	"encoding/base64"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// `paymesh init` makes the owner replace a generated password (ASVS V2.3.1), and the operator
// commands recover an account, audited.
func TestInitPasswordAndUsersCLI(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	raw, _ := vault.GenerateKey()
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "master.key")
	if err := os.WriteFile(keyFile, raw, 0o400); err != nil {
		t.Fatal(err)
	}
	pep := strings.Repeat("p", 32)
	env := map[string]string{
		"PAYMESH_ENVIRONMENT_MODE": "development",
		"PAYMESH_DATABASE_URL":     d.Pool.Config().ConnString(),
		"PAYMESH_HTTP_ADDR":        "127.0.0.1:0",
		"PAYMESH_PUBLIC_BASE_URL":  "http://localhost:8080",
		"PAYMESH_MASTER_KEY_FILE":  keyFile,
		"PAYMESH_SECRET_PEPPER":    base64.StdEncoding.EncodeToString([]byte(pep)),
		"PAYMESH_DATA_DIR":         dir,
	}
	scan := func(sql string, dst ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { return tx.QueryRow(ctx, sql).Scan(dst...) }); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := runPaymesh(t, "init --admin-email gen@example.com", env); code != 0 || !strings.Contains(out, "you choose a new one at the first sign-in") {
		t.Fatalf("init: %d\n%s", code, out)
	}
	env["PAYMESH_INIT_ADMIN_PASSWORD"] = "a password the operator chose"
	if code, out := runPaymesh(t, "init --admin-email own@example.com", env); code != 0 {
		t.Fatalf("init: %d\n%s", code, out)
	}
	var gen, own bool
	scan(`SELECT (SELECT must_change_password FROM users WHERE email = 'gen@example.com'), (SELECT must_change_password FROM users WHERE email = 'own@example.com')`, &gen, &own)
	if !gen || own {
		t.Fatalf("must_change_password: generated %v, chosen %v", gen, own)
	}

	if code, _ := runPaymesh(t, "users reset-mfa --email nobody@example.com", env); code != 1 {
		t.Fatalf("unknown account: exit %d", code)
	}
	if code, _ := runPaymesh(t, "users reset-mfa", env); code != 2 {
		t.Fatalf("no --email: exit %d", code)
	}
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE users SET mfa_enabled = true, totp_enabled = true, mfa_secret_enc = '\x00' WHERE email = 'gen@example.com'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if code, out := runPaymesh(t, "users reset-mfa --email gen@example.com", env); code != 0 {
		t.Fatalf("reset-mfa: %d\n%s", code, out)
	}
	var mfa bool
	var audits int
	scan(`SELECT mfa_enabled, (SELECT count(*) FROM audit_events WHERE action = 'user.mfa_reset' AND actor_id = 'paymesh-cli') FROM users WHERE email = 'gen@example.com'`, &mfa, &audits)
	if mfa || audits != 1 {
		t.Fatalf("after reset-mfa: mfa %v, %d audit events", mfa, audits)
	}

	code, out := runPaymesh(t, "users password-reset-link --email gen@example.com", env)
	m := regexp.MustCompile(`http://localhost:8080/dashboard/reset-password#token=(\S+)`).FindStringSubmatch(out)
	if code != 0 || m == nil {
		t.Fatalf("password-reset-link: %d\n%s", code, out)
	}
	token, _ := url.QueryUnescape(m[1])
	u := &auth.Users{DB: d, Pepper: []byte(pep)}
	if _, err := u.ResetPassword(ctx, token, "the owner picks this sentence", auth.Factor{}); err != nil {
		t.Fatal(err)
	}
	scan(`SELECT must_change_password, (SELECT count(*) FROM audit_events WHERE action = 'user.password_reset_link_created') FROM users WHERE email = 'gen@example.com'`, &gen, &audits)
	if gen || audits != 1 {
		t.Fatalf("after the reset: must_change_password %v, %d audit events", gen, audits)
	}

	// 07 §7.2.3: both active owners hear about a disabled endpoint.
	kek, err := vault.NewLocalKEK(raw)
	if err != nil {
		t.Fatal(err)
	}
	var tenant string
	var before, after int
	scan(`SELECT id, (SELECT count(*) FROM jobs WHERE kind = 'notify.email') FROM tenants LIMIT 1`, &tenant, &before)
	mail := &notify.Mailer{From: "PayMesh <no-reply@paymesh.test>", Transport: notify.Dir{Path: dir}, Sealer: vault.New(d, kek), BaseURL: "http://localhost:8080"}
	if err := mailEndpointDisabled(ctx, d, mail, db.Scope{TenantID: tenant, Environment: "live"}, "we_1", "https://m.example/hook",
		"endpoint disabled: no successful delivery for 5 days"); err != nil {
		t.Fatal(err)
	}
	if scan(`SELECT count(*) FROM jobs WHERE kind = 'notify.email'`, &after); after-before != 2 {
		t.Fatalf("%d notices queued, want 2", after-before)
	}
}
