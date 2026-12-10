// Package adapterplugin is the out-of-process adapter protocol (spec 05 §5.6,
// docs/reference/plugin-protocol.md): a plugin is a separate program that implements the adapter
// contract and answers PayMesh over HTTP/1.1 with JSON bodies, on a Unix domain socket or over
// mutual-TLS TCP.
//
// Serve and Handler make any sdk.Provider written in Go a plugin. Client is the core's side: an
// sdk.Provider whose every call goes to a plugin. Plugins in other languages implement the same
// protocol directly (adapters/plugin/examples/demopay is one in Python with the standard library only).
//
// The spec names gRPC for this protocol. PayMesh uses JSON over HTTP instead (ADR 0006): it needs
// no code generation and no new dependency, every language can serve it from its standard
// library, and each method maps one to one to the contract all the same.
package adapterplugin

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Protocol is the protocol version both sides send in the PayMesh-Plugin-Protocol header. A plugin
// answers a request of another version with 400.
const Protocol = "2"

// Path prefix of every method: POST /paymesh.adapter.v2/<Method>.
const PathPrefix = "/paymesh.adapter.v2/"

// Header names.
const (
	HeaderProtocol = "PayMesh-Plugin-Protocol"
	// HeaderAuthorization carries "Bearer <token>": the token PayMesh gave a plugin it launched
	// (PAYMESH_PLUGIN_TOKEN) or the one configured for a sidecar.
	HeaderAuthorization = "Authorization"
)

// Environment variables PayMesh sets for a plugin it launches.
const (
	EnvSocket = "PAYMESH_PLUGIN_SOCKET" // Unix socket path to listen on
	EnvToken  = "PAYMESH_PLUGIN_TOKEN"  //nolint:gosec // G101: the variable's name, not a token
	// EnvLaunched is "1" when PayMesh launched the plugin: it then holds the plugin's stdin open,
	// and end-of-file there means PayMesh is gone. A sidecar you start yourself does not have it.
	EnvLaunched = "PAYMESH_PLUGIN_LAUNCHED"
)

// MaxBody is the largest request or response body either side accepts (dispute evidence files).
const MaxBody = 40 << 20

// Method names. Each is the Go method of the contract it maps to.
const (
	MethodGetInfo             = "GetInfo"
	MethodHealth              = "Health"
	MethodGetCapabilities     = "GetCapabilities"
	MethodValidateCredentials = "ValidateCredentials"
	MethodCreatePayment       = "CreatePayment"
	MethodGetPayment          = "GetPayment"
	MethodCreateRefund        = "CreateRefund"
	MethodGetRefund           = "GetRefund"
	MethodVerifyWebhook       = "VerifyWebhook"
	MethodParseWebhook        = "ParseWebhook"
	MethodCapture             = "Capture"
	MethodVoid                = "Void"
	MethodCancelPending       = "CancelPending"
	MethodCreateMandate       = "CreateMandate"
	MethodGetMandate          = "GetMandate"
	MethodExecuteMandate      = "ExecuteMandate"
	MethodRevokeMandate       = "RevokeMandate"
	MethodListSettlements     = "ListSettlements"
	MethodListSettlementItems = "ListSettlementItems"
	MethodListTransactions    = "ListTransactions"
	MethodGetDispute          = "GetDispute"
	MethodSubmitEvidence      = "SubmitEvidence"
	MethodAcceptDispute       = "AcceptDispute"
	MethodListDisputes        = "ListDisputes"
	MethodRemoveMethod        = "RemoveMethod"
	MethodProbe               = "Probe"
	MethodDefenseReasons      = "DefenseReasons"
	MethodFetchReport         = "FetchReport"
)

// DefenseReasonsResponse is the answer of DefenseReasons.
type DefenseReasonsResponse struct {
	Reasons []sdk.DefenseReason
}

// FetchReportRequest asks for a report file that a webhook announced (sdk.ReportNotice.Name).
type FetchReportRequest struct {
	Name string
	Max  int64 // the largest file the core takes, in bytes
}

// FetchReportResponse carries the file.
type FetchReportResponse struct {
	Data []byte
}

// GetInfoResponse is the handshake answer.
type GetInfoResponse struct {
	// Manifest is the plugin's manifest.yaml, verbatim (05 §5.5). PayMesh validates it, takes the
	// adapter's code, version, contract and maturity from it, and pins its SHA-256.
	Manifest string
	// Implements names the optional interfaces the plugin implements (sdk.OptionalInterfaces).
	Implements []string
}

// ConnectionContext is the connection a call is made for. Credentials holds only those the
// manifest declares, decrypted for this one call: a plugin MUST NOT keep them.
type ConnectionContext struct {
	ID          string
	TenantID    string
	Environment sdk.Environment
	Settings    map[string]string
	NotifyURL   string
	Credentials map[string]string
	// Now is PayMesh's clock for this connection when the call was made (the sandbox clock can be
	// moved forward); the plugin's sdk.Connection clock starts from it.
	Now time.Time
}

// Call is the body of every method but GetInfo and Health.
type Call[T any] struct {
	Connection ConnectionContext
	Request    T
	// Deadline is when PayMesh stops waiting. A plugin should give up a provider call by then.
	Deadline time.Time
}

// Empty is the request or result of methods without one.
type Empty struct{}

// SettlementItemsRequest is the request of ListSettlementItems.
type SettlementItemsRequest struct {
	SettlementID string
	Cursor       string
}

// Observations is the result of ParseWebhook.
type Observations struct {
	Observations []sdk.Observation
}

// Result is the body of every answer: a result or an error, never both.
type Result[T any] struct {
	Result T
	Error  *Error
}

// Error is an adapter error on the wire (sdk.AdapterError, 05 §5.3.2).
type Error struct {
	Class              string // sdk.ErrorClass name: timeout, connect, rate_limited, …
	ReachedProvider    sdk.Reach
	RetryableSameOp    bool
	RetryAfter         time.Duration
	ProviderHTTPStatus int
	ProviderCode       string
	NotProcessed       bool
	Message            string
	// Webhook is invalid_signature, replay_window or missing_secret when VerifyWebhook failed for
	// that reason (sdk.ErrInvalidSignature and so on).
	Webhook string
	// Plain is true when the adapter returned an error that is not an *sdk.AdapterError; the core
	// then treats it as sdk.AsAdapterError does.
	Plain bool
}

var webhookErrors = map[string]error{
	"invalid_signature": sdk.ErrInvalidSignature,
	"replay_window":     sdk.ErrReplayWindow,
	"missing_secret":    sdk.ErrMissingSecret,
}

// maxMessage bounds an error message on the wire.
const maxMessage = 1000

// ToWire converts an adapter's error.
func ToWire(err error) *Error {
	if err == nil {
		return nil
	}
	w := &Error{Message: err.Error()}
	w.Message = clip(w.Message, maxMessage)
	for name, sentinel := range webhookErrors {
		if errors.Is(err, sentinel) {
			w.Webhook = name
		}
	}
	var ae *sdk.AdapterError
	if !errors.As(err, &ae) {
		w.Plain = true
		ae = sdk.AsAdapterError(err)
	}
	w.Class, w.ReachedProvider, w.RetryableSameOp, w.RetryAfter = ae.Class.String(), ae.ReachedProvider, ae.RetryableSameOp, ae.RetryAfter
	w.ProviderHTTPStatus, w.ProviderCode, w.NotProcessed = ae.ProviderHTTPStatus, ae.ProviderCode, ae.NotProcessed
	return w
}

// FromWire converts an error received from a plugin. An unknown reach is taken as maybe: the
// safe assumption.
func FromWire(w *Error) error {
	if w == nil {
		return nil
	}
	// The text is the plugin's: bounded, as a Go plugin's ToWire bounds it, because it reaches
	// logs, stored operation errors and (the provider code) API answers.
	msg := "plugin: " + clip(w.Message, maxMessage)
	inner := errors.New(msg)
	if s, ok := webhookErrors[w.Webhook]; ok {
		inner = fmt.Errorf("%w (%s)", s, msg)
	}
	if w.Plain {
		switch sdk.ParseErrorClass(w.Class) { // what sdk.AsAdapterError found on the plugin's side
		case sdk.ErrTimeout:
			return fmt.Errorf("%w: %w", context.DeadlineExceeded, inner)
		case sdk.ErrCanceled:
			return fmt.Errorf("%w: %w", context.Canceled, inner)
		}
		return inner
	}
	reach := w.ReachedProvider
	if reach != sdk.ReachNo && reach != sdk.ReachYes {
		reach = sdk.ReachMaybe
	}
	return &sdk.AdapterError{Class: sdk.ParseErrorClass(w.Class), ReachedProvider: reach, RetryableSameOp: w.RetryableSameOp,
		RetryAfter: min(max(w.RetryAfter, 0), sdk.MaxRetryAfter), ProviderHTTPStatus: w.ProviderHTTPStatus,
		ProviderCode: clip(w.ProviderCode, maxProviderCode), NotProcessed: w.NotProcessed, Err: inner}
}

// maxProviderCode bounds a provider error code received from a plugin.
const maxProviderCode = 100

// clip shortens s to at most n bytes without splitting a character.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
