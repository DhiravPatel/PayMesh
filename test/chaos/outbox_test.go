package chaos

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/webhooks"
)

// receiver is a merchant webhook endpoint that verifies signatures and dedupes by event ID,
// as 07 §7.2 asks merchants to do.
type receiver struct {
	t      *testing.T
	srv    *httptest.Server
	delay  time.Duration
	secret atomic.Value // string

	mu      sync.Mutex
	raw     map[string]int // event id -> deliveries received (before dedupe)
	badSig  int
	badBody int
}

func newReceiver(t *testing.T, delay time.Duration) *receiver {
	r := &receiver{t: t, delay: delay, raw: map[string]int{}}
	r.secret.Store("")
	r.srv = httptest.NewServer(http.HandlerFunc(r.handle))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) handle(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var ev struct {
		ID string `json:"id"`
	}
	id := req.Header.Get(webhooks.HeaderEventID)
	sig := webhooks.Verify(req.Header.Get(webhooks.HeaderSignature), req.Header.Get(webhooks.HeaderTimestamp), body,
		[]byte(r.secret.Load().(string)), 5*time.Minute, time.Now())
	r.mu.Lock()
	switch {
	case sig != nil:
		r.badSig++
	case json.Unmarshal(body, &ev) != nil || ev.ID == "" || ev.ID != id:
		r.badBody++
	default:
		// Recorded on receipt: the merchant has processed the event even if PayMesh never
		// learns the response (the worker dies while we sleep below).
		r.raw[id]++
	}
	r.mu.Unlock()
	if sig != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	time.Sleep(r.delay)
	w.WriteHeader(http.StatusOK)
}

// snapshot returns the deduplicated event set and the number of extra (duplicate) deliveries.
func (r *receiver) snapshot() (unique map[string]int, dups, badSig, badBody int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	unique = make(map[string]int, len(r.raw))
	for id, n := range r.raw {
		unique[id] = n
		dups += n - 1
	}
	return unique, dups, r.badSig, r.badBody
}

// expireLeases stands in for waiting out the leases of a worker that was killed: claims on
// jobs (2 min), webhook deliveries (60 s, REQ-WHO-002) and outbox events become claimable now.
// Only called while no worker is running, so it can only release the dead worker's claims.
func expireLeases(db *scratchDB) int64 {
	return db.Exec(`UPDATE jobs SET claimed_until = now() - interval '1 second' WHERE claimed_until > now()`) +
		db.Exec(`UPDATE webhook_deliveries SET claimed_until = now() - interval '1 second' WHERE claimed_until > now()`) +
		db.Exec(`UPDATE outbox_events SET claimed_until = NULL WHERE claimed_until > now()`)
}

// TST-OPS-004: Kill -9 worker during outbox dispatch: events delivered exactly once per
// endpoint per event ID (at-least-once with dedupe).
//
// An api process and a worker process run separately. Two local webhook receivers are
// registered through the API (one slow, so deliveries are in flight when the worker dies).
// For each kill point, a burst of sandbox payments is created (each emits several events, and
// the sandbox ticker — in the worker — settles them), the worker is killed with SIGKILL after
// the kill point's delay and a new worker is started. Afterwards every outbox event ID must
// have reached both receivers at least once, the receivers' dedupe by event ID must yield
// exactly the outbox event set per endpoint (no event lost, none invented), every delivery
// row must be succeeded and signatures must verify.
//
// Default runs fast-forward the dead worker's leases (expireLeases) at the scripted kill points
// instead of waiting for them; a final kill is left to recover on its own and must deliver new
// events within one job lease (+20 s). PAYMESH_TEST_FULL=1 never fast-forwards, uses more
// kill points and larger bursts.
func TestWorkerKillDuringOutboxDispatch(t *testing.T) {
	db := newScratchDB(t)
	c := newCluster(t, db, db.HostPort())
	c.Init()
	api := c.Serve("api", "api", strings.TrimPrefix(c.baseURL, "http://"))
	worker := c.Serve("worker-0", "worker", "")
	a := newAPI(api.URL(), c.SecretKey)

	recvs := []*receiver{newReceiver(t, 400*time.Millisecond), newReceiver(t, 0)}
	endpoints := make([]string, len(recvs))
	for i, r := range recvs {
		var ep struct {
			ID     string `json:"id"`
			Secret string `json:"secret"`
		}
		if _, err := a.Do(http.MethodPost, "/v1/admin/webhook_endpoints",
			map[string]any{"url": r.srv.URL + "/hooks", "events": []string{"*"}}, &ep); err != nil {
			t.Fatal(err)
		}
		if ep.Secret == "" {
			t.Fatal("endpoint created without a signing secret")
		}
		r.secret.Store(ep.Secret)
		endpoints[i] = ep.ID
	}

	// Kill points are conditions observed in the database (polled every 5 ms), so each run
	// kills the worker in the same phase regardless of machine speed.
	pumpsClaimed := `SELECT count(*) FROM jobs WHERE kind IN ('webhooks.dispatch','webhooks.deliver') AND claimed_until > now()`
	type killPoint struct {
		name string
		cond string // SQL returning a count; the worker is killed once it is > 0
	}
	points := []killPoint{
		{"outbox dispatch running with undispatched events",
			`SELECT count(*) FROM outbox_events WHERE dispatched_at IS NULL AND (` + pumpsClaimed + `) = 2`},
		{"deliveries in flight to the slow endpoint",
			`SELECT count(*) FROM webhook_deliveries WHERE endpoint_id = '` + endpoints[0] + `' AND claimed_until > now()`},
		{"settlement events (payment.succeeded) being delivered",
			`SELECT count(*) FROM webhook_deliveries d JOIN outbox_events e ON e.id = d.event_id
				WHERE e.type = 'payment.succeeded' AND d.claimed_until > now()`},
	}
	perBurst := 8
	if fullRun() {
		points = append(points,
			killPoint{"pumps just claimed after a restart", pumpsClaimed},
			killPoint{"first delivery attempts recorded", `SELECT count(*) FROM webhook_delivery_attempts`})
		perBurst = 25
	}
	created := 0
	killedInFlight := int64(0)
	for i, kp := range points {
		var wg sync.WaitGroup
		var fails atomic.Int64
		sem := make(chan struct{}, 6) // below the pool size (see TestConcurrentCreatesBeyondPoolSize)
		for j := 0; j < perBurst; j++ {
			wg.Add(1)
			go func(j int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				amount := int64(100_00 + j*100) // ...00: success after the collect is approved
				if j%4 == 3 {
					amount++ // ...01: declined (a payment.failed event)
				}
				if _, _, err := a.CreatePayment(amount, "", ""); err != nil {
					fails.Add(1)
					t.Logf("create: %v", err)
				}
			}(j)
		}
		// Generous: on a loaded machine the restarted worker and the sandbox approvals are slow.
		reach := 90 * time.Second
		if fullRun() {
			reach = 3 * time.Minute // the previous worker's leases expire on their own
		}
		deadline := time.Now().Add(reach)
		for db.Int(kp.cond) == 0 {
			if time.Now().After(deadline) {
				wg.Wait()
				t.Fatalf("kill point %q not reached within %s", kp.name, reach)
			}
			time.Sleep(5 * time.Millisecond)
		}
		worker.Kill()
		wg.Wait()
		if fails.Load() > 0 {
			t.Fatalf("kill point %q: %d payment creations failed (the api process does not depend on the worker)", kp.name, fails.Load())
		}
		created += perBurst
		inflight := db.Int(`SELECT count(*) FROM webhook_deliveries WHERE claimed_until > now()`)
		killedInFlight += inflight
		pending := db.Int(`SELECT count(*) FROM outbox_events WHERE dispatched_at IS NULL`)
		released := int64(0)
		if !fullRun() {
			released = expireLeases(db)
		}
		t.Logf("kill %d (%s): worker killed with %d deliveries in flight, %d events undispatched; %d leases fast-forwarded",
			i+1, kp.name, inflight, pending, released)
		worker = c.Serve(fmt.Sprintf("worker-%d", i+1), "worker", "")
	}
	if killedInFlight == 0 {
		t.Fatal("no kill point hit a delivery in flight")
	}

	// Recovery without help: kill -9 while the pumps are claimed, restart at once and measure
	// how long until a new event reaches the receivers. The dead worker's claims must expire
	// within one job lease (internal/jobs DefaultLease) — with the former 2-minute lease
	// delivery stalled for 2 minutes, past REQ-WHO-002's 60 s.
	deadline := time.Now().Add(30 * time.Second)
	for db.Int(pumpsClaimed) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("pumps not claimed within 30 s")
		}
		time.Sleep(5 * time.Millisecond)
	}
	worker.Kill()
	killedAt := time.Now()
	c.Serve("worker-recovered", "worker", "")
	fresh, _, err := a.CreatePayment(100_00, "", "")
	if err != nil {
		t.Fatal(err)
	}
	created++
	eventually(t, 4*time.Minute, 200*time.Millisecond, "delivery after an unassisted restart", func() (bool, string) {
		ids := db.Strings(`SELECT id FROM outbox_events WHERE object_id = $1`, fresh.ID)
		got, _, _, _ := recvs[1].snapshot()
		for _, id := range ids {
			if got[id] > 0 {
				return true, ""
			}
		}
		return false, fmt.Sprintf("%d events of %s not delivered yet", len(ids), fresh.ID)
	})
	recovery := time.Since(killedAt)
	t.Logf("unassisted recovery: first new event delivered %s after kill -9", recovery.Round(100*time.Millisecond))
	// The slack covers restarting the worker, creating the payment and the pump cadence on a
	// loaded machine; the former 2-minute lease alone exceeds the budget.
	if budget := jobs.DefaultLease + 45*time.Second; recovery > budget {
		t.Errorf("delivery resumed %s after kill -9 of the worker; the dead worker's leases should expire within %s",
			recovery.Round(time.Second), budget)
	}

	// Let everything settle: payments reach a final state (their events are emitted), every
	// event is dispatched and every delivery succeeded.
	wait := 90 * time.Second
	if fullRun() {
		wait = 6 * time.Minute // job lease + delivery lease (60 s) + retry backoff, per kill
	}
	start := time.Now()
	eventually(t, wait, 500*time.Millisecond, "all events delivered", func() (bool, string) {
		open := db.Int(`SELECT count(*) FROM payments WHERE status IN ('created','requires_customer_action','processing')`)
		undispatched := db.Int(`SELECT count(*) FROM outbox_events WHERE dispatched_at IS NULL`)
		notDone := db.Int(`SELECT count(*) FROM webhook_deliveries WHERE status <> 'succeeded'`)
		events := db.Int(`SELECT count(*) FROM outbox_events`)
		missing := 0
		for _, r := range recvs {
			u, _, _, _ := r.snapshot()
			missing += int(events) - len(u)
		}
		return open == 0 && undispatched == 0 && notDone == 0 && missing == 0,
			fmt.Sprintf("open payments %d, undispatched events %d, unfinished deliveries %d, missing at receivers %d",
				open, undispatched, notDone, missing)
	})
	t.Logf("settled %s after the last restart", time.Since(start).Round(time.Second))

	if n := db.Int(`SELECT count(*) FROM payments`); n != int64(created) {
		t.Fatalf("payments: %d, created %d", n, created)
	}
	want := db.Strings(`SELECT id FROM outbox_events ORDER BY id`)
	if len(want) < created*2 {
		t.Fatalf("only %d events for %d payments", len(want), created)
	}
	for i, r := range recvs {
		got, dups, badSig, badBody := r.snapshot()
		if badSig > 0 || badBody > 0 {
			t.Errorf("endpoint %d: %d deliveries with a bad signature, %d with a malformed body", i, badSig, badBody)
		}
		var lost, extra []string
		for _, id := range want {
			if got[id] == 0 {
				lost = append(lost, id)
			}
		}
		wantSet := make(map[string]bool, len(want))
		for _, id := range want {
			wantSet[id] = true
		}
		for id := range got {
			if !wantSet[id] {
				extra = append(extra, id)
			}
		}
		sort.Strings(extra)
		if len(lost) > 0 || len(extra) > 0 {
			t.Errorf("endpoint %d: %d events lost %v, %d unknown events %v", i, len(lost), lost, len(extra), extra)
		}
		// Exactly one delivery row per endpoint per event, recorded as succeeded.
		rows := db.Int(`SELECT count(*) FROM webhook_deliveries WHERE endpoint_id = $1 AND status = 'succeeded'`, endpoints[i])
		if rows != int64(len(want)) {
			t.Errorf("endpoint %d: %d succeeded delivery rows for %d events", i, rows, len(want))
		}
		t.Logf("endpoint %d: %d events, each delivered at least once; %d duplicate deliveries removed by dedupe", i, len(want), dups)
	}
	if d := db.Int(`SELECT count(*) FROM (SELECT endpoint_id, event_id FROM webhook_deliveries GROUP BY 1, 2 HAVING count(*) > 1) x`); d > 0 {
		t.Errorf("%d (endpoint, event) pairs have more than one delivery row", d)
	}
	verifyInvariants(t, c)
}
