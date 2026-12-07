package adaptersdk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// ErrorClass classifies transport/protocol errors (05 §5.3.2).
type ErrorClass int

// Error classes.
const (
	ErrTimeout             ErrorClass = iota + 1 // deadline exceeded after request write began
	ErrConnect                                   // DNS/TCP/TLS failure before request write
	ErrRateLimited                               // provider 429 or documented throttle response
	ErrProviderUnavailable                       // provider 5xx / maintenance
	ErrAuthentication                            // credentials rejected
	ErrBadRequest                                // provider rejected request as invalid (our bug or config)
	ErrNotFound                                  // reference not found (status inquiry)
	ErrProtocol                                  // unparseable response, schema mismatch
	ErrUnsupported                               // capability not supported
	ErrCanceled                                  // context canceled by core
)

var classNames = map[ErrorClass]string{
	ErrTimeout: "timeout", ErrConnect: "connect", ErrRateLimited: "rate_limited",
	ErrProviderUnavailable: "provider_unavailable", ErrAuthentication: "authentication",
	ErrBadRequest: "bad_request", ErrNotFound: "not_found", ErrProtocol: "protocol",
	ErrUnsupported: "unsupported", ErrCanceled: "canceled",
}

// String returns the stable lowercase name used in metrics and logs.
func (c ErrorClass) String() string {
	if s, ok := classNames[c]; ok {
		return s
	}
	return "unknown"
}

// ParseErrorClass parses a class name (used by the plugin protocol).
func ParseErrorClass(s string) ErrorClass {
	for k, v := range classNames {
		if v == s {
			return k
		}
	}
	return ErrProtocol
}

// Reach says whether a request may have reached the provider.
type Reach string

// Reach values.
const (
	ReachNo    Reach = "no"
	ReachYes   Reach = "yes"
	ReachMaybe Reach = "maybe"
)

// AdapterError is the only error type adapters return (05 §5.3.2). Messages must not contain
// secrets or PII.
type AdapterError struct {
	Class              ErrorClass
	ReachedProvider    Reach
	RetryableSameOp    bool // safe to resend the same operation with the same idempotency key
	RetryAfter         time.Duration
	ProviderHTTPStatus int
	ProviderCode       string
	// NotProcessed is true when the provider documents that the request was not processed
	// (e.g. 400 validation, 401, 429, or a documented "not processed" 5xx). The core then
	// treats the failure as definitive even though ReachedProvider is Yes.
	NotProcessed bool
	Err          error
}

// Error implements error.
func (e *AdapterError) Error() string {
	msg := fmt.Sprintf("adapter error class=%s reached=%s", e.Class, e.ReachedProvider)
	if e.ProviderHTTPStatus != 0 {
		msg += " http=" + strconv.Itoa(e.ProviderHTTPStatus)
	}
	if e.ProviderCode != "" {
		msg += " code=" + e.ProviderCode
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// Unwrap returns the wrapped error.
func (e *AdapterError) Unwrap() error { return e.Err }

// AsAdapterError extracts an *AdapterError. Any other non-nil error is treated as a protocol
// error that may have reached the provider (the safe assumption).
func AsAdapterError(err error) *AdapterError {
	if err == nil {
		return nil
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &AdapterError{Class: ErrTimeout, ReachedProvider: ReachMaybe, Err: err}
	}
	if errors.Is(err, context.Canceled) {
		return &AdapterError{Class: ErrCanceled, ReachedProvider: ReachMaybe, Err: err}
	}
	return &AdapterError{Class: ErrProtocol, ReachedProvider: ReachMaybe, Err: err}
}

// Definitive reports whether the error proves that the provider did not process the request.
func (e *AdapterError) Definitive() bool {
	if e == nil {
		return false
	}
	return e.ReachedProvider == ReachNo || e.NotProcessed
}

// Sentinel errors for webhook verification.
var (
	ErrInvalidSignature = errors.New("webhook signature invalid")
	ErrReplayWindow     = errors.New("webhook timestamp outside replay window")
	ErrMissingSecret    = errors.New("webhook secret not configured")
)

// HTTPStatusError builds an AdapterError for a non-2xx provider HTTP response using the
// default rules of 05 §5.3.2. Adapters can override NotProcessed when the provider documents
// a 5xx as "not processed".
func HTTPStatusError(status int, providerCode string, retryAfter time.Duration, err error) *AdapterError {
	ae := &AdapterError{ProviderHTTPStatus: status, ProviderCode: providerCode, RetryAfter: retryAfter, Err: err}
	switch {
	case status == http.StatusTooManyRequests:
		ae.Class, ae.ReachedProvider, ae.NotProcessed = ErrRateLimited, ReachYes, true
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		ae.Class, ae.ReachedProvider, ae.NotProcessed = ErrAuthentication, ReachYes, true
	case status == http.StatusNotFound:
		ae.Class, ae.ReachedProvider, ae.NotProcessed = ErrNotFound, ReachYes, true
	case status >= 400 && status < 500:
		ae.Class, ae.ReachedProvider, ae.NotProcessed = ErrBadRequest, ReachYes, true
	case status >= 500:
		ae.Class, ae.ReachedProvider = ErrProviderUnavailable, ReachMaybe
	default:
		ae.Class, ae.ReachedProvider = ErrProtocol, ReachMaybe
	}
	return ae
}

// MaxRetryAfter caps a provider's Retry-After. Larger values (or values that would overflow a
// time.Duration) are treated as this cap rather than trusted as given.
const MaxRetryAfter = 24 * time.Hour

// ParseRetryAfter parses a Retry-After header in seconds (HTTP-date is also accepted). The
// result is never negative and never above MaxRetryAfter.
func ParseRetryAfter(h string, now time.Time) time.Duration {
	if h == "" {
		return 0
	}
	if s, err := strconv.ParseUint(h, 10, 64); err == nil {
		if s >= uint64(MaxRetryAfter/time.Second) {
			return MaxRetryAfter
		}
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(h); err == nil {
		if d := t.Sub(now); d > 0 {
			return min(d, MaxRetryAfter)
		}
	}
	return 0
}
