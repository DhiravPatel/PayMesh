package reports

import (
	"testing"
	"time"
)

func ptr(v int) *int { return &v }

// Schedules run at their local hour on their day, and cover the day, week (Monday to Sunday) or
// month before, in the account's time zone, across clock changes.
func TestScheduleTimes(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	ny, _ := time.LoadLocation("America/New_York")
	at := func(loc *time.Location, s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v.UTC()
	}
	for name, c := range map[string]struct {
		x               schedule
		loc             *time.Location
		after, next     string
		periodFrom, end string
	}{
		"daily, later today":      {schedule{Frequency: Daily, Hour: 9}, ist, "2026-12-14 08:59", "2026-12-14 09:00", "2026-12-13 00:00", "2026-12-14 00:00"},
		"daily, tomorrow":         {schedule{Frequency: Daily, Hour: 9}, ist, "2026-12-14 09:00", "2026-12-15 09:00", "2026-12-14 00:00", "2026-12-15 00:00"},
		"weekly on Monday":        {schedule{Frequency: Weekly, Weekday: ptr(1), Hour: 8}, ist, "2026-12-14 10:00", "2026-12-21 08:00", "2026-12-14 00:00", "2026-12-21 00:00"},
		"weekly on Sunday":        {schedule{Frequency: Weekly, Weekday: ptr(7), Hour: 23}, ist, "2026-12-14 10:00", "2026-12-20 23:00", "2026-12-07 00:00", "2026-12-14 00:00"},
		"monthly on the 1st":      {schedule{Frequency: Monthly, MonthDay: ptr(1), Hour: 6}, ist, "2026-12-14 10:00", "2027-01-01 06:00", "2026-12-01 00:00", "2027-01-01 00:00"},
		"monthly in a new year":   {schedule{Frequency: Monthly, MonthDay: ptr(28), Hour: 0}, ist, "2026-12-28 00:00", "2027-01-28 00:00", "2026-12-01 00:00", "2027-01-01 00:00"},
		"skipped hour in spring":  {schedule{Frequency: Daily, Hour: 2}, ny, "2027-03-14 00:00", "2027-03-14 03:00", "2027-03-13 00:00", "2027-03-14 00:00"},
		"a 25-hour day in autumn": {schedule{Frequency: Daily, Hour: 9}, ny, "2026-11-01 10:00", "2026-11-02 09:00", "2026-11-01 00:00", "2026-11-02 00:00"},
	} {
		next := c.x.next(at(c.loc, c.after), c.loc)
		if want := at(c.loc, c.next); !next.Equal(want) {
			t.Errorf("%s: next %s, want %s", name, next.In(c.loc), want.In(c.loc))
			continue
		}
		from, to := c.x.period(next, c.loc)
		if !from.Equal(at(c.loc, c.periodFrom)) || !to.Equal(at(c.loc, c.end)) {
			t.Errorf("%s: period %s – %s, want %s – %s", name, from.In(c.loc), to.In(c.loc), c.periodFrom, c.end)
		}
	}
	// The autumn day has 25 hours, and the report says so.
	from, to := (&schedule{Frequency: Daily}).period(at(ny, "2026-11-02 09:00"), ny)
	if to.Sub(from) != 25*time.Hour {
		t.Errorf("autumn day of %s", to.Sub(from))
	}
}
