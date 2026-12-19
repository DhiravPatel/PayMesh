package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// migrationLockID is the advisory lock key held while migrating ("paymesh" in ASCII).
const migrationLockID int64 = 0x7061796d657368

// Migration is one forward-only SQL file.
type Migration struct {
	Version  string // file name without .sql, e.g. 0001_init
	SQL      string
	Checksum string
}

// AppliedMigration is a row of schema_migrations.
type AppliedMigration struct {
	Version   string
	Checksum  string
	AppliedAt time.Time
}

// LoadMigrations reads *.sql files from fsys in lexical order.
func LoadMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var out []Migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		b, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		out = append(out, Migration{Version: strings.TrimSuffix(e.Name(), ".sql"), SQL: string(b), Checksum: hex.EncodeToString(sum[:])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// MigrationStatus reports applied and pending migrations.
func (d *DB) MigrationStatus(ctx context.Context, fsys fs.FS) (applied []AppliedMigration, pending []Migration, err error) {
	all, err := LoadMigrations(fsys)
	if err != nil {
		return nil, nil, err
	}
	if err := d.ensureMigrationsTable(ctx); err != nil {
		return nil, nil, err
	}
	rows, err := d.Pool.Query(ctx, `SELECT version, checksum, applied_at FROM schema_migrations ORDER BY version`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	done := map[string]AppliedMigration{}
	for rows.Next() {
		var a AppliedMigration
		if err := rows.Scan(&a.Version, &a.Checksum, &a.AppliedAt); err != nil {
			return nil, nil, err
		}
		applied = append(applied, a)
		done[a.Version] = a
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for _, m := range all {
		a, ok := done[m.Version]
		if !ok {
			pending = append(pending, m)
			continue
		}
		if a.Checksum != m.Checksum {
			return nil, nil, fmt.Errorf("migration %s was modified after being applied (checksum %s, file %s)", m.Version, a.Checksum[:12], m.Checksum[:12])
		}
	}
	return applied, pending, nil
}

func (d *DB) ensureMigrationsTable(ctx context.Context) error {
	// PostgreSQL checks CREATE on the schema even when the table exists, and the application
	// role has no CREATE (docs/operations/database-roles.md): create the table only when missing.
	var exists bool
	if err := d.Pool.QueryRow(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err := d.Pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`)
	return err
}

// A migration waits at most migrationLockTimeout for a table: the payments that come after it wait
// behind it. It is then rolled back and tried again. Variables for tests.
var (
	migrationLockTimeout = 5 * time.Second
	migrationTries       = 10
)

// Migrate applies pending migrations, each in its own transaction, under a session advisory
// lock so concurrent replicas cannot race. It returns the versions applied.
func (d *DB) Migrate(ctx context.Context, fsys fs.FS, logf func(format string, args ...any)) ([]string, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	conn, err := d.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	// Building an index on a large table takes minutes.
	if _, err := conn.Exec(ctx, `SET statement_timeout = 0`); err != nil {
		return nil, err
	}
	defer func() { _, _ = conn.Exec(context.Background(), `RESET statement_timeout`) }()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLockID); err != nil {
		return nil, fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, migrationLockID)
	}()
	_, pending, err := d.MigrationStatus(ctx, fsys)
	if err != nil {
		return nil, err
	}
	var applied []string
	for _, m := range pending {
		start := time.Now()
		err := applyMigration(ctx, conn.Conn(), m)
		for try := 1; try < migrationTries && isLockConflict(err); try++ {
			logf("migration %s: a table it changes is in use; trying again", m.Version)
			select {
			case <-ctx.Done():
				return applied, ctx.Err()
			case <-time.After(migrationLockTimeout):
			}
			err = applyMigration(ctx, conn.Conn(), m)
		}
		if err != nil {
			return applied, fmt.Errorf("migration %s: %w", m.Version, err)
		}
		logf("applied migration %s in %s", m.Version, time.Since(start).Round(time.Millisecond))
		applied = append(applied, m.Version)
	}
	return applied, nil
}

func applyMigration(ctx context.Context, conn *pgx.Conn, m Migration) error {
	return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.bypass_rls', 'on', true), set_config('lock_timeout', $1::bigint::text, true)`,
			migrationLockTimeout.Milliseconds()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, m.SQL); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, checksum) VALUES ($1, $2)`, m.Version, m.Checksum)
		return err
	})
}

// isLockConflict: the migration lost a lock to running requests (a timeout, or a deadlock it was chosen to
// end). Its transaction was rolled back, so it can be applied again.
func isLockConflict(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "55P03" || pg.Code == "40P01") // lock_not_available, deadlock_detected
}

// EnsurePartitions creates the missing monthly partitions of payments, from this month to
// monthsAhead months ahead, and returns how many it created. The application role may call it
// (migration 0019).
func (d *DB) EnsurePartitions(ctx context.Context, monthsAhead int) (created int, err error) {
	err = d.System(ctx, func(tx Tx) error {
		return tx.QueryRow(ctx, `SELECT pm_create_payment_partitions($1)`, monthsAhead).Scan(&created)
	})
	return created, err
}
