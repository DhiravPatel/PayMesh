package vault

import (
	"bytes"
	"context"
	"testing"
)

func TestGlobalSealOpen(t *testing.T) {
	ctx := context.Background()
	k1, _ := GenerateKey()
	k2, _ := GenerateKey()
	kek1, _ := NewLocalKEK(k1)
	kek2, _ := NewLocalKEK(k2)
	v1 := New(nil, kek1)
	blob, err := v1.SealGlobal(ctx, "user_mfa:usr_1", []byte("JBSWY3DPEHPK3PXP"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(blob, []byte("JBSWY3DPEHPK3PXP")) {
		t.Fatal("plaintext visible in blob")
	}
	got, err := v1.OpenGlobal(ctx, "user_mfa:usr_1", blob)
	if err != nil || string(got) != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("open = %q, %v", got, err)
	}
	if _, err := v1.OpenGlobal(ctx, "user_mfa:usr_2", blob); err == nil {
		t.Fatal("opened under another purpose")
	}
	tampered := append([]byte(nil), blob...)
	tampered[len(tampered)-1] ^= 1
	if _, err := v1.OpenGlobal(ctx, "user_mfa:usr_1", tampered); err == nil {
		t.Fatal("tampered blob opened")
	}
	// After a KEK change the old key is an extra key: old values stay readable.
	v2 := New(nil, kek2, kek1)
	if got, err := v2.OpenGlobal(ctx, "user_mfa:usr_1", blob); err != nil || string(got) != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("after rotation = %q, %v", got, err)
	}
	if _, err := New(nil, kek2).OpenGlobal(ctx, "user_mfa:usr_1", blob); err == nil {
		t.Fatal("opened without the old KEK")
	}
	for _, b := range [][]byte{nil, {1}, {2, 0, 0}, blob[:10]} {
		if _, err := v1.OpenGlobal(ctx, "x", b); err == nil {
			t.Fatalf("malformed %v accepted", b)
		}
	}
}
