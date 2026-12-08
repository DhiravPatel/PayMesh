package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/vault"
)

func cmdSandbox(ctx context.Context, args []string) error {
	return subcommand(ctx, "sandbox", args, map[string]func(context.Context, []string) error{
		"clock":    cmdSandboxClock,
		"scenario": cmdSandboxScenario,
		"start":    cmdSandboxStart,
	})
}

func cmdSandboxClock(ctx context.Context, args []string) error {
	return subcommand(ctx, "sandbox clock", args, map[string]func(context.Context, []string) error{
		"show":    func(ctx context.Context, a []string) error { return sandboxClock(ctx, a, false) },
		"advance": func(ctx context.Context, a []string) error { return sandboxClock(ctx, a, true) },
	})
}

// sandboxClock shows or advances a tenant's sandbox clock directly in the database (REQ-SBX-004).
// The clock moves only simulated provider time; PayMesh's own timers keep real time.
func sandboxClock(ctx context.Context, args []string, advance bool) error {
	synopsis := "show --tenant <ten_...>"
	if advance {
		synopsis = "advance <duration> --tenant <ten_...>"
	}
	fs := newFlags("sandbox clock", synopsis)
	file := fs.String("config", "", "config file")
	tenant := fs.String("tenant", "", "tenant id (required)")
	// Allow the duration before or after the flags.
	var dur string
	if advance && len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		dur, args = args[0], args[1:]
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	rest := 0
	if advance && dur == "" && fs.NArg() > 0 {
		dur, rest = fs.Arg(0), 1
	}
	if err := maxArgs(fs, rest); err != nil {
		return err
	}
	if *tenant == "" || (advance && dur == "") {
		fs.Usage()
		return errUsage
	}
	var dd time.Duration
	if advance {
		var err error
		if dd, err = time.ParseDuration(dur); err != nil {
			return &exitError{code: 2, msg: fmt.Sprintf("sandbox clock: %q is not a duration; use hours, minutes and seconds such as 90s, 15m or 48h", dur)}
		}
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
	if err := tenantExists(ctx, d, *tenant); err != nil {
		return err
	}
	sbx := all.NewSandbox(all.SandboxConfig{Pool: d.Pool})
	if !advance {
		now, off, err := sbx.Clock(ctx, *tenant)
		if err != nil {
			return err
		}
		stdout("sandbox time %s (offset %s)\n", now.Format(time.RFC3339), off)
		return nil
	}
	// Simulated webhooks that become due are queued; the running worker delivers them through
	// the normal inbound pipeline on its next sandbox tick.
	now, err := sbx.AdvanceClock(ctx, *tenant, dd)
	if err != nil {
		return err
	}
	stdout("sandbox time is now %s\n", now.Format(time.RFC3339))
	return nil
}

// ensureSandboxConnection creates (once) an active sandbox connection in the tenant's test
// environment with a generated webhook secret, for `paymesh init` and `paymesh sandbox start`.
// Its simulated provider has weak idempotency, like most real ones: a lost response (magic
// amount 06) then leaves the payment processing with outcome_uncertain, which applications must
// handle. With strong idempotency PayMesh simply resends and the case never shows.
func ensureSandboxConnection(ctx context.Context, d *db.DB, v *vault.Vault, tenantID string) (string, error) {
	s := db.Scope{TenantID: tenantID, Environment: "test"}
	var id string
	err := d.Tenant(ctx, s, func(tx db.Tx) error {
		err := tx.QueryRow(ctx, `SELECT id FROM provider_connections WHERE adapter_code = 'sandbox' AND status <> 'disabled'
			ORDER BY created_at LIMIT 1`).Scan(&id)
		if err == nil {
			return nil
		}
		if !errors.Is(db.NotFound(err), db.ErrNotFound) {
			return err
		}
		id = ids.New(ids.Connection)
		methods, _ := json.Marshal(map[string][]string{"upi": {"intent", "qr", "collect"}, "card": {}, "netbanking": {}, "wallet": {}})
		if _, err := tx.Exec(ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies, credentials_status, settings) VALUES ($1,$2,'test','sandbox','Sandbox','active',$3,'{INR,USD}','valid',
			'{"sandbox_profile":{"idempotency":"weak"}}')`,
			id, tenantID, methods); err != nil {
			return err
		}
		if err := v.PutSecrets(ctx, tx, vault.SecretRef{Scope: s, OwnerType: "connection", OwnerID: id},
			map[string][]byte{"webhook_secret": []byte("whsec_" + ids.Random(32))}, 0); err != nil {
			return err
		}
		_, err = audit.Write(ctx, tx, audit.Event{TenantID: tenantID, Environment: "test", ActorType: audit.ActorSystem, ActorID: "paymesh-cli",
			Action: "connection.created", ObjectType: "provider_connection", ObjectID: id, Details: map[string]any{"adapter": "sandbox"}})
		return err
	})
	return id, err
}
