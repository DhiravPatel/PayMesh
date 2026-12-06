package tracing

import (
	"math"
	"strconv"
	"unicode/utf8"
)

// Attribute keys. Only the keys listed in allowed are ever exported (spec 15 §15.1.3:
// "attributes redacted"): identifiers, codes, HTTP method/status/route pattern, provider and
// outcome classes. Request and response bodies, URLs with query strings, VPAs, e-mail
// addresses, phone numbers, card data and secrets have no key here and are dropped.
const (
	AttrHTTPMethod     = "http.request.method"
	AttrHTTPStatusCode = "http.response.status_code"
	AttrHTTPRoute      = "http.route" // the route pattern ("/v1/payments/{id}"), never the path
	AttrServerAddress  = "server.address"
	AttrErrorType      = "error.type"

	AttrRequestID          = "paymesh.request_id"
	AttrTenantID           = "paymesh.tenant_id"
	AttrEnvironment        = "paymesh.environment"
	AttrErrorCode          = "paymesh.error_code" // API error code (apierr)
	AttrIdempotentReplayed = "paymesh.idempotent_replayed"
	AttrPaymentID          = "paymesh.payment_id"
	AttrPaymentStatus      = "paymesh.payment_status"
	AttrAttemptID          = "paymesh.attempt_id"
	AttrAttemptState       = "paymesh.attempt_state"
	AttrRefundID           = "paymesh.refund_id"
	AttrMethodType         = "paymesh.method_type"
	AttrConnectionID       = "paymesh.connection_id"
	AttrProvider           = "paymesh.provider"
	AttrOperation          = "paymesh.operation"
	AttrReach              = "paymesh.reach"       // yes | no | maybe
	AttrErrorClass         = "paymesh.error_class" // adapter error taxonomy (05 §5.6)
	AttrFailureCode        = "paymesh.failure_code"
	AttrRiskOutcome        = "paymesh.risk.outcome"
	AttrRiskRules          = "paymesh.risk.rules_evaluated"
	AttrRiskFailedOpen     = "paymesh.risk.failed_open"
	AttrRoutingDecisionID  = "paymesh.routing.decision_id"
	AttrRoutingPolicyID    = "paymesh.routing.policy_id"
	AttrRoutingCandidates  = "paymesh.routing.candidates"
	AttrRoutingSelected    = "paymesh.routing.selected_connection_id"
	AttrWebhookEndpointID  = "paymesh.webhook.endpoint_id"
	AttrWebhookDeliveryID  = "paymesh.webhook.delivery_id"
	AttrWebhookManual      = "paymesh.webhook.manual"
	AttrEventID            = "paymesh.event_id"
	AttrJobKind            = "paymesh.job.kind"
	AttrJobID              = "paymesh.job.id"
	AttrJobAttempt         = "paymesh.job.attempt"
	AttrJobOutcome         = "paymesh.job.outcome"
)

var allowed = map[string]bool{
	AttrHTTPMethod: true, AttrHTTPStatusCode: true, AttrHTTPRoute: true, AttrServerAddress: true, AttrErrorType: true,
	AttrRequestID: true, AttrTenantID: true, AttrEnvironment: true, AttrErrorCode: true, AttrIdempotentReplayed: true,
	AttrPaymentID: true, AttrPaymentStatus: true, AttrAttemptID: true, AttrAttemptState: true, AttrRefundID: true, AttrMethodType: true,
	AttrConnectionID: true, AttrProvider: true, AttrOperation: true, AttrReach: true, AttrErrorClass: true,
	AttrFailureCode: true, AttrRiskOutcome: true, AttrRiskRules: true, AttrRiskFailedOpen: true,
	AttrRoutingDecisionID: true, AttrRoutingPolicyID: true, AttrRoutingCandidates: true, AttrRoutingSelected: true,
	AttrWebhookEndpointID: true, AttrWebhookDeliveryID: true, AttrWebhookManual: true, AttrEventID: true,
	AttrJobKind: true, AttrJobID: true, AttrJobAttempt: true, AttrJobOutcome: true,
}

// Allowed reports whether an attribute key is exported. Span attributes with other keys are
// dropped (and counted in droppedAttributesCount).
func Allowed(key string) bool { return allowed[key] }

// maxValueLen bounds exported string values (identifiers and codes are far shorter).
const maxValueLen = 256

type attrKind uint8

const (
	kindString attrKind = iota + 1
	kindInt
	kindBool
	kindFloat
)

// Attr is a span attribute. Build it with String, Int, Int64, Bool or Float64.
type Attr struct {
	Key  string
	kind attrKind
	s    string
	n    int64
	f    float64
	b    bool
}

// String returns a string attribute.
func String(key, v string) Attr { return Attr{Key: key, kind: kindString, s: v} }

// Int returns an integer attribute.
func Int(key string, v int) Attr { return Attr{Key: key, kind: kindInt, n: int64(v)} }

// Int64 returns an integer attribute.
func Int64(key string, v int64) Attr { return Attr{Key: key, kind: kindInt, n: v} }

// Bool returns a boolean attribute.
func Bool(key string, v bool) Attr { return Attr{Key: key, kind: kindBool, b: v} }

// Float64 returns a floating point attribute.
func Float64(key string, v float64) Attr { return Attr{Key: key, kind: kindFloat, f: v} }

// Value returns the attribute value as a Go value (tests and diagnostics).
func (a Attr) Value() any {
	switch a.kind {
	case kindString:
		return a.s
	case kindInt:
		return a.n
	case kindBool:
		return a.b
	case kindFloat:
		return a.f
	}
	return nil
}

// otlp converts the attribute to its OTLP JSON form.
func (a Attr) otlp() keyValue {
	kv := keyValue{Key: a.Key}
	switch a.kind {
	case kindInt:
		s := strconv.FormatInt(a.n, 10) // int64 is a JSON string in the proto3 mapping
		kv.Value.IntValue = &s
	case kindBool:
		b := a.b
		kv.Value.BoolValue = &b
	case kindFloat:
		if math.IsNaN(a.f) || math.IsInf(a.f, 0) {
			s := strconv.FormatFloat(a.f, 'g', -1, 64)
			kv.Value.StringValue = &s
			break
		}
		f := a.f
		kv.Value.DoubleValue = &f
	default:
		s := truncate(a.s, maxValueLen)
		kv.Value.StringValue = &s
	}
	return kv
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
