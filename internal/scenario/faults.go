package scenario

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Faults a scenario can script for the next call of an operation on a named connection
// (12 §12.3 "provider: <name>, on: <op>, do: <fault>"). They model the transport and provider
// failures of 05 §5.3.2 with the reach semantics the failover oracle uses.
const (
	FaultAcceptThenDrop   = "accept_then_drop_response" // provider processes the request; the response is lost (timeout, reach maybe)
	FaultConnectRefused   = "connect_refused"           // nothing reaches the provider (reach no)
	FaultTimeoutNoAccept  = "timeout_before_accept"     // request times out; provider did not process it but we cannot know (reach maybe)
	FaultHTTP5xxNotProc   = "http_503_not_processed"    // provider answers 503 and documents it as not processed (reach yes)
	FaultHTTP5xxAmbiguous = "http_502_ambiguous"        // gateway error after the request was forwarded (reach maybe)
	FaultRateLimited      = "rate_limited"              // 429 with Retry-After (reach yes, not processed)
	FaultUnparseable      = "unparseable_response"      // provider processed it; 2xx body cannot be parsed (reach maybe)
	FaultAuthentication   = "credentials_invalid"       // 401 (reach yes, not processed)
)

var knownFaults = map[string]bool{FaultAcceptThenDrop: true, FaultConnectRefused: true, FaultTimeoutNoAccept: true,
	FaultHTTP5xxNotProc: true, FaultHTTP5xxAmbiguous: true, FaultRateLimited: true, FaultUnparseable: true, FaultAuthentication: true}

// Operations faults can target.
const (
	OpCreate       = "create"
	OpStatus       = "status"
	OpRefund       = "refund"
	OpRefundStatus = "refund_status"
	OpCapture      = "capture"
	OpVoid         = "void"
	OpCancel       = "cancel"
	OpMandate      = "mandate_create"
	OpExecute      = "mandate_execute"
)

var knownOps = map[string]bool{OpCreate: true, OpStatus: true, OpRefund: true, OpRefundStatus: true, OpCapture: true,
	OpVoid: true, OpCancel: true, OpMandate: true, OpExecute: true}

// faultProvider wraps the sandbox adapter. It counts calls per (connection name, operation) and
// applies scripted faults. Embedding keeps every optional interface of the sandbox (capture,
// void, mandates, disputes...) so capability cross-checks in the registry still pass.
type faultProvider struct {
	*all.Sandbox

	mu     sync.Mutex
	names  map[string]string   // connection id → scenario name
	queue  map[string][]string // "name.op" → pending faults (FIFO, one per call)
	calls  map[string]int      // "name.op" → calls seen (including faulted ones)
	always map[string]string   // "name.op" → fault applied to every call until cleared
	forced map[string]string   // connection id → sandbox scenario forced on creates
}

func newFaultProvider(s *all.Sandbox) *faultProvider {
	return &faultProvider{Sandbox: s, names: map[string]string{}, queue: map[string][]string{}, calls: map[string]int{},
		always: map[string]string{}, forced: map[string]string{}}
}

// force applies a named sandbox scenario to every payment created on a connection.
func (f *faultProvider) force(id, scenario string) {
	f.mu.Lock()
	f.forced[id] = scenario
	f.mu.Unlock()
}

func (f *faultProvider) name(id string, n string) {
	f.mu.Lock()
	f.names[id] = n
	f.mu.Unlock()
}

// script queues a fault for the next call (or every call when persistent).
func (f *faultProvider) script(conn, op, fault string, persistent bool) error {
	if !knownOps[op] {
		return fmt.Errorf("unknown operation %q", op)
	}
	if fault != "" && fault != "none" && !knownFaults[fault] {
		return fmt.Errorf("unknown fault %q", fault)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := conn + "." + op
	if persistent {
		if fault == "" || fault == "none" {
			delete(f.always, k)
		} else {
			f.always[k] = fault
		}
		return nil
	}
	f.queue[k] = append(f.queue[k], fault)
	return nil
}

// Calls returns the call count of "name.op".
func (f *faultProvider) Calls(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

// take counts the call and returns the fault to apply ("" for none).
func (f *faultProvider) take(connID, op string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.names[connID]
	if n == "" {
		n = connID
	}
	k := n + "." + op
	f.calls[k]++
	if q := f.queue[k]; len(q) > 0 {
		f.queue[k] = q[1:]
		return q[0]
	}
	return f.always[k]
}

// before returns the error for faults that prevent the provider from processing the request.
func before(fault string) error {
	switch fault {
	case FaultConnectRefused:
		return &sdk.AdapterError{Class: sdk.ErrConnect, ReachedProvider: sdk.ReachNo, NotProcessed: true, Err: errors.New("scenario: connection refused")}
	case FaultTimeoutNoAccept:
		return &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("scenario: timeout before the provider accepted")}
	case FaultHTTP5xxNotProc:
		return &sdk.AdapterError{Class: sdk.ErrProviderUnavailable, ReachedProvider: sdk.ReachYes, NotProcessed: true, ProviderHTTPStatus: 503,
			Err: errors.New("scenario: 503 not processed")}
	case FaultRateLimited:
		return &sdk.AdapterError{Class: sdk.ErrRateLimited, ReachedProvider: sdk.ReachYes, NotProcessed: true, ProviderHTTPStatus: 429,
			RetryAfter: 2 * time.Second, Err: errors.New("scenario: rate limited")}
	case FaultAuthentication:
		return &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachYes, NotProcessed: true, ProviderHTTPStatus: 401,
			Err: errors.New("scenario: credentials rejected")}
	}
	return nil
}

// after returns the error for faults where the provider processed the request but the response
// never reached PayMesh intact.
func after(fault string) error {
	switch fault {
	case FaultAcceptThenDrop:
		return &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("scenario: response dropped after the provider accepted")}
	case FaultHTTP5xxAmbiguous:
		return &sdk.AdapterError{Class: sdk.ErrProviderUnavailable, ReachedProvider: sdk.ReachMaybe, ProviderHTTPStatus: 502,
			Err: errors.New("scenario: 502 after forwarding")}
	case FaultUnparseable:
		return &sdk.AdapterError{Class: sdk.ErrProtocol, ReachedProvider: sdk.ReachMaybe, ProviderHTTPStatus: 200,
			Err: errors.New("scenario: unparseable 2xx body")}
	}
	return nil
}

// wrap applies a fault around a provider call.
func wrap[T any](f *faultProvider, conn sdk.Connection, op string, call func() (T, error)) (T, error) {
	fault := f.take(conn.ID, op)
	var zero T
	if err := before(fault); err != nil {
		return zero, err
	}
	out, err := call()
	if err != nil {
		return out, err
	}
	if err := after(fault); err != nil {
		return zero, err
	}
	return out, nil
}

// CreatePayment implements sdk.Provider.
func (f *faultProvider) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	f.mu.Lock()
	if sc := f.forced[conn.ID]; sc != "" {
		req.Scenario = sc
	}
	f.mu.Unlock()
	return wrap(f, conn, OpCreate, func() (sdk.PaymentObservation, error) { return f.Sandbox.CreatePayment(ctx, conn, req) })
}

// GetPayment implements sdk.Provider.
func (f *faultProvider) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return wrap(f, conn, OpStatus, func() (sdk.PaymentObservation, error) { return f.Sandbox.GetPayment(ctx, conn, ref) })
}

// CreateRefund implements sdk.Provider.
func (f *faultProvider) CreateRefund(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	return wrap(f, conn, OpRefund, func() (sdk.RefundObservation, error) { return f.Sandbox.CreateRefund(ctx, conn, req) })
}

// GetRefund implements sdk.Provider.
func (f *faultProvider) GetRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	return wrap(f, conn, OpRefundStatus, func() (sdk.RefundObservation, error) { return f.Sandbox.GetRefund(ctx, conn, ref) })
}

// Capture implements sdk.Capturer.
func (f *faultProvider) Capture(ctx context.Context, conn sdk.Connection, req sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	return wrap(f, conn, OpCapture, func() (sdk.PaymentObservation, error) { return f.Sandbox.Capture(ctx, conn, req) })
}

// Void implements sdk.Voider.
func (f *faultProvider) Void(ctx context.Context, conn sdk.Connection, req sdk.VoidRequest) (sdk.PaymentObservation, error) {
	return wrap(f, conn, OpVoid, func() (sdk.PaymentObservation, error) { return f.Sandbox.Void(ctx, conn, req) })
}

// CancelPending implements sdk.Canceller.
func (f *faultProvider) CancelPending(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return wrap(f, conn, OpCancel, func() (sdk.PaymentObservation, error) { return f.Sandbox.CancelPending(ctx, conn, ref) })
}

// CreateMandate implements sdk.MandateProvider.
func (f *faultProvider) CreateMandate(ctx context.Context, conn sdk.Connection, req sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	return wrap(f, conn, OpMandate, func() (sdk.MandateObservation, error) { return f.Sandbox.CreateMandate(ctx, conn, req) })
}

// ExecuteMandate implements sdk.MandateProvider.
func (f *faultProvider) ExecuteMandate(ctx context.Context, conn sdk.Connection, req sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	return wrap(f, conn, OpExecute, func() (sdk.PaymentObservation, error) { return f.Sandbox.ExecuteMandate(ctx, conn, req) })
}
