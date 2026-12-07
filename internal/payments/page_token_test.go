package payments

import "testing"

// Hosted payment page links never expire, so during a secret pepper rotation a token signed with
// the previous pepper's key still opens its page; a token under any other key does not.
func TestPageTokenPepperRotation(t *testing.T) {
	oldKey, newKey := []byte("old-page-token-key-0123456789abcdef"), []byte("new-page-token-key-0123456789abcdef")
	const id, other = "pay_0000000000000000000000000A", "pay_0000000000000000000000000B"
	before := &Engine{TokenKey: oldKey}
	rotating := &Engine{TokenKey: newKey, PreviousTokenKey: oldKey}
	after := &Engine{TokenKey: newKey}
	if rotating.PageToken(id) != after.PageToken(id) || rotating.PageToken(id) == before.PageToken(id) {
		t.Fatal("new links must be signed with the current key only")
	}
	for _, tok := range []string{before.PageToken(id), rotating.PageToken(id)} {
		if !rotating.CheckPageToken(id, tok) {
			t.Fatalf("token %s refused during the rotation", tok)
		}
		if rotating.CheckPageToken(other, tok) {
			t.Fatal("token accepted for another payment")
		}
	}
	if after.CheckPageToken(id, before.PageToken(id)) {
		t.Fatal("a previous-pepper link still works after the previous pepper was removed")
	}
	unrelated := &Engine{TokenKey: []byte("unrelated-page-token-key-0123456789")}
	for _, tok := range []string{unrelated.PageToken(id), "", rotating.PageToken(id)[:31]} {
		if rotating.CheckPageToken(id, tok) {
			t.Fatalf("token %q accepted", tok)
		}
	}
}
