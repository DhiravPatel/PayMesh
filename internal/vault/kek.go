// Package vault implements envelope encryption for provider credentials, webhook secrets and
// PII fields (spec 09 §9.1). A key-encryption key (KEK) that never touches the database wraps a
// per-tenant data-encryption key (DEK); the DEK encrypts each value with AES-256-GCM and an AAD
// binding the ciphertext to tenant, environment, object, field and key version.
package vault

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"
)

// KEK wraps and unwraps DEKs.
type KEK interface {
	// ID identifies the key (stored in data_keys.kek_id) without revealing it.
	ID() string
	Wrap(ctx context.Context, dek []byte) ([]byte, error)
	Unwrap(ctx context.Context, wrapped []byte) ([]byte, error)
}

// LocalKEK is a 32-byte master key held in memory (file or env provider).
type LocalKEK struct {
	aead cipher.AEAD
	id   string
}

// NewLocalKEK builds a KEK from 32 raw bytes.
func NewLocalKEK(key []byte) (*LocalKEK, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("master key must be exactly 32 bytes, got %d", len(key))
	}
	if allZero(key) {
		return nil, errors.New("master key is all zero bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// The ID is a hash of a derived value, so it can be logged without weakening the key.
	h := sha256.Sum256(append([]byte("paymesh-kek-id\x00"), key...))
	return &LocalKEK{aead: aead, id: "local:" + hex.EncodeToString(h[:8])}, nil
}

func allZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}

// LoadKeyFile reads a master key file. It accepts 32 raw bytes, or 32 bytes encoded as base64 or
// hex (with optional trailing newline). Files readable by group/others are rejected on Unix
// (TST-SEC-005: fail closed).
func LoadKeyFile(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("master key file: %w", err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("master key file %s has permissions %o: it must not be readable by group or others (chmod 0400)", path, st.Mode().Perm())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("master key file: %w", err)
	}
	return DecodeKey(b)
}

// DecodeKey decodes raw/base64/hex 32-byte keys.
func DecodeKey(b []byte) ([]byte, error) {
	if len(b) == 32 {
		return append([]byte(nil), b...), nil
	}
	s := strings.TrimSpace(string(b))
	if k, err := base64.StdEncoding.DecodeString(s); err == nil && len(k) == 32 {
		return k, nil
	}
	if k, err := hex.DecodeString(s); err == nil && len(k) == 32 {
		return k, nil
	}
	return nil, errors.New("master key must be 32 bytes (raw, base64 or hex)")
}

// GenerateKey returns 32 random bytes (paymesh init / keys generate).
func GenerateKey() ([]byte, error) {
	k := make([]byte, 32)
	_, err := io.ReadFull(rand.Reader, k)
	return k, err
}

var kekAAD = []byte("paymesh-dek-v1")

// ID implements KEK.
func (k *LocalKEK) ID() string { return k.id }

// Wrap implements KEK: nonce || ciphertext.
func (k *LocalKEK) Wrap(_ context.Context, dek []byte) ([]byte, error) {
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return k.aead.Seal(nonce, nonce, dek, kekAAD), nil
}

// Unwrap implements KEK.
func (k *LocalKEK) Unwrap(_ context.Context, wrapped []byte) ([]byte, error) {
	n := k.aead.NonceSize()
	if len(wrapped) < n+k.aead.Overhead() {
		return nil, errors.New("wrapped DEK too short")
	}
	out, err := k.aead.Open(nil, wrapped[:n], wrapped[n:], kekAAD)
	if err != nil {
		return nil, errors.New("cannot unwrap DEK: wrong master key or corrupted data key")
	}
	return out, nil
}

// TransitKEK delegates wrapping to HashiCorp Vault / OpenBao Transit; the KEK never leaves Vault.
type TransitKEK struct {
	Addr   string
	Key    string
	Token  string
	Client *http.Client
}

// ID implements KEK.
func (t *TransitKEK) ID() string { return "vault_transit:" + t.Key }

func (t *TransitKEK) call(ctx context.Context, op string, body map[string]string) (map[string]any, error) {
	b, _ := json.Marshal(body)
	url := strings.TrimRight(t.Addr, "/") + "/v1/transit/" + op + "/" + t.Key
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Vault-Token", t.Token)
	req.Header.Set("Content-Type", "application/json")
	c := t.Client
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("vault transit %s: %w", op, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("vault transit %s: HTTP %d", op, resp.StatusCode)
	}
	var out struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("vault transit %s: %w", op, err)
	}
	return out.Data, nil
}

// Wrap implements KEK.
func (t *TransitKEK) Wrap(ctx context.Context, dek []byte) ([]byte, error) {
	d, err := t.call(ctx, "encrypt", map[string]string{"plaintext": base64.StdEncoding.EncodeToString(dek)})
	if err != nil {
		return nil, err
	}
	ct, _ := d["ciphertext"].(string)
	if ct == "" {
		return nil, errors.New("vault transit encrypt: empty ciphertext")
	}
	return []byte(ct), nil
}

// Unwrap implements KEK.
func (t *TransitKEK) Unwrap(ctx context.Context, wrapped []byte) ([]byte, error) {
	d, err := t.call(ctx, "decrypt", map[string]string{"ciphertext": string(wrapped)})
	if err != nil {
		return nil, err
	}
	pt, _ := d["plaintext"].(string)
	return base64.StdEncoding.DecodeString(pt)
}

// Probe verifies the KEK works (readiness, doctor).
func Probe(ctx context.Context, k KEK) error {
	dek := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, dek); err != nil {
		return err
	}
	w, err := k.Wrap(ctx, dek)
	if err != nil {
		return err
	}
	got, err := k.Unwrap(ctx, w)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, dek) {
		return errors.New("KEK round trip mismatch")
	}
	return nil
}
