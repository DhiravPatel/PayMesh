package adaptersdk

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"sync"
)

const redacted = "[REDACTED]"

// Secret holds decrypted secret bytes. It zeroes its buffer on Close and never prints its
// value (09 §9.1.3): String, GoString, MarshalJSON, Format and LogValue all yield [REDACTED].
type Secret struct {
	mu  sync.Mutex
	buf []byte
}

// NewSecret copies b into a new Secret. The caller should zero b if it is sensitive.
func NewSecret(b []byte) *Secret {
	c := make([]byte, len(b))
	copy(c, b)
	return &Secret{buf: c}
}

// Bytes returns the secret bytes. The returned slice is only valid until Close.
func (s *Secret) Bytes() []byte {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf
}

// Reveal returns the secret as a string for use in an outgoing request header or body.
// The string cannot be zeroed; use it only for the duration of the call.
func (s *Secret) Reveal() string { return string(s.Bytes()) }

// Empty reports whether the secret is nil or has no bytes.
func (s *Secret) Empty() bool { return s == nil || len(s.Bytes()) == 0 }

// Equal compares in constant time.
func (s *Secret) Equal(b []byte) bool { return subtle.ConstantTimeCompare(s.Bytes(), b) == 1 }

// Close zeroes the buffer.
func (s *Secret) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.buf {
		s.buf[i] = 0
	}
	s.buf = nil
}

// String implements fmt.Stringer as [REDACTED].
func (s *Secret) String() string { return redacted }

// GoString implements fmt.GoStringer as [REDACTED].
func (s *Secret) GoString() string { return redacted }

// Format implements fmt.Formatter so that every verb prints [REDACTED].
func (s *Secret) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

// MarshalJSON renders [REDACTED].
func (s *Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// MarshalText renders [REDACTED].
func (s *Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// LogValue implements slog.LogValuer.
func (s *Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// StaticCredentials is a CredentialAccessor backed by an in-memory map. For tests, fixtures
// and the plugin protocol (credentials passed per call). Never use it for long-lived storage.
type StaticCredentials map[string]string

// Get returns a copy of the named credential.
func (m StaticCredentials) Get(_ context.Context, name string) (*Secret, error) {
	v, ok := m[name]
	if !ok {
		return nil, fmt.Errorf("credential %q not configured", name)
	}
	return NewSecret([]byte(v)), nil
}

// GetString fetches a credential and returns it as a string, closing the Secret.
// Convenience for adapters that must put the value in a header.
func GetString(ctx context.Context, c CredentialAccessor, name string) (string, error) {
	if c == nil {
		return "", fmt.Errorf("credential %q: no credential accessor", name)
	}
	s, err := c.Get(ctx, name)
	if err != nil {
		return "", err
	}
	defer s.Close()
	return s.Reveal(), nil
}
