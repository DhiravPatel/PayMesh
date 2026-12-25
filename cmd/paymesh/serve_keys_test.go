package main

import (
	"bytes"
	"testing"
)

// Without a secret pepper no key is derived (an HMAC under an empty key is public): page tokens are
// signed by a random key of the process instead.
func TestDerivedKeysNeedAPepper(t *testing.T) {
	if k := deriveKey(nil, "payment-page-token"); k != nil {
		t.Fatalf("a key derived from no pepper: %x", k)
	}
	pep := bytes.Repeat([]byte{7}, 32)
	a, b := deriveKey(pep, "payment-page-token"), deriveKey(pep, "api-page-key")
	if len(a) != 32 || bytes.Equal(a, b) || !bytes.Equal(a, deriveKey(pep, "payment-page-token")) {
		t.Fatal("derived keys must be stable and per purpose")
	}
	if k, err := secretOrRandom(a); err != nil || !bytes.Equal(k, a) {
		t.Fatal("a derived key is kept")
	}
	r1, err1 := secretOrRandom(nil)
	r2, err2 := secretOrRandom(nil)
	if err1 != nil || err2 != nil || len(r1) != 32 || bytes.Equal(r1, r2) || bytes.Equal(r1, make([]byte, 32)) {
		t.Fatal("no random key without a pepper")
	}
}
