package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// TST-SEC-008b (CLI): `paymesh audit anchor` prints the head of the chain. Once the newest rows
// are deleted, `paymesh audit verify` still passes (what is left is a valid chain) and
// `paymesh audit verify --anchor` fails. verify checks the row MACs with the configured KEK.
func TestAuditAnchorCLI(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	dir := t.TempDir()
	raw, _ := vault.GenerateKey()
	keyFile := filepath.Join(dir, "master.key")
	if err := os.WriteFile(keyFile, raw, 0o400); err != nil {
		t.Fatal(err)
	}
	k, err := vault.NewLocalKEK(raw)
	if err != nil {
		t.Fatal(err)
	}
	audit.UseKEK(k) // this process signs like a PayMesh process configured with keyFile
	for _, a := range []string{"api_key.created", "api_key.rolled", "refund.created", "api_key.revoked"} {
		if err := d.System(ctx, func(tx db.Tx) error {
			_, err := audit.Write(ctx, tx, audit.Event{TenantID: "ten_cli_audit", Environment: "test", Action: a})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{
		"PAYMESH_ENVIRONMENT_MODE": "development",
		"PAYMESH_DATABASE_URL":     d.Pool.Config().ConnString(),
		"PAYMESH_HTTP_ADDR":        "127.0.0.1:0",
		"PAYMESH_PUBLIC_BASE_URL":  "http://localhost:8080",
		"PAYMESH_KEK_PROVIDER":     "file",
		"PAYMESH_MASTER_KEY_FILE":  keyFile,
	}
	if code, out := runPaymesh(t, "audit verify", env); code != 0 || !strings.Contains(out, "audit chain intact: 4 row(s)") ||
		!strings.Contains(out, "4 MAC verified") {
		t.Fatalf("verify: exit %d: %s", code, out)
	}
	code, out := runPaymesh(t, "audit anchor", env)
	var a audit.Anchor
	if code != 0 || json.Unmarshal([]byte(out), &a) != nil || a.Seq != 4 || a.Validate() != nil || a.MAC == "" {
		t.Fatalf("anchor: exit %d: %s", code, out)
	}
	anchorFile := filepath.Join(dir, "anchor.json")
	if err := os.WriteFile(anchorFile, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := runPaymesh(t, "audit verify --anchor "+anchorFile, env); code != 0 || !strings.Contains(out, "anchor seq 4: present and unchanged") {
		t.Fatalf("verify --anchor: exit %d: %s", code, out)
	}

	if err := d.System(ctx, func(tx db.Tx) error {
		for _, q := range []string{`ALTER TABLE audit_events DISABLE TRIGGER trg_audit_no_update`, `DELETE FROM audit_events WHERE seq = 4`,
			`ALTER TABLE audit_events ENABLE TRIGGER trg_audit_no_update`} {
			if _, err := tx.Exec(ctx, q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if code, out := runPaymesh(t, "audit verify", env); code != 0 {
		t.Fatalf("a truncated chain is a valid chain without an anchor: exit %d: %s", code, out)
	}
	if code, out := runPaymesh(t, "audit verify --anchor "+anchorFile, env); code != 1 || !strings.Contains(out, "BROKEN at seq 4") ||
		!strings.Contains(out, "beyond the head") {
		t.Fatalf("verify --anchor after deleting the newest row: exit %d: %s", code, out)
	}

	// Another installation's master key cannot open the audit key: the MACs are not checked,
	// which fails.
	other, _ := vault.GenerateKey()
	otherFile := filepath.Join(dir, "other.key")
	if err := os.WriteFile(otherFile, other, 0o400); err != nil {
		t.Fatal(err)
	}
	env["PAYMESH_MASTER_KEY_FILE"] = otherFile
	if code, out := runPaymesh(t, "audit verify", env); code != 1 || !strings.Contains(out, "not configured") {
		t.Fatalf("verify with another master key: exit %d: %s", code, out)
	}
	// Only the database configured: the chain is checked, the signed rows are not (exit 1).
	delete(env, "PAYMESH_PUBLIC_BASE_URL")
	if code, out := runPaymesh(t, "audit verify", env); code != 1 || !strings.Contains(out, "warning: no usable key-encryption key") ||
		!strings.Contains(out, "not configured") {
		t.Fatalf("verify with only the database configured: exit %d: %s", code, out)
	}
}
