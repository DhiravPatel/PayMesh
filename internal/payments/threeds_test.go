package payments

// 3-D Secure re-attempt after an authentication_required soft decline (05 failure-code table
// "Retry same provider with 3DS"; 06 §6.9.5 "Retry on same provider with 3DS — not a failover";
// 10 §10.3 "Soft declines"; Appendix A DT-CRT-007489; sandbox magic 17, 12 §12.2.2).

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/tenant"
)

const amountAuthRequired = 250017 // sandbox magic 17

// tdsProvider wraps fovProvider: it records RequestThreeDS of every create, can hide the
// connection's ThreeDS capability, can make a connection ignore the 3DS request (the issuer
// soft-declines again), can soft-decline mandate executions, and can crash the process right
// after the n-th create call.
type tdsProvider struct {
	*fovProvider

	mu            sync.Mutex
	creates       []tdsCall
	noThreeDS     map[string]bool // connection → capabilities without Payment.ThreeDS
	ignoreThreeDS map[string]bool // connection → the sandbox does not see RequestThreeDS
	execDecline   map[string]bool // connection → mandate executions soft-decline authentication_required
	crashAfter    int             // panic(errCrash) right after this create call (1-based); 0 = never
}

type tdsCall struct {
	conn    string
	threeDS bool
}

func (p *tdsProvider) Capabilities(ctx context.Context, conn sdk.Connection) (sdk.Capabilities, error) {
	c, err := p.fovProvider.Capabilities(ctx, conn)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.noThreeDS[conn.ID] {
		c.Payment.ThreeDS = false
	}
	return c, err
}

func (p *tdsProvider) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	p.mu.Lock()
	p.creates = append(p.creates, tdsCall{conn: conn.ID, threeDS: req.RequestThreeDS})
	crash := p.crashAfter == len(p.creates)
	if p.ignoreThreeDS[conn.ID] {
		req.RequestThreeDS = false
	}
	p.mu.Unlock()
	obs, err := p.fovProvider.CreatePayment(ctx, conn, req)
	if crash {
		panic(errCrash)
	}
	return obs, err
}

func (p *tdsProvider) ExecuteMandate(ctx context.Context, conn sdk.Connection, req sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	p.mu.Lock()
	decline := p.execDecline[conn.ID]
	p.mu.Unlock()
	if decline {
		p.take(conn.ID, "execute")
		return sdk.PaymentObservation{State: sdk.AttemptFailed, ProviderStatusRaw: "declined",
			Failure:    sdk.NewFailure(sdk.FailAuthenticationRequired, "soft_decline", "authentication required"),
			ObservedAt: time.Now(), Source: sdk.SourceSyncResponse}, nil
	}
	return p.fovProvider.ExecuteMandate(ctx, conn, req)
}

// calls returns the RequestThreeDS flags of the creates sent to conn, in order.
func (p *tdsProvider) calls(conn string) []bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []bool
	for _, c := range p.creates {
		if c.conn == conn {
			out = append(out, c.threeDS)
		}
	}
	return out
}

func newTDSHarness(t *testing.T) (*harness, *tdsProvider) {
	t.Helper()
	h := newHarness(t)
	tp := &tdsProvider{fovProvider: newFOVProvider(h.sbx), noThreeDS: map[string]bool{}, ignoreThreeDS: map[string]bool{},
		execDecline: map[string]bool{}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		log = slog.New(slog.NewTextHandler(&fovLogWriter{t}, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}
	reg, err := registry.New(h.d, h.v, append(all.Providers(), sdk.Provider(tp)), "http://localhost:8080", true, log)
	if err != nil {
		t.Fatal(err)
	}
	h.reg = reg
	facts := &risk.PGFacts{DB: h.d, Pepper: []byte("test-pepper-0123456789abcdef")}
	h.e = New(h.d, h.v, reg, health.New(health.Config{}, nil), &risk.Engine{Facts: facts}, facts,
		&tenant.Cache{DB: h.d, TTL: time.Second}, "http://localhost:8080", []byte("page-token-key-0123456789abcdef"), log)
	h.e.CreateDeadline, h.e.InquiryDeadline = 5*time.Second, 3*time.Second
	return h, tp
}

func wantFlags(t *testing.T, what string, got []bool, want ...bool) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: RequestThreeDS per create %v, want %v", what, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: RequestThreeDS per create %v, want %v", what, got, want)
		}
	}
}

// latestSbxObject is the sandbox object of the payment's latest attempt.
func (h *harness) latestSbxObject(paymentID string) string {
	h.t.Helper()
	var id string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT o.id FROM sandbox_objects o JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
			WHERE a.payment_id=$1 AND o.kind='payment' ORDER BY a.sequence DESC, o.created_at DESC LIMIT 1`, paymentID).Scan(&id)
	}); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// wantSoftDeclineThenThreeDS checks the shape every successful re-attempt has: attempt 1 failed
// with authentication_required, attempt 2 on the same connection with 3DS requested, recorded
// as a re-attempt and not as a failover.
func wantSoftDeclineThenThreeDS(t *testing.T, atts []AttemptObject, conn string) {
	t.Helper()
	if len(atts) < 2 {
		t.Fatalf("attempts %+v, want a 3DS re-attempt", atts)
	}
	a1, a2 := atts[0], atts[1]
	if a1.Status != "failed" || a1.FailureCode != string(sdk.FailAuthenticationRequired) || a1.ThreeDSRequested || a1.ReattemptReason != "" {
		t.Fatalf("attempt 1: %+v", a1)
	}
	if a1.ConnectionID != conn || a2.ConnectionID != conn {
		t.Fatalf("attempts on %s then %s, want both on %s", a1.ConnectionID, a2.ConnectionID, conn)
	}
	if !a2.ThreeDSRequested || a2.ReattemptReason != reattemptAuthenticationRequired || a2.FailoverReason != "" || a2.Sequence != 2 {
		t.Fatalf("attempt 2 is not a 3DS re-attempt: %+v", a2)
	}
	if a2.RoutingDecisionID != a1.RoutingDecisionID {
		t.Fatalf("the re-attempt has its own routing decision %s (want %s)", a2.RoutingDecisionID, a1.RoutingDecisionID)
	}
}

// DT-CRT-007489 / magic 17: A soft-declines with authentication_required; PayMesh re-attempts on A
// with RequestThreeDS; the customer completes the challenge; B is never called. It is not a
// failover: no payment.attempt_failed, no failover_reason, the routing counter of A counts the
// payment once.
func TestThreeDSReattemptAfterSoftDecline(t *testing.T) {
	h, tp := newTDSHarness(t)
	a, b := h.addConn(0, nil), h.addConn(1, nil)
	o := h.create(amountAuthRequired, card())
	wantStatus(t, o, "requires_customer_action")
	if o.NextAction == nil || o.NextAction.Type != sdk.NextActionRedirect || !fovContains(o.NextAction.Redirect.URL, "/sandbox/3ds/") {
		t.Fatalf("next action %+v, want the 3DS challenge redirect", o.NextAction)
	}
	atts := h.attempts(o.ID)
	if len(atts) != 2 {
		t.Fatalf("attempts %d, want 2", len(atts))
	}
	wantSoftDeclineThenThreeDS(t, atts, a)
	if atts[1].Status != "requires_action" {
		t.Fatalf("attempt 2 %s", atts[1].Status)
	}
	wantFlags(t, "A", tp.calls(a), false, true)
	wantFlags(t, "B", tp.calls(b))
	if n := h.num(`SELECT coalesce(sum(count),0)::int FROM routing_currency_counters WHERE connection_id=$1`, a); n != 1 {
		t.Fatalf("routing counter of A = %d, want 1 (a re-attempt is the same payment)", n)
	}
	if n := h.num(`SELECT count(*) FROM payment_attempts WHERE payment_id=$1 AND failover_reason IS NOT NULL`, o.ID); n != 0 {
		t.Fatalf("%d attempts recorded as failovers", n)
	}
	if _, err := h.sbx.SimAct(h.ctx, h.latestSbxObject(o.ID), "approve"); err != nil {
		t.Fatal(err)
	}
	h.advance(5 * time.Second)
	o = h.get(o.ID)
	wantStatus(t, o, "succeeded")
	if o.ConnectionID != a {
		t.Fatalf("succeeded on %s, want %s", o.ConnectionID, a)
	}
	evs := h.events(o.ID)
	want := []string{"payment.created", "payment.requires_action", "payment.succeeded"}
	if len(evs) != len(want) {
		t.Fatalf("events %v, want %v (no payment.attempt_failed: not a failover)", evs, want)
	}
	for i := range want {
		if evs[i] != want[i] {
			t.Fatalf("events %v, want %v", evs, want)
		}
	}
	fovWantCalls(t, tp.fovProvider, b, "create", 0)
}

// At most one 3DS re-attempt per payment: when the issuer soft-declines the 3DS re-attempt too,
// the failure goes through the failover procedure; with authentication_required made
// failover-eligible by policy, B's own soft decline is not re-attempted again.
func TestThreeDSReattemptOnlyOnce(t *testing.T) {
	t.Run("single connection", func(t *testing.T) {
		h, tp := newTDSHarness(t)
		a := h.addConn(0, nil)
		tp.ignoreThreeDS[a] = true
		o := h.create(amountAuthRequired, card())
		wantStatus(t, o, "failed")
		if o.FailureCode != string(sdk.FailAuthenticationRequired) {
			t.Fatalf("failure %s", o.FailureCode)
		}
		atts := h.attempts(o.ID)
		if len(atts) != 2 {
			t.Fatalf("attempts %d, want 2", len(atts))
		}
		wantSoftDeclineThenThreeDS(t, atts, a)
		wantFlags(t, "A", tp.calls(a), false, true)
		if contains2(h.events(o.ID), "payment.attempt_failed") {
			t.Fatalf("events %v", h.events(o.ID))
		}
	})
	t.Run("not again after a failover", func(t *testing.T) {
		h, tp := newTDSHarness(t)
		a, b := h.addConn(0, nil), h.addConn(1, nil)
		tp.ignoreThreeDS[a] = true
		h.fovPolicy(fovPriorityPolicy(map[string]any{"on_codes": []string{string(sdk.FailAuthenticationRequired)}}, 3, a, b))
		o := h.create(amountAuthRequired, card())
		h.fovDispatch(o.ID)
		o = h.get(o.ID)
		wantStatus(t, o, "failed")
		atts := h.attempts(o.ID)
		fovWantAttempts(t, atts, a, a, b)
		wantSoftDeclineThenThreeDS(t, atts, a)
		if atts[2].FailoverReason == "" || atts[2].ThreeDSRequested || atts[2].ReattemptReason != "" ||
			atts[2].FailureCode != string(sdk.FailAuthenticationRequired) {
			t.Fatalf("attempt 3: %+v", atts[2])
		}
		wantFlags(t, "A", tp.calls(a), false, true)
		wantFlags(t, "B", tp.calls(b), false)
	})
}

// The 3DS re-attempt is not a failover: with max_attempts 2 it does not use up the budget, so
// when the re-attempt itself fails before reaching A (connect refused) the normal failover to B
// still happens; that failover is the only payment.attempt_failed.
func TestThreeDSReattemptNotAFailover(t *testing.T) {
	h, tp := newTDSHarness(t)
	a, b := h.addConn(0, nil), h.addConn(1, nil)
	tp.force(b, "instant_success")
	tp.fault(a, "create", "", false)                // 1st create on A: the soft decline
	tp.fault(a, "create", fovConnectRefused, false) // 2nd (the 3DS re-attempt): never reaches A
	h.fovPolicy(fovPriorityPolicy(nil, 2, a, b))
	o := h.create(amountAuthRequired, card())
	h.fovDispatch(o.ID)
	o = h.get(o.ID)
	wantStatus(t, o, "succeeded")
	atts := h.attempts(o.ID)
	fovWantAttempts(t, atts, a, a, b)
	wantSoftDeclineThenThreeDS(t, atts, a)
	if atts[1].Status != "failed" || atts[1].ReachedProvider != "no" {
		t.Fatalf("attempt 2: %+v", atts[1])
	}
	if atts[2].FailoverReason == "" || atts[2].ReattemptReason != "" || atts[2].ThreeDSRequested || atts[2].Status != "succeeded" {
		t.Fatalf("attempt 3 is not a plain failover: %+v", atts[2])
	}
	if n := count(h.events(o.ID), "payment.attempt_failed"); n != 1 {
		t.Fatalf("payment.attempt_failed %d times, want 1 (the failover only): %v", n, h.events(o.ID))
	}
	if n := h.num(`SELECT count(*) FROM payment_attempts WHERE payment_id=$1 AND failover_reason IS NOT NULL`, o.ID); n != 1 {
		t.Fatalf("%d failover attempts, want 1", n)
	}
	wantFlags(t, "B", tp.calls(b), false)
}

// Without the capability (or on a connection that cannot honour RequestThreeDS) the decline is
// final exactly as before: one attempt, payment failed with authentication_required, no failover
// (the code is not failover-eligible by default).
func TestThreeDSReattemptNeedsCapability(t *testing.T) {
	h, tp := newTDSHarness(t)
	a, b := h.addConn(0, nil), h.addConn(1, nil)
	tp.noThreeDS[a] = true
	o := h.create(amountAuthRequired, card())
	wantStatus(t, o, "failed")
	if o.FailureCode != string(sdk.FailAuthenticationRequired) {
		t.Fatalf("failure %s", o.FailureCode)
	}
	fovWantAttempts(t, h.attempts(o.ID), a)
	wantFlags(t, "A", tp.calls(a), false)
	wantFlags(t, "B", tp.calls(b))
}

// Off-session payments never get a customer challenge: a saved card (charged server to server)
// and a card mandate execution keep the soft decline as their result.
func TestThreeDSReattemptSkippedOffSession(t *testing.T) {
	t.Run("saved card", func(t *testing.T) {
		h, tp := newTDSHarness(t)
		a := h.addConn(0, nil)
		cus := h.fovCustomer()
		var tok string
		if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
			var err error
			tok, err = h.e.Customers.SaveToken(h.ctx, tx, h.s, cus, a, sdk.MethodCard, &sdk.SavedToken{Token: "sbx_tok_x",
				Portable: false, Display: sdk.TokenDisplay{Brand: "visa", Last4: "4242"}})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		o := h.create(amountAuthRequired, &sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{Token: tok}},
			func(p *CreateParams) { p.Customer = &CustomerParams{ID: cus} })
		wantStatus(t, o, "failed")
		if o.FailureCode != string(sdk.FailAuthenticationRequired) {
			t.Fatalf("failure %s", o.FailureCode)
		}
		fovWantAttempts(t, h.attempts(o.ID), a)
		wantFlags(t, "A", tp.calls(a), false)
	})
	t.Run("mandate execution", func(t *testing.T) {
		h, tp := newTDSHarness(t)
		a := h.addConn(0, nil)
		m := h.activeCardMandate(a)
		tp.execDecline[a] = true
		p, err := h.e.ExecuteMandate(h.ctx, h.s, m, ExecuteParams{Amount: 25000, OrderID: ids.New("ord_")})
		if err != nil {
			t.Fatal(err)
		}
		p = h.get(p.ID)
		wantStatus(t, p, "failed")
		if p.FailureCode != string(sdk.FailAuthenticationRequired) {
			t.Fatalf("failure %s", p.FailureCode)
		}
		atts := h.attempts(p.ID)
		if len(atts) != 1 || atts[0].ThreeDSRequested {
			t.Fatalf("attempts %+v", atts)
		}
		fovWantCalls(t, tp.fovProvider, a, "execute", 1)
		wantFlags(t, "A", tp.calls(a))
	})
}

// activeCardMandate sets up an active card mandate on conn.
func (h *harness) activeCardMandate(conn string) string {
	h.t.Helper()
	m, err := h.e.CreateMandate(h.ctx, h.s, CreateMandateParams{CustomerID: h.fovCustomer(),
		Method: *card(), AmountRule: "max", MaxAmount: 500000, Currency: "INR",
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

// The re-attempt needs the same time before expiry a failover needs (cards: 60 s, 06 §6.9.3
// step 6): with 30 s left the soft decline is final.
func TestThreeDSReattemptRespectsExpiry(t *testing.T) {
	h, tp := newTDSHarness(t)
	a := h.addConn(0, nil)
	o := h.create(amountAuthRequired, card(), func(p *CreateParams) { p.Confirm = false })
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
	fovWantAttempts(t, h.attempts(o.ID), a)
	wantFlags(t, "A", tp.calls(a), false)
}

// 03 §3.9 crash windows around the re-attempt: recovery sends the 3DS re-attempt exactly once
// and never resends either create.
func TestThreeDSReattemptCrashRecovery(t *testing.T) {
	// The re-attempt and its operation committed; the process died before marking it sent.
	// Recovery dispatches it with the original operation: two provider payments in total.
	t.Run("between the two attempts", func(t *testing.T) {
		h, tp := newTDSHarness(t)
		a := h.addConn(0, nil)
		restart := h.failCommitWhen("operations", `NEW.status = 'sent' AND EXISTS (SELECT 1 FROM payment_attempts x
			WHERE x.id = NEW.target_id AND x.three_ds_requested)`)
		p := h.createParams(amountAuthRequired, card())
		_, _ = h.e.Create(h.ctx, h.s, p) // dies sending the re-attempt
		id := h.paymentID(p.OrderID)
		atts := h.attempts(id)
		if len(atts) != 2 || atts[1].Status != string(sdk.AttemptInitialized) {
			t.Fatalf("after the crash: %+v", atts)
		}
		wantSoftDeclineThenThreeDS(t, atts, a)
		if ops := h.opStatuses(atts[1].ID); len(ops) != 1 || ops[0] != opPending {
			t.Fatalf("re-attempt operations %v", ops)
		}
		wantFlags(t, "A before recovery", tp.calls(a), false)
		restart()
		h.later(2 * time.Minute)
		h.restart()
		o := h.get(id)
		wantStatus(t, o, "requires_customer_action")
		wantFlags(t, "A after recovery", tp.calls(a), false, true)
		h.later(30 * time.Minute)
		h.restart() // idempotent
		wantFlags(t, "A after a second recovery", tp.calls(a), false, true)
		if n := h.providerPayments(id); n != 2 {
			t.Fatalf("provider payments %d, want 2", n)
		}
		if n := len(h.attempts(id)); n != 2 {
			t.Fatalf("attempts %d, want 2", n)
		}
	})

	// The soft decline happened at the provider but the process died before reading it.
	// Recovery makes the attempt unknown, the inquiry finds the soft decline, and the 3DS
	// re-attempt is sent once; the first create is never resent.
	t.Run("soft decline response lost", func(t *testing.T) {
		h, tp := newTDSHarness(t)
		a := h.addConn(0, nil)
		h.deliverOff.Store(true)
		tp.crashAfter = 1
		p := h.createParams(amountAuthRequired, card())
		if !crashed(func() { _, _ = h.e.Create(h.ctx, h.s, p) }) {
			t.Fatal("create survived the crash")
		}
		id := h.paymentID(p.OrderID)
		if atts := h.attempts(id); len(atts) != 1 || atts[0].Status != string(sdk.AttemptRequestSent) {
			t.Fatalf("after the crash: %+v", atts)
		}
		h.later(10 * time.Minute)
		h.restart()
		o := h.get(id)
		wantStatus(t, o, "requires_customer_action")
		atts := h.attempts(id)
		if len(atts) != 2 {
			t.Fatalf("attempts %d, want 2", len(atts))
		}
		wantSoftDeclineThenThreeDS(t, atts, a)
		wantFlags(t, "A", tp.calls(a), false, true)
		h.later(40 * time.Minute)
		h.restart()
		wantFlags(t, "A after a second recovery", tp.calls(a), false, true)
		if n := h.providerPayments(id); n != 2 {
			t.Fatalf("provider payments %d, want 2", n)
		}
	})
}

// threeDSReattemptBlocked: every guard on its own (06 §6.9.5 with the 06 §6.9.3 constraints).
func TestThreeDSReattemptBlocked(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	base := func() threeDSInput {
		p := &Payment{ID: "pay_1", Method: card(), ExpiresAt: now.Add(time.Hour), AttemptCount: 1}
		a := &Attempt{ID: "att_1", Status: sdk.AttemptFailed, FailureCode: string(sdk.FailAuthenticationRequired)}
		return threeDSInput{Payment: p, Attempt: a, Attempts: []*Attempt{a}, ConnUsable: true, CanRequestThreeDS: true, Now: now}
	}
	if why := threeDSReattemptBlocked(base()); why != "" {
		t.Fatalf("the base case is blocked: %s", why)
	}
	emiCard := base()
	emiCard.Payment.Method = &sdk.PaymentMethod{Type: sdk.MethodEMI, EMI: &sdk.EMIMethod{Kind: "card"}}
	if why := threeDSReattemptBlocked(emiCard); why != "" {
		t.Fatalf("EMI on a card (Appendix A emi_card) is blocked: %s", why)
	}
	shown := base()
	shown.Attempt.ReachedCustomer, shown.Interactive = true, true
	if why := threeDSReattemptBlocked(shown); why != "" {
		t.Fatalf("customer reached in an open checkout session is blocked: %s", why)
	}
	cases := map[string]func(*threeDSInput){
		"not_authentication_required":   func(in *threeDSInput) { in.Attempt.FailureCode = string(sdk.FailInsufficientFunds) },
		"not_authentication_required#2": func(in *threeDSInput) { in.Attempt.Status = sdk.AttemptExpired },
		"not_a_card_payment":            func(in *threeDSInput) { in.Payment.Method = upi("intent", "") },
		"not_a_card_payment#2": func(in *threeDSInput) {
			in.Payment.Method = &sdk.PaymentMethod{Type: sdk.MethodEMI, EMI: &sdk.EMIMethod{Kind: "cardless"}}
		},
		"modification_in_progress":      func(in *threeDSInput) { in.Mode = modeExpiry },
		"cancellation_requested":        func(in *threeDSInput) { in.Payment.CancellationReason = "requested_by_customer" },
		"mandate_execution_off_session": func(in *threeDSInput) { in.Payment.MandateRole = "execution" },
		"saved_method_off_session":      func(in *threeDSInput) { in.Payment.TokenID = "tok_1" },
		"three_ds_already_requested":    func(in *threeDSInput) { in.Attempt.ThreeDSRequested = true },
		"three_ds_already_requested#2": func(in *threeDSInput) {
			in.Attempts = append(in.Attempts, &Attempt{ReattemptReason: "authentication_required"})
		},
		"other_attempt_uncertain":                      func(in *threeDSInput) { in.OtherUncertain = true },
		"insufficient_time_before_expiry":              func(in *threeDSInput) { in.Payment.ExpiresAt = now.Add(59 * time.Second) },
		"customer_action_shown_no_interactive_session": func(in *threeDSInput) { in.Attempt.ReachedCustomer = true },
		"connection_not_usable":                        func(in *threeDSInput) { in.ConnUsable = false },
		"connection_cannot_request_three_ds":           func(in *threeDSInput) { in.CanRequestThreeDS = false },
	}
	for name, mut := range cases {
		in := base()
		mut(&in)
		want := name
		if i := len(want) - 2; i > 0 && want[i] == '#' {
			want = want[:i]
		}
		if got := threeDSReattemptBlocked(in); got != want {
			t.Errorf("%s: blocked by %q", name, got)
		}
	}
	p := &Payment{AttemptCount: 3}
	if n := failoverAttemptCount(p, []*Attempt{{}, {ReattemptReason: "authentication_required"}, {FailoverReason: "x"}}); n != 2 {
		t.Fatalf("failover budget sees %d attempts, want 2", n)
	}
}
