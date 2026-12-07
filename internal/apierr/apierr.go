// Package apierr defines the API error catalogue (spec 04 §4.12) shared by the domain engines
// and the HTTP layer. Engines return *Error values; the HTTP layer renders them as the error
// envelope of 04 §4.2. Any other error is rendered as internal_error without detail.
package apierr

import (
	"errors"
	"fmt"
	"net/http"
)

// Error types (04 §4.2).
const (
	TypeInvalidRequest = "invalid_request_error"
	TypeAuthentication = "authentication_error"
	TypePermission     = "permission_error"
	TypeRateLimit      = "rate_limit_error"
	TypePayment        = "payment_error"
	TypeProvider       = "provider_error"
	TypeAPI            = "api_error"
)

// Spec describes one catalogue entry.
type Spec struct {
	Status    int
	Type      string
	Retryable bool
}

// Catalogue entries (04 §4.12) plus a few implementation codes documented in the OpenAPI file.
var Catalogue = map[string]Spec{
	"invalid_request":                  {400, TypeInvalidRequest, false},
	"unknown_field":                    {400, TypeInvalidRequest, false},
	"amount_invalid":                   {400, TypeInvalidRequest, false},
	"currency_invalid":                 {400, TypeInvalidRequest, false},
	"currency_amount_precision":        {400, TypeInvalidRequest, false},
	"order_id_duplicate":               {409, TypeInvalidRequest, false},
	"idempotency_key_required":         {400, TypeInvalidRequest, false},
	"idempotency_key_reused":           {422, TypeInvalidRequest, false},
	"idempotency_request_in_progress":  {409, TypeInvalidRequest, true},
	"authentication_failed":            {401, TypeAuthentication, false},
	"mfa_required":                     {401, TypeAuthentication, false},
	"reauthentication_required":        {403, TypePermission, false},
	"csrf_invalid":                     {403, TypePermission, false},
	"password_change_required":         {403, TypePermission, false},
	"mfa_enrollment_required":          {403, TypePermission, false},
	"permission_denied":                {403, TypePermission, false},
	"resource_missing":                 {404, TypeInvalidRequest, false},
	"method_not_allowed":               {405, TypeInvalidRequest, false},
	"request_too_large":                {413, TypeInvalidRequest, false},
	"payload_too_large":                {413, TypeInvalidRequest, false},
	"authentication_required":          {401, TypeAuthentication, false},
	"csrf_token_invalid":               {403, TypePermission, false},
	"request_cancelled":                {400, TypeInvalidRequest, true},
	"not_found":                        {404, TypeInvalidRequest, false},
	"unsupported_media_type":           {415, TypeInvalidRequest, false},
	"rate_limited":                     {429, TypeRateLimit, true},
	"state_transition_invalid":         {409, TypeInvalidRequest, false},
	"payment_not_refundable":           {409, TypeInvalidRequest, false},
	"refund_amount_exceeds_refundable": {422, TypeInvalidRequest, false},
	"refund_window_expired":            {422, TypeInvalidRequest, false},
	"capability_not_supported":         {422, TypeInvalidRequest, false},
	"payment_method_not_enabled":       {422, TypeInvalidRequest, false},
	"routing_no_eligible_provider":     {422, TypeInvalidRequest, false},
	"routing_policy_invalid":           {422, TypeInvalidRequest, false},
	"risk_blocked":                     {402, TypePayment, false},
	"payment_declined":                 {402, TypePayment, false},
	"mandate_not_active":               {409, TypeInvalidRequest, false},
	"mandate_amount_exceeds_limit":     {422, TypeInvalidRequest, false},
	"connection_disabled":              {409, TypeInvalidRequest, false},
	"credentials_invalid":              {422, TypeInvalidRequest, false},
	"webhook_endpoint_invalid":         {422, TypeInvalidRequest, false},
	"checkout_session_closed":          {409, TypeInvalidRequest, false},
	"provider_unavailable":             {503, TypeProvider, true},
	"provider_timeout":                 {504, TypeProvider, true},
	"provider_rejected":                {422, TypeProvider, false},
	"internal_error":                   {500, TypeAPI, true},
	"service_unavailable":              {503, TypeAPI, true},
	"feature_not_licensed":             {403, TypePermission, false},
}

// ProviderInfo is the error.provider object (present only when the error originated at a
// provider and is safe to show).
type ProviderInfo struct {
	Code         string `json:"code"`
	ConnectionID string `json:"connection_id,omitempty"`
	ProviderCode string `json:"provider_code,omitempty"`
	RawCode      string `json:"raw_code,omitempty"`
}

// Error is an API error.
type Error struct {
	Code       string
	Message    string
	Param      string
	Details    map[string]any
	Provider   *ProviderInfo
	RetryAfter int // seconds, for 409 in-progress and 429
	cause      error
}

func (e *Error) Error() string {
	if e.Param != "" {
		return fmt.Sprintf("%s: %s (%s)", e.Code, e.Message, e.Param)
	}
	return e.Code + ": " + e.Message
}

// Unwrap exposes the cause for logging (never rendered).
func (e *Error) Unwrap() error { return e.cause }

// Spec returns the catalogue entry, defaulting to internal_error.
func (e *Error) Spec() Spec {
	if s, ok := Catalogue[e.Code]; ok {
		return s
	}
	return Catalogue["internal_error"]
}

// Status returns the HTTP status.
func (e *Error) Status() int { return e.Spec().Status }

// New returns an error with code and message.
func New(code, msg string, args ...any) *Error {
	if len(args) > 0 {
		msg = fmt.Sprintf(msg, args...)
	}
	return &Error{Code: code, Message: msg}
}

// Param returns a validation error on a parameter.
func Param(code, param, msg string, args ...any) *Error {
	e := New(code, msg, args...)
	e.Param = param
	return e
}

// Invalid is invalid_request on param.
func Invalid(param, msg string, args ...any) *Error {
	return Param("invalid_request", param, msg, args...)
}

// Missing is resource_missing for an object type.
func Missing(object, id string) *Error {
	e := New("resource_missing", "no such %s: '%s'", object, id)
	e.Param = "id"
	return e
}

// Transition is state_transition_invalid.
func Transition(msg string, args ...any) *Error { return New("state_transition_invalid", msg, args...) }

// WithDetails attaches details.
func (e *Error) WithDetails(d map[string]any) *Error { e.Details = d; return e }

// Wrap attaches a cause (logged, not rendered).
func (e *Error) Wrap(err error) *Error { e.cause = err; return e }

// As extracts an *Error.
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// Internal wraps an unexpected error.
func Internal(err error) *Error {
	return (&Error{Code: "internal_error", Message: "an internal error occurred; retry with the same Idempotency-Key"}).Wrap(err)
}

// StatusText is a helper for tests.
func StatusText(code string) string { return http.StatusText(Catalogue[code].Status) }
