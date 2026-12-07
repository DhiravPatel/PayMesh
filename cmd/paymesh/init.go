package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/migrations"
)

// cmdInit performs first-run setup (13 §13.5): it creates the master key file when the file KEK
// provider points at a missing file, applies migrations, and creates the first organization,
// tenant, owner user and test API keys. Secrets are printed once and never stored in clear.
// Running it again is safe: an existing tenant with the same name is reused.
func cmdInit(ctx context.Context, args []string) error { return runInit(ctx, args, true) }

// runInit is cmdInit. With changeGenerated the owner must replace a generated password at the
// first sign-in, because it was printed to a terminal or a deployment log (ASVS V2.3.1).
func runInit(ctx context.Context, args []string, changeGenerated bool) error {
	fs := newFlags("init", "--admin-email <email> [flags]")
	file := fs.String("config", "", "config file")
	tenantName := fs.String("tenant-name", "Default", "name of the first tenant")
	country := fs.String("country", "IN", "tenant country (ISO 3166-1 alpha-2)")
	currency := fs.String("currency", "INR", "tenant default currency")
	adminEmail := fs.String("admin-email", "", "email of the owner user (required)")
	adminPassword := fs.String("admin-password", "", "owner password (default: generated and printed once; or PAYMESH_INIT_ADMIN_PASSWORD)")
	sandboxConn := fs.Bool("sandbox-connection", true, "create a sandbox provider connection in the test environment when the sandbox is enabled")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *adminEmail == "" {
		fs.Usage()
		return errUsage
	}
	pw := *adminPassword
	if pw == "" {
		pw = os.Getenv("PAYMESH_INIT_ADMIN_PASSWORD")
	}
	generated := false
	if pw == "" {
		pw, generated = ids.Random(24), true
	}
	if err := auth.CheckPassword(pw, *adminEmail); err != nil {
		return fmt.Errorf("the admin password is refused: %w", err)
	}
	*country, *currency = strings.ToUpper(*country), strings.ToUpper(*currency)
	if len(*country) != 2 || len(*currency) != 3 {
		return errors.New("--country must be a 2-letter code and --currency a 3-letter code")
	}

	c, err := loadConfig(*file, false)
	if err != nil {
		return err
	}
	if c.KEKProvider == "file" {
		if err := ensureMasterKey(c.MasterKeyFile); err != nil {
			return err
		}
	}
	log := newLogger(c.LogLevel)
	d, err := openDB(ctx, c, "paymesh-init")
	if err != nil {
		return err
	}
	defer d.Close()
	applied, err := d.Migrate(ctx, migrations.FS, func(f string, a ...any) { log.Info(fmt.Sprintf(f, a...)) })
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	v, k, err := openVault(ctx, c, d)
	if err != nil {
		return err
	}
	keys := auth.NewKeys(d, pepper(c, k))

	var tenantID string
	var reused bool
	var owner *auth.User
	var secretKey, publishableKey *auth.APIKey
	err = d.System(ctx, func(tx db.Tx) error {
		err := tx.QueryRow(ctx, `SELECT id FROM tenants WHERE name = $1 AND status = 'active' ORDER BY created_at LIMIT 1`, *tenantName).Scan(&tenantID)
		if err == nil {
			reused = true
		} else if !errors.Is(db.NotFound(err), db.ErrNotFound) {
			return err
		} else {
			orgID := ids.New(ids.Organization)
			tenantID = ids.New(ids.Tenant)
			if _, err := tx.Exec(ctx, `INSERT INTO organizations (id, name) VALUES ($1,$2)`, orgID, *tenantName); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, organization_id, name, country, default_currency, api_version)
				VALUES ($1,$2,$3,$4,$5,$6)`, tenantID, orgID, *tenantName, *country, *currency, apiVersion); err != nil {
				return err
			}
		}
		var existing string
		err = tx.QueryRow(ctx, `SELECT id FROM users WHERE email = lower($1)`, *adminEmail).Scan(&existing)
		switch {
		case err == nil:
			// Make sure the existing user owns the tenant; never reset a password here.
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (user_id, tenant_id, role) VALUES ($1,$2,'owner') ON CONFLICT DO NOTHING`,
				existing, tenantID); err != nil {
				return err
			}
			generated = false
			pw = ""
		case errors.Is(db.NotFound(err), db.ErrNotFound):
			if owner, err = auth.CreateUser(ctx, tx, *adminEmail, "", pw, tenantID, "owner"); err != nil {
				return err
			}
			if generated && changeGenerated {
				if _, err := tx.Exec(ctx, `UPDATE users SET must_change_password = true WHERE id = $1`, owner.ID); err != nil {
					return err
				}
			}
		default:
			return err
		}
		if err := db.SetScope(ctx, tx, db.Scope{TenantID: tenantID, Environment: "test"}); err != nil {
			return err
		}
		if secretKey, err = keys.Create(ctx, tx, auth.NewKeySpec{TenantID: tenantID, Environment: "test", Kind: "secret",
			Name: "Initial test secret key", CreatedBy: "paymesh init"}); err != nil {
			return err
		}
		if publishableKey, err = keys.Create(ctx, tx, auth.NewKeySpec{TenantID: tenantID, Environment: "test", Kind: "publishable",
			Name: "Initial test publishable key", CreatedBy: "paymesh init"}); err != nil {
			return err
		}
		_, err = audit.Write(ctx, tx, audit.Event{TenantID: tenantID, Environment: "test", ActorType: audit.ActorSystem, ActorID: "paymesh-init",
			Action: "tenant.initialized", ObjectType: "tenant", ObjectID: tenantID,
			Details: map[string]any{"reused_tenant": reused, "api_keys": []string{secretKey.ID, publishableKey.ID}}})
		return err
	})
	if err != nil {
		return err
	}
	var sandboxID string
	if *sandboxConn && c.SandboxEnabled {
		if sandboxID, err = ensureSandboxConnection(ctx, d, v, tenantID); err != nil {
			return fmt.Errorf("sandbox connection: %w", err)
		}
	}

	stdout("PayMesh initialised (%d migration(s) applied).\n\n", len(applied))
	stdout("  Tenant:               %s (%s)%s\n", tenantID, *tenantName, map[bool]string{true: " — existing tenant reused", false: ""}[reused])
	if owner != nil {
		stdout("  Owner user:           %s\n", owner.Email)
		if generated {
			hint := "shown once"
			if changeGenerated {
				hint = "shown once — you choose a new one at the first sign-in"
			}
			stdout("  Owner password:       %s   (%s)\n", pw, hint)
		}
	} else {
		stdout("  Owner user:           %s (existing user; password unchanged)\n", strings.ToLower(*adminEmail))
	}
	stdout("  Test secret key:      %s   (shown once)\n", secretKey.Secret)
	stdout("  Test publishable key: %s\n", publishableKey.Secret)
	if sandboxID != "" {
		stdout("  Sandbox connection:   %s\n", sandboxID)
	}
	stdout("\nDashboard: %s/dashboard/   API: %s/v1\n", c.BaseURL(), c.BaseURL())
	return nil
}

// apiVersion is the dated API version pinned on new tenants (04 §4.1.1).
const apiVersion = "2026-12-01"

// ensureMasterKey creates the master key file (file KEK provider) when it does not exist yet.
// The file is written with mode 0400; back it up separately from database backups (15.6).
func ensureMasterKey(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	k, err := vault.GenerateKey()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(base64.StdEncoding.EncodeToString(k) + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "created master key %s (mode 0400) — back it up separately from database backups\n", path)
	return nil
}
