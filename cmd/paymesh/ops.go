package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/migrations"
)

// cmdHealthcheck probes /health/live on the local listener (distroless images have no curl).
func cmdHealthcheck(ctx context.Context, args []string) error {
	fs := newFlags("healthcheck", "[--addr host:port] [--path /health/live]")
	addr := fs.String("addr", "", "listen address (default: PAYMESH_HTTP_ADDR or :8080)")
	path := fs.String("path", "/health/live", "path to probe (/health/ready checks dependencies)")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	a := *addr
	if a == "" {
		a = os.Getenv("PAYMESH_HTTP_ADDR")
	}
	if a == "" {
		a = ":8080"
	}
	host, port, err := net.SplitHostPort(a)
	if err != nil {
		return fmt.Errorf("address %q: %w", a, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	//nolint:gosec // G704: probes this process's own listener; a wildcard bind address is rewritten to loopback above
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+*path, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: local health probe, see above
	if err != nil {
		return &exitError{code: 1, msg: "unhealthy: " + err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		return &exitError{code: 1, msg: fmt.Sprintf("unhealthy: HTTP %d", resp.StatusCode)}
	}
	return nil
}

// cmdDoctor checks the installation (13 §13.5, 15.5 pre-upgrade).
func cmdDoctor(ctx context.Context, args []string) error {
	fs := newFlags("doctor", "[-config file]")
	file := fs.String("config", "", "config file")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	failed := 0
	check := func(name string, err error, warnOnly ...bool) {
		switch {
		case err == nil:
			stdout("  ok    %s\n", name)
		case len(warnOnly) > 0 && warnOnly[0]:
			stdout("  warn  %s: %v\n", name, err)
		default:
			failed++
			stdout("  FAIL  %s: %v\n", name, err)
		}
	}
	stdout("paymesh doctor (%s)\n", version)
	// A database connection without verified TLS is reported by its own check (a failure when it
	// is enforced), so the remaining checks still run.
	c, err := loadConfigWith(config.Options{File: *file, ReportDatabaseTLS: true})
	if err != nil {
		check("configuration", err)
		return &exitError{code: 1}
	}
	check("configuration", nil)
	if c.PublicBaseURL.Scheme != "https" {
		check("public base URL uses https", errors.New(c.BaseURL()+" is plain http (development only)"), !strings.EqualFold(c.EnvironmentMode, "production"))
	} else {
		check("public base URL uses https", nil)
	}
	configChecks(c, check)
	goLiveChecks(c, check)
	if c.ClamAVAddr != "" {
		check("ClamAV scans uploads", clamAVProblem(ctx, c.ClamAVAddr))
	}
	if c.KEKProvider == "file" && runtime.GOOS != "windows" {
		st, err := os.Stat(c.MasterKeyFile)
		if err == nil && st.Mode().Perm()&0o077 != 0 {
			err = fmt.Errorf("permissions %o (want 0400)", st.Mode().Perm())
		}
		check("master key file permissions", err)
	}
	d, err := openDB(ctx, c, "paymesh-doctor")
	if err != nil {
		check("database reachable", err)
		return &exitError{code: 1}
	}
	defer d.Close()
	check("database reachable", nil)
	// A-3: row-level security and the audit triggers only bind a NOSUPERUSER NOBYPASSRLS role.
	// Like the server, which refuses such a role only in production.
	check("database role is subject to row-level security", databaseRoleProblem(ctx, d.Pool), c.Development())
	check("database role does not own the PayMesh tables", databaseOwnerProblem(ctx, d.Pool), true)
	_, pending, err := d.MigrationStatus(ctx, migrations.FS)
	if err == nil && len(pending) > 0 {
		err = fmt.Errorf("%d pending (run 'paymesh migrate up')", len(pending))
	}
	check("migrations applied", err)
	var dbNow time.Time
	if err := d.System(ctx, func(tx db.Tx) error { return tx.QueryRow(ctx, `SELECT now()`).Scan(&dbNow) }); err == nil {
		skew := time.Since(dbNow)
		if skew < 0 {
			skew = -skew
		}
		var serr error
		if skew > 2*time.Second {
			serr = fmt.Errorf("application and database clocks differ by %s (signatures and expiry depend on time; run NTP)", skew.Round(time.Millisecond))
		}
		check("clock skew against the database", serr, skew <= 30*time.Second)
	} else {
		check("clock skew against the database", err)
	}
	v, k, err := openVault(ctx, c, d)
	check("key-encryption key usable", err)
	if err == nil {
		check("stored data keys decryptable with the configured KEK", v.CheckDecryptable(ctx))
		if exists, aerr := auditKeyProblem(ctx, d.Pool, k); exists || aerr != nil {
			check("audit key unwraps with the configured KEK", aerr)
		} else {
			check("audit key unwraps with the configured KEK (skipped: no audit key yet)", nil)
		}
	}
	check("secret pepper configured", func() error {
		if len(c.SecretPepper) == 0 {
			return errors.New("PAYMESH_SECRET_PEPPER is not set (development fallback in use)")
		}
		return nil
	}(), true)
	if len(c.SecretPepperPrevious) > 0 {
		check("secret pepper rotation finished", pepperRotationProblem(ctx, c, d), true)
	}
	check("webhook delivery to private networks disabled", func() error {
		if c.WebhookAllowPrivateNetworks {
			return errors.New("PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS=true (self-hosted development only)")
		}
		return nil
	}(), true)
	if failed > 0 {
		return &exitError{code: 1, msg: fmt.Sprintf("%d check(s) failed", failed)}
	}
	return nil
}

// cmdKeys rotates vault keys (09 §9.1.4) and reports secret pepper rotation (pepper.go).
func cmdKeys(ctx context.Context, args []string) error {
	return subcommand(ctx, "keys", args, map[string]func(context.Context, []string) error{
		"rotate-dek":      keysRotateDEK,
		"rewrap":          keysRewrap,
		"reindex-lookups": keysReindexLookups,
		"pepper-status":   keysPepperStatus,
	})
}

// tenantExists turns a mistyped tenant id into a clear error.
func tenantExists(ctx context.Context, d *db.DB, id string) error {
	var ok bool
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenants WHERE id = $1)`, id).Scan(&ok)
	}); err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no tenant %q in this database ('paymesh init' prints the tenant id, and the dashboard shows it under Settings)", id)
	}
	return nil
}

// keyTenants returns the tenant ids a keys command works on (--tenant or --all).
func keyTenants(ctx context.Context, d *db.DB, tenant string, all bool) ([]string, error) {
	if !all {
		return []string{tenant}, tenantExists(ctx, d, tenant)
	}
	var tenants []string
	err := d.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM tenants ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			tenants = append(tenants, id)
		}
		return rows.Err()
	})
	return tenants, err
}

// keysRotateDEK rotates tenant data keys. Re-encryption also re-hashes lookup hashes still
// derived from DEK v1 (installations from before lookup keys), so every retired DEK, v1
// included, is destroyed.
func keysRotateDEK(ctx context.Context, args []string) error {
	fs := newFlags("keys rotate-dek", "--tenant <ten_...> | --all")
	file := fs.String("config", "", "config file")
	tenant := fs.String("tenant", "", "tenant id")
	allT := fs.Bool("all", false, "rotate every tenant's data key")
	reencrypt := fs.Bool("reencrypt", true, "re-encrypt fields and secrets with the new key, then destroy retired keys")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	if (*tenant == "") == !*allT {
		fs.Usage()
		return errUsage
	}
	c, err := loadConfig(*file, false)
	if err != nil {
		return err
	}
	d, err := openDB(ctx, c, "paymesh-keys")
	if err != nil {
		return err
	}
	defer d.Close()
	v, _, err := openVault(ctx, c, d)
	if err != nil {
		return err
	}
	tenants, err := keyTenants(ctx, d, *tenant, *allT)
	if err != nil {
		return err
	}
	for _, t := range tenants {
		ver, err := v.RotateDEK(ctx, t)
		if err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
		stdout("%s: data key version %d active\n", t, ver)
		if *reencrypt {
			n, err := v.ReencryptFields(ctx, t)
			if err != nil {
				return fmt.Errorf("%s: re-encrypt: %w", t, err)
			}
			destroyed, err := v.DestroyRetired(ctx, t)
			if err != nil {
				return fmt.Errorf("%s: destroy retired keys: %w", t, err)
			}
			stdout("%s: %d value(s) re-encrypted or re-hashed, retired versions destroyed: %v\n", t, n, destroyed)
		}
		if err := d.System(ctx, func(tx db.Tx) error {
			_, err := audit.Write(ctx, tx, audit.Event{TenantID: t, ActorType: audit.ActorSystem, ActorID: "paymesh-cli",
				Action: "vault.dek_rotated", ObjectType: "tenant", ObjectID: t, Details: map[string]any{"version": ver}})
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// keysReindexLookups re-hashes every lookup hash (customer email/phone search) not under the
// tenant's lookup key. With --rotate it replaces the lookup key first, so every hash is
// recomputed, and destroys the old key once nothing uses it.
func keysReindexLookups(ctx context.Context, args []string) error {
	fs := newFlags("keys reindex-lookups", "--tenant <ten_...> | --all [--rotate]")
	file := fs.String("config", "", "config file")
	tenant := fs.String("tenant", "", "tenant id")
	allT := fs.Bool("all", false, "re-index every tenant")
	rotate := fs.Bool("rotate", false, "replace the lookup key and recompute every lookup hash")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	if (*tenant == "") == !*allT {
		fs.Usage()
		return errUsage
	}
	c, err := loadConfig(*file, false)
	if err != nil {
		return err
	}
	d, err := openDB(ctx, c, "paymesh-keys")
	if err != nil {
		return err
	}
	defer d.Close()
	v, _, err := openVault(ctx, c, d)
	if err != nil {
		return err
	}
	tenants, err := keyTenants(ctx, d, *tenant, *allT)
	if err != nil {
		return err
	}
	for _, t := range tenants {
		n, err := v.ReindexLookups(ctx, t, *rotate)
		if err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
		stdout("%s: %d lookup hash(es) rewritten\n", t, n)
		if err := d.System(ctx, func(tx db.Tx) error {
			_, err := audit.Write(ctx, tx, audit.Event{TenantID: t, ActorType: audit.ActorSystem, ActorID: "paymesh-cli",
				Action: "vault.lookups_reindexed", ObjectType: "tenant", ObjectID: t, Details: map[string]any{"rewritten": n, "rotated": *rotate}})
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// keysRewrap re-wraps every data and lookup key with the configured KEK after a KEK change. The
// previous KEK is given as a key file so wrapped keys can still be opened.
func keysRewrap(ctx context.Context, args []string) error {
	fs := newFlags("keys rewrap", "--old-master-key-file <path>")
	file := fs.String("config", "", "config file")
	oldFile := fs.String("old-master-key-file", "", "previous master key file (file KEK provider)")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	if *oldFile == "" {
		fs.Usage()
		return errUsage
	}
	c, err := loadConfig(*file, false)
	if err != nil {
		return err
	}
	d, err := openDB(ctx, c, "paymesh-keys")
	if err != nil {
		return err
	}
	defer d.Close()
	newK, err := buildKEK(c)
	if err != nil {
		return err
	}
	raw, err := vault.LoadKeyFile(*oldFile)
	if err != nil {
		return err
	}
	oldK, err := vault.NewLocalKEK(raw)
	if err != nil {
		return err
	}
	v := vault.New(d, newK, oldK)
	n, err := v.RewrapAll(ctx)
	if err != nil {
		return err
	}
	m, err := resealMFA(ctx, d, v)
	if err != nil {
		return fmt.Errorf("re-seal MFA secrets: %w", err)
	}
	q, err := resealJobs(ctx, d, v)
	if err != nil {
		return fmt.Errorf("re-seal queued e-mail: %w", err)
	}
	stdout("re-wrapped %d data/lookup key(s), %d MFA secret(s) and %d queued e-mail(s) with %s; keep the old key file until a verified backup exists\n", n, m, q, newK.ID())
	return d.System(ctx, func(tx db.Tx) error {
		_, err := audit.Write(ctx, tx, audit.Event{ActorType: audit.ActorSystem, ActorID: "paymesh-cli", Action: "vault.kek_rewrapped",
			Details: map[string]any{"data_keys": n, "mfa_secrets": m, "queued_emails": q, "kek_id": newK.ID()}})
		return err
	})
}

// resealJobs re-encrypts the messages and password reset requests that still wait in the job queue.
func resealJobs(ctx context.Context, d *db.DB, v *vault.Vault) (n int, err error) {
	purposes := map[string]func(string) string{notify.JobKind: notify.Purpose, auth.ResetJobKind: auth.ResetPurpose}
	err = d.System(ctx, func(tx db.Tx) error {
		type row struct{ id, kind, job, sealed string }
		rows, err := tx.Query(ctx, `SELECT id::text, kind, coalesce(payload->>'id',''), coalesce(payload->>'sealed','') FROM jobs
			WHERE kind = ANY($1) ORDER BY id FOR UPDATE`, slices.Collect(maps.Keys(purposes)))
		if err != nil {
			return err
		}
		all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (x row, err error) {
			return x, r.Scan(&x.id, &x.kind, &x.job, &x.sealed)
		})
		if err != nil {
			return err
		}
		for _, r := range all {
			blob, err := base64.StdEncoding.DecodeString(r.sealed)
			if err != nil {
				continue
			}
			plain, err := v.OpenGlobal(ctx, purposes[r.kind](r.job), blob)
			if err != nil {
				continue // of an earlier key: it cannot be sent either way
			}
			if blob, err = v.SealGlobal(ctx, purposes[r.kind](r.job), plain); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE jobs SET payload = jsonb_set(payload, '{sealed}', to_jsonb($2::text)) WHERE id::text = $1`,
				r.id, base64.StdEncoding.EncodeToString(blob)); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// resealMFA re-encrypts users' TOTP secrets (deployment-level envelope encryption) with the
// primary KEK.
func resealMFA(ctx context.Context, d *db.DB, v *vault.Vault) (int, error) {
	n := 0
	for _, col := range []string{"mfa_secret_enc", "mfa_pending_enc"} {
		c, err := resealMFAColumn(ctx, d, v, col)
		if err != nil {
			return n, err
		}
		n += c
	}
	return n, nil
}

func resealMFAColumn(ctx context.Context, d *db.DB, v *vault.Vault, col string) (int, error) {
	n := 0
	err := d.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, `+col+` FROM users WHERE `+col+` IS NOT NULL ORDER BY id FOR UPDATE`)
		if err != nil {
			return err
		}
		type row struct {
			id  string
			enc []byte
		}
		var all []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.enc); err != nil {
				rows.Close()
				return err
			}
			all = append(all, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range all {
			plain, err := v.OpenGlobal(ctx, mfaPurpose(r.id), r.enc)
			if err != nil {
				return fmt.Errorf("user %s: %w", r.id, err)
			}
			enc, err := v.SealGlobal(ctx, mfaPurpose(r.id), plain)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE users SET `+col+` = $2 WHERE id = $1`, r.id, enc); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// cmdAudit (paymesh audit verify|anchor) is in audit_anchor.go.
