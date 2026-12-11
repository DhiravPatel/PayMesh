// Package webhook verifies PayMesh webhook signatures (07 §7.2.2).
//
// PayMesh signs every delivery with
//
//	PayMesh-Timestamp: <unix seconds>
//	PayMesh-Signature: v1=<hex HMAC-SHA256(secret, timestamp + "." + raw_body)>[, v1=<...>]
//
// During secret rotation the header carries one v1 value per active secret.
//
//	func handler(w http.ResponseWriter, r *http.Request) {
//	    body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
//	    ev, err := webhook.ConstructEvent(body,
//	        r.Header.Get("PayMesh-Signature"), r.Header.Get("PayMesh-Timestamp"), secret)
//	    if err != nil { w.WriteHeader(400); return }
//	    // dedupe on ev.ID, then handle ev.Type
//	    w.WriteHeader(200)
//	}
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	paymesh "github.com/paymesh/paymesh-go"
)

// DefaultTolerance is the maximum allowed difference between the signature
// timestamp and the current time.
const DefaultTolerance = 300 * time.Second

// Header names used by PayMesh webhook deliveries.
const (
	SignatureHeader = "PayMesh-Signature"
	TimestampHeader = "PayMesh-Timestamp"
	EventIDHeader   = "PayMesh-Event-Id"
)

// Sentinel causes wrapped by *SignatureVerificationError.
var (
	ErrNoSignatures      = errors.New("no v1 signatures found in header")
	ErrInvalidTimestamp  = errors.New("timestamp header is not a unix time in seconds")
	ErrTimestampOutside  = errors.New("timestamp outside the tolerance window")
	ErrSignatureMismatch = errors.New("no signature matches the expected signature")
	ErrInvalidPayload    = errors.New("payload is not a valid event")
	ErrMissingSecret     = errors.New("webhook secret is empty")
)

// SignatureVerificationError is returned when a payload cannot be verified.
// errors.Is(err, webhook.ErrTimestampOutside) etc. identify the cause.
type SignatureVerificationError struct {
	Reason error
	// SignatureHeader is the received PayMesh-Signature header.
	SignatureHeader string
	// Detail is an optional underlying error (e.g. JSON syntax error).
	Detail error
}

func (e *SignatureVerificationError) Error() string {
	if e.Detail != nil {
		return fmt.Sprintf("paymesh webhook: signature verification failed: %v: %v", e.Reason, e.Detail)
	}
	return fmt.Sprintf("paymesh webhook: signature verification failed: %v", e.Reason)
}

// Unwrap returns the reason sentinel.
func (e *SignatureVerificationError) Unwrap() error { return e.Reason }

// Option customises verification.
type Option func(*config)

type config struct {
	tolerance time.Duration
	now       func() time.Time
}

// WithTolerance overrides the 300 s timestamp tolerance. A zero or negative
// value disables the timestamp check (not recommended).
func WithTolerance(d time.Duration) Option { return func(c *config) { c.tolerance = d } }

// WithClock overrides the clock used for the tolerance check (tests).
func WithClock(now func() time.Time) Option { return func(c *config) { c.now = now } }

// ConstructEvent verifies the signature of payload and returns the parsed event.
// payload must be the raw request body exactly as received.
func ConstructEvent(payload []byte, signatureHeader, timestampHeader, secret string, opts ...Option) (*paymesh.Event, error) {
	if err := VerifySignature(payload, signatureHeader, timestampHeader, secret, opts...); err != nil {
		return nil, err
	}
	ev := &paymesh.Event{}
	if err := json.Unmarshal(payload, ev); err != nil {
		return nil, &SignatureVerificationError{Reason: ErrInvalidPayload, SignatureHeader: signatureHeader, Detail: err}
	}
	return ev, nil
}

// ConstructEventWithTolerance is ConstructEvent with an explicit tolerance.
func ConstructEventWithTolerance(payload []byte, signatureHeader, timestampHeader, secret string, tolerance time.Duration) (*paymesh.Event, error) {
	return ConstructEvent(payload, signatureHeader, timestampHeader, secret, WithTolerance(tolerance))
}

// ConstructCustomerMessage verifies the signature of a customer message posted to a message
// endpoint and returns the parsed payload. Messages are signed exactly like webhooks, with the
// endpoint's secret; PayMesh-Event-Id carries the message ID. payload must be the raw request body.
func ConstructCustomerMessage(payload []byte, signatureHeader, timestampHeader, secret string, opts ...Option) (*paymesh.CustomerMessagePayload, error) {
	if err := VerifySignature(payload, signatureHeader, timestampHeader, secret, opts...); err != nil {
		return nil, err
	}
	m := &paymesh.CustomerMessagePayload{}
	if err := json.Unmarshal(payload, m); err != nil {
		return nil, &SignatureVerificationError{Reason: ErrInvalidPayload, SignatureHeader: signatureHeader, Detail: err}
	}
	return m, nil
}

// VerifySignature checks the signature without parsing the payload.
func VerifySignature(payload []byte, signatureHeader, timestampHeader, secret string, opts ...Option) error {
	cfg := config{tolerance: DefaultTolerance, now: time.Now}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	fail := func(reason error) error {
		return &SignatureVerificationError{Reason: reason, SignatureHeader: signatureHeader}
	}
	if secret == "" {
		return fail(ErrMissingSecret)
	}
	sigs := ParseSignatureHeader(signatureHeader)
	if len(sigs) == 0 {
		return fail(ErrNoSignatures)
	}
	tsStr := strings.TrimSpace(timestampHeader)
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return fail(ErrInvalidTimestamp)
	}
	if cfg.tolerance > 0 {
		diff := cfg.now().Unix() - ts
		if diff < 0 {
			diff = -diff
		}
		if time.Duration(diff)*time.Second > cfg.tolerance {
			return fail(ErrTimestampOutside)
		}
	}
	expected := []byte(computeSignature(payload, tsStr, secret))
	matched := false
	for _, s := range sigs {
		// Compare every candidate (no early exit) in constant time.
		if hmac.Equal(expected, []byte(strings.ToLower(s))) {
			matched = true
		}
	}
	if !matched {
		return fail(ErrSignatureMismatch)
	}
	return nil
}

// ParseSignatureHeader returns all v1 values of a PayMesh-Signature header.
// Parts are comma separated and may contain surrounding spaces.
func ParseSignatureHeader(header string) []string {
	var out []string
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		k, v, ok := strings.Cut(part, "=")
		if !ok || strings.TrimSpace(k) != "v1" {
			continue
		}
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// GenerateSignature returns hex(HMAC-SHA256(secret, timestamp + "." + payload)).
// Useful for tests.
func GenerateSignature(payload []byte, secret string, timestamp time.Time) string {
	return computeSignature(payload, strconv.FormatInt(timestamp.Unix(), 10), secret)
}

// GenerateTestHeaders returns PayMesh-Signature and PayMesh-Timestamp values for
// payload signed with each secret (several secrets simulate rotation).
func GenerateTestHeaders(payload []byte, timestamp time.Time, secrets ...string) (signatureHeader, timestampHeader string) {
	parts := make([]string, 0, len(secrets))
	for _, s := range secrets {
		parts = append(parts, "v1="+GenerateSignature(payload, s, timestamp))
	}
	return strings.Join(parts, ", "), strconv.FormatInt(timestamp.Unix(), 10)
}

func computeSignature(payload []byte, timestamp, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}
