//go:build enterprise

// Package licensing verifies Enterprise licences offline (REQ-ED-003).
//
// Licence file format (JSON):
//
//	{
//	  "key_id":    "pmk-2026-1",
//	  "payload":   "<base64url of the payload JSON>",
//	  "signature": "<base64url Ed25519 signature over the decoded payload bytes>"
//	}
//
// The payload is signed as raw bytes, so no JSON canonicalisation is involved:
//
//	{ "id": "lic_...", "licensee": "Acme Pvt Ltd", "edition": "enterprise",
//	  "features": ["advanced_routing", ...] | ["*"], "issued_at": "...", "not_before": "...",
//	  "expires_at": "...", "grace_days": 30 }
//
// Trusted public keys are compiled in (trusted_keys.txt, one "key_id base64-public-key" per
// line); the signing keys never ship with the product (09 §9.1, key inventory). There is no
// call-home. An expired licence degrades gated features to read-only for grace_days (at least
// 30) and then disables them; payment processing is never stopped.
package licensing

import (
	"bufio"
	"crypto/ed25519"
	_ "embed" // trusted_keys.txt
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/paymesh/paymesh/internal/edition"
	"github.com/paymesh/paymesh/internal/stamp"
)

// MinGrace is the minimum grace period after expiry (REQ-ED-003).
const MinGrace = 30 * 24 * time.Hour

//go:embed trusted_keys.txt
var trustedKeysFile string

// File is the on-disk / stored licence envelope.
type File struct {
	KeyID     string `json:"key_id"`
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

// Payload is the signed licence content.
type Payload struct {
	ID        string    `json:"id"`
	Licensee  string    `json:"licensee"`
	Edition   string    `json:"edition"`
	Features  []string  `json:"features"`
	IssuedAt  time.Time `json:"issued_at"`
	NotBefore time.Time `json:"not_before"`
	ExpiresAt time.Time `json:"expires_at"`
	GraceDays int       `json:"grace_days"`
}

// Licence is a verified licence.
type Licence struct {
	File    File
	Payload Payload
	Raw     []byte // the envelope as installed
}

// Keys maps key ids to trusted public keys.
type Keys map[string]ed25519.PublicKey

// TrustedKeys parses the compiled-in key list.
func TrustedKeys() (Keys, error) { return ParseKeys(trustedKeysFile) }

// ParseKeys parses "key_id base64-public-key" lines (# comments allowed).
func ParseKeys(s string) (Keys, error) {
	out := Keys{}
	sc := bufio.NewScanner(strings.NewReader(s))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		id, b64, ok := strings.Cut(line, " ")
		if !ok {
			return nil, fmt.Errorf("trusted keys line %d: want \"key_id base64-key\"", n)
		}
		k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
		if err != nil || len(k) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("trusted keys line %d: invalid Ed25519 public key", n)
		}
		out[strings.TrimSpace(id)] = ed25519.PublicKey(k)
	}
	return out, sc.Err()
}

// Errors.
var (
	ErrFormat     = errors.New("licence file is malformed")
	ErrUnknownKey = errors.New("licence is signed with an unknown key")
	ErrSignature  = errors.New("licence signature is invalid")
	ErrNoKeys     = errors.New("this build has no trusted licence keys")
)

// Parse decodes and verifies a licence envelope. Validity dates are not checked here (see State).
func Parse(raw []byte, keys Keys) (*Licence, error) {
	if len(keys) == 0 {
		return nil, ErrNoKeys
	}
	var f File
	if err := json.Unmarshal(raw, &f); err != nil || f.Payload == "" || f.Signature == "" {
		return nil, ErrFormat
	}
	pub, ok := keys[f.KeyID]
	if !ok {
		return nil, ErrUnknownKey
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(f.Payload, "="))
	if err != nil {
		return nil, ErrFormat
	}
	sig, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(f.Signature, "="))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, ErrFormat
	}
	if !ed25519.Verify(pub, payload, sig) {
		return nil, ErrSignature
	}
	var p Payload
	if err := json.Unmarshal(payload, &p); err != nil {
		return nil, ErrFormat
	}
	if p.ID == "" || p.Edition != "enterprise" || p.ExpiresAt.IsZero() {
		return nil, fmt.Errorf("%w: id, edition=enterprise and expires_at are required", ErrFormat)
	}
	return &Licence{File: f, Payload: p, Raw: raw}, nil
}

// Sign builds a licence envelope (for the vendor's signing tool and tests).
func Sign(p Payload, keyID string, priv ed25519.PrivateKey) ([]byte, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	f := File{KeyID: keyID, Payload: base64.RawURLEncoding.EncodeToString(b),
		Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, b))}
	return json.MarshalIndent(f, "", "  ")
}

// Grace returns the grace period (never below MinGrace).
func (l *Licence) Grace() time.Duration {
	return max(time.Duration(l.Payload.GraceDays)*24*time.Hour, MinGrace)
}

// State returns the licence state at now.
func (l *Licence) State(now time.Time) string {
	switch {
	case !l.Payload.NotBefore.IsZero() && now.Before(l.Payload.NotBefore):
		return edition.StateInvalid
	case now.Before(l.Payload.ExpiresAt):
		return edition.StateValid
	case now.Before(l.Payload.ExpiresAt.Add(l.Grace())):
		return edition.StateGrace
	}
	return edition.StateExpired
}

func (l *Licence) has(feature string) bool {
	return slices.Contains(l.Payload.Features, "*") || slices.Contains(l.Payload.Features, feature)
}

// Provider is the Enterprise edition.Provider. It holds at most one licence and evaluates its
// state against the clock on every call, so expiry needs no background job.
type Provider struct {
	mu      sync.RWMutex
	lic     *Licence
	problem string
	now     func() time.Time
}

// NewProvider returns a provider with no licence installed.
func NewProvider(now func() time.Time) *Provider {
	if now == nil {
		now = time.Now
	}
	return &Provider{now: now}
}

// Install sets the licence (nil clears it) and records a problem to report.
func (p *Provider) Install(l *Licence, problem string) {
	p.mu.Lock()
	p.lic, p.problem = l, problem
	p.mu.Unlock()
}

// Status implements edition.Provider.
func (p *Provider) Status() edition.Status {
	p.mu.RLock()
	l, problem := p.lic, p.problem
	p.mu.RUnlock()
	st := edition.Status{Object: "license", Edition: "enterprise", State: edition.StateNone, Features: []string{}, BuildTagged: true,
		Problem: problem}
	if l == nil {
		if problem != "" {
			st.State = edition.StateInvalid
		}
		return st
	}
	pl := l.Payload
	st.State, st.LicenceID, st.Licensee = l.State(p.now()), pl.ID, pl.Licensee
	if slices.Contains(pl.Features, "*") {
		st.Features = slices.Clone(edition.Features)
	} else {
		st.Features = slices.Clone(pl.Features)
	}
	issued, nb, exp, grace := pl.IssuedAt, pl.NotBefore, pl.ExpiresAt, pl.ExpiresAt.Add(l.Grace())
	if !issued.IsZero() {
		st.IssuedAt = stamp.Ptr(&issued)
	}
	if !nb.IsZero() {
		st.NotBefore = stamp.Ptr(&nb)
	}
	st.ExpiresAt, st.GraceUntil = stamp.Ptr(&exp), stamp.Ptr(&grace)
	if st.State == edition.StateInvalid && st.Problem == "" {
		st.Problem = "the licence is not valid yet"
	}
	return st
}

// Enabled implements edition.Provider.
func (p *Provider) Enabled(feature string) bool {
	p.mu.RLock()
	l := p.lic
	p.mu.RUnlock()
	if l == nil || !l.has(feature) {
		return false
	}
	s := l.State(p.now())
	return s == edition.StateValid || s == edition.StateGrace
}

// Writable implements edition.Provider.
func (p *Provider) Writable(feature string) bool {
	p.mu.RLock()
	l := p.lic
	p.mu.RUnlock()
	return l != nil && l.has(feature) && l.State(p.now()) == edition.StateValid
}
