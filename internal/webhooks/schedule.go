package webhooks

import (
	"math/rand/v2"
	"time"
)

// retrySchedule is the delay before each delivery attempt (07 §7.2.3): immediately, 1 m, 5 m,
// 30 m, 2 h, 5 h, 10 h, 10 h, 10 h — 9 attempts over about 38 h. Index i is the delay before
// attempt i+1. Attempts beyond the table (PAYMESH_WEBHOOK_MAX_ATTEMPTS > 9) wait 10 h.
var retrySchedule = []time.Duration{
	0, time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 5 * time.Hour,
	10 * time.Hour, 10 * time.Hour, 10 * time.Hour,
}

// DefaultMaxAttempts is the spec's attempt count (15 §15.3 PAYMESH_WEBHOOK_MAX_ATTEMPTS).
const DefaultMaxAttempts = 9

// jitter applies ±20% (07 §7.2.3). r returns a value in [0, 1).
func jitter(d time.Duration, r func() float64) time.Duration {
	if d <= 0 {
		return 0
	}
	return time.Duration(float64(d) * (0.8 + 0.4*r()))
}

// retryDelay returns the wait after `attempts` failed attempts before the next one, with
// jitter. attempts >= 1.
func retryDelay(attempts int, r func() float64) time.Duration {
	if r == nil {
		r = rand.Float64
	}
	d := 10 * time.Hour
	if attempts >= 1 && attempts < len(retrySchedule) {
		d = retrySchedule[attempts]
	}
	return jitter(d, r)
}

// Inbound processing backoff after a parse failure (IMPLEMENTATION_NOTES §7 item 7): at most
// maxParseAttempts tries, then the row is marked failed.
const maxParseAttempts = 5

var parseBackoff = []time.Duration{10 * time.Second, 1 * time.Minute, 5 * time.Minute, 30 * time.Minute}

// Unmatched observations (the object may not be committed yet, or was created outside
// PayMesh) are retried on this schedule (about 4 h in total) before the row is marked
// unmatched.
var unmatchedBackoff = []time.Duration{
	5 * time.Second, 30 * time.Second, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute,
	30 * time.Minute, 1 * time.Hour, 2 * time.Hour,
}

// Other processing errors (database, Apply returning an unexpected error) use this schedule,
// capped at 1 h, for at most maxOtherAttempts tries.
const maxOtherAttempts = 20

func scheduleAt(table []time.Duration, n int) time.Duration {
	if n < 1 {
		n = 1
	}
	if n > len(table) {
		return table[len(table)-1]
	}
	return table[n-1]
}

func otherBackoff(n int) time.Duration {
	d := 10 * time.Second << min(max(n-1, 0), 9)
	if d > time.Hour || d <= 0 {
		d = time.Hour
	}
	return d
}
