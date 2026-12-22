package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/golive"
)

// Database and deployment checks shared by `paymesh doctor` and the startup warnings of
// `paymesh serve`.

// rowQuerier is the part of a pool or transaction the role checks need (catalog reads only, so
// no tenant scope is involved).
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// errPrivilegedRole is returned when the database role PayMesh connects as is a superuser or
// has BYPASSRLS: PostgreSQL then skips row-level security (tenant isolation, 16 §16.2) and a
// superuser can also disable the append-only audit triggers (09 §9.4).
var errPrivilegedRole = errors.New("privileged database role")

// databaseRoleProblem fails when the connected role bypasses row-level security.
func databaseRoleProblem(ctx context.Context, q rowQuerier) error {
	var name string
	var super, bypass bool
	if err := q.QueryRow(ctx, `SELECT rolname, rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).
		Scan(&name, &super, &bypass); err != nil {
		return fmt.Errorf("reading the database role: %w", err)
	}
	var what []string
	if super {
		what = append(what, "a superuser")
	}
	if bypass {
		what = append(what, "BYPASSRLS")
	}
	if len(what) == 0 {
		return nil
	}
	return fmt.Errorf("%w: role %q is %s, so row-level security and the audit triggers do not apply to it: connect as "+
		"a NOSUPERUSER NOBYPASSRLS role (docs/operations/database-roles.md)", errPrivilegedRole, name, strings.Join(what, " and "))
}

// databaseOwnerProblem warns when the connected role owns the PayMesh tables (or is a member of
// their owner): an owner can switch off FORCE ROW LEVEL SECURITY and drop the audit triggers,
// so a separate application role that only has data privileges is safer.
func databaseOwnerProblem(ctx context.Context, q rowQuerier) error {
	var owner *string
	if err := q.QueryRow(ctx, `SELECT pg_get_userbyid(c.relowner) FROM pg_class c
		WHERE c.oid = to_regclass('audit_events') AND pg_has_role(c.relowner, 'USAGE')`).Scan(&owner); err != nil {
		if errors.Is(db.NotFound(err), db.ErrNotFound) {
			return nil // not the owner, or the schema is not migrated yet
		}
		return fmt.Errorf("reading the table owner: %w", err)
	}
	if owner == nil {
		return nil
	}
	return fmt.Errorf("the application connects as the owner of the PayMesh tables (%s), which can alter row-level security "+
		"and the audit triggers: run migrations as the owner and serve as a separate role (docs/operations/database-roles.md)", *owner)
}

// auditKeyProblem checks that k unwraps the newest audit key (table audit_keys, 09 §9.4). Every
// audit event is signed with it, so a KEK that cannot open it (a different master key, a Vault
// Transit key that lost the version) makes audit writes, and the requests that write them, fail.
// exists is false when no key has been created yet (the first signed event creates one) or the
// schema predates audit keys.
func auditKeyProblem(ctx context.Context, q rowQuerier, k audit.KEK) (exists bool, err error) {
	var present bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('audit_keys') IS NOT NULL`).Scan(&present); err != nil {
		return false, fmt.Errorf("reading audit_keys: %w", err)
	}
	if !present {
		return false, nil
	}
	var version int32
	var wrapped []byte
	var kekID string
	err = q.QueryRow(ctx, `SELECT version, wrapped_key, kek_id FROM audit_keys ORDER BY version DESC LIMIT 1`).Scan(&version, &wrapped, &kekID)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return true, fmt.Errorf("reading audit_keys: %w", err)
	}
	if kekID != k.ID() {
		return true, fmt.Errorf("audit key version %d is wrapped by key-encryption key %s, not the configured %s: re-wrap it "+
			"with 'paymesh keys rewrap --old-master-key-file <previous key>'", version, kekID, k.ID())
	}
	key, err := k.Unwrap(ctx, wrapped)
	if err != nil {
		return true, fmt.Errorf("audit key version %d: unwrap: %w", version, err)
	}
	defer clear(key)
	if len(key) != 32 {
		return true, fmt.Errorf("audit key version %d: unwrapped key has %d bytes, want 32", version, len(key))
	}
	return true, nil
}

// checkFunc records one doctor check; warnOnly reports a problem without failing the run.
type checkFunc func(name string, err error, warnOnly ...bool)

// configChecks are the doctor checks that need only the configuration. In production the
// loader already refuses a published pepper and a plain-http Vault address; development only
// warns, so the sandbox quick start keeps working.
func configChecks(c *config.Config, check checkFunc) {
	dev := c.Development()
	var err error
	if len(c.SecretPepper) > 0 && config.PublishedPepper(c.SecretPepper) {
		err = errors.New("PAYMESH_SECRET_PEPPER is the example value published in the PayMesh repository: " +
			"generate your own (openssl rand -base64 32) before you create API keys")
	}
	check("secret pepper is not a published example", err, dev)
	if c.KEKProvider == "vault_transit" {
		err = nil
		if c.VaultAddrPlainHTTP() {
			err = fmt.Errorf("%s is plain http: the Vault token and data keys cross the network unencrypted", c.VaultAddr)
		}
		check("Vault Transit address uses https", err, dev)
	}
	check("session cookie is Secure on https", cookieProblem(c), true)
	err = nil
	if c.MetricsToken == "" {
		err = errors.New("PAYMESH_METRICS_TOKEN is not set: anyone who can reach the listener can read /metrics " +
			"(the bundled proxy configurations block it publicly)")
	}
	check("metrics endpoint requires a token", err, true)
	err = nil
	if c.DatabaseTLSProblem != "" {
		err = errors.New(c.DatabaseTLSProblem)
		if !c.DatabaseRequireVerifiedTLS && !c.Development() {
			err = fmt.Errorf("%w (accepted because PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS=false)", err)
		}
	}
	// `paymesh serve` refuses such a connection when it is enforced (the default in production).
	check("database connection verifies the server certificate", err, !c.DatabaseRequireVerifiedTLS)
}

// goLiveInstance is what the go-live report needs from the configuration.
func goLiveInstance(c *config.Config) golive.Instance {
	return golive.Instance{PublicBaseURL: c.BaseURL(), EnvironmentMode: c.EnvironmentMode, EmailTransport: c.EmailTransport,
		SandboxEnabled: c.SandboxEnabled, Heartbeat: c.HeartbeatURL != ""}
}

// goLiveChecks report the server items of the go-live report. They only warn: doctor also runs
// on development machines, and `paymesh go-live` is the command that fails a pipeline.
func goLiveChecks(c *config.Config, check checkFunc) {
	for _, it := range golive.InstanceItems(goLiveInstance(c)) {
		var err error
		if it.Status != golive.Pass {
			err = errors.New(it.Message)
		}
		check("ready for live payments: "+strings.ToLower(it.Title), err, true)
	}
}

// cookieProblem reports a dashboard session cookie without Secure on an https installation.
func cookieProblem(c *config.Config) error {
	if c.PublicBaseURL != nil && c.PublicBaseURL.Scheme == "https" && !c.SessionSecureCookie {
		return errors.New("PAYMESH_SESSION_SECURE_COOKIE=false although PAYMESH_PUBLIC_BASE_URL is https: unset it so the session cookie is Secure")
	}
	return nil
}

// checkDatabaseSecurity handles, once at startup, the database problems doctor reports. A role
// that bypasses row-level security stops the process with
// PAYMESH_DATABASE_REQUIRE_RESTRICTED_ROLE (the default in production, A-3) and is logged
// otherwise. A connection that does not verify the server certificate is logged: the
// configuration already refused it unless PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS=false (C-10).
func checkDatabaseSecurity(ctx context.Context, c *config.Config, d *db.DB, log *slog.Logger) error {
	if c.DatabaseTLSProblem != "" && !c.Development() {
		log.Warn("database TLS: " + c.DatabaseTLSProblem)
	}
	err := databaseRoleProblem(ctx, d.Pool)
	switch {
	case err == nil:
	case !errors.Is(err, errPrivilegedRole):
		log.Warn("database role check failed", "error", err)
	case c.DatabaseRequireRestrictedRole:
		return &exitError{code: 78, msg: err.Error() + ". Set PAYMESH_DATABASE_REQUIRE_RESTRICTED_ROLE=false to start anyway"}
	case c.Development():
		log.Warn(err.Error())
	default:
		log.Error(err.Error())
	}
	return nil
}
