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
