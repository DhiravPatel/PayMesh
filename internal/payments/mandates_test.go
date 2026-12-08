package payments

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// mandateProvider plays a provider like Razorpay or Cashfree: revocations are confirmed later and
// debits stay in processing.
type mandateProvider struct {
	*all.Sandbox
	mu      sync.Mutex
	caps    func(*sdk.MandateCaps)
	lost    bool // set-up requests never arrive
	state   sdk.MandateObservation
	debit   sdk.AttemptState
	debited []sdk.ExecuteMandateRequest
	asked   []sdk.PaymentRef
}

func (p *mandateProvider) set(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f()
}

func (p *mandateProvider) Capabilities(ctx context.Context, c sdk.Connection) (sdk.Capabilities, error) {
	caps, err := p.Sandbox.Capabilities(ctx, c)
	m := *caps.Mandates
	m.FirstPayment, m.ScheduleAhead, m.DebitWindow = false, 0, 7*24*time.Hour
	if p.caps != nil {
		p.caps(&m)
	}
	caps.Mandates, caps.Idempotency.Mandate = &m, sdk.IdempotencyNone
	return caps, err
}

func (p *mandateProvider) CreateMandate(context.Context, sdk.Connection, sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	if p.lost {
		return sdk.MandateObservation{}, &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("timeout")}
	}
	return sdk.MandateObservation{State: sdk.MandateRequiresCustomerAction, ProviderMandateID: "session_1", ProviderCustomerID: "cust_1",
		NextAction: &sdk.NextAction{Type: sdk.NextActionRedirect, Redirect: &sdk.RedirectAction{URL: "https://provider.example/approve", Method: "GET"}}}, nil
}

func (p *mandateProvider) GetMandate(context.Context, sdk.Connection, sdk.MandateRef) (sdk.MandateObservation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state, nil
}

func (p *mandateProvider) RevokeMandate(context.Context, sdk.Connection, sdk.MandateRef) (sdk.MandateObservation, error) {
	return sdk.MandateObservation{}, nil // accepted
}

func (p *mandateProvider) ExecuteMandate(_ context.Context, _ sdk.Connection, r sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.debited = append(p.debited, r)
	return sdk.PaymentObservation{State: sdk.AttemptProcessing, ProviderPaymentID: "pay_1"}, nil
}

func (p *mandateProvider) GetPayment(_ context.Context, _ sdk.Connection, r sdk.PaymentRef) (sdk.PaymentObservation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, r)
	obs := sdk.PaymentObservation{State: p.debit, ProviderPaymentID: "pay_1", ObservedAt: time.Now()}
	if p.debit == sdk.AttemptSucceeded {
		obs.AmountAuthorized, obs.AmountCaptured = 25000, 25000
	}
	return obs, nil
}

func newMandateHarness(t *testing.T) (*harness, *mandateProvider) {
	h := newHarness(t)
	p := &mandateProvider{Sandbox: h.sbx, debit: sdk.AttemptProcessing}
	h.useProvider(p)
	return h, p
}

func (h *harness) newMandate(mut ...func(*CreateMandateParams)) (*MandateObject, error) {
	p := CreateMandateParams{CustomerID: h.fovCustomer(), Method: sdk.PaymentMethod{Type: sdk.MethodUPI}, AmountRule: "max", MaxAmount: 500000,
		Currency: "INR", Frequency: "monthly"}
	for _, f := range mut {
		f(&p)
	}
	return h.e.CreateMandate(h.ctx, h.s, p)
}

func (h *harness) mandate(id string) *MandateObject {
	h.t.Helper()
	m, err := h.e.GetMandate(h.ctx, h.s, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return m
}

// checkMandates makes every mandate due and runs the poller.
func (h *harness) checkMandates() {
	h.t.Helper()
	h.sql(`UPDATE mandates SET next_status_check_at = now() - interval '1 second' WHERE next_status_check_at IS NOT NULL AND tenant_id = $1`, h.s.TenantID)
	if err := h.e.PollMandates(h.ctx); err != nil {
		h.t.Fatal(err)
	}
}

func code(err error) string {
	if ae, ok := apierr.As(err); ok {
		return ae.Code
	}
	return ""
}

// activeMandate sets up a mandate and lets the customer approve it.
func (h *harness) activeMandate(p *mandateProvider, mut ...func(*CreateMandateParams)) string {
	h.t.Helper()
	m, err := h.newMandate(mut...)
	if err != nil {
		h.t.Fatal(err)
	}
	if m.Status != sdk.MandateRequiresCustomerAction || !strings.Contains(m.CheckoutURL, "/checkout/mandate/"+m.ID) {
		h.t.Fatalf("new mandate: %+v", m)
	}
	p.set(func() { p.state = sdk.MandateObservation{State: sdk.MandateActive, ProviderMandateID: "token_1"} })
	h.checkMandates()
	if got := h.mandate(m.ID); got.Status != sdk.MandateActive || got.ProviderMandateID != "token_1" || got.CheckoutURL != "" || got.NextAction != nil {
		h.t.Fatalf("approved mandate: %+v", got)
	}
	return m.ID
}

func TestMandateDebitAtProvider(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m := h.activeMandate(p)

	soon := time.Now().Add(48 * time.Hour)
	if _, err := h.e.ExecuteMandate(h.ctx, h.s, m, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_"), DebitAt: &soon}); err == nil {
		t.Error("a provider that takes no debit date got one")
	}
	o, err := h.e.ExecuteMandate(h.ctx, h.s, m, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_"), Description: "December"})
	if err != nil {
		t.Fatal(err)
	}
	if r := p.debited[0]; r.Mandate.ProviderMandateID != "token_1" || r.Mandate.ProviderCustomerID != "cust_1" || r.Mandate.Method != sdk.MethodUPI ||
		r.Description != "December" || r.Customer == nil {
		t.Errorf("debit request %+v", r)
	}
	wantStatus(t, h.get(o.ID), "processing")
	if left := time.Until(o.ExpiresAt.Time); left < 6*24*time.Hour {
		t.Errorf("the debit expires in %s, before its result is due", left)
	}

	// The webhook is lost: the check finds the result, and it names the mandate.
	p.set(func() { p.debit = sdk.AttemptSucceeded })
	h.inquireAll(o.ID)
	wantStatus(t, h.get(o.ID), "succeeded")
	if r := p.asked[len(p.asked)-1]; r.Mandate == nil || r.Mandate.MandateID != m || r.Mandate.ProviderMandateID != "token_1" {
		t.Errorf("inquiry without the mandate: %+v", r)
	}
}

func TestMandateStartAndEnd(t *testing.T) {
	h, p := newMandateHarness(t)
	p.caps = func(c *sdk.MandateCaps) { c.ScheduleAhead = 30 * 24 * time.Hour }
	h.addConn(0, nil)
	start, end := time.Now().Add(5*24*time.Hour), time.Now().Add(20*24*time.Hour)
	m := h.activeMandate(p, func(c *CreateMandateParams) { c.StartAt, c.EndAt = &start, &end })
	run := func(days int) string {
		at := time.Now().Add(time.Duration(days) * 24 * time.Hour)
		_, err := h.e.ExecuteMandate(h.ctx, h.s, m, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_"), DebitAt: &at})
		if err != nil && code(err) == "" {
			t.Fatal(err)
		}
		return code(err)
	}
	for days, want := range map[int]string{0: "mandate_not_active", 4: "mandate_not_active", 6: "", 21: "mandate_not_active", 40: "mandate_not_active"} {
		if got := run(days); got != want {
			t.Errorf("a debit in %d days: %q, want %q", days, got, want)
		}
	}
}

// A merchant's pause is PayMesh's; the customer's comes from the provider and only they end it.
func TestMandatePauses(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m := h.activeMandate(p)
	if got, err := h.e.PauseMandate(h.ctx, h.s, m); err != nil || got.Status != sdk.MandatePaused {
		t.Fatalf("%+v %v", got, err)
	}
	h.checkMandates() // the provider says active
	if got := h.mandate(m); got.Status != sdk.MandatePaused {
		t.Fatalf("the daily check ended the merchant's pause: %s", got.Status)
	}
	if got, err := h.e.ResumeMandate(h.ctx, h.s, m); err != nil || got.Status != sdk.MandateActive {
		t.Fatalf("%+v %v", got, err)
	}

	p.set(func() { p.state.State = sdk.MandatePaused })
	h.checkMandates()
	if got := h.mandate(m); got.Status != sdk.MandatePaused {
		t.Fatalf("customer's pause: %s", got.Status)
	}
	if _, err := h.e.ResumeMandate(h.ctx, h.s, m); code(err) == "" {
		t.Fatalf("the merchant ended the customer's pause: %v", err)
	}
	p.set(func() { p.state.State = sdk.MandateActive })
	h.checkMandates()
	if got := h.mandate(m); got.Status != sdk.MandateActive {
		t.Fatalf("customer resumed: %s", got.Status)
	}
}

func TestMandateRevokedLater(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m := h.activeMandate(p)
	got, err := h.e.RevokeMandate(h.ctx, h.s, m)
	if err != nil || got.Status != sdk.MandateActive || got.RevokeRequestedAt == nil {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := h.e.ExecuteMandate(h.ctx, h.s, m, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_")}); code(err) != "mandate_not_active" {
		t.Fatalf("debit during the revocation: %v", err)
	}
	p.set(func() { p.state = sdk.MandateObservation{State: sdk.MandateRevoked} })
	h.checkMandates()
	if got := h.mandate(m); got.Status != sdk.MandateRevoked {
		t.Fatalf("%s", got.Status)
	}
	if ev := h.events(m); !contains2(ev, "mandate.revoked") {
		t.Errorf("events %v", ev)
	}

	// A customer who cancels in their bank app is noticed without a webhook.
	m = h.activeMandate(p)
	p.set(func() { p.state = sdk.MandateObservation{State: sdk.MandateRevoked} })
	h.checkMandates()
	if got := h.mandate(m); got.Status != sdk.MandateRevoked {
		t.Fatalf("cancelled by the customer: %s", got.Status)
	}
}

// A set-up request that never arrived ends as failed instead of waiting for good.
func TestMandateSetupLost(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	p.lost, p.state = true, sdk.MandateObservation{NotFound: true}
	m, err := h.newMandate()
	if err != nil || m.Status != sdk.MandateCreated || m.CheckoutURL != "" {
		t.Fatalf("%+v %v", m, err)
	}
	for range 20 {
		h.checkMandates()
	}
	if got := h.mandate(m.ID); got.Status != sdk.MandateFailed || got.FailureCode == "" {
		t.Fatalf("%+v", got)
	}
}

// The connection is chosen by what its provider can set up.
func TestMandateConnectionLimits(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	p.caps = func(c *sdk.MandateCaps) {
		c.NeedsContact = true
		c.Frequencies = map[sdk.MethodType][]string{sdk.MethodUPI: {"monthly"}}
		c.Currencies = map[sdk.MethodType][]string{sdk.MethodCard: {"USD"}}
	}
	first := int64(100)
	for name, mut := range map[string]func(*CreateMandateParams){
		"currency":  func(c *CreateMandateParams) { c.Method.Type = sdk.MethodCard },
		"frequency": func(c *CreateMandateParams) { c.Frequency = "daily" },
		"method": func(c *CreateMandateParams) {
			c.Method = sdk.PaymentMethod{Type: sdk.MethodWallet, Wallet: &sdk.WalletMethod{Provider: "paytm"}}
		},
		"first payment": func(c *CreateMandateParams) { c.FirstPayment = &first },
	} {
		if _, err := h.newMandate(mut); code(err) != "routing_no_eligible_provider" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := h.newMandate(); code(err) == "" || !strings.Contains(err.Error(), "phone") {
		t.Errorf("no contact details: %v", err)
	}
	var n int
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM mandates WHERE tenant_id=$1`, h.s.TenantID).Scan(&n)
	}); err != nil || n != 0 {
		t.Errorf("%d mandates left behind, %v", n, err)
	}
}
