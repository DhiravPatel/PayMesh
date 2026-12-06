//go:build enterprise

package licensing

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/edition"
)

func keys(t *testing.T) (Keys, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ParseKeys("# test\nk1 " + base64.StdEncoding.EncodeToString(pub) + "\n")
	if err != nil {
		t.Fatal(err)
	}
	return k, priv
}

func TestVerifyAndStates(t *testing.T) {
	k, priv := keys(t)
	t0 := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	raw, err := Sign(Payload{ID: "lic_1", Licensee: "Acme", Edition: "enterprise", Features: []string{edition.FeatureAdvancedRouting},
		IssuedAt: t0, ExpiresAt: t0.Add(365 * 24 * time.Hour), GraceDays: 7}, "k1", priv)
	if err != nil {
		t.Fatal(err)
	}
	l, err := Parse(raw, k)
	if err != nil {
		t.Fatal(err)
	}
	if l.Grace() != MinGrace {
		t.Fatal("grace below 30 days must be raised to 30 days (REQ-ED-003)")
	}
	now := t0
	p := NewProvider(func() time.Time { return now })
	p.Install(l, "")
	if !p.Enabled(edition.FeatureAdvancedRouting) || !p.Writable(edition.FeatureAdvancedRouting) || p.Enabled(edition.FeatureSSO) {
		t.Fatal("valid licence features")
	}
	now = t0.Add(366 * 24 * time.Hour)
	if st := p.Status(); st.State != edition.StateGrace {
		t.Fatalf("state %s", st.State)
	}
	if !p.Enabled(edition.FeatureAdvancedRouting) || p.Writable(edition.FeatureAdvancedRouting) {
		t.Fatal("grace: read-only")
	}
	now = t0.Add(400 * 24 * time.Hour)
	if p.Enabled(edition.FeatureAdvancedRouting) || p.Status().State != edition.StateExpired {
		t.Fatal("expired licence must disable gated features")
	}
}

func TestRejects(t *testing.T) {
	k, priv := keys(t)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	good := Payload{ID: "lic_1", Edition: "enterprise", ExpiresAt: time.Now().Add(time.Hour)}
	forged, _ := Sign(good, "k1", other)
	if _, err := Parse(forged, k); !errors.Is(err, ErrSignature) {
		t.Fatalf("forged: %v", err)
	}
	unknown, _ := Sign(good, "k9", priv)
	if _, err := Parse(unknown, k); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("unknown key: %v", err)
	}
	if _, err := Parse([]byte(`{"key_id":"k1"}`), k); !errors.Is(err, ErrFormat) {
		t.Fatalf("format: %v", err)
	}
	if _, err := Parse(forged, Keys{}); !errors.Is(err, ErrNoKeys) {
		t.Fatalf("no keys: %v", err)
	}
	community, _ := Sign(Payload{ID: "lic_2", Edition: "community", ExpiresAt: time.Now().Add(time.Hour)}, "k1", priv)
	if _, err := Parse(community, k); !errors.Is(err, ErrFormat) {
		t.Fatalf("edition: %v", err)
	}
	if _, err := ParseKeys("k1 not-base64!"); err == nil {
		t.Fatal("bad key accepted")
	}
	if _, err := TrustedKeys(); err != nil {
		t.Fatalf("compiled-in key list must parse: %v", err)
	}
}
