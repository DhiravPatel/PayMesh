package subscriptions

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// provider is a sandbox whose mandates and debits answer what the test sets.
type provider struct {
	*all.Sandbox
	mu       sync.Mutex
	result   sdk.PaymentObservation // of new debits
	later    sdk.PaymentObservation // of status inquiries
	mandate  sdk.MandateState
	debits   []sdk.ExecuteMandateRequest
	checkout sdk.PaymentObservation // of payments the customer makes
	paid     int                    // such payments
	revoked  int
	refunds  int
}

func (p *provider) Capabilities(ctx context.Context, c sdk.Connection) (sdk.Capabilities, error) {
	c.Environment = "test" // the real sandbox refuses live connections
	caps, err := p.Sandbox.Capabilities(ctx, c)
	m := *caps.Mandates
	m.ScheduleAhead, m.DebitWindow = 0, 3*day
	caps.Mandates = &m
	return caps, err
}

func (p *provider) CreateMandate(context.Context, sdk.Connection, sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	return sdk.MandateObservation{State: sdk.MandateRequiresCustomerAction, ProviderMandateID: ids.Random(12),
		NextAction: &sdk.NextAction{Type: sdk.NextActionRedirect, Redirect: &sdk.RedirectAction{URL: "https://provider.example/approve", Method: "GET"}}}, nil
}

func (p *provider) GetMandate(context.Context, sdk.Connection, sdk.MandateRef) (sdk.MandateObservation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return sdk.MandateObservation{State: p.mandate}, nil
}

func (p *provider) RevokeMandate(context.Context, sdk.Connection, sdk.MandateRef) (sdk.MandateObservation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.revoked++
	return sdk.MandateObservation{State: sdk.MandateRevoked}, nil
}

func (p *provider) ExecuteMandate(_ context.Context, _ sdk.Connection, r sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.debits = append(p.debits, r)
	o := p.result
	o.ProviderPaymentID = fmt.Sprintf("pay_%d", len(p.debits))
	if o.State == sdk.AttemptSucceeded {
		o.AmountAuthorized, o.AmountCaptured = r.Amount.Amount, r.Amount.Amount
	}
	return o, nil
}

func (p *provider) CreatePayment(context.Context, sdk.Connection, sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paid++
	o := p.checkout
	o.ProviderPaymentID = fmt.Sprintf("cpay_%d", p.paid)
	if o.State == sdk.AttemptSucceeded {
		o.AmountAuthorized, o.AmountCaptured = 49900, 49900
	}
	return o, nil
}

func (p *provider) GetPayment(_ context.Context, _ sdk.Connection, r sdk.PaymentRef) (sdk.PaymentObservation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	o := p.later
	o.ProviderPaymentID, o.ObservedAt = r.ProviderPaymentID, time.Now()
	if o.State == sdk.AttemptSucceeded {
		o.AmountAuthorized, o.AmountCaptured = 49900, 49900
	}
	return o, nil
}

func (p *provider) CreateRefund(_ context.Context, _ sdk.Connection, r sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refunds++
	return sdk.RefundObservation{State: sdk.RefundSucceeded, ProviderRefundID: fmt.Sprintf("rfnd_%d", p.refunds), Amount: r.Amount,
		ObservedAt: time.Now(), Source: sdk.SourceSyncResponse}, nil
}

func declined(code sdk.FailureCode) sdk.PaymentObservation {
	return sdk.PaymentObservation{State: sdk.AttemptFailed, Failure: sdk.NewFailure(code, "", "declined")}
}

var (
	ok         = sdk.PaymentObservation{State: sdk.AttemptSucceeded}
	processing = sdk.PaymentObservation{State: sdk.AttemptProcessing}
)

type harness struct {
	t        *testing.T
	ctx      context.Context
	d        *db.DB
	e        *payments.Engine
	p        *provider
	svc      *Service
	co       *checkout.Service
	sc       db.Scope
	mux      *http.ServeMux
	customer string
	plan     string
	now      atomic.Int64
}

// The clock starts on a day no bank cycle ends on.
var t0 = at("2027-01-11T10:00:00+05:30")

func newHarness(t *testing.T) *harness {
	t.Helper()
	d := testdb.New(t)
	contract.Events(t, d)
	h := &harness{t: t, ctx: context.Background(), d: d, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_sub"), Environment: "test"}}
	h.now.Store(t0.UnixNano())
	clock := func() time.Time { return time.Unix(0, h.now.Load()) }
	h.system(`UPDATE tenants SET timezone='Asia/Kolkata', settings = settings || '{"order_id_unique": false}' WHERE id=$1`, h.sc.TenantID)
	key, err := vault.GenerateKey()
	h.must(err)
	kek, err := vault.NewLocalKEK(key)
	h.must(err)
	v := vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	base := "http://localhost:8080"
	h.p = &provider{Sandbox: all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: base}), result: ok, later: processing, mandate: sdk.MandateActive}
	reg, err := registry.New(d, v, append(all.Providers(), h.p), base, true, log)
	h.must(err)
	facts := &risk.PGFacts{DB: d, Pepper: []byte("test-pepper-0123456789abcdef")}
	h.e = payments.New(d, v, reg, health.New(health.Config{}, nil), &risk.Engine{Facts: facts}, facts, &tenant.Cache{DB: d, TTL: time.Second},
		base, []byte("page-token-key-0123456789abcdef"), log)
	h.e.Now = clock
	h.svc = New(d, h.e, nil, log)
	h.svc.Now = clock
	h.co, err = checkout.New(checkout.Config{DB: d, Engine: h.e, Now: clock, Log: log})
	h.must(err)
	h.co.Charges, h.co.Subscriptions, h.e.SessionHook = h.svc, h.svc, h.co.Hook()
	h.mux = http.NewServeMux()
	h.svc.Routes(h.mux)
	h.co.Routes(h.mux)
	h.addConnection()
	h.plan = h.newPlan(49900, "monthly")
	return h
}

// addConnection adds a provider connection and a customer in the harness environment.
func (h *harness) addConnection() {
	h.t.Helper()
	conn := ids.New(ids.Connection)
	h.must(h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies, settings, routing_order, allow_experimental)
			VALUES ($1,$2,$3,'sandbox','Sandbox','active','{"upi":["intent","qr","collect"],"card":[]}','{INR}','{}',0,true)`, conn, h.sc.TenantID, h.sc.Environment); err != nil {
			return err
		}
		if err := h.e.Vault.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.sc, OwnerType: "connection", OwnerID: conn},
			map[string][]byte{"webhook_secret": []byte("whsec_test_0123456789abcdef0123456789")}, 0); err != nil {
			return err
		}
		name, email := "Asha", "asha@example.com"
		c, err := h.e.Customers.Create(h.ctx, tx, h.sc, customers.Params{Name: &name, Email: &email})
		if err == nil {
			h.customer = c.ID
		}
		return err
	}))
}

func (h *harness) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) system(q string, args ...any) {
	h.t.Helper()
	h.must(h.d.System(h.ctx, func(tx db.Tx) error { _, err := tx.Exec(h.ctx, q, args...); return err }))
}

// call sends an API request and returns the decoded answer; a want of 0 accepts any status.
func (h *harness) call(want int, method, path, body string) map[string]any {
	h.t.Helper()
	p := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", TenantID: h.sc.TenantID, Environment: h.sc.Environment, Scopes: auth.AllScopes}
	r := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(httpx.WithPrincipal(h.ctx, p))
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	if want != 0 && w.Code != want {
		h.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

func (h *harness) newPlan(amount int, frequency string) string {
	h.t.Helper()
	return h.call(201, "POST", "/v1/plans", fmt.Sprintf(`{"name":"Gold","amount":%d,"currency":"inr","frequency":%q}`, amount, frequency))["id"].(string)
}

// subscribe creates a subscription and lets the customer approve it. extra is more JSON fields.
func (h *harness) subscribe(extra string) string {
	h.t.Helper()
	o := h.call(201, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"}%s}`, h.customer, h.plan, extra))
	if o["status"] != "incomplete" || !strings.Contains(fmt.Sprint(o["checkout_url"]), "/checkout/mandate/") {
		h.t.Fatalf("new subscription: %v", o)
	}
	h.setMandate(o, sdk.MandateActive)
	return o["id"].(string)
}

func (h *harness) setMandate(o map[string]any, st sdk.MandateState) {
	h.t.Helper()
	h.p.mu.Lock()
	h.p.mandate = st
	h.p.mu.Unlock()
	h.must(h.e.InquireMandate(h.ctx, h.sc, o["mandate_id"].(string)))
}

func (h *harness) get(id string) map[string]any {
	h.t.Helper()
	return h.call(200, "GET", "/v1/subscriptions/"+id, "")
}

func (h *harness) charges(id string) []*Charge { // oldest first
	h.t.Helper()
	b, _ := json.Marshal(h.call(200, "GET", "/v1/subscriptions/"+id+"/charges?limit=100", "")["data"])
	var out []*Charge
	h.must(json.Unmarshal(b, &out))
	slices.SortFunc(out, func(a, b *Charge) int { return a.Cycle - b.Cycle })
	return out
}

// run bills what is due, as the sweep and its jobs do.
func (h *harness) run() {
	h.t.Helper()
	h.must(h.svc.Sweep(h.ctx))
	type job struct{ kind, sub, mandate string }
	var list []job
	h.must(h.d.System(h.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `DELETE FROM jobs WHERE kind IN ($1,$2,$3) RETURNING kind, coalesce(payload->>'subscription_id',''),
			coalesce(payload->>'mandate_id', payload->>'operation_id', '')`, JobBill, JobRevoke, payments.JobMandateSend)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var j job
			if err := rows.Scan(&j.kind, &j.sub, &j.mandate); err != nil {
				return err
			}
			list = append(list, j)
		}
		return rows.Err()
	}))
	for _, j := range list {
		switch j.kind {
		case JobBill:
			h.must(h.svc.Bill(h.ctx, h.sc, j.sub))
		case JobRevoke:
			h.must(h.svc.revoke(h.ctx, h.sc, j.mandate))
		default:
			h.must(h.e.RetryMandateOp(h.ctx, h.sc, j.mandate))
		}
	}
}

func (h *harness) goTo(s string) { h.now.Store(at(s).UnixNano()); h.run() }

func (h *harness) wait(d time.Duration) { h.now.Add(int64(d)); h.run() }

// resolve lets the provider report the result of a processing payment.
func (h *harness) resolve(paymentID string, o sdk.PaymentObservation) {
	h.t.Helper()
	h.p.mu.Lock()
	h.p.later = o
	h.p.mu.Unlock()
	p, err := h.e.Get(h.ctx, h.sc, paymentID, payments.Expand{})
	h.must(err)
	h.must(h.e.Inquire(h.ctx, h.sc, p.CurrentAttemptID, ""))
}

func (h *harness) debits(want int) {
	h.t.Helper()
	h.p.mu.Lock()
	defer h.p.mu.Unlock()
	if len(h.p.debits) != want {
		h.t.Fatalf("%d debits at the provider, want %d", len(h.p.debits), want)
	}
}

func (h *harness) events(id string) string {
	h.t.Helper()
	var out []string
	h.must(h.d.System(h.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT type FROM outbox_events WHERE object_id=$1 ORDER BY sequence, id`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s[strings.Index(s, ".")+1:])
		}
		return rows.Err()
	}))
	return strings.Join(out, " ")
}

func (h *harness) status(id, want string) map[string]any {
	h.t.Helper()
	o := h.get(id)
	if o["status"] != want {
		h.t.Fatalf("subscription is %v, want %s (charges %+v)", o["status"], want, h.charges(id))
	}
	return o
}

func TestBilling(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe(`,"total_cycles":3,"metadata":{"k":"v"}`)
	h.run()
	h.run() // nothing more is due
	h.debits(1)
	o := h.status(id, StatusActive)
	if o["next_billing_at"] != "2027-02-11T04:30:00.000Z" || o["cycles"] != 1.0 {
		t.Fatalf("after the first period: %v", o)
	}
	h.goTo("2027-02-11T09:59:00+05:30")
	h.debits(1)
	h.goTo("2027-02-11T10:00:00+05:30")
	h.debits(2)
	h.goTo("2027-03-11T10:00:00+05:30")
	h.debits(3)
	h.status(id, StatusCompleted)
	h.run()
	if h.p.revoked != 1 {
		t.Errorf("the mandate was revoked %d times", h.p.revoked)
	}
	h.goTo("2027-06-11T10:00:00+05:30")
	h.debits(3)
	for i, c := range h.charges(id) {
		if c.Cycle != i+1 || c.Status != ChargePaid || c.PaymentID == "" || c.Attempts != 1 {
			t.Errorf("charge %+v", c)
		}
		p, err := h.e.Get(h.ctx, h.sc, c.PaymentID, payments.Expand{})
		if err != nil || p.Amount != 49900 || p.Metadata["subscription_id"] != id || p.Metadata["subscription_charge_id"] != c.ID {
			t.Errorf("payment %+v %v", p, err)
		}
	}
	if got := h.events(id); got != "created active completed" {
		t.Errorf("events: %s", got)
	}
}

func TestRetries(t *testing.T) {
	h := newHarness(t)
	h.p.result = declined(sdk.FailInsufficientFunds)
	id := h.subscribe("")
	h.run()
	h.status(id, StatusPastDue)
	h.wait(23 * time.Hour)
	h.debits(1)
	h.wait(time.Hour) // +1 day
	h.debits(2)
	h.p.result = ok
	h.wait(2 * day)
	h.debits(3)
	h.status(id, StatusActive)
	c := h.charges(id)[0]
	if c.Status != ChargePaid || c.Attempts != 3 || c.FailureCode != "" {
		t.Fatalf("recovered charge %+v", c)
	}
	if got := h.events(c.ID); got != "failed failed paid" {
		t.Errorf("charge events: %s", got)
	}

	// The second period fails every time: billing stops until the merchant settles it.
	h.p.result = declined(sdk.FailInsufficientFunds)
	h.goTo("2027-02-11T10:00:00+05:30")
	for range 10 {
		h.wait(day)
	}
	h.debits(3 + 4)
	h.status(id, StatusUnpaid)
	h.goTo("2027-03-20T10:00:00+05:30")
	h.debits(7)
	c = h.charges(id)[1]
	path := "/v1/subscriptions/" + id + "/charges/" + c.ID
	if got := h.call(200, "POST", path+"/retry", ""); got["status"] != ChargeUnpaid {
		t.Fatalf("failed manual retry: %v", got)
	}
	h.status(id, StatusUnpaid)
	h.p.result = ok
	if got := h.call(200, "POST", path+"/retry", ""); got["status"] != ChargePaid {
		t.Fatalf("manual retry: %v", got)
	}
	h.debits(9)
	h.call(409, "POST", path+"/retry", "")
	h.call(409, "POST", path+"/void", "")
	// The period that started while billing was stopped is not billed afterwards.
	if o := h.status(id, StatusActive); o["next_billing_at"] != "2027-04-11T04:30:00.000Z" {
		t.Fatalf("after recovery: %v", o)
	}
	h.run()
	h.debits(9)
}

func TestFinalFailureIsNotRetried(t *testing.T) {
	h := newHarness(t)
	h.p.result = declined(sdk.FailExpiredCard)
	id := h.subscribe("")
	h.run()
	h.status(id, StatusUnpaid)
	h.wait(5 * day)
	h.debits(1)
	h.call(200, "POST", "/v1/subscriptions/"+id+"/charges/"+h.charges(id)[0].ID+"/void", "")
	h.status(id, StatusActive)
}

// A crash at any point, or several workers at once, must lead to one debit.
func TestOneDebit(t *testing.T) {
	h := newHarness(t)
	h.p.result, h.p.later = processing, processing
	id := h.subscribe("")

	// The process dies after the payment was created, before PayMesh noted it.
	h.e.DebitHook = nil
	h.run()
	h.e.DebitHook = h.svc.onDebit
	h.debits(1)
	if c := h.charges(id)[0]; c.PaymentID != "" {
		t.Fatalf("the crash was not simulated: %+v", c)
	}
	h.wait(sendLease)
	h.debits(1)
	c := h.charges(id)[0]
	if c.PaymentID == "" || c.Status != ChargeProcessing || c.Attempts != 1 {
		t.Fatalf("the payment was not found again: %+v", c)
	}
	h.resolve(c.PaymentID, ok)
	if c = h.charges(id)[0]; c.Status != ChargePaid {
		t.Fatalf("%+v", c)
	}

	// Ten workers bill the second period at the same moment, and send its debit again.
	h.now.Store(at("2027-02-11T10:00:00+05:30").UnixNano())
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if err := h.svc.Bill(h.ctx, h.sc, id); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	c = h.charges(id)[1]
	o := h.get(id)
	for range 10 {
		wg.Go(func() {
			if err := h.svc.send(h.ctx, h.sc, debit{orderID: c.ID + "-1", mandateID: o["mandate_id"].(string), subID: id, chargeID: c.ID, amount: c.Amount}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	h.debits(2)
	if n := len(h.charges(id)); n != 2 {
		t.Fatalf("%d charges", n)
	}
}

// A debit without a known result may still take the money: it is never repeated.
func TestUncertainDebit(t *testing.T) {
	h := newHarness(t)
	h.p.result, h.p.later = processing, processing
	id := h.subscribe("")
	h.run()
	pid := h.charges(id)[0].PaymentID
	for range 12 {
		h.wait(day)
		h.system(`UPDATE payments SET next_expiry_check_at = $2 WHERE id=$1 AND status='processing'`, pid, h.svc.now().Add(-time.Minute))
		h.must(h.e.ExpireDue(h.ctx))
	}
	h.status(id, StatusUnpaid)
	c := h.charges(id)[0]
	if c.FailureCode != codeUncertain || c.Attempts != 1 {
		t.Fatalf("%+v", c)
	}
	h.call(409, "POST", "/v1/subscriptions/"+id+"/charges/"+c.ID+"/retry", "")
	h.debits(1)
	h.resolve(pid, ok) // the money arrived after all
	if c = h.charges(id)[0]; c.Status != ChargePaid {
		t.Fatalf("late success: %+v", c)
	}
	h.status(id, StatusActive)
}

// A debit reported as failed succeeds after its retry was paid: the merchant is told.
func TestDuplicatePayment(t *testing.T) {
	h := newHarness(t)
	h.p.result = declined(sdk.FailInsufficientFunds)
	id := h.subscribe("")
	h.run()
	first := h.charges(id)[0].PaymentID
	h.p.result = ok
	h.wait(day)
	c := h.charges(id)[0]
	if c.Status != ChargePaid || c.PaymentID == first {
		t.Fatalf("%+v", c)
	}
	var p payments.Payment
	p.ID, p.TenantID, p.Environment, p.OrderID, p.Status = first, h.sc.TenantID, "test", c.ID+"-1", "succeeded"
	p.MandateID = h.get(id)["mandate_id"].(string)
	for range 2 {
		h.must(h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error { return h.svc.onDebit(h.ctx, tx, &p) }))
	}
	if got := h.charges(id)[0]; got.DuplicatePaymentID != first || got.PaymentID != c.PaymentID {
		t.Fatalf("%+v", got)
	}
	if got := h.events(c.ID); got != "failed paid duplicate_payment" {
		t.Errorf("events: %s", got)
	}
}

func TestPauseAndCancel(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.run()
	path := "/v1/subscriptions/" + id
	h.call(409, "POST", path+"/resume", "")
	h.call(200, "POST", path+"/pause", "")
	h.goTo("2027-02-20T10:00:00+05:30")
	h.debits(1)
	if o := h.call(200, "POST", path+"/resume", ""); o["status"] != "active" || o["next_billing_at"] != "2027-03-11T04:30:00.000Z" {
		t.Fatalf("resumed: %v", o)
	}
	h.run()
	h.debits(1)

	// The customer pauses the mandate in their UPI app over a billing date: that period is
	// billed when they resume it.
	o := h.get(id)
	h.setMandate(o, sdk.MandatePaused)
	if o := h.status(id, StatusPaused); o["pause_reason"] != "mandate" {
		t.Fatalf("%v", o)
	}
	h.call(409, "POST", path+"/resume", "")
	h.goTo("2027-03-13T10:00:00+05:30")
	h.debits(1)
	h.setMandate(o, sdk.MandateActive)
	h.run()
	h.debits(2)

	if o := h.call(200, "POST", path+"/cancel", `{"at_period_end":true,"reason":"too expensive"}`); o["status"] != "active" || o["cancel_at_period_end"] != true || o["next_billing_at"] != nil {
		t.Fatalf("cancel at period end: %v", o)
	}
	h.goTo("2027-04-11T10:00:00+05:30")
	h.run()
	if o := h.status(id, StatusCancelled); o["cancellation_reason"] != "too expensive" || h.p.revoked != 1 {
		t.Fatalf("%v, revoked %d", o, h.p.revoked)
	}
	h.debits(2)
	h.call(200, "POST", path+"/cancel", "")
	h.call(409, "PATCH", path, `{"total_cycles":9}`)
	if got := h.events(id); got != "created active paused active paused active updated cancelled" {
		t.Errorf("events: %s", got)
	}
}

func TestMandateEnds(t *testing.T) {
	h := newHarness(t)
	h.p.result = declined(sdk.FailInsufficientFunds)
	id := h.subscribe("")
	h.run()
	h.setMandate(h.get(id), sdk.MandateRevoked) // the customer cancels in their UPI app
	if o := h.status(id, StatusCancelled); o["cancellation_reason"] != "mandate_revoked" {
		t.Fatalf("%v", o)
	}
	h.wait(3 * day)
	h.debits(1)
	if c := h.charges(id)[0]; c.Status != ChargeVoid {
		t.Errorf("%+v", c)
	}

	// Cancelled before the customer approved, who then approves: the mandate is revoked.
	o := h.call(201, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"}}`, h.customer, h.plan))
	h.call(200, "POST", "/v1/subscriptions/"+o["id"].(string)+"/cancel", "")
	h.run()
	h.setMandate(o, sdk.MandateActive)
	h.run()
	if h.p.revoked != 1 {
		t.Errorf("revoked %d", h.p.revoked)
	}

	// The provider's page ends before the customer opens the link: they start again.
	o = h.call(201, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"}}`, h.customer, h.plan))
	h.setMandate(o, sdk.MandateExpired)
	h.wait(5 * day)
	if got := h.status(o["id"].(string), StatusIncomplete); got["checkout_url"] == nil {
		t.Errorf("%v", got)
	}
	h.must(h.e.RenewMandate(h.ctx, o["mandate_id"].(string)))
	h.setMandate(o, sdk.MandateActive)
	h.status(o["id"].(string), StatusActive)
	h.call(200, "POST", "/v1/subscriptions/"+o["id"].(string)+"/cancel", "")
	h.run()

	// Never approved.
	o = h.call(201, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"}}`, h.customer, h.plan))
	h.wait(approvalWindow)
	if got := h.status(o["id"].(string), StatusCancelled); got["cancellation_reason"] != "not_approved" {
		t.Errorf("%v", got)
	}
	h.debits(1)
}

// PayMesh was down over two billing dates: only the running period is billed.
func TestOutage(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.run()
	h.goTo("2027-04-15T10:00:00+05:30")
	h.debits(2)
	if o := h.status(id, StatusActive); o["current_period_start"] != "2027-04-11T04:30:00.000Z" || o["next_billing_at"] != "2027-05-11T04:30:00.000Z" {
		t.Fatalf("%v", o)
	}
}

func TestErasedCustomer(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.run()
	h.system(`UPDATE customers SET anonymised_at = now() WHERE id=$1`, h.customer)
	h.system(`UPDATE subscriptions SET next_run_at = $2 WHERE id=$1`, id, t0)
	h.run()
	if o := h.status(id, StatusCancelled); o["cancellation_reason"] != "customer_deleted" {
		t.Fatalf("%v", o)
	}
}

func TestUpdateAndValidation(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe(`,"max_amount":60000`)
	h.run()
	path := "/v1/subscriptions/" + id
	dearer, tooDear, yearly := h.newPlan(59900, "monthly"), h.newPlan(99900, "monthly"), h.newPlan(59900, "yearly")
	h.call(422, "PATCH", path, fmt.Sprintf(`{"plan_id":%q}`, tooDear))
	h.call(0, "PATCH", path, fmt.Sprintf(`{"plan_id":%q}`, yearly))
	if o := h.call(200, "PATCH", path, fmt.Sprintf(`{"plan_id":%q}`, dearer)); o["amount"] != 59900.0 || o["plan_id"] != dearer {
		t.Fatalf("%v", o)
	}
	h.call(200, "POST", path+"/bill_now", "")
	h.debits(2)
	if c := h.charges(id); len(c) != 2 || c[1].Amount != 59900 || c[0].Amount != 49900 {
		t.Fatalf("%+v", c)
	}
	// The last cycle is the one already paid.
	if o := h.call(200, "PATCH", path, `{"total_cycles":2}`); o["status"] != "completed" {
		t.Fatalf("%v", o)
	}

	h.call(200, "PATCH", "/v1/plans/"+dearer, `{"active":false,"description":"old"}`)
	mandate := h.get(h.subscribe(""))["mandate_id"]
	for _, body := range []string{
		`{"customer_id":"C","plan_id":"P"}`,
		`{"customer_id":"C","plan_id":"P","method":{"type":"upi"},"mandate_id":"` + fmt.Sprint(mandate) + `"}`,
		`{"customer_id":"C","plan_id":"P","mandate_id":"` + fmt.Sprint(mandate) + `"}`, // has a subscription
		`{"customer_id":"C","plan_id":"P","method":{"type":"upi"},"max_amount":100}`,
		`{"customer_id":"C","plan_id":"P","method":{"type":"upi"},"start_at":"2020-01-01T00:00:00Z"}`,
		`{"customer_id":"C","plan_id":"P","method":{"type":"upi"},"total_cycles":0}`,
		`{"customer_id":"C","plan_id":"` + dearer + `","method":{"type":"upi"}}`,
		`{"customer_id":"C","plan_id":"` + h.newPlan(1600000, "monthly") + `","method":{"type":"upi"}}`, // over the bank's limit
	} {
		body = strings.NewReplacer(`"C"`, `"`+h.customer+`"`, `"P"`, `"`+h.plan+`"`).Replace(body)
		if o := h.call(0, "POST", "/v1/subscriptions", body); o["error"] == nil {
			t.Errorf("accepted %s: %v", body, o)
		}
	}
	for _, body := range []string{`{}`, `{"name":"x","amount":0,"currency":"INR","frequency":"monthly"}`,
		`{"name":"x","amount":100,"currency":"INR","frequency":"fortnightly"}`, `{"name":"x","amount":100,"currency":"INR","frequency":"monthly","trial_days":-1}`,
		`{"name":"4111 1111 1111 1111","amount":100,"currency":"INR","frequency":"monthly"}`} {
		if o := h.call(0, "POST", "/v1/plans", body); o["error"] == nil {
			t.Errorf("accepted plan %s", body)
		}
	}
	h.sc.Environment = "live"
	if o := h.call(0, "POST", path+"/bill_now", ""); o["error"] == nil {
		t.Error("bill_now worked in live mode")
	}
}

func TestTrialAndStart(t *testing.T) {
	h := newHarness(t)
	h.plan = h.call(201, "POST", "/v1/plans", `{"name":"Trial","amount":1000,"currency":"INR","frequency":"weekly","trial_days":14}`)["id"].(string)
	id := h.subscribe("")
	h.run()
	h.debits(0)
	if o := h.status(id, StatusActive); o["next_billing_at"] != "2027-01-25T04:30:00.000Z" {
		t.Fatalf("%v", o)
	}
	h.goTo("2027-01-25T10:00:00+05:30")
	h.debits(1)
	if o := h.get(h.subscribe(`,"start_at":"2027-03-02T00:00:00Z"`)); o["next_billing_at"] != "2027-03-02T00:00:00.000Z" {
		t.Fatalf("%v", o)
	}
}

type discard struct{}

func (discard) Send(context.Context, string, string, []byte) error { return nil }

// Customers hear from PayMesh only in live mode and only when notify_customer is set.
func TestCustomerMail(t *testing.T) {
	h := newHarness(t)
	h.svc.Mail = &notify.Mailer{From: "PayMesh <no-reply@paymesh.test>", Transport: discard{}, Sealer: h.e.Vault, BaseURL: "http://localhost:8080"}
	queued := func(want int) {
		t.Helper()
		var n int
		h.must(h.d.System(h.ctx, func(tx db.Tx) error {
			return tx.QueryRow(h.ctx, `SELECT count(*) FROM jobs WHERE kind=$1`, notify.JobKind).Scan(&n)
		}))
		if n != want {
			t.Fatalf("%d e-mails queued, want %d", n, want)
		}
	}
	h.p.result = declined(sdk.FailInsufficientFunds)
	h.subscribe(`,"notify_customer":true`)
	h.run()
	h.debits(1)
	queued(0) // test mode

	h.sc.Environment = "live"
	h.addConnection()
	h.plan = h.newPlan(49900, "monthly")
	other := h.subscribe("")
	h.run()
	h.status(other, "past_due") // the engine refuses live debits through the sandbox
	queued(0)                   // not asked for

	id := h.subscribe(`,"notify_customer":true`)
	queued(2) // the approval link, and the start
	h.run()
	h.status(id, "past_due")
	queued(3) // the failed payment
	if h.charges(id)[0].PayURL == "" {
		t.Fatal("no pay link for the e-mail")
	}

	h.system(`UPDATE subscriptions SET emailed_at=$1`, time.Unix(0, h.now.Load()))
	h.system(`INSERT INTO subscriptions SELECT (jsonb_populate_record(s, jsonb_build_object('id', 'sub_bulk_' || i, 'status', 'cancelled'))).*
		FROM subscriptions s, generate_series(1, $2::int) i WHERE s.id=$1`, id, maxEmailsPerHour)
	h.subscribe(`,"notify_customer":true`)
	queued(3) // over the hourly limit the subscription is still made
}
