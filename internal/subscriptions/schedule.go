package subscriptions

import (
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/payments"
)

const day = 24 * time.Hour

// approvalWindow is how long the customer has to approve the mandate (a bank can take days).
const approvalWindow = payments.MaxApproval

// months per frequency; daily and weekly are counted in days.
var months = map[string]int{"monthly": 1, "quarterly": 3, "half_yearly": 6, "yearly": 12}

// retryDelays are the pauses between a failed debit and the next one. UPI AutoPay allows three
// retries in a period. A daily period is retried once, the same day; a daily plan never has the
// bank's cycles (see dailyMandate).
func retryDelays(frequency string) []time.Duration {
	if frequency == "daily" {
		return []time.Duration{6 * time.Hour}
	}
	if frequency == "weekly" {
		return []time.Duration{day, day, 2 * day}
	}
	return []time.Duration{day, 2 * day, 3 * day}
}

// periodStart is the start of period n. Every period is counted from the anchor, in the
// merchant's time zone: a subscription of the 31st is billed on the last day of shorter months,
// and on the 31st again afterwards.
func periodStart(anchor time.Time, frequency, timezone string, n int) time.Time {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		loc = time.UTC
	}
	a := anchor.In(loc)
	if frequency == "daily" {
		return a.AddDate(0, 0, n).UTC()
	}
	if frequency == "weekly" {
		return a.AddDate(0, 0, 7*n).UTC()
	}
	first := time.Date(a.Year(), a.Month()+time.Month(n*months[frequency]), 1, a.Hour(), a.Minute(), a.Second(), a.Nanosecond(), loc)
	last := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(a.Day(), last)-1).UTC()
}

var kolkata = time.FixedZone("IST", 5*3600+1800)

// closesCycle reports whether t is the last day of a UPI AutoPay cycle. Cycles are calendar weeks
// and months, banks allow one successful debit in each, and a debit requested on the last day
// fails, because the customer is told a day before.
func closesCycle(t time.Time, frequency string) bool {
	l := t.In(kolkata)
	switch frequency {
	case "daily": // never with bank cycles: dailyMandate
		return false
	case "weekly":
		return l.Weekday() == time.Sunday
	}
	return l.AddDate(0, 0, 1).Day() == 1
}

// dailyMandate is the frequency of the mandate made for a plan: a daily plan paid by UPI gets an
// as_presented mandate. A daily UPI mandate allows one debit per bank day, but the customer is told
// of each debit a day before, so a debit requested today is taken in tomorrow's cycle, where
// tomorrow's own debit then fails.
func dailyMandate(planFrequency string, method sdk.MethodType) string {
	if planFrequency == "daily" && method == sdk.MethodUPI {
		return "as_presented"
	}
	return planFrequency
}

// cycleRule reports whether the mandate has the bank's calendar cycles.
func cycleRule(method sdk.MethodType, mandateFrequency string) bool {
	return method == sdk.MethodUPI && mandateFrequency != "as_presented"
}

// schedule sets the next billing date from x.NextPeriod. A UPI debit that would fall on the last
// day of its cycle is requested the day before.
func (x *sub) schedule() {
	x.NextBillingAt = nil
	if x.AnchorAt == nil || (x.TotalCycles != nil && x.Cycles >= *x.TotalCycles) {
		return
	}
	t := periodStart(*x.AnchorAt, x.Frequency, x.Timezone, x.NextPeriod)
	if x.BankCycles && closesCycle(t, x.Frequency) {
		t = t.Add(-day)
	}
	x.NextBillingAt = &t
}

// reschedule moves x to frequency f from its next period on: the next period starts when it would
// have, and the periods after it follow f. Periods already billed keep their dates.
func (x *sub) reschedule(f string) {
	a := periodStart(*x.AnchorAt, x.Frequency, x.Timezone, x.NextPeriod)
	if x.PeriodFrequency == "" { // the running period stays as it was billed
		x.PeriodFrequency = x.Frequency
	}
	x.AnchorAt, x.NextPeriod, x.Frequency = &a, 0, f
	x.schedule()
}

// start sets the first billing date when the mandate is approved; mandateStart is the first day
// the mandate allows a debit.
func (x *sub) start(now time.Time, mandateStart *time.Time) {
	a := now.Add(time.Duration(x.TrialDays) * day)
	if x.StartAt != nil {
		a = *x.StartAt
	}
	if a.Before(now) {
		a = now
	}
	if mandateStart != nil && a.Before(*mandateStart) {
		a = *mandateStart
	}
	if x.BankCycles && closesCycle(a, x.Frequency) {
		a = a.Add(day)
	}
	x.AnchorAt, x.NextPeriod = &a, 0
	x.schedule()
}

// skip leaves out periods that are not billed any more: those that ended, or with started, also
// the one that is running (after a pause).
func (x *sub) skip(now time.Time, started bool) {
	if x.AnchorAt == nil || x.NextBillingAt == nil {
		return
	}
	n := x.NextPeriod
	if !started {
		n++
	}
	for !periodStart(*x.AnchorAt, x.Frequency, x.Timezone, n).After(now) {
		n++
		x.NextPeriod++
	}
	x.schedule()
}

// covers reports whether a mandate of frequency m allows debits of frequency f.
func covers(m, f string) bool {
	rank := map[string]int{"as_presented": 0, "daily": 1, "weekly": 2, "monthly": 3, "quarterly": 4, "half_yearly": 5, "yearly": 6}
	return rank[m] <= rank[f]
}

// shorten cuts a text to the 255 bytes of a payment description.
func shorten(s string) string {
	if len(s) > 255 {
		s = strings.ToValidUTF8(s[:255], "")
	}
	return s
}
