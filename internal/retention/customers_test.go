package retention

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// ret is a database with customers of chosen age and what belongs to them.
type ret struct {
	t    *testing.T
	ctx  context.Context
	d    *db.DB
	v    *vault.Vault
	sc   db.Scope
	cs   *customers.Store
	r    *CustomerRetention
	conn string
	logs *strings.Builder
}

const retDays = 365

var (
	long  = time.Now().AddDate(-2, 0, 0)   // before the cutoff
	fresh = time.Now().AddDate(0, -6, 0)   // after it
	edge  = time.Now().AddDate(0, 0, -364) // just after it
)

func newRet(t *testing.T) *ret {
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
	h := &ret{t: t, ctx: context.Background(), d: d, v: vault.New(d, kek), logs: &strings.Builder{}}
	h.cs = &customers.Store{Vault: h.v}
	log := slog.New(slog.NewTextHandler(h.logs, nil))
	h.r = &CustomerRetention{DB: d, Log: log, PageSize: 7, Eraser: &Eraser{DB: d, Customers: h.cs, Log: log,
		Payments: &payments.Engine{DB: d, Vault: h.v, Customers: h.cs}}}
	// Customers are aged by an update, which would otherwise count as activity.
	h.exec(`ALTER TABLE customers DISABLE TRIGGER trg_customers_touch`)
	h.sc = h.tenant("ten_ret_cus", retDays)
	h.conn = h.connection(h.sc)
	return h
}

func (h *ret) exec(q string, args ...any) {
	h.t.Helper()
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, q, args...)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *ret) count(q string, args ...any) (n int) {
	h.t.Helper()
	if err := h.d.System(h.ctx, func(tx db.Tx) error { return tx.QueryRow(h.ctx, q, args...).Scan(&n) }); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *ret) tenant(id string, days int) db.Scope {
	h.t.Helper()
	testdb.SeedTenant(h.t, h.d, id)
	if days > 0 {
		h.exec(`UPDATE tenants SET settings=jsonb_build_object('customer_retention_days', $2::int) WHERE id=$1`, id, days)
	}
	return db.Scope{TenantID: id, Environment: "test"}
}

func (h *ret) connection(sc db.Scope) string {
	id := ids.New(ids.Connection)
	h.exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
		VALUES ($1,$2,$3,'sandbox','S','active','{}','{INR}')`, id, sc.TenantID, sc.Environment)
	return id
}

// customer creates a customer last changed at the given time.
func (h *ret) customer(sc db.Scope, at time.Time) string {
	h.t.Helper()
	id := ""
	if err := h.d.Tenant(h.ctx, sc, func(tx db.Tx) error {
		name, email := "Retention Subject", "retention.subject@example.com"
		c, err := h.cs.Create(h.ctx, tx, sc, customers.Params{Name: &name, Email: &email})
		if err == nil {
			id = c.ID
		}
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	h.exec(`UPDATE customers SET created_at=$2, updated_at=$2 WHERE id=$1`, id, at)
	return id
}

func (h *ret) erased(id string) bool {
	h.t.Helper()
	return h.count(`SELECT count(*) FROM customers WHERE id=$1 AND anonymised_at IS NOT NULL AND name_enc IS NULL AND email_enc IS NULL AND email_hash IS NULL`, id) == 1
}

// pass runs the job as the runner does until the pass is complete, and returns the runs it took.
func (h *ret) pass() int {
	h.t.Helper()
	h.exec(`INSERT INTO jobs (kind, payload, run_at) VALUES ($1, '{}', now() + interval '1 day')`, JobCustomers)
	defer h.exec(`DELETE FROM jobs WHERE kind=$1`, JobCustomers)
	for runs := 1; ; runs++ {
		err := h.r.handle(h.ctx, h.job())
		var again *jobs.RetryAfter
		switch {
		case err == nil:
			return runs
		case !errors.As(err, &again) || runs > 1000:
			h.t.Fatalf("run %d: %v", runs, err)
		}
	}
}

func (h *ret) job() *jobs.Job {
	h.t.Helper()
	j := &jobs.Job{Kind: JobCustomers}
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT id, payload FROM jobs WHERE kind=$1`, JobCustomers).Scan(&j.ID, &j.Payload)
	}); err != nil {
		h.t.Fatal(err)
	}
	return j
}

// payment is a succeeded payment of age `long` unless changed. Empty customer: none.
type payment struct {
	customer, token, status, session string
	uncertain                        bool
	refundPending                    int
	updated                          time.Time
	attempt                          string // status of its attempt; empty: no attempt
	duplicate                        bool
	attemptUpdated                   time.Time
}

func (h *ret) payment(p payment) (id, attempt string) {
	h.t.Helper()
	or := func(t time.Time) time.Time {
		if t.IsZero() {
			return long
		}
		return t
	}
	if p.status == "" {
		p.status = "succeeded"
	}
	id = ids.New(ids.Payment)
	h.exec(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, amount_captured, amount_refund_pending, currency, status, outcome_uncertain,
		capture_method, customer_id, token_id, checkout_session_id, expires_at, created_at, updated_at)
		VALUES ($1,$2,$3,$1,100,100,$4,'INR',$5,$6,'automatic',NULLIF($7,''),NULLIF($8,''),NULLIF($9,''),$10,$10,$11)`,
		id, h.sc.TenantID, h.sc.Environment, p.refundPending, p.status, p.uncertain, p.customer, p.token, p.session, long, or(p.updated))
	if p.attempt != "" {
		attempt = ids.New(ids.Attempt)
		h.exec(`INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version,
			routing_decision_id, provider_reference, amount, currency, status, duplicate_capture, created_at, updated_at)
			VALUES ($1,$2,$3,$4,1,$5,'sandbox','1','rd',$1,100,'INR',$6,$7,$8,$9)`,
			attempt, id, h.sc.TenantID, h.sc.Environment, h.conn, p.attempt, p.duplicate, long, or(p.attemptUpdated))
	}
	return id, attempt
}

func (h *ret) refund(customer, status string, updated time.Time) string {
	pay, att := h.payment(payment{customer: customer, attempt: "succeeded"})
	return h.refundOf(pay, att, status, updated)
}

func (h *ret) refundOf(pay, att, status string, updated time.Time) string {
	id := ids.New(ids.Refund)
	h.exec(`INSERT INTO refunds (id, tenant_id, environment, payment_id, attempt_id, connection_id, amount, currency, status, provider_reference, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,100,'INR',$7,$1,$8,$9)`, id, h.sc.TenantID, h.sc.Environment, pay, att, h.conn, status, long, updated)
	return id
}

func (h *ret) dispute(customer, status string, updated time.Time) {
	pay, att := h.payment(payment{customer: customer, attempt: "succeeded"})
	h.exec(`INSERT INTO disputes (id, tenant_id, environment, payment_id, attempt_id, connection_id, provider_dispute_id, amount, currency, reason, status, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$1,100,'INR','fraud',$7,$8,$9)`, ids.New(ids.Dispute), h.sc.TenantID, h.sc.Environment, pay, att, h.conn, status, long, updated)
}

func (h *ret) mandate(customer, status string, updated time.Time) {
	h.exec(`INSERT INTO mandates (id, tenant_id, environment, customer_id, connection_id, method_type, status, amount_rule, max_amount, currency,
		frequency, provider_reference, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,'upi',$6,'max',100,'INR','monthly',$1,$7,$8)`,
		ids.New(ids.Mandate), h.sc.TenantID, h.sc.Environment, customer, h.conn, status, long, updated)
}

func (h *ret) session(customer, status string, updated time.Time) string {
	id := ids.New(ids.CheckoutSession)
	h.exec(`INSERT INTO checkout_sessions (id, tenant_id, environment, status, amount, currency, order_id, allowed_methods, method_order,
		client_secret_hash, customer_id, expires_at, created_at, updated_at)
		VALUES ($1,$2,$3,$4,100,'INR',$1,'{upi}','{upi}','\x00',NULLIF($5,''),$6,$6,$7)`, id, h.sc.TenantID, h.sc.Environment, status, customer, long, updated)
	return id
}

func (h *ret) token(customer string, created time.Time) string {
	id := ids.New(ids.PaymentMethod)
	h.exec(`INSERT INTO payment_method_tokens (id, tenant_id, environment, customer_id, connection_id, type, provider_token_enc, token_kind, display, created_at)
		VALUES ($1,$2,$3,$4,$5,'card','\x00','provider_token','{}',$6)`, id, h.sc.TenantID, h.sc.Environment, customer, h.conn, created)
	return id
}

func (h *ret) reconItem(object, status string) {
	run := ids.New(ids.ReconRun)
	h.exec(`INSERT INTO reconciliation_runs (id, tenant_id, environment, connection_id, source, period_start, period_end, status)
		VALUES ($1,$2,$3,$4,'provider_api',current_date,current_date,'completed')`, run, h.sc.TenantID, h.sc.Environment, h.conn)
	h.exec(`INSERT INTO reconciliation_items (id, tenant_id, environment, run_id, outcome, paymesh_object_id, details, status, created_at)
		VALUES ($1,$2,$3,$4,'state_mismatch',$5,'{}',$6,$7)`, ids.New(ids.ReconItem), h.sc.TenantID, h.sc.Environment, run, object, status, long)
}

// Customers are erased only when everything about them is old and final. Each "keep" case
// differs from a customer that is erased in one thing.
func TestCustomerRetentionErasesOnlyInactiveCustomers(t *testing.T) {
	h := newRet(t)
	type c struct {
		name  string
		setup func(id string)
	}
	var keep, erase []c
	add := func(l *[]c, name string, f func(id string)) { *l = append(*l, c{name, f}) }

	add(&erase, "no objects", func(string) {})
	for _, s := range []string{"succeeded", "failed", "cancelled", "expired"} {
		add(&erase, "payment "+s, func(id string) { h.payment(payment{customer: id, status: s}) })
	}
	for _, s := range []string{"created", "requires_review", "requires_customer_action", "processing", "authorized"} {
		add(&keep, "payment "+s, func(id string) { h.payment(payment{customer: id, status: s}) })
	}
	add(&keep, "one open payment among final ones", func(id string) {
		h.payment(payment{customer: id})
		h.payment(payment{customer: id, status: "processing"})
		h.payment(payment{customer: id})
	})
	add(&keep, "payment outcome uncertain", func(id string) { h.payment(payment{customer: id, status: "failed", uncertain: true}) })
	add(&keep, "payment with a pending refund amount", func(id string) { h.payment(payment{customer: id, refundPending: 10}) })
	add(&keep, "payment changed lately", func(id string) { h.payment(payment{customer: id, updated: fresh}) })
	add(&keep, "payment changed a day inside the period", func(id string) { h.payment(payment{customer: id, updated: edge}) })

	for _, s := range []string{"requires_action", "authorized", "failed", "cancelled", "expired"} {
		add(&erase, "expired payment, attempt "+s, func(id string) { h.payment(payment{customer: id, status: "expired", attempt: s}) })
	}
	for _, s := range []string{"initialized", "request_sent", "unknown", "processing"} {
		add(&keep, "expired payment, attempt "+s, func(id string) { h.payment(payment{customer: id, status: "expired", attempt: s}) })
	}
	add(&keep, "attempt changed lately", func(id string) { h.payment(payment{customer: id, attempt: "succeeded", attemptUpdated: fresh}) })
	add(&keep, "charged twice, not refunded", func(id string) {
		pay, att := h.payment(payment{customer: id, attempt: "succeeded", duplicate: true})
		h.refundOf(pay, att, "failed", long)
	})
	add(&erase, "charged twice, refunded", func(id string) {
		pay, att := h.payment(payment{customer: id, attempt: "succeeded", duplicate: true})
		h.refundOf(pay, att, "succeeded", long)
	})
	for _, s := range []string{"succeeded", "failed", "cancelled"} {
		add(&erase, "refund "+s, func(id string) { h.refund(id, s, long) })
	}
	for _, s := range []string{"pending", "processing", "unknown"} {
		add(&keep, "refund "+s, func(id string) { h.refund(id, s, long) })
	}
	add(&keep, "refund changed lately", func(id string) { h.refund(id, "succeeded", fresh) })
	add(&keep, "open discrepancy of an attempt", func(id string) {
		_, att := h.payment(payment{customer: id, attempt: "succeeded"})
		h.reconItem(att, "open")
	})
	add(&keep, "open discrepancy of a refund", func(id string) { h.reconItem(h.refund(id, "succeeded", long), "open") })
	add(&erase, "resolved discrepancy", func(id string) { h.reconItem(h.refund(id, "succeeded", long), "resolved") })

	for _, s := range []string{"won", "lost", "accepted", "warning_closed"} {
		add(&erase, "dispute "+s, func(id string) { h.dispute(id, s, long) })
	}
	for _, s := range []string{"warning_needs_response", "needs_response", "under_review", "a_state_of_a_later_release"} {
		add(&keep, "dispute "+s, func(id string) { h.dispute(id, s, long) })
	}
	add(&keep, "dispute changed lately", func(id string) { h.dispute(id, "won", fresh) })
	for _, s := range []string{"revoked", "expired", "failed"} {
		add(&erase, "mandate "+s, func(id string) { h.mandate(id, s, long) })
	}
	for _, s := range []string{"created", "requires_customer_action", "pending_confirmation", "active", "paused"} {
		add(&keep, "mandate "+s, func(id string) { h.mandate(id, s, long) })
	}
	add(&keep, "mandate changed lately", func(id string) { h.mandate(id, "revoked", fresh) })

	add(&erase, "session complete", func(id string) { h.session(id, "complete", long) })
	add(&keep, "session open", func(id string) { h.session(id, "open", long) })
	add(&keep, "session changed lately", func(id string) { h.session(id, "expired", fresh) })
	add(&keep, "open session of a failed payment", func(id string) {
		h.payment(payment{customer: id, status: "failed", session: h.session("", "open", long)})
	})

	add(&erase, "saved method, last used long ago", func(id string) { h.payment(payment{token: h.token(id, long)}) })
	add(&keep, "saved method added lately", func(id string) { h.token(id, fresh) })
	add(&keep, "saved method used lately by a payment without customer", func(id string) {
		h.payment(payment{token: h.token(id, long), updated: fresh})
	})
	add(&keep, "detached saved method in an open payment", func(id string) {
		tok := h.token(id, long)
		h.exec(`UPDATE payment_method_tokens SET status='detached' WHERE id=$1`, tok)
		h.payment(payment{token: tok, status: "authorized"})
	})
	add(&keep, "routed lately", func(id string) {
		h.exec(`INSERT INTO sticky_routes (tenant_id, environment, customer_id, method_type, connection_id, updated_at) VALUES ($1,$2,$3,'upi',$4,$5)`,
			h.sc.TenantID, h.sc.Environment, id, h.conn, fresh)
	})

	kept, gone := map[string]string{}, map[string]string{}
	for _, x := range keep {
		id := h.customer(h.sc, long)
		x.setup(id)
		kept[id] = x.name
	}
	for _, x := range erase {
		id := h.customer(h.sc, long)
		x.setup(id)
		gone[id] = x.name
	}
	kept[h.customer(h.sc, edge)] = "customer changed a day inside the period"
	createdLate := h.customer(h.sc, long)
	h.exec(`UPDATE customers SET created_at=$2 WHERE id=$1`, createdLate, fresh)
	kept[createdLate] = "customer created lately"

	h.pass()
	for id, name := range kept {
		if h.count(`SELECT count(*) FROM customers WHERE id=$1 AND anonymised_at IS NULL AND name_enc IS NOT NULL AND email_enc IS NOT NULL`, id) != 1 {
			t.Errorf("erased, must be kept: %s", name)
		}
	}
	for id, name := range gone {
		if !h.erased(id) {
			t.Errorf("kept, must be erased: %s", name)
		}
	}
	// One event per erased customer, like the API's, and one summary line.
	if n := h.count(`SELECT count(DISTINCT object_id) FROM audit_events WHERE action='customer.anonymised' AND actor_type='system'
		AND tenant_id=$1 AND environment='test' AND details->>'reason'='retention' AND details->>'customer_retention_days'='365'`, h.sc.TenantID); n != len(gone) {
		t.Errorf("%d audit events, want %d", n, len(gone))
	}
	if l := h.logs.String(); strings.Count(l, "\n") != 1 || !strings.Contains(l, fmt.Sprintf("erased=%d guest_payments=1 failed=0", len(gone))) {
		t.Errorf("log: %s", l)
	}
	if n := h.count(`SELECT count(*) FROM jobs WHERE kind <> $1`, customers.JobMethodRemove); n != 0 {
		t.Errorf("%d jobs left", n)
	}
	// A second pass changes nothing.
	h.pass()
	if n := h.count(`SELECT count(*) FROM audit_events WHERE action='customer.anonymised'`); n != len(gone) {
		t.Errorf("second pass erased again: %d events, want %d", n, len(gone))
	}
}

// The setting decides which tenants take part; both environments, suspended and closed tenants
// included. A pass that spends its budget after every customer continues where it stopped.
func TestCustomerRetentionScopesAndResume(t *testing.T) {
	h := newRet(t)
	h.r.Budget = time.Nanosecond
	h.r.PageSize = 2
	var gone, kept []string
	gone = append(gone, h.customer(h.sc, long), h.customer(h.sc, long), h.customer(h.sc, long), h.customer(db.Scope{TenantID: h.sc.TenantID, Environment: "live"}, long))
	for _, status := range []string{"suspended", "closed"} {
		sc := h.tenant("ten_ret_"+status, 30)
		h.exec(`UPDATE tenants SET status=$2 WHERE id=$1`, sc.TenantID, status)
		gone = append(gone, h.customer(sc, long), h.customer(sc, time.Now().AddDate(0, 0, -31)))
		kept = append(kept, h.customer(sc, time.Now().AddDate(0, 0, -29)))
	}
	kept = append(kept, h.customer(h.tenant("ten_ret_off", 0), long))
	invalid := h.tenant("ten_ret_invalid", 5) // below the minimum: not a setting PayMesh accepted
	kept = append(kept, h.customer(invalid, long))
	zero := h.tenant("ten_ret_zero", 0)
	h.exec(`UPDATE tenants SET settings='{"customer_retention_days":0}' WHERE id=$1`, zero.TenantID)
	kept = append(kept, h.customer(zero, long))

	// A period set today erases nobody yet; one set two days ago does.
	recent, settled := h.tenant("ten_ret_recent", 30), h.tenant("ten_ret_settled", 30)
	for _, sc := range []db.Scope{recent, settled} {
		if err := h.d.System(h.ctx, func(tx db.Tx) error {
			_, err := audit.Write(h.ctx, tx, audit.Event{TenantID: sc.TenantID, Action: "tenant.dangerous_setting_changed",
				Details: map[string]any{"setting": "customer_retention_days", "value": 30}})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	h.exec(`ALTER TABLE audit_events DISABLE TRIGGER USER`)
	h.exec(`UPDATE audit_events SET created_at = now() - interval '2 days' WHERE tenant_id=$1`, settled.TenantID)
	kept = append(kept, h.customer(recent, long))
	gone = append(gone, h.customer(settled, long))

	if runs := h.pass(); runs < len(gone) {
		t.Errorf("finished in %d runs, the budget allows one customer each", runs)
	}
	for _, id := range gone {
		if !h.erased(id) {
			t.Errorf("customer %s kept", id)
		}
	}
	for _, id := range kept {
		if h.erased(id) {
			t.Errorf("customer %s erased", id)
		}
	}
	if l := h.logs.String(); strings.Count(l, "pass finished") != 1 || !strings.Contains(l, fmt.Sprintf("tenant_environments=10 erased=%d", len(gone))) {
		t.Errorf("log: %s", l)
	}
}

// The copies go with the customer. When removing them fails, the customer is anonymised, the
// queued job completes the erasure, and it refuses customers that are not anonymised.
func TestCustomerRetentionErasesCopies(t *testing.T) {
	h := newRet(t)
	withDetails := func(cus string, corrupt bool) string {
		pay, _ := h.payment(payment{customer: cus})
		if err := h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
			enc, err := h.v.EncryptField(h.ctx, tx, h.sc, "payments", pay, "details_enc",
				[]byte(`{"customer":{"email":"retention.subject@example.com"},"ip":"203.0.113.9"}`))
			if err != nil {
				return err
			}
			if corrupt {
				enc = []byte{0}
			}
			_, err = tx.Exec(h.ctx, `UPDATE payments SET details_enc=$2 WHERE id=$1 AND tenant_id=$3`, pay, enc, h.sc.TenantID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return pay
	}
	good, bad := h.customer(h.sc, long), h.customer(h.sc, long)
	pay, badPay := withDetails(good, false), withDetails(bad, true)
	h.exec(`ALTER TABLE payments DISABLE TRIGGER USER`)
	h.exec(`UPDATE payments SET updated_at=created_at`)
	h.pass()
	var plain []byte
	if err := h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		var enc []byte
		if err := tx.QueryRow(h.ctx, `SELECT details_enc FROM payments WHERE id=$1 AND tenant_id=$2`, pay, h.sc.TenantID).Scan(&enc); err != nil {
			return err
		}
		var err error
		plain, err = h.v.DecryptField(h.ctx, tx, h.sc, "payments", pay, "details_enc", enc)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !h.erased(good) || strings.Contains(string(plain), "retention.subject") || strings.Contains(string(plain), "203.0.113.9") {
		t.Errorf("payment details kept: %s", plain)
	}
	if !h.erased(bad) || !strings.Contains(h.logs.String(), "erased=2 guest_payments=0 failed=1") {
		t.Errorf("failed copies: %s", h.logs)
	}

	job := &jobs.Job{Kind: JobEraseCopies, TenantID: h.sc.TenantID, Environment: h.sc.Environment}
	if err := h.d.System(h.ctx, func(tx db.Tx) error { // exactly the failed one is left
		return tx.QueryRow(h.ctx, `SELECT payload FROM jobs WHERE kind=$1 AND run_at > now() + interval '10 minutes' AND tenant_id=$2
			AND (SELECT count(*) FROM jobs) = 1`, JobEraseCopies, h.sc.TenantID).Scan(&job.Payload)
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.r.Eraser.handleEraseCopies(h.ctx, job); err == nil {
		t.Fatal("corrupt details: want an error, so that the runner retries")
	}
	h.exec(`UPDATE payments SET details_enc=NULL WHERE id=$1`, badPay)
	if err := h.r.Eraser.handleEraseCopies(h.ctx, job); err != nil {
		t.Fatal(err)
	}
	live := h.customer(h.sc, long)
	var perm *jobs.Permanent
	other := h.tenant("ten_ret_other", 0)
	for name, j := range map[string]*jobs.Job{
		"customer not anonymised": {TenantID: h.sc.TenantID, Environment: "test", Payload: json.RawMessage(`{"customer_id":"` + live + `"}`)},
		"another tenant":          {TenantID: other.TenantID, Environment: "test", Payload: json.RawMessage(`{"customer_id":"` + good + `"}`)},
		"no tenant":               {Payload: json.RawMessage(`{"customer_id":"` + good + `"}`)},
	} {
		if err := h.r.Eraser.handleEraseCopies(h.ctx, j); !errors.As(err, &perm) {
			t.Errorf("%s: %v, want a permanent failure", name, err)
		}
	}
}

// When erasures keep failing the pass stops, and its retry continues with the next customer.
func TestCustomerRetentionStopsWhenErasuresFail(t *testing.T) {
	h := newRet(t)
	for range maxErasureFailures + 1 {
		cus := h.customer(h.sc, long)
		h.exec(`UPDATE customers SET name_enc='\x00' WHERE id=$1`, cus) // cannot be decrypted
	}
	h.exec(`INSERT INTO jobs (kind, payload, run_at) VALUES ($1, '{}', now())`, JobCustomers)
	if err := h.r.handle(h.ctx, h.job()); err == nil || !strings.Contains(err.Error(), "in a row") {
		t.Fatalf("first run: %v", err)
	}
	if err := h.r.handle(h.ctx, h.job()); err != nil || !strings.Contains(h.logs.String(), fmt.Sprintf("erased=0 guest_payments=0 failed=%d", maxErasureFailures+1)) {
		t.Fatalf("second run: %v %s", err, h.logs)
	}
	if n := h.count(`SELECT count(*) FROM customers WHERE anonymised_at IS NOT NULL`) + h.count(`SELECT count(*) FROM audit_events`); n != 0 {
		t.Errorf("a failed erasure left %d changes", n)
	}
}

// A payment created while the job decides about its customer keeps the customer, and so does a
// setting turned off meanwhile.
func TestCustomerRetentionChecksAgainUnderLock(t *testing.T) {
	h := newRet(t)
	cus := h.customer(h.sc, long)
	done := make(chan bool, 1)
	if err := h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		if _, err := h.cs.GetForShare(h.ctx, tx, h.sc, cus); err != nil { // as payments.attachCustomer
			return err
		}
		go func() {
			erased, err := h.r.erase(h.ctx, h.sc, cus)
			done <- erased || err != nil
		}()
		for deadline := time.Now().Add(10 * time.Second); h.count(`SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) == 0; {
			if time.Now().After(deadline) {
				return errors.New("the erasure does not wait for the payment")
			}
			time.Sleep(5 * time.Millisecond)
		}
		_, err := tx.Exec(h.ctx, `INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, customer_id, expires_at)
			VALUES ($1,$2,$3,$1,100,'INR','created','automatic',$4,now())`, ids.New(ids.Payment), h.sc.TenantID, h.sc.Environment, cus)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if <-done || h.erased(cus) {
		t.Fatal("the customer of a payment in progress was erased")
	}

	idle := h.customer(h.sc, long)
	h.exec(`UPDATE tenants SET settings='{}' WHERE id=$1`, h.sc.TenantID)
	if erased, err := h.r.erase(h.ctx, h.sc, idle); erased || err != nil || h.erased(idle) {
		t.Fatalf("setting off: erased=%v err=%v", erased, err)
	}
	h.exec(`UPDATE tenants SET settings='{"customer_retention_days":365}' WHERE id=$1`, h.sc.TenantID)
	if erased, err := h.r.erase(h.ctx, h.sc, idle); !erased || err != nil || !h.erased(idle) {
		t.Fatalf("setting on: erased=%v err=%v", erased, err)
	}
}

// Failed e-mail and password reset jobs hold sealed personal data: they go 30 days after they
// failed. Pending ones and other failed jobs stay.
func TestPurgeFailedMailJobs(t *testing.T) {
	h := newRet(t)
	day := func(n int) *time.Time { t := time.Now().AddDate(0, 0, -n); return &t }
	for _, j := range []struct {
		kind   string
		failed *time.Time
	}{
		{"notify.email", day(31)}, {"auth.password_reset", day(31)}, // purged
		{"notify.email", day(29)}, {"auth.password_reset", day(29)}, {"notify.email", nil}, {"auth.password_reset", nil}, {"payments.other", day(90)},
	} {
		h.exec(`INSERT INTO jobs (kind, payload, run_at, failed_at, created_at) VALUES ($1, '{}', now(), $2, now() - interval '90 days')`, j.kind, j.failed)
	}
	s := New(h.d, slog.New(slog.DiscardHandler))
	s.Config.BatchSize = 1
	rep, err := s.Purge(h.ctx)
	if err != nil || rep["failed_mail_jobs"] != 2 {
		t.Fatalf("purged %v %v", rep, err)
	}
	if n := h.count(`SELECT count(*) FROM jobs WHERE failed_at IS NULL OR failed_at > now() - interval '30 days' OR kind='payments.other'`); n != 5 {
		t.Fatalf("%d jobs left, want 5", n)
	}
}

// A payment by saved method that does not name the customer locks the method, so it keeps the
// customer as well.
func TestCustomerRetentionWaitsForSavedMethodPayment(t *testing.T) {
	h := newRet(t)
	cus := h.customer(h.sc, long)
	tok := h.token(cus, long)
	done := make(chan bool, 1)
	if err := h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		// The token is not decryptable here; the lock is taken before that.
		_, _ = h.cs.ResolveTokenForShare(h.ctx, tx, h.sc, tok)
		go func() {
			erased, err := h.r.erase(h.ctx, h.sc, cus)
			done <- erased || err != nil
		}()
		for deadline := time.Now().Add(10 * time.Second); h.count(`SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) == 0; {
			if time.Now().After(deadline) {
				return errors.New("the erasure does not wait for the payment")
			}
			time.Sleep(5 * time.Millisecond)
		}
		_, err := tx.Exec(h.ctx, `INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, token_id, expires_at)
			VALUES ($1,$2,$3,$1,100,'INR','created','automatic',$4,now())`, ids.New(ids.Payment), h.sc.TenantID, h.sc.Environment, tok)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if <-done || h.erased(cus) {
		t.Fatal("the customer of a payment in progress was erased")
	}
}

// details stores personal data with a payment and returns a reader of what is left of it.
func (h *ret) details(pay string) func() string {
	h.t.Helper()
	if err := h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		enc, err := h.v.EncryptField(h.ctx, tx, h.sc, "payments", pay, "details_enc",
			[]byte(`{"customer":{"email":"guest@example.com","phone":"+919876543210"},"vpa":"guest@upi","ip":"203.0.113.9"}`))
		if err != nil {
			return err
		}
		if err := db.KeepUpdatedAt(h.ctx, tx); err != nil {
			return err
		}
		_, err = tx.Exec(h.ctx, `UPDATE payments SET details_enc=$2 WHERE id=$1 AND tenant_id=$3`, pay, enc, h.sc.TenantID)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return func() string {
		h.t.Helper()
		var out []byte
		if err := h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
			var enc []byte
			if err := tx.QueryRow(h.ctx, `SELECT details_enc FROM payments WHERE id=$1 AND tenant_id=$2`, pay, h.sc.TenantID).Scan(&enc); err != nil {
				return err
			}
			var err error
			out, err = h.v.DecryptField(h.ctx, tx, h.sc, "payments", pay, "details_enc", enc)
			return err
		}); err != nil {
			h.t.Fatal(err)
		}
		return string(out)
	}
}

// Payments without a customer lose their personal data under the same conditions as a
// customer's payments, with their session's prefill and the contact of old payment links.
// A damaged payment does not keep the others, and the pass resumes between pages.
func TestCustomerRetentionErasesGuestPayments(t *testing.T) {
	h := newRet(t)
	h.r.PageSize, h.r.Budget = 3, time.Nanosecond
	session := h.session("", "complete", long)
	damaged, _ := h.payment(payment{})
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		if err := db.KeepUpdatedAt(h.ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(h.ctx, `UPDATE payments SET details_enc='\x00' WHERE id=$1`, damaged); err != nil {
			return err
		}
		_, err := tx.Exec(h.ctx, `UPDATE checkout_sessions SET customer_enc='\x01' WHERE id=$1`, session)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	gone, kept := map[string]func() string{}, map[string]func() string{}
	add := func(m map[string]func() string, p payment) string {
		id, _ := h.payment(p)
		m[id] = h.details(id)
		return id
	}
	add(gone, payment{session: session})
	for _, s := range []string{"failed", "cancelled", "expired", "succeeded"} {
		add(gone, payment{status: s})
	}
	add(kept, payment{status: "processing"})
	add(kept, payment{status: "authorized"})
	add(kept, payment{updated: edge})
	add(kept, payment{refundPending: 5})
	add(kept, payment{attempt: "succeeded", duplicate: true})
	add(kept, payment{customer: h.customer(h.sc, fresh)}) // follows its customer
	disputed := add(kept, payment{attempt: "succeeded"})
	h.exec(`INSERT INTO disputes (id, tenant_id, environment, payment_id, attempt_id, connection_id, provider_dispute_id, amount, currency, reason, status, created_at, updated_at)
		SELECT 'dp_guest', tenant_id, environment, payment_id, id, connection_id, 'dp_guest', 100, 'INR', 'fraud', 'needs_response', $2, $2
		FROM payment_attempts WHERE payment_id=$1`, disputed, long)
	for id, at := range map[string]time.Time{"plink_old": long, "plink_new": fresh} {
		h.exec(`INSERT INTO payment_links (id, tenant_id, environment, token, status, amount, currency, customer_notify_enc, created_at)
			VALUES ($1,$2,$3,$1,'active',100,'INR','\x01',$4)`, id, h.sc.TenantID, h.sc.Environment, at)
	}
	h.exec(`INSERT INTO payment_pages (id, tenant_id, environment, slug, title, currency) VALUES ('ppg_guest',$1,$2,'guest-page','Page','INR')`,
		h.sc.TenantID, h.sc.Environment)
	for id, cs := range map[string]string{"ppo_old": session, "ppo_new": h.session("", "open", fresh)} {
		h.exec(`INSERT INTO payment_page_orders (id, tenant_id, environment, page_id, session_id, amount, currency, details_enc)
			VALUES ($1,$2,$3,'ppg_guest',$4,100,'INR','\x01')`, id, h.sc.TenantID, h.sc.Environment, cs)
	}

	h.pass()
	for id, read := range gone {
		if d := read(); strings.Contains(d, "example.com") || strings.Contains(d, "98765") || strings.Contains(d, "guest@upi") || strings.Contains(d, "203.0.113.9") {
			t.Errorf("payment %s keeps personal data: %s", id, d)
		}
	}
	for id, read := range kept {
		if d := read(); !strings.Contains(d, "guest@example.com") {
			t.Errorf("payment %s must keep its details: %s", id, d)
		}
	}
	if n := h.count(`SELECT count(*) FROM payments WHERE guest_erased_at IS NOT NULL`); n != len(gone) {
		t.Errorf("%d payments marked, want %d", n, len(gone))
	}
	if h.count(`SELECT count(*) FROM checkout_sessions WHERE customer_enc IS NOT NULL`) != 0 {
		t.Error("the session keeps its prefill")
	}
	if h.count(`SELECT count(*) FROM payment_page_orders WHERE details_enc IS NOT NULL AND id='ppo_new'`) != 1 ||
		h.count(`SELECT count(*) FROM payment_page_orders WHERE details_enc IS NOT NULL`) != 1 {
		t.Error("only the old payment page order must lose its details")
	}
	if h.count(`SELECT count(*) FROM payment_links WHERE customer_notify_enc IS NOT NULL AND id='plink_new'`) != 1 ||
		h.count(`SELECT count(*) FROM payment_links WHERE customer_notify_enc IS NOT NULL`) != 1 {
		t.Error("only the old payment link must lose its contact")
	}
	audited := func() int {
		return h.count(`SELECT coalesce(sum((details->>'payments')::int),0) FROM audit_events WHERE action='payments.personal_data_erased' AND tenant_id=$1`, h.sc.TenantID)
	}
	if n := audited(); n != len(gone) {
		t.Errorf("%d payments audited, want %d", n, len(gone))
	}
	if l := h.logs.String(); !strings.Contains(l, fmt.Sprintf("guest_payments=%d failed=1", len(gone))) || !strings.Contains(l, damaged) {
		t.Errorf("log: %s", l)
	}
	h.pass()
	if n := audited(); n != len(gone) {
		t.Errorf("second pass erased again: %d", n)
	}
}
