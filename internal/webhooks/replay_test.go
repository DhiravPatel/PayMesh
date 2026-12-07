package webhooks

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

func razorpayBody(createdAt time.Time) []byte {
	return fmt.Appendf(nil, `{"entity":"event","event":"payment.captured","contains":["payment"],"created_at":%d,
		"payload":{"payment":{"entity":{"id":"pay_Replay0000001","entity":"payment","amount":5000,"currency":"INR",
		"status":"captured","order_id":"order_Replay00001","method":"upi","notes":{}}}}}`, createdAt.Unix())
}

// A captured provider webhook cannot be stored and processed again: not by changing an unsigned
// header (Razorpay's X-Razorpay-Event-Id), not after the retention purge removed its row (the
// dedupe key survives as a tombstone), and not once its signed event time is older than the
// tombstone horizon (07 §7.1.2).
func TestInboundReplayIsDeduplicated(t *testing.T) {
	h := newHarness(t)
	const secret = "whsec_rzp_replay_0123456789abcdef"
	conn := h.addRazorpayConn(h.sc, secret)
	body := razorpayBody(h.now().Add(-24 * time.Hour))
	rows := func() int {
		return h.count(`SELECT count(*) FROM inbound_webhooks WHERE connection_id = $1`, conn)
	}
	counted := func(outcome string) float64 { return inboundTotal.With("razorpay", outcome).Value() }
	before := map[string]float64{}
	for _, o := range []string{"ok", "duplicate", "stale", "invalid_signature"} {
		before[o] = counted(o)
	}
	jobsQueued := func() int {
		return h.count(`SELECT count(*) FROM jobs WHERE kind = $1 AND tenant_id = $2`, JobInboundProcess, h.sc.TenantID)
	}

	// The original delivery, its redelivery, and two replays with forged event ids.
	for _, id := range []string{"evt_1", "evt_1", "evt_forged_2", "evt_forged_3"} {
		if code := h.hook(razorpayHook(conn, id, body, secret)); code != http.StatusOK {
			t.Fatalf("delivery %s: %d", id, code)
		}
	}
	if n := rows(); n != 1 {
		t.Fatalf("one signed body stored %d times", n)
	}
	if n := jobsQueued(); n != 1 {
		t.Fatalf("%d processing jobs for one webhook", n)
	}
	var evID string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT provider_event_id FROM inbound_webhooks WHERE connection_id = $1`, conn).Scan(&evID)
	}); err != nil || evID != "evt_1" {
		t.Fatalf("provider event id %q, %v", evID, err)
	}

	// The retention purge drops the row but keeps its key; an identical replay is acknowledged
	// and neither stored nor queued.
	h.exec(`UPDATE inbound_webhooks SET received_at = $2, status = 'processed' WHERE connection_id = $1`,
		conn, h.now().Add(-31*24*time.Hour))
	h.exec(`DELETE FROM jobs WHERE kind = $1 AND tenant_id = $2`, JobInboundProcess, h.sc.TenantID)
	res, err := h.s.Purge(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Inbound != 1 || rows() != 0 {
		t.Fatalf("purge %+v, %d rows left", res, rows())
	}
	if n := h.count(`SELECT count(*) FROM inbound_webhook_tombstones WHERE connection_id = $1 AND tenant_id = $2`, conn, h.sc.TenantID); n != 1 {
		t.Fatalf("%d tombstones", n)
	}
	for _, id := range []string{"evt_1", "evt_forged_4"} {
		if code := h.hook(razorpayHook(conn, id, body, secret)); code != http.StatusOK {
			t.Fatalf("replay after purge (%s): %d", id, code)
		}
	}
	if rows() != 0 || jobsQueued() != 0 {
		t.Fatalf("replay after the purge stored %d rows, queued %d jobs", rows(), jobsQueued())
	}

	// A new event is still stored.
	fresh := razorpayBody(h.now().Add(-time.Minute))
	if code := h.hook(razorpayHook(conn, "evt_new", fresh, secret)); code != http.StatusOK || rows() != 1 {
		t.Fatalf("new event: %d, %d rows", code, rows())
	}

	// Signed event time older than the tombstone horizon: its tombstone may be gone, so it is
	// acknowledged and dropped.
	stale := razorpayBody(h.now().Add(-tombstoneRetention - 24*time.Hour))
	if code := h.hook(razorpayHook(conn, "evt_old", stale, secret)); code != http.StatusOK || rows() != 1 {
		t.Fatalf("stale event: %d, %d rows", code, rows())
	}
	if code := h.hook(razorpayHook(conn, "evt_forged", fresh, "not-the-secret")); code != http.StatusUnauthorized {
		t.Fatalf("forged event: %d", code)
	}
	for o, want := range map[string]float64{"ok": 2, "duplicate": 5, "stale": 1, "invalid_signature": 1} {
		if n := counted(o) - before[o]; n != want {
			t.Errorf("%s counted %v times, want %v", o, n, want)
		}
	}

	// Tombstones expire after the horizon.
	h.exec(`UPDATE inbound_webhook_tombstones SET received_at = $2 WHERE connection_id = $1`,
		conn, h.now().Add(-tombstoneRetention-time.Hour))
	if res, err = h.s.Purge(h.ctx); err != nil || res.Tombstones != 1 || res.Inbound != 0 {
		t.Fatalf("tombstone expiry %+v %v", res, err)
	}
}
