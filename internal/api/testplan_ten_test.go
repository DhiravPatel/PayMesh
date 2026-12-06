package api

import (
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// Tenant isolation over HTTP (spec 12 §12.5.5).

// addConnFor adds an active sandbox connection to scope s.
func (it *itest) tenConn(s db.Scope) string {
	it.t.Helper()
	id := ids.New(ids.Connection)
	err := it.d.Tenant(it.ctx, s, func(tx db.Tx) error {
		if _, err := tx.Exec(it.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies, settings, routing_order)
			VALUES ($1,$2,$3,'sandbox','Sandbox','active',$4,'{INR}','{}',0)`, id, s.TenantID, s.Environment,
			`{"upi":["intent","qr","collect"],"card":[],"netbanking":[],"wallet":[]}`); err != nil {
			return err
		}
		return it.v.PutSecrets(it.ctx, tx, vault.SecretRef{Scope: s, OwnerType: "connection", OwnerID: id},
			map[string][]byte{"webhook_secret": []byte("whsec_test_0123456789abcdef0123456789")}, 0)
	})
	if err != nil {
		it.t.Fatal(err)
	}
	return id
}

// newPayment creates an unconfirmed payment over HTTP and returns its id.
func (it *itest) tenPayment(h []string, order, idem string) string {
	it.t.Helper()
	r := it.call("POST", "/v1/payments", `{"amount":1000,"currency":"INR","order_id":"`+order+`","payment_method":"upi","confirm":false}`,
		with(h, HeaderIdempotencyKey, idem)...)
	if r.code != 201 {
		it.t.Fatalf("create payment %s: %d %s", order, r.code, r.body)
	}
	return r.json(it.t)["id"].(string)
}

func TestTenantIsolationTestPlan(t *testing.T) {
	it := newITest(t)
	it.addConn()
	tenantA := it.s.TenantID
	tenantB := testdb.SeedTenant(t, it.d, "ten_iso_b")
	it.tenConn(db.Scope{TenantID: tenantB, Environment: "test"})
	a := bearerH(it.key(tenantA, "test", "secret"))
	b := bearerH(it.key(tenantB, "test", "secret"))

	payB := it.tenPayment(b, "ord_b_1", "b-1")
	r := it.call("POST", "/v1/customers", `{"name":"Bea","email":"bea@example.com"}`, with(b, HeaderIdempotencyKey, "cus-b")...)
	if r.code != 201 {
		t.Fatalf("customer B: %d %s", r.code, r.body)
	}
	cusB := r.json(t)["id"].(string)

	// TST-TEN-001: tenant A key GET tenant B payment → 404 resource_missing.
	t.Run("TST-TEN-001", func(t *testing.T) {
		for _, path := range []string{"/v1/payments/" + payB, "/v1/payments/" + payB + "/timeline", "/v1/customers/" + cusB} {
			r := it.call("GET", path, "", a...)
			if r.code != 404 || r.errCode() != "resource_missing" {
				t.Fatalf("A read %s: %d %s", path, r.code, r.body)
			}
			if strings.Contains(string(r.body), "ord_b_1") || strings.Contains(string(r.body), "bea@example.com") {
				t.Fatalf("404 body leaks B data: %s", r.body)
			}
		}
		if r := it.call("GET", "/v1/payments/"+payB, "", b...); r.code != 200 {
			t.Fatalf("owner read: %d %s", r.code, r.body)
		}
	})

	// TST-TEN-002: tenant A refunds tenant B payment → 404.
	t.Run("TST-TEN-002", func(t *testing.T) {
		r := it.call("POST", "/v1/payments/"+payB+"/refunds", `{"amount":100}`, with(a, HeaderIdempotencyKey, "a-ref-1")...)
		if r.code != 404 || r.errCode() != "resource_missing" {
			t.Fatalf("A refund via payment path: %d %s", r.code, r.body)
		}
		r = it.call("POST", "/v1/refunds", `{"payment_id":"`+payB+`","amount":100}`, with(a, HeaderIdempotencyKey, "a-ref-2")...)
		if r.code != 404 || r.errCode() != "resource_missing" {
			t.Fatalf("A refund via /v1/refunds: %d %s", r.code, r.body)
		}
		var n int
		if err := it.d.System(it.ctx, func(tx db.Tx) error {
			return tx.QueryRow(it.ctx, `SELECT count(*) FROM refunds WHERE payment_id = $1`, payB).Scan(&n)
		}); err != nil || n != 0 {
			t.Fatalf("refund rows on B's payment: %d %v", n, err)
		}
		// For B itself the payment exists: the answer is a state error, not 404 (so the 404 above
		// is isolation, not a missing payment).
		r = it.call("POST", "/v1/payments/"+payB+"/refunds", `{"amount":100}`, with(b, HeaderIdempotencyKey, "b-ref-1")...)
		if r.code == 404 || r.code < 400 {
			t.Fatalf("B refund of its unpaid payment: %d %s", r.code, r.body)
		}
	})

	// TST-TEN-004: test key on live payment ID → 404.
	t.Run("TST-TEN-004", func(t *testing.T) {
		it.tenConn(db.Scope{TenantID: tenantA, Environment: "live"})
		live := bearerH(it.key(tenantA, "live", "secret"))
		payLive := it.tenPayment(live, "ord_live_1", "live-1")
		for _, tc := range []struct{ method, path, body string }{
			{"GET", "/v1/payments/" + payLive, ""},
			{"POST", "/v1/payments/" + payLive + "/cancel", `{}`},
			{"POST", "/v1/payments/" + payLive + "/refunds", `{"amount":100}`},
		} {
			r := it.call(tc.method, tc.path, tc.body, with(a, HeaderIdempotencyKey, "t-"+tc.method+tc.path)...)
			if r.code != 404 || r.errCode() != "resource_missing" {
				t.Fatalf("test key %s %s: %d %s", tc.method, tc.path, r.code, r.body)
			}
		}
		if r := it.call("GET", "/v1/payments/"+payLive, "", live...); r.code != 200 || r.json(t)["livemode"] != true {
			t.Fatalf("live key read: %d %s", r.code, r.body)
		}
	})

	// TST-TEN-009: platform key acts as child tenant; acting as non-child → 403.
	t.Run("TST-TEN-009", func(t *testing.T) {
		platform := bearerH(it.key(tenantA, "test", "restricted", auth.ScopePlatformActAs, auth.ScopePaymentsRead, auth.ScopePaymentsWrite))
		r := it.call("POST", "/v1/admin/tenants", `{"name":"Child Shop","country":"IN","default_currency":"INR","timezone":"Asia/Kolkata"}`,
			with(platform, HeaderIdempotencyKey, "child-1")...)
		if r.code != 201 {
			t.Fatalf("create child: %d %s", r.code, r.body)
		}
		child := r.json(t)["id"].(string)
		if r.json(t)["parent_tenant_id"] != tenantA {
			t.Fatalf("child parent: %s", r.body)
		}
		it.tenConn(db.Scope{TenantID: child, Environment: "test"})
		asChild := with(platform, HeaderTenant, child)
		payChild := it.tenPayment(asChild, "ord_child_1", "child-pay-1")
		var owner string
		if err := it.d.System(it.ctx, func(tx db.Tx) error {
			return tx.QueryRow(it.ctx, `SELECT tenant_id FROM payments WHERE id = $1`, payChild).Scan(&owner)
		}); err != nil || owner != child {
			t.Fatalf("payment created as child belongs to %q (%v), want %s", owner, err, child)
		}
		if r := it.call("GET", "/v1/payments/"+payChild, "", asChild...); r.code != 200 {
			t.Fatalf("platform reads child payment: %d %s", r.code, r.body)
		}
		// Without the header the platform key sees its own tenant only.
		if r := it.call("GET", "/v1/payments/"+payChild, "", platform...); r.code != 404 {
			t.Fatalf("platform without act-as read child payment: %d %s", r.code, r.body)
		}
		// Non-child (a sibling tenant with no parent) → 403.
		for name, h := range map[string][]string{
			"non-child":         with(platform, HeaderTenant, tenantB),
			"unknown tenant":    with(platform, HeaderTenant, "ten_does_not_exist"),
			"secret key, child": with(a, HeaderTenant, child),
		} {
			if r := it.call("GET", "/v1/payments", "", h...); r.code != 403 || r.errCode() != "permission_denied" {
				t.Fatalf("%s: %d %s", name, r.code, r.body)
			}
		}
		// The child's own key cannot act on its parent.
		ck := bearerH(it.key(child, "test", "secret"))
		if r := it.call("GET", "/v1/payments", "", with(ck, HeaderTenant, tenantA)...); r.code != 403 {
			t.Fatalf("child acting on parent: %d %s", r.code, r.body)
		}
	})
}

// TST-TEN-003: tenant A lists payments → only A's; every statement the list runs on a tenant
// table binds tenant A's id next to a tenant_id predicate (testdb.TenantGuard rejects the rest).
func TestTenantListUsesTenantPredicate(t *testing.T) {
	t.Setenv(testdb.GuardEnv, "1")
	it := newITest(t)
	g := testdb.GuardOf(it.d)
	if g == nil {
		t.Fatal("tenant guard not installed")
	}
	tenantA := it.s.TenantID
	tenantB := testdb.SeedTenant(t, it.d, "ten_list_b")
	a := bearerH(it.key(tenantA, "test", "secret"))
	// Seed directly (system scope) so the assertion covers the list path only.
	seed := func(tenant string, n int) []string {
		var out []string
		for i := 0; i < n; i++ {
			id := ids.New(ids.Payment)
			out = append(out, id)
			if err := it.d.System(it.ctx, func(tx db.Tx) error {
				_, err := tx.Exec(it.ctx, `INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at)
					VALUES ($1,$2,'test',$1,1000,'INR','created','automatic',now() + interval '1 hour')`, id, tenant)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	mine := seed(tenantA, 3)
	theirs := seed(tenantB, 5)
	g.Reset()
	before := g.Checked()

	for _, q := range []string{"/v1/payments?limit=100", "/v1/payments?limit=2", "/v1/payments?status=created&currency=INR",
		"/v1/payments?q=" + theirs[0], "/v1/payments?order_id=" + theirs[1]} {
		r := it.call("GET", q, "", a...)
		if r.code != 200 {
			t.Fatalf("list %s: %d %s", q, r.code, r.body)
		}
		for _, id := range theirs {
			if strings.Contains(string(r.body), id) {
				t.Fatalf("list %s returned tenant B payment %s", q, id)
			}
		}
		if q == "/v1/payments?limit=100" {
			for _, id := range mine {
				if !strings.Contains(string(r.body), id) {
					t.Fatalf("list misses own payment %s: %s", id, r.body)
				}
			}
		}
	}
	if g.Checked() == before {
		t.Fatal("the tenant guard inspected no statement: the list did not run in a tenant scope")
	}
	for _, v := range g.Violations() {
		t.Errorf("list path statement without a tenant_id parameter: %s", v)
	}
	g.Reset()
}
