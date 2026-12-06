package chaos

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TST-OPS-005: PostgreSQL primary failover: unknown attempts created during failover are
// resolved.
//
// A primary failover, as the application sees it, is every connection dropped at once and
// new connections refused until the new primary accepts them. The fault proxy between
// PayMesh (`paymesh sandbox start`: init + api + worker in one development process) and
// PostgreSQL does exactly that. A slow simulated provider (1 s per call) keeps provider calls
// in flight when the cut happens, and the payments use the sandbox's timeout magic values:
// ...06 / ...07 (provider accepted, response lost → unknown, resolved by status inquiry) and
// ...00 (success after the collect is approved). After the outage every attempt must reach a
// final state (none left initialized / request_sent / unknown), every operation must be
// completed, every payment the API acknowledged must exist, and `paymesh verify invariants`
// must pass (in particular: at most one succeeded attempt per payment).
//
// Operations that were sent when the connection dropped are recovered by operations.recover
// once they are older than 5 minutes (internal/payments recoverSent). Default runs move
// those operations' timestamps back by that threshold (the only time travel in this test);
// PAYMESH_TEST_FULL=1 waits for the real threshold and uses a longer outage.
func TestDatabaseFailoverResolvesUnknownAttempts(t *testing.T) {
	db := newScratchDB(t)
	px, err := NewProxy(db.HostPort())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = px.Close() })
	c := newCluster(t, db, px.Addr())
	c.extraEnv = append(c.extraEnv, "PAYMESH_INIT_ADMIN_PASSWORD="+adminPass)
	sbx := c.Start("sandbox", strings.TrimPrefix(c.baseURL, "http://"), "sandbox", "start", "--admin-email", adminEmail)
	sbx.WaitReady(t, 90*time.Second)
	c.parseInit(sbx.Log())
	if c.SecretKey == "" || c.ConnectionID == "" {
		t.Fatalf("sandbox start printed no test key / sandbox connection:\n%s", sbx.Log())
	}
	a := newAPI(sbx.URL(), c.SecretKey)
	a.hc.Timeout = 30 * time.Second
	a.SetSandboxProfile(t, c.ConnectionID, map[string]any{"latency_p50": "1s", "latency_p99": "1s"})
	// The simulated provider keeps its state in the PayMesh database, so its calls fail during
	// the outage too and the connection's breaker reacts as specified (06 §6.7: open 30 s, then
	// half-open admitting 5 % of traffic until 5 successes), refusing creations with
	// routing_no_eligible_provider for a while after the database is back. That is the
	// breaker's own behaviour; the audited operator override pins it closed here so that every
	// creation after the outage reaches the provider and journal recovery is what is tested.
	if _, err := a.Do(http.MethodPost, "/v1/admin/connections/"+c.ConnectionID+"/health/override",
		map[string]any{"method": "upi", "state": "forced_closed"}, nil); err != nil {
		t.Fatalf("pin the sandbox breaker closed: %v", err)
	}

	outage := 4 * time.Second
	if fullRun() {
		outage = 20 * time.Second
	}
	suffixes := []int64{6, 7, 0, 6}
	// phase 0: before the cut; 1: from the cut until 5 s after a creation started after the
	// restore succeeded (requests in flight across the restore may still fail); 2: afterwards.
	var phase atomic.Int32
	var stop atomic.Bool
	var mu sync.Mutex
	acked := map[string]bool{}
	var okN [3]atomic.Int64
	var failN [3]atomic.Int64
	var restoredNs atomic.Int64 // when the proxy accepted connections again
	var recovered atomic.Bool   // a creation started after the restore succeeded
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for n := 0; !stop.Load(); n++ {
				amount := int64(200_00+(w*37+n)%90*100) + suffixes[(w+n)%len(suffixes)]
				before := phase.Load()
				started := time.Now().UnixNano()
				p, _, err := a.CreatePayment(amount, "", "")
				ph := max(before, phase.Load())
				if err == nil {
					if r := restoredNs.Load(); r != 0 && started > r {
						recovered.Store(true)
					}
					okN[ph].Add(1)
					mu.Lock()
					acked[p.ID] = true
					mu.Unlock()
					continue
				}
				failN[ph].Add(1)
				if ph != 1 {
					t.Logf("create outside the outage (phase %d): %v", ph, err)
				}
				time.Sleep(200 * time.Millisecond)
			}
		}(w)
	}
	// Steady load before the cut: provider calls in flight and at least one creation
	// acknowledged (creations take several seconds on a loaded machine).
	time.Sleep(3500 * time.Millisecond)
	eventually(t, time.Minute, 50*time.Millisecond, "a payment created before the outage", func() (bool, string) {
		return okN[0].Load() > 0, "no creation acknowledged yet"
	})
	phase.Store(1)
	px.Cut()
	cutAt := time.Now()
	time.Sleep(outage)
	if !sbx.Running() {
		t.Fatalf("paymesh exited during the database outage: %v", sbx.err)
	}
	px.Restore()
	restored := time.Now()
	restoredNs.Store(restored.UnixNano())
	t.Logf("database unreachable for %s", restored.Sub(cutAt).Round(time.Millisecond))
	eventually(t, 2*time.Minute, 200*time.Millisecond, "payment creation succeeds again after the outage", func() (bool, string) {
		return recovered.Load(), "creations still failing"
	})
	t.Logf("first successful creation %s after the restore", time.Since(restored).Round(time.Millisecond))
	// Requests in flight across the restore finish within a few seconds; from then on every
	// creation must succeed.
	time.Sleep(5 * time.Second)
	phase.Store(2)
	time.Sleep(3 * time.Second)
	stop.Store(true)
	wg.Wait()
	sbx.WaitReady(t, 30*time.Second)
	t.Logf("creates acknowledged/failed: before %d/%d, outage and recovery %d/%d, after %d/%d",
		okN[0].Load(), failN[0].Load(), okN[1].Load(), failN[1].Load(), okN[2].Load(), failN[2].Load())
	if failN[0].Load()+failN[2].Load() > 0 {
		t.Errorf("payment creations failed outside the outage window")
	}
	if okN[0].Load() == 0 || okN[2].Load() == 0 {
		t.Errorf("no load before or after the outage")
	}

	uncertain := `SELECT count(*) FROM payment_attempts WHERE status IN ('initialized','request_sent','unknown')`
	// An operation whose response was lost ends 'unknown' in the journal (that is what
	// happened to the call); the attempt carries the resolution. Pending or sent operations
	// are the ones recovery still owes.
	openOps := `SELECT count(*) FROM operations WHERE status IN ('pending','sent')`
	stuck := db.Int(uncertain)
	everUnknown := db.Int(`SELECT count(DISTINCT attempt_id) FROM attempt_observations WHERE state = 'unknown'`)
	t.Logf("right after the outage: %d attempts initialized/request_sent/unknown, %d open operations, %d attempts observed unknown so far",
		stuck, db.Int(openOps), everUnknown)

	wait := 3 * time.Minute
	if fullRun() {
		wait = 10 * time.Minute
	}
	fastForwarded := false
	start := time.Now()
	eventually(t, wait, time.Second, "uncertain attempts resolved", func() (bool, string) {
		if !fullRun() && !fastForwarded && time.Since(start) > 10*time.Second {
			// Stand-in for waiting out recoverPending (1 min) / recoverSent (5 min).
			db.Exec(`BEGIN; SET LOCAL session_replication_role = replica;
				UPDATE operations SET sent_at = sent_at - interval '6 minutes', updated_at = updated_at - interval '6 minutes'
				WHERE status IN ('pending','sent'); COMMIT`)
			fastForwarded = true
		}
		u, o := db.Int(uncertain), db.Int(openOps)
		nonFinal := db.Int(`SELECT count(*) FROM payment_attempts WHERE status NOT IN ('succeeded','failed','cancelled','expired')`)
		return u == 0 && o == 0 && nonFinal == 0,
			fmt.Sprintf("%d uncertain attempts, %d open operations, %d non-final attempts", u, o, nonFinal)
	})
	everUnknown = db.Int(`SELECT count(DISTINCT attempt_id) FROM attempt_observations WHERE state = 'unknown'`)
	t.Logf("resolved %s after the outage; %d attempts went through unknown", time.Since(start).Round(time.Second), everUnknown)
	if everUnknown == 0 && stuck == 0 {
		t.Fatal("no attempt became unknown or stuck: the outage did not hit an in-flight payment")
	}

	// Every acknowledged payment exists and is final; at most one success per payment.
	for id := range acked {
		var p payment
		if _, err := a.Do(http.MethodGet, "/v1/payments/"+id, nil, &p); err != nil {
			t.Fatalf("acknowledged payment %s: %v", id, err)
		}
		if p.Status != "succeeded" && p.Status != "failed" {
			t.Errorf("payment %s ended %s", id, p.Status)
		}
	}
	// A creation the client saw fail may still have committed its payment: the create and the
	// confirm are separate transactions (internal/payments create.go), so when the database went
	// away in between, the payment stays `created` with no attempt and no operation. Nothing was
	// sent; a retry with the same idempotency key resumes it (ResumeCreate), otherwise it expires.
	// Those are the only non-final payments allowed; expire them now to prove they do.
	orphans := db.Strings(`SELECT p.id FROM payments p WHERE p.status = 'created' AND p.attempt_count = 0
		AND NOT (p.id = ANY($1)) AND NOT EXISTS (SELECT 1 FROM operations o WHERE o.payment_id = p.id)`, ackedIDs(acked))
	if n := db.Int(`SELECT count(*) FROM payments WHERE status NOT IN ('succeeded','failed') AND NOT (id = ANY($1))`, orphans); n > 0 {
		t.Errorf("%d payments are not final: %v", n, db.Strings(`SELECT p.id || ' ' || p.status || ' attempts=' || p.attempt_count
			|| ' uncertain=' || p.outcome_uncertain || ' acked=' || (p.id = ANY($1)) || ' ops=' || coalesce((SELECT string_agg(o.kind || ':' || o.status, ',')
			FROM operations o WHERE o.payment_id = p.id), '-')
			FROM payments p WHERE p.status NOT IN ('succeeded','failed') AND NOT (p.id = ANY($2)) ORDER BY p.created_at LIMIT 10`,
			ackedIDs(acked), orphans))
	}
	if len(orphans) > 0 {
		t.Logf("%d payments were committed but never confirmed (their creation failed during the outage); expiring them", len(orphans))
		db.Exec(`UPDATE payments SET expires_at = now() - interval '1 second', next_expiry_check_at = NULL WHERE id = ANY($1)`, orphans)
		eventually(t, 2*time.Minute, time.Second, "unconfirmed payments expire", func() (bool, string) {
			n := db.Int(`SELECT count(*) FROM payments WHERE id = ANY($1) AND status <> 'expired'`, orphans)
			return n == 0, fmt.Sprintf("%d of %d not expired", n, len(orphans))
		})
	}
	verifyInvariants(t, c)
}

// ackedIDs lists the payments whose creation the API acknowledged.
func ackedIDs(acked map[string]bool) []string {
	ids := make([]string, 0, len(acked))
	for id := range acked {
		ids = append(ids, id)
	}
	return ids
}
