package exports

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// TST-TEN-007: an export job for tenant A contains zero tenant B rows although B has 1M rows
// (50k unless PAYMESH_TEST_FULL=1) in the same period, with ids interleaved in A's id range, so
// only the tenant predicate (and RLS behind it) keeps them out. The tenant guard checks every
// statement of the export path binds A's tenant id.
func TestExportExcludesOtherTenantRows(t *testing.T) {
	d, g := testdb.NewGuarded(t)
	ctx := context.Background()
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	e := &env{t: t, ctx: ctx, d: d, v: v, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_exp_a"), Environment: "test"}}
	e.s = New(d, v, files.New(d, v), nil)
	e.s.PageSize = 1000
	e.mux = http.NewServeMux()
	e.s.Routes(e.mux)
	tenantB := testdb.SeedTenant(t, d, "ten_exp_b")

	bRows := 50_000
	if os.Getenv("PAYMESH_TEST_FULL") == "1" {
		bRows = 1_000_000
	}
	now := time.Now().UTC()
	var mine []string
	for i := 0; i < 3; i++ {
		id := ids.New(ids.Payment)
		mine = append(mine, id)
		e.exec(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at, created_at)
			VALUES ($1,$2,'test',$1,1000,'INR','created','automatic',$3,$3)`, id, e.sc.TenantID, now.Add(-time.Duration(i+1)*time.Second))
	}
	cusA := ids.New(ids.Customer)
	e.exec(`INSERT INTO customers (id, tenant_id, environment, reference, created_at) VALUES ($1,$2,'test','a-1',$3)`, cusA, e.sc.TenantID, now)
	// B's ids share A's ULID time prefix (same millisecond range), so the id bounds of the
	// export's keyset scan do not exclude them.
	prefix := ids.ULIDAt(now)[:10]
	start := time.Now()
	// One INSERT … SELECT generate_series per table; the bulk load may exceed the pool's 15 s
	// statement timeout (1M rows, or a busy CI database), so lift it for this transaction.
	if err := d.System(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '10min'`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at, created_at)
			SELECT 'pay_' || $2 || upper(substr(md5(i::text), 1, 16)), $1, 'test', 'ord_b_' || i, 100 + i, 'INR', 'created', 'automatic',
				$3::timestamptz, $3::timestamptz - make_interval(secs => (i % 50) / 10.0)
			FROM generate_series(1, $4) AS s(i)`, tenantB, prefix, now, bRows); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO customers (id, tenant_id, environment, reference, created_at)
			SELECT 'cus_' || $2 || upper(substr(md5(i::text), 1, 16)), $1, 'test', 'b-' || i, $3
			FROM generate_series(1, 1000) AS s(i)`, tenantB, prefix, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("seeded %d tenant B payments in %s", bRows, time.Since(start).Round(time.Millisecond))
	var inRange int
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM payments WHERE tenant_id = $1 AND id > $2 AND id < $3`, tenantB,
			"pay_"+ulidPrefix(now.Add(-time.Hour)), "pay_"+ulidPrefix(now.Add(time.Minute))).Scan(&inRange)
	}); err != nil || inRange != bRows {
		t.Fatalf("B rows inside A's id range: %d (want %d) %v", inRange, bRows, err)
	}

	g.Reset()
	body := `{"objects":["payments","customers"],"format":"csv","from":` + jsonNum(now.Add(-time.Hour).Unix()) +
		`,"to":` + jsonNum(now.Add(time.Minute).Unix()) + `}`
	finance := user(e.sc, auth.RoleFinance)
	rec := e.call(finance, http.MethodPost, "/v1/admin/exports", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var obj Object
	if err := json.Unmarshal(rec.Body.Bytes(), &obj); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Build(ctx, e.sc, obj.ID); err != nil {
		t.Fatal(err)
	}
	got, err := e.s.Get(ctx, e.sc, obj.ID)
	if err != nil || got.Status != statusSucceeded || got.RowCount == nil || *got.RowCount != 4 {
		t.Fatalf("export %+v %v", got, err)
	}
	rec = e.call(finance, http.MethodGet, "/v1/admin/exports/"+obj.ID+"/download", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("download: %d", rec.Code)
	}
	raw := rec.Body.String()
	recs, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 5 {
		t.Fatalf("export rows: %d, want header + 4", len(recs))
	}
	for _, id := range append(mine, cusA) {
		if !strings.Contains(raw, id) {
			t.Fatalf("export misses A's %s", id)
		}
	}
	if strings.Contains(raw, "ord_b_") || strings.Contains(raw, ",b-") {
		t.Fatal("export contains tenant B rows")
	}
	for _, r := range recs[1:] {
		id := r[1]
		var owner string
		if err := d.System(ctx, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT tenant_id FROM payments WHERE id = $1 UNION ALL SELECT tenant_id FROM customers WHERE id = $1`, id).Scan(&owner)
		}); err != nil || owner != e.sc.TenantID {
			t.Fatalf("exported row %s belongs to %q (%v)", id, owner, err)
		}
	}
	for _, v := range g.Violations() {
		t.Errorf("export path statement without a tenant_id parameter: %s", v)
	}
	g.Reset()
}
