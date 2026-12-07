// Package pepper identifies the deployment secret pepper (PAYMESH_SECRET_PEPPER) and the one
// being rotated away from (PAYMESH_SECRET_PEPPER_PREVIOUS). Values keyed by a pepper (API key
// verifiers, password hashes, blocklist hashes) record its ID, so `paymesh keys pepper-status`
// can tell when nothing depends on the previous pepper any more.
package pepper

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// ID is the fingerprint of a pepper: 12 hex characters of HMAC-SHA256(pepper, "paymesh-pepper-id").
// It reveals nothing about the pepper. Empty for an empty pepper.
func ID(p []byte) string {
	if len(p) == 0 {
		return ""
	}
	m := hmac.New(sha256.New, p)
	m.Write([]byte("paymesh-pepper-id"))
	return hex.EncodeToString(m.Sum(nil)[:6])
}

// Set is the current pepper and, during a rotation, the previous one.
type Set struct {
	Current  []byte
	Previous []byte
}

// ID is the current pepper's fingerprint.
func (s Set) ID() string { return ID(s.Current) }

// PreviousID is the previous pepper's fingerprint (empty outside a rotation).
func (s Set) PreviousID() string { return ID(s.Previous) }

// Rotating reports whether a previous pepper is configured.
func (s Set) Rotating() bool { return len(s.Previous) > 0 }

// All returns the current pepper, then the previous one when rotating.
func (s Set) All() [][]byte {
	if s.Rotating() {
		return [][]byte{s.Current, s.Previous}
	}
	return [][]byte{s.Current}
}
