package api

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/payments"
)

// Spec 12.5.2 idempotency test plan (TST-IDM), through the HTTP API. The harness is planEnv
// (testplan_pay_test.go).

// sameJSON reports whether two JSON documents are equal as values. Stored responses live in a
// jsonb column, so a replay has the same content but not necessarily the same key order.
func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("decode %s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

// idemRecord reads an idempotency record's state and retention bounds.
func (pe *planEnv) idemRecord(t *testing.T, tn *planTenant, key string) (state string, created, expires time.Time) {
	t.Helper()
	if err := pe.d.System(pe.ctx, func(tx db.Tx) error {
		return tx.QueryRow(pe.ctx, `SELECT state, created_at, expires_at FROM idempotency_records WHERE tenant_id = $1 AND environment = $2 AND key = $3`,
			tn.s.TenantID, tn.s.Environment, key).Scan(&state, &created, &expires)
	}); err != nil {
		t.Fatalf("idempotency record %s: %v", key, err)
	}
	return state, created, expires
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func upiMethod() *sdk.PaymentMethod {
	return &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}}
}

func (pe *planEnv) sysExec(t *testing.T, q string, args ...any) {
	t.Helper()
	if err := pe.d.System(pe.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(pe.ctx, q, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func TestPlanIdempotency(t *testing.T) {
	pe := newPlanEnv(t)

	t.Run("TST-IDM-001 sequential replay", func(t *testing.T) {
		// TST-IDM-001: same key, same body, sequential → the second returns the identical body
		// with PayMesh-Idempotent-Replayed: true; one payment.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		body := payBody(250000, "INR", "ord_idm001", upiIntent, "")
		r1 := pe.call("POST", "/v1/payments", body, tn.hdr("k-idm-001")...)
		p := wantCreated(t, r1)
		if r1.hdr.Get(HeaderReplayed) != "" {
			t.Fatal("the first response is marked replayed")
		}
		r2 := pe.call("POST", "/v1/payments", body, tn.hdr("k-idm-001")...)
		if r2.code != 201 || r2.hdr.Get(HeaderReplayed) != "true" {
			t.Fatalf("replay: %d %v %s", r2.code, r2.hdr, r2.body)
		}
		if !bytes.Equal(bytes.TrimSpace(r1.body), bytes.TrimSpace(r2.body)) {
			t.Fatalf("replayed body differs:\n%s\n%s", r1.body, r2.body)
		}
		if n := pe.paymentRows(t, tn); n != 1 {
			t.Fatalf("%d payments", n)
		}
		if n := pe.cs.Calls(conn, "create"); n != 1 {
			t.Fatalf("%d provider creates", n)
		}
		if n := pe.attemptRows(t, str(p, "id")); n != 1 {
			t.Fatalf("%d attempts", n)
		}
	})

	t.Run("TST-IDM-002 key reused with a different amount", func(t *testing.T) {
		// TST-IDM-002: same key, different amount → 422 idempotency_key_reused.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		wantCreated(t, pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_idm002", upiIntent, ""), tn.hdr("k-idm-002")...))
		r := pe.call("POST", "/v1/payments", payBody(250100, "INR", "ord_idm002", upiIntent, ""), tn.hdr("k-idm-002")...)
		wantErr(t, r, 422, "idempotency_key_reused", HeaderIdempotencyKey)
		if r.hdr.Get(HeaderReplayed) != "" {
			t.Fatal("a mismatch is not a replay")
		}
		if pe.paymentRows(t, tn) != 1 || pe.cs.Calls(conn, "create") != 1 {
			t.Fatalf("payments %d creates %d", pe.paymentRows(t, tn), pe.cs.Calls(conn, "create"))
		}
	})

	t.Run("TST-IDM-003 50 concurrent requests", func(t *testing.T) {
		// TST-IDM-003: 50 concurrent requests with one key → exactly one payment; every other
		// request gets 409 idempotency_request_in_progress (Retry-After: 1) or the replay.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		body := payBody(250000, "INR", "ord_idm003", upiIntent, "")
		const n = 50
		out := make([]resp, n)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := httptest.NewRequest("POST", "/v1/payments", strings.NewReader(body))
				r.RemoteAddr = "198.51.100.7:5000"
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Authorization", tn.ah[1])
				r.Header.Set(HeaderIdempotencyKey, "k-idm-003")
				w := httptest.NewRecorder()
				<-start
				pe.h.ServeHTTP(w, r)
				out[i] = resp{code: w.Code, hdr: w.Header(), body: w.Body.Bytes()}
			}()
		}
		close(start)
		wg.Wait()
		var original, replays, inProgress int
		ids := map[string]bool{}
		for _, r := range out {
			switch {
			case r.code == 201 && r.hdr.Get(HeaderReplayed) == "":
				original++
				ids[str(r.json(t), "id")] = true
			case r.code == 201 && r.hdr.Get(HeaderReplayed) == "true":
				replays++
				ids[str(r.json(t), "id")] = true
			case r.code == 409 && r.errCode() == "idempotency_request_in_progress" && r.hdr.Get("Retry-After") == "1":
				inProgress++
			default:
				t.Fatalf("unexpected response %d %v %s", r.code, r.hdr, r.body)
			}
		}
		t.Logf("original %d, replays %d, in progress %d", original, replays, inProgress)
		if original != 1 || len(ids) != 1 {
			t.Fatalf("%d original responses, %d distinct payment ids", original, len(ids))
		}
		// Once the first request finished, the same key replays its result.
		r := pe.call("POST", "/v1/payments", body, tn.hdr("k-idm-003")...)
		if r.code != 201 || r.hdr.Get(HeaderReplayed) != "true" || !ids[str(r.json(t), "id")] {
			t.Fatalf("after the burst: %d %v %s", r.code, r.hdr, r.body)
		}
		if n := pe.paymentRows(t, tn); n != 1 {
			t.Fatalf("%d payments", n)
		}
		if n := pe.cs.Calls(conn, "create"); n != 1 {
			t.Fatalf("%d provider creates", n)
		}
	})

	t.Run("TST-IDM-004 same key in two tenants", func(t *testing.T) {
		// TST-IDM-004: same key, different tenants → two independent payments.
		a, b := pe.tenant(t, "test"), pe.tenant(t, "test")
		pe.conn(t, a, connSpec{})
		pe.conn(t, b, connSpec{})
		body := payBody(250000, "INR", "ord_idm004", upiIntent, "")
		ra := pe.call("POST", "/v1/payments", body, a.hdr("k-idm-004")...)
		rb := pe.call("POST", "/v1/payments", body, b.hdr("k-idm-004")...)
		pa, pb := wantCreated(t, ra), wantCreated(t, rb)
		if ra.hdr.Get(HeaderReplayed) != "" || rb.hdr.Get(HeaderReplayed) != "" || pa["id"] == pb["id"] {
			t.Fatalf("not independent: %s / %s", ra.body, rb.body)
		}
		if pe.paymentRows(t, a) != 1 || pe.paymentRows(t, b) != 1 {
			t.Fatal("each tenant must have exactly its own payment")
		}
	})

	t.Run("TST-IDM-005 same key in test and live", func(t *testing.T) {
		// TST-IDM-005: same key, test vs live → independent.
		testT := pe.tenant(t, "test")
		liveT := pe.tenantEnv(t, testT.s.TenantID, "live")
		body := payBody(250000, "INR", "ord_idm005", upiIntent, `"confirm":false`)
		rt := pe.call("POST", "/v1/payments", body, testT.hdr("k-idm-005")...)
		rl := pe.call("POST", "/v1/payments", body, liveT.hdr("k-idm-005")...)
		pt, pl := wantCreated(t, rt), wantCreated(t, rl)
		if rt.hdr.Get(HeaderReplayed) != "" || rl.hdr.Get(HeaderReplayed) != "" || pt["id"] == pl["id"] {
			t.Fatalf("not independent: %s / %s", rt.body, rl.body)
		}
		if pt["livemode"] != false || pl["livemode"] != true {
			t.Fatalf("livemode test=%v live=%v", pt["livemode"], pl["livemode"])
		}
		if pe.paymentRows(t, testT) != 1 || pe.paymentRows(t, liveT) != 1 {
			t.Fatal("each environment must have exactly its own payment")
		}
	})

	t.Run("TST-IDM-006 key reused after retention", func(t *testing.T) {
		// TST-IDM-006: the key is reused after the retention period (clock +31 d) → a new
		// payment is created. Retention is the spec default of 30 days; instead of waiting, the
		// record is aged by 31 days. Both paths are covered: the retention job purged the
		// record, and the record expired but was not purged yet.
		tn := pe.tenant(t, "test")
		pe.conn(t, tn, connSpec{})
		// The identical request is sent again, so order_id uniqueness is switched off for it.
		pe.sysExec(t, `UPDATE tenants SET settings = settings || '{"order_id_unique":false}' WHERE id = $1`, tn.s.TenantID)
		time.Sleep(5 * time.Millisecond) // tenant cache TTL (1 ms in planEnv)
		for _, purge := range []bool{true, false} {
			key := "k-idm-006-kept"
			if purge {
				key = "k-idm-006-purged"
			}
			body := payBody(250000, "INR", "ord_idm006", upiIntent, "")
			first := wantCreated(t, pe.call("POST", "/v1/payments", body, tn.hdr(key)...))
			state, created, expires := pe.idemRecord(t, tn, key)
			if state != "completed" || expires.Sub(created) != idemRetention {
				t.Fatalf("record %s: state %s retention %s, want completed and %s", key, state, expires.Sub(created), idemRetention)
			}
			// Within retention: replayed.
			if r := pe.call("POST", "/v1/payments", body, tn.hdr(key)...); r.hdr.Get(HeaderReplayed) != "true" || str(r.json(t), "id") != first["id"] {
				t.Fatalf("replay within retention: %d %s", r.code, r.body)
			}
			// Clock +31 days for this record.
			pe.sysExec(t, `UPDATE idempotency_records SET created_at = created_at - interval '31 days', expires_at = expires_at - interval '31 days'
				WHERE tenant_id = $1 AND environment = $2 AND key = $3`, tn.s.TenantID, tn.s.Environment, key)
			if purge {
				n, err := idempotency.Purge(pe.ctx, pe.d)
				if err != nil {
					t.Fatal(err)
				}
				if n < 1 || pe.sysCount(t, `SELECT count(*) FROM idempotency_records WHERE tenant_id = $1 AND key = $2`, tn.s.TenantID, key) != 0 {
					t.Fatalf("purge removed %d records; the expired one is still there", n)
				}
			}
			r := pe.call("POST", "/v1/payments", body, tn.hdr(key)...)
			second := wantCreated(t, r)
			if r.hdr.Get(HeaderReplayed) != "" || second["id"] == first["id"] {
				t.Fatalf("purge=%v: the expired key was replayed: %s", purge, r.body)
			}
			if state, _, _ := pe.idemRecord(t, tn, key); state != "completed" {
				t.Fatalf("the reused key's new record is %s", state)
			}
		}
		if n := pe.paymentRows(t, tn); n != 4 {
			t.Fatalf("%d payments, want 4 (two per key)", n)
		}
	})

	t.Run("TST-IDM-007 crash before the payment insert", func(t *testing.T) {
		// TST-IDM-007: the server crashed after writing the idempotency record (in_progress)
		// and before inserting the payment (03 §3.9, first crash window). While the crashed
		// request's lock lasts, a retry gets 409 in progress; once the lock lapses the record
		// is taken over and the retry succeeds with exactly one payment.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		body := payBody(250000, "INR", "ord_idm007", upiIntent, "")
		const key = "k-idm-007"
		res, err := pe.idem.Begin(pe.ctx, tn.s, key, "POST", "/v1/payments", idempotency.RequestHash("POST", "/v1/payments", []byte(body)))
		if err != nil || res.Outcome != idempotency.Proceed {
			t.Fatalf("begin: %+v %v", res, err)
		}
		// ... crash: no payment, no Complete, no Release.
		r := pe.call("POST", "/v1/payments", body, tn.hdr(key)...)
		wantErr(t, r, 409, "idempotency_request_in_progress", "-")
		if r.hdr.Get("Retry-After") != "1" || pe.paymentRows(t, tn) != 0 {
			t.Fatalf("in-progress retry: %v, %d payments", r.hdr, pe.paymentRows(t, tn))
		}
		// The crashed request's lock lapses.
		pe.sysExec(t, `UPDATE idempotency_records SET locked_until = now() - interval '1 second' WHERE tenant_id = $1 AND environment = $2 AND key = $3`,
			tn.s.TenantID, tn.s.Environment, key)
		r = pe.call("POST", "/v1/payments", body, tn.hdr(key)...)
		p := wantCreated(t, r)
		if p["status"] != "requires_customer_action" {
			t.Fatalf("retry: %s", r.body)
		}
		if pe.paymentRows(t, tn) != 1 || pe.cs.Calls(conn, "create") != 1 {
			t.Fatalf("payments %d creates %d", pe.paymentRows(t, tn), pe.cs.Calls(conn, "create"))
		}
		if r := pe.call("POST", "/v1/payments", body, tn.hdr(key)...); r.hdr.Get(HeaderReplayed) != "true" || str(r.json(t), "id") != p["id"] {
			t.Fatalf("after recovery: %d %s", r.code, r.body)
		}
	})

	t.Run("TST-IDM-007 variant crash after the payment insert", func(t *testing.T) {
		// TST-IDM-007 (second crash window): the payment was inserted (the record names it) but
		// the response was never stored. The retry resumes with that payment instead of
		// creating a second one.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		body := payBody(250000, "INR", "ord_idm007b", upiIntent, "")
		const key = "k-idm-007b"
		if _, err := pe.idem.Begin(pe.ctx, tn.s, key, "POST", "/v1/payments", idempotency.RequestHash("POST", "/v1/payments", []byte(body))); err != nil {
			t.Fatal(err)
		}
		o, err := pe.e.Create(pe.ctx, tn.s, payments.CreateParams{Amount: 250000, Currency: "INR", OrderID: "ord_idm007b",
			Method: upiMethod(), Confirm: true, ReturnURL: "https://merchant.example/return", IdempotencyKey: key})
		if err != nil {
			t.Fatal(err)
		}
		// ... crash before Complete; the lock lapses.
		pe.sysExec(t, `UPDATE idempotency_records SET locked_until = now() - interval '1 second' WHERE tenant_id = $1 AND environment = $2 AND key = $3`,
			tn.s.TenantID, tn.s.Environment, key)
		r := pe.call("POST", "/v1/payments", body, tn.hdr(key)...)
		if (r.code != 200 && r.code != 201) || str(r.json(t), "id") != o.ID || r.hdr.Get(HeaderReplayed) != "true" {
			t.Fatalf("resume: %d %v %s", r.code, r.hdr, r.body)
		}
		if pe.paymentRows(t, tn) != 1 || pe.cs.Calls(conn, "create") != 1 {
			t.Fatalf("payments %d creates %d", pe.paymentRows(t, tn), pe.cs.Calls(conn, "create"))
		}
	})

	t.Run("TST-IDM-007 variant crash before routing", func(t *testing.T) {
		// 03 §3.9 "before operation insert commits": Create's first transaction committed the
		// payment and attached it to the key, then the process died before routing. Nothing
		// reached a provider. The retry with the same key and body is reprocessed: the payment
		// is confirmed now, exactly once.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		body := payBody(250000, "INR", "ord_idm007c", upiIntent, "")
		const key = "k-idm-007c"
		if _, err := pe.idem.Begin(pe.ctx, tn.s, key, "POST", "/v1/payments", idempotency.RequestHash("POST", "/v1/payments", []byte(body))); err != nil {
			t.Fatal(err)
		}
		// Confirm: false reproduces exactly what the crashed request left behind.
		o, err := pe.e.Create(pe.ctx, tn.s, payments.CreateParams{Amount: 250000, Currency: "INR", OrderID: "ord_idm007c",
			Method: upiMethod(), Confirm: false, ReturnURL: "https://merchant.example/return", IdempotencyKey: key})
		if err != nil {
			t.Fatal(err)
		}
		if o.Status != "created" || pe.cs.Calls(conn, "create") != 0 {
			t.Fatalf("crash state: %s, %d creates", o.Status, pe.cs.Calls(conn, "create"))
		}
		pe.sysExec(t, `UPDATE idempotency_records SET locked_until = now() - interval '1 second' WHERE tenant_id = $1 AND environment = $2 AND key = $3`,
			tn.s.TenantID, tn.s.Environment, key)
		r := pe.call("POST", "/v1/payments", body, tn.hdr(key)...)
		p := r.json(t)
		if (r.code != 200 && r.code != 201) || str(p, "id") != o.ID || p["status"] != "requires_customer_action" {
			t.Fatalf("resume: %d %v %s", r.code, r.hdr, r.body)
		}
		if pe.paymentRows(t, tn) != 1 || pe.cs.Calls(conn, "create") != 1 {
			t.Fatalf("payments %d creates %d", pe.paymentRows(t, tn), pe.cs.Calls(conn, "create"))
		}
		// Another retry shows the same payment and sends nothing more.
		r = pe.call("POST", "/v1/payments", body, tn.hdr(key)...)
		if str(r.json(t), "id") != o.ID || pe.cs.Calls(conn, "create") != 1 {
			t.Fatalf("second retry: %d %s, %d creates", r.code, r.body, pe.cs.Calls(conn, "create"))
		}
	})

	t.Run("TST-IDM-007 variant crash before routing, confirm false", func(t *testing.T) {
		// A create with confirm=false that crashed before its response was stored is not
		// confirmed by the retry.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		body := payBody(250000, "INR", "ord_idm007d", upiIntent, `"confirm":false`)
		const key = "k-idm-007d"
		if _, err := pe.idem.Begin(pe.ctx, tn.s, key, "POST", "/v1/payments", idempotency.RequestHash("POST", "/v1/payments", []byte(body))); err != nil {
			t.Fatal(err)
		}
		o, err := pe.e.Create(pe.ctx, tn.s, payments.CreateParams{Amount: 250000, Currency: "INR", OrderID: "ord_idm007d",
			Method: upiMethod(), Confirm: false, ReturnURL: "https://merchant.example/return", IdempotencyKey: key})
		if err != nil {
			t.Fatal(err)
		}
		pe.sysExec(t, `UPDATE idempotency_records SET locked_until = now() - interval '1 second' WHERE tenant_id = $1 AND environment = $2 AND key = $3`,
			tn.s.TenantID, tn.s.Environment, key)
		r := pe.call("POST", "/v1/payments", body, tn.hdr(key)...)
		if str(r.json(t), "id") != o.ID || pe.cs.Calls(conn, "create") != 0 {
			t.Fatalf("resume of an unconfirmed create: %d %s, %d creates", r.code, r.body, pe.cs.Calls(conn, "create"))
		}
	})

	t.Run("TST-IDM-008 timeout after accept then retry", func(t *testing.T) {
		// TST-IDM-008: provider timeout after accepting (magic 06); the merchant retries with
		// the same key → the replay shows processing with outcome_uncertain, and the provider is
		// not called a second time. The connection's provider has weak idempotency, so PayMesh
		// itself must not resend the create either (05 §5.3, 06 §6.9); with a strong provider
		// the engine's own same-key retry (TST-FOV-009) settles the state first.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{settings: map[string]any{"sandbox_profile": `{"idempotency":"weak"}`}})
		body := payBody(250006, "INR", "ord_idm008", upiIntent, "")
		p := wantCreated(t, pe.call("POST", "/v1/payments", body, tn.hdr("k-idm-008")...))
		if p["status"] != "processing" || p["outcome_uncertain"] != true {
			t.Fatalf("first response: %v", p)
		}
		if n := pe.cs.Calls(conn, "create"); n != 1 {
			t.Fatalf("%d provider creates after the first request", n)
		}
		r := pe.call("POST", "/v1/payments", body, tn.hdr("k-idm-008")...)
		rp := r.json(t)
		if r.code != 201 || r.hdr.Get(HeaderReplayed) != "true" || rp["id"] != p["id"] || rp["status"] != "processing" || rp["outcome_uncertain"] != true {
			t.Fatalf("retry: %d %v %s", r.code, r.hdr, r.body)
		}
		if n := pe.cs.Calls(conn, "create"); n != 1 {
			t.Fatalf("%d provider creates after the merchant retry", n)
		}
		if n := pe.attemptRows(t, str(p, "id")); n != 1 {
			t.Fatalf("%d attempts", n)
		}
		if n := pe.paymentRows(t, tn); n != 1 {
			t.Fatalf("%d payments", n)
		}
	})

	t.Run("TST-IDM-008 variant strong provider idempotency", func(t *testing.T) {
		// TST-IDM-008 with a strong-idempotency provider: the merchant's retry still adds no
		// provider call and returns the stored result.
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		body := payBody(250006, "INR", "ord_idm008s", upiIntent, "")
		p := wantCreated(t, pe.call("POST", "/v1/payments", body, tn.hdr("k-idm-008s")...))
		before := pe.cs.Calls(conn, "create")
		r := pe.call("POST", "/v1/payments", body, tn.hdr("k-idm-008s")...)
		if r.code != 201 || r.hdr.Get(HeaderReplayed) != "true" || !sameJSON(t, r.body, mustJSON(t, p)) {
			t.Fatalf("retry: %d %v %s", r.code, r.hdr, r.body)
		}
		if n := pe.cs.Calls(conn, "create"); n != before {
			t.Fatalf("the merchant retry called the provider (%d → %d creates)", before, n)
		}
		if n := pe.sysCount(t, `SELECT count(*) FROM sandbox_objects WHERE connection_id = $1 AND kind = 'payment'`, conn); n != 1 {
			t.Fatalf("%d provider payments", n)
		}
	})

	t.Run("TST-IDM-009 reordered body keys", func(t *testing.T) {
		// TST-IDM-009: body keys reordered (and re-spaced), same content → the same request.
		tn := pe.tenant(t, "test")
		pe.conn(t, tn, connSpec{})
		a := `{"amount":250000,"currency":"INR","order_id":"ord_idm009","payment_method":{"type":"upi","upi":{"flow":"intent"}},"metadata":{"a":"1","b":"2"}}`
		b := `{ "metadata": {"b":"2", "a":"1"}, "payment_method": {"upi": {"flow": "intent"}, "type": "upi"},
			"order_id": "ord_idm009", "currency": "INR", "amount": 250000 }`
		p := wantCreated(t, pe.call("POST", "/v1/payments", a, tn.hdr("k-idm-009")...))
		r := pe.call("POST", "/v1/payments", b, tn.hdr("k-idm-009")...)
		if r.code != 201 || r.hdr.Get(HeaderReplayed) != "true" || str(r.json(t), "id") != p["id"] {
			t.Fatalf("reordered: %d %v %s", r.code, r.hdr, r.body)
		}
		if n := pe.paymentRows(t, tn); n != 1 {
			t.Fatalf("%d payments", n)
		}
	})

	t.Run("TST-IDM-010 key of 256 characters", func(t *testing.T) {
		// TST-IDM-010: a 256-character key → 400 (255 is the maximum and is accepted).
		tn := pe.tenant(t, "test")
		conn := pe.conn(t, tn, connSpec{})
		wantErr(t, pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_idm010", upiIntent, ""), tn.hdr(strings.Repeat("k", 256))...),
			400, "invalid_request", HeaderIdempotencyKey)
		if pe.paymentRows(t, tn) != 0 || pe.cs.total(conn) != 0 {
			t.Fatal("a payment was created with an over-long key")
		}
		wantCreated(t, pe.call("POST", "/v1/payments", payBody(250000, "INR", "ord_idm010", upiIntent, ""), tn.hdr(strings.Repeat("k", 255))...))
	})
}
