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
