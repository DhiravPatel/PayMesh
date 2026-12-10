package subscriptions

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Found by the review of the revenue metrics (MRR), December 2026.

// Defect: one change saved a subscription more than once (resume sets it active, then settle finds
// the charge that went unpaid during the pause), and every save wrote its own movement. The resume
// of a past-due subscription whose retry the pause outlived wrote a reactivation and a churn in the
// same transaction: MRR ended where it was, but the period counted a subscription that came back
// and one that left, and their revenue, though nothing came back.
func TestMRRResumeIntoUnpaidMovesNothing(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.run() // period 1 paid: new
	h.p.result = declined(sdk.FailInsufficientFunds)
	h.goTo("2027-02-11T10:00:00+05:30") // period 2 fails, a retry is planned
	h.status(id, StatusPastDue)
	path := "/v1/subscriptions/" + id
	h.call(200, "POST", path+"/pause", "") // churn
	h.goTo("2027-03-12T10:00:00+05:30")    // the next period began: the retry is given up on resume
	if o := h.call(200, "POST", path+"/resume", ""); o["status"] != StatusUnpaid {
		t.Fatalf("resumed: %v", o["status"])
	}
	kinds, deltas := h.movements(id)
	if fmt.Sprint(kinds) != fmt.Sprint([]string{MRRNew, MRRChurn}) || fmt.Sprint(deltas) != "[49900 -49900]" {
		t.Fatalf("movements %v %v, want [new churn] [49900 -49900]", kinds, deltas)
	}
}

// Defect: periods were stepped with AddDate, which keeps the hour of the previous bound. In a time
// zone whose clocks skip midnight (America/Santiago in September, Asia/Beirut in March), the day of
// the change starts at 23:00 the day before or at 01:00, and every later day, week or month started
// at that hour too: movements of the first hour of each day were counted in the day before.
func TestMetricPeriodsWhenMidnightIsSkipped(t *testing.T) {
	for _, c := range []struct {
		zone string
		from time.Time
	}{{"America/Santiago", time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)}, {"Asia/Beirut", time.Date(2026, 3, 25, 12, 0, 0, 0, time.UTC)},
		{"America/Havana", time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}, {"America/New_York", time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}} {
		loc, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		for _, interval := range []string{"day", "week", "month"} {
			b := truncate(c.from, interval, loc)
			for range 20 {
				next := step(b, interval)
				l, p := next.In(loc), next.Add(-time.Nanosecond).In(loc)
				// A period starts at the first instant of its day: the instant before is on another day.
				if y, m, d := l.Date(); y == p.Year() && m == p.Month() && d == p.Day() {
					t.Fatalf("%s %s: period after %v starts at %v, inside its day", c.zone, interval, b.In(loc), l)
				}
				switch interval {
				case "day":
					y, m, d := b.In(loc).Date()
					if want := time.Date(y, m, d+1, 12, 0, 0, 0, loc); l.Day() != want.Day() {
						t.Fatalf("%s: day after %v is %v", c.zone, b.In(loc), l)
					}
				case "week":
					if l.Weekday() != time.Monday {
						t.Fatalf("%s: week starts %v", c.zone, l)
					}
				case "month":
					if l.Day() != 1 {
						t.Fatalf("%s: month starts %v", c.zone, l)
					}
				}
				if !truncate(next, interval, loc).Equal(next) {
					t.Fatalf("%s %s: %v is not the start of its own period (%v)", c.zone, interval, l, truncate(next, interval, loc).In(loc))
				}
				b = next
			}
		}
	}
}

// Defect: upgrades are rolling (docs/guides/upgrading.md), so replicas of the previous version keep
// saving subscriptions after migration 0040 has run, without the mrr column or a movement. A
// subscription they cancel, pause or leave unpaid keeps its MRR for good: nothing saves an ended
// subscription again, so current MRR, its subscriptions and customers include it, and the ledger
// never shows its churn. The sweep now saves subscriptions whose MRR their status contradicts.
func TestMRRRepairsWritesOfOlderReplicas(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.run()
	// An older replica cancels it: it writes the subscription as it knew it.
	h.system(`UPDATE subscriptions SET status='cancelled', cancelled_at=now(), cancellation_reason='requested_by_merchant',
		next_billing_at=NULL, next_run_at=NULL WHERE id=$1`, id)
	h.run()
	var m Metrics
	b, _ := json.Marshal(h.call(200, "GET", "/v1/admin/analytics/subscriptions", ""))
	h.must(json.Unmarshal(b, &m))
	if m.Current.MRR != 0 || m.Current.Subscriptions != 0 {
		t.Fatalf("current %+v", m.Current)
	}
	kinds, deltas := h.movements(id)
	if fmt.Sprint(kinds) != fmt.Sprint([]string{MRRNew, MRRChurn}) || fmt.Sprint(deltas) != "[49900 -49900]" {
		t.Fatalf("movements %v %v", kinds, deltas)
	}
}
