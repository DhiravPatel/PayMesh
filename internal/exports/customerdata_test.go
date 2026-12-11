package exports

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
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

// A data subject's access request: one JSON document with the customer's personal data in clear,
// built only for callers who may read personal data, and never another customer's.
func TestCustomerDataExport(t *testing.T) {
	d := testdb.New(t)
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	e := &env{t: t, ctx: context.Background(), d: d, v: v, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_dsar"), Environment: "test"}}
	e.s = New(d, v, files.New(d, v), nil)
	e.s.PageSize = 2
	e.mux = http.NewServeMux()
	e.s.Routes(e.mux)

	asha, ravi := ids.New(ids.Customer), ids.New(ids.Customer)
	pay := map[string]string{asha: ids.New(ids.Payment), ravi: ids.New(ids.Payment)}
	if err := d.Tenant(e.ctx, e.sc, func(tx db.Tx) error {
		enc := func(table, id, col, val string) []byte {
			b, err := v.EncryptField(e.ctx, tx, e.sc, table, id, col, []byte(val))
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		for cus, name := range map[string]string{asha: "Asha Rao", ravi: "Ravi Kumar"} {
			email := strings.ToLower(strings.Fields(name)[0]) + "@example.com"
			if _, err := tx.Exec(e.ctx, `INSERT INTO customers (id, tenant_id, environment, reference, name_enc, email_enc, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,now())`, cus, e.sc.TenantID, e.sc.Environment, "ref-"+name[:1], enc("customers", cus, "name_enc", name),
				enc("customers", cus, "email_enc", email)); err != nil {
				return err
			}
			p := pay[cus]
			details := `{"vpa":"` + strings.ToLower(name[:4]) + `@okbank","ip":"203.0.113.7","customer":{"email":"` + email + `"}}`
			if _, err := tx.Exec(e.ctx, `INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method,
				expires_at, created_at, customer_id, description, details_enc) VALUES ($1,$2,$3,$1,45000,'INR','succeeded','automatic',now(),now(),$4,$5,$6)`,
				p, e.sc.TenantID, e.sc.Environment, cus, "Order of "+name, enc("payments", p, "details_enc", details)); err != nil {
				return err
			}
		}
		_, err := tx.Exec(e.ctx, `INSERT INTO customer_portal_sessions (id, tenant_id, environment, customer_id, token_hash, expires_at)
			VALUES ($1,$2,$3,$4,'\x0102',now() + interval '1 hour')`, ids.New(ids.CustomerPortalSession), e.sc.TenantID, e.sc.Environment, asha)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	finance, auditor, developer := user(e.sc, auth.RoleFinance), user(e.sc, auth.RoleAuditor), user(e.sc, auth.RoleDeveloper)
	path := "/v1/customers/" + asha + "/data_export"
	for name, p := range map[string]*auth.Principal{"auditor": auditor, "developer": developer} {
		if rec := e.call(p, http.MethodPost, path, `{}`); rec.Code != http.StatusForbidden {
			t.Errorf("%s may not export a customer's data: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := e.call(finance, http.MethodPost, "/v1/customers/cus_00000000000000000000000000/data_export", `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown customer: %d", rec.Code)
	}
	if rec := e.call(finance, http.MethodPost, "/v1/admin/exports", `{"objects":["payments"],"format":"csv","from":0,"to":1,"filters":{"customer_id":"`+asha+`"}}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("customer filter on a generic export: %d", rec.Code)
	}
	rec := e.call(finance, http.MethodPost, path, `{}`)
	var obj Object
	if err := json.Unmarshal(rec.Body.Bytes(), &obj); rec.Code != http.StatusCreated || err != nil || obj.Format != "json" ||
		len(obj.Objects) != 1 || obj.Objects[0] != CustomerData || !obj.PIIIncluded {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if err := e.s.Build(e.ctx, e.sc, obj.ID); err != nil {
		t.Fatal(err)
	}
	if rec := e.call(auditor, http.MethodGet, "/v1/admin/exports/"+obj.ID+"/download", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("auditor download: %d", rec.Code)
	}
	rec = e.call(finance, http.MethodGet, "/v1/admin/exports/"+obj.ID+"/download", "")
	b, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("download: %d %v", rec.Code, rec.Header())
	}
	var doc struct {
		Object   string           `json:"object"`
		Customer map[string]any   `json:"customer"`
		Payments []map[string]any `json:"payments"`
		Portal   []map[string]any `json:"portal_sessions"`
		Methods  []map[string]any `json:"payment_methods"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	if doc.Object != "customer_data" || doc.Customer["name"] != "Asha Rao" || doc.Customer["email"] != "asha@example.com" ||
		len(doc.Payments) != 1 || doc.Payments[0]["description"] != "Order of Asha Rao" || len(doc.Portal) != 1 || doc.Methods == nil {
		t.Fatalf("document %s", b)
	}
	det, _ := doc.Payments[0]["details"].(map[string]any)
	if det["vpa"] != "asha@okbank" || det["ip"] != "203.0.113.7" {
		t.Fatalf("payment details %v", doc.Payments[0])
	}
	if strings.Contains(string(b), "Ravi") || strings.Contains(string(b), "ravi@") || strings.Contains(string(b), "_enc") {
		t.Fatalf("another customer's data or ciphertext in the document: %s", b)
	}
	var audited int
	if err := d.System(e.ctx, func(tx db.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT count(*) FROM audit_events WHERE action = 'customer.data_exported' AND object_id = $1`, asha).Scan(&audited)
	}); err != nil || audited != 1 {
		t.Fatalf("audit %d %v", audited, err)
	}
	_ = time.Now
}
