// Package testdb provisions throwaway PostgreSQL databases for integration tests.
//
// Set PAYMESH_TEST_DATABASE_URL to an administrative DSN (for example
// postgres://postgres@localhost:5432/paymesh_test). Each call creates a fresh database owned by
// a non-superuser role (so row-level security applies exactly as in production), runs all
// migrations as that role, and drops the database when the test finishes. Without the variable
// the test is skipped.
package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/migrations"
)

const appRole = "paymesh_test_app"

// appPassword is fixed so test packages running in parallel never invalidate each other's
// connections by resetting the shared role's password. The role exists only on test servers.
const appPassword = "paymesh_test_app_pw" //nolint:gosec // G101: throwaway role on test servers only

// URL returns the admin DSN or skips the test.
func URL(t testing.TB) string {
	u := os.Getenv("PAYMESH_TEST_DATABASE_URL")
	if u == "" {
		t.Skip("PAYMESH_TEST_DATABASE_URL not set; skipping integration test")
	}
	return u
}

// GuardEnv enables the tenant guard (TenantGuard) for every database New creates: "1" rejects
// violating statements, "report" only records them; both fail the test at cleanup.
const GuardEnv = "PAYMESH_TEST_TENANT_GUARD"

var (
	guardsMu sync.Mutex
	guards   = map[*db.DB]*TenantGuard{}
)

// GuardOf returns the tenant guard installed on d (nil when the guard is off).
func GuardOf(d *db.DB) *TenantGuard {
	guardsMu.Lock()
	defer guardsMu.Unlock()
	return guards[d]
}

// NewGuarded is New with the tenant guard enabled regardless of PAYMESH_TEST_TENANT_GUARD.
func NewGuarded(t testing.TB) (*db.DB, *TenantGuard) {
	t.Helper()
	d := newDB(t, true)
	return d, GuardOf(d)
}

// New creates a migrated database and returns a pool connected as the non-superuser owner.
// With PAYMESH_TEST_TENANT_GUARD set the tenant guard is installed (see TenantGuard).
func New(t testing.TB) *db.DB {
	t.Helper()
	return newDB(t, os.Getenv(GuardEnv) != "")
}

func newDB(t testing.TB, guarded bool) *db.DB {
	t.Helper()
	admin := URL(t)
	// Creating and migrating a database takes about a second on an idle machine; the generous
	// bound only keeps a heavily loaded CI host (many packages migrating at once) from failing
	// tests in setup. go test -timeout still bounds the whole run.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	ac, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("testdb: connect admin: %v", err)
	}
	defer ac.Close(ctx)
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "paymesh_t_" + hex.EncodeToString(b)
	pw := appPassword
	// Test packages run in parallel against one server: serialise the role setup (catalog updates
	// to one pg_authid row race with "tuple concurrently updated"). Every package connects to the
	// same admin database, so a session advisory lock there covers them all.
	if _, err := ac.Exec(ctx, `SELECT pg_advisory_lock(7140431)`); err != nil {
		t.Fatalf("testdb: lock: %v", err)
	}
	if _, err := ac.Exec(ctx, fmt.Sprintf(`DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%s') THEN
			CREATE ROLE %s LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '%s';
		ELSE
			ALTER ROLE %s LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '%s';
		END IF; END $$`, appRole, appRole, pw, appRole, pw)); err != nil {
		// Concurrent packages may race on CREATE ROLE; retry the ALTER once.
		if _, err2 := ac.Exec(ctx, fmt.Sprintf(`ALTER ROLE %s LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '%s'`, appRole, pw)); err2 != nil {
			t.Fatalf("testdb: role: %v", err)
		}
	}
	if _, err := ac.Exec(ctx, `SELECT pg_advisory_unlock(7140431)`); err != nil {
		t.Fatalf("testdb: unlock: %v", err)
	}
	if _, err := ac.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s OWNER %s`, name, appRole)); err != nil {
		t.Fatalf("testdb: create database: %v", err)
	}
	t.Cleanup(func() {
		c2, cancel2 := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel2()
		ac2, err := pgx.Connect(c2, admin)
		if err != nil {
			return
		}
		defer ac2.Close(c2)
		_, _ = ac2.Exec(c2, fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, name))
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(appRole, pw)
	u.Path = "/" + name
	q := u.Query()
	if q.Get("sslmode") == "" {
		q.Set("sslmode", "disable")
	}
	u.RawQuery = q.Encode()
	opts := db.Options{URL: u.String(), MaxConns: 10, ApplicationName: "paymesh-test"}
	var g *TenantGuard
	if guarded {
		g = NewTenantGuard()
		g.Reject = os.Getenv(GuardEnv) != "report"
		opts.Tracer = g
	}
	d, err := db.Open(ctx, opts)
	if err != nil {
		t.Fatalf("testdb: open: %v", err)
	}
	t.Cleanup(d.Close)
	if _, err := d.Migrate(ctx, migrations.FS, nil); err != nil {
		t.Fatalf("testdb: migrate: %v", err)
	}
	if g != nil {
		if err := g.Load(ctx, d); err != nil {
			t.Fatalf("testdb: tenant guard: %v", err)
		}
		guardsMu.Lock()
		guards[d] = g
		guardsMu.Unlock()
		// Registered after d.Close, so it runs before it (cleanups are LIFO) but after every
		// cleanup the test registers later (servers, workers).
		t.Cleanup(func() {
			guardsMu.Lock()
			delete(guards, d)
			guardsMu.Unlock()
			for _, v := range g.Violations() {
				t.Errorf("TST-TEN-003 tenant guard: statement on a tenant table without its scope parameter: %s", v)
			}
		})
	}
	return d
}

// Lookup opens a second, small pool to d's database, like the server's lookup pool: connection and
// tenant cache misses inside an open transaction use it. With one pool, as many payments at once
// as it has connections would each hold one and wait for another, for ever.
func Lookup(t testing.TB, d *db.DB) *db.DB {
	t.Helper()
	l, err := db.Open(context.Background(), db.Options{URL: d.Pool.Config().ConnString(), MaxConns: 4, ApplicationName: "paymesh-test-lookup"})
	if err != nil {
		t.Fatalf("testdb: lookup pool: %v", err)
	}
	t.Cleanup(l.Close)
	return l
}

// SeedTenant inserts a tenant row and returns its id.
func SeedTenant(t testing.TB, d *db.DB, id string) string {
	t.Helper()
	err := d.System(context.Background(), func(tx db.Tx) error {
		_, err := tx.Exec(context.Background(), `INSERT INTO tenants (id, name, country, default_currency, api_version)
			VALUES ($1, $2, 'IN', 'INR', '2026-12-01') ON CONFLICT DO NOTHING`, id, "Tenant "+strings.TrimPrefix(id, "ten_"))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}
