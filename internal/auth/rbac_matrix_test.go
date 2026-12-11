package auth

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Phase 8 exit: RBAC matrix (spec 17.1). specRBACMatrix is the role × permission table of spec
// 09 §9.4, copied verbatim; TestRBACMatrixIsSpecVerbatim keeps it identical to the spec file.
const specRBACMatrix = `| Permission | owner | admin | developer | finance | support | read_only | auditor |
|---|---|---|---|---|---|---|---|
| View payments | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Create refunds | ✓ | ✓ | test only | ✓ | ≤ limit | | |
| Manage connections/credentials | ✓ | ✓ | test only | | | | |
| Manage routing policies | ✓ | ✓ | test only | | | | |
| Manage webhooks | ✓ | ✓ | ✓ | | | | |
| Manage API keys | ✓ | ✓ | test only | | | | |
| Reconciliation resolve | ✓ | ✓ | | ✓ | | | |
| Exports | ✓ | ✓ | | ✓ | | | ✓ |
| Users and roles | ✓ | ✓ | | | | | |
| View audit log | ✓ | ✓ | | | | | ✓ |
| Enable parallel-on-unknown / auto-refund duplicates | ✓ | | | | | | |`

// specPermission maps each spec row to the scope that implements it in Go and the permission
// key of the dashboard's client-side mirror (web/dashboard/src/lib/permissions.ts).
var specPermission = map[string]struct{ scope, ts string }{
	"View payments":                  {ScopePaymentsRead, "payments:view"},
	"Create refunds":                 {ScopeRefundsWrite, "refunds:create"},
	"Manage connections/credentials": {ScopeConnectionsWrite, "connections:manage"},
	"Manage routing policies":        {ScopeRoutingWrite, "routing:manage"},
	"Manage webhooks":                {ScopeWebhooksWrite, "webhooks:manage"},
	"Manage API keys":                {ScopeAPIKeysWrite, "api_keys:manage"},
	"Reconciliation resolve":         {ScopeReconWrite, "reconciliation:resolve"},
	"Exports":                        {ScopeExports, "exports"},
	"Users and roles":                {ScopeUsersWrite, "users:manage"},
	"View audit log":                 {ScopeAuditRead, "audit:view"},
	"Enable parallel-on-unknown / auto-refund duplicates": {ScopeTenantDangerous, "tenant:dangerous"},
}

// Cell values of the spec table.
const (
	cellYes      = "✓"
	cellTestOnly = "test only"
	cellLimited  = "≤ limit"
	cellNo       = ""
)

type matrixRow struct {
	permission string
	cells      map[string]string // role → cell
}

// parseMatrix parses a markdown table whose header is "| Permission | <roles...> |".
func parseMatrix(t *testing.T, table string) (roles []string, rows []matrixRow) {
	t.Helper()
	split := func(line string) []string {
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(strings.TrimSuffix(line, "|"), "|")
		parts := strings.Split(line, "|")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return parts
	}
	lines := strings.Split(strings.TrimSpace(table), "\n")
	if len(lines) < 3 {
		t.Fatalf("matrix has %d lines", len(lines))
	}
	head := split(lines[0])
	if head[0] != "Permission" {
		t.Fatalf("matrix header %q", lines[0])
	}
	roles = head[1:]
	for _, l := range lines[2:] {
		c := split(l)
		if len(c) != len(head) {
			t.Fatalf("matrix row %q has %d cells, want %d", l, len(c), len(head))
		}
		r := matrixRow{permission: c[0], cells: map[string]string{}}
		for i, role := range roles {
			switch v := c[i+1]; v {
			case cellYes, cellTestOnly, cellLimited, cellNo:
				r.cells[role] = v
			default:
				t.Fatalf("matrix row %q: unknown cell %q", c[0], v)
			}
		}
		rows = append(rows, r)
	}
	return roles, rows
}

// TestRBACMatrixIsSpecVerbatim checks the table above is the spec's table, character for
// character, so a spec change fails this test until the matrix (and code) follow.
func TestRBACMatrixIsSpecVerbatim(t *testing.T) {
	// phase 8 exit: RBAC matrix
	b, err := os.ReadFile("../../docs/PayMesh_Specification.md")
	if err != nil {
		t.Skipf("spec not available: %v", err)
	}
	spec := string(b)
	i := strings.Index(spec, "## 9.4 Access control")
	if i < 0 {
		t.Fatal("spec section 9.4 not found")
	}
	sec := spec[i:]
	start := strings.Index(sec, "| Permission |")
	if start < 0 {
		t.Fatal("RBAC table not found in spec 9.4")
	}
	sec = sec[start:]
	end := strings.Index(sec, "\n\n")
	if end < 0 {
		end = len(sec)
	}
	if got := strings.TrimSpace(sec[:end]); got != specRBACMatrix {
		t.Fatalf("spec 09 §9.4 RBAC table changed; update specRBACMatrix and the role grants.\nspec:\n%s", got)
	}
}

// TestRBACMatrix asserts every cell of the spec matrix against Principal.Can for dashboard
// users, in both environments.
func TestRBACMatrix(t *testing.T) {
	// phase 8 exit: RBAC matrix
	roles, rows := parseMatrix(t, specRBACMatrix)
	if !slices.Equal(roles, Roles) {
		t.Fatalf("spec roles %v, Go roles %v", roles, Roles)
	}
	if len(rows) != len(specPermission) {
		t.Fatalf("spec has %d permissions, mapping has %d", len(rows), len(specPermission))
	}
	for _, row := range rows {
		m, ok := specPermission[row.permission]
		if !ok {
			t.Fatalf("no scope mapping for spec permission %q", row.permission)
		}
		for _, role := range roles {
			cell := row.cells[role]
			for _, env := range []string{"live", "test"} {
				want := false
				switch cell {
				case cellYes:
					want = true
				case cellTestOnly:
					want = env == "test"
				case cellLimited:
					// Granted; the amount bound is the membership's refund_limit, enforced by the
					// refund engine (TestRBACSupportRefundLimit in internal/api).
					want = true
				}
				p := &Principal{Kind: KindUser, Role: role, Environment: env}
				t.Run(row.permission+"/"+role+"/"+env, func(t *testing.T) {
					if got := p.Can(m.scope); got != want {
						t.Errorf("%s (%s) as %s in %s: Can=%v, spec cell %q", row.permission, m.scope, role, env, got, cell)
					}
				})
			}
		}
	}
	// Unknown roles hold nothing.
	if (&Principal{Kind: KindUser, Role: "superuser", Environment: "test"}).Can(ScopePaymentsRead) {
		t.Fatal("unknown role granted a scope")
	}
	// Only owners hold tenant:dangerous; unrestricted secret keys never do (they act for the
	// tenant, not for an owner).
	if (&Principal{Kind: KindAPIKey, KeyKind: "secret"}).Can(ScopeTenantDangerous) {
		t.Fatal("secret key holds tenant:dangerous")
	}
}

// TestRBACMatrixDashboardMirror asserts the dashboard's client-side permission table
// (web/dashboard/src/lib/permissions.ts) equals the spec matrix, so the UI hides exactly the
// controls the server refuses.
func TestRBACMatrixDashboardMirror(t *testing.T) {
	// phase 8 exit: RBAC matrix
	b, err := os.ReadFile("../../web/dashboard/src/lib/permissions.ts")
	if err != nil {
		t.Skipf("dashboard source not available: %v", err)
	}
	src := string(b)
	i := strings.Index(src, "const MATRIX")
	if i < 0 {
		t.Fatal("MATRIX not found in permissions.ts")
	}
	body := src[i:]
	body = body[strings.Index(body, "{")+1 : strings.Index(body, "\n};")]
	lineRe := regexp.MustCompile(`^\s*'?([a-z_:]+)'?\s*:\s*\{(.*)\},?\s*$`)
	cellRe := regexp.MustCompile(`([a-z_]+)\s*:\s*(true|'test_only'|'limited')`)
	ts := map[string]map[string]string{}
	for _, l := range strings.Split(body, "\n") {
		if s := strings.TrimSpace(l); s == "" || strings.HasPrefix(s, "//") {
			continue
		}
		m := lineRe.FindStringSubmatch(l)
		if m == nil {
			t.Fatalf("cannot parse permissions.ts MATRIX line %q", l)
		}
		cells := map[string]string{}
		for _, c := range cellRe.FindAllStringSubmatch(m[2], -1) {
			cells[c[1]] = strings.Trim(c[2], "'")
		}
		ts[m[1]] = cells
	}
	// Not rows of the spec's matrix: these follow the scope the server asks for.
	for key, scopes := range map[string][]string{"payment_links:manage": {ScopePaymentsWrite}, "disputes:answer": {ScopeDisputesWrite},
		"payments:manage": {ScopePaymentsWrite}, "customers:manage": {ScopeCustomersWrite}, "mandates:manage": {ScopeMandatesWrite},
		"customers:read_pii": {ScopeCustomersPII}, "customers:export_data": {ScopeExports, ScopeCustomersPII}} {
		has := func(role, env string) bool {
			for _, sc := range scopes {
				if !slices.Contains(RoleScopes(role, env), sc) {
					return false
				}
			}
			return true
		}
		for _, role := range Roles {
			want := ""
			switch {
			case has(role, "live"):
				want = "true"
			case has(role, "test"):
				want = "test_only"
			}
			if got := ts[key][role]; got != want {
				t.Errorf("permissions.ts %s.%s = %q, want %q", key, role, got, want)
			}
		}
		delete(ts, key)
	}
	_, rows := parseMatrix(t, specRBACMatrix)
	if len(ts) != len(rows) {
		t.Errorf("permissions.ts has %d permissions, spec has %d", len(ts), len(rows))
	}
	tsCell := map[string]string{cellYes: "true", cellTestOnly: "test_only", cellLimited: "limited", cellNo: ""}
	for _, row := range rows {
		key := specPermission[row.permission].ts
		got, ok := ts[key]
		if !ok {
			t.Errorf("permissions.ts lacks %q (spec %q)", key, row.permission)
			continue
		}
		for _, role := range Roles {
			if want := tsCell[row.cells[role]]; got[role] != want {
				t.Errorf("permissions.ts %s.%s = %q, spec cell %q", key, role, got[role], row.cells[role])
			}
		}
		for role := range got {
			if !ValidRole(role) {
				t.Errorf("permissions.ts %s lists unknown role %q", key, role)
			}
		}
	}
	rolesRe := regexp.MustCompile(`export const ROLES = \[([^\]]*)\]`)
	m := rolesRe.FindStringSubmatch(src)
	if m == nil {
		t.Fatal("ROLES not found in permissions.ts")
	}
	var tsRoles []string
	for _, r := range strings.Split(m[1], ",") {
		if r = strings.Trim(strings.TrimSpace(r), "'"); r != "" {
			tsRoles = append(tsRoles, r)
		}
	}
	if !slices.Equal(tsRoles, Roles) {
		t.Errorf("permissions.ts ROLES %v, Go %v", tsRoles, Roles)
	}
}
