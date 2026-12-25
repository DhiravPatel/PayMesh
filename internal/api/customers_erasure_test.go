package api

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/risk"
)

// Data subject erasure (09 §9.6): after DELETE /v1/customers/{id}, no table holds the customer's
// name, e-mail, phone, VPA, address or client IP in clear or in a decryptable field, and a
// replay of the request that created the customer returns the anonymised customer.
func TestCustomerErasureRemovesPersonalDataEverywhere(t *testing.T) {
	it := newITest(t)
	h := bearerH(it.key(it.s.TenantID, "test", "secret"))
	const (
		email = "erasure.subject@example.com"
		name  = "Erasure Subject"
		phone = "+919876543210"
		vpa   = "erasure.subject@okbank"
	)
	needles := []string{email, name, "9876543210", vpa, "Baker Street"}
	custBody := `{"name":"` + name + `","email":"` + email + `","phone":"` + phone + `","reference":"crm-42"}`
	r := it.call("POST", "/v1/customers?expand[]=customer_pii", custBody, with(h, "Idempotency-Key", "erase-cust")...)
	if r.code != 201 || !strings.Contains(string(r.body), email) {
		t.Fatalf("create customer: %d %s", r.code, r.body)
	}
	cus := r.json(t)["id"].(string)
	if r = it.call("PATCH", "/v1/customers/"+cus+"?expand[]=customer_pii", `{"name":"`+name+`"}`, with(h, "Idempotency-Key", "erase-patch")...); r.code != 200 {
		t.Fatalf("update customer: %d %s", r.code, r.body)
	}

	// A payment by customer id (billing address, UPI collect VPA) and one by inline details with
	// the customer's reference (upserted onto the same customer).
	r = it.call("POST", "/v1/payments", `{"amount":1000,"currency":"INR","order_id":"ord-erase-1","confirm":false,
		"customer":{"id":"`+cus+`"},"payment_method":{"type":"upi","upi":{"flow":"collect","vpa":"`+vpa+`"}},
		"billing_address":{"line1":"221B Baker Street","city":"Mumbai","postal_code":"400001","country":"IN"}}`,
		with(h, "Idempotency-Key", "erase-pay-1")...)
	if r.code != 201 {
		t.Fatalf("create payment: %d %s", r.code, r.body)
	}
	pay1 := r.json(t)["id"].(string)
	r = it.call("POST", "/v1/payments", `{"amount":2000,"currency":"INR","order_id":"ord-erase-2","confirm":false,
		"customer":{"name":"`+name+`","email":"`+email+`","phone":"`+phone+`","reference":"crm-42"}}`, with(h, "Idempotency-Key", "erase-pay-2")...)
	if r.code != 201 || r.json(t)["customer_id"] != cus {
		t.Fatalf("create payment by reference: %d %s", r.code, r.body)
	}
	pay2 := r.json(t)["id"].(string)

	// Around the payments: a checkout session prefill, a finished mandate set-up holding the
	// VPA, request log rows of a checkout call (customer's browser) and a merchant call, and
	// blocklist entries for the customer's e-mail (hashed), phone (plaintext, written before
	// value hashes) and VPA (hashed).
	facts := it.e.Facts
	cs, mdt, op := ids.New("cs_"), ids.New(ids.Mandate), ids.New("op_")
	it.tx(func(tx db.Tx) error {
		enc, err := it.v.EncryptField(it.ctx, tx, it.s, "checkout_sessions", cs, "customer_enc", []byte(`{"email":"`+email+`","phone":"`+phone+`"}`))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(it.ctx, `INSERT INTO checkout_sessions (id, tenant_id, environment, status, amount, currency, order_id, allowed_methods,
			method_order, customer_enc, client_secret_hash, expires_at) VALUES ($1,$2,$3,'complete',1000,'INR','ord-erase-1','{upi}','{upi}',$4,'\x00',now())`,
			cs, it.s.TenantID, it.s.Environment, enc); err != nil {
			return err
		}
		if _, err := tx.Exec(it.ctx, `UPDATE payments SET checkout_session_id=$1 WHERE id=$2 AND tenant_id=$3`, cs, pay1, it.s.TenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(it.ctx, `INSERT INTO mandates (id, tenant_id, environment, customer_id, connection_id, method_type, status,
			amount_rule, max_amount, currency, frequency, provider_reference) VALUES ($1,$2,$3,$4,'conn_x','upi','active','max',5000,'INR','monthly',$1)`,
			mdt, it.s.TenantID, it.s.Environment, cus); err != nil {
			return err
		}
		if _, err := tx.Exec(it.ctx, `INSERT INTO operations (id, tenant_id, environment, kind, target_id, connection_id, request_hash, status)
			VALUES ($1,$2,$3,'mandate_create',$4,'conn_x','\x00','succeeded')`, op, it.s.TenantID, it.s.Environment, mdt); err != nil {
			return err
		}
		pl, err := it.v.EncryptField(it.ctx, tx, it.s, "operations", op, "payload_enc", []byte(`{"vpa":"`+vpa+`"}`))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(it.ctx, `UPDATE operations SET payload_enc=$2 WHERE id=$1 AND tenant_id=$3`, op, pl, it.s.TenantID); err != nil {
			return err
		}
		for i, apiKey := range []string{"", "key_merchant"} {
			if _, err := tx.Exec(it.ctx, `INSERT INTO request_logs (id, tenant_id, environment, method, path, status, duration_ms, api_key_id, ip, object_id)
				VALUES ($1,$2,$3,'GET','/v1/checkout/sessions/x/public',200,1,NULLIF($4,''),'203.0.113.9',$5)`,
				ids.New("req_")+string(rune('a'+i)), it.s.TenantID, it.s.Environment, apiKey, pay1); err != nil {
				return err
			}
		}
		for _, l := range []struct{ kind, value string }{{"email", email}, {"phone", phone}, {"vpa", vpa}} {
			list := "bl_" + l.kind
			if _, err := tx.Exec(it.ctx, `INSERT INTO blocklists (id, tenant_id, environment, name, kind) VALUES ($1,$2,$3,$4,$4)`,
				list, it.s.TenantID, it.s.Environment, l.kind); err != nil {
				return err
			}
			norm, _ := risk.NormalizeEntry(l.kind, l.value)
			value, hash := norm, []byte(nil)
			if l.kind != "phone" {
				h, display, err := facts.PrepareEntry(it.ctx, tx, it.s, l.kind, norm)
				if err != nil {
					return err
				}
				value, hash = display, h
			}
			if _, err := tx.Exec(it.ctx, `INSERT INTO blocklist_entries (list_id, tenant_id, environment, value, value_hash) VALUES ($1,$2,$3,$4,$5)`,
				list, it.s.TenantID, it.s.Environment, value, hash); err != nil {
				return err
			}
		}
		return nil
	})
	if _, err := it.srv.cfg.Idempotency.Begin(it.ctx, it.s, "erase-mandate", "POST", "/v1/mandates", []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := it.srv.cfg.Idempotency.Complete(it.ctx, it.s, "erase-mandate", 201,
		[]byte(`{"id":"`+mdt+`","object":"mandate","customer":{"id":"`+cus+`","email":"`+email+`"}}`), mdt); err != nil {
		t.Fatal(err)
	}

	r = it.call("DELETE", "/v1/customers/"+cus, "", h...)
	if r.code != 200 || r.json(t)["anonymised"] != true {
		t.Fatalf("delete customer: %d %s", r.code, r.body)
	}
	// Repeating the erasure is harmless (it completes an interrupted one).
	if r = it.call("DELETE", "/v1/customers/"+cus, "", h...); r.code != 200 {
		t.Fatalf("delete again: %d %s", r.code, r.body)
	}

	// Nothing in clear, in any table.
	it.tx(func(tx db.Tx) error {
		rows, err := tx.Query(it.ctx, `SELECT tablename FROM pg_tables WHERE schemaname = 'public'`)
		if err != nil {
			return err
		}
		tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, tbl := range tables {
			for _, n := range needles {
				var c int
				if err := tx.QueryRow(it.ctx, `SELECT count(*) FROM `+pgx.Identifier{tbl}.Sanitize()+` x WHERE x::text ILIKE '%' || $1 || '%'`, n).Scan(&c); err != nil {
					return err
				}
				if c > 0 {
					t.Errorf("table %s still holds %q in clear", tbl, n)
				}
			}
		}
		return nil
	})

	// Nothing decryptable either.
	leaks := func(what string, b []byte) {
		t.Helper()
		for _, n := range append(needles, "198.51.100.7") {
			if strings.Contains(string(b), n) {
				t.Errorf("%s still holds %q: %s", what, n, b)
			}
		}
	}
	it.tx(func(tx db.Tx) error {
		for _, p := range []string{pay1, pay2} {
			var enc []byte
			if err := tx.QueryRow(it.ctx, `SELECT details_enc FROM payments WHERE id=$1 AND tenant_id=$2`, p, it.s.TenantID).Scan(&enc); err != nil {
				return err
			}
			plain, err := it.v.DecryptField(it.ctx, tx, it.s, "payments", p, "details_enc", enc)
			if err != nil {
				return err
			}
			leaks("payment details "+p, plain)
			if p == pay1 && !strings.Contains(string(plain), `"vpa_masked":"er****@okbank"`) {
				t.Errorf("the masked VPA is kept for accounting: %s", plain)
			}
		}
		rows, err := tx.Query(it.ctx, `SELECT key, response_body, response_enc FROM idempotency_records WHERE tenant_id=$1 AND environment=$2`,
			it.s.TenantID, it.s.Environment)
		if err != nil {
			return err
		}
		type rec struct {
			key       string
			body, enc []byte
		}
		var recs []rec
		for rows.Next() {
			var r rec
			if err := rows.Scan(&r.key, &r.body, &r.enc); err != nil {
				return err
			}
			recs = append(recs, r)
		}
		rows.Close()
		for _, r := range recs {
			body := r.body
			if r.enc != nil {
				if body, err = it.v.DecryptField(it.ctx, tx, it.s, idempotency.SealTable, r.key, idempotency.SealColumn, r.enc); err != nil {
					return err
				}
			}
			leaks("stored response "+r.key, body)
		}
		var sessionEnc, payload []byte
		if err := tx.QueryRow(it.ctx, `SELECT customer_enc FROM checkout_sessions WHERE id=$1 AND tenant_id=$2`, cs, it.s.TenantID).Scan(&sessionEnc); err != nil {
			return err
		}
		if err := tx.QueryRow(it.ctx, `SELECT payload_enc FROM operations WHERE id=$1 AND tenant_id=$2`, op, it.s.TenantID).Scan(&payload); err != nil {
			return err
		}
		if sessionEnc != nil || payload != nil {
			t.Errorf("checkout prefill or mandate set-up payload kept: %x %x", sessionEnc, payload)
		}
		var browserIP, merchantIP int
		if err := tx.QueryRow(it.ctx, `SELECT count(*) FILTER (WHERE api_key_id IS NULL AND ip IS NOT NULL), count(*) FILTER (WHERE api_key_id IS NOT NULL AND ip IS NOT NULL)
			FROM request_logs WHERE tenant_id=$1 AND environment=$2 AND object_id=$3 AND path='/v1/checkout/sessions/x/public'`,
			// Only the rows inserted above: the API's own log of the payment create is written
			// asynchronously, so whether it is there yet depends on the batch writer.
			it.s.TenantID, it.s.Environment, pay1).Scan(&browserIP, &merchantIP); err != nil {
			return err
		}
		if browserIP != 0 || merchantIP != 1 {
			t.Errorf("request log IPs: browser %d (want 0), merchant %d (want 1)", browserIP, merchantIP)
		}
		var displayed, hashed int
		if err := tx.QueryRow(it.ctx, `SELECT count(*) FILTER (WHERE value <> ''), count(*) FILTER (WHERE value_hash IS NOT NULL)
			FROM blocklist_entries WHERE tenant_id=$1 AND environment=$2`, it.s.TenantID, it.s.Environment).Scan(&displayed, &hashed); err != nil {
			return err
		}
		if displayed != 0 || hashed != 3 {
			t.Errorf("blocklist entries: %d still displayed (want 0), %d hashed (want 3)", displayed, hashed)
		}
		return nil
	})
	// The blocks keep working (legitimate interest): matching uses the kept hashes.
	for _, l := range []struct{ kind, value string }{{"email", email}, {"phone", phone}, {"vpa", vpa}} {
		member, ok, err := facts.InList(it.ctx, it.s.TenantID, "test", l.kind, "", l.value)
		if err != nil || !ok || !member {
			t.Errorf("%s block lost by the erasure: member=%v ok=%v err=%v", l.kind, member, ok, err)
		}
	}

	// Replays return the anonymised objects, not the erased data. A replay repeats the
	// original request, query included (the query is part of the idempotency hash).
	r = it.call("POST", "/v1/customers?expand[]=customer_pii", custBody, with(h, "Idempotency-Key", "erase-cust")...)
	if r.hdr.Get("PayMesh-Idempotent-Replayed") != "true" || r.json(t)["anonymised"] != true || r.json(t)["id"] != cus {
		t.Fatalf("replay: %d %s", r.code, r.body)
	}
	leaks("replayed create", r.body)
	r = it.call("PATCH", "/v1/customers/"+cus+"?expand[]=customer_pii", `{"name":"`+name+`"}`, with(h, "Idempotency-Key", "erase-patch")...)
	leaks("replayed update", r.body)

	// The anonymised customer cannot be used for new payments.
	r = it.call("POST", "/v1/payments", `{"amount":1000,"currency":"INR","order_id":"ord-erase-3","confirm":false,"customer":{"id":"`+cus+`"}}`,
		with(h, "Idempotency-Key", "erase-pay-3")...)
	if r.code != 400 {
		t.Fatalf("payment for an erased customer: %d %s", r.code, r.body)
	}
}

// Every response with unmasked personal data (expand[]=customer_pii) is audited as
// customer.pii_read, with ids only; masked reads are not.
func TestCustomerPIIReadsAreAudited(t *testing.T) {
	it := newITest(t)
	h := bearerH(it.key(it.s.TenantID, "test", "secret"))
	const email = "audited.reader@example.com"
	r := it.call("POST", "/v1/customers", `{"name":"Audited Reader","email":"`+email+`"}`, with(h, "Idempotency-Key", "audit-1")...)
	if r.code != 201 {
		t.Fatalf("create: %d %s", r.code, r.body)
	}
	cus := r.json(t)["id"].(string)
	events := func() []map[string]any {
		t.Helper()
		var out []map[string]any
		it.tx(func(tx db.Tx) error {
			rows, err := tx.Query(it.ctx, `SELECT coalesce(object_id,''), coalesce(tenant_id,''), coalesce(environment,''), actor_type, details::text
				FROM audit_events WHERE action = 'customer.pii_read' AND tenant_id = $1 ORDER BY seq`, it.s.TenantID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var obj, ten, env, actor, details string
				if err := rows.Scan(&obj, &ten, &env, &actor, &details); err != nil {
					return err
				}
				if strings.Contains(details, email) || strings.Contains(details, "Audited") {
					t.Errorf("audit details hold personal data: %s", details)
				}
				var d map[string]any
				_ = json.Unmarshal([]byte(details), &d)
				out = append(out, map[string]any{"object_id": obj, "tenant_id": ten, "environment": env, "actor_type": actor, "details": d})
			}
			return rows.Err()
		})
		return out
	}

	if r = it.call("GET", "/v1/customers/"+cus, "", h...); r.code != 200 || strings.Contains(string(r.body), email) {
		t.Fatalf("masked get: %d %s", r.code, r.body)
	}
	if ev := events(); len(ev) != 0 {
		t.Fatalf("masked read audited: %v", ev)
	}
	if r = it.call("GET", "/v1/customers/"+cus+"?expand[]=customer_pii", "", h...); r.code != 200 || !strings.Contains(string(r.body), email) {
		t.Fatalf("pii get: %d %s", r.code, r.body)
	}
	ev := events()
	if len(ev) != 1 || ev[0]["object_id"] != cus || ev[0]["tenant_id"] != it.s.TenantID || ev[0]["environment"] != "test" || ev[0]["actor_type"] != "api_key" {
		t.Fatalf("pii get audit: %v", ev)
	}
	if r = it.call("PATCH", "/v1/customers/"+cus+"?expand[]=customer_pii", `{"phone":"+919812345678"}`, with(h, "Idempotency-Key", "audit-2")...); r.code != 200 {
		t.Fatalf("pii update: %d %s", r.code, r.body)
	}
	if r = it.call("POST", "/v1/customers?expand[]=customer_pii", `{"email":"second.reader@example.com"}`, with(h, "Idempotency-Key", "audit-3")...); r.code != 201 {
		t.Fatalf("pii create: %d %s", r.code, r.body)
	}
	second := r.json(t)["id"].(string)
	if r = it.call("GET", "/v1/customers?expand[]=customer_pii", "", h...); r.code != 200 {
		t.Fatalf("pii list: %d %s", r.code, r.body)
	}
	ev = events()
	if len(ev) != 4 || ev[1]["object_id"] != cus || ev[2]["object_id"] != second {
		t.Fatalf("pii update/create audits: %v", ev)
	}
	if d, _ := ev[3]["details"].(map[string]any); ev[3]["object_id"] != "" || d["count"] != float64(2) || len(d["customer_ids"].([]any)) != 2 {
		t.Fatalf("pii list audit: %v", ev[3])
	}

	// Without customers:read_pii the expansion is refused and nothing is read or audited.
	rk := bearerH(it.key(it.s.TenantID, "test", "restricted", "customers:read"))
	if r = it.call("GET", "/v1/customers/"+cus+"?expand[]=customer_pii", "", rk...); r.code != 403 {
		t.Fatalf("pii get without scope: %d %s", r.code, r.body)
	}
	if ev = events(); len(ev) != 4 {
		t.Fatalf("refused read audited: %v", ev)
	}
	// Nor can an exact e-mail or phone filter be used to guess the masked values.
	for _, q := range []string{"email=" + url.QueryEscape(email), "phone=%2B919812345678"} {
		if r = it.call("GET", "/v1/customers?"+q, "", rk...); r.code != 403 {
			t.Fatalf("filter %s without customers:read_pii: %d %s", q, r.code, r.body)
		}
	}
	if r = it.call("GET", "/v1/customers?reference=none", "", rk...); r.code != 200 {
		t.Fatalf("reference filter: %d %s", r.code, r.body)
	}
}

// tx runs fn in a system transaction (row-level security bypassed) and fails the test on error.
func (it *itest) tx(fn func(tx db.Tx) error) {
	it.t.Helper()
	if err := it.d.System(it.ctx, fn); err != nil {
		it.t.Fatal(err)
	}
}
