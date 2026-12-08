//go:build enterprise

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/paymesh/paymesh/ee/licensing"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/edition"
)

const editionName = "enterprise"

// loadEdition verifies the licence from PAYMESH_LICENSE_FILE, else the most recently installed
// licence in the database. Problems are reported in the status and never stop the server: the
// Enterprise build then behaves like Community (REQ-ED-003: no payment processing impact).
func loadEdition(ctx context.Context, c *config.Config, d *db.DB) (edition.Provider, error) {
	p := licensing.NewProvider(nil)
	keys, err := licensing.TrustedKeys()
	if err != nil {
		return nil, err
	}
	raw, err := licenceBytes(ctx, c, d)
	if err != nil {
		p.Install(nil, err.Error())
		return p, nil
	}
	if raw == nil {
		return p, nil
	}
	l, err := licensing.Parse(raw, keys)
	if err != nil {
		p.Install(nil, err.Error())
		return p, nil
	}
	p.Install(l, "")
	return p, nil
}

func licenceBytes(ctx context.Context, c *config.Config, d *db.DB) ([]byte, error) {
	if c != nil && c.LicenseFile != "" {
		b, err := os.ReadFile(c.LicenseFile)
		if err != nil {
			return nil, fmt.Errorf("licence file: %w", err)
		}
		return b, nil
	}
	if d == nil {
		return nil, nil
	}
	var payload, sig []byte
	var keyID string
	err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT payload->>'key_id', convert_to(payload->>'payload','UTF8'), signature FROM licenses
			ORDER BY installed_at DESC LIMIT 1`).Scan(&keyID, &payload, &sig)
	})
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(licensing.File{KeyID: keyID, Payload: string(payload), Signature: string(sig)})
}

func cmdLicense(ctx context.Context, args []string) error {
	return subcommand(ctx, "license", args, map[string]func(context.Context, []string) error{
		"show":    licenseShow,
		"install": licenseInstall,
	})
}

func licenseShow(ctx context.Context, args []string) error {
	fs := newFlags("license show", "[-config file]")
	file := fs.String("config", "", "config file")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	c, err := loadConfig(*file, true)
	if err != nil {
		return err
	}
	d, err := openDB(ctx, c, "paymesh-cli")
	if err != nil {
		return err
	}
	defer d.Close()
	p, err := loadEdition(ctx, c, d)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(p.Status())
}

// licenseInstall verifies a licence file offline and stores it; running servers pick it up on
// restart (or immediately when PAYMESH_LICENSE_FILE points at the same file).
func licenseInstall(ctx context.Context, args []string) error {
	fs := newFlags("license install", "<licence-file>")
	file := fs.String("config", "", "config file")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errUsage
	}
	raw, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	keys, err := licensing.TrustedKeys()
	if err != nil {
		return err
	}
	l, err := licensing.Parse(raw, keys)
	if err != nil {
		return err
	}
	c, err := loadConfig(*file, true)
	if err != nil {
		return err
	}
	d, err := openDB(ctx, c, "paymesh-cli")
	if err != nil {
		return err
	}
	defer d.Close()
	// The KEK signs the license.installed audit event (09 §9.4).
	if _, err := buildKEK(c); err != nil {
		return err
	}
	env, _ := json.Marshal(map[string]string{"key_id": l.File.KeyID, "payload": l.File.Payload})
	err = d.System(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO licenses (id, payload, signature, installed_by) VALUES ($1,$2,$3,'paymesh-cli')
			ON CONFLICT (id) DO UPDATE SET payload = EXCLUDED.payload, signature = EXCLUDED.signature, installed_at = now()`,
			l.Payload.ID, env, []byte(l.File.Signature)); err != nil {
			return err
		}
		_, err := audit.Write(ctx, tx, audit.Event{ActorType: audit.ActorSystem, ActorID: "paymesh-cli", Action: "license.installed",
			ObjectType: "license", ObjectID: l.Payload.ID, Details: map[string]any{"licensee": l.Payload.Licensee,
				"expires_at": l.Payload.ExpiresAt, "features": l.Payload.Features}})
		return err
	})
	if err != nil {
		return err
	}
	stdout("installed licence %s for %s (expires %s); restart PayMesh to apply\n", l.Payload.ID, l.Payload.Licensee,
		l.Payload.ExpiresAt.Format("2006-01-02"))
	return nil
}
