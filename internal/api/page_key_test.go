package api

import "testing"

// Simulator pages rendered before a secret pepper rotation still submit: their token verifies
// with PreviousPageKey while it is configured. Tokens under any other key do not.
func TestSimulatorTokenPepperRotation(t *testing.T) {
	oldKey, newKey := []byte("old-page-key-0123456789abcdef0123"), []byte("new-page-key-0123456789abcdef0123")
	const kind, id = "upi", "sbx_pay_00aa11bb22cc"
	before := &Server{pageKey: oldKey}
	rotating := &Server{pageKey: newKey, prevPageKey: oldKey}
	after := &Server{pageKey: newKey}
	if rotating.simToken(kind, id) != after.simToken(kind, id) {
		t.Fatal("new simulator pages must be signed with the current key")
	}
	for _, tok := range []string{before.simToken(kind, id), rotating.simToken(kind, id)} {
		if !rotating.checkSimToken(kind, id, tok) {
			t.Fatalf("token %s refused during the rotation", tok)
		}
		if rotating.checkSimToken("3ds", id, tok) {
			t.Fatal("token accepted for another kind")
		}
	}
	if after.checkSimToken(kind, id, before.simToken(kind, id)) {
		t.Fatal("a previous-key token verifies without the previous key")
	}
	unrelated := &Server{pageKey: []byte("unrelated-page-key-0123456789abcd")}
	if rotating.checkSimToken(kind, id, unrelated.simToken(kind, id)) || rotating.checkSimToken(kind, id, "") {
		t.Fatal("a token under an unrelated key was accepted")
	}
}
