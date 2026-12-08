package payments

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// harness wires a real engine to a throwaway database and the sandbox adapter. Simulated
// webhooks are verified and parsed by the adapter and applied through ApplyObservation, as
// the inbound pipeline does.
type harness struct {
	t   *testing.T
	ctx context.Context
	d   *db.DB
	v   *vault.Vault
	reg *registry.Registry
	sbx *all.Sandbox
	e   *Engine
	s   db.Scope

	delivered atomic.Int64
	// deliver can be switched off to test the polling paths.
	deliverOff atomic.Bool
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	d := testdb.New(t)
	contract.Events(t, d)
	ctx := context.Background()
	h := &harness{t: t, ctx: ctx, d: d}
	h.s = db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_pay"), Environment: "test"}
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	h.v = vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	h.sbx = all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: "http://localhost:8080"})
	h.reg, err = registry.New(d, h.v, append(all.Providers(), h.sbx), "http://localhost:8080", true, log)
	if err != nil {
		t.Fatal(err)
	}
	h.sbx.SetHooks(h.deliver, func(ctx context.Context, id string) (sdk.Connection, error) {
		c, err := h.reg.GetAny(ctx, id)
		if err != nil {
			return sdk.Connection{}, err
		}
		return h.reg.SDKConn(c), nil
	})
	facts := &risk.PGFacts{DB: d, Pepper: []byte("test-pepper-0123456789abcdef")}
	h.e = New(d, h.v, h.reg, health.New(health.Config{}, nil), &risk.Engine{Facts: facts}, facts,
		&tenant.Cache{DB: d, TTL: time.Second}, "http://localhost:8080", []byte("page-token-key-0123456789abcdef"), log)
	h.e.CreateDeadline, h.e.InquiryDeadline = 5*time.Second, 3*time.Second
	return h
}

// deliver plays the inbound webhook pipeline: verify, parse, apply.
func (h *harness) deliver(ctx context.Context, connID string, in sdk.WebhookInput) error {
	if h.deliverOff.Load() {
		return errors.New("delivery disabled by test")
	}
	c, err := h.reg.GetAny(ctx, connID)
	if err != nil {
		return err
	}
	sc := h.reg.SDKConn(c)
	vw, err := c.Adapter.Provider.VerifyWebhook(ctx, sc, in)
	if err != nil {
		return err
	}
	obs, err := c.Adapter.Provider.ParseWebhook(ctx, sc, vw)
	if err != nil {
		return err
	}
	for _, o := range obs {
		err := h.e.ApplyObservation(ctx, c, o)
		var ra *jobs.RetryAfter
		if err != nil && !errors.Is(err, ErrUnmatched) && !errors.As(err, &ra) {
			return err
		}
	}
	h.delivered.Add(1)
	return nil
}

// addConn inserts an active sandbox connection with a webhook secret.
func (h *harness) addConn(order int, profile map[string]any) string {
	h.t.Helper()
	id := ids.New(ids.Connection)
	settings := map[string]any{}
	if profile != nil {
		b, _ := json.Marshal(profile)
		settings["sandbox_profile"] = string(b)
	}
	sb, _ := json.Marshal(settings)
	err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies, settings, routing_order)
			VALUES ($1,$2,$3,'sandbox',$4,'active',$5,'{INR}',$6,$7)`, id, h.s.TenantID, h.s.Environment, "Sandbox "+id[len(id)-4:],
			`{"upi":["intent","qr","collect"],"card":[],"netbanking":[],"wallet":[]}`, sb, order); err != nil {
			return err
		}
		return h.v.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.s, OwnerType: "connection", OwnerID: id},
			map[string][]byte{"webhook_secret": []byte("whsec_test_0123456789abcdef0123456789")}, 0)
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

// advance moves the sandbox clock (provider side only) and applies due transitions.
func (h *harness) advance(d time.Duration) {
	h.t.Helper()
	if _, err := h.sbx.AdvanceClock(h.ctx, h.s.TenantID, d); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) get(id string) *Object {
	h.t.Helper()
	o, err := h.e.Get(h.ctx, h.s, id, Expand{Attempts: true, Refunds: true})
	if err != nil {
		h.t.Fatal(err)
	}
	return o
}

func (h *harness) attempts(id string) []AttemptObject {
	h.t.Helper()
	a, err := h.e.Attempts(h.ctx, h.s, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return a
}

func (h *harness) inquireAll(id string) {
	h.t.Helper()
	for _, a := range h.attempts(id) {
		if err := h.e.Inquire(h.ctx, h.s, a.ID, ""); err != nil && !errors.Is(err, errNoInfo) {
			h.t.Fatalf("inquire %s: %v", a.ID, err)
		}
	}
}

func (h *harness) sbxObject(id string) string {
	h.t.Helper()
	var sbx string
	err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT o.id FROM sandbox_objects o JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
			WHERE a.payment_id = $1 AND o.kind = 'payment' ORDER BY o.created_at DESC LIMIT 1`, id).Scan(&sbx)
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return sbx
}

func (h *harness) events(objectID string) []string {
	h.t.Helper()
	var out []string
	err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT type FROM outbox_events WHERE object_id = $1 AND tenant_id = $2 ORDER BY sequence, id`,
			objectID, h.s.TenantID)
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

func upi(flow, vpa string) *sdk.PaymentMethod {
	return &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: flow, VPA: vpa}}
}

func card() *sdk.PaymentMethod {
	return &sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{}}
}

func (h *harness) create(amount int64, m *sdk.PaymentMethod, mut ...func(*CreateParams)) *Object {
	h.t.Helper()
	p := CreateParams{Amount: amount, Currency: "INR", OrderID: ids.New("ord_"), Method: m, Confirm: true,
		ReturnURL: "https://merchant.example/return"}
	for _, f := range mut {
		f(&p)
	}
	o, err := h.e.Create(h.ctx, h.s, p)
	if err != nil {
		h.t.Fatalf("create %d: %v", amount, err)
	}
	return o
}

func wantStatus(t *testing.T, o *Object, status string) {
	t.Helper()
	if o.Status != status {
		t.Fatalf("payment %s: status %s (failure %s %s), want %s", o.ID, o.Status, o.FailureCode, o.FailureMessage, status)
	}
}

func contains2(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestUPIIntentApproveAndRefund(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	o := h.create(50000, upi("intent", ""))
	wantStatus(t, o, "requires_customer_action")
	if o.NextAction == nil || o.NextAction.Type != sdk.NextActionUPIIntent {
		t.Fatalf("next_action: %+v", o.NextAction)
	}
	if _, err := h.sbx.SimAct(h.ctx, h.sbxObject(o.ID), "approve"); err != nil {
		t.Fatal(err)
	}
	h.advance(5 * time.Second) // simulated webhooks arrive 1–3 s after the event
	o = h.get(o.ID)
	wantStatus(t, o, "succeeded")
	if o.AmountCaptured != 50000 {
		t.Fatalf("captured %d", o.AmountCaptured)
	}
	if h.delivered.Load() == 0 {
		t.Fatal("expected the success to arrive by webhook")
	}
	evs := h.events(o.ID)
	if !contains2(evs, "payment.succeeded") {
		t.Fatalf("events %v", evs)
	}

	// Partial refund, then the rest.
	amt := int64(20000)
	r, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &amt, Reason: "requested_by_customer"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != "pending" && r.Status != "processing" {
		t.Fatalf("refund status %s", r.Status)
	}
	if _, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: ptr(int64(40000))}); err == nil {
		t.Fatal("over-refund accepted")
	}
	h.advance(10 * time.Second)
	r2, err := h.e.GetRefund(h.ctx, h.s, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Status != "succeeded" {
		if _, err := h.e.SyncRefund(h.ctx, h.s, r.ID); err != nil {
			t.Fatal(err)
		}
		r2, _ = h.e.GetRefund(h.ctx, h.s, r.ID)
	}
	if r2.Status != "succeeded" {
		t.Fatalf("refund %s", r2.Status)
	}
	o = h.get(o.ID)
	if o.AmountRefunded != 20000 || o.RefundStatus != "partial" {
		t.Fatalf("refunded %d status %s", o.AmountRefunded, o.RefundStatus)
	}
}

func TestDeclineIsAResultNotAnError(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	o := h.create(10001, upi("collect", "someone@okbank"))
	wantStatus(t, o, "failed")
	if o.FailureCode == "" {
		t.Fatal("failure code missing")
	}
	if len(h.attempts(o.ID)) != 1 {
		t.Fatal("a customer decline must not fail over")
	}
}

func TestProviderUnavailableFailsOver(t *testing.T) {
	h := newHarness(t)
	// The first connection answers every create with a 503 "not processed".
	first := h.addConn(0, map[string]any{"error_rate_5xx": 1})
	second := h.addConn(1, nil)
	o := h.create(10000, upi("intent", ""))
	atts := h.attempts(o.ID)
	if len(atts) != 2 {
		t.Fatalf("attempts %d, want failover to the second connection (%+v)", len(atts), atts)
	}
	if atts[0].ConnectionID != first || atts[1].ConnectionID != second {
		t.Fatalf("order %s %s", atts[0].ConnectionID, atts[1].ConnectionID)
	}
	if atts[0].Status != "failed" {
		t.Fatalf("first attempt %s", atts[0].Status)
	}
	wantStatus(t, o, "requires_customer_action")
	if o.ConnectionID != second {
		t.Fatalf("payment connection %s", o.ConnectionID)
	}
}

func TestConnectErrorEverywhereFails(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	h.addConn(1, nil)
	// 05: the connection is refused on every connection; nothing reached a provider, so the
	// payment fails definitively once candidates run out.
	o := h.create(10005, upi("intent", ""))
	wantStatus(t, o, "failed")
	for _, a := range h.attempts(o.ID) {
		if a.ReachedProvider != "no" {
			t.Fatalf("attempt %s reached_provider %s", a.ID, a.ReachedProvider)
		}
	}
}

func TestTimeoutAfterAcceptIsResolvedByInquiry(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	h.addConn(1, nil)
	o := h.create(10006, upi("collect", "someone@okbank"))
	// The create timed out after the provider accepted it; the immediate inquiry finds the
	// provider payment still processing.
	wantStatus(t, o, "processing")
	if n := len(h.attempts(o.ID)); n != 1 {
		t.Fatalf("an accepted-then-timed-out create must not fail over (attempts %d)", n)
	}
	h.deliverOff.Store(true)
	h.advance(10 * time.Second)
	h.inquireAll(o.ID)
	o = h.get(o.ID)
	wantStatus(t, o, "succeeded")
	if o.OutcomeUncertain {
		t.Fatal("still uncertain")
	}
}

func TestManualCaptureAndVoid(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	manual := func(p *CreateParams) { p.CaptureMethod = sdk.CaptureManual }
	o := h.create(10018, card(), manual)
	wantStatus(t, o, "authorized")
	if o.AmountCapturable != 10018 {
		t.Fatalf("capturable %d", o.AmountCapturable)
	}
	c, err := h.e.Capture(h.ctx, h.s, o.ID, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != "succeeded" {
		h.inquireAll(o.ID)
		c = h.get(o.ID)
	}
	wantStatus(t, c, "succeeded")
	if c.AmountCaptured != 10018 {
		t.Fatalf("captured %d", c.AmountCaptured)
	}

	o2 := h.create(20018, card(), manual)
	wantStatus(t, o2, "authorized")
	v, err := h.e.Cancel(h.ctx, h.s, o2.ID, "requested_by_customer")
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != "cancelled" {
		h.inquireAll(o2.ID)
		v = h.get(o2.ID)
	}
	wantStatus(t, v, "cancelled")
	if _, err := h.e.Capture(h.ctx, h.s, o2.ID, nil, true); err == nil {
		t.Fatal("capture of a cancelled payment accepted")
	}
}

func TestExpiryOfUnpaidIntent(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	o := h.create(30000, upi("intent", ""), func(p *CreateParams) { p.ExpiresIn = 60 })
	wantStatus(t, o, "requires_customer_action")
	// Engine time jumps past expiry; the simulated customer never paid.
	h.e.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	for range 4 {
		if err := h.e.ExpirePayment(h.ctx, h.s, o.ID); err != nil {
			t.Fatal(err)
		}
		if h.get(o.ID).Status == "expired" {
			break
		}
	}
	wantStatus(t, h.get(o.ID), "expired")
}

// A payment that was never confirmed (created with confirm=false and abandoned, or whose
// create committed but whose confirm never ran because the database went away) expires like
// any other open payment: nothing was sent, so no provider check is needed.
func TestExpiryOfUnconfirmedPayment(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	o := h.create(30000, upi("intent", ""), func(p *CreateParams) { p.ExpiresIn = 60; p.Confirm = false })
	wantStatus(t, o, "created")
	h.later(2 * time.Hour)
	if err := h.e.ExpireDue(h.ctx); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, h.get(o.ID), "expired")
	var attempts int
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM payment_attempts WHERE payment_id = $1 AND tenant_id = $2`, o.ID, h.s.TenantID).Scan(&attempts)
	}); err != nil || attempts != 0 {
		t.Fatalf("expiry created %d attempts (%v)", attempts, err)
	}
	if evs := h.events(o.ID); !contains2(evs, "payment.expired") {
		t.Fatalf("events %v, want payment.expired", evs)
	}
}

func TestRecoverPendingOperation(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	// Create without confirm, then confirm: the attempt is dispatched synchronously and its
	// operation completes. The crash windows themselves (pending and sent operations) are in
	// crash_recovery_test.go; this checks that recovery leaves completed operations alone.
	o := h.create(40000, upi("intent", ""), func(p *CreateParams) { p.Confirm = false })
	wantStatus(t, o, "created")
	if _, err := h.e.Confirm(h.ctx, h.s, o.ID, ConfirmParams{}); err != nil {
		t.Fatal(err)
	}
	var open, before int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FILTER (WHERE status IN ('pending','sent')), count(*) FROM operations`).Scan(&open, &before)
	}); err != nil {
		t.Fatal(err)
	}
	if open != 0 || before == 0 {
		t.Fatalf("after a synchronous confirm: %d of %d operations still open", open, before)
	}
	// Move the engine clock past both recovery thresholds. (Ageing the rows instead would not
	// work: trg_operations_touch resets updated_at on every UPDATE.)
	h.later(time.Hour)
	if err := h.e.RecoverOperations(h.ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(h.attempts(o.ID)); n != 1 {
		t.Fatalf("attempts %d", n)
	}
	var after int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM operations`).Scan(&after)
	}); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("recovery changed the operations: %d before, %d after", before, after)
	}
	wantStatus(t, h.get(o.ID), "requires_customer_action")
}

func TestMandateSetupAndExecution(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	var custID string
	name := "Asha Rao"
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		c, err := h.e.Customers.Create(h.ctx, tx, h.s, customers.Params{Name: &name})
		if err == nil {
			custID = c.ID
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	m, err := h.e.CreateMandate(h.ctx, h.s, CreateMandateParams{
		CustomerID: custID, Method: *upi("collect", "someone@okbank"), AmountRule: "max", MaxAmount: 500000, Currency: "INR",
		Frequency: "monthly", ReturnURL: "https://merchant.example/return",
	})
	if err != nil {
		t.Fatal(err)
	}
	if m.Status != sdk.MandateRequiresCustomerAction {
		t.Fatalf("mandate status %s", m.Status)
	}
	var sbx string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT id FROM sandbox_objects WHERE kind='mandate' ORDER BY created_at DESC LIMIT 1`).Scan(&sbx)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sbx.SimAct(h.ctx, sbx, "approve"); err != nil {
		t.Fatal(err)
	}
	m, err = h.e.GetMandate(h.ctx, h.s, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Status != sdk.MandateActive {
		if err := h.e.InquireMandate(h.ctx, h.s, m.ID); err != nil {
			t.Fatal(err)
		}
		m, _ = h.e.GetMandate(h.ctx, h.s, m.ID)
	}
	if m.Status != sdk.MandateActive {
		t.Fatalf("mandate %s", m.Status)
	}
	if _, err := h.e.ExecuteMandate(h.ctx, h.s, m.ID, ExecuteParams{Amount: 600000, OrderID: "ord_over"}); err == nil {
		t.Fatal("execution above max_amount accepted")
	}
	p, err := h.e.ExecuteMandate(h.ctx, h.s, m.ID, ExecuteParams{Amount: 25000, OrderID: "ord_debit_1"})
	if err != nil {
		t.Fatal(err)
	}
	h.advance(5 * time.Second)
	if p.Status != "succeeded" {
		h.inquireAll(p.ID)
		p = h.get(p.ID)
	}
	wantStatus(t, p, "succeeded")
	if p.MandateID != m.ID {
		t.Fatalf("mandate_id %s", p.MandateID)
	}
	r, err := h.e.RevokeMandate(h.ctx, h.s, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != sdk.MandateRevoked {
		t.Fatalf("revoke: %s", r.Status)
	}
	if _, err := h.e.ExecuteMandate(h.ctx, h.s, m.ID, ExecuteParams{Amount: 1000, OrderID: "ord_after_revoke"}); err == nil {
		t.Fatal("execution of a revoked mandate accepted")
	}
}

func TestTenantIsolation(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	o := h.create(50000, upi("intent", ""))
	other := db.Scope{TenantID: testdb.SeedTenant(t, h.d, "ten_other"), Environment: "test"}
	if _, err := h.e.Get(h.ctx, other, o.ID, Expand{}); err == nil {
		t.Fatal("another tenant read the payment")
	}
	if _, err := h.e.Get(h.ctx, db.Scope{TenantID: h.s.TenantID, Environment: "live"}, o.ID, Expand{}); err == nil {
		t.Fatal("live scope read a test payment")
	}
}

func ptr[T any](v T) *T { return &v }

func TestCancelDispatchedRefundRefused(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	o := h.create(30000, card(), func(p *CreateParams) { p.Scenario = "instant_success" })
	wantStatus(t, o, "succeeded")
	// Undispatched refunds (waiting for a same-connection retry) are covered by the
	// refund-cancel-before-dispatch scenario, which can inject a pre-processing failure.
	sent, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: ptr(int64(5000)), Reason: "requested_by_customer"})
	if err != nil {
		t.Fatal(err)
	}
	if sent.Status == "pending" {
		t.Fatal("a healthy provider left the refund pending")
	}
	_, err = h.e.CancelRefund(h.ctx, h.s, sent.ID)
	if ae, ok := apierr.As(err); !ok || ae.Code != "state_transition_invalid" {
		t.Fatalf("cancel of a dispatched refund: %v", err)
	}
	if p := h.get(o.ID); p.AmountRefundPending+p.AmountRefunded != 5000 {
		t.Fatalf("reservation changed: pending %d refunded %d", p.AmountRefundPending, p.AmountRefunded)
	}
}

func TestPayerVPAKeptOnlyWhenEnabled(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	stored := func(id string) *Details {
		t.Helper()
		var d *Details
		if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
			p, err := loadPayment(h.ctx, tx, h.s, id, false)
			if err != nil {
				return err
			}
			d, err = h.e.details(h.ctx, tx, p)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return d
	}
	collect := func(p *CreateParams) { p.Scenario = "instant_success" }

	o := h.create(15000, upi("collect", "Asha.Verma@okbank"), collect)
	wantStatus(t, o, "succeeded")
	if d := stored(o.ID); d.VPA != "" || d.VPAMasked == "" || strings.Contains(d.VPAMasked, "verma") {
		t.Fatalf("default: full VPA %q kept, masked %q", d.VPA, d.VPAMasked)
	}
	if got := h.get(o.ID); got.PaymentMethod == nil || got.PaymentMethod.PayerVPAMasked == "" {
		t.Fatal("masked VPA no longer rendered after the full VPA was dropped")
	}

	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `UPDATE tenants SET settings = settings || '{"store_payer_vpa": true}' WHERE id = $1`, h.s.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.e.Tenants.Invalidate(h.s.TenantID)
	o2 := h.create(16000, upi("collect", "Asha.Verma@okbank"), collect)
	wantStatus(t, o2, "succeeded")
	if d := stored(o2.ID); d.VPA != "asha.verma@okbank" {
		t.Fatalf("store_payer_vpa on: VPA %q", d.VPA)
	}
}
