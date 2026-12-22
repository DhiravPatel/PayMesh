package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/batches"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/testdb"
)

// batchTest is a wired server with a sandbox connection and a test key.
type batchTest struct {
	*contractClient
	ctx context.Context
	d   *db.DB
	s   *stack
	sc  db.Scope
	id  string // of the key
	c   *config.Config
}

func newBatchTest(t *testing.T) *batchTest {
	t.Helper()
	d := testdb.New(t)
	contract.Events(t, d)
	ctx := context.Background()
	env := map[string]string{"HOME": t.TempDir(), "PAYMESH_DATABASE_URL": d.Pool.Config().ConnString(), "PAYMESH_DATABASE_MAX_CONNS": "12"}
	c, err := config.Load(config.Options{Getenv: func(k string) string { return env[k] }, Local: true, Defaults: sandboxDefaults})
	if err != nil {
		t.Fatal(err)
	}
	if err := runInit(ctx, c, initOptions{tenantName: "Batches", country: "IN", currency: "INR", adminEmail: "admin@localhost", sandboxConnection: true}); err != nil {
		t.Fatal(err)
	}
	s, err := build(ctx, c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.lookup.Close(); s.d.Close() })
	srv, err := s.apiServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close(ctx) })
	b := &batchTest{ctx: ctx, d: d, s: s, sc: db.Scope{Environment: "test"}, c: c}
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT tenant_id FROM provider_connections LIMIT 1`).Scan(&b.sc.TenantID)
	}); err != nil {
		t.Fatal(err)
	}
	b.contractClient = &contractClient{t: t, h: contract.Handler(t, srv.Handler())}
	k := b.newKey("secret", nil)
	b.key, b.id = k.Secret, k.ID
	return b
}

func (b *batchTest) newKey(kind string, refundLimit *int64, scopes ...string) *auth.APIKey {
	b.t.Helper()
	var key *auth.APIKey
	if err := b.d.Tenant(b.ctx, b.sc, func(tx db.Tx) (err error) {
		key, err = newKeys(b.d, peppers(b.c, b.s.kek), b.s.log).Create(b.ctx, tx, auth.NewKeySpec{TenantID: b.sc.TenantID, Environment: "test", Kind: kind,
			Name: "batch", Scopes: scopes, DailyRefundLimit: refundLimit})
		return err
	}); err != nil {
		b.t.Fatal(err)
	}
	return key
}

func (b *batchTest) pay(amount int64) (id, order string) {
	b.t.Helper()
	order = ids.New("ord_")
	p := b.call(201, "POST", "/v1/payments", fmt.Sprintf(`{"amount":%d,"currency":"INR","order_id":%q,"payment_method":"card","return_url":"https://shop.example/r"}`, amount, order),
		"PayMesh-Sandbox-Scenario", "instant_success")
	if p["status"] != "succeeded" {
		b.t.Fatalf("payment %v", p)
	}
	return p["id"].(string), order
}

func (b *batchTest) create(typ string, rows ...string) string {
	b.t.Helper()
	return b.call(201, "POST", "/v1/batches", fmt.Sprintf(`{"type":%q,"name":"sheet.csv","rows":[%s]}`, typ, strings.Join(rows, ",")))["id"].(string)
}

func (b *batchTest) run(id string) {
	b.t.Helper()
	for range 20 {
		err := b.s.batches.Run(b.ctx, b.sc, id)
		var again *jobs.RetryAfter
		if errors.As(err, &again) {
			continue
		}
		if err != nil {
			b.t.Fatal(err)
		}
		return
	}
	b.t.Fatal("the batch does not end")
}

func (b *batchTest) batch(id string, status string, created, failed, skipped, pending float64) map[string]any {
	b.t.Helper()
	o := b.call(200, "GET", "/v1/batches/"+id, "")
	if o["status"] != status || o["created"] != created || o["failed"] != failed || o["skipped"] != skipped || o["pending"] != pending {
		b.t.Fatalf("batch %v, want %s with %v created, %v failed, %v skipped, %v pending", o, status, created, failed, skipped, pending)
	}
	return o
}

func (b *batchTest) rows(id, query string) []map[string]any {
	b.t.Helper()
	var out []map[string]any
	for _, r := range b.call(200, "GET", "/v1/batches/"+id+"/rows?limit=100"+query, "")["data"].([]any) {
		out = append(out, r.(map[string]any))
	}
	return out
}

func (b *batchTest) count(q string, args ...any) (n int) {
	b.t.Helper()
	if err := b.d.System(b.ctx, func(tx db.Tx) error { return tx.QueryRow(b.ctx, q, args...).Scan(&n) }); err != nil {
		b.t.Fatal(err)
	}
	return n
}

// A batch of payment links: each row makes the link it describes, and a row that fails does not stop
// the others.
func TestBatchOfPaymentLinks(t *testing.T) {
	b := newBatchTest(t)
	b.call(201, "POST", "/v1/payment_links", `{"amount":500,"currency":"INR","reference":"INV-2"}`)
	id := b.create("payment_links", `{"amount":1500,"currency":"INR","description":"Fees","reference":"INV-1","customer_notify":{"email":"asha@example.com"}}`,
		`{"amount":2500,"currency":"INR","reference":"INV-2"}`, `{"amount":3500,"currency":"INR","accept_partial":true}`)
	o := b.batch(id, "pending", 0, 0, 0, 3)
	if o["total"] != 3.0 || o["name"] != "sheet.csv" || o["type"] != "payment_links" {
		t.Fatalf("batch %v", o)
	}
	b.run(id)
	if o := b.batch(id, "completed", 2, 1, 0, 0); o["completed_at"] == nil {
		t.Fatal("no completed_at")
	}
	rows := b.rows(id, "")
	if len(rows) != 3 || rows[0]["row_number"] != 1.0 || rows[0]["reference"] != "INV-1" || rows[0]["amount"] != 1500.0 ||
		!strings.Contains(fmt.Sprint(rows[0]["url"]), "/pay/") || rows[1]["status"] != "failed" || rows[1]["error"].(map[string]any)["param"] != "reference" {
		t.Fatalf("rows %v", rows)
	}
	link := b.call(200, "GET", "/v1/payment_links/"+rows[0]["object_id"].(string), "")
	if link["amount"] != 1500.0 || link["description"] != "Fees" || link["url"] != rows[0]["url"] {
		t.Fatalf("link %v", link)
	}
	if got := b.rows(id, "&status=failed"); len(got) != 1 {
		t.Fatalf("failed rows %v", got)
	}
	// Nothing of what was entered is kept, and a second run changes nothing.
	b.run(id)
	if n := b.count(`SELECT count(*) FROM batch_rows WHERE input_enc IS NOT NULL`); n != 0 {
		t.Fatalf("%d rows still hold their input", n)
	}
	if n := b.count(`SELECT count(*) FROM payment_links`); n != 3 {
		t.Fatalf("%d links", n)
	}
	if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = 'batch.completed' AND object_id = $1`, id); n != 1 {
		t.Fatalf("%d batch.completed events", n)
	}
	b.call(409, "POST", "/v1/batches/"+id+"/cancel", "")
}

// A batch of refunds, by payment or by order: each payment is refunded once however many workers
// run the batch at the same time.
func TestBatchOfRefundsOnce(t *testing.T) {
	b := newBatchTest(t)
	var rows []string
	for i := range 12 {
		id, order := b.pay(10000)
		if i%2 == 0 {
			rows = append(rows, fmt.Sprintf(`{"payment_id":%q,"amount":4000,"currency":"INR","reason":"requested_by_customer"}`, id))
		} else {
			rows = append(rows, fmt.Sprintf(`{"order_id":%q,"amount":4000}`, order))
		}
	}
	yen, _ := b.pay(10000)
	rows = append(rows, fmt.Sprintf(`{"payment_id":%q,"amount":500,"currency":"JPY"}`, yen), `{"order_id":"no-such-order"}`, `{"payment_id":"pay_01JZZZZZZZZZZZZZZZZZZZZZZZ"}`)
	id := b.create("refunds", rows...)
	// The lock that keeps two workers apart can run out, so run without it: delete it as they go.
	stop := make(chan struct{})
	var breaker sync.WaitGroup
	breaker.Add(1)
	go func() {
		defer breaker.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = b.d.System(b.ctx, func(tx db.Tx) error {
					_, err := tx.Exec(b.ctx, `DELETE FROM locks WHERE key = 'batch:' || $1`, id)
					return err
				})
				time.Sleep(time.Millisecond)
			}
		}
	}()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var again *jobs.RetryAfter
			if err := b.s.batches.Run(b.ctx, b.sc, id); err != nil && !errors.As(err, &again) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	close(stop)
	breaker.Wait()
	b.run(id)
	b.batch(id, "completed", 12, 3, 0, 0)
	if n := b.count(`SELECT count(*) FROM refunds`); n != 12 {
		t.Fatalf("%d refunds of 12 payments", n)
	}
	if n := b.count(`SELECT coalesce(max(n), 0) FROM (SELECT count(*)::int AS n FROM refunds GROUP BY payment_id) x`); n != 1 {
		t.Fatalf("a payment was refunded %d times", n)
	}
	if n := b.count(`SELECT count(*) FROM refunds WHERE status IN ('pending') AND created_at < now() - interval '1 minute'`); n != 0 {
		t.Fatal("refunds were not sent")
	}
	if n := b.count(`SELECT count(*) FROM refunds WHERE created_by = $1`, b.id); n != 12 {
		t.Fatalf("%d refunds name the key that made the batch", n)
	}
	if n := b.count(`SELECT count(*) FROM audit_events WHERE action = 'refund.created' AND details->>'batch_id' = $1`, id); n != 12 {
		t.Fatalf("%d refunds in the audit log", n)
	}
	for _, r := range b.rows(id, "&status=failed") {
		if e := r["error"].(map[string]any); e["code"] != "resource_missing" && (e["code"] != "currency_invalid" || r["payment_id"] != yen) {
			t.Errorf("failed row %v", r)
		}
	}
	// A row made says what was refunded, also when it named only an order and an amount.
	for _, r := range b.rows(id, "&status=created") {
		if r["currency"] != "INR" || r["amount"] != float64(4000) || !strings.HasPrefix(fmt.Sprint(r["payment_id"]), "pay_") {
			t.Errorf("created row %v", r)
		}
	}
}

// What a batch may do is checked again while it runs: a key's daily refund limit applies to each
// row, and revoking the key stops the batch.
func TestBatchPermissions(t *testing.T) {
	b := newBatchTest(t)
	main := b.key
	p1, _ := b.pay(5000)
	p2, _ := b.pay(5000)
	p3, _ := b.pay(5000)
	limit := int64(8000)
	limited := b.newKey("restricted", &limit, auth.ScopeRefundsWrite)
	b.key = limited.Secret
	id := b.create("refunds", `{"payment_id":"`+p1+`"}`, `{"payment_id":"`+p2+`"}`)
	b.run(id)
	b.batch(id, "completed", 1, 1, 0, 0)
	if r := b.rows(id, "&status=failed")[0]["error"].(map[string]any); r["code"] != "permission_denied" {
		t.Fatalf("beyond the key's limit: %v", r)
	}
	// This key cannot make, read or list links.
	b.call(403, "POST", "/v1/batches", `{"type":"payment_links","rows":[{"amount":100,"currency":"INR"}]}`)
	b.call(403, "GET", "/v1/batches?type=payment_links", "")
	b.key = main
	links := b.create("payment_links", `{"amount":100,"currency":"INR"}`)
	b.key = limited.Secret
	b.call(403, "GET", "/v1/batches/"+links, "")
	b.call(403, "POST", "/v1/batches/"+links+"/cancel", "")
	if list := b.call(200, "GET", "/v1/batches", "")["data"].([]any); len(list) != 1 {
		t.Fatalf("a refunds key lists %d batches", len(list))
	}
	stopped := b.create("refunds", `{"payment_id":"`+p3+`"}`)
	b.key = main
	b.call(200, "DELETE", "/v1/admin/api_keys/"+limited.ID, "")
	b.run(stopped)
	if o := b.batch(stopped, "cancelled", 0, 0, 1, 0); !strings.Contains(fmt.Sprint(o["error"]), "API key") {
		t.Fatalf("stopped batch %v", o)
	}
	if n := b.count(`SELECT count(*) FROM refunds WHERE payment_id = $1`, p3); n != 0 {
		t.Fatal("a revoked key refunded a payment")
	}
	weak := b.newKey("restricted", nil, auth.ScopePaymentsRead)
	b.key = weak.Secret
	b.call(403, "POST", "/v1/batches", `{"type":"refunds","rows":[{}]}`)
}

// Cancelling skips what was not made yet; a row in the middle of being made when the batch is
// cancelled is not made.
func TestBatchCancel(t *testing.T) {
	b := newBatchTest(t)
	p, _ := b.pay(5000)
	id := b.create("refunds", `{"payment_id":"`+p+`"}`)
	if o := b.call(200, "POST", "/v1/batches/"+id+"/cancel", ""); o["status"] != "cancelled" || o["skipped"] != 1.0 {
		t.Fatalf("cancelled %v", o)
	}
	b.call(200, "POST", "/v1/batches/"+id+"/cancel", "")
	b.run(id)
	b.batch(id, "cancelled", 0, 0, 1, 0)
	if n := b.count(`SELECT count(*) FROM refunds`); n != 0 {
		t.Fatal("a cancelled batch refunded a payment")
	}
	b.call(404, "GET", "/v1/batches/bat_01JZZZZZZZZZZZZZZZZZZZZZZZ", "")
}

// Mistakes are found before anything is made.
func TestBatchValidation(t *testing.T) {
	b := newBatchTest(t)
	pay := "pay_01JZZZZZZZZZZZZZZZZZZZZZZZ"
	many := strings.TrimSuffix(strings.Repeat(`{"amount":1,"currency":"INR"},`, batches.MaxRows+1), ",")
	for body, want := range map[string]string{
		`{"type":"payouts","rows":[{}]}`:                                                                                                "type",
		`{"type":"refunds","rows":[]}`:                                                                                                  "rows",
		`{"type":"payment_links","rows":[` + many + `]}`:                                                                                "rows",
		`{"type":"refunds","rows":[{"payment_id":"` + pay + `","order_id":"x"}]}`:                                                       "rows[0].payment_id",
		`{"type":"refunds","rows":[{"payment_id":"x"}]}`:                                                                                "rows[0].payment_id",
		`{"type":"refunds","rows":[{"payment_id":"` + pay + `","amount":0}]}`:                                                           "rows[0].amount",
		`{"type":"refunds","rows":[{"payment_id":"` + pay + `","reason":"x"}]}`:                                                         "rows[0].reason",
		`{"type":"refunds","rows":[{"payment_id":"` + pay + `","amount":5},{"payment_id":"` + pay + `"}]}`:                              "rows[1].payment_id",
		`{"type":"refunds","rows":[{"payment_id":"` + pay + `","extra":1}]}`:                                                            "rows[0].extra",
		`{"type":"payment_links","rows":[{"amount":5,"currency":"INR"},{"amount":-5,"currency":"INR"}]}`:                                "rows[1].amount",
		`{"type":"payment_links","rows":[7]}`:                                                                                           "rows[0]",
		`{"type":"payment_links","rows":[{"amount":5,"currency":"INR","reference":"A"},{"amount":5,"currency":"INR","reference":"A"}]}`: "rows[1].reference",
	} {
		e, _ := b.call(400, "POST", "/v1/batches", body)["error"].(map[string]any)
		if got, _ := e["param"].(string); !strings.HasPrefix(got, want) {
			t.Errorf("%.90s: param %q, want %s", body, got, want)
		}
	}
	e := b.call(400, "POST", "/v1/batches", `{"type":"payment_links","rows":[{"amount":-5,"currency":"INR"},{"amount":5,"currency":"INR"},{"currency":"INR"}]}`)["error"].(map[string]any)
	if d, _ := json.Marshal(e["details"]); !strings.Contains(string(d), `"invalid_rows":2`) || !strings.Contains(string(d), `"row":3`) {
		t.Errorf("details %s", d)
	}
	if n := b.count(`SELECT count(*) FROM batches`); n != 0 {
		t.Errorf("%d batches after refused requests", n)
	}
}

// A batch that reaches the hourly limit of e-mailed links waits and goes on; it does not fail the rows.
func TestBatchWaitsForALimit(t *testing.T) {
	b := newBatchTest(t)
	id := b.create("payment_links", `{"amount":100,"currency":"INR"}`)
	// A limit cannot be reached with test links, which are not e-mailed: stand in for the state it leaves.
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(b.ctx, `UPDATE batches SET status='running', wait_until=now()+interval '10 minutes', wait_reason='at most 500' WHERE id=$1`, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if o := b.batch(id, "running", 0, 0, 0, 1); o["wait_until"] == nil || o["wait_reason"] != "at most 500" {
		t.Fatalf("waiting batch %v", o)
	}
	b.run(id)
	if o := b.batch(id, "completed", 1, 0, 0, 0); o["wait_until"] != nil {
		t.Fatalf("finished batch %v", o)
	}
}

// Rows are made several at a time: a provider that takes its time does not make a batch take that
// time once per row. Refunds of one payment stay in row order, and a key's refund limit holds
// across the rows made at once.
func TestBatchRowsInParallel(t *testing.T) {
	b := newBatchTest(t)
	var rows []string
	for range 16 {
		id, _ := b.pay(10000)
		rows = append(rows, fmt.Sprintf(`{"payment_id":%q,"amount":1000}`, id))
	}
	// One payment refunded twice in one sheet: the first row fits, the second does not.
	twice, _ := b.pay(10000)
	rows = append(rows, fmt.Sprintf(`{"payment_id":%q,"amount":7000}`, twice), fmt.Sprintf(`{"payment_id":%q,"amount":7000}`, twice))
	// Every provider call now takes 400 ms.
	var conn string
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT id FROM provider_connections LIMIT 1`).Scan(&conn)
	}); err != nil {
		t.Fatal(err)
	}
	b.call(200, "PATCH", "/v1/admin/connections/"+conn, `{"settings":{"sandbox_profile":{"latency_p50":"400ms","latency_p99":"400ms"}}}`)
	id := b.create("refunds", rows...)
	started := time.Now()
	b.run(id)
	took := time.Since(started)
	b.batch(id, "completed", 17, 1, 0, 0)
	// One at a time it would take at least 18 × 400 ms.
	if took > 5*time.Second {
		t.Errorf("18 rows with a 400 ms provider took %s: rows are not made at once", took)
	}
	made := map[float64]bool{}
	for _, r := range b.rows(id, "&status=created") {
		made[r["row_number"].(float64)] = true
	}
	if !made[17] || made[18] {
		t.Fatalf("the refunds of one payment were not made in row order: created rows %v", made)
	}

	// A key's limit of 3,500 over several rows made at once: exactly three refunds of 1,000.
	limit := int64(3500)
	limited := b.newKey("restricted", &limit, auth.ScopeRefundsWrite)
	main := b.key
	rows = rows[:0]
	for range 6 {
		pid, _ := b.pay(5000)
		rows = append(rows, fmt.Sprintf(`{"payment_id":%q,"amount":1000}`, pid))
	}
	b.key = limited.Secret
	id = b.create("refunds", rows...)
	b.run(id)
	b.key = main
	b.batch(id, "completed", 3, 3, 0, 0)
}
