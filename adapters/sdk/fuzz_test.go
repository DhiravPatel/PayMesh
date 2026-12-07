package adaptersdk

import (
	"math"
	"testing"
	"time"
)

// FuzzParseDecimal (REQ-SEC-006, money parsing): a provider amount string that parses must
// format and parse back to the same minor units, for every currency.
func FuzzParseDecimal(f *testing.F) {
	for _, s := range []string{"2500.00", "0.5", "-1.23", "+7", ".5", "5.", "1e3", "00012.300", " 1.00 ", "",
		"9223372036854775807", "92233720368547758.07", "-92233720368547758.08", "--1", "1.2.3", "١٢٣"} {
		f.Add(s, "INR")
	}
	f.Add("500", "JPY")
	f.Add("1.234", "KWD")
	f.Add("1.2345", "KWD")
	f.Add("1", "XXX")
	f.Fuzz(func(t *testing.T, s, cur string) {
		v, err := ParseDecimal(s, cur)
		if err != nil {
			return
		}
		out, err := FormatDecimal(v, cur)
		if err != nil {
			t.Fatalf("ParseDecimal(%q, %q) = %d but FormatDecimal fails: %v", s, cur, v, err)
		}
		if back, err := ParseDecimal(out, cur); err != nil || back != v {
			t.Fatalf("round trip %q → %d → %q → %d (%v)", s, v, out, back, err)
		}
	})
}

// FuzzFormatDecimal: every int64 amount in a known currency formats to a string that parses
// back to the same amount.
func FuzzFormatDecimal(f *testing.F) {
	for _, v := range []int64{0, 1, -1, 99, 100, 250000, math.MaxInt64, math.MinInt64, MaxAmount, -MaxAmount} {
		f.Add(v, "INR")
		f.Add(v, "JPY")
		f.Add(v, "KWD")
	}
	f.Fuzz(func(t *testing.T, v int64, cur string) {
		out, err := FormatDecimal(v, cur)
		if err != nil {
			return
		}
		if back, err := ParseDecimal(out, cur); err != nil || back != v {
			t.Fatalf("FormatDecimal(%d, %q) = %q, which parses to %d (%v)", v, cur, out, back, err)
		}
	})
}

// FuzzParseRetryAfter: a provider's Retry-After header never yields a negative wait.
func FuzzParseRetryAfter(f *testing.F) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for _, h := range []string{"", "0", "5", "-5", "120", "9999999999999", "9223372036854775807",
		"Mon, 07 Dec 2026 10:00:30 GMT", "Sun, 06 Dec 2026 10:00:00 GMT", "soon"} {
		f.Add(h)
	}
	f.Fuzz(func(t *testing.T, h string) {
		if d := ParseRetryAfter(h, now); d < 0 {
			t.Fatalf("ParseRetryAfter(%q) = %v, want >= 0", h, d)
		}
	})
}
