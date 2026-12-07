package pepper

import "testing"

func TestID(t *testing.T) {
	a, b := []byte("0123456789abcdef0123456789abcdef"), []byte("fedcba9876543210fedcba9876543210")
	if ID(nil) != "" {
		t.Fatal("empty pepper has an id")
	}
	if len(ID(a)) != 12 || ID(a) == ID(b) || ID(a) != ID(append([]byte{}, a...)) {
		t.Fatalf("ids %q %q", ID(a), ID(b))
	}
	s := Set{Current: a}
	if s.Rotating() || len(s.All()) != 1 || s.PreviousID() != "" {
		t.Fatal("not rotating")
	}
	s.Previous = b
	if !s.Rotating() || len(s.All()) != 2 || string(s.All()[1]) != string(b) || s.ID() != ID(a) || s.PreviousID() != ID(b) {
		t.Fatal("rotating")
	}
}
