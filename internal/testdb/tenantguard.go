package testdb

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
)

// TenantGuard is the test-only query interceptor of spec 16 §16.2 (TST-TEN-003): inside a
// tenant-scoped transaction (db.Tenant, db.TenantRead, or a System transaction switched with
// db.SetScope) every statement that touches a tenant table (a table with row-level security)
// must carry the scope's tenant id as a bound parameter next to a tenant_id reference.
// Row-level security already hides other tenants' rows; the guard enforces the second layer
// ("every query also filters tenant_id", 0001_init.sql), so a query that would leak without RLS
// fails in tests.
//
// System transactions (app.bypass_rls = on) legitimately span tenants and are not checked, nor
// are statements outside a transaction. The guard follows each connection's scope from the
// statements internal/db issues (begin, the set_config calls, commit/rollback); it is a
// pgx.QueryTracer and pgx.BatchTracer installed on the pool, so it needs no product hook.
//
// Statements on the tables in envTables must also bind the scope's environment next to an
// environment reference: a test credential must not reach live API keys or request logs even
// on a connection that bypasses row-level security (a superuser DSN).
//
// A violating statement is rejected before it reaches the server (its context is cancelled,
// so the caller sees a "context already done" error) and recorded; the test fails at cleanup
// with every distinct violation.
type TenantGuard struct {
	// Reject cancels violating statements (default true). When false they are only recorded.
	Reject bool

	mu         sync.Mutex
	tables     map[string]bool
	conns      map[*pgx.Conn]connScope
	checked    int
	violations []Violation
	seen       map[string]bool
}

// Violation is a tenant-scoped statement on a tenant table without the tenant_id parameter
// (or, on an envTables table, without the environment parameter).
type Violation struct {
	TenantID string
	Tables   []string
	SQL      string
	// Missing is the predicate the statement lacks: "tenant_id" or "environment".
	Missing string
}

func (v Violation) String() string {
	return fmt.Sprintf("tenant %s, tables %v, missing %s: %s", v.TenantID, v.Tables, v.Missing, oneLine(v.SQL))
}

type connScope struct {
	system bool
	tenant string
	env    string
}

// envTables are tenant tables whose statements must also filter on the scope's environment.
var envTables = map[string]bool{"api_keys": true, "request_logs": true}

// ErrTenantGuard is the cause recorded for rejected statements.
var ErrTenantGuard = errors.New("testdb: tenant guard rejected a statement on a tenant table without a tenant_id parameter")

// NewTenantGuard returns a guard that rejects violations. Tables are loaded by Load.
func NewTenantGuard() *TenantGuard {
	return &TenantGuard{Reject: true, tables: map[string]bool{}, conns: map[*pgx.Conn]connScope{}, seen: map[string]bool{}}
}

// Load reads the tenant tables (row-level security enabled) from the catalog.
func (g *TenantGuard) Load(ctx context.Context, d *db.DB) error {
	rows, err := d.Pool.Query(ctx, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relrowsecurity AND c.relkind IN ('r','p') AND NOT c.relispartition`)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, n := range names {
		g.tables[n] = true
	}
	return nil
}

// Tables returns the guarded tables (sorted).
func (g *TenantGuard) Tables() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.tables))
	for t := range g.tables {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// Checked returns how many tenant-scoped statements on tenant tables the guard inspected.
func (g *TenantGuard) Checked() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.checked
}

// Violations returns the distinct violations so far.
func (g *TenantGuard) Violations() []Violation {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Violation(nil), g.violations...)
}

// Reset forgets recorded violations (for tests that provoke one on purpose).
func (g *TenantGuard) Reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.violations, g.seen = nil, map[string]bool{}
}

// TraceQueryStart implements pgx.QueryTracer.
func (g *TenantGuard) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if g.check(conn, data.SQL, data.Args) {
		return ctx
	}
	return rejected(ctx)
}

// TraceQueryEnd implements pgx.QueryTracer.
func (g *TenantGuard) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TraceBatchStart implements pgx.BatchTracer: every queued statement is checked up front.
func (g *TenantGuard) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil {
		return ctx
	}
	ok := true
	for _, q := range data.Batch.QueuedQueries {
		if !g.check(conn, q.SQL, q.Arguments) {
			ok = false
		}
	}
	if ok {
		return ctx
	}
	return rejected(ctx)
}

// TraceBatchQuery implements pgx.BatchTracer.
func (g *TenantGuard) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

// TraceBatchEnd implements pgx.BatchTracer.
func (g *TenantGuard) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func rejected(ctx context.Context) context.Context {
	c, cancel := context.WithCancelCause(ctx)
	cancel(ErrTenantGuard)
	return c
}

// check tracks the connection scope and reports whether the statement may run.
func (g *TenantGuard) check(conn *pgx.Conn, sql string, args []any) bool {
	head := strings.ToLower(strings.TrimSpace(sql))
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case strings.HasPrefix(head, "begin"), head == "commit", head == "rollback", strings.HasPrefix(head, "end"):
		delete(g.conns, conn)
		return true
	case strings.Contains(head, "set_config('app.bypass_rls', 'on'"):
		g.conns[conn] = connScope{system: true}
		return true
	case strings.Contains(head, "set_config('app.tenant_id'"):
		t, env := scopeArgs(args)
		g.conns[conn] = connScope{tenant: t, env: env}
		return true
	}
	sc, ok := g.conns[conn]
	if !ok || sc.system || sc.tenant == "" {
		return true
	}
	tables := g.referenced(sql)
	if len(tables) == 0 {
		return true
	}
	g.checked++
	lower := strings.ToLower(sql)
	missing := ""
	switch {
	case !strings.Contains(lower, "tenant_id") || !bindsValue(args, sc.tenant):
		missing = "tenant_id"
	case sc.env != "" && slices.ContainsFunc(tables, func(t string) bool { return envTables[t] }) &&
		(!strings.Contains(lower, "environment") || !bindsValue(args, sc.env)):
		missing = "environment"
	default:
		return true
	}
	key := sql
	if !g.seen[key] {
		g.seen[key] = true
		g.violations = append(g.violations, Violation{TenantID: sc.tenant, Tables: tables, SQL: sql, Missing: missing})
	}
	return !g.Reject
}

// scopeArgs returns the tenant id and environment bound by the scope's set_config statement.
func scopeArgs(args []any) (tenant, env string) {
	var strs []string
	for _, a := range args {
		if s, ok := a.(string); ok {
			strs = append(strs, s)
		}
	}
	if len(strs) > 0 {
		tenant = strs[0]
	}
	if len(strs) > 1 {
		env = strs[1]
	}
	return tenant, env
}

var (
	reLiteral = regexp.MustCompile(`'(?:[^']|'')*'`)
	reLine    = regexp.MustCompile(`--[^\n]*`)
	reBlock   = regexp.MustCompile(`(?s)/\*.*?\*/`)
	reTable   = regexp.MustCompile(`\b(?:from|join|update|into|using)\s+(?:only\s+)?(?:public\.)?"?([a-z_][a-z0-9_]*)"?`)
	reList    = regexp.MustCompile(`\bfrom\s+([a-z_][a-z0-9_. "]*(?:,\s*[a-z_][a-z0-9_. "]*)+)`)
	reSpace   = regexp.MustCompile(`\s+`)
)

// referenced returns the tenant tables a statement reads or writes.
func (g *TenantGuard) referenced(sql string) []string {
	s := strings.ToLower(sql)
	s = reBlock.ReplaceAllString(s, " ")
	s = reLine.ReplaceAllString(s, " ")
	s = reLiteral.ReplaceAllString(s, "''")
	found := map[string]bool{}
	for _, m := range reTable.FindAllStringSubmatch(s, -1) {
		if g.tables[m[1]] {
			found[m[1]] = true
		}
	}
	// FROM a x, b y
	for _, m := range reList.FindAllStringSubmatch(s, -1) {
		for _, part := range strings.Split(m[1], ",") {
			f := strings.Fields(strings.ReplaceAll(part, `"`, ""))
			if len(f) > 0 {
				name := strings.TrimPrefix(f[0], "public.")
				if g.tables[name] {
					found[name] = true
				}
			}
		}
	}
	out := make([]string, 0, len(found))
	for t := range found {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// bindsValue reports whether one of the bound arguments is (or contains) want.
func bindsValue(args []any, want string) bool {
	for _, a := range args {
		if containsValue(reflect.ValueOf(a), want, 0) {
			return true
		}
	}
	return false
}

func containsValue(v reflect.Value, want string, depth int) bool {
	if !v.IsValid() || depth > 3 {
		return false
	}
	switch v.Kind() {
	case reflect.String:
		return v.String() == want
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return false
		}
		return containsValue(v.Elem(), want, depth+1)
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return false
		}
		for i := 0; i < v.Len(); i++ {
			if containsValue(v.Index(i), want, depth+1) {
				return true
			}
		}
	case reflect.Map: // pgx.NamedArgs
		it := v.MapRange()
		for it.Next() {
			if containsValue(it.Value(), want, depth+1) {
				return true
			}
		}
	}
	return false
}

func oneLine(s string) string {
	s = strings.TrimSpace(reSpace.ReplaceAllString(s, " "))
	if len(s) > 400 {
		s = s[:400] + "…"
	}
	return s
}
