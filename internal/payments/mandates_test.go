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
	setups  []string // references sent to CreateMandate
	refuse  bool
	revokes int
	revoke  error // answer to RevokeMandate
	slow    func()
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

func (p *mandateProvider) CreateMandate(_ context.Context, _ sdk.Connection, req sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	p.set(func() { p.setups = append(p.setups, req.ProviderReference) })
	if p.slow != nil {
		p.slow()
	}
	if p.refuse {
		return sdk.MandateObservation{}, &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, NotProcessed: true, Err: errors.New("refused")}
	}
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
	p.mu.Lock()
	defer p.mu.Unlock()
	p.revokes++
	return sdk.MandateObservation{}, p.revoke // accepted, when nil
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

// A mandate takes one debit per frequency period, also through the API: a second debit in the
// period is refused while the first has not failed. A failed debit took no money and is retried;
// a resend of the same order names the existing payment; as_presented mandates have no period.
func TestMandateFrequencyLimitsDebits(t *testing.T) {
	h, p := newMandateHarness(t)
	p.caps = func(c *sdk.MandateCaps) { c.ScheduleAhead = 45 * 24 * time.Hour }
	h.addConn(0, nil)
	m := h.activeMandate(p)
	debit := func(order string) (*Object, error) {
		return h.e.ExecuteMandate(h.ctx, h.s, m, ExecuteParams{Amount: 25000, OrderID: order})
	}
	first, err := debit("ord_freq_1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = debit(ids.New("ord_"))
	if ae, ok := apierr.As(err); !ok || ae.Code != "mandate_not_active" || ae.Details["reason"] != "frequency_exceeded" || ae.Details["payment_id"] != first.ID {
		t.Fatalf("a second debit this month: %v", err)
	}
	// A resend of the same order (order ids are used once by default) names the existing debit.
	_, err = debit("ord_freq_1")
	if ae, ok := apierr.As(err); !ok || ae.Code != "order_id_duplicate" || ae.Details["payment_id"] != first.ID {
		t.Fatalf("a resend of the debit: %v", err)
	}
	// The first debit fails: its retry is no second debit.
	p.set(func() { p.debit = sdk.AttemptFailed })
	h.inquireAll(first.ID)
	wantStatus(t, h.get(first.ID), "failed")
	p.set(func() { p.debit = sdk.AttemptProcessing })
	if _, err := debit(ids.New("ord_")); err != nil {
		t.Fatalf("the retry of a failed debit: %v", err)
	}
	if _, err := debit(ids.New("ord_")); code(err) != "mandate_not_active" {
		t.Fatalf("a debit after the retry: %v", err)
	}
	// Subscription billing (order ids used once) keeps its own schedule: bill_now, retries, a
	// month-end renewal in the subscription's time zone.
	if _, err := h.e.ExecuteMandate(h.ctx, h.s, m, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_"), OrderOnce: true}); err != nil {
		t.Fatalf("subscription debit: %v", err)
	}

	// A debit scheduled for next month counts in next month, not in the month it was made.
	ist := time.FixedZone("IST", 5*3600+1800)
	now := time.Now().In(ist)
	nextMonth := time.Date(now.Year(), now.Month()+1, 2, 12, 0, 0, 0, ist)
	later := h.activeMandate(p)
	if _, err := h.e.ExecuteMandate(h.ctx, h.s, later, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_"), DebitAt: &nextMonth}); err != nil {
		t.Fatalf("a debit scheduled for next month: %v", err)
	}
	if _, err := h.e.ExecuteMandate(h.ctx, h.s, later, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_")}); err != nil {
		t.Fatalf("this month's debit beside one scheduled for next month: %v", err)
	}
	again := nextMonth.Add(24 * time.Hour)
	if _, err := h.e.ExecuteMandate(h.ctx, h.s, later, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_"), DebitAt: &again}); code(err) != "mandate_not_active" {
		t.Fatalf("a second debit scheduled for next month: %v", err)
	}

	free := h.activeMandate(p, func(c *CreateMandateParams) { c.Frequency = "as_presented" })
	for range 2 {
		if _, err := h.e.ExecuteMandate(h.ctx, h.s, free, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_")}); err != nil {
			t.Fatalf("as_presented: %v", err)
		}
	}
}

func TestDebitPeriod(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+1800)
	at := time.Date(2026, 12, 23, 23, 0, 0, 0, ist) // a Wednesday, 17:30 UTC
	for _, c := range []struct {
		freq, cur  string
		start, end time.Time
	}{
		{"daily", "INR", time.Date(2026, 12, 23, 0, 0, 0, 0, ist), time.Date(2026, 12, 24, 0, 0, 0, 0, ist)},
		{"weekly", "INR", time.Date(2026, 12, 21, 0, 0, 0, 0, ist), time.Date(2026, 12, 28, 0, 0, 0, 0, ist)},
		{"monthly", "INR", time.Date(2026, 12, 1, 0, 0, 0, 0, ist), time.Date(2027, 1, 1, 0, 0, 0, 0, ist)},
		{"quarterly", "INR", time.Date(2026, 10, 1, 0, 0, 0, 0, ist), time.Date(2027, 1, 1, 0, 0, 0, 0, ist)},
		{"half_yearly", "INR", time.Date(2026, 7, 1, 0, 0, 0, 0, ist), time.Date(2027, 1, 1, 0, 0, 0, 0, ist)},
		{"yearly", "INR", time.Date(2026, 1, 1, 0, 0, 0, 0, ist), time.Date(2027, 1, 1, 0, 0, 0, 0, ist)},
		{"daily", "USD", time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)},
	} {
		s, e, ok := debitPeriod(c.freq, c.cur, at)
		if !ok || !s.Equal(c.start) || !e.Equal(c.end) {
			t.Errorf("%s %s: %v to %v (%v)", c.freq, c.cur, s, e, ok)
		}
	}
	if _, _, ok := debitPeriod("as_presented", "INR", at); ok {
		t.Error("as_presented has a period")
	}
	// Sunday ends the week.
	if s, _, _ := debitPeriod("weekly", "INR", time.Date(2026, 12, 27, 12, 0, 0, 0, ist)); !s.Equal(time.Date(2026, 12, 21, 0, 0, 0, 0, ist)) {
		t.Errorf("Sunday's week starts %v", s)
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

// A set-up request that never arrived: the customer gets the link and starts a new one.
func TestMandateSetupLost(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	p.lost, p.state = true, sdk.MandateObservation{NotFound: true}
	m, err := h.newMandate()
	if err != nil || m.Status != sdk.MandateCreated || m.CheckoutURL != "" {
		t.Fatalf("%+v %v", m, err)
	}
	for range 4 {
		h.checkMandates()
	}
	if got := h.mandate(m.ID); got.Status != sdk.MandateRequiresCustomerAction || got.CheckoutURL == "" || got.NextAction != nil {
		t.Fatalf("%+v", got)
	}
	p.lost = false
	h.renew(m.ID)
	if got := h.mandate(m.ID); got.NextAction == nil || len(p.setups) != 2 || p.setups[0] == p.setups[1] {
		t.Fatalf("%+v %v", got, p.setups)
	}
}

// renew is the customer pressing Continue, when no earlier request can still be answered.
func (h *harness) renew(id string) {
	h.t.Helper()
	h.sql(`UPDATE operations SET created_at = created_at - interval '2 minutes' WHERE target_id=$1`, id)
	if err := h.e.RenewMandate(h.ctx, id); err != nil {
		h.t.Fatal(err)
	}
}

var ended = sdk.MandateObservation{State: sdk.MandateExpired}

func TestMandateApprovedOnSecondTry(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m, err := h.newMandate()
	if err != nil || m.ApproveBy == nil {
		t.Fatalf("%+v %v", m, err)
	}
	for i, end := range []sdk.MandateObservation{ended, {State: sdk.MandateFailed, Failure: sdk.NewFailure(sdk.FailUPICustomerDeclined, "", "declined")}} {
		p.set(func() { p.state = end })
		h.checkMandates()
		got := h.mandate(m.ID)
		if got.Status != sdk.MandateRequiresCustomerAction || got.NextAction != nil || got.CheckoutURL == "" || (got.FailureCode == "") != (end.Failure == nil) {
			t.Fatalf("try %d: %+v", i, got)
		}
		h.checkMandates() // nothing to ask the provider about
		h.renew(m.ID)
		if got = h.mandate(m.ID); got.NextAction == nil || got.FailureCode != "" || len(p.setups) != i+2 {
			t.Fatalf("try %d renewed: %+v %v", i, got, p.setups)
		}
	}
	h.renew(m.ID) // the page is open: no second set-up
	if len(p.setups) != 3 {
		t.Fatalf("%v", p.setups)
	}
	// A late answer about the first set-up does not count.
	conn, err := h.e.Registry.Get(h.ctx, h.s, m.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	err = h.e.ApplyObservation(h.ctx, conn, sdk.Observation{Kind: sdk.ObsMandate, Mandate: &ended, MandateRef: &sdk.MandateRef{ProviderReference: p.setups[0]}})
	if !errors.Is(err, ErrUnmatched) {
		t.Fatalf("old reference: %v", err)
	}
	p.set(func() { p.state = sdk.MandateObservation{State: sdk.MandateActive, ProviderMandateID: "token_1"} })
	h.checkMandates()
	if got := h.mandate(m.ID); got.Status != sdk.MandateActive || got.CheckoutURL != "" {
		t.Fatalf("%+v", got)
	}
	if ev := h.events(m.ID); contains2(ev, "mandate.failed") || contains2(ev, "mandate.expired") {
		t.Errorf("events %v", ev)
	}
}

func TestMandateApprovalEnds(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m, err := h.newMandate()
	if err != nil {
		t.Fatal(err)
	}
	p.set(func() { p.state = ended })
	h.checkMandates()
	h.sql(`UPDATE mandates SET approve_by = now() - interval '1 second' WHERE id=$1`, m.ID)
	h.renew(m.ID)
	if len(p.setups) != 1 {
		t.Fatal("started after approve_by")
	}
	h.checkMandates()
	if got := h.mandate(m.ID); got.Status != sdk.MandateExpired || got.CheckoutURL != "" {
		t.Fatalf("%+v", got)
	}
	for _, d := range []time.Duration{-time.Minute, 31 * 24 * time.Hour} {
		at := time.Now().Add(d)
		if _, err := h.newMandate(func(c *CreateMandateParams) { c.ApproveBy = &at }); code(err) == "" {
			t.Errorf("approve_by in %v accepted", d)
		}
	}
}

// Two tabs press Continue at the same time, and the provider refuses or does not answer.
func TestMandateRenewalFailures(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m, err := h.newMandate()
	if err != nil {
		t.Fatal(err)
	}
	p.set(func() { p.state = ended })
	h.checkMandates()
	p.slow = func() { // the second tab, while the first request is at the provider
		p.slow = nil
		if err := h.e.RenewMandate(h.ctx, m.ID); err != nil {
			t.Error(err)
		}
	}
	p.refuse = true
	h.sql(`UPDATE operations SET created_at = created_at - interval '2 minutes' WHERE target_id=$1`, m.ID)
	if err := h.e.RenewMandate(h.ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if got := h.mandate(m.ID); len(p.setups) != 2 || got.Status != sdk.MandateRequiresCustomerAction || got.FailureCode == "" || got.CheckoutURL == "" {
		t.Fatalf("refused: %+v %v", got, p.setups)
	}
	p.refuse, p.lost = false, true
	h.renew(m.ID)
	if got := h.mandate(m.ID); got.Status != sdk.MandateRequiresCustomerAction || got.NextAction != nil || got.FailureCode == "" {
		t.Fatalf("lost: %+v", got)
	}
	for range maxSetups {
		h.sql(`UPDATE operations SET created_at = created_at - interval '2 minutes' WHERE target_id=$1`, m.ID)
		_ = h.e.RenewMandate(h.ctx, m.ID)
	}
	if len(p.setups) != maxSetups {
		t.Fatalf("%d set-ups", len(p.setups))
	}
}

func TestMandateWithdrawn(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m, err := h.newMandate()
	if err != nil {
		t.Fatal(err)
	}
	// The provider's page is still open: an approval there is revoked at once.
	if got, err := h.e.RevokeMandate(h.ctx, h.s, m.ID); err != nil || got.RevokeRequestedAt == nil || got.CheckoutURL != "" {
		t.Fatalf("%+v %v", got, err)
	}
	p.set(func() { p.state = sdk.MandateObservation{State: sdk.MandateActive, ProviderMandateID: "token_1"} })
	h.checkMandates()
	if _, err := h.e.ExecuteMandate(h.ctx, h.s, m.ID, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_")}); code(err) != "mandate_not_active" {
		t.Fatalf("debit of a withdrawn mandate: %v", err)
	}
	var n int
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM operations WHERE target_id=$1 AND kind=$2 AND tenant_id=$3`, m.ID, opMandateRevoke, h.s.TenantID).Scan(&n)
	}); err != nil || n != 1 {
		t.Fatalf("%d revocations %v", n, err)
	}

	// No page is open: it ends now.
	p.set(func() { p.state = ended })
	if m, err = h.newMandate(); err != nil {
		t.Fatal(err)
	}
	h.checkMandates()
	if got, err := h.e.RevokeMandate(h.ctx, h.s, m.ID); err != nil || got.Status != sdk.MandateFailed || got.FailureCode != string(sdk.FailCancelled) {
		t.Fatalf("%+v %v", got, err)
	}
}

// The connection is chosen by what its provider can set up.
func TestMandateConnectionLimits(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	p.caps = func(c *sdk.MandateCaps) {
		c.NeedsContact = true
		c.MaxAmount = map[string]int64{"INR": 1500000}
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
		"max amount":    func(c *CreateMandateParams) { c.MaxAmount = 1500001 },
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

// sendMandateOps runs the queued mandate jobs.
func (h *harness) sendMandateOps() {
	h.t.Helper()
	var list []string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `WITH d AS (DELETE FROM jobs WHERE kind=$1 RETURNING payload->>'operation_id' AS id) SELECT coalesce(array_agg(id),'{}') FROM d`, JobMandateSend).Scan(&list)
	}); err != nil {
		h.t.Fatal(err)
	}
	for _, id := range list {
		if err := h.e.RetryMandateOp(h.ctx, h.s, id); err != nil {
			h.t.Fatal(err)
		}
	}
}

// The answer to a revocation is lost: no more debits, and it is sent until the provider has done it.
func TestMandateRevokeLost(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m := h.activeMandate(p)
	p.revoke = &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("timeout")}
	got, err := h.e.RevokeMandate(h.ctx, h.s, m)
	if err != nil || got.RevokeRequestedAt == nil {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := h.e.ExecuteMandate(h.ctx, h.s, m, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_")}); code(err) != "mandate_not_active" {
		t.Fatalf("debit after a lost revocation: %v", err)
	}
	h.checkMandates()
	h.sendMandateOps()
	if p.revokes != 2 {
		t.Fatalf("%d revocations sent, want 2", p.revokes)
	}
	p.set(func() { p.revoke = nil })
	if _, err := h.e.RevokeMandate(h.ctx, h.s, m); err != nil { // the merchant can ask again, too
		t.Fatal(err)
	}
	for range 3 { // accepted: it is not sent again and again
		h.checkMandates()
		h.sendMandateOps()
	}
	if p.revokes != 3 {
		t.Fatalf("%d revocations sent, want 3", p.revokes)
	}
}

// The customer pauses in their app before PayMesh hears of the approval.
func TestMandatePausedBeforeActive(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m, err := h.newMandate()
	if err != nil {
		t.Fatal(err)
	}
	p.set(func() { p.state = sdk.MandateObservation{State: sdk.MandatePaused, ProviderMandateID: "token_1"} })
	h.checkMandates()
	if got := h.mandate(m.ID); got.Status != sdk.MandatePaused {
		t.Fatalf("%+v", got)
	}
	// Withdrawn, approved and paused: it is revoked.
	if m, err = h.newMandate(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.RevokeMandate(h.ctx, h.s, m.ID); err != nil {
		t.Fatal(err)
	}
	h.checkMandates()
	h.sendMandateOps()
	if p.revokes != 1 {
		t.Fatalf("%d revocations", p.revokes)
	}
}

// The provider's page stays open after approve_by: the link ends, and a late approval is revoked.
func TestMandateApproveByWithOpenPage(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m, err := h.newMandate()
	if err != nil {
		t.Fatal(err)
	}
	p.set(func() { p.state = sdk.MandateObservation{State: sdk.MandateRequiresCustomerAction} })
	for range 25 {
		h.checkMandates()
	}
	if got := h.mandate(m.ID); got.Status != sdk.MandateRequiresCustomerAction || got.CheckoutURL == "" {
		t.Fatalf("before approve_by: %+v", got)
	}
	h.sql(`UPDATE mandates SET approve_by = now() - interval '1 hour' WHERE id=$1`, m.ID)
	h.checkMandates()
	if got := h.mandate(m.ID); got.CheckoutURL != "" || got.RevokeRequestedAt == nil {
		t.Fatalf("after approve_by: %+v", got)
	}
	h.sql(`UPDATE mandates SET approve_by = now() - interval '4 days' WHERE id=$1`, m.ID)
	h.checkMandates()
	if got := h.mandate(m.ID); got.Status != sdk.MandateExpired {
		t.Fatalf("%+v", got)
	}
	conn, err := h.e.Registry.Get(h.ctx, h.s, m.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.e.ApplyObservation(h.ctx, conn, sdk.Observation{Kind: sdk.ObsMandate, Mandate: &sdk.MandateObservation{State: sdk.MandateActive, ProviderMandateID: "token_9"},
		MandateRef: &sdk.MandateRef{MandateID: m.ID}}); err != nil {
		t.Fatal(err)
	}
	h.sendMandateOps()
	if got := h.mandate(m.ID); p.revokes != 1 || got.Status != sdk.MandateExpired {
		t.Fatalf("approved after it expired: %d revocations, %+v", p.revokes, got)
	}
}

// An answer that was on its way while the customer approved does not bring the old id back.
func TestMandateStaleAnswer(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m := h.activeMandate(p)
	p.set(func() {
		p.state = sdk.MandateObservation{State: sdk.MandateRequiresCustomerAction, ProviderMandateID: "session_1", NextAction: &sdk.NextAction{Type: sdk.NextActionRedirect}}
	})
	h.checkMandates()
	if got := h.mandate(m); got.ProviderMandateID != "token_1" || got.NextAction != nil {
		t.Fatalf("%+v", got)
	}
}

// A debit that waits for a risk review keeps its window, and is not sent if the mandate was stopped.
func TestMandateDebitAfterReview(t *testing.T) {
	h, p := newMandateHarness(t)
	h.addConn(0, nil)
	m := h.activeMandate(p, func(c *CreateMandateParams) { c.Frequency = "as_presented" }) // two debits today
	h.riskRules(`{"rules":[{"id":"all","when":{"field":"amount","op":"gt","value":1},"action":"review"}]}`)
	for _, paused := range []bool{false, true} {
		o, err := h.e.ExecuteMandate(h.ctx, h.s, m, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_")})
		if err != nil || o.Status != "requires_review" {
			t.Fatalf("%+v %v", o, err)
		}
		if paused {
			if _, err := h.e.PauseMandate(h.ctx, h.s, m); err != nil {
				t.Fatal(err)
			}
		}
		if o, err = h.e.Review(h.ctx, h.s, o.ID, "approve"); err != nil {
			t.Fatal(err)
		}
		if paused {
			if o.Status != "failed" || len(p.debited) != 1 {
				t.Fatalf("debited a paused mandate: %+v", o)
			}
		} else if left := time.Until(o.ExpiresAt.Time); len(p.debited) != 1 || left < 6*24*time.Hour {
			t.Fatalf("the result is awaited for %v, want 7 days", left)
		}
	}
}
