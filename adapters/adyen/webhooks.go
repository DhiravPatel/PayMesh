package adyen

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// notification is a Standard webhook request (JSON).
type notification struct {
	Live              string `json:"live"`
	NotificationItems []struct {
		Item notificationItem `json:"NotificationRequestItem"`
	} `json:"notificationItems"`
}

type notificationItem struct {
	AdditionalData map[string]any `json:"additionalData"`
	Amount         struct {
		Currency string      `json:"currency"`
		Value    json.Number `json:"value"`
	} `json:"amount"`
	EventCode           string `json:"eventCode"`
	EventDate           string `json:"eventDate"`
	MerchantAccountCode string `json:"merchantAccountCode"`
	MerchantReference   string `json:"merchantReference"`
	OriginalReference   string `json:"originalReference"`
	PSPReference        string `json:"pspReference"`
	PaymentMethod       string `json:"paymentMethod"`
	Reason              string `json:"reason"`
	Success             string `json:"success"`
}

func (it notificationItem) data(key string) string {
	if s, ok := it.AdditionalData[key].(string); ok {
		return s
	}
	return ""
}

// signedPayload is the colon-joined field list Adyen signs for Standard webhooks
// (https://docs.adyen.com/development-resources/webhooks/secure-webhooks/verify-hmac-signatures):
// pspReference:originalReference:merchantAccountCode:merchantReference:value:currency:eventCode:success
// Empty fields stay as empty strings between the colons.
func (it notificationItem) signedPayload() string {
	return strings.Join([]string{it.PSPReference, it.OriginalReference, it.MerchantAccountCode,
		it.MerchantReference, it.Amount.Value.String(), it.Amount.Currency, it.EventCode, it.Success}, ":")
}

// dedupeKey uses three of the signed fields, so an edit of unsigned fields (eventDate, reason,
// additionalData) cannot make a replay look new.
func (it notificationItem) dedupeKey() string {
	return it.PSPReference + ":" + it.EventCode + ":" + it.Success
}

// VerifyWebhook verifies the NotificationRequestItem: additionalData.hmacSignature must equal
// base64(HMAC-SHA256(hex-decoded HMAC key, signedPayload)).
//
// Only the eight signed fields are authenticated by Adyen's scheme; the rest of the body
// (live, eventDate, reason, other additionalData) is not, and ParseWebhook never lets those
// fields upgrade a state (see captureFromWebhook).
//
// "JSON and HTTP POST webhooks contain only one NotificationRequestItem object in the
// notificationItems array"
// (https://docs.adyen.com/development-resources/webhooks/webhook-types; only SOAP batches up to
// six). A body with several items is therefore rejected: each item is signed on its own, so
// items captured from separate notifications could otherwise be recombined into a new body
// with a new dedupe key and processed again. The dedupe key is built from signed fields only.
func (a *Adapter) VerifyWebhook(ctx context.Context, conn sdk.Connection, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	if conn.Credentials == nil {
		return sdk.VerifiedWebhook{}, fmt.Errorf("adyen: %w", sdk.ErrMissingSecret)
	}
	secret, err := conn.Credentials.Get(ctx, credHMACKey)
	if err != nil || secret.Empty() {
		return sdk.VerifiedWebhook{}, fmt.Errorf("adyen: %w", sdk.ErrMissingSecret)
	}
	defer secret.Close()
	key := make([]byte, hex.DecodedLen(len(secret.Bytes())))
	n, err := hex.Decode(key, secret.Bytes())
	if err != nil || n == 0 {
		return sdk.VerifiedWebhook{}, fmt.Errorf("adyen: hmac_key is not hex: %w", sdk.ErrMissingSecret)
	}
	key = key[:n]
	defer clear(key)

	var nt notification
	if err := json.Unmarshal(in.RawBody, &nt); err != nil || len(nt.NotificationItems) == 0 {
		return sdk.VerifiedWebhook{}, fmt.Errorf("adyen: malformed notification: %w", sdk.ErrInvalidSignature)
	}
	if len(nt.NotificationItems) != 1 {
		return sdk.VerifiedWebhook{}, fmt.Errorf("adyen: %d notification items (Adyen sends one): %w",
			len(nt.NotificationItems), sdk.ErrInvalidSignature)
	}
	it := nt.NotificationItems[0].Item
	sig := it.data("hmacSignature")
	if it.PSPReference == "" || it.EventCode == "" || it.Success == "" || sig == "" ||
		!sdk.EqualBase64(sdk.HMACSHA256(key, []byte(it.signedPayload())), sig) {
		return sdk.VerifiedWebhook{}, fmt.Errorf("adyen: %w", sdk.ErrInvalidSignature)
	}
	// No event ID in Standard webhooks: ProviderEventID stays empty.
	return sdk.VerifiedWebhook{RawBody: in.RawBody, Headers: in.Headers, AckStatus: 200, AckBody: ackBody,
		DedupeKey: it.dedupeKey(), EventType: it.EventCode}, nil
}

// ParseWebhook implements sdk.Provider. Items for another merchant account, or whose live flag
// does not match the connection environment, are Ignored, as are unknown event codes.
func (a *Adapter) ParseWebhook(ctx context.Context, conn sdk.Connection, v sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	var nt notification
	if err := json.Unmarshal(v.RawBody, &nt); err != nil {
		return nil, sdk.ProtocolError(0, errors.New("adyen: unparseable notification"))
	}
	envMismatch := (nt.Live == "true") != (conn.Environment == sdk.EnvLive)
	ma := conn.Setting("merchant_account", "")
	out := make([]sdk.Observation, 0, len(nt.NotificationItems))
	for _, w := range nt.NotificationItems {
		it := w.Item
		kind, known := eventCodes[it.EventCode]
		if !known || envMismatch || (ma != "" && it.MerchantAccountCode != ma) || it.PSPReference == "" {
			out = append(out, sdk.Observation{Kind: sdk.ObsPayment, EventType: it.EventCode, Ignored: true})
			continue
		}
		if kind == evReport {
			out = append(out, reportEvent(ctx, conn, it))
			continue
		}
		if isMandate(it.MerchantReference) {
			o, err := a.mandateEvent(ctx, conn, kind, it)
			if err != nil {
				return nil, err
			}
			out = append(out, o)
			continue
		}
		o := parseItem(conn, kind, it, observedAt(conn, it, v))
		if err := a.attachSavedCard(ctx, conn, kind, it, &o); err != nil { // saved.go
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

func observedAt(conn sdk.Connection, it notificationItem, v sdk.VerifiedWebhook) time.Time {
	if t, err := time.Parse(time.RFC3339, it.EventDate); err == nil {
		return t.UTC()
	}
	if !v.Timestamp.IsZero() {
		return v.Timestamp
	}
	return conn.Now()
}

func parseItem(conn sdk.Connection, kind eventKind, it notificationItem, at time.Time) sdk.Observation {
	success := it.Success == "true"
	reference, _ := splitReference(it.MerchantReference)
	money, moneyErr := itemMoney(it)
	paymentID := it.OriginalReference // modifications reference the payment here
	if paymentID == "" {
		paymentID = it.PSPReference
	}
	payment := func(state sdk.AttemptState, id string, f *sdk.Failure) sdk.Observation {
		obs := &sdk.PaymentObservation{State: state, ProviderPaymentID: id, ObservedAt: at, Source: sdk.SourceWebhook,
			ProviderStatusRaw: it.EventCode + ":" + it.Success, Failure: f}
		if moneyErr == nil {
			switch state {
			case sdk.AttemptAuthorized:
				obs.AmountAuthorized = money.Amount
			case sdk.AttemptSucceeded:
				obs.AmountCaptured = money.Amount
				if kind == evAuthorisation {
					obs.AmountAuthorized = money.Amount
				}
			}
		}
		if kind == evAuthorisation {
			obs.MethodDetails.CardBrand = it.PaymentMethod
			obs.MethodDetails.CardLast4 = last4(it.data("cardSummary"))
		}
		return sdk.Observation{Kind: sdk.ObsPayment, EventType: it.EventCode, Payment: obs,
			PaymentRef: &sdk.PaymentRef{ProviderReference: reference, ProviderPaymentID: id}}
	}
	refundObs := func(state sdk.RefundState, f *sdk.Failure) sdk.Observation {
		obs := &sdk.RefundObservation{State: state, ProviderRefundID: it.PSPReference, ObservedAt: at,
			Source: sdk.SourceWebhook, ProviderStatusRaw: it.EventCode + ":" + it.Success, Failure: f}
		if moneyErr == nil {
			obs.Amount = money
		}
		return sdk.Observation{Kind: sdk.ObsRefund, EventType: it.EventCode, Refund: obs,
			RefundRef: &sdk.RefundRef{ProviderReference: reference, ProviderRefundID: it.PSPReference,
				Payment: sdk.PaymentRef{ProviderPaymentID: it.OriginalReference}}}
	}
	ignored := sdk.Observation{Kind: sdk.ObsPayment, EventType: it.EventCode, Ignored: true}

	switch kind {
	case evAuthorisation:
		if success {
			return payment(authorisedState(captureFromWebhook(conn, it)), it.PSPReference, nil)
		}
		if rescued(it.AdditionalData) {
			return payment(sdk.AttemptProcessing, it.PSPReference, nil)
		}
		return payment(sdk.AttemptFailed, it.PSPReference, refusal("", it.Reason, "Refused"))
	case evCapture:
		if success {
			return payment(sdk.AttemptSucceeded, paymentID, nil)
		}
		return payment(sdk.AttemptAuthorized, paymentID, captureFailure(it))
	case evCaptureFailed:
		// The capture was rejected after being accepted: the money will not arrive.
		o := payment(sdk.AttemptAuthorized, paymentID, captureFailure(it))
		o.Payment.CaptureFailed = true
		return o
	case evCancellation:
		if !success { // still authorized; the merchant can capture or void it again
			return payment(sdk.AttemptAuthorized, paymentID, captureFailure(it))
		}
		return payment(sdk.AttemptCancelled, paymentID, sdk.NewFailure(sdk.FailCancelled, it.EventCode, "authorisation cancelled"))
	case evCancelOrRefund:
		switch it.data("modification.action") {
		case "cancel":
			if success {
				return payment(sdk.AttemptCancelled, paymentID, sdk.NewFailure(sdk.FailCancelled, it.EventCode, "authorisation cancelled"))
			}
		case "refund":
			if success {
				return refundObs(sdk.RefundSucceeded, nil)
			}
			return refundObs(sdk.RefundFailed, refundFailure(it))
		}
		return ignored
	case evOfferClosed:
		if !success {
			return ignored
		}
		return payment(sdk.AttemptExpired, it.PSPReference, sdk.NewFailure(sdk.FailExpired, it.EventCode, "offer closed"))
	case evExpire:
		if !success {
			return ignored
		}
		// Adyen's example has no originalReference: the merchant reference finds the payment, and
		// the event's own reference must not replace the payment's.
		return payment(sdk.AttemptExpired, it.OriginalReference, sdk.NewFailure(sdk.FailExpired, it.EventCode, "authorisation expired"))
	case evPending:
		return payment(sdk.AttemptProcessing, it.PSPReference, nil)
	case evRefund:
		if success {
			return refundObs(sdk.RefundSucceeded, nil)
		}
		return refundObs(sdk.RefundFailed, refundFailure(it))
	case evRefundFailed, evRefundReversed:
		return refundObs(sdk.RefundFailed, refundFailure(it))
	case evDispute:
		status, ok := disputeEvents.Lookup(it.EventCode)
		if !ok {
			return ignored
		}
		status = disputeStatus(it.EventCode, it.data("disputeStatus"), status)
		d := &sdk.DisputeObservation{ProviderDisputeID: it.PSPReference, Status: status, ObservedAt: at,
			Reason: it.Reason, NetworkReasonCode: it.data("chargebackReasonCode"),
			Payment: sdk.PaymentRef{ProviderReference: reference, ProviderPaymentID: paymentID}}
		if moneyErr == nil {
			d.Amount = money
		}
		if t, err := time.Parse(time.RFC3339, it.data("defensePeriodEndsAt")); err == nil {
			d.EvidenceDueBy = t.UTC()
		}
		ref := d.Payment
		return sdk.Observation{Kind: sdk.ObsDispute, EventType: it.EventCode, Dispute: d, PaymentRef: &ref}
	}
	return ignored
}

// captureFromWebhook decides whether a successful AUTHORISATION means authorized or succeeded:
// the signed merchant reference and the account setting decide. The unsigned metadata echo is
// for payments created before references had a suffix; it may only downgrade to manual, never
// promote a payment to succeeded.
func captureFromWebhook(conn sdk.Connection, it notificationItem) sdk.CaptureMethod {
	if it.data("metadata."+metaCapture) == "manual" {
		return sdk.CaptureManual
	}
	return captureFor(conn, it.MerchantReference)
}

// captureFailure carries Adyen's reason to the merchant: what to do next depends on it.
func captureFailure(it notificationItem) *sdk.Failure {
	reason := it.data("refusalReason")
	if reason == "" {
		reason = it.Reason
	}
	if reason == "" {
		reason = "capture failed"
	}
	return sdk.NewFailure(sdk.FailProcessingError, it.EventCode, sdk.RedactPANs(truncate(reason, 200)))
}

func refundFailure(it notificationItem) *sdk.Failure {
	if code := it.data("refusalReasonCode"); code != "" { // reason is the bank's raw text then
		return refusal(code, it.data("refusalReason"), "")
	}
	if it.Reason == "" {
		return sdk.NewFailure(sdk.FailUnknown, "", "refund failed") // no reason given: not an unmapped code
	}
	f, _ := refusalReasons.Map(it.Reason, sdk.RedactPANs(truncate(it.Reason, 200)))
	return f
}

func itemMoney(it notificationItem) (sdk.Money, error) {
	if it.Amount.Currency == "" || it.Amount.Value == "" {
		return sdk.Money{}, errors.New("no amount")
	}
	v, err := it.Amount.Value.Int64()
	if err != nil {
		return sdk.Money{}, err
	}
	return fromAdyenAmount(v, it.Amount.Currency)
}

// last4 extracts up to the last four digits of cardSummary (Adyen sends the last digits only).
func last4(s string) string {
	if len(s) > 4 {
		s = s[len(s)-4:]
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return ""
		}
	}
	return s
}
