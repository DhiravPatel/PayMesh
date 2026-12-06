package sandbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Provider family emulation (sandbox_profile.emulate, 12.2.3).
//
// An emulating connection reports the family's raw status vocabulary (ProviderStatusRaw of
// payment and refund observations, webhook, inquiry and synchronous alike, and of transaction
// listings) and sends its webhooks in the family's body shape. That is all it changes: normalized states, magic values, scenarios, the profile's
// delays, duplicates, reordering and errors, dedupe keys and sequence numbers stay exactly as
// without emulation.
//
// The vocabularies come from the in-tree adapters' mapping tables (adapters/<family>/mapping.go
// and their webhook parsers): each sandbox state is reported with the token that adapter maps to
// the same normalized state. A state the provider never reports keeps the sandbox's own name (a
// stand-in), so every token maps back to exactly one state. Object kinds the in-tree adapter has
// no vocabulary for (mandates for every family; disputes except stripe-like and adyen-like) keep
// the sandbox's own vocabulary and webhook shape.
//
// Not branding: emulated bodies keep sandbox ids (sbx_pay_..., sbxevt_...), the sandbox
// signature scheme and headers, and the sandbox URLs and pages. Every emulated body carries the
// sandbox event id in a top-level "id" (the dedupe key), and the sandbox fields the family's
// objects have no slot for travel in the family's merchant-metadata field (notes, metadata,
// order tags, additionalData.metadata.*, flat callback fields).

// Supported sandbox_profile.emulate values.
const (
	FamilyRazorpay = "razorpay-like"
	FamilyCashfree = "cashfree-like"
	FamilyStripe   = "stripe-like"
	FamilyAdyen    = "adyen-like"
	FamilyPayU     = "payu-like"
)

// errUnknownFamily marks an emulate value that names no supported family.
var errUnknownFamily = errors.New("unknown provider family")

// Families lists the supported sandbox_profile.emulate values.
func Families() []string {
	out := make([]string, len(families))
	for i, f := range families {
		out[i] = f.name
	}
	return out
}

func familyByName(name string) (*family, bool) {
	for _, f := range families {
		if f.name == name {
			return f, true
		}
	}
	return nil, false
}

// The sandbox states each object kind can be observed in.
var (
	paymentStates = []string{string(sdk.AttemptRequiresAction), string(sdk.AttemptProcessing), string(sdk.AttemptAuthorized),
		string(sdk.AttemptSucceeded), string(sdk.AttemptFailed), string(sdk.AttemptCancelled), string(sdk.AttemptExpired)}
	refundStates  = []string{string(sdk.RefundProcessing), string(sdk.RefundSucceeded), string(sdk.RefundFailed)}
	disputeStates = []string{string(sdk.DisputeNeedsResponse), string(sdk.DisputeUnderReview), string(sdk.DisputeWon),
		string(sdk.DisputeLost)}
)

// statusTable is one object kind's vocabulary in a family.
type statusTable struct {
	emit  map[string]string // sandbox state → provider token
	parse map[string]string // provider token → sandbox state
	// standIn marks states the provider never reports: their token is the sandbox's own name.
	standIn map[string]bool
}

// newTable builds a vocabulary from the tokens emitted for each state (states without one are
// stand-ins) and further documented tokens accepted when parsing. A token naming two states is
// a programming error.
func newTable(states []string, emit, aliases map[string]string) statusTable {
	t := statusTable{emit: map[string]string{}, parse: map[string]string{}, standIn: map[string]bool{}}
	for s := range emit {
		if !slices.Contains(states, s) {
			panic(fmt.Sprintf("sandbox: %q is not a sandbox state", s))
		}
	}
	add := func(tok, state string) {
		if prev, dup := t.parse[tok]; dup && prev != state {
			panic(fmt.Sprintf("sandbox: token %q maps to both %s and %s", tok, prev, state))
		}
		t.parse[tok] = state
	}
	for _, s := range states {
		tok, ok := emit[s]
		if !ok {
			tok, t.standIn[s] = s, true
		}
		t.emit[s] = tok
		add(tok, s)
	}
	for tok, s := range aliases {
		add(tok, s)
	}
	return t
}

func (t statusTable) raw(state string) string {
	if tok, ok := t.emit[state]; ok {
		return tok
	}
	return state
}

func (t statusTable) state(tok string) (string, bool) {
	s, ok := t.parse[tok]
	return s, ok
}

// emitKey describes the webhook being rendered.
type emitKey struct {
	kind     string // payment | refund | mandate | dispute
	state    string // normalized
	raw      string // the family's token for state
	reversed bool   // a refund reversed after it succeeded
	opened   bool   // a dispute's first event
}

// family is one emulated provider family.
type family struct {
	name    string
	payment statusTable
	refund  statusTable
	// dispute is nil when the in-tree adapter has no dispute vocabulary: disputes then keep the
	// sandbox's own vocabulary and shape.
	dispute *statusTable
	// refundReversed is the token of a refund reversed after success ("" = the failed token).
	refundReversed string
	eventType      func(k emitKey, d *eventData) string
	encode         func(ev *event, k emitKey) ([]byte, error)
	decode         func(body []byte) (*event, error)
}

// emulates reports whether the family has a vocabulary and shape for an object kind.
func (f *family) emulates(kind string) bool {
	switch {
	case f == nil:
		return false
	case kind == "payment", kind == "refund":
		return true
	case kind == "dispute":
		return f.dispute != nil
	}
	return false
}

func (f *family) table(kind string) *statusTable {
	switch kind {
	case "payment":
		return &f.payment
	case "refund":
		return &f.refund
	case "dispute":
		return f.dispute
	}
	return nil
}

// raw returns the status token reported for a sandbox state (the state itself without
// emulation or for kinds the family does not emulate).
func (f *family) raw(kind, state string, reversed bool) string {
	if !f.emulates(kind) {
		return state
	}
	if kind == "refund" && reversed && f.refundReversed != "" {
		return f.refundReversed
	}
	return f.table(kind).raw(state)
}

// normalize maps a token of the family back to the sandbox state; unknown tokens give
// "unknown" (sdk.AttemptUnknown / sdk.RefundUnknown), as the in-tree adapters do.
func (f *family) normalize(kind, tok string) string {
	if !f.emulates(kind) {
		return tok
	}
	if s, ok := f.table(kind).state(tok); ok {
		return s
	}
	return "unknown"
}

// shapeOf recognizes an emulated webhook body; nil means the sandbox's own shape. Detection
// reads the body, not the connection profile, so webhooks queued before a profile change
// still parse.
func shapeOf(body []byte) *family {
	var p struct {
		Object            json.RawMessage `json:"object"`
		Entity            json.RawMessage `json:"entity"`
		NotificationItems json.RawMessage `json:"notificationItems"`
		EventTime         json.RawMessage `json:"event_time"`
		MihPayID          json.RawMessage `json:"mihpayid"`
	}
	if json.Unmarshal(body, &p) != nil {
		return nil
	}
	switch {
	case p.NotificationItems != nil:
		return adyenFamily
	case string(p.Object) == `"event"`:
		return stripeFamily
	case string(p.Entity) == `"event"`:
		return razorpayFamily
	case p.EventTime != nil:
		return cashfreeFamily
	case p.MihPayID != nil:
		return payuFamily
	}
	return nil
}

// encodeEvent renders a simulated webhook in the family's shape, or in the sandbox's own when
// there is no family or it does not emulate the object kind.
func encodeEvent(f *family, ev *event, k emitKey) ([]byte, error) {
	if !f.emulates(k.kind) {
		return json.Marshal(ev)
	}
	ev.Type = f.eventType(k, &ev.Data)
	return f.encode(ev, k)
}

// decodeEvent reads a simulated webhook body of any shape. Data.Status holds the normalized
// state and raw the status token as the body states it.
func decodeEvent(body []byte) (*event, error) {
	f := shapeOf(body)
	if f == nil {
		var ev event
		if err := json.NewDecoder(bytes.NewReader(body)).Decode(&ev); err != nil {
			return nil, err
		}
		ev.raw = ev.Data.Status
		return &ev, nil
	}
	ev, err := f.decode(body)
	if err != nil {
		return nil, fmt.Errorf("%s body: %w", f.name, err)
	}
	ev.raw = ev.Data.Status
	ev.Data.Status = f.normalize(ev.Data.Object, ev.raw)
	return ev, nil
}

// ---- sandbox fields without a slot in the family's objects ----

// Keys of the sandbox fields an emulated body carries in the family's metadata field.
const (
	xReference        = "reference"
	xPaymentReference = "payment_reference"
	xPaymentID        = "provider_payment_id"
	xAttemptID        = "attempt_id"
	xCurrency         = "currency"
	xSequence         = "sequence"
	xFailureCode      = "failure_code"
	xFailureMessage   = "failure_message"
	xAuthorized       = "amount_authorized"
	xCaptured         = "amount_captured"
	xCaptureBefore    = "capture_before"
	xUTR              = "utr"
	xRRN              = "rrn"
	xARN              = "arn"
	xVPAMasked        = "vpa_masked"
	xFee              = "fee"
	xTax              = "tax"
	xDuplicates       = "duplicate_payment_ids"
	xSpeed            = "speed"
	xOrigin           = "origin"
	xReason           = "reason"
	xEvidenceDueBy    = "evidence_due_by"
	xObservedAt       = "observed_at"
)

// extrasOf returns the fields of d as metadata strings, minus the keys the family carries in
// natural slots.
func extrasOf(d *eventData, natural ...string) map[string]string {
	m := map[string]string{}
	put := func(k, v string) {
		if v != "" {
			m[k] = v
		}
	}
	putN := func(k string, v int64) {
		if v != 0 {
			m[k] = strconv.FormatInt(v, 10)
		}
	}
	put(xReference, d.Reference)
	put(xPaymentReference, d.PaymentReference)
	put(xPaymentID, d.ProviderPaymentID)
	put(xAttemptID, d.AttemptID)
	put(xCurrency, d.Currency)
	putN(xSequence, d.Sequence)
	put(xFailureCode, d.FailureCode)
	put(xFailureMessage, d.FailureMessage)
	putN(xAuthorized, d.Authorized)
	putN(xCaptured, d.Captured)
	put(xCaptureBefore, d.CaptureBefore)
	put(xUTR, d.UTR)
	put(xRRN, d.RRN)
	put(xARN, d.ARN)
	put(xVPAMasked, d.VPAMasked)
	putN(xFee, d.Fee)
	putN(xTax, d.Tax)
	put(xDuplicates, strings.Join(d.Duplicates, ","))
	put(xSpeed, d.Speed)
	put(xOrigin, d.Origin)
	put(xReason, d.Reason)
	put(xEvidenceDueBy, d.EvidenceDueBy)
	put(xObservedAt, d.ObservedAt)
	for _, k := range natural {
		delete(m, k)
	}
	return m
}

// applyExtras sets the fields extrasOf wrote; other keys are ignored.
func applyExtras(m map[string]string, d *eventData) error {
	num := func(k string, dst *int64) error {
		v, ok := m[k]
		if !ok {
			return nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("metadata %s: %w", k, err)
		}
		*dst = n
		return nil
	}
	str := func(k string, dst *string) {
		if v, ok := m[k]; ok {
			*dst = v
		}
	}
	str(xReference, &d.Reference)
	str(xPaymentReference, &d.PaymentReference)
	str(xPaymentID, &d.ProviderPaymentID)
	str(xAttemptID, &d.AttemptID)
	str(xCurrency, &d.Currency)
	str(xFailureCode, &d.FailureCode)
	str(xFailureMessage, &d.FailureMessage)
	str(xCaptureBefore, &d.CaptureBefore)
	str(xUTR, &d.UTR)
	str(xRRN, &d.RRN)
	str(xARN, &d.ARN)
	str(xVPAMasked, &d.VPAMasked)
	str(xSpeed, &d.Speed)
	str(xOrigin, &d.Origin)
	str(xReason, &d.Reason)
	str(xEvidenceDueBy, &d.EvidenceDueBy)
	str(xObservedAt, &d.ObservedAt)
	if v, ok := m[xDuplicates]; ok {
		d.Duplicates = strings.Split(v, ",")
	}
	for k, dst := range map[string]*int64{xSequence: &d.Sequence, xAuthorized: &d.Authorized, xCaptured: &d.Captured,
		xFee: &d.Fee, xTax: &d.Tax} {
		if err := num(k, dst); err != nil {
			return err
		}
	}
	return nil
}

// decimalOf renders minor units as the family's decimal amount.
func decimalOf(d *eventData) (json.Number, error) {
	s, err := sdk.FormatDecimal(d.Amount, d.Currency)
	if err != nil {
		return "", err
	}
	return json.Number(s), nil
}

func parseDecimal(s, cur string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	return sdk.ParseDecimal(s, cur)
}

func unixOf(rfc3339 string) int64 {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return 0
	}
	return t.Unix()
}

func rfc3339Of(unix int64) string {
	if unix <= 0 {
		return ""
	}
	return time.Unix(unix, 0).UTC().Format(time.RFC3339)
}
