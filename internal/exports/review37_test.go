package exports

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// review37Env is a tenant with two customers whose data fills every section of the document.
type review37Env struct {
	*env
	asha, ravi string
	// ids of asha's records, by section
	want map[string][]string
}

func newReview37Env(t *testing.T, payments int) *review37Env {
	t.Helper()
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
	e := &env{t: t, ctx: context.Background(), d: d, v: v, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_r37"), Environment: "test"}}
	e.s = New(d, v, files.New(d, v), nil)
	e.mux = http.NewServeMux()
	e.s.Routes(e.mux)
	r := &review37Env{env: e, asha: ids.New(ids.Customer), ravi: ids.New(ids.Customer), want: map[string][]string{}}
	sc := e.sc
	if err := d.System(e.ctx, func(tx db.Tx) error {
		exec := func(q string, args ...any) {
			t.Helper()
			if _, err := tx.Exec(e.ctx, q, args...); err != nil {
				t.Fatalf("%v\n%s", err, q)
			}
		}
		enc := func(table, id, col, val string) []byte {
			b, err := v.EncryptField(e.ctx, tx, sc, table, id, col, []byte(val))
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies, settings)
			VALUES ('conn_r37',$1,$2,'sandbox','Sandbox','active','{"upi":["collect"],"card":[],"netbanking":[],"wallet":[]}','{INR}','{}')`, sc.TenantID, sc.Environment)
		plan := ids.New(ids.Plan)
		exec(`INSERT INTO plans (id, tenant_id, environment, name, amount, currency, frequency) VALUES ($1,$2,$3,'Gold',100,'INR','monthly')`,
			plan, sc.TenantID, sc.Environment)
		for cus, name := range map[string]string{r.asha: "Asha", r.ravi: "Ravi"} {
			mine := cus == r.asha
			add := func(sec, id string) {
				if mine {
					r.want[sec] = append(r.want[sec], id)
				}
			}
			exec(`INSERT INTO customers (id, tenant_id, environment, name_enc, created_at) VALUES ($1,$2,$3,$4,now())`,
				cus, sc.TenantID, sc.Environment, enc("customers", cus, "name_enc", name))
			// A checkout session with an inline prefill (a reference upserted the customer), paid.
			prefill := ids.New(ids.CheckoutSession)
			exec(`INSERT INTO checkout_sessions (id, tenant_id, environment, status, amount, currency, order_id, allowed_methods, method_order,
				customer_enc, client_secret_hash, expires_at) VALUES ($1,$2,$3,'complete',100,'INR',$1,'{}','{}',$4,'\x01',now())`,
				prefill, sc.TenantID, sc.Environment, enc("checkout_sessions", prefill, "customer_enc", `{"email":"`+name+`@prefill.example"}`))
			add("checkout_sessions", prefill)
			// A checkout session created for the customer by id: no prefill is stored then.
			byID := ids.New(ids.CheckoutSession)
			exec(`INSERT INTO checkout_sessions (id, tenant_id, environment, status, amount, currency, order_id, allowed_methods, method_order,
				customer_id, client_secret_hash, expires_at) VALUES ($1,$2,$3,'open',100,'INR',$1,'{}','{}',$4,'\x02',now())`,
				byID, sc.TenantID, sc.Environment, cus)
			add("checkout_sessions", byID)
			var first string
			n := 1
			if mine {
				n = payments
			}
			for i := 0; i < n; i++ {
				p := ids.New(ids.Payment)
				session := any(nil)
				if i == 0 {
					first, session = p, prefill
				}
				exec(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at, created_at,
					customer_id, checkout_session_id) VALUES ($1,$2,$3,$1,100,'INR','succeeded','automatic',now(),now(),$4,$5)`,
					p, sc.TenantID, sc.Environment, cus, session)
				add("payments", p)
			}
			att := ids.New(ids.Attempt)
			exec(`INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version,
				routing_decision_id, provider_reference, amount, currency, status) VALUES ($1,$2,$3,$4,1,'conn_r37','sandbox','1','rd',$1,100,'INR','succeeded')`,
				att, first, sc.TenantID, sc.Environment)
			ref, dis := ids.New(ids.Refund), ids.New(ids.Dispute)
			exec(`INSERT INTO refunds (id, tenant_id, environment, payment_id, attempt_id, connection_id, amount, currency, status, provider_reference)
				VALUES ($1,$2,$3,$4,$5,'conn_r37',10,'INR','succeeded',$1)`, ref, sc.TenantID, sc.Environment, first, att)
			add("refunds", ref)
			exec(`INSERT INTO disputes (id, tenant_id, environment, payment_id, attempt_id, connection_id, provider_dispute_id, amount, currency, reason, status)
				VALUES ($1,$2,$3,$4,$5,'conn_r37',$1,10,'INR','fraud','open')`, dis, sc.TenantID, sc.Environment, first, att)
			add("disputes", dis)
			man, sub := ids.New(ids.Mandate), ids.New(ids.Subscription)
			exec(`INSERT INTO mandates (id, tenant_id, environment, customer_id, connection_id, method_type, status, amount_rule, max_amount, currency,
				frequency, provider_reference) VALUES ($1,$2,$3,$4,'conn_r37','upi','active','max',100,'INR','monthly',$1)`, man, sc.TenantID, sc.Environment, cus)
			add("mandates", man)
			// The UPI ID of a mandate set-up travels only in its operation's encrypted payload.
			op := ids.New(ids.Operation)
			exec(`INSERT INTO operations (id, tenant_id, environment, kind, target_id, connection_id, request_hash, payload_enc, status)
				VALUES ($1,$2,$3,'mandate_create',$4,'conn_r37','\x01',$5,'succeeded')`, op, sc.TenantID, sc.Environment, man,
				enc("operations", op, "payload_enc", `{"vpa":"`+strings.ToLower(name)+`@okbank","first_payment":100}`))
			exec(`INSERT INTO subscriptions (id, tenant_id, environment, customer_id, plan_id, mandate_id, owns_mandate, status, amount, currency,
				frequency, timezone) VALUES ($1,$2,$3,$4,$5,$6,true,'active',100,'INR','monthly','Asia/Kolkata')`, sub, sc.TenantID, sc.Environment, cus, plan, man)
			add("subscriptions", sub)
			inv := ids.New(ids.Invoice)
			exec(`INSERT INTO invoices (id, tenant_id, environment, kind, status, number, issued_at, issue_date, payment_id, customer_id, currency, amount,
				taxable_amount, buyer_name_enc, buyer_tax_id_enc, buyer_address_enc) VALUES ($1,$2,$3,'invoice','issued',$1,now(),now(),$4,$5,'INR',100,100,$6,$7,$8)`,
				inv, sc.TenantID, sc.Environment, first, cus, enc("invoices", inv, "buyer_name_enc", name), enc("invoices", inv, "buyer_tax_id_enc", "12345678901234567890"),
				enc("invoices", inv, "buyer_address_enc", `{"city":"Pune"}`))
			add("invoices", inv)
			pm := ids.New(ids.PaymentMethod)
			exec(`INSERT INTO payment_method_tokens (id, tenant_id, environment, customer_id, connection_id, type, provider_token_enc, token_kind, display,
				provider_customer_id) VALUES ($1,$2,$3,$4,'conn_r37','card',$5,'provider_token','{"last4":"4242"}','prov_cust_SECRET')`,
				pm, sc.TenantID, sc.Environment, cus, enc("payment_method_tokens", pm, "provider_token_enc", "tok_PROVIDER_SECRET"))
			add("payment_methods", pm)
			ps := ids.New(ids.CustomerPortalSession)
			exec(`INSERT INTO customer_portal_sessions (id, tenant_id, environment, customer_id, token_hash, expires_at) VALUES ($1,$2,$3,$4,$5,now())`,
				ps, sc.TenantID, sc.Environment, cus, []byte(ps))
			add("portal_sessions", ps)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

// export creates, builds and downloads asha's document.
func (r *review37Env) export() (map[string]json.RawMessage, []byte) {
	r.t.Helper()
	finance := user(r.sc, auth.RoleFinance)
	rec := r.call(finance, http.MethodPost, "/v1/customers/"+r.asha+"/data_export", `{}`)
	var obj Object
	if err := json.Unmarshal(rec.Body.Bytes(), &obj); rec.Code != http.StatusCreated || err != nil {
		r.t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if err := r.s.Build(r.ctx, r.sc, obj.ID); err != nil {
		r.t.Fatal(err)
	}
	rec = r.call(finance, http.MethodGet, "/v1/admin/exports/"+obj.ID+"/download", "")
	b, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusOK {
		r.t.Fatalf("download: %d %s", rec.Code, b)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(b, &doc); err != nil {
		r.t.Fatalf("not JSON: %v\n%s", err, b)
	}
	return doc, b
}

func sectionIDs(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var recs []map[string]any
	if err := json.Unmarshal(raw, &recs); err != nil {
		t.Fatalf("section: %v %s", err, raw)
	}
	out := make([]string, 0, len(recs))
	for _, rec := range recs {
		id, _ := rec["id"].(string)
		out = append(out, id)
	}
	return out
}

// Defect (review 37): the checkout_sessions section required customer_enc IS NOT NULL, but a session
// created for a customer by id never stores a prefill (checkout/session.go), so the sessions the
// merchant created for the customer were never in the document although the guide lists them.
// Also checks every other section: the customer's own rows, no other customer's, no provider token.
func TestReview37CustomerDataEverySection(t *testing.T) {
	r := newReview37Env(t, 3)
	doc, b := r.export()
	for sec, want := range r.want {
		got := sectionIDs(t, doc[sec])
		if fmt.Sprint(sortedCopy(got)) != fmt.Sprint(sortedCopy(want)) {
			t.Errorf("section %s: got %v, want %v", sec, got, want)
		}
	}
	for _, leak := range []string{"Ravi", "tok_PROVIDER_SECRET", "prov_cust_SECRET", "_enc", "token_hash"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("document contains %q: %s", leak, b)
		}
	}
}

// Defect (review 37): decryptRecord turned every decrypted value that happened to be valid JSON
// into raw JSON, so a numeric buyer tax id "12345678901234567890" became a JSON number (rounded by
// any JavaScript reader) and a buyer named "null" vanished. Only columns that hold JSON are JSON.
func TestReview37CustomerDataStringColumnsStayStrings(t *testing.T) {
	r := newReview37Env(t, 1)
	doc, _ := r.export()
	var invs []map[string]json.RawMessage
	if err := json.Unmarshal(doc["invoices"], &invs); err != nil || len(invs) != 1 {
		t.Fatalf("invoices %s %v", doc["invoices"], err)
	}
	if got := string(invs[0]["buyer_tax_id"]); got != `"12345678901234567890"` {
		t.Errorf("buyer_tax_id = %s, want a JSON string", got)
	}
	if got := string(invs[0]["buyer_address"]); got != `{"city":"Pune"}` {
		t.Errorf("buyer_address = %s, want the JSON object", got)
	}
}

// Defect (review 37): the mandates section left out the UPI ID the customer entered for a mandate,
// which PayMesh keeps (encrypted) in the payload of the mandate's set-up operation and which the
// erasure treats as the customer's personal data (payments/erase.go eraseMandates).
func TestReview37CustomerDataMandateVPA(t *testing.T) {
	r := newReview37Env(t, 1)
	doc, b := r.export()
	var ms []map[string]any
	if err := json.Unmarshal(doc["mandates"], &ms); err != nil || len(ms) != 1 {
		t.Fatalf("mandates %s %v", doc["mandates"], err)
	}
	if ms[0]["vpa"] != "asha@okbank" {
		t.Errorf("mandate without the UPI ID entered for it: %v", ms[0])
	}
	if strings.Contains(string(b), "setup_") || strings.Contains(string(b), "ravi@okbank") || strings.Contains(string(b), "first_payment") {
		t.Errorf("helper columns or another customer's UPI ID in the document: %s", b)
	}
}

// Paging: a customer with more payments than one page gets all of them, once each.
func TestReview37CustomerDataPages(t *testing.T) {
	r := newReview37Env(t, customerDataPage+3)
	doc, _ := r.export()
	got := sectionIDs(t, doc["payments"])
	seen := map[string]bool{}
	for _, id := range got {
		if seen[id] {
			t.Fatalf("payment %s twice", id)
		}
		seen[id] = true
	}
	if len(got) != customerDataPage+3 {
		t.Fatalf("%d payments, want %d", len(got), customerDataPage+3)
	}
}

func sortedCopy(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}
