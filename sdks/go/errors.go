package paymesh

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// ErrorKind is the SDK error class of an *Error. It corresponds to the error
// types named in the PayMesh SDK principles (InvalidRequestError, ...).
type ErrorKind string

// Error kinds.
const (
	KindInvalidRequest ErrorKind = "InvalidRequestError"
	KindAuthentication ErrorKind = "AuthenticationError"
	KindPermission     ErrorKind = "PermissionError"
	KindRateLimit      ErrorKind = "RateLimitError"
	KindIdempotency    ErrorKind = "IdempotencyError"
	KindPayment        ErrorKind = "PaymentError"
	KindAPI            ErrorKind = "APIError"
	KindConnection     ErrorKind = "ConnectionError"
)

// ErrorType is the "type" field of the API error envelope.
type ErrorType string

// API error types (04 §4.2). Unknown values are preserved as-is.
const (
	ErrorTypeInvalidRequest ErrorType = "invalid_request_error"
	ErrorTypeAuthentication ErrorType = "authentication_error"
	ErrorTypePermission     ErrorType = "permission_error"
	ErrorTypeRateLimit      ErrorType = "rate_limit_error"
	ErrorTypePayment        ErrorType = "payment_error"
	ErrorTypeProvider       ErrorType = "provider_error"
	ErrorTypeAPI            ErrorType = "api_error"
)

// Error codes the SDK treats specially.
const (
	CodeIdempotencyKeyReused         = "idempotency_key_reused"
	CodeIdempotencyRequestInProgress = "idempotency_request_in_progress"
	CodeIdempotencyKeyRequired       = "idempotency_key_required"
)

// sentinel is the target type for errors.Is checks on error kinds.
type sentinel struct{ kind ErrorKind }

func (s *sentinel) Error() string { return "paymesh: " + string(s.kind) }

// Sentinels for errors.Is(err, paymesh.ErrRateLimit) style checks. Every *Error
// matches exactly one of them (its Kind); *ConnectionError matches ErrConnection.
var (
	ErrInvalidRequest error = &sentinel{KindInvalidRequest}
	ErrAuthentication error = &sentinel{KindAuthentication}
	ErrPermission     error = &sentinel{KindPermission}
	ErrRateLimit      error = &sentinel{KindRateLimit}
	ErrIdempotency    error = &sentinel{KindIdempotency}
	ErrPayment        error = &sentinel{KindPayment}
	ErrAPI            error = &sentinel{KindAPI}
	ErrConnection     error = &sentinel{KindConnection}
)

// ProviderErrorInfo is present when an error originated at a provider.
type ProviderErrorInfo struct {
	Code         string `json:"code,omitempty"`
	ConnectionID string `json:"connection_id,omitempty"`
	ProviderCode string `json:"provider_code,omitempty"`
	RawCode      string `json:"raw_code,omitempty"`
}

// Error is returned for every non-2xx HTTP response.
//
// Kind maps the response to the SDK error classes:
//
//	code idempotency_*                       -> KindIdempotency  (IdempotencyError)
//	401 / authentication_error               -> KindAuthentication
//	403 / permission_error                   -> KindPermission
//	429 / rate_limit_error                   -> KindRateLimit
//	402 / payment_error                      -> KindPayment
//	400/404/409/413/422 / invalid_request    -> KindInvalidRequest
//	anything else (5xx, provider_error, ...) -> KindAPI
//
// Use errors.As(err, &apiErr) to inspect fields, or errors.Is(err, paymesh.ErrRateLimit).
type Error struct {
	Kind       ErrorKind
	Type       ErrorType
	Code       string
	Message    string
	Param      string
	RequestID  string
	Retryable  bool
	HTTPStatus int
	DocURL     string
	Provider   *ProviderErrorInfo
	Details    map[string]any
	// Raw is the unmodified response body.
	Raw []byte
	// Header holds the response headers.
	Header http.Header
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("paymesh: ")
	if e.Code != "" {
		b.WriteString(e.Code)
	} else {
		b.WriteString(string(e.Kind))
	}
	fmt.Fprintf(&b, " (HTTP %d)", e.HTTPStatus)
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	if e.Param != "" {
		fmt.Fprintf(&b, " [param=%s]", e.Param)
	}
	if e.RequestID != "" {
		fmt.Fprintf(&b, " [request_id=%s]", e.RequestID)
	}
	return b.String()
}

// Is reports whether target is the sentinel of e's Kind.
func (e *Error) Is(target error) bool {
	s, ok := target.(*sentinel)
	return ok && s.kind == e.Kind
}

// ConnectionError is returned when no HTTP response was received (DNS, refused
// connection, reset, timeout) after all retries were exhausted.
type ConnectionError struct {
	// Err is the underlying transport error.
	Err error
	// Timeout is true when the attempt hit its timeout.
	Timeout bool
	// Attempts is the number of attempts made.
	Attempts int
}

func (e *ConnectionError) Error() string {
	return fmt.Sprintf("paymesh: connection error after %d attempt(s): %v", e.Attempts, e.Err)
}

// Unwrap returns the underlying transport error.
func (e *ConnectionError) Unwrap() error { return e.Err }

// Is matches ErrConnection.
func (e *ConnectionError) Is(target error) bool { return target == ErrConnection }

// Code returns "connection_error" or "timeout" for symmetry with *Error.
func (e *ConnectionError) Code() string {
	if e.Timeout {
		return "timeout"
	}
	return "connection_error"
}

type errorEnvelope struct {
	Error *struct {
		Type      ErrorType          `json:"type"`
		Code      string             `json:"code"`
		Message   string             `json:"message"`
		Param     string             `json:"param"`
		RequestID string             `json:"request_id"`
		Retryable *bool              `json:"retryable"`
		DocURL    string             `json:"doc_url"`
		Provider  *ProviderErrorInfo `json:"provider"`
		Details   map[string]any     `json:"details"`
	} `json:"error"`
}

func newAPIError(status int, header http.Header, body []byte) *Error {
	e := &Error{HTTPStatus: status, Raw: body, Header: header}
	var env errorEnvelope
	if json.Unmarshal(body, &env) == nil && env.Error != nil {
		x := env.Error
		e.Type, e.Code, e.Message, e.Param = x.Type, x.Code, x.Message, x.Param
		e.RequestID, e.DocURL, e.Provider, e.Details = x.RequestID, x.DocURL, x.Provider, x.Details
		if x.Retryable != nil {
			e.Retryable = *x.Retryable
		} else {
			e.Retryable = shouldRetryStatus(status, e.Code)
		}
	} else {
		e.Message = strings.TrimSpace(string(body))
		if len(e.Message) > 500 {
			e.Message = e.Message[:500]
		}
		if e.Message == "" {
			e.Message = http.StatusText(status)
		}
		e.Retryable = shouldRetryStatus(status, "")
	}
	if e.RequestID == "" && header != nil {
		e.RequestID = header.Get("PayMesh-Request-Id")
	}
	e.Kind = classify(status, e.Type, e.Code)
	return e
}

func classify(status int, typ ErrorType, code string) ErrorKind {
	switch {
	case code == CodeIdempotencyKeyReused || code == CodeIdempotencyRequestInProgress || code == CodeIdempotencyKeyRequired:
		return KindIdempotency
	case status == http.StatusUnauthorized || typ == ErrorTypeAuthentication:
		return KindAuthentication
	case status == http.StatusForbidden || typ == ErrorTypePermission:
		return KindPermission
	case status == http.StatusTooManyRequests || typ == ErrorTypeRateLimit:
		return KindRateLimit
	case status == http.StatusPaymentRequired || typ == ErrorTypePayment:
		return KindPayment
	case status == 400 || status == 404 || status == 409 || status == 413 || status == 422 || typ == ErrorTypeInvalidRequest:
		return KindInvalidRequest
	default:
		return KindAPI
	}
}

// shouldRetryStatus implements the SDK retry policy for HTTP responses.
func shouldRetryStatus(status int, code string) bool {
	switch {
	case status == http.StatusConflict:
		return code == CodeIdempotencyRequestInProgress
	case status == http.StatusTooManyRequests:
		return true
	case status >= 500:
		return true
	}
	return false
}
