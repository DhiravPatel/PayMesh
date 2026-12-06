package vault

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
)

// Deployment-level envelope encryption for data that belongs to no tenant (users' TOTP
// secrets). Every value gets its own random data key wrapped by the primary KEK, so no
// long-lived global data key exists. Blob layout:
//
//	0x01 | u16 len(kekID) | kekID | u32 len(wrapped) | wrapped DEK | nonce(12) | ciphertext
//
// The KEK id makes values written before a KEK change readable while the old KEK is still
// configured as an extra key.
const globalFormat = 0x01

// SealGlobal encrypts plaintext bound to purpose (for example "user_mfa:<user id>").
func (v *Vault) SealGlobal(ctx context.Context, purpose string, plaintext []byte) ([]byte, error) {
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return nil, err
	}
	wrapped, err := v.primary.Wrap(ctx, dek)
	if err != nil {
		return nil, fmt.Errorf("vault: wrap: %w", err)
	}
	kid := v.primary.ID()
	nonce, ct, err := seal(dek, plaintext, globalAAD(kid, purpose))
	if err != nil {
		return nil, err
	}
	b := make([]byte, 0, 1+2+len(kid)+4+len(wrapped)+len(nonce)+len(ct))
	b = append(b, globalFormat)
	b = binary.BigEndian.AppendUint16(b, uint16(len(kid)))
	b = append(b, kid...)
	b = binary.BigEndian.AppendUint32(b, uint32(len(wrapped)))
	b = append(b, wrapped...)
	b = append(b, nonce...)
	return append(b, ct...), nil
}

// OpenGlobal decrypts a SealGlobal blob for the same purpose.
func (v *Vault) OpenGlobal(ctx context.Context, purpose string, blob []byte) ([]byte, error) {
	bad := errors.New("vault: malformed global ciphertext")
	if len(blob) < 3 || blob[0] != globalFormat {
		return nil, bad
	}
	p := 1
	kl := int(binary.BigEndian.Uint16(blob[p:]))
	p += 2
	if len(blob) < p+kl+4 {
		return nil, bad
	}
	kid := string(blob[p : p+kl])
	p += kl
	wl := int(binary.BigEndian.Uint32(blob[p:]))
	p += 4
	if len(blob) < p+wl+12 {
		return nil, bad
	}
	wrapped := blob[p : p+wl]
	p += wl
	nonce, ct := blob[p:p+12], blob[p+12:]
	k, ok := v.keks[kid]
	if !ok {
		return nil, fmt.Errorf("vault: value was encrypted with key-encryption key %s, which is not configured", kid)
	}
	dek, err := k.Unwrap(ctx, wrapped)
	if err != nil {
		return nil, fmt.Errorf("vault: unwrap: %w", err)
	}
	v.Decrypts.Add(1)
	return open(dek, nonce, ct, globalAAD(kid, purpose))
}

func globalAAD(kid, purpose string) []byte {
	return []byte("paymesh-global|" + kid + "|" + purpose)
}
