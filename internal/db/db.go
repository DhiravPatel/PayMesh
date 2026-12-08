// Package db wraps the PostgreSQL pool. Every tenant-scoped statement runs inside a
// transaction that sets app.tenant_id / app.environment (row-level security, 16 §16.2); system
// work that legitimately spans tenants (job claiming, migrations, CLI) uses System, which sets
// app.bypass_rls for that transaction only.
package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options configures the pool.
type Options struct {
	URL             string
	MaxConns        int32
	MinConns        int32
	MaxConnLifetime time.Duration
	// StatementTimeout bounds every statement (default 15 s).
	StatementTimeout time.Duration
	ApplicationName  string
	// BackgroundConns bounds the connections that Background work uses (0: no bound).
	BackgroundConns int32
	// Tracer, when set, is installed on every connection (tests: testdb's tenant guard).
	Tracer pgx.QueryTracer
}

// DB is the shared pool.
type DB struct {
	Pool *pgxpool.Pool

	background chan struct{} // slots of Background work; nil: unbounded
	wait       gauge
	wakeups    *wakeups
}

// Open connects and verifies the database.
func Open(ctx context.Context, o Options) (*DB, error) {
	if o.URL == "" {
		return nil, errors.New("database URL is required (PAYMESH_DATABASE_URL)")
	}
	cfg, err := pgxpool.ParseConfig(o.URL)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}
	if o.MaxConns > 0 {
		cfg.MaxConns = o.MaxConns
	}
	if o.MinConns > 0 {
		cfg.MinConns = o.MinConns
	}
	if o.MaxConnLifetime > 0 {
		cfg.MaxConnLifetime = o.MaxConnLifetime
	}
	st := o.StatementTimeout
	if st <= 0 {
		st = 15 * time.Second
	}
	app := o.ApplicationName
	if app == "" {
		app = "paymesh"
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = app
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = fmt.Sprint(st.Milliseconds())
	cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "60000"
	cfg.ConnConfig.RuntimeParams["TimeZone"] = "UTC"
	if o.Tracer != nil {
		cfg.ConnConfig.Tracer = o.Tracer
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect database: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	d := &DB{Pool: pool}
	d.wakeups = &wakeups{send: d.notify}
	if o.BackgroundConns > 0 {
		d.background = make(chan struct{}, o.BackgroundConns)
	}
	return d, nil
}

// Close closes the pool.
func (d *DB) Close() {
	if d != nil && d.Pool != nil {
		d.Pool.Close()
	}
}

// Tx is the query interface handed to callbacks.
type Tx = pgx.Tx

// Scope identifies the tenant context of a transaction.
type Scope struct {
	TenantID    string
	Environment string
}

func (s Scope) valid() error {
	if s.TenantID == "" {
		return errors.New("db: tenant scope without tenant_id")
	}
	if s.Environment != "test" && s.Environment != "live" {
		return fmt.Errorf("db: invalid environment %q", s.Environment)
	}
	return nil
}

// Tenant runs fn in a transaction scoped to one tenant and environment.
func (d *DB) Tenant(ctx context.Context, s Scope, fn func(tx Tx) error) error {
	return d.tenant(ctx, pgx.TxOptions{}, s, fn)
}

// TenantRead is Tenant with a read-only transaction.
func (d *DB) TenantRead(ctx context.Context, s Scope, fn func(tx Tx) error) error {
	return d.tenant(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly}, s, fn)
}

func (d *DB) tenant(ctx context.Context, opts pgx.TxOptions, s Scope, fn func(tx Tx) error) error {
	if err := s.valid(); err != nil {
		return err
	}
	return d.run(ctx, opts, statement{`SELECT set_config('app.tenant_id', $1, true), set_config('app.environment', $2, true)`,
		[]any{s.TenantID, s.Environment}}, fn)
}

// System runs fn with row-level security bypassed for this transaction only. Use for work that
// spans tenants (job claiming, key lookup before the tenant is known, migrations, CLI).
func (d *DB) System(ctx context.Context, fn func(tx Tx) error) error {
	return d.run(ctx, pgx.TxOptions{}, statement{sql: `SELECT set_config('app.bypass_rls', 'on', true)`}, fn)
}

// SetScope switches a System transaction into a tenant scope (drops the bypass).
func SetScope(ctx context.Context, tx Tx, s Scope) error {
	if err := s.valid(); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT set_config('app.bypass_rls', 'off', true), set_config('app.tenant_id', $1, true), set_config('app.environment', $2, true)`,
		s.TenantID, s.Environment)
	return err
}

// KeepUpdatedAt makes the updates of this transaction leave updated_at as it is. It is for
// rewrites that are no activity of the record, such as re-encryption: retention periods count
// from updated_at.
func KeepUpdatedAt(ctx context.Context, tx Tx) error {
	_, err := tx.Exec(ctx, `SELECT set_config('app.keep_updated_at', 'on', true)`)
	return err
}

func (d *DB) run(ctx context.Context, opts pgx.TxOptions, scope statement, fn func(tx Tx) error) error {
	const maxRetries = 3
	var err error
	for i := 0; i < maxRetries; i++ {
		var hooked *hookTx
		hooked, err = d.attempt(ctx, opts, scope, fn)
		if err == nil {
			hooked.committed()
			return nil
		}
		if !retryable(err) || ctx.Err() != nil {
			return err
		}
		time.Sleep(time.Duration(10*(i+1)) * time.Millisecond)
	}
	return err
}

func (d *DB) attempt(ctx context.Context, opts pgx.TxOptions, scope statement, fn func(tx Tx) error) (*hookTx, error) {
	conn, release, err := d.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release() // also when fn panics
	tx := &hookTx{conn: conn.Conn(), opts: opts, scope: scope, wakeups: d.wakeups}
	done := false
	defer func() {
		if !done {
			tx.rollback(ctx)
		}
	}()
	if err := fn(tx); err != nil {
		return nil, err
	}
	if err := tx.commit(ctx); err != nil {
		return nil, err
	}
	done = true
	return tx, nil
}

// retryable reports serialization failures and deadlocks, which are safe to retry because the
// whole transaction is re-run.
func retryable(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "40001" || pg.Code == "40P01"
	}
	return false
}

// IsUniqueViolation reports a unique constraint violation, optionally of a named constraint.
func IsUniqueViolation(err error, constraint ...string) bool {
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23505" {
		return false
	}
	if len(constraint) == 0 {
		return true
	}
	for _, c := range constraint {
		if pg.ConstraintName == c || strings.Contains(pg.ConstraintName, c) {
			return true
		}
	}
	return false
}

// IsCheckViolation reports a CHECK constraint violation.
func IsCheckViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23514"
}

// IsUnstorableText reports text PostgreSQL cannot store: a NUL character (22021
// character_not_in_repertoire in text, 22P05 untranslatable_character in jsonb) or a byte
// sequence invalid in the database encoding.
func IsUnstorableText(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "22021" || pg.Code == "22P05")
}

// ErrNotFound is returned by helpers when no row matches.
var ErrNotFound = errors.New("not found")

// NotFound converts pgx.ErrNoRows to ErrNotFound.
func NotFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// Ping checks connectivity (readiness probe).
func (d *DB) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return d.Pool.Ping(ctx)
}
