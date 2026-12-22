package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
)

// Phase 8 exit: RBAC matrix (spec 17.1). These tests check that every route of the OpenAPI
// contract (api/openapi.yaml) enforces its required permission for each dashboard role in both
// environments. The role × permission matrix itself (spec 09 §9.4) is asserted cell by cell in
// internal/auth (TestRBACMatrix); here the contract's x-paymesh-scopes /
// x-paymesh-dashboard-roles are the route table.

type contractOp struct {
	method, path string
	scopes       []string // nil: the contract lists no x-paymesh-scopes
	roles        []string // x-paymesh-dashboard-roles, e.g. "developer (test only)"
	session      bool     // the dashboard session is an accepted credential
}

func loadContractOps(t *testing.T) []contractOp {
	t.Helper()
	b, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Skipf("contract not available: %v", err)
	}
	var doc struct {
		Security []map[string][]string           `yaml:"security"`
		Paths    map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	hasSession := func(sec []map[string][]string) bool {
		for _, s := range sec {
			if _, ok := s["sessionCookie"]; ok {
				return true
			}
		}
		return false
	}
	var ops []contractOp
	for path, methods := range doc.Paths {
		for method, node := range methods {
			switch method {
			case "get", "post", "put", "patch", "delete":
			default:
				continue
			}
			var op struct {
				Scopes   *[]string              `yaml:"x-paymesh-scopes"`
				Roles    []string               `yaml:"x-paymesh-dashboard-roles"`
				Security *[]map[string][]string `yaml:"security"`
			}
			if err := node.Decode(&op); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			o := contractOp{method: strings.ToUpper(method), path: path, roles: op.Roles}
			if op.Scopes != nil {
				o.scopes = append([]string{}, *op.Scopes...)
			}
			if op.Security != nil {
				o.session = hasSession(*op.Security)
			} else {
				o.session = hasSession(doc.Security)
			}
			ops = append(ops, o)
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].path+ops[i].method < ops[j].path+ops[j].method })
	return ops
}

func (o contractOp) key() string { return o.method + " " + o.path }

// rbacRouteExceptions are contract operations whose dashboard access is defined by a rule
// the x-paymesh-* annotations do not express: allowed(role, env).
var rbacRouteExceptions = map[string]func(role, env string) bool{
	// REQ-TEN-003: sub-tenants are managed with platform:act_as or by the owner of the
	// platform tenant; the contract lists x-paymesh-dashboard-roles [owner] only on the POST.
	"GET /v1/admin/tenants": func(role, _ string) bool { return role == auth.RoleOwner },
	// IMPLEMENTATION_NOTES access rules: dashboard users are checked against their role's
	// scopes in the target environment, so a developer lists (and manages) test keys only; the
	// contract lists developer without "(test only)" on the GET.
	"GET /v1/admin/api_keys": func(role, env string) bool {
		return slices.Contains(auth.RoleScopes(role, env), auth.ScopeAPIKeysWrite)
	},
	// A key is authorized in its own environment, whichever environment the session views;
	// the seeded key is a test key.
	"POST /v1/admin/api_keys/{id}/roll": func(role, _ string) bool {
		return slices.Contains(auth.RoleScopes(role, "test"), auth.ScopeAPIKeysWrite)
	},
	"DELETE /v1/admin/api_keys/{id}": func(role, _ string) bool {
		return slices.Contains(auth.RoleScopes(role, "test"), auth.ScopeAPIKeysWrite)
	},
	"PATCH /v1/admin/api_keys/{id}": func(role, _ string) bool {
		return slices.Contains(auth.RoleScopes(role, "test"), auth.ScopeAPIKeysWrite)
	},
}

// rbacScopeOverrides are operations whose handler accepts a weaker scope than the contract
// lists; each is reported as a contract deviation.
var rbacScopeOverrides = map[string][]string{
	// syncPayment accepts payments:read or payments:write (a read-like status inquiry, listed in
	// IdempotencyAllowlist); the contract lists payments:write.
	"POST /v1/payments/{id}/sync": {auth.ScopePaymentsRead},
	// Likewise syncRefund accepts refunds:read; the contract lists refunds:write.
	"POST /v1/refunds/{id}/sync": {auth.ScopeRefundsRead},
	// The sandbox clock is advanced with sandbox:write (owner, admin, developer); the contract
	// lists no scope.
	"POST /v1/admin/sandbox/clock/advance": {auth.ScopeSandbox},
}

// rbacExpected reports whether a dashboard user with role may call op in env according to
// the contract and the spec matrix: the scopes decide when the contract lists any (Principal.Can
// is asserted against spec 09 §9.4 in internal/auth); otherwise the listed dashboard roles
// decide; an operation that lists neither is open to every role.
func rbacExpected(op contractOp, role, env string) bool {
	if ex, ok := rbacRouteExceptions[op.key()]; ok {
		return ex(role, env)
	}
	if sc, ok := rbacScopeOverrides[op.key()]; ok {
		op.scopes = sc
	}
	if len(op.scopes) > 0 {
		if len(op.roles) > 0 && slices.Contains(op.roles, role) {
			// Role-authoritative operations (owner-only sub-tenant creation, REQ-TEN-003).
			return true
		}
		p := &auth.Principal{Kind: auth.KindUser, Role: role, Environment: env}
		for _, s := range op.scopes {
			if !p.Can(s) {
				return false
			}
		}
		return true
	}
	if op.roles != nil {
		return rolesListed(op.roles, role, env)
	}
	return true
}

func rolesListed(roles []string, role, env string) bool {
	for _, r := range roles {
		name, testOnly := strings.CutSuffix(r, " (test only)")
		if name == role && (!testOnly || env == "test") {
			return true
		}
	}
	return false
}

// contractRoleDeviations are operations whose x-paymesh-dashboard-roles differ from the roles
// their x-paymesh-scopes grant under the spec matrix. The server follows the scopes (the spec
// matrix); the list documents the contract annotations that are narrower. A new mismatch
// fails TestRBACContractRolesMatchMatrix.
var contractRoleDeviations = map[string]string{
	// Matrix "Manage connections/credentials": developer test only; contract lists owner, admin.
	"POST /v1/admin/connections/{id}/rotate_credentials": "developer(test)",
	// Matrix "Manage routing policies": developer test only; contract lists owner, admin.
	"PUT /v1/admin/risk_rules": "developer(test)",
	// Sub-tenant creation is owner-only by role (REQ-TEN-003), not by platform:act_as.
	"POST /v1/admin/tenants": "owner",
}

// TestRBACContractRolesMatchMatrix checks, without a database, that every contract operation
// that lists both scopes and dashboard roles lists exactly the roles the matrix grants.
func TestRBACContractRolesMatchMatrix(t *testing.T) {
	// phase 8 exit: RBAC matrix
	ops := loadContractOps(t)
	if len(ops) < 100 {
		t.Fatalf("only %d contract operations parsed", len(ops))
	}
	for _, op := range ops {
		if len(op.scopes) == 0 || op.roles == nil {
			continue
		}
		var diff []string
		for _, role := range auth.Roles {
			for _, env := range []string{"test", "live"} {
				p := &auth.Principal{Kind: auth.KindUser, Role: role, Environment: env}
				byScope := true
				for _, s := range op.scopes {
					byScope = byScope && p.Can(s)
				}
				if byScope != rolesListed(op.roles, role, env) {
					diff = append(diff, fmt.Sprintf("%s(%s)", role, env))
				}
			}
		}
		if len(diff) == 0 {
			if _, ok := contractRoleDeviations[op.key()]; ok {
				t.Errorf("%s: listed as a deviation but now matches the matrix; remove it", op.key())
			}
			continue
		}
		if _, ok := contractRoleDeviations[op.key()]; !ok {
			t.Errorf("%s: x-paymesh-dashboard-roles %v disagree with scopes %v under the spec matrix for %v",
				op.key(), op.roles, op.scopes, diff)
		}
	}
}

// rbacIDPrefixes gives the object id prefix of each path parameter, by path prefix (longest
// match first), so path parameters are well-formed ids of a missing object unless a real one
// was seeded.
var rbacIDPrefixes = []struct{ path, param, prefix string }{
	{"/v1/customers/{id}/payment_methods/{pmt_id}", "pmt_id", "pmt_"},
	{"/v1/admin/reconciliation/items/", "id", "rci_"},
	{"/v1/admin/reconciliation/runs/", "id", "rcn_"},
	{"/v1/admin/routing/decisions/", "id", "rtd_"},
	{"/v1/admin/routing_policies/", "id", "rtp_"},
	{"/v1/admin/blocklists/{list}/entries/", "entry_id", "ble_"},
	{"/v1/admin/webhook_endpoints/", "id", "whe_"},
	{"/v1/admin/connections/", "id", "conn_"},
	{"/v1/admin/events/", "id", "evt_"},
	{"/v1/admin/exports/", "id", "exp_"},
	{"/v1/admin/api_keys/", "id", "key_"},
	{"/v1/admin/users/", "id", "usr_"},
	{"/v1/checkout/sessions/", "id", "cs_"},
	{"/v1/payment_links/", "id", "plink_"},
	{"/v1/payment_pages/", "id", "ppg_"},
	{"/v1/payment_page_orders/", "id", "ppo_"},
	{"/v1/batches/", "id", "bat_"},
	{"/v1/admin/report_schedules/", "id", "rps_"},
	{"/v1/qr_codes/", "id", "qrc_"},
	{"/v1/virtual_accounts/", "id", "vacc_"},
	{"/v1/transfer_recipients/", "id", "trcp_"},
	{"/v1/transfers/", "id", "xfr_"},
	{"/v1/customers/", "id", "cus_"},
	{"/v1/payments/", "id", "pay_"},
	{"/v1/refunds/", "id", "rfd_"},
	{"/v1/mandates/", "id", "mdt_"},
	{"/v1/disputes/", "id", "dsp_"},
	{"/v1/events/", "id", "evt_"},
}

// rbacPathValue fills a path parameter: a seeded object (ids[prefix]) or a well-formed id.
func rbacPathValue(path, param string, ids map[string]string) string {
	if param == "list" {
		return "vpa"
	}
	for _, p := range rbacIDPrefixes {
		if strings.HasPrefix(path, p.path) && p.param == param {
			if v, ok := ids[p.prefix]; ok {
				return v
			}
			return p.prefix + "01JZZZZZZZZZZZZZZZZZZZZZZZ"
		}
	}
	return "x_rbac_" + param
}

// TestRBACRouteEnforcement sends every contract operation that is registered on the core API
// server (payments, refunds, customers, mandates, keys, users, tenant, audit, request logs,
// sandbox) as a dashboard user of every role, in both environments, and asserts that a role
// the contract and the matrix do not allow receives 403 permission_denied, and an allowed
// role never does. Feature-module routes (connections, routing, webhooks, reconciliation,
// exports, ...) are swept the same way against the full binary by the dashboard Playwright
// suite (web/dashboard/e2e/rbac-routes.spec.ts). The users and tenant routes are also sent with
// test, live and restricted API keys.
func TestRBACRouteEnforcement(t *testing.T) {
	// phase 8 exit: RBAC matrix
	ops := loadContractOps(t)
	it := newITest(t)
	it.addConn()
	sk := bearerH(it.key(it.s.TenantID, "test", "secret"))
	testKey, liveKey := sk, bearerH(it.key(it.s.TenantID, "live", "secret"))
	restrictedKey := bearerH(it.key(it.s.TenantID, "live", "restricted", auth.ScopeUsersWrite, auth.ScopeTenantWrite))

	// Real objects for path parameters, so handlers that load the object before authorizing
	// still reach the permission check.
	ids := map[string]string{}
	r := it.call("POST", "/v1/payments", `{"amount":50000,"currency":"INR","order_id":"ord_rbac","payment_method":{"type":"upi","upi":{"flow":"intent"}},
		"return_url":"https://merchant.example/return","confirm":true}`, with(sk, HeaderIdempotencyKey, "rbac-pay")...)
	if r.code != 201 {
		t.Fatalf("payment: %d %s", r.code, r.body)
	}
	ids["pay_"] = r.json(t)["id"].(string)
	r = it.call("POST", "/v1/customers", `{"name":"RBAC"}`, with(sk, HeaderIdempotencyKey, "rbac-cus")...)
	if r.code != 201 {
		t.Fatalf("customer: %d %s", r.code, r.body)
	}
	ids["cus_"] = r.json(t)["id"].(string)
	r = it.call("POST", "/v1/admin/api_keys", `{"name":"rbac","environment":"test"}`, with(sk, HeaderIdempotencyKey, "rbac-key")...)
	if r.code != 201 {
		t.Fatalf("api key: %d %s", r.code, r.body)
	}
	ids["key_"] = r.json(t)["id"].(string)
	// A member that is only the target of user-management calls (never signed in).
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		u, err := auth.CreateUser(it.ctx, tx, "rbac-target@example.com", "Target", "rbac target password 0123", it.s.TenantID, auth.RoleReadOnly)
		if err == nil {
			ids["usr_"] = u.ID
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// One dashboard user per role, signed in once (test environment session; the
	// PayMesh-Environment header selects live per request).
	type sess struct{ cookie, csrf string }
	sessions := map[string]sess{}
	for _, role := range auth.Roles {
		email := "rbac-" + strings.ReplaceAll(role, "_", "-") + "@example.com"
		const pw = "rbac matrix password 0123"
		if err := it.d.System(it.ctx, func(tx db.Tx) error {
			u, err := auth.CreateUser(it.ctx, tx, email, role, pw, it.s.TenantID, role)
			if err != nil || role != auth.RoleSupport {
				return err
			}
			// The matrix allows support refunds "≤ limit"; give it one (TestRBACSupportRefundLimit
			// covers the limit itself and the unset case).
			_, err = tx.Exec(it.ctx, `UPDATE memberships SET refund_limit = 1000000 WHERE user_id = $1 AND tenant_id = $2`, u.ID, it.s.TenantID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		r := it.call("POST", "/v1/auth/login", fmt.Sprintf(`{"email":%q,"password":%q}`, email, pw))
		if r.code != 200 {
			t.Fatalf("login %s: %d %s", role, r.code, r.body)
		}
		res := r.raw.Result()
		_ = res.Body.Close()
		var ck string
		for _, c := range res.Cookies() {
			if c.Name == auth.CookieName {
				ck = c.Value
			}
		}
		sessions[role] = sess{cookie: auth.CookieName + "=" + ck, csrf: r.json(t)["csrf_token"].(string)}
	}

	registered := map[string]bool{}
	for _, p := range it.srv.Patterns() {
		registered[normalizePattern(p)] = true
	}
	checked, n := 0, 0
	for _, op := range ops {
		if !op.session || strings.HasPrefix(op.path, "/v1/auth/") || !strings.HasPrefix(op.path, "/v1/") {
			continue
		}
		if !registered[normalizePattern(op.key())] {
			continue // feature-module route: covered by the Playwright sweep against the full binary
		}
		checked++
		target := op.path
		for {
			i := strings.Index(target, "{")
			if i < 0 {
				break
			}
			j := strings.Index(target[i:], "}") + i
			target = target[:i] + rbacPathValue(op.path, target[i+1:j], ids) + target[j+1:]
		}
		for _, role := range auth.Roles {
			for _, env := range []string{"test", "live"} {
				n++
				s := sessions[role]
				hdr := []string{"Cookie", s.cookie, HeaderEnvironment, env}
				body := ""
				if op.method != http.MethodGet && op.method != http.MethodDelete {
					body = `{}`
				}
				if op.method != http.MethodGet {
					hdr = append(hdr, HeaderCSRF, s.csrf, HeaderIdempotencyKey, fmt.Sprintf("rbac-%d", n))
				}
				r := it.call(op.method, target, body, hdr...)
				want := rbacExpected(op, role, env)
				denied := r.code == http.StatusForbidden && r.errCode() == "permission_denied"
				if env == "live" && strings.HasPrefix(op.path, "/v1/admin/sandbox/") {
					// The sandbox does not exist in live (04 §4.3): resource_missing for everyone.
					if r.code != http.StatusNotFound {
						t.Errorf("%s as %s/live: want 404, got %d %s", op.key(), role, r.code, r.body)
					}
					continue
				}
				if want && denied {
					t.Errorf("%s as %s/%s: allowed by the matrix but got %d %s", op.key(), role, env, r.code, r.body)
				}
				if !want && !denied {
					t.Errorf("%s as %s/%s: not allowed by the matrix but got %d %s", op.key(), role, env, r.code, truncate(string(r.body), 200))
				}
			}
		}
		// Users, roles and tenant settings span both environments: test-mode keys may read them
		// but not change them; restricted keys (the contract lists no scopes) get neither.
		if strings.HasPrefix(op.path, "/v1/admin/users") || op.path == "/v1/admin/tenant" {
			body := ""
			if op.method != http.MethodGet && op.method != http.MethodDelete {
				body = `{}`
			}
			for name, c := range map[string]struct {
				key  []string
				want bool
			}{
				"test secret key":     {testKey, op.method == http.MethodGet},
				"live secret key":     {liveKey, true},
				"live restricted key": {restrictedKey, false},
			} {
				n++
				r := it.call(op.method, target, body, with(c.key, HeaderIdempotencyKey, fmt.Sprintf("rbac-key-%d", n))...)
				if denied := r.code == http.StatusForbidden && r.errCode() == "permission_denied"; denied == c.want {
					t.Errorf("%s with a %s: want allowed=%v, got %d %s", op.key(), name, c.want, r.code, truncate(string(r.body), 200))
				}
			}
		}
	}
	if checked < 30 {
		t.Fatalf("only %d contract operations are registered on the core server", checked)
	}
	t.Logf("checked %d operations × %d roles × 2 environments (%d requests)", checked, len(auth.Roles), n)
}

// TestRBACSupportRefundLimit covers the "≤ limit" cell of the spec matrix (support × Create
// refunds): a support user refunds up to the membership's refund_limit over any 24 hours and
// is refused above it, also when the amount is split into several refunds (09 §9.3); finance
// (✓) is not bounded.
func TestRBACSupportRefundLimit(t *testing.T) {
	// phase 8 exit: RBAC matrix
	it := newITest(t)
	it.addConn()
	sk := bearerH(it.key(it.s.TenantID, "test", "secret"))
	r := it.call("POST", "/v1/payments", `{"amount":50000,"currency":"INR","order_id":"ord_rbac_limit","payment_method":{"type":"upi","upi":{"flow":"intent"}},
		"return_url":"https://merchant.example/return","confirm":true}`, with(sk, HeaderIdempotencyKey, "rbac-limit-pay")...)
	if r.code != 201 {
		t.Fatalf("payment: %d %s", r.code, r.body)
	}
	payID := r.json(t)["id"].(string)
	// The customer approves on the sandbox UPI page; the simulated webhook lands when the
	// sandbox clock moves.
	var sbx string
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		return tx.QueryRow(it.ctx, `SELECT o.id FROM sandbox_objects o JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
			WHERE a.payment_id = $1 AND o.kind = 'payment'`, payID).Scan(&sbx)
	}); err != nil {
		t.Fatal(err)
	}
	page := it.call("GET", "/sandbox/upi/"+sbx, "")
	m := regexp.MustCompile(`name="token" value="([^"]+)"`).FindSubmatch(page.body)
	if m == nil {
		t.Fatalf("no token in sandbox page: %d %s", page.code, page.body)
	}
	req := httptest.NewRequest("POST", "/sandbox/upi/"+sbx, strings.NewReader(url.Values{"token": {string(m[1])}, "action": {"approve"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	it.h.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	if r := it.call("POST", "/v1/admin/sandbox/clock/advance", `{"duration":"5s"}`, with(sk, HeaderIdempotencyKey, "rbac-limit-clk")...); r.code != 200 {
		t.Fatalf("advance: %d %s", r.code, r.body)
	}
	if r := it.call("GET", "/v1/payments/"+payID, "", sk...); r.json(t)["status"] != "succeeded" {
		t.Fatalf("payment not succeeded: %s", r.body)
	}

	login := func(role string, limit *int64) []string {
		email := "limit-" + strings.ReplaceAll(role, "_", "-") + "@example.com"
		const pw = "rbac refund limit password"
		if err := it.d.System(it.ctx, func(tx db.Tx) error {
			u, err := auth.CreateUser(it.ctx, tx, email, role, pw, it.s.TenantID, role)
			if err != nil {
				return err
			}
			_, err = tx.Exec(it.ctx, `UPDATE memberships SET refund_limit = $3 WHERE user_id = $1 AND tenant_id = $2`, u.ID, it.s.TenantID, limit)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		r := it.call("POST", "/v1/auth/login", fmt.Sprintf(`{"email":%q,"password":%q}`, email, pw))
		if r.code != 200 {
			t.Fatalf("login %s: %d %s", role, r.code, r.body)
		}
		res := r.raw.Result()
		_ = res.Body.Close()
		for _, c := range res.Cookies() {
			if c.Name == auth.CookieName {
				return []string{"Cookie", c.Name + "=" + c.Value, HeaderCSRF, r.json(t)["csrf_token"].(string)}
			}
		}
		t.Fatal("no session cookie")
		return nil
	}
	limit := int64(10000)
	support := login(auth.RoleSupport, &limit)
	refund := func(h []string, amount int, key string) resp {
		return it.call("POST", "/v1/payments/"+payID+"/refunds", fmt.Sprintf(`{"amount":%d,"reason":"requested_by_customer"}`, amount),
			with(h, HeaderIdempotencyKey, key)...)
	}
	if r := refund(support, 10001, "rbac-limit-1"); r.code != http.StatusForbidden || r.errCode() != "permission_denied" {
		t.Fatalf("support above limit: %d %s", r.code, r.body)
	}
	if r := refund(support, 4000, "rbac-limit-2"); r.code != http.StatusCreated {
		t.Fatalf("support below limit: %d %s", r.code, r.body)
	}
	if r := refund(support, 6000, "rbac-limit-2b"); r.code != http.StatusCreated {
		t.Fatalf("support up to the limit in a second refund: %d %s", r.code, r.body)
	}
	// Split refunds add up: 10000 already refunded in the last 24 hours, so one more unit is refused.
	if r := refund(support, 1, "rbac-limit-2c"); r.code != http.StatusForbidden || r.errCode() != "permission_denied" ||
		!strings.Contains(string(r.body), "per 24 hours") {
		t.Fatalf("support split refunds above limit: %d %s", r.code, r.body)
	}
	finance := login(auth.RoleFinance, nil)
	if r := refund(finance, 20000, "rbac-limit-3"); r.code != http.StatusCreated {
		t.Fatalf("finance (unbounded): %d %s", r.code, r.body)
	}
	readOnly := login(auth.RoleReadOnly, nil)
	if r := refund(readOnly, 100, "rbac-limit-4"); r.code != http.StatusForbidden || r.errCode() != "permission_denied" {
		t.Fatalf("read_only refund: %d %s", r.code, r.body)
	}

	// Support without a configured limit fails closed: "≤ limit" with no limit is no refund.
	// An admin then sets the limit through the API (audited), and it applies on the next request.
	const unlimitedEmail = "limit-unset-support@example.com"
	unset := func() []string {
		const pw = "rbac refund limit password"
		if err := it.d.System(it.ctx, func(tx db.Tx) error {
			_, err := auth.CreateUser(it.ctx, tx, unlimitedEmail, "support", pw, it.s.TenantID, auth.RoleSupport)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		r := it.call("POST", "/v1/auth/login", fmt.Sprintf(`{"email":%q,"password":%q}`, unlimitedEmail, pw))
		res := r.raw.Result()
		_ = res.Body.Close()
		for _, c := range res.Cookies() {
			if c.Name == auth.CookieName {
				return []string{"Cookie", c.Name + "=" + c.Value, HeaderCSRF, r.json(t)["csrf_token"].(string)}
			}
		}
		t.Fatalf("login: %d %s", r.code, r.body)
		return nil
	}()
	if r := refund(unset, 100, "rbac-limit-5"); r.code != http.StatusForbidden || r.errCode() != "permission_denied" {
		t.Fatalf("support without refund_limit: %d %s", r.code, r.body)
	}
	var userID string
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		return tx.QueryRow(it.ctx, `SELECT id FROM users WHERE email = $1`, unlimitedEmail).Scan(&userID)
	}); err != nil {
		t.Fatal(err)
	}
	// Memberships span both environments: a live secret key (test keys cannot manage users).
	lk := bearerH(it.key(it.s.TenantID, "live", "secret"))
	if r := it.call("PATCH", "/v1/admin/users/"+userID, `{"refund_limit":-1}`, lk...); r.code != http.StatusBadRequest || r.errCode() != "invalid_request" {
		t.Fatalf("negative refund_limit: %d %s", r.code, r.body)
	}
	r = it.call("PATCH", "/v1/admin/users/"+userID, `{"refund_limit":5000}`, lk...)
	if r.code != http.StatusOK {
		t.Fatalf("set refund_limit: %d %s", r.code, r.body)
	}
	if got, _ := r.json(t)["refund_limit"].(float64); got != 5000 {
		t.Fatalf("refund_limit in response = %v: %s", r.json(t)["refund_limit"], r.body)
	}
	var audited int
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		return tx.QueryRow(it.ctx, `SELECT count(*) FROM audit_events WHERE action = 'user.refund_limit_changed' AND object_id = $1`, userID).Scan(&audited)
	}); err != nil {
		t.Fatal(err)
	}
	if audited != 1 {
		t.Fatalf("user.refund_limit_changed audit rows = %d", audited)
	}
	if r := refund(unset, 5001, "rbac-limit-6"); r.code != http.StatusForbidden || r.errCode() != "permission_denied" {
		t.Fatalf("support above the new limit: %d %s", r.code, r.body)
	}
	if r := refund(unset, 5000, "rbac-limit-7"); r.code != http.StatusCreated {
		t.Fatalf("support at the new limit: %d %s", r.code, r.body)
	}
}

// rbacGoldenPath is the route × role × environment expectation table the dashboard's
// Playwright suite sweeps against the full binary (web/dashboard/e2e/rbac-routes.spec.ts), so
// the TypeScript side carries no copy of the rules above.
const rbacGoldenPath = "../../web/dashboard/e2e/fixtures/rbac-expectations.json"

type rbacGoldenOp struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	// Allowed lists, per environment, the dashboard roles that must not get permission_denied;
	// every other role must.
	Allowed map[string][]string `json:"allowed"`
	// SandboxOnly: in live the route answers resource_missing for every role.
	SandboxOnly bool `json:"sandbox_only,omitempty"`
}

func rbacGolden(t *testing.T) []byte {
	t.Helper()
	var out struct {
		Comment    string         `json:"_comment"`
		Roles      []string       `json:"roles"`
		Operations []rbacGoldenOp `json:"operations"`
	}
	out.Comment = "Generated by internal/api TestRBACExpectationsGolden from api/openapi.yaml and the spec 09 §9.4 matrix; " +
		"regenerate with PAYMESH_UPDATE_GOLDEN=1 go test ./internal/api -run TestRBACExpectationsGolden"
	out.Roles = auth.Roles
	for _, op := range loadContractOps(t) {
		if !op.session || strings.HasPrefix(op.path, "/v1/auth/") || !strings.HasPrefix(op.path, "/v1/") {
			continue
		}
		g := rbacGoldenOp{Method: op.method, Path: op.path, Allowed: map[string][]string{}, SandboxOnly: strings.HasPrefix(op.path, "/v1/admin/sandbox/")}
		for _, env := range []string{"test", "live"} {
			g.Allowed[env] = []string{}
			for _, role := range auth.Roles {
				if rbacExpected(op, role, env) {
					g.Allowed[env] = append(g.Allowed[env], role)
				}
			}
		}
		out.Operations = append(out.Operations, g)
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

// TestRBACExpectationsGolden keeps the Playwright sweep's expectation table in step with the
// contract and the matrix.
func TestRBACExpectationsGolden(t *testing.T) {
	// phase 8 exit: RBAC matrix
	want := rbacGolden(t)
	if os.Getenv("PAYMESH_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(rbacGoldenPath, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(rbacGoldenPath)
	if err != nil {
		t.Fatalf("%v (regenerate with PAYMESH_UPDATE_GOLDEN=1)", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is stale; regenerate with PAYMESH_UPDATE_GOLDEN=1 go test ./internal/api -run TestRBACExpectationsGolden", rbacGoldenPath)
	}
}
