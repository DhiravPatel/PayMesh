package payments

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/ids"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// The failover property test drives real payments through random interleavings of provider
// outcomes, transport faults, webhooks (dropped, duplicated, reordered), status inquiries,
// customer actions, failover dispatches, engine clock jumps (visibility windows, expiry) and
// concurrent deliveries across two or three sandbox connections, with
// allow_parallel_on_unknown off (the default), and checks after every step:
//
//   - TST-FOV-014: never two non-duplicate succeeded attempts; a succeeded payment has exactly
//     one, on its connection; a non-duplicate succeeded attempt implies a succeeded payment.
//   - TST-RTE-009: no new attempt while any other attempt is unknown — more strictly, a new
//     attempt is created only when every other attempt of the payment is failed, expired or
//     cancelled (06 §6.9.2). A trigger installed in the test database checks this inside the
//     inserting transaction, so even an intermediate state can never violate it.
//
// Runs: PAYMESH_TEST_FULL=1 runs 10,000 payments (use -timeout 3h); the default is
// fovPropertyDefaultRuns. PAYMESH_TEST_SEED fixes the base seed (logged on every run); run i
// uses seed base+i, so a failure is reproduced with that seed and PAYMESH_TEST_RUNS=1.

const fovPropertyDefaultRuns = 48

func propertyRuns(t *testing.T) (runs int, seed uint64) {
	runs = fovPropertyDefaultRuns
	if os.Getenv("PAYMESH_TEST_FULL") == "1" {
		runs = 10_000
	}
	if v := os.Getenv("PAYMESH_TEST_RUNS"); v != "" {
		if _, err := fmt.Sscan(v, &runs); err != nil {
			t.Fatalf("PAYMESH_TEST_RUNS: %v", err)
		}
	}
	seed = uint64(time.Now().UnixNano())
	if v := os.Getenv("PAYMESH_TEST_SEED"); v != "" {
		if _, err := fmt.Sscan(v, &seed); err != nil {
			t.Fatalf("PAYMESH_TEST_SEED: %v", err)
		}
	}
	return runs, seed
}

// TST-FOV-014: random interleavings of webhooks, inquiries and timeouts across 2–3
// connections never yield two non-duplicate succeeded attempts (parallel-on-unknown off).
// TST-RTE-009: no failover while any attempt is unknown (same generator, see above).
func TestFOV014RTE009FailoverInterleavings(t *testing.T) {
	runs, seed := propertyRuns(t)
	workers := 4
	if runs < workers {
		workers = runs
	}
	t.Logf("TST-FOV-014/TST-RTE-009: %d runs, %d workers, base seed %d (PAYMESH_TEST_SEED=%d to reproduce)", runs, workers, seed, seed)
	var next atomic.Int64
	st := &propStats{}
	t.Cleanup(func() {
		t.Logf("coverage: %d runs, %d with a failover, %d with an unknown attempt, %d succeeded, %d failed/expired, %d duplicate captures, %d still processing",
			st.runs.Load(), st.failover.Load(), st.unknown.Load(), st.succeeded.Load(), st.failed.Load(), st.dup.Load(), st.open.Load())
	})
	for w := range workers {
		t.Run(fmt.Sprintf("worker%d", w), func(t *testing.T) {
			t.Parallel()
			pw := newPropertyWorld(t)
			pw.stats = st
			for {
				i := next.Add(1) - 1
				if i >= int64(runs) {
					return
				}
				pw.run(seed+uint64(i), int(i))
				if t.Failed() {
					return
				}
			}
		})
	}
}

// propertyWorld is one tenant with three sandbox connections of different provider
// semantics, reused across runs (each run is a new payment).
type propertyWorld struct {
	t      *testing.T
	h      *harness
	fp     *fovProvider
	conns  []string
	offset atomic.Int64 // engine clock offset (ns)
	stats  *propStats
}

// propStats shows that the generator reaches the interesting states.
type propStats struct {
	runs, failover, unknown, succeeded, failed, dup, open atomic.Int64
}

func newPropertyWorld(t *testing.T) *propertyWorld {
	h, fp := newFOVHarness(t)
	pw := &propertyWorld{t: t, h: h, fp: fp}
	h.e.Now = func() time.Time { return time.Now().Add(time.Duration(pw.offset.Load())) }
	pw.conns = []string{
		h.addConn(0, map[string]any{"idempotency": "weak", "webhook_duplicate_rate": 0.3, "webhook_reorder_rate": 0.3, "visibility_delay": "30s"}),
		h.addConn(1, map[string]any{"idempotency": "strong", "webhook_delay": "1s..20s"}),
		h.addConn(2, map[string]any{"idempotency": "none", "webhook_duplicate_rate": 0.5, "visibility_delay": "10s"}),
	}
	// TST-RTE-009 guard: a new attempt only when all others are confirmed non-successes.
	err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `
CREATE FUNCTION pm_test_rte009() RETURNS trigger LANGUAGE plpgsql AS $f$
DECLARE bad text;
BEGIN
  SELECT string_agg(id || '=' || status, ', ') INTO bad FROM payment_attempts
   WHERE payment_id = NEW.payment_id AND id <> NEW.id AND status NOT IN ('failed', 'expired', 'cancelled');
  IF bad IS NOT NULL THEN
    RAISE EXCEPTION 'TST-RTE-009 violated: attempt % of payment % created while % not definitively failed', NEW.id, NEW.payment_id, bad;
  END IF;
  RETURN NEW;
END $f$;
CREATE TRIGGER pm_test_rte009 BEFORE INSERT ON payment_attempts FOR EACH ROW EXECUTE FUNCTION pm_test_rte009();`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return pw
}

// Per-connection provider behaviours (sandbox scenarios, 12 §12.2.2) and transport faults.
var (
	propScenarios = []string{"00", "00", "instant_success", "01", "02", "03", "04", "05", "06", "07", "08", "09", "10", "11",
		"12", "13", "14", "15", "20", "21", "22"}
	propFaults = []string{"", "", "", fovAcceptDrop, fovTimeoutBefore, fov503, fovConnectRefused}
)

type propRun struct {
	pw    *propertyWorld
	r     *rand.Rand
	id    string
	trace []string
	seen  map[string]bool

	sawUnknown bool
}

func (pr *propRun) logf(format string, a ...any) {
	pr.trace = append(pr.trace, fmt.Sprintf(format, a...))
}

func (pr *propRun) fail(format string, a ...any) {
	pr.pw.t.Helper()
	pr.pw.t.Fatalf("%s\ntrace:\n  %s", fmt.Sprintf(format, a...), strings.Join(pr.trace, "\n  "))
}

// ok accepts the errors a step may legitimately return.
func (pr *propRun) ok(step string, err error) {
	pr.pw.t.Helper()
	if err == nil || errors.Is(err, errNoInfo) || errors.Is(err, ErrNotFound) {
		return
	}
	pr.fail("%s: %v", step, err)
}

func (pw *propertyWorld) run(seed uint64, idx int) {
	t, h := pw.t, pw.h
	t.Helper()
	pr := &propRun{pw: pw, r: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), seen: map[string]bool{}}
	pr.logf("run %d seed %d", idx, seed)
	r := pr.r

	// Fresh provider behaviour per run.
	pw.fp.mu.Lock()
	pw.fp.scenario, pw.fp.queue, pw.fp.always = map[string]string{}, map[string][]string{}, map[string]string{}
	pw.fp.mu.Unlock()
	h.e.Health = health.New(health.Config{}, nil)
	h.deliverOff.Store(r.IntN(3) == 0)
	n := 2 + r.IntN(2)
	var exclude []string
	if n == 2 {
		exclude = []string{pw.conns[r.IntN(3)]}
	}
	for _, c := range pw.conns {
		sc := propScenarios[r.IntN(len(propScenarios))]
		pw.fp.force(c, sc)
		f := propFaults[r.IntN(len(propFaults))]
		persistent := r.IntN(4) == 0
		if f != "" {
			pw.fp.fault(c, "create", f, persistent)
		}
		pr.logf("conn %s scenario %s fault %q persistent=%v", c, sc, f, persistent)
	}
	pr.logf("exclude %v, webhooks off=%v", exclude, h.deliverOff.Load())
	method := upi("intent", "")
	switch r.IntN(3) {
	case 1:
		method = upi("collect", "someone@okbank")
	case 2:
		method = card()
	}
	p := CreateParams{Amount: 10_000 + int64(r.IntN(50_000))*100, Currency: "INR", OrderID: ids.New("ord_"), Method: method,
		Confirm: true, ReturnURL: "https://merchant.example/return", Routing: &RoutingOverride{Exclude: exclude}}
	o, err := h.e.Create(h.ctx, h.s, p)
	if ae, isAPI := apierr.As(err); isAPI && ae.Code == "routing_no_eligible_provider" {
		pr.logf("no eligible provider")
		return
	}
	pr.ok("create", err)
	pr.id = o.ID
	pr.check("create")

	steps := 6 + r.IntN(14)
	for s := range steps {
		pr.step(s)
		pr.check(fmt.Sprintf("step %d", s))
	}
	// Quiescence: every pending effect is allowed to land; invariants still hold.
	h.deliverOff.Store(false)
	for range 3 {
		pr.ok("dispatch", pr.dispatch())
		pr.ok("advance", pr.advance(6*time.Minute))
		for _, a := range pr.attempts() {
			pr.ok("inquire", h.e.Inquire(h.ctx, h.s, a.ID, ""))
		}
		pr.check("settle")
	}
	st := pw.stats
	st.runs.Add(1)
	if pr.sawUnknown {
		st.unknown.Add(1)
	}
	atts := pr.attempts()
	if len(atts) > 1 {
		st.failover.Add(1)
	}
	for _, a := range atts {
		if a.DuplicateCapture {
			st.dup.Add(1)
		}
	}
	switch h.get(pr.id).Status {
	case "succeeded":
		st.succeeded.Add(1)
	case "failed", "expired":
		st.failed.Add(1)
	default:
		st.open.Add(1)
	}
}

func (pr *propRun) attempts() []AttemptObject {
	a, err := pr.attemptsErr()
	if err != nil {
		pr.fail("attempts: %v", err)
	}
	return a
}

// attemptsErr is safe to call from the goroutines of concurrent steps.
func (pr *propRun) attemptsErr() ([]AttemptObject, error) {
	return pr.pw.h.e.Attempts(pr.pw.h.ctx, pr.pw.h.s, pr.id)
}

func (pr *propRun) dispatch() error {
	atts, err := pr.attemptsErr()
	if err != nil {
		return err
	}
	for _, a := range atts {
		if a.Status == string(sdk.AttemptInitialized) {
			if err := pr.pw.h.e.SendAttempt(pr.pw.h.ctx, pr.pw.h.s, a.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (pr *propRun) advance(d time.Duration) error {
	_, err := pr.pw.h.sbx.AdvanceClock(pr.pw.h.ctx, pr.pw.h.s.TenantID, d)
	return err
}

// customer acts on the simulated provider payment of an attempt.
func (pr *propRun) customer(attemptID, act string) error {
	h := pr.pw.h
	var sbx string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT coalesce(max(id),'') FROM sandbox_objects WHERE kind='payment' AND data->>'attempt_id'=$1`, attemptID).Scan(&sbx)
	}); err != nil || sbx == "" {
		return err
	}
	_, _ = h.sbx.SimAct(h.ctx, sbx, act) // not every object accepts every action
	return nil
}

// step performs one random event (sometimes two concurrently).
func (pr *propRun) step(s int) {
	h, r := pr.pw.h, pr.r
	one := func(k int) (string, func() error) {
		switch k {
		case 0, 1:
			d := []time.Duration{time.Second, 3 * time.Second, 10 * time.Second, 40 * time.Second, 2 * time.Minute, 6 * time.Minute}[r.IntN(6)]
			return "advance provider clock " + d.String(), func() error { return pr.advance(d) }
		case 2:
			atts := pr.attempts()
			if len(atts) == 0 {
				return "inquire (none)", func() error { return nil }
			}
			a := atts[r.IntN(len(atts))]
			if r.IntN(4) == 0 {
				pr.pw.fp.fault(a.ConnectionID, "status", fovInquiryError, false)
			}
			return "inquire " + a.ID, func() error { return h.e.Inquire(h.ctx, h.s, a.ID, "") }
		case 3:
			return "dispatch", pr.dispatch
		case 4:
			atts := pr.attempts()
			if len(atts) == 0 {
				return "customer (none)", func() error { return nil }
			}
			a := atts[r.IntN(len(atts))]
			act := []string{"approve", "approve", "decline", "abandon"}[r.IntN(4)]
			return "customer " + act + " on " + a.ID, func() error { return pr.customer(a.ID, act) }
		case 5:
			off := !h.deliverOff.Load()
			return fmt.Sprintf("webhooks off=%v", off), func() error { h.deliverOff.Store(off); return nil }
		case 6:
			d := []time.Duration{20 * time.Second, 45 * time.Second, 2 * time.Minute, 20 * time.Minute}[r.IntN(4)]
			return "advance engine clock " + d.String(), func() error { pr.pw.offset.Add(int64(d)); return nil }
		case 7:
			return "expiry job", func() error { return h.e.ExpirePayment(h.ctx, h.s, pr.id) }
		default:
			return "poll", func() error {
				atts, err := pr.attemptsErr()
				if err != nil {
					return err
				}
				for _, a := range atts {
					if !sm.AttemptTerminal(sdk.AttemptState(a.Status)) {
						if err := h.e.Inquire(h.ctx, h.s, a.ID, ""); err != nil && !errors.Is(err, errNoInfo) {
							return err
						}
					}
				}
				return nil
			}
		}
	}
	if r.IntN(4) == 0 { // two events at once (webhook vs inquiry vs dispatch races)
		n1, f1 := one(r.IntN(9))
		n2, f2 := one(r.IntN(9))
		pr.logf("step %d: %s || %s", s, n1, n2)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, f := range []func() error{f1, f2} {
			wg.Add(1)
			go func() { defer wg.Done(); errs[i] = f() }()
		}
		wg.Wait()
		pr.ok(n1, errs[0])
		pr.ok(n2, errs[1])
		return
	}
	name, f := one(r.IntN(9))
	pr.logf("step %d: %s", s, name)
	pr.ok(name, f())
}

// check asserts the invariants on the current state.
func (pr *propRun) check(at string) {
	pr.pw.t.Helper()
	h := pr.pw.h
	o, err := h.e.Get(h.ctx, h.s, pr.id, Expand{})
	if err != nil {
		pr.fail("%s: get: %v", at, err)
	}
	atts := pr.attempts()
	var primary []AttemptObject
	states := make([]string, 0, len(atts))
	for _, a := range atts {
		states = append(states, fmt.Sprintf("%d:%s@%s%s", a.Sequence, a.Status, a.ConnectionID[len(a.ConnectionID)-4:], map[bool]string{true: "(dup)"}[a.DuplicateCapture]))
		if a.Status == string(sdk.AttemptUnknown) {
			pr.sawUnknown = true
		}
		if a.Status == string(sdk.AttemptSucceeded) && !a.DuplicateCapture {
			primary = append(primary, a)
		}
	}
	pr.logf("  %s: payment %s uncertain=%v attempts [%s]", at, o.Status, o.OutcomeUncertain, strings.Join(states, " "))
	if len(primary) > 1 {
		pr.fail("TST-FOV-014 violated at %s: %d non-duplicate succeeded attempts", at, len(primary))
	}
	if o.Status == string(sm.PaymentSucceeded) && (len(primary) != 1 || primary[0].ConnectionID != o.ConnectionID) {
		pr.fail("TST-FOV-014 at %s: succeeded payment on %s without its primary success (%d)", at, o.ConnectionID, len(primary))
	}
	if len(primary) == 1 && o.Status != string(sm.PaymentSucceeded) {
		pr.fail("TST-FOV-014 at %s: attempt %s succeeded but payment is %s", at, primary[0].ID, o.Status)
	}
	// TST-RTE-009 (step granularity; the trigger checks inside each transaction).
	for _, a := range atts {
		if pr.seen[a.ID] {
			continue
		}
		pr.seen[a.ID] = true
		if a.Sequence == 1 {
			continue
		}
		for _, x := range atts {
			if x.Sequence < a.Sequence && (x.Status == string(sdk.AttemptUnknown) || x.Status == string(sdk.AttemptRequestSent)) {
				pr.fail("TST-RTE-009 violated at %s: attempt %d created while attempt %d is %s", at, a.Sequence, x.Sequence, x.Status)
			}
		}
	}
}
