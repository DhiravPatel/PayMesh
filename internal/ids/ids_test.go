package ids

import (
	"testing"
	"time"
)

func TestULIDRoundTripAndOrder(t *testing.T) {
	now := time.Date(2026, 11, 29, 7, 0, 0, 123_000_000, time.UTC)
	a := Attempt + ULIDAt(now)
	b := Attempt + ULIDAt(now)
	if len(a) != 30 {
		t.Fatalf("attempt id length %d, want 30 (fits provider reference limits)", len(a))
	}
	if a >= b {
		t.Fatalf("ids within one ms must increase: %s !< %s", a, b)
	}
	got, err := Time(a)
	if err != nil || !got.Equal(now.Truncate(time.Millisecond)) {
		t.Fatalf("Time(%s)=%v,%v want %v", a, got, err, now)
	}
	if !Valid(a, Attempt) || Valid(a, Payment) || Valid("att_x", Attempt) {
		t.Fatal("Valid mismatch")
	}
}

func TestRandomAlphabet(t *testing.T) {
	s := Random(64)
	if len(s) != 64 {
		t.Fatal(len(s))
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			t.Fatalf("bad char %q", c)
		}
	}
}

func TestCreatedAround(t *testing.T) {
	at := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)
	from, to := CreatedAround(Payment + ULIDAt(at))
	if !from.Before(at) || !to.After(at) || to.Sub(from) > 72*time.Hour {
		t.Fatalf("%s to %s around %s", from, to, at)
	}
	for _, id := range []string{"", "pay_x", Payment + "7ZZZZZZZZZZZZZZZZZZZZZZZZZ"} {
		if from, to := CreatedAround(id); from.Year() > 1970 || to.Year() < 9999 {
			t.Errorf("%q: %s to %s, want every time", id, from, to)
		}
	}
}

// TestULIDNotGuessable: ids made in the same millisecond increase, but the gap between two of
// them is random, so one id does not give away the next (the old code added exactly one).
func TestULIDNotGuessable(t *testing.T) {
	now := time.Date(2026, 12, 23, 7, 0, 0, 0, time.UTC)
	prev := ULIDAt(now)
	gaps := map[string]bool{}
	for range 50 {
		next := ULIDAt(now)
		if next <= prev {
			t.Fatalf("ids within one ms must increase: %s !< %s", prev, next)
		}
		gaps[next[20:]] = true
		prev = next
	}
	if len(gaps) < 45 {
		t.Fatalf("only %d distinct id tails in 50: the step is not random", len(gaps))
	}
	var r [10]byte
	last := [10]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 1}
	if addStep(&r, last, []byte{0, 0, 0, 0, 0, 1}) || r != [10]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 3} {
		t.Fatalf("addStep: %v", r)
	}
	full := [10]byte{255, 255, 255, 255, 255, 255, 255, 255, 255, 255}
	if !addStep(&r, full, []byte{0, 0, 0, 0, 0, 0}) {
		t.Fatal("80-bit overflow not reported")
	}
}
