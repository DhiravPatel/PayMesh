package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/tenant"
)

// Crash-recovery tests for the operation journal (03 §3.9, roadmap phase 4 exit criterion).
//
// A process crash is simulated at each journal step:
//   - a crash before a transaction commits is a rolled-back transaction: a trigger makes the
//     commit fail exactly where the process would have died;
//   - a crash around the provider call is a panic raised by a wrapping provider before or
//     after the real (sandbox) call, so no PayMesh code after the call runs.
//
// The "restart" then runs the recovery cron (RecoverOperations), the pollers and the jobs they
// enqueue, and the tests assert the outcome and exactly-once effects: one provider object, one
// provider call per operation (never a blind resend, REQ-OP-002) and each event emitted once.

// errCrash is the simulated process death.
var errCrash = errors.New("simulated process crash")

type crashPoint int

const (
	noCrash crashPoint = iota
	crashBeforeCall
	crashAfterCall
)

// faultProvider wraps the sandbox adapter: it counts calls and can crash the process around
// the next call of an operation.
type faultProvider struct {
	*all.Sandbox
	mu    sync.Mutex
	plan  map[string]crashPoint
	calls map[string]int
}

func (f *faultProvider) crashNext(op string, at crashPoint) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plan[op] = at
}

func (f *faultProvider) hit(op string) crashPoint {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[op]++
	at := f.plan[op]
	delete(f.plan, op)
	return at
}

func (f *faultProvider) count(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[op]
}

func around[T any](f *faultProvider, op string, call func() (T, error)) (T, error) {
	at := f.hit(op)
	if at == crashBeforeCall {
		panic(errCrash)
	}
	v, err := call()
	if at == crashAfterCall {
		panic(errCrash)
	}
	return v, err
}

func (f *faultProvider) CreatePayment(ctx context.Context, c sdk.Connection, r sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	return around(f, "create_payment", func() (sdk.PaymentObservation, error) { return f.Sandbox.CreatePayment(ctx, c, r) })
}

func (f *faultProvider) GetPayment(ctx context.Context, c sdk.Connection, r sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return around(f, "get_payment", func() (sdk.PaymentObservation, error) { return f.Sandbox.GetPayment(ctx, c, r) })
}

func (f *faultProvider) Capture(ctx context.Context, c sdk.Connection, r sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	return around(f, "capture", func() (sdk.PaymentObservation, error) { return f.Sandbox.Capture(ctx, c, r) })
}

func (f *faultProvider) CreateRefund(ctx context.Context, c sdk.Connection, r sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	return around(f, "create_refund", func() (sdk.RefundObservation, error) { return f.Sandbox.CreateRefund(ctx, c, r) })
}

func (f *faultProvider) GetRefund(ctx context.Context, c sdk.Connection, r sdk.RefundRef) (sdk.RefundObservation, error) {
	return around(f, "get_refund", func() (sdk.RefundObservation, error) { return f.Sandbox.GetRefund(ctx, c, r) })
}

// useFaultProvider rebuilds the harness registry and engine around a faultProvider. Call it
// before adding connections.
func (h *harness) useFaultProvider() *faultProvider {
	h.t.Helper()
	fp := &faultProvider{Sandbox: h.sbx, plan: map[string]crashPoint{}, calls: map[string]int{}}
	h.useProvider(fp)
	return fp
}

// useProvider rebuilds the harness registry and engine around a wrapper of the sandbox adapter.
func (h *harness) useProvider(fp sdk.Provider) {
	h.t.Helper()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	var err error
	h.reg, err = registry.New(h.d, h.v, append(all.Providers(), fp), "http://localhost:8080", true, log)
	if err != nil {
		h.t.Fatal(err)
	}
	facts := &risk.PGFacts{DB: h.d, Pepper: []byte("test-pepper-0123456789abcdef")}
	h.e = New(h.d, h.v, h.reg, health.New(health.Config{}, nil), &risk.Engine{Facts: facts}, facts,
		&tenant.Cache{DB: h.d, TTL: time.Second}, "http://localhost:8080", []byte("page-token-key-0123456789abcdef"), log)
	h.e.CreateDeadline, h.e.InquiryDeadline = 5*time.Second, 3*time.Second
}

// crashed runs fn and reports whether it died of the simulated crash.
func crashed(fn func()) (died bool) {
	defer func() {
		if p := recover(); p != nil {
			if p != errCrash { //nolint:errorlint // the panic value is the sentinel itself
				panic(p)
			}
			died = true
		}
	}()
	fn()
	return false
}

// failCommitWhen installs a trigger that makes any transaction writing a matching row fail,
// as if the process died before the commit. It returns the "restart" that removes it.
func (h *harness) failCommitWhen(table, when string) (restart func()) {
	h.t.Helper()
	fn := "crash_" + table
	h.sql(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF %s THEN RAISE EXCEPTION 'simulated crash before commit'; END IF; RETURN NEW; END $$`, fn, when))
	h.sql(fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT OR UPDATE ON %s FOR EACH ROW EXECUTE FUNCTION %s()`, fn, table, fn))
	return func() {
		h.sql(fmt.Sprintf(`DROP TRIGGER %s ON %s`, fn, table))
		h.sql(fmt.Sprintf(`DROP FUNCTION %s()`, fn))
	}
}

func (h *harness) sql(q string, args ...any) {
	h.t.Helper()
	if err := h.d.System(h.ctx, func(tx db.Tx) error { _, err := tx.Exec(h.ctx, q, args...); return err }); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
}

func (h *harness) num(q string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.d.System(h.ctx, func(tx db.Tx) error { return tx.QueryRow(h.ctx, q, args...).Scan(&n) }); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
	return n
}

// later moves the engine clock (not the provider's) forward.
func (h *harness) later(d time.Duration) {
	h.e.Now = func() time.Time { return time.Now().Add(d) }
}

// restart plays the worker after a crash: the recovery cron, the pollers, and every job they
// enqueue, until nothing is due at the engine's time.
func (h *harness) restart() {
	h.t.Helper()
	if err := h.e.RecoverOperations(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	for round := 0; round < 10; round++ {
		ran := h.drainJobs()
		if err := h.e.PollAttempts(h.ctx); err != nil {
			h.t.Fatal(err)
		}
		if err := h.e.PollRefunds(h.ctx); err != nil {
			h.t.Fatal(err)
		}
		if ran == 0 && h.drainJobs() == 0 {
			return
		}
	}
	h.t.Fatal("jobs keep coming after recovery")
}

// drainJobs runs the due engine jobs once each (the handlers of Engine.Register) and returns
// how many ran.
func (h *harness) drainJobs() int {
	h.t.Helper()
	type job struct {
		id      int64
		kind    string
		s       db.Scope
		payload map[string]string
	}
	var due []job
	err := h.d.System(h.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `DELETE FROM jobs WHERE run_at <= $1 AND failed_at IS NULL AND kind = ANY($2)
			RETURNING id, kind, tenant_id, environment, payload`, h.e.now(),
			[]string{JobAttemptDispatch, JobAttemptInquire, JobRefundSend, JobModificationSend, customers.JobMethodRemove})
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var j job
			var raw []byte
			if err := rows.Scan(&j.id, &j.kind, &j.s.TenantID, &j.s.Environment, &raw); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &j.payload); err != nil {
				return err
			}
			due = append(due, j)
		}
		return rows.Err()
	})
	if err != nil {
		h.t.Fatal(err)
	}
	for _, j := range due {
		var err error
		switch j.kind {
		case JobAttemptDispatch:
			err = h.e.SendAttempt(h.ctx, j.s, j.payload["attempt_id"])
		case JobAttemptInquire:
			err = h.e.Inquire(h.ctx, j.s, j.payload["attempt_id"], "")
		case JobRefundSend:
			err = h.e.sendRefund(h.ctx, j.s, j.payload["refund_id"])
		case JobModificationSend:
			err = h.e.RetryModification(h.ctx, j.s, j.payload["operation_id"])
		case customers.JobMethodRemove:
			err = h.e.removeMethod(h.ctx, j.s, j.payload["payment_method_id"], false)
		}
		if err != nil && !errors.Is(err, errNoInfo) && !errors.Is(err, ErrNotFound) {
			h.t.Fatalf("job %s: %v", j.kind, err)
		}
	}
	return len(due)
}

func (h *harness) opStatuses(target string) []string {
	h.t.Helper()
	var out []string
	err := h.d.System(h.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT status FROM operations WHERE target_id = $1 ORDER BY created_at, id`, target)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

// providerPayments counts the sandbox payment objects created for a payment.
func (h *harness) providerPayments(paymentID string) int {
	h.t.Helper()
	return h.num(`SELECT count(*) FROM sandbox_objects o JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
		WHERE a.payment_id = $1 AND o.kind = 'payment'`, paymentID)
}

func (h *harness) providerRefunds(refundID string) int {
	h.t.Helper()
	return h.num(`SELECT count(*) FROM sandbox_objects o JOIN refunds r ON o.reference LIKE r.provider_reference || '%'
		AND o.connection_id = r.connection_id WHERE r.id = $1 AND o.kind = 'refund'`, refundID)
}

func (h *harness) onlyAttempt(paymentID string) AttemptObject {
	h.t.Helper()
	atts := h.attempts(paymentID)
	if len(atts) != 1 {
		h.t.Fatalf("attempts %d, want 1", len(atts))
	}
	return atts[0]
}

func (h *harness) paymentID(orderID string) string {
	h.t.Helper()
	var id string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT id FROM payments WHERE order_id = $1`, orderID).Scan(&id)
	}); err != nil {
		h.t.Fatalf("payment for order %s: %v", orderID, err)
	}
	return id
}

func (h *harness) createParams(amount int64, m *sdk.PaymentMethod, mut ...func(*CreateParams)) CreateParams {
	p := CreateParams{Amount: amount, Currency: "INR", OrderID: fmt.Sprintf("ord_crash_%d_%d", amount, time.Now().UnixNano()),
		Method: m, Confirm: true, ReturnURL: "https://merchant.example/return", ExpiresIn: 3 * 3600}
	for _, f := range mut {
		f(&p)
	}
	return p
}

func instant(p *CreateParams) { p.Scenario = "instant_success" }

// 03 §3.9 crash windows for payment_create.
func TestCrashRecoveryPaymentCreate(t *testing.T) {
	// Crash point "before operation insert commits": no attempt, no operation, no provider
	// call. Spec: the merchant's retry with the same Idempotency-Key is reprocessed.
	t.Run("before operation insert commits", func(t *testing.T) {
		h := newHarness(t)
		fp := h.useFaultProvider()
		h.addConn(0, nil)
		restart := h.failCommitWhen("operations", "NEW.kind = 'payment_create'")
		p := h.createParams(25000, card(), instant)
		if _, err := h.e.Create(h.ctx, h.s, p); err == nil {
			t.Fatal("create survived the crash")
		}
		if n := h.num(`SELECT count(*) FROM payment_attempts`) + h.num(`SELECT count(*) FROM operations`) +
			h.num(`SELECT count(*) FROM routing_decisions`); n != 0 {
			t.Fatalf("%d attempt/operation/decision rows survived a crash before commit", n)
		}
		if fp.count("create_payment") != 0 {
			t.Fatal("REQ-OP-001: the provider was called before the operation committed")
		}
		restart()
		h.later(10 * time.Minute)
		h.restart()
		if fp.count("create_payment") != 0 {
			t.Fatal("recovery sent a payment that has no operation")
		}
		// The payment row and payment.created committed in Create's first transaction, which
		// also attached it to the Idempotency-Key. Recovery alone leaves it created: nothing
		// was sent and the merchant was told the request failed.
		id := h.paymentID(p.OrderID)
		wantStatus(t, h.get(id), "created")
		// The merchant's retry with the same key is reprocessed (the API's idempotent resume
		// calls ResumeCreate for a confirm=true create): the payment is routed and sent once.
		o, err := h.e.ResumeCreate(h.ctx, h.s, id)
		if err != nil {
			t.Fatalf("resume: %v", err)
		}
		if o.Status != "succeeded" {
			t.Fatalf("resumed payment status %s", o.Status)
		}
		// A second retry (or a concurrent one) finds an attempt and changes nothing.
		if _, err := h.e.ResumeCreate(h.ctx, h.s, id); err != nil {
			t.Fatalf("second resume: %v", err)
		}
		h.later(30 * time.Minute)
		h.restart()
		if fp.count("create_payment") != 1 || h.providerPayments(id) != 1 || count(h.events(id), "payment.succeeded") != 1 {
			t.Fatalf("calls %d, provider payments %d, events %v", fp.count("create_payment"), h.providerPayments(id), h.events(id))
		}
	})

	// A resumed create never confirms a payment the merchant did not ask to confirm in the
	// same request window: an expired payment stays as it is.
	t.Run("resume after expiry does not confirm", func(t *testing.T) {
		h := newHarness(t)
		fp := h.useFaultProvider()
		h.addConn(0, nil)
		p := h.createParams(25000, card(), instant, func(p *CreateParams) { p.Confirm, p.ExpiresIn = false, 600 })
		o, err := h.e.Create(h.ctx, h.s, p)
		if err != nil {
			t.Fatal(err)
		}
		h.later(11 * time.Minute)
		if o, err = h.e.ResumeCreate(h.ctx, h.s, o.ID); err != nil {
			t.Fatal(err)
		}
		if fp.count("create_payment") != 0 || o.Status == "succeeded" {
			t.Fatalf("an expired payment was confirmed on resume: status %s, calls %d", o.Status, fp.count("create_payment"))
		}
	})

	// Crash point "after insert, before send": op pending, attempt initialized. The request was
	// provably never written (sent_at commits before the write), so recovery dispatches it with
	// the original operation and key.
	t.Run("after insert before send", func(t *testing.T) {
		h := newHarness(t)
		fp := h.useFaultProvider()
		h.addConn(0, nil)
		restart := h.failCommitWhen("operations", "NEW.status = 'sent'")
		p := h.createParams(25000, card(), instant)
		if _, err := h.e.Create(h.ctx, h.s, p); err == nil {
			t.Fatal("create survived the crash")
		}
		id := h.paymentID(p.OrderID)
		a := h.onlyAttempt(id)
		if a.Status != string(sdk.AttemptInitialized) || a.RequestSentAt != nil {
			t.Fatalf("attempt after the crash: %s sent %v", a.Status, a.RequestSentAt)
		}
		if ops := h.opStatuses(a.ID); len(ops) != 1 || ops[0] != opPending {
			t.Fatalf("operations %v", ops)
		}
		if fp.count("create_payment") != 0 {
			t.Fatal("REQ-OP-001: the provider was called although sent_at never committed")
		}
		restart()
		h.restart() // too early: a fresh pending operation may still be in flight
		if fp.count("create_payment") != 0 {
			t.Fatal("recovery dispatched an operation younger than the recovery threshold")
		}
		h.later(2 * time.Minute)
		h.restart()
		wantStatus(t, h.get(id), "succeeded")
		if ops := h.opStatuses(a.ID); len(ops) != 1 || ops[0] != opSucceeded {
			t.Fatalf("operations after recovery %v", ops)
		}
		h.later(30 * time.Minute)
		h.restart() // recovery is idempotent
		if fp.count("create_payment") != 1 || h.providerPayments(id) != 1 || count(h.events(id), "payment.succeeded") != 1 {
			t.Fatalf("calls %d, provider payments %d, events %v", fp.count("create_payment"), h.providerPayments(id), h.events(id))
		}
	})

	// Crash between committing sent_at and writing the request: op sent, attempt request_sent,
	// nothing at the provider. Recovery never resends a create (REQ-OP-002): the attempt
	// becomes unknown and the inquiry's trusted not-found fails it.
	t.Run("after sent_at commits, before the write", func(t *testing.T) {
		h := newHarness(t)
		fp := h.useFaultProvider()
		h.addConn(0, nil)
		h.deliverOff.Store(true)
		fp.crashNext("create_payment", crashBeforeCall)
		p := h.createParams(25000, card(), instant)
		if !crashed(func() { _, _ = h.e.Create(h.ctx, h.s, p) }) {
			t.Fatal("no crash")
		}
		id := h.paymentID(p.OrderID)
		a := h.onlyAttempt(id)
		if a.Status != string(sdk.AttemptRequestSent) || h.providerPayments(id) != 0 {
			t.Fatalf("attempt %s, provider payments %d", a.Status, h.providerPayments(id))
		}
		if ops := h.opStatuses(a.ID); len(ops) != 1 || ops[0] != opSent {
			t.Fatalf("operations %v", ops)
		}
		h.later(6 * time.Minute) // past the 5-minute "response lost" threshold and the visibility delay
		h.restart()
		h.later(7 * time.Minute) // the confirming second not-found, ≥ 30 s after the first
		h.restart()
		o := h.get(id)
		wantStatus(t, o, "failed")
		a = h.onlyAttempt(id)
		if a.Status != string(sdk.AttemptFailed) || a.FailureCode != string(sdk.FailNotFoundAtProvider) {
			t.Fatalf("attempt %s %s", a.Status, a.FailureCode)
		}
		if ops := h.opStatuses(a.ID); len(ops) != 1 || ops[0] != opUnknown {
			t.Fatalf("operations %v", ops)
		}
		if fp.count("create_payment") != 1 || fp.count("get_payment") < 2 || h.providerPayments(id) != 0 {
			t.Fatalf("REQ-OP-002: create calls %d (want 1, never resent), inquiries %d, provider payments %d",
				fp.count("create_payment"), fp.count("get_payment"), h.providerPayments(id))
		}
		if evs := h.events(id); count(evs, "payment.failed") != 1 || count(evs, "payment.succeeded") != 0 {
			t.Fatalf("events %v", evs)
		}
	})

	// Crash point "after send, before response persisted": the provider captured, PayMesh
	// lost the answer. Recovery marks it unknown and the inquiry finds the success.
	t.Run("after send before response persisted", func(t *testing.T) {
		h := newHarness(t)
		fp := h.useFaultProvider()
		h.addConn(0, nil)
		h.addConn(1, nil) // a failover target that must never be used
		h.deliverOff.Store(true)
		fp.crashNext("create_payment", crashAfterCall)
		p := h.createParams(25000, card(), instant)
		if !crashed(func() { _, _ = h.e.Create(h.ctx, h.s, p) }) {
			t.Fatal("no crash")
		}
		id := h.paymentID(p.OrderID)
		if a := h.onlyAttempt(id); a.Status != string(sdk.AttemptRequestSent) || h.providerPayments(id) != 1 {
			t.Fatalf("attempt %s, provider payments %d", a.Status, h.providerPayments(id))
		}
		h.later(6 * time.Minute)
		h.restart()
		o := h.get(id)
		wantStatus(t, o, "succeeded")
		if o.AmountCaptured != p.Amount || o.LateSuccess {
			t.Fatalf("captured %d late_success %v", o.AmountCaptured, o.LateSuccess)
		}
		a := h.onlyAttempt(id) // never failed over
		if a.Status != string(sdk.AttemptSucceeded) {
			t.Fatalf("attempt %s", a.Status)
		}
		h.later(time.Hour)
		h.restart()
		if fp.count("create_payment") != 1 || h.providerPayments(id) != 1 || count(h.events(id), "payment.succeeded") != 1 {
			t.Fatalf("calls %d, provider payments %d, events %v", fp.count("create_payment"), h.providerPayments(id), h.events(id))
		}
	})

	// Crash point "after response persisted": nothing to do.
	t.Run("after response persisted", func(t *testing.T) {
		h := newHarness(t)
		fp := h.useFaultProvider()
		h.addConn(0, nil)
		o := h.create(25000, card(), instant)
		wantStatus(t, o, "succeeded")
		a := h.onlyAttempt(o.ID)
		evs := h.events(o.ID)
		h.later(time.Hour)
		h.restart()
		if got := h.onlyAttempt(o.ID); got.Status != a.Status || fp.count("create_payment") != 1 || fp.count("get_payment") != 0 {
			t.Fatalf("recovery touched a finished payment: %s, calls %v", got.Status, fp.calls)
		}
		if got := h.events(o.ID); len(got) != len(evs) {
			t.Fatalf("events %v → %v", evs, got)
		}
		if ops := h.opStatuses(a.ID); len(ops) != 1 || ops[0] != opSucceeded {
			t.Fatalf("operations %v", ops)
		}
	})
}

// 03 §3.9 crash windows for refund_create: the reservation is never lost and never doubled,
// and the provider refund exists at most once.
func TestCrashRecoveryRefundCreate(t *testing.T) {
	setup := func(t *testing.T) (*harness, *faultProvider, *Object) {
		h := newHarness(t)
		fp := h.useFaultProvider()
		h.addConn(0, nil)
		h.deliverOff.Store(true)
		return h, fp, h.succeededCard(50000)
	}
	refundOf := func(h *harness, paymentID string) *Refund {
		h.t.Helper()
		var r *Refund
		if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
			rs, err := loadRefunds(h.ctx, tx, h.s, paymentID)
			if err == nil && len(rs) != 1 {
				err = fmt.Errorf("%d refunds", len(rs))
			}
			if err == nil {
				r = rs[0]
			}
			return err
		}); err != nil {
			h.t.Fatal(err)
		}
		return r
	}
	reserved := func(h *harness, id string, pending, refunded int64) {
		h.t.Helper()
		h.assertRefundBookkeeping()
		if p := h.get(id); p.AmountRefundPending != pending || p.AmountRefunded != refunded {
			h.t.Fatalf("pending %d refunded %d, want %d %d", p.AmountRefundPending, p.AmountRefunded, pending, refunded)
		}
	}
	amt := int64(7000)

	t.Run("after insert before send", func(t *testing.T) {
		h, fp, o := setup(t)
		restart := h.failCommitWhen("operations", "NEW.kind = 'refund_create' AND NEW.status = 'sent'")
		if _, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &amt}); err == nil {
			t.Fatal("refund survived the crash")
		}
		r := refundOf(h, o.ID)
		if r.Status != sdk.RefundPending || fp.count("create_refund") != 0 {
			t.Fatalf("refund %s, provider calls %d", r.Status, fp.count("create_refund"))
		}
		reserved(h, o.ID, amt, 0)
		restart()
		h.later(2 * time.Minute)
		h.restart()
		h.advance(15 * time.Second)
		if _, err := h.e.SyncRefund(h.ctx, h.s, r.ID); err != nil {
			t.Fatal(err)
		}
		if r = refundOf(h, o.ID); r.Status != sdk.RefundSucceeded {
			t.Fatalf("refund %s", r.Status)
		}
		reserved(h, o.ID, 0, amt)
		h.later(time.Hour)
		h.restart()
		if fp.count("create_refund") != 1 || h.providerRefunds(r.ID) != 1 {
			t.Fatalf("create_refund calls %d, provider refunds %d", fp.count("create_refund"), h.providerRefunds(r.ID))
		}
		if evs := h.events(r.ID); count(evs, "refund.created") != 1 || count(evs, "refund.succeeded") != 1 {
			t.Fatalf("events %v", evs)
		}
	})

	t.Run("after sent_at commits, before the write", func(t *testing.T) {
		h, fp, o := setup(t)
		fp.crashNext("create_refund", crashBeforeCall)
		if !crashed(func() { _, _ = h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &amt}) }) {
			t.Fatal("no crash")
		}
		r := refundOf(h, o.ID)
		if ops := h.opStatuses(r.ID); r.Status != sdk.RefundPending || len(ops) != 1 || ops[0] != opSent {
			t.Fatalf("refund %s operations %v", r.Status, ops)
		}
		h.later(6 * time.Minute)
		h.restart()
		if r = refundOf(h, o.ID); r.Status != sdk.RefundUnknown && r.Status != sdk.RefundFailed {
			t.Fatalf("refund after recovery %s", r.Status)
		}
		h.later(8 * time.Minute)
		h.restart()
		if r = refundOf(h, o.ID); r.Status != sdk.RefundFailed || r.FailureCode != string(sdk.FailNotFoundAtProvider) {
			t.Fatalf("refund %s %s, want failed not_found_at_provider", r.Status, r.FailureCode)
		}
		reserved(h, o.ID, 0, 0) // released only once the provider confirmed it has nothing
		if fp.count("create_refund") != 1 || fp.count("get_refund") < 2 || h.providerRefunds(r.ID) != 0 {
			t.Fatalf("REQ-OP-002: create_refund %d (want 1), get_refund %d, provider refunds %d",
				fp.count("create_refund"), fp.count("get_refund"), h.providerRefunds(r.ID))
		}
		if evs := h.events(r.ID); count(evs, "refund.failed") != 1 {
			t.Fatalf("events %v", evs)
		}
	})

	t.Run("after send before response persisted", func(t *testing.T) {
		h, fp, o := setup(t)
		fp.crashNext("create_refund", crashAfterCall)
		if !crashed(func() { _, _ = h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &amt}) }) {
			t.Fatal("no crash")
		}
		r := refundOf(h, o.ID)
		if r.Status != sdk.RefundPending || h.providerRefunds(r.ID) != 1 {
			t.Fatalf("refund %s, provider refunds %d", r.Status, h.providerRefunds(r.ID))
		}
		reserved(h, o.ID, amt, 0)
		h.advance(15 * time.Second) // the provider settles the refund
		h.later(6 * time.Minute)
		h.restart()
		if r = refundOf(h, o.ID); r.Status != sdk.RefundSucceeded {
			t.Fatalf("refund after recovery %s", r.Status)
		}
		reserved(h, o.ID, 0, amt)
		h.later(time.Hour)
		h.restart()
		if fp.count("create_refund") != 1 || h.providerRefunds(r.ID) != 1 {
			t.Fatalf("create_refund %d, provider refunds %d", fp.count("create_refund"), h.providerRefunds(r.ID))
		}
		if evs := h.events(r.ID); count(evs, "refund.succeeded") != 1 || count(evs, "refund.created") != 1 {
			t.Fatalf("events %v", evs)
		}
	})
}

// 03 §3.9 for a modification (capture): the response is lost; recovery resolves it by inquiry
// and closes the operation without capturing twice.
func TestCrashRecoveryCaptureLostResponse(t *testing.T) {
	h := newHarness(t)
	fp := h.useFaultProvider()
	h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.create(10018, card(), func(p *CreateParams) { p.CaptureMethod = sdk.CaptureManual; p.ExpiresIn = 3 * 3600 })
	wantStatus(t, o, "authorized")
	fp.crashNext("capture", crashAfterCall)
	if !crashed(func() { _, _ = h.e.Capture(h.ctx, h.s, o.ID, nil, true) }) {
		t.Fatal("no crash")
	}
	a := h.onlyAttempt(o.ID)
	h.later(6 * time.Minute)
	h.restart()
	got := h.get(o.ID)
	wantStatus(t, got, "succeeded")
	if got.AmountCaptured != 10018 {
		t.Fatalf("captured %d", got.AmountCaptured)
	}
	h.later(time.Hour)
	h.restart()
	if fp.count("capture") != 1 || count(h.events(o.ID), "payment.succeeded") != 1 {
		t.Fatalf("capture calls %d, events %v", fp.count("capture"), h.events(o.ID))
	}
	if n := h.num(`SELECT count(*) FROM operations WHERE target_id = $1 AND kind = 'capture' AND status <> 'succeeded'`, a.ID); n != 0 {
		t.Fatalf("%d capture operations left open", n)
	}
}

// INV-06: a state change and its outbox event commit together, so the crash point "result
// recorded but outbox not emitted" cannot exist: a crash while writing the event loses the
// state change too, and the redelivered observation applies it with exactly one event.
func TestCrashBetweenStateChangeAndOutbox(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.create(20000, upi("intent", ""), func(p *CreateParams) { p.ExpiresIn = 3 * 3600 })
	wantStatus(t, o, "requires_customer_action")
	if _, err := h.sbx.SimAct(h.ctx, h.sbxObject(o.ID), "approve"); err != nil {
		t.Fatal(err)
	}
	restart := h.failCommitWhen("outbox_events", "NEW.type = 'payment.succeeded'")
	a := h.onlyAttempt(o.ID)
	if err := h.e.Inquire(h.ctx, h.s, a.ID, ""); err == nil {
		t.Fatal("inquiry survived the crash")
	}
	if got := h.get(o.ID); got.Status != "requires_customer_action" || got.AmountCaptured != 0 {
		t.Fatalf("state change committed without its event: %s captured %d", got.Status, got.AmountCaptured)
	}
	if got := h.onlyAttempt(o.ID); got.Status != a.Status {
		t.Fatalf("attempt changed without its event: %s", got.Status)
	}
	restart()
	h.later(time.Minute)
	h.restart() // the scheduled status check runs again
	wantStatus(t, h.get(o.ID), "succeeded")
	h.inquireAll(o.ID) // a repeated observation adds nothing
	if evs := h.events(o.ID); count(evs, "payment.succeeded") != 1 {
		t.Fatalf("events %v", evs)
	}
}
