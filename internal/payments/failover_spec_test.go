package payments

// Engine-level failover tests (12 §12.5.3 TST-FOV-001..013) against two or three sandbox
// connections. The sandbox magic values (12 §12.2.2) act on the amount, so they would hit
// every connection alike; fovProvider forces a per-connection scenario and injects
// per-connection transport faults so "A misbehaves, B is healthy" can be expressed. It also
// counts provider calls per connection and operation.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/policies"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/tenant"
)

// Transport faults fovProvider can inject on a create / execute call (05 §5.3.2 reach rules).
const (
	fovConnectRefused = "connect_refused"       // reach no: nothing was written
	fovTimeoutBefore  = "timeout_before_accept" // reach maybe, the provider never saw it
	fovAcceptDrop     = "accept_then_drop"      // provider processed it, response lost (reach maybe)
	fov503            = "http_503_not_processed"
	fovInquiryError   = "inquiry_error" // status inquiry transport error (no information)
	fovCredentials    = "credentials_refused"
)

type fovProvider struct {
	*all.Sandbox

	mu       sync.Mutex
	calls    map[string]int      // connID.op → calls
	keys     map[string][]string // connID → idempotency keys seen on create
	scenario map[string]string   // connID → forced sandbox scenario for creates
	queue    map[string][]string // connID.op → one-shot faults
	always   map[string]string   // connID.op → persistent fault
	onCreate func()              // runs before every create call
}

func newFOVProvider(s *all.Sandbox) *fovProvider {
	return &fovProvider{Sandbox: s, calls: map[string]int{}, keys: map[string][]string{}, scenario: map[string]string{},
		queue: map[string][]string{}, always: map[string]string{}}
}

func (f *fovProvider) force(conn, scenario string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scenario[conn] = scenario
}

func (f *fovProvider) fault(conn, op, fault string, persistent bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := conn + "." + op
	if persistent {
		if fault == "" {
			delete(f.always, k)
		} else {
			f.always[k] = fault
		}
		return
	}
	f.queue[k] = append(f.queue[k], fault)
}

func (f *fovProvider) n(conn, op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[conn+"."+op]
}

func (f *fovProvider) take(conn, op string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := conn + "." + op
	f.calls[k]++
	if q := f.queue[k]; len(q) > 0 {
		f.queue[k] = q[1:]
		return q[0]
	}
	return f.always[k]
}

func fovFaultBefore(fault string) error {
	switch fault {
	case fovConnectRefused:
		return &sdk.AdapterError{Class: sdk.ErrConnect, ReachedProvider: sdk.ReachNo, Err: errors.New("test: connection refused")}
	case fovTimeoutBefore:
		return &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("test: timeout, provider never saw it")}
	case fov503:
		return &sdk.AdapterError{Class: sdk.ErrProviderUnavailable, ReachedProvider: sdk.ReachYes, NotProcessed: true, ProviderHTTPStatus: 503,
			Err: errors.New("test: 503 not processed")}
	case fovCredentials:
		return &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachYes, NotProcessed: true, ProviderHTTPStatus: 401,
			Err: errors.New("test: 401")}
	case fovInquiryError:
		return &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("test: inquiry timed out")}
	}
	return nil
}

func (f *fovProvider) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	fault := f.take(conn.ID, "create")
	if f.onCreate != nil {
		f.onCreate()
	}
	f.mu.Lock()
	f.keys[conn.ID] = append(f.keys[conn.ID], req.IdempotencyKey)
	if sc := f.scenario[conn.ID]; sc != "" {
		req.Scenario = sc
	}
	f.mu.Unlock()
	if err := fovFaultBefore(fault); err != nil {
		return sdk.PaymentObservation{}, err
	}
	obs, err := f.Sandbox.CreatePayment(ctx, conn, req)
	if err == nil && fault == fovAcceptDrop {
		return sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe,
			Err: errors.New("test: response lost after the provider accepted")}
	}
	return obs, err
}

func (f *fovProvider) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	if err := fovFaultBefore(f.take(conn.ID, "status")); err != nil {
		return sdk.PaymentObservation{}, err
	}
	return f.Sandbox.GetPayment(ctx, conn, ref)
}

func (f *fovProvider) ExecuteMandate(ctx context.Context, conn sdk.Connection, req sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	if err := fovFaultBefore(f.take(conn.ID, "execute")); err != nil {
		return sdk.PaymentObservation{}, err
	}
	return f.Sandbox.ExecuteMandate(ctx, conn, req)
}

func (f *fovProvider) CreateRefund(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	f.take(conn.ID, "refund")
	return f.Sandbox.CreateRefund(ctx, conn, req)
}

// newFOVHarness is newHarness with the sandbox wrapped by fovProvider.
func newFOVHarness(t *testing.T) (*harness, *fovProvider) {
	t.Helper()
	h := newHarness(t)
	fp := newFOVProvider(h.sbx)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		log = slog.New(slog.NewTextHandler(&fovLogWriter{t}, &slog.HandlerOptions{Level: slog.LevelWarn}))
	}
	reg, err := registry.New(h.d, h.v, append(all.Providers(), sdk.Provider(fp)), "http://localhost:8080", true, log)
	if err != nil {
		t.Fatal(err)
	}
	h.reg = reg
	facts := &risk.PGFacts{DB: h.d, Pepper: []byte("test-pepper-0123456789abcdef")}
	h.e = New(h.d, h.v, reg, health.New(health.Config{}, nil), &risk.Engine{Facts: facts}, facts,
		&tenant.Cache{DB: h.d, TTL: time.Second}, "http://localhost:8080", []byte("page-token-key-0123456789abcdef"), log)
	h.e.CreateDeadline, h.e.InquiryDeadline = 5*time.Second, 3*time.Second
	return h, fp
}

type fovLogWriter struct{ t *testing.T }

func (w *fovLogWriter) Write(b []byte) (int, error) {
	w.t.Log(string(b))
	return len(b), nil
}

// policy creates and activates the tenant's default routing policy.
func (h *harness) fovPolicy(doc map[string]any) string {
	h.t.Helper()
	raw, _ := json.Marshal(doc)
	var id string
	err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		conns, err := h.reg.ListScope(h.ctx, tx, h.s)
		if err != nil {
			return err
		}
		r, err := policies.Create(h.ctx, tx, h.s, "fov", "", raw)
		if err != nil {
			return err
		}
		id = r.ID
		_, err = policies.Activate(h.ctx, tx, h.s, r.ID, nil, "test", routing.ValidationInput{Connections: h.reg.RoutingInfo(h.ctx, conns)})
		return err
	})
	if err != nil {
		h.t.Fatalf("policy: %v", err)
	}
	return id
}

func fovPriorityPolicy(failover map[string]any, maxAttempts int, conns ...string) map[string]any {
	d := map[string]any{}
	if maxAttempts > 0 {
		d["max_attempts"] = maxAttempts
	}
	if failover != nil {
		d["failover"] = failover
	}
	return map[string]any{"name": "fov", "defaults": d, "rules": []any{},
		"fallback": map[string]any{"type": "priority", "connections": conns}}
}

// dispatch sends the initialized attempts (the attempt.dispatch job of failovers decided off
// the request path).
func (h *harness) fovDispatch(paymentID string) {
	h.t.Helper()
	for _, a := range h.attempts(paymentID) {
		if a.Status == string(sdk.AttemptInitialized) {
			if err := h.e.SendAttempt(h.ctx, h.s, a.ID); err != nil {
				h.t.Fatalf("dispatch %s: %v", a.ID, err)
			}
		}
	}
}

func (h *harness) fovInquire(attemptID string) {
	h.t.Helper()
	if err := h.e.Inquire(h.ctx, h.s, attemptID, ""); err != nil && !errors.Is(err, errNoInfo) {
		h.t.Fatalf("inquire %s: %v", attemptID, err)
	}
}

// providerPayments counts simulated provider payments created on a connection.
func (h *harness) fovProviderPayments(conn string) int {
	h.t.Helper()
	var n int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM sandbox_objects WHERE connection_id=$1 AND kind='payment'`, conn).Scan(&n)
	}); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *harness) fovSbxObjectOn(paymentID, conn string) string {
	h.t.Helper()
	var id string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT o.id FROM sandbox_objects o JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
			WHERE a.payment_id=$1 AND o.connection_id=$2 AND o.kind='payment' ORDER BY o.created_at DESC LIMIT 1`, paymentID, conn).Scan(&id)
	}); err != nil {
		h.t.Fatal(err)
	}
	return id
}

func fovWantAttempts(t *testing.T, atts []AttemptObject, conns ...string) {
	t.Helper()
	if len(atts) != len(conns) {
		t.Fatalf("attempts: %d, want %d (%+v)", len(atts), len(conns), atts)
	}
	for i, c := range conns {
		if atts[i].ConnectionID != c {
			t.Fatalf("attempt %d on %s, want %s", i+1, atts[i].ConnectionID, c)
		}
	}
}

func fovWantCalls(t *testing.T, fp *fovProvider, conn, op string, want int) {
	t.Helper()
	if got := fp.n(conn, op); got != want {
		t.Fatalf("provider calls %s.%s = %d, want %d", conn, op, got, want)
	}
}

// TST-FOV-001: A refuses the connection (magic 05), B healthy → attempt 1 failed with
// reached_provider no, attempt 2 on B succeeds; provider calls A=1, B=1.
func TestFOV001ConnectFailFailsOver(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b := h.addConn(0, nil), h.addConn(1, nil)
	fp.force(b, "00")
	o := h.create(250005, upi("intent", ""))
	atts := h.attempts(o.ID)
	fovWantAttempts(t, atts, a, b)
	if atts[0].Status != "failed" || atts[0].ReachedProvider != "no" || atts[0].FailureCode != string(sdk.FailProviderUnavailable) {
		t.Fatalf("attempt 1: %+v", atts[0])
	}
	if atts[1].FailoverReason == "" {
		t.Fatal("attempt 2 carries no failover reason")
	}
	wantStatus(t, o, "requires_customer_action")
	if _, err := h.sbx.SimAct(h.ctx, h.fovSbxObjectOn(o.ID, b), "approve"); err != nil {
		t.Fatal(err)
	}
	h.advance(5 * time.Second)
	o = h.get(o.ID)
	wantStatus(t, o, "succeeded")
	if o.ConnectionID != b || h.attempts(o.ID)[1].Status != "succeeded" {
		t.Fatalf("payment connection %s", o.ConnectionID)
	}
	fovWantCalls(t, fp, a, "create", 1)
	fovWantCalls(t, fp, b, "create", 1)
	if evs := h.events(o.ID); !contains2(evs, "payment.attempt_failed") || !contains2(evs, "payment.succeeded") {
		t.Fatalf("events %v", evs)
	}
}

// TST-FOV-002: A times out after accepting (magic 06) → no attempt 2; payment processing;
// the inquiry finds it succeeded; B is never called.
func TestFOV002TimeoutAfterAcceptNoFailover(t *testing.T) {
	for _, idem := range []string{"weak", "strong"} {
		t.Run(idem, func(t *testing.T) {
			h, fp := newFOVHarness(t)
			a, b := h.addConn(0, map[string]any{"idempotency": idem}), h.addConn(1, nil)
			o := h.create(250006, upi("collect", "someone@okbank"))
			wantStatus(t, o, "processing")
			atts := h.attempts(o.ID)
			fovWantAttempts(t, atts, a)
			if idem == "weak" && (!o.OutcomeUncertain || atts[0].Status != "unknown" || atts[0].ReachedProvider != "maybe") {
				t.Fatalf("weak idempotency: uncertain=%v attempt %+v", o.OutcomeUncertain, atts[0])
			}
			h.deliverOff.Store(true) // the inquiry, not a webhook, resolves it
			h.advance(10 * time.Second)
			h.fovInquire(atts[0].ID)
			o = h.get(o.ID)
			wantStatus(t, o, "succeeded")
			if o.OutcomeUncertain {
				t.Fatal("outcome still uncertain")
			}
			fovWantAttempts(t, h.attempts(o.ID), a)
			fovWantCalls(t, fp, b, "create", 0)
			fovWantCalls(t, fp, b, "status", 0)
		})
	}
}

// TST-FOV-003: an unknown attempt never fails over before the inquiry returns a definitive
// failure; then it fails over only when the code is eligible (not_found_at_provider yes,
// card_declined / processing_error no).
func TestFOV003FailoverOnlyAfterDefinitiveEligibleFailure(t *testing.T) {
	t.Run("magic 07 → processing_error, not eligible", func(t *testing.T) {
		h, fp := newFOVHarness(t)
		a, b := h.addConn(0, map[string]any{"idempotency": "weak"}), h.addConn(1, nil)
		fp.force(b, "00")
		o := h.create(250007, upi("collect", "someone@okbank"))
		wantStatus(t, o, "processing")
		atts := h.attempts(o.ID)
		fovWantAttempts(t, atts, a)
		if atts[0].Status != "unknown" {
			t.Fatalf("attempt %s", atts[0].Status)
		}
		h.deliverOff.Store(true)
		h.advance(10 * time.Second)
		h.fovInquire(atts[0].ID)
		o = h.get(o.ID)
		wantStatus(t, o, "failed")
		if o.FailureCode != string(sdk.FailProcessingError) {
			t.Fatalf("failure %s", o.FailureCode)
		}
		fovWantAttempts(t, h.attempts(o.ID), a)
		fovWantCalls(t, fp, b, "create", 0)
	})
	t.Run("card_declined, not eligible", func(t *testing.T) {
		h, fp := newFOVHarness(t)
		a, b := h.addConn(0, map[string]any{"idempotency": "weak"}), h.addConn(1, nil)
		fp.force(b, "00")
		fp.fault(a, "create", fovAcceptDrop, false) // the decline happened, the answer was lost
		o := h.create(250001, card())
		wantStatus(t, o, "processing")
		atts := h.attempts(o.ID)
		fovWantAttempts(t, atts, a)
		h.deliverOff.Store(true)
		h.fovInquire(atts[0].ID)
		o = h.get(o.ID)
		wantStatus(t, o, "failed")
		if o.FailureCode != string(sdk.FailCardDeclined) {
			t.Fatalf("failure %s", o.FailureCode)
		}
		fovWantAttempts(t, h.attempts(o.ID), a)
		fovWantCalls(t, fp, b, "create", 0)
	})
	t.Run("not_found_at_provider, eligible", func(t *testing.T) {
		h, fp := newFOVHarness(t)
		a, b := h.addConn(0, map[string]any{"idempotency": "weak"}), h.addConn(1, nil)
		fp.force(b, "00")
		fp.fault(a, "create", fovTimeoutBefore, false)
		h.deliverOff.Store(true)
		o := h.create(250000, upi("intent", ""))
		wantStatus(t, o, "processing")
		atts := h.attempts(o.ID)
		fovWantAttempts(t, atts, a)
		// First not-found: inside the visibility window and alone, so not trusted.
		h.fovInquire(atts[0].ID)
		fovWantAttempts(t, h.attempts(o.ID), a)
		if s := h.attempts(o.ID)[0].Status; s != "unknown" {
			t.Fatalf("after one not-found: %s", s)
		}
		base := time.Now()
		h.e.Now = func() time.Time { return time.Now().Add(100 * time.Second) } // past visibility, ≥ 30 s apart
		h.fovInquire(atts[0].ID)
		h.fovDispatch(o.ID)
		atts = h.attempts(o.ID)
		fovWantAttempts(t, atts, a, b)
		if atts[0].Status != "failed" || atts[0].FailureCode != string(sdk.FailNotFoundAtProvider) {
			t.Fatalf("attempt 1: %+v", atts[0])
		}
		if c := atts[0].CompletedAt; c == nil || c.Before(base) {
			t.Fatalf("attempt 1 completed at %v", c)
		}
		wantStatus(t, h.get(o.ID), "requires_customer_action")
		fovWantCalls(t, fp, b, "create", 1)
	})
}

// TST-FOV-004: A answers 503 documented as not processed (magic 08) → failover to B.
func TestFOV004Definitive503FailsOver(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b := h.addConn(0, nil), h.addConn(1, nil)
	fp.force(b, "00")
	o := h.create(250008, upi("intent", ""))
	atts := h.attempts(o.ID)
	fovWantAttempts(t, atts, a, b)
	// reached_provider stays "maybe": sdk.HTTPStatusError classes every 5xx as reach maybe and
	// the sandbox only adds NotProcessed; the failover decision rests on NotProcessed.
	if atts[0].Status != "failed" || atts[0].FailureCode != string(sdk.FailProviderUnavailable) {
		t.Fatalf("attempt 1: %+v", atts[0])
	}
	wantStatus(t, o, "requires_customer_action")
	if o.ConnectionID != b || o.NextAction == nil {
		t.Fatalf("payment on %s, next_action %+v", o.ConnectionID, o.NextAction)
	}
	fovWantCalls(t, fp, a, "create", 1)
	fovWantCalls(t, fp, b, "create", 1)
}

// TST-FOV-005: insufficient funds (magic 02) never fails over.
func TestFOV005InsufficientFundsNoFailover(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b := h.addConn(0, nil), h.addConn(1, nil)
	fp.force(b, "00")
	o := h.create(250002, card())
	wantStatus(t, o, "failed")
	if o.FailureCode != string(sdk.FailInsufficientFunds) {
		t.Fatalf("failure %s", o.FailureCode)
	}
	fovWantAttempts(t, h.attempts(o.ID), a)
	fovWantCalls(t, fp, b, "create", 0)
}

// bankDownAfterIntent plays the provider reporting upi_bank_unavailable for attempt a after
// its intent was shown to the customer (a verified provider webhook, as Appendix A models the
// bank_unavailable fault for UPI: reached_customer = yes).
func (h *harness) fovBankDownAfterIntent(conn, attemptID string) {
	h.t.Helper()
	c, err := h.reg.GetAny(h.ctx, conn)
	if err != nil {
		h.t.Fatal(err)
	}
	obs := sdk.PaymentObservation{State: sdk.AttemptFailed, Source: sdk.SourceWebhook, ObservedAt: time.Now(),
		Failure: sdk.NewFailure(sdk.FailUPIBankUnavailable, "BANK_DOWN", "remitter bank unavailable")}
	if err := h.e.ApplyObservation(h.ctx, c, sdk.Observation{Kind: sdk.ObsPayment, Payment: &obs,
		PaymentRef: &sdk.PaymentRef{AttemptID: attemptID}}); err != nil {
		h.t.Fatal(err)
	}
}

// TST-FOV-006: UPI bank unavailable server-to-server, no checkout session → no failover; the
// payment fails with upi_bank_unavailable (06 §6.9.5: the merchant must re-initiate with the
// customer).
func TestFOV006BankUnavailableS2SNoFailover(t *testing.T) {
	t.Run("after the intent was shown", func(t *testing.T) {
		h, fp := newFOVHarness(t)
		a, b := h.addConn(0, nil), h.addConn(1, nil)
		fp.force(a, "00")
		fp.force(b, "00")
		h.fovPolicy(fovPriorityPolicy(map[string]any{"after_customer_action": true}, 3, a, b))
		o := h.create(250020, upi("intent", ""))
		wantStatus(t, o, "requires_customer_action")
		h.fovBankDownAfterIntent(a, h.attempts(o.ID)[0].ID)
		h.fovDispatch(o.ID)
		o = h.get(o.ID)
		wantStatus(t, o, "failed")
		if o.FailureCode != string(sdk.FailUPIBankUnavailable) {
			t.Fatalf("failure %s", o.FailureCode)
		}
		fovWantAttempts(t, h.attempts(o.ID), a)
		fovWantCalls(t, fp, b, "create", 0)
		if evs := h.events(o.ID); !contains2(evs, "payment.failed") || contains2(evs, "payment.attempt_failed") {
			t.Fatalf("events %v", evs)
		}
	})
	t.Run("sandbox magic 20", func(t *testing.T) {
		h, fp := newFOVHarness(t)
		a, b := h.addConn(0, nil), h.addConn(1, nil)
		fp.force(b, "00")
		o := h.create(250020, upi("intent", ""))
		wantStatus(t, o, "requires_customer_action") // the intent is shown first
		h.advance(5 * time.Second)                   // then the bank-down failure arrives by webhook
		h.fovDispatch(o.ID)
		o = h.get(o.ID)
		wantStatus(t, o, "failed")
		if a := h.attempts(o.ID)[0]; !a.ReachedCustomer {
			t.Fatalf("attempt %+v", a)
		}
		if o.FailureCode != string(sdk.FailUPIBankUnavailable) {
			t.Fatalf("failure %s", o.FailureCode)
		}
		fovWantAttempts(t, h.attempts(o.ID), a)
		fovWantCalls(t, fp, b, "create", 0)
	})
}

// openSession inserts an open checkout session (the interactive context of 06 §6.9.3 step 5).
func (h *harness) fovOpenSession(amount int64) string {
	h.t.Helper()
	id := ids.New(ids.CheckoutSession)
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `INSERT INTO checkout_sessions (id, tenant_id, environment, status, amount, currency, order_id, allowed_methods,
			method_order, client_secret_hash, expires_at) VALUES ($1,$2,$3,'open',$4,'INR',$5,'{upi}','{upi}','\x00',now() + interval '30 minutes')`,
			id, h.s.TenantID, h.s.Environment, amount, ids.New("ord_"))
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// TST-FOV-007: the same failure inside an open checkout session with
// after_customer_action: true → a new attempt on B, and the checkout shows B's intent. With
// the policy flag off it fails like the server-to-server case.
func TestFOV007BankUnavailableInCheckoutFailsOver(t *testing.T) {
	for _, after := range []bool{true, false} {
		name := "after_customer_action on"
		if !after {
			name = "after_customer_action off"
		}
		t.Run(name, func(t *testing.T) {
			h, fp := newFOVHarness(t)
			a, b := h.addConn(0, nil), h.addConn(1, nil)
			fp.force(a, "00")
			fp.force(b, "00")
			h.fovPolicy(fovPriorityPolicy(map[string]any{"after_customer_action": after}, 3, a, b))
			cs := h.fovOpenSession(250020)
			o := h.create(250020, upi("intent", ""), func(p *CreateParams) { p.CheckoutSessionID = cs })
			wantStatus(t, o, "requires_customer_action")
			first := o.NextAction
			h.fovBankDownAfterIntent(a, h.attempts(o.ID)[0].ID)
			h.fovDispatch(o.ID)
			o = h.get(o.ID)
			if !after {
				wantStatus(t, o, "failed")
				fovWantAttempts(t, h.attempts(o.ID), a)
				fovWantCalls(t, fp, b, "create", 0)
				return
			}
			atts := h.attempts(o.ID)
			fovWantAttempts(t, atts, a, b)
			if atts[0].FailureCode != string(sdk.FailUPIBankUnavailable) || !atts[0].ReachedCustomer {
				t.Fatalf("attempt 1: %+v", atts[0])
			}
			wantStatus(t, o, "requires_customer_action")
			if o.NextAction == nil || o.NextAction.Type != sdk.NextActionUPIIntent || o.ConnectionID != b {
				t.Fatalf("checkout must show B's new intent: connection %s next_action %+v", o.ConnectionID, o.NextAction)
			}
			if o.NextAction.UPIIntent == nil || !fovContains(o.NextAction.UPIIntent.IntentURL, h.fovSbxObjectOn(o.ID, b)) ||
				first.UPIIntent.IntentURL == o.NextAction.UPIIntent.IntentURL {
				t.Fatalf("intent is not B's: %+v", o.NextAction.UPIIntent)
			}
			fovWantCalls(t, fp, b, "create", 1)
			if evs := h.events(o.ID); !contains2(evs, "payment.attempt_failed") {
				t.Fatalf("events %v", evs)
			}
		})
	}
}

// TST-FOV-007 with the sandbox's own magic 20 on A (B healthy) inside a checkout session.
func TestFOV007SandboxMagic20InCheckout(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b := h.addConn(0, nil), h.addConn(1, nil)
	fp.force(b, "00")
	h.fovPolicy(fovPriorityPolicy(map[string]any{"after_customer_action": true}, 3, a, b))
	cs := h.fovOpenSession(250020)
	o := h.create(250020, upi("intent", ""), func(p *CreateParams) { p.CheckoutSessionID = cs })
	wantStatus(t, o, "requires_customer_action")
	h.advance(5 * time.Second)
	h.fovDispatch(o.ID)
	atts := h.attempts(o.ID)
	fovWantAttempts(t, atts, a, b)
	if atts[0].FailureCode != string(sdk.FailUPIBankUnavailable) || !atts[0].ReachedCustomer {
		t.Fatalf("attempt 1: %+v", atts[0])
	}
	o = h.get(o.ID)
	wantStatus(t, o, "requires_customer_action")
	if o.ConnectionID != b || o.NextAction == nil || o.NextAction.UPIIntent == nil ||
		!fovContains(o.NextAction.UPIIntent.IntentURL, h.fovSbxObjectOn(o.ID, b)) {
		t.Fatalf("checkout must show B's new intent: connection %s next_action %+v", o.ConnectionID, o.NextAction)
	}
}

func fovContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// TST-FOV-008: max_attempts = 2; A and B both answer 503 → two attempts, then failed (the
// third, healthy connection is never tried).
func TestFOV008AttemptBudget(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b, c := h.addConn(0, nil), h.addConn(1, nil), h.addConn(2, nil)
	fp.force(c, "00")
	fp.fault(a, "create", fov503, true)
	fp.fault(b, "create", fov503, true)
	h.fovPolicy(fovPriorityPolicy(nil, 2, a, b, c))
	o := h.create(250000, upi("intent", ""))
	wantStatus(t, o, "failed")
	if o.FailureCode != string(sdk.FailProviderUnavailable) {
		t.Fatalf("failure %s", o.FailureCode)
	}
	atts := h.attempts(o.ID)
	fovWantAttempts(t, atts, a, b)
	for _, x := range atts {
		if x.Status != "failed" {
			t.Fatalf("attempt %+v", x)
		}
	}
	fovWantCalls(t, fp, c, "create", 0)
}

// TST-FOV-009: strong idempotency, timeout with a same-operation-retryable error → the same
// operation is resent with the same key at most twice; one provider payment.
func TestFOV009SameOperationRetry(t *testing.T) {
	t.Run("retry returns the original result", func(t *testing.T) {
		h, fp := newFOVHarness(t)
		a, b := h.addConn(0, nil), h.addConn(1, nil) // sandbox default: strong idempotency
		fp.fault(a, "create", fovAcceptDrop, false)
		o := h.create(250000, upi("intent", ""))
		wantStatus(t, o, "requires_customer_action")
		fovWantAttempts(t, h.attempts(o.ID), a)
		fovWantCalls(t, fp, a, "create", 2)
		fovWantCalls(t, fp, b, "create", 0)
		if k := fp.keys[a]; len(k) != 2 || k[0] == "" || k[0] != k[1] {
			t.Fatalf("idempotency keys %v", k)
		}
		if n := h.fovProviderPayments(a); n != 1 {
			t.Fatalf("provider payments on A: %d", n)
		}
	})
	t.Run("at most two resends", func(t *testing.T) {
		h, fp := newFOVHarness(t)
		a, b := h.addConn(0, nil), h.addConn(1, nil)
		fp.fault(a, "create", fovAcceptDrop, true)
		o := h.create(250000, upi("intent", ""))
		wantStatus(t, o, "processing")
		if !o.OutcomeUncertain {
			t.Fatal("outcome must be uncertain after the resends")
		}
		atts := h.attempts(o.ID)
		fovWantAttempts(t, atts, a)
		if atts[0].Status != "unknown" {
			t.Fatalf("attempt %s", atts[0].Status)
		}
		fovWantCalls(t, fp, a, "create", 3) // original + 2 resends
		fovWantCalls(t, fp, b, "create", 0)
		keys := fp.keys[a]
		for _, k := range keys {
			if k != keys[0] {
				t.Fatalf("resend used another key: %v", keys)
			}
		}
		if n := h.fovProviderPayments(a); n != 1 {
			t.Fatalf("provider payments on A: %d", n)
		}
	})
}

// TST-FOV-010: a mandate execution failing 503 never fails over to another connection.
func TestFOV010MandateExecutionNoFailover(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b := h.addConn(0, nil), h.addConn(1, nil)
	m := h.fovActiveMandate(a)
	fp.fault(a, "execute", fov503, true)
	p, err := h.e.ExecuteMandate(h.ctx, h.s, m, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_")})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range h.attempts(p.ID) {
		if x.ConnectionID != a {
			t.Fatalf("mandate execution attempted on %s", x.ConnectionID)
		}
	}
	if p = h.get(p.ID); p.Status == "succeeded" {
		t.Fatalf("payment %s", p.Status)
	}
	fovWantCalls(t, fp, b, "execute", 0)
	fovWantCalls(t, fp, b, "create", 0)
}

// activeMandate sets up an active UPI mandate on conn.
func (h *harness) fovActiveMandate(conn string) string {
	h.t.Helper()
	m, err := h.e.CreateMandate(h.ctx, h.s, CreateMandateParams{CustomerID: h.fovCustomer(),
		Method: *upi("collect", "someone@okbank"), AmountRule: "max", MaxAmount: 500000, Currency: "INR",
		Frequency: "monthly", ReturnURL: "https://merchant.example/return"})
	if err != nil {
		h.t.Fatal(err)
	}
	var sbx string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT id FROM sandbox_objects WHERE kind='mandate' AND connection_id=$1 ORDER BY created_at DESC LIMIT 1`, conn).Scan(&sbx)
	}); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.sbx.SimAct(h.ctx, sbx, "approve"); err != nil {
		h.t.Fatal(err)
	}
	if err := h.e.InquireMandate(h.ctx, h.s, m.ID); err != nil {
		h.t.Fatal(err)
	}
	if got, _ := h.e.GetMandate(h.ctx, h.s, m.ID); got == nil || got.Status != sdk.MandateActive {
		h.t.Fatalf("mandate %+v", got)
	}
	return m.ID
}

func (h *harness) fovCustomer() string {
	h.t.Helper()
	var id string
	name := "Asha Rao"
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		c, err := h.e.Customers.Create(h.ctx, tx, h.s, customers.Params{Name: &name})
		if err == nil {
			id = c.ID
		}
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// TST-FOV-011: a non-portable saved card on A while A's breaker is open →
// routing_no_eligible_provider with B excluded as token_not_portable; no attempt on B.
func TestFOV011NonPortableTokenBreakerOpen(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b := h.addConn(0, nil), h.addConn(1, nil)
	cus := h.fovCustomer()
	var tok string
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		var err error
		tok, err = h.e.Customers.SaveToken(h.ctx, tx, h.s, cus, a, sdk.MethodCard, &sdk.SavedToken{Token: "sbx_tok_x", Portable: false,
			Display: sdk.TokenDisplay{Brand: "visa", Last4: "4242"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.e.Health.Override(a, sdk.MethodCard, routing.HealthForcedOpen)
	_, err := h.e.Create(h.ctx, h.s, CreateParams{Amount: 250000, Currency: "INR", OrderID: ids.New("ord_"), Confirm: true,
		Method: &sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{Token: tok}}, Customer: &CustomerParams{ID: cus},
		ReturnURL: "https://merchant.example/return"})
	ae, ok := apierr.As(err)
	if !ok || ae.Code != "routing_no_eligible_provider" {
		t.Fatalf("create: %v", err)
	}
	ex, _ := ae.Details["exclusions"].([]map[string]any)
	reasons := map[string]string{}
	for _, x := range ex {
		reasons[x["connection_id"].(string)] = x["reason"].(string)
	}
	if reasons[b] != routing.ReasonTokenNotPortable || reasons[a] != routing.ReasonBreakerOpen {
		t.Fatalf("exclusions %v", ex)
	}
	if pid, _ := ae.Details["payment_id"].(string); pid != "" {
		if n := len(h.attempts(pid)); n != 0 {
			t.Fatalf("attempts %d", n)
		}
	}
	fovWantCalls(t, fp, a, "create", 0)
	fovWantCalls(t, fp, b, "create", 0)
}

// TST-FOV-013: the payment expires in 30 s, UPI needs 120 s → A's 503 does not fail over.
func TestFOV013NoTimeToFailover(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b := h.addConn(0, nil), h.addConn(1, nil)
	fp.force(b, "00")
	o := h.create(250008, upi("intent", ""), func(p *CreateParams) { p.Confirm = false })
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `UPDATE payments SET expires_at = $2 WHERE id=$1 AND tenant_id=$3`, o.ID, time.Now().Add(30*time.Second), h.s.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.Confirm(h.ctx, h.s, o.ID, ConfirmParams{}); err != nil {
		t.Fatal(err)
	}
	o = h.get(o.ID)
	wantStatus(t, o, "failed")
	if o.FailureCode != string(sdk.FailProviderUnavailable) {
		t.Fatalf("failure %s", o.FailureCode)
	}
	fovWantAttempts(t, h.attempts(o.ID), a)
	fovWantCalls(t, fp, b, "create", 0)
}

func (h *harness) fovTenantSetting(js string) {
	h.t.Helper()
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `UPDATE tenants SET settings = settings || $2::jsonb WHERE id = $1`, h.s.TenantID, js)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	h.e.Tenants.Invalidate(h.s.TenantID)
}

// TST-FOV-012: parallel-on-unknown + auto-refund duplicates. A's outcome is unknown, so a
// parallel attempt starts on B; B succeeds; A's late success is a duplicate capture: A is
// flagged, a refund is created (and sent) on A, payment.duplicate_detected is emitted, and the
// payment stays succeeded on B.
func TestFOV012ParallelOnUnknownAutoRefundsDuplicate(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b := h.addConn(0, map[string]any{"idempotency": "weak"}), h.addConn(1, nil)
	fp.force(b, "instant_success")
	h.fovPolicy(fovPriorityPolicy(map[string]any{"allow_parallel_on_unknown": true}, 3, a, b))
	h.fovTenantSetting(`{"auto_refund_duplicates": true}`)
	h.deliverOff.Store(true)

	o := h.create(250006, upi("collect", "someone@okbank"))
	atts := h.attempts(o.ID)
	fovWantAttempts(t, atts, a, b)
	if atts[0].Status != "unknown" || atts[1].Status != "succeeded" || atts[1].FailoverReason != "parallel_on_unknown" {
		t.Fatalf("attempts %+v", atts)
	}
	wantStatus(t, o, "succeeded")
	if o.ConnectionID != b || !o.OutcomeUncertain {
		t.Fatalf("payment on %s uncertain=%v", o.ConnectionID, o.OutcomeUncertain)
	}

	h.advance(10 * time.Second) // A's provider payment completes
	h.fovInquire(atts[0].ID)
	o = h.get(o.ID)
	wantStatus(t, o, "succeeded")
	if o.ConnectionID != b || !o.DuplicateDetected || o.OutcomeUncertain || o.AmountCaptured != 250006 {
		t.Fatalf("payment %+v", o)
	}
	atts = h.attempts(o.ID)
	if atts[0].Status != "succeeded" || !atts[0].DuplicateCapture || atts[1].DuplicateCapture {
		t.Fatalf("duplicate flag: %+v", atts)
	}
	if len(o.Refunds) != 1 || o.Refunds[0].ConnectionID != a || o.Refunds[0].Amount != 250006 {
		t.Fatalf("refunds %+v", o.Refunds)
	}
	if evs := h.events(o.ID); fovCount(evs, "payment.duplicate_detected") != 1 || fovCount(evs, "payment.succeeded") != 1 {
		t.Fatalf("events %v", evs)
	}
	if err := h.e.sendRefund(h.ctx, h.s, o.Refunds[0].ID); err != nil {
		t.Fatal(err)
	}
	fovWantCalls(t, fp, a, "refund", 1)
	fovWantCalls(t, fp, b, "refund", 0)
}

// TST-FOV-012 (guard): without auto_refund_duplicates an automatic-capture payment never runs
// in parallel, whatever the policy says (06 §6.9.4).
func TestFOV012ParallelNeedsAutoRefund(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b := h.addConn(0, map[string]any{"idempotency": "weak"}), h.addConn(1, nil)
	fp.force(b, "instant_success")
	h.fovPolicy(fovPriorityPolicy(map[string]any{"allow_parallel_on_unknown": true}, 3, a, b))
	o := h.create(250006, upi("collect", "someone@okbank"))
	wantStatus(t, o, "processing")
	fovWantAttempts(t, h.attempts(o.ID), a)
	fovWantCalls(t, fp, b, "create", 0)
}

func fovCount(xs []string, s string) int {
	n := 0
	for _, x := range xs {
		if x == s {
			n++
		}
	}
	return n
}
