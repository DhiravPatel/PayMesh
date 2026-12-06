package adaptersdk

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// HMACSHA256 computes HMAC-SHA256(key, msg).
func HMACSHA256(key, msg []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(msg)
	return m.Sum(nil)
}

// HMACSHA512 computes HMAC-SHA512(key, msg).
func HMACSHA512(key, msg []byte) []byte {
	m := hmac.New(sha512.New, key)
	m.Write(msg)
	return m.Sum(nil)
}

// SHA512Hex returns hex(SHA-512(s)) — used by hash-chain schemes such as PayU.
func SHA512Hex(s string) string {
	h := sha512.Sum512([]byte(s))
	return hex.EncodeToString(h[:])
}

// SHA256Hex returns hex(SHA-256(s)).
func SHA256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// EqualHex compares an expected MAC with a hex-encoded candidate in constant time.
func EqualHex(expected []byte, candidateHex string) bool {
	got, err := hex.DecodeString(strings.TrimSpace(candidateHex))
	if err != nil {
		return false
	}
	return hmac.Equal(expected, got)
}

// EqualBase64 compares an expected MAC with a base64 (std or URL) candidate in constant time.
func EqualBase64(expected []byte, candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if got, err := enc.DecodeString(candidate); err == nil {
			return hmac.Equal(expected, got)
		}
	}
	return false
}

// EqualString compares two strings in constant time.
func EqualString(a, b string) bool { return hmac.Equal([]byte(a), []byte(b)) }

// CheckReplayWindow returns ErrReplayWindow when |now − ts| > window.
func CheckReplayWindow(ts, now time.Time, window time.Duration) error {
	if window <= 0 {
		return nil
	}
	d := now.Sub(ts)
	if d < 0 {
		d = -d
	}
	if d > window {
		return fmt.Errorf("%w: skew %s > %s", ErrReplayWindow, d.Round(time.Second), window)
	}
	return nil
}

// DedupeHash builds a stable dedupe key from parts when the provider has no event ID
// (07 §7.1.2): hex(SHA-256(parts joined by 0x1f)).
func DedupeHash(parts ...string) string {
	h := sha256.New()
	for i, p := range parts {
		if i > 0 {
			h.Write([]byte{0x1f})
		}
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// IdempotencyKeyFor derives a deterministic provider idempotency key from an operation ID,
// truncated to maxLen (0 = no limit). Same operation → same key across retries and restarts.
func IdempotencyKeyFor(operationID string, maxLen int) string {
	k := "pm-" + operationID
	if maxLen > 0 && len(k) > maxLen {
		h := sha256.New()
		h.Write([]byte(operationID))
		k = hex.EncodeToString(h.Sum(nil))
		if len(k) > maxLen {
			k = k[:maxLen]
		}
	}
	return k
}

// StatusMap is a total mapping from documented provider statuses to normalized states.
// Adapters keep mapping tables as data, not if-chains (05 §5.8).
type StatusMap[T comparable] map[string]T

// Lookup maps a raw status (case-sensitive) and reports whether it is documented.
func (m StatusMap[T]) Lookup(raw string) (T, bool) {
	v, ok := m[raw]
	return v, ok
}

// ErrorMap maps provider error codes to normalized failure codes. Unmapped codes return
// FailUnknown and ok=false; the core emits paymesh_adapter_unmapped_code_total (REQ-ERR-002).
type ErrorMap map[string]FailureCode

// Map returns the normalized failure for a provider code.
func (m ErrorMap) Map(providerCode, message string) (*Failure, bool) {
	if c, ok := m[providerCode]; ok {
		return NewFailure(c, providerCode, message), true
	}
	return NewFailure(FailUnknown, providerCode, message), false
}
