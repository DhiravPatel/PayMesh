package subscriptions

import (
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

func TestPeriodStart(t *testing.T) {
	for _, c := range []struct {
		anchor, freq, zone string
		n                  int
		want               string
	}{
		{"2027-01-31T10:00:00+05:30", "monthly", "Asia/Kolkata", 1, "2027-02-28T10:00:00+05:30"},
		{"2027-01-31T10:00:00+05:30", "monthly", "Asia/Kolkata", 2, "2027-03-31T10:00:00+05:30"},
		{"2027-01-31T10:00:00+05:30", "monthly", "Asia/Kolkata", 13, "2028-02-29T10:00:00+05:30"},
		{"2027-11-30T10:00:00+05:30", "quarterly", "Asia/Kolkata", 1, "2028-02-29T10:00:00+05:30"},
		{"2027-05-10T10:00:00+05:30", "half_yearly", "Asia/Kolkata", 3, "2028-11-10T10:00:00+05:30"},
		{"2028-02-29T10:00:00Z", "yearly", "UTC", 1, "2029-02-28T10:00:00Z"},
		{"2028-02-29T10:00:00Z", "yearly", "UTC", 4, "2032-02-29T10:00:00Z"},
		// 02:00 in Kolkata on the 1st is the 31st in UTC: the merchant's day counts.
		{"2027-02-01T02:00:00+05:30", "monthly", "Asia/Kolkata", 1, "2027-03-01T02:00:00+05:30"},
		// The hour stays the same over a clock change.
		{"2027-03-10T09:00:00+01:00", "monthly", "Europe/Berlin", 1, "2027-04-10T09:00:00+02:00"},
		{"2027-03-24T09:00:00+01:00", "weekly", "Europe/Berlin", 1, "2027-03-31T09:00:00+02:00"},
		{"2027-03-24T09:00:00Z", "monthly", "No/Where", 1, "2027-04-24T09:00:00Z"},
	} {
		if got := periodStart(at(c.anchor), c.freq, c.zone, c.n); !got.Equal(at(c.want)) {
			t.Errorf("%s %s period %d = %s, want %s", c.anchor, c.freq, c.n, got, c.want)
		}
	}
}

// Every UPI debit must be requested in its own calendar month or week, never on its last day.
func TestUPICycles(t *testing.T) {
	for _, freq := range []string{"weekly", "monthly", "quarterly", "half_yearly", "yearly"} {
		for d := 0; d < 800; d++ {
			now := at("2027-01-01T00:30:00+05:30").AddDate(0, 0, d)
			x := &sub{Frequency: freq, Timezone: "Asia/Kolkata", BankCycles: true}
			x.start(now, nil)
			seen := map[string]bool{}
			for n := 0; n < 30; n++ {
				x.NextPeriod = n
				x.schedule()
				b := x.NextBillingAt.In(kolkata)
				if closesCycle(b, freq) {
					t.Fatalf("%s from %s: period %d is billed on the last day of a cycle: %s", freq, now, n, b)
				}
				key := b.Format("2006-01")
				if freq == "weekly" {
					key = b.AddDate(0, 0, -(int(b.Weekday())+6)%7).Format("2006-01-02")
				}
				if seen[key] {
					t.Fatalf("%s from %s: two debits in the cycle %s", freq, now, key)
				}
				seen[key] = true
			}
		}
	}
}

func TestSkip(t *testing.T) {
	anchor := at("2027-01-10T00:00:00Z")
	for _, c := range []struct {
		next    int
		now     string
		started bool
		want    int
	}{
		{1, "2027-02-10T00:00:00Z", false, 1}, // due now
		{1, "2027-03-09T23:00:00Z", false, 1}, // late, but its period is running
		{1, "2027-03-10T00:00:00Z", false, 2}, // its period is over
		{1, "2027-06-20T00:00:00Z", false, 5},
		{1, "2027-02-09T00:00:00Z", true, 1}, // resumed before the next billing date
		{1, "2027-02-12T00:00:00Z", true, 2}, // paused over the billing date
	} {
		x := &sub{Frequency: "monthly", Timezone: "UTC", AnchorAt: &anchor, NextPeriod: c.next}
		x.schedule()
		x.skip(at(c.now), c.started)
		if x.NextPeriod != c.want {
			t.Errorf("%+v: next period %d", c, x.NextPeriod)
		}
	}
}
