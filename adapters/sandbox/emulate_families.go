package sandbox

import (
	"encoding/json"
	"errors"
	"strings"
)

// The emulated families (see emulate.go). Each vocabulary cites the in-tree adapter table it
// is taken from; emulate_test.go checks the tokens against those adapters' webhook parsers.

var families = []*family{razorpayFamily, cashfreeFamily, stripeFamily, adyenFamily, payuFamily}

var errNoObject = errors.New("no payment or refund object")

// ---------------- razorpay-like ----------------

// Payments: adapters/razorpay/mapping.go paymentStatusMap, plus the order status "attempted"
// (orderStatusMap: a payment exists but is not visible yet) for processing. Razorpay has no
// status for cancelled or expired payments (stand-ins). Refunds: refundStatusMap.
var razorpayFamily = &family{
	name: FamilyRazorpay,
	payment: newTable(paymentStates, map[string]string{"requires_action": "created", "processing": "attempted",
		"authorized": "authorized", "succeeded": "captured", "failed": "failed"},
		map[string]string{"refunded": "succeeded", "paid": "succeeded"}),
	refund: newTable(refundStates, map[string]string{"processing": "pending", "succeeded": "processed", "failed": "failed"}, nil),
	eventType: func(k emitKey, _ *eventData) string {
		if k.kind == "refund" {
			switch k.state {
			case "processing":
				return "refund.created"
			case "succeeded":
				return "refund.processed"
			}
			return "refund.failed"
		}
		return "payment." + k.raw
	},
	encode: rzpEncode,
	decode: rzpDecode,
}

// rzpNoteRef is the notes key the in-tree adapter reads the PayMesh reference from.
const rzpNoteRef = "paymesh_ref"

// rzpOrder is the order a payment of reference ref is made on. Every payment PayMesh starts on
// Razorpay has an order, and the in-tree adapter reads the notes reference only from such a payment.
func rzpOrder(ref string) string {
	if ref == "" {
		return ""
	}
	return "order_" + ref
}

type rzpEntity struct {
	ID               string            `json:"id"`
	Entity           string            `json:"entity"`
	Amount           int64             `json:"amount,omitempty"`
	Currency         string            `json:"currency,omitempty"`
	Status           string            `json:"status,omitempty"`
	PaymentID        string            `json:"payment_id,omitempty"`
	OrderID          string            `json:"order_id,omitempty"`
	Receipt          string            `json:"receipt,omitempty"`
	ErrorCode        string            `json:"error_code,omitempty"`
	ErrorReason      string            `json:"error_reason,omitempty"`
	ErrorDescription string            `json:"error_description,omitempty"`
	Notes            map[string]string `json:"notes,omitempty"`
}

type rzpWrapped struct {
	Entity rzpEntity `json:"entity"`
}

type rzpEvent struct {
	ID        string                `json:"id"`
	Entity    string                `json:"entity"`
	Event     string                `json:"event"`
	Contains  []string              `json:"contains"`
	Payload   map[string]rzpWrapped `json:"payload"`
	CreatedAt int64                 `json:"created_at"`
}

func rzpEncode(ev *event, k emitKey) ([]byte, error) {
	d := &ev.Data
	out := rzpEvent{ID: ev.ID, Entity: "event", Event: ev.Type, CreatedAt: ev.Created, Payload: map[string]rzpWrapped{}}
	if k.kind == "refund" {
		notes := extrasOf(d, xReference, xPaymentID, xPaymentReference, xCurrency)
		out.Contains = []string{"refund", "payment"}
		out.Payload["refund"] = rzpWrapped{rzpEntity{ID: d.ID, Entity: "refund", Amount: d.Amount, Currency: d.Currency,
			Status: k.raw, PaymentID: d.ProviderPaymentID, Receipt: d.Reference, Notes: notes}}
		out.Payload["payment"] = rzpWrapped{rzpEntity{ID: d.ProviderPaymentID, Entity: "payment", OrderID: rzpOrder(d.PaymentReference),
			Notes: map[string]string{rzpNoteRef: d.PaymentReference}}}
		return json.Marshal(out)
	}
	notes := extrasOf(d, xReference, xPaymentID, xCurrency, xFailureCode, xFailureMessage)
	notes[rzpNoteRef] = d.Reference
	p := rzpEntity{ID: d.ID, Entity: "payment", OrderID: rzpOrder(d.Reference), Amount: d.Amount, Currency: d.Currency, Status: k.raw,
		ErrorReason: d.FailureCode, ErrorDescription: d.FailureMessage, Notes: notes}
	if d.FailureCode != "" {
		p.ErrorCode = "BAD_REQUEST_ERROR"
	}
	out.Contains = []string{"payment"}
	out.Payload["payment"] = rzpWrapped{p}
	return json.Marshal(out)
}

func rzpDecode(body []byte) (*event, error) {
	var in rzpEvent
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	ev := &event{ID: in.ID, Type: in.Event, Created: in.CreatedAt}
	d := &ev.Data
	if w, ok := in.Payload["refund"]; ok {
		r := w.Entity
		*d = eventData{Object: "refund", ID: r.ID, Amount: r.Amount, Currency: r.Currency, Status: r.Status,
			ProviderPaymentID: r.PaymentID, Reference: r.Receipt}
		if p, ok := in.Payload["payment"]; ok {
			d.PaymentReference = p.Entity.Notes[rzpNoteRef]
		}
		return ev, applyExtras(r.Notes, d)
	}
	w, ok := in.Payload["payment"]
	if !ok {
		return nil, errNoObject
	}
	p := w.Entity
	*d = eventData{Object: "payment", ID: p.ID, ProviderPaymentID: p.ID, Reference: p.Notes[rzpNoteRef], Amount: p.Amount,
		Currency: p.Currency, Status: p.Status, FailureCode: p.ErrorReason, FailureMessage: p.ErrorDescription}
	return ev, applyExtras(p.Notes, d)
}

// ---------------- cashfree-like ----------------

// Payments: adapters/cashfree/mapping.go paymentStatusMap, plus the order status EXPIRED
// (orderStatusMap) for expired. Cashfree has no authorized status (stand-in). Refunds:
// refundStatusMap.
var cashfreeFamily = &family{
	name: FamilyCashfree,
	payment: newTable(paymentStates, map[string]string{"requires_action": "NOT_ATTEMPTED", "processing": "PENDING",
		"succeeded": "SUCCESS", "failed": "FAILED", "cancelled": "VOID", "expired": "EXPIRED"},
		map[string]string{"USER_DROPPED": "failed", "CANCELLED": "failed", "ACTIVE": "requires_action", "PAID": "succeeded",
			"TERMINATED": "cancelled", "TERMINATION_REQUESTED": "processing"}),
	refund: newTable(refundStates, map[string]string{"processing": "PENDING", "succeeded": "SUCCESS", "failed": "FAILED"},
		map[string]string{"PENDING_APPROVAL": "processing", "ONHOLD": "processing", "CANCELLED": "failed", "REJECTED": "failed"}),
	eventType: func(k emitKey, _ *eventData) string {
		if k.kind == "refund" {
			return "REFUND_STATUS_WEBHOOK"
		}
		return "PAYMENT_" + strings.ToUpper(k.raw) + "_WEBHOOK"
	},
	encode: cfEncode,
	decode: cfDecode,
}

type cfOrder struct {
	OrderID       string            `json:"order_id"`
	OrderAmount   json.Number       `json:"order_amount,omitempty"`
	OrderCurrency string            `json:"order_currency,omitempty"`
	OrderTags     map[string]string `json:"order_tags,omitempty"`
}

type cfPayment struct {
	CFPaymentID     string      `json:"cf_payment_id"`
	PaymentStatus   string      `json:"payment_status"`
	PaymentAmount   json.Number `json:"payment_amount"`
	PaymentCurrency string      `json:"payment_currency"`
	PaymentMessage  string      `json:"payment_message,omitempty"`
}

type cfError struct {
	ErrorCode        string `json:"error_code,omitempty"`
	ErrorDescription string `json:"error_description,omitempty"`
}

type cfRefund struct {
	CFRefundID        string      `json:"cf_refund_id"`
	CFPaymentID       string      `json:"cf_payment_id,omitempty"`
	RefundID          string      `json:"refund_id"`
	OrderID           string      `json:"order_id,omitempty"`
	RefundAmount      json.Number `json:"refund_amount"`
	RefundCurrency    string      `json:"refund_currency"`
	RefundStatus      string      `json:"refund_status"`
	StatusDescription string      `json:"status_description,omitempty"`
}

type cfEvent struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	EventTime string `json:"event_time"`
	Data      struct {
		Order        *cfOrder   `json:"order,omitempty"`
		Payment      *cfPayment `json:"payment,omitempty"`
		ErrorDetails *cfError   `json:"error_details,omitempty"`
		Refund       *cfRefund  `json:"refund,omitempty"`
	} `json:"data"`
}

func cfEncode(ev *event, k emitKey) ([]byte, error) {
	d := &ev.Data
	amt, err := decimalOf(d)
	if err != nil {
		return nil, err
	}
	out := cfEvent{ID: ev.ID, Type: ev.Type, EventTime: d.ObservedAt}
	if k.kind == "refund" {
		out.Data.Refund = &cfRefund{CFRefundID: d.ID, CFPaymentID: d.ProviderPaymentID, RefundID: d.Reference,
			OrderID: d.PaymentReference, RefundAmount: amt, RefundCurrency: d.Currency, RefundStatus: k.raw,
			StatusDescription: d.FailureMessage}
		out.Data.Order = &cfOrder{OrderID: d.PaymentReference,
			OrderTags: extrasOf(d, xReference, xPaymentID, xPaymentReference, xCurrency, xFailureMessage, xObservedAt)}
		return json.Marshal(out)
	}
	out.Data.Order = &cfOrder{OrderID: d.Reference, OrderAmount: amt, OrderCurrency: d.Currency,
		OrderTags: extrasOf(d, xReference, xPaymentID, xCurrency, xFailureCode, xFailureMessage, xObservedAt)}
	out.Data.Payment = &cfPayment{CFPaymentID: d.ID, PaymentStatus: k.raw, PaymentAmount: amt, PaymentCurrency: d.Currency,
		PaymentMessage: d.FailureMessage}
	if d.FailureCode != "" || d.FailureMessage != "" {
		out.Data.ErrorDetails = &cfError{ErrorCode: d.FailureCode, ErrorDescription: d.FailureMessage}
	}
	return json.Marshal(out)
}

func cfDecode(body []byte) (*event, error) {
	var in cfEvent
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	ev := &event{ID: in.ID, Type: in.Type}
	d := &ev.Data
	var tags map[string]string
	if in.Data.Order != nil {
		tags = in.Data.Order.OrderTags
	}
	switch {
	case in.Data.Refund != nil:
		r := in.Data.Refund
		amt, err := parseDecimal(string(r.RefundAmount), r.RefundCurrency)
		if err != nil {
			return nil, err
		}
		*d = eventData{Object: "refund", ID: r.CFRefundID, ProviderPaymentID: r.CFPaymentID, Reference: r.RefundID,
			PaymentReference: r.OrderID, Amount: amt, Currency: r.RefundCurrency, Status: r.RefundStatus,
			FailureMessage: r.StatusDescription, ObservedAt: in.EventTime}
	case in.Data.Payment != nil:
		p := in.Data.Payment
		amt, err := parseDecimal(string(p.PaymentAmount), p.PaymentCurrency)
		if err != nil {
			return nil, err
		}
		*d = eventData{Object: "payment", ID: p.CFPaymentID, ProviderPaymentID: p.CFPaymentID, Amount: amt,
			Currency: p.PaymentCurrency, Status: p.PaymentStatus, ObservedAt: in.EventTime}
		if in.Data.Order != nil {
			d.Reference = in.Data.Order.OrderID
		}
		if e := in.Data.ErrorDetails; e != nil {
			d.FailureCode, d.FailureMessage = e.ErrorCode, e.ErrorDescription
		}
	default:
		return nil, errNoObject
	}
	return ev, applyExtras(tags, d)
}

// ---------------- stripe-like ----------------

// Payments: adapters/stripe/mapping.go paymentIntentStatuses. A failed attempt is
// requires_payment_method with last_payment_error (the in-tree mapPaymentIntent refinement; the
// sandbox only reports that status for failed attempts), and expired is the Checkout Session
// status (checkoutSessionStatuses), sent as a checkout.session object. Refunds: refundStatuses.
// Disputes: disputeStatuses.
var stripeFamily = &family{
	name: FamilyStripe,
	payment: newTable(paymentStates, map[string]string{"requires_action": "requires_action", "processing": "processing",
		"authorized": "requires_capture", "succeeded": "succeeded", "failed": "requires_payment_method", "cancelled": "canceled",
		"expired": "expired"},
		map[string]string{"requires_confirmation": "requires_action"}),
	refund: newTable(refundStates, map[string]string{"processing": "pending", "succeeded": "succeeded", "failed": "failed"},
		map[string]string{"requires_action": "processing", "canceled": "failed"}),
	dispute: &stripeDisputes,
	eventType: func(k emitKey, _ *eventData) string {
		switch k.kind {
		case "refund":
			switch k.state {
			case "processing":
				return "refund.created"
			case "succeeded":
				return "refund.updated"
			}
			return "refund.failed"
		case "dispute":
			switch {
			case k.opened:
				return "charge.dispute.created"
			case k.state == "won" || k.state == "lost":
				return "charge.dispute.closed"
			}
			return "charge.dispute.updated"
		}
		return stripePaymentEvents[k.state]
	},
	encode: stripeEncode,
	decode: stripeDecode,
}

var stripeDisputes = newTable(disputeStates, map[string]string{"needs_response": "needs_response",
	"under_review": "under_review", "won": "won", "lost": "lost"}, map[string]string{"warning_needs_response": "warning_needs_response",
	"warning_under_review": "under_review", "warning_closed": "warning_closed", "prevented": "lost"})

var stripePaymentEvents = map[string]string{
	"requires_action": "payment_intent.requires_action", "processing": "payment_intent.processing",
	"authorized": "payment_intent.amount_capturable_updated", "succeeded": "payment_intent.succeeded",
	"failed": "payment_intent.payment_failed", "cancelled": "payment_intent.canceled", "expired": "checkout.session.expired",
}

// stripeMetaRef is the metadata key the in-tree adapter reads the PayMesh reference from.
const stripeMetaRef = "paymesh_ref"

type stripeError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

type stripeObject struct {
	ID               string            `json:"id"`
	Object           string            `json:"object"`
	Amount           int64             `json:"amount,omitempty"`
	AmountTotal      int64             `json:"amount_total,omitempty"`
	Currency         string            `json:"currency"`
	Status           string            `json:"status"`
	PaymentStatus    string            `json:"payment_status,omitempty"`
	PaymentIntent    string            `json:"payment_intent,omitempty"`
	Reason           string            `json:"reason,omitempty"`
	EvidenceDetails  *stripeEvidence   `json:"evidence_details,omitempty"`
	LastPaymentError *stripeError      `json:"last_payment_error,omitempty"`
	Metadata         map[string]string `json:"metadata,omitempty"`
}

type stripeEvidence struct {
	DueBy int64 `json:"due_by"`
}

type stripeEvent struct {
	ID       string `json:"id"`
	Object   string `json:"object"`
	Type     string `json:"type"`
	Created  int64  `json:"created"`
	Livemode bool   `json:"livemode"`
	Data     struct {
		Object stripeObject `json:"object"`
	} `json:"data"`
}

func stripeEncode(ev *event, k emitKey) ([]byte, error) {
	d := &ev.Data
	out := stripeEvent{ID: ev.ID, Object: "event", Type: ev.Type, Created: ev.Created}
	o := stripeObject{ID: d.ID, Amount: d.Amount, Currency: strings.ToLower(d.Currency), Status: k.raw}
	switch k.kind {
	case "refund":
		o.Object, o.PaymentIntent = "refund", d.ProviderPaymentID
		o.Metadata = extrasOf(d, xReference, xPaymentID, xCurrency)
		o.Metadata[stripeMetaRef] = d.Reference
	case "dispute":
		o.Object, o.PaymentIntent, o.Reason = "dispute", d.ProviderPaymentID, d.Reason
		if due := unixOf(d.EvidenceDueBy); due > 0 {
			o.EvidenceDetails = &stripeEvidence{DueBy: due}
		}
		o.Metadata = extrasOf(d, xPaymentID, xCurrency, xReason, xEvidenceDueBy)
	default:
		o.Object = "payment_intent"
		if k.state == "expired" {
			o.Object, o.Amount, o.AmountTotal, o.PaymentStatus, o.PaymentIntent = "checkout.session", 0, d.Amount, "unpaid", d.ID
		}
		if d.FailureCode != "" || d.FailureMessage != "" {
			o.LastPaymentError = &stripeError{Code: d.FailureCode, Message: d.FailureMessage}
		}
		o.Metadata = extrasOf(d, xReference, xPaymentID, xCurrency, xFailureCode, xFailureMessage)
		o.Metadata[stripeMetaRef] = d.Reference
	}
	out.Data.Object = o
	return json.Marshal(out)
}

func stripeDecode(body []byte) (*event, error) {
	var in stripeEvent
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	ev := &event{ID: in.ID, Type: in.Type, Created: in.Created}
	o := in.Data.Object
	d := &ev.Data
	*d = eventData{ID: o.ID, Amount: o.Amount, Currency: strings.ToUpper(o.Currency), Status: o.Status}
	switch o.Object {
	case "refund":
		d.Object, d.ProviderPaymentID, d.Reference = "refund", o.PaymentIntent, o.Metadata[stripeMetaRef]
	case "dispute":
		d.Object, d.ProviderPaymentID, d.Reason = "dispute", o.PaymentIntent, o.Reason
		if o.EvidenceDetails != nil {
			d.EvidenceDueBy = rfc3339Of(o.EvidenceDetails.DueBy)
		}
	case "payment_intent", "checkout.session":
		d.Object, d.ProviderPaymentID, d.Reference = "payment", o.ID, o.Metadata[stripeMetaRef]
		if o.Object == "checkout.session" {
			d.Amount = o.AmountTotal
		}
		if e := o.LastPaymentError; e != nil {
			d.FailureCode, d.FailureMessage = e.Code, e.Message
		}
	default:
		return nil, errNoObject
	}
	return ev, applyExtras(o.Metadata, d)
}

// ---------------- adyen-like ----------------

// Adyen reports outcomes as notification event codes with a success flag; the in-tree adapter
// reports them as "EVENTCODE:success" (adapters/adyen/webhooks.go parseItem), and Checkout
// resultCodes (mapping.go resultCodes) or the modification status "received" for synchronous
// answers. Payments: a capture is CAPTURE:true; AUTHORISATION:true is an authorization awaiting
// capture (the adapter's manual-capture reading). Refunds: REFUND / REFUND_FAILED /
// REFUNDED_REVERSED. Disputes: disputeEvents.
//
// Adyen sends no notification for a received refund or a redirect: those sandbox webhooks
// use the derived codes REFUND_RECEIVED and REDIRECT_SHOPPER.
var adyenFamily = &family{
	name: FamilyAdyen,
	payment: newTable(paymentStates, map[string]string{"requires_action": "RedirectShopper", "processing": "PENDING:true",
		"authorized": "AUTHORISATION:true", "succeeded": "CAPTURE:true", "failed": "AUTHORISATION:false",
		"cancelled": "CANCELLATION:true", "expired": "EXPIRE:true"},
		map[string]string{"IdentifyShopper": "requires_action", "ChallengeShopper": "requires_action",
			"PresentToShopper": "requires_action", "Pending": "processing", "Received": "processing",
			"AuthenticationFinished": "processing", "AuthenticationNotRequired": "processing", "Authorised": "authorized",
			"PartiallyAuthorised": "authorized", "Refused": "failed", "Error": "failed", "Cancelled": "cancelled",
			"OFFER_CLOSED:true": "expired"}),
	refund: newTable(refundStates, map[string]string{"processing": "received", "succeeded": "REFUND:true", "failed": "REFUND:false"},
		map[string]string{"REFUND_FAILED:true": "failed", "REFUNDED_REVERSED:true": "failed"}),
	refundReversed: "REFUNDED_REVERSED:true",
	dispute:        &adyenDisputes,
	eventType: func(k emitKey, _ *eventData) string {
		code, _ := adyenCode(k.raw)
		return code
	},
	encode: adyenEncode,
	decode: adyenDecode,
}

var adyenDisputes = newTable(disputeStates, map[string]string{"needs_response": "NOTIFICATION_OF_CHARGEBACK",
	"under_review": "INFORMATION_SUPPLIED", "won": "PREARBITRATION_WON", "lost": "SECOND_CHARGEBACK"},
	map[string]string{"CHARGEBACK": "needs_response", "CHARGEBACK_REVERSED": "under_review", "PREARBITRATION_LOST": "lost",
		"DISPUTE_DEFENSE_PERIOD_ENDED": "lost", "REQUEST_FOR_INFORMATION": "warning_needs_response",
		"NOTIFICATION_OF_FRAUD": "warning_closed"})

// adyenDerived are the event codes of tokens Adyen never notifies.
var adyenDerived = map[string]string{"received": "REFUND_RECEIVED", "RedirectShopper": "REDIRECT_SHOPPER"}

// adyenMeta prefixes merchant metadata echoed in additionalData.
const adyenMeta = "metadata."

func adyenCode(tok string) (code, success string) {
	if c, s, ok := strings.Cut(tok, ":"); ok {
		return c, s
	}
	if c, ok := adyenDerived[tok]; ok {
		return c, "true"
	}
	return tok, "true" // dispute event codes
}

type adyenItem struct {
	AdditionalData map[string]string `json:"additionalData,omitempty"`
	Amount         struct {
		Currency string `json:"currency"`
		Value    int64  `json:"value"`
	} `json:"amount"`
	EventCode           string `json:"eventCode"`
	EventDate           string `json:"eventDate"`
	MerchantAccountCode string `json:"merchantAccountCode"`
	MerchantReference   string `json:"merchantReference"`
	OriginalReference   string `json:"originalReference,omitempty"`
	PSPReference        string `json:"pspReference"`
	Reason              string `json:"reason,omitempty"`
	Success             string `json:"success"`
}

type adyenNotification struct {
	ID                string `json:"id"`
	Live              string `json:"live"`
	NotificationItems []struct {
		Item adyenItem `json:"NotificationRequestItem"`
	} `json:"notificationItems"`
}

func adyenEncode(ev *event, k emitKey) ([]byte, error) {
	d := &ev.Data
	it := adyenItem{EventDate: d.ObservedAt, MerchantAccountCode: "SandboxMerchant", PSPReference: d.ID}
	it.EventCode, it.Success = adyenCode(k.raw)
	it.Amount.Currency, it.Amount.Value = d.Currency, d.Amount
	var extras map[string]string
	switch k.kind {
	case "dispute":
		it.MerchantReference, it.OriginalReference, it.Reason = d.PaymentReference, d.ProviderPaymentID, d.Reason
		extras = extrasOf(d, xPaymentReference, xPaymentID, xReason, xCurrency, xObservedAt)
	case "refund":
		it.MerchantReference, it.OriginalReference, it.Reason = d.Reference, d.ProviderPaymentID, d.FailureMessage
		extras = extrasOf(d, xReference, xPaymentID, xFailureMessage, xCurrency, xObservedAt)
	default:
		it.MerchantReference, it.Reason = d.Reference, d.FailureMessage
		extras = extrasOf(d, xReference, xPaymentID, xFailureMessage, xCurrency, xObservedAt)
		if k.state == "authorized" {
			extras["paymesh_capture"] = "manual" // the in-tree adapter's manual-capture echo
		}
	}
	it.AdditionalData = make(map[string]string, len(extras))
	for key, v := range extras {
		it.AdditionalData[adyenMeta+key] = v
	}
	out := adyenNotification{ID: ev.ID, Live: "false"}
	out.NotificationItems = append(out.NotificationItems, struct {
		Item adyenItem `json:"NotificationRequestItem"`
	}{it})
	return json.Marshal(out)
}

func adyenDecode(body []byte) (*event, error) {
	var in adyenNotification
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	if len(in.NotificationItems) != 1 {
		return nil, errors.New("want exactly one notification item")
	}
	it := in.NotificationItems[0].Item
	ev := &event{ID: in.ID, Type: it.EventCode}
	d := &ev.Data
	*d = eventData{ID: it.PSPReference, Amount: it.Amount.Value, Currency: it.Amount.Currency, ObservedAt: it.EventDate,
		Status: it.EventCode + ":" + it.Success}
	for tok, code := range adyenDerived {
		if code == it.EventCode {
			d.Status = tok
		}
	}
	_, isDispute := adyenDisputes.state(it.EventCode)
	switch {
	case isDispute:
		d.Object, d.Status, d.PaymentReference, d.ProviderPaymentID, d.Reason = "dispute", it.EventCode, it.MerchantReference,
			it.OriginalReference, it.Reason
	case strings.HasPrefix(it.EventCode, "REFUND"):
		d.Object, d.Reference, d.ProviderPaymentID, d.FailureMessage = "refund", it.MerchantReference, it.OriginalReference, it.Reason
	default:
		d.Object, d.Reference, d.ProviderPaymentID, d.FailureMessage = "payment", it.MerchantReference, it.PSPReference, it.Reason
	}
	extras := map[string]string{}
	for key, v := range it.AdditionalData {
		if k, ok := strings.CutPrefix(key, adyenMeta); ok {
			extras[k] = v
		}
	}
	return ev, applyExtras(extras, d)
}

// ---------------- payu-like ----------------

// PayU reports a transaction as status/unmappedstatus (the in-tree adapter's raw form, from
// adapters/payu/mapping.go unmappedStatusMap and mappedStatusMap). PayU has no status for an
// authorization awaiting capture (its "auth" is mapped to processing), a cancelled or an
// expired payment (stand-ins). Refunds: refundStatusMap (lower case). Callbacks are flat
// string fields with decimal amounts; PayU sends no currency, so it travels as a field.
var payuFamily = &family{
	name: FamilyPayU,
	payment: newTable(paymentStates, map[string]string{"requires_action": "pending/initiated", "processing": "pending/pending",
		"succeeded": "success/captured", "failed": "failure/failed"},
		map[string]string{"pending/in progress": "processing", "failure/userCancelled": "failed", "failure/bounced": "failed",
			"failure/dropped": "failed", "success": "succeeded", "failure": "failed", "pending": "processing"}),
	refund: newTable(refundStates, map[string]string{"processing": "pending", "succeeded": "success", "failed": "failed"},
		map[string]string{"queued": "processing", "in progress": "processing", "requested": "processing",
			"processing": "processing", "od_hit": "processing", "failure": "failed"}),
	eventType: func(k emitKey, _ *eventData) string {
		status, _, _ := strings.Cut(k.raw, "/")
		return k.kind + ":" + status
	},
	encode: payuEncode,
	decode: payuDecode,
}

func payuEncode(ev *event, k emitKey) ([]byte, error) {
	d := &ev.Data
	amt, err := decimalOf(d)
	if err != nil {
		return nil, err
	}
	var f map[string]string
	if k.kind == "refund" {
		f = extrasOf(d, xReference, xPaymentID)
		f["mihpayid"], f["request_id"], f["token"], f["action"], f["amt"], f["status"] =
			d.ProviderPaymentID, d.ID, d.Reference, "refund", string(amt), k.raw
	} else {
		f = extrasOf(d, xReference, xPaymentID, xFailureCode, xFailureMessage)
		f["mihpayid"], f["txnid"], f["udf1"], f["amount"] = d.ID, d.Reference, d.Reference, string(amt)
		f["status"], f["unmappedstatus"], _ = strings.Cut(k.raw, "/")
		if f["unmappedstatus"] == "" {
			delete(f, "unmappedstatus")
		}
		if d.FailureCode != "" {
			f["error_code"] = d.FailureCode
		}
		if d.FailureMessage != "" {
			f["error_Message"] = d.FailureMessage
		}
	}
	f["id"] = ev.ID
	return json.Marshal(f)
}

func payuDecode(body []byte) (*event, error) {
	var f map[string]string
	if err := json.Unmarshal(body, &f); err != nil {
		return nil, err
	}
	ev := &event{ID: f["id"]}
	d := &ev.Data
	cur := f[xCurrency]
	if f["action"] == "refund" {
		amt, err := parseDecimal(f["amt"], cur)
		if err != nil {
			return nil, err
		}
		*d = eventData{Object: "refund", ID: f["request_id"], ProviderPaymentID: f["mihpayid"], Reference: f["token"],
			Amount: amt, Status: f["status"]}
	} else {
		amt, err := parseDecimal(f["amount"], cur)
		if err != nil {
			return nil, err
		}
		*d = eventData{Object: "payment", ID: f["mihpayid"], ProviderPaymentID: f["mihpayid"], Reference: f["udf1"], Amount: amt,
			Status: strings.TrimSuffix(f["status"]+"/"+f["unmappedstatus"], "/"), FailureCode: f["error_code"],
			FailureMessage: f["error_Message"]}
	}
	status, _, _ := strings.Cut(d.Status, "/")
	ev.Type = d.Object + ":" + status
	return ev, applyExtras(f, d)
}
