package webhooks

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Outbound header names (07 §7.2.2, IMPLEMENTATION_NOTES §4).
const (
	HeaderSignature = "PayMesh-Signature"
	HeaderTimestamp = "PayMesh-Timestamp"
	HeaderEventID   = "PayMesh-Event-Id"
	// UserAgent is the spec value of 07 §7.2.2.
	UserAgent = "PayMesh-Webhooks/2.0"
)

// SignatureTolerance is the timestamp tolerance merchants apply (07 §7.2.2).
const SignatureTolerance = 300 * time.Second

// secretPrefix marks endpoint signing secrets.
const secretPrefix = "whsec_"

// NewSecret returns a fresh endpoint signing secret: whsec_ + 32 random bytes, base64url.
func NewSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return secretPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// Sign returns one signature element: "v1=" + hex(HMAC-SHA256(secret, timestamp + "." + body)).
// The secret is used exactly as shown to the merchant (the whole whsec_... string), so SDK
// verification needs no decoding step.
func Sign(secret []byte, timestamp int64, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(strconv.FormatInt(timestamp, 10)))
	m.Write([]byte{'.'})
	m.Write(body)
	return "v1=" + hex.EncodeToString(m.Sum(nil))
}

// SignatureHeader signs body with every secret (the active secret first, then previous
// secrets still inside their rotation overlap, REQ-WHO-004) and joins the elements with ", ".
func SignatureHeader(secrets [][]byte, timestamp int64, body []byte) string {
	parts := make([]string, 0, len(secrets))
	for _, s := range secrets {
		parts = append(parts, Sign(s, timestamp, body))
	}
	return strings.Join(parts, ", ")
}

// Verification errors.
var (
	ErrNoSignature      = errors.New("webhooks: no v1 signature in header")
	ErrSignatureInvalid = errors.New("webhooks: signature does not match")
	ErrTimestamp        = errors.New("webhooks: timestamp outside tolerance")
)

// Verify checks a PayMesh-Signature header exactly as the server SDKs do (07 §7.2.2): collect
// every v1 value, reject when |now - timestamp| > tolerance, accept when any value matches in
// constant time. Used by tests and by `paymesh listen`.
func Verify(header, timestamp string, body, secret []byte, tolerance time.Duration, now time.Time) error {
	ts, err := strconv.ParseInt(strings.TrimSpace(timestamp), 10, 64)
	if err != nil {
		return ErrTimestamp
	}
	if d := now.Sub(time.Unix(ts, 0)); d > tolerance || d < -tolerance {
		return ErrTimestamp
	}
	want := []byte(Sign(secret, ts, body))
	found := false
	for _, p := range strings.Split(header, ",") {
		p = strings.TrimSpace(p)
		if !strings.HasPrefix(p, "v1=") {
			continue
		}
		found = true
		if hmac.Equal([]byte(p), want) {
			return nil
		}
	}
	if !found {
		return ErrNoSignature
	}
	return ErrSignatureInvalid
}
