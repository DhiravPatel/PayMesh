package adyen

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

type item struct {
	psp, orig, ma, ref string
	value              int64
	cur, code, success string
	reason             string
	extra              map[string]string
}

func defaultItem(code, success string) item {
	return item{psp: "7914073381342284", orig: "", ma: testMA, ref: testRef, value: 1130, cur: "EUR",
		code: code, success: success}
}

func signItem(it item, hexKey string) string {
	k, _ := hex.DecodeString(hexKey)
	payload := strings.Join([]string{it.psp, it.orig, it.ma, it.ref, fmt.Sprint(it.value), it.cur, it.code, it.success}, ":")
	return base64.StdEncoding.EncodeToString(sdk.HMACSHA256(k, []byte(payload)))
}

// itemJSON writes the signed fields first, so that the first bytes of the body (which the
// tamper check flips) are all covered by the signature or required structure.
func itemJSON(it item, hexKey string) string {
	ad := map[string]string{}
	for k, v := range it.extra {
		ad[k] = v
	}
	ad["hmacSignature"] = signItem(it, hexKey)
	adj, _ := json.Marshal(ad)
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	return fmt.Sprintf(`{"pspReference":%s,"originalReference":%s,"merchantAccountCode":%s,"merchantReference":%s,`+
		`"amount":{"value":%d,"currency":%s},"eventCode":%s,"success":%s,"eventDate":"2026-12-04T10:00:00+00:00",`+
		`"reason":%s,"paymentMethod":"visa","additionalData":%s}`,
		q(it.psp), q(it.orig), q(it.ma), q(it.ref), it.value, q(it.cur), q(it.code), q(it.success), q(it.reason), adj)
}

func notificationBody(live string, items ...string) []byte {
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = `{"NotificationRequestItem":` + s + `}`
	}
	return []byte(`{"notificationItems":[` + strings.Join(parts, ",") + `],"live":"` + live + `"}`)
}

func input(body []byte) sdk.WebhookInput { return sdk.WebhookInput{RawBody: body, ReceivedAt: t0} }

func TestHMACKnownVector(t *testing.T) {
	// Example payload from Adyen's HMAC documentation; the expected signature equals the
	// value used in Adyen's official library tests for this key (hex-decoded key).
	it := item{psp: "7914073381342284", ma: "TestMerchant", ref: "TestPayment-1407325143704", value: 1130,
		cur: "EUR", code: "AUTHORISATION", success: "true"}
	if got := signItem(it, testHMAC); got != "coqCmt/IZ4E3CzPvMY8zTjQVL5hYJUiBRg8UU+iCWo0=" {
		t.Fatalf("signature %s", got)
	}
	var ni notificationItem
	_ = json.Unmarshal([]byte(itemJSON(it, testHMAC)), &ni)
	if ni.signedPayload() != "7914073381342284::TestMerchant:TestPayment-1407325143704:1130:EUR:AUTHORISATION:true" {
		t.Fatalf("payload %q", ni.signedPayload())
	}
}

func TestWebhookVerify(t *testing.T) {
	body := notificationBody("false", itemJSON(defaultItem("AUTHORISATION", "true"), testHMAC))
	wrong := testkit.Conn(sdk.EnvTest, map[string]string{credHMACKey: strings.Repeat("AB", 32)}, settings(), nil, nil)
	testkit.CheckWebhookTamper(t, New(), newConn(nil), input(body), wrong)

	a, conn := New(), newConn(nil)
	v, err := a.VerifyWebhook(context.Background(), conn, input(body))
	if err != nil || v.AckBody != "[accepted]" || v.AckStatus != 200 || v.DedupeKey != "7914073381342284:AUTHORISATION:true" || v.EventType != "AUTHORISATION" {
		t.Fatalf("%+v %v", v, err)
	}
	// Signed fields tampered after signing (amount) → rejected.
	tampered := strings.Replace(string(body), `"value":1130`, `"value":1131`, 1)
	if _, err := a.VerifyWebhook(context.Background(), conn, input([]byte(tampered))); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatal("amount tamper accepted")
	}
	// Several items, even each validly signed: JSON webhooks carry one item, so a body built by
	// recombining items captured from separate notifications is rejected.
	two := notificationBody("false", itemJSON(defaultItem("AUTHORISATION", "true"), testHMAC), itemJSON(defaultItem("CAPTURE", "true"), testHMAC))
	if _, err := a.VerifyWebhook(context.Background(), conn, input(two)); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("two items: %v", err)
	}
	bad := notificationBody("false", itemJSON(defaultItem("AUTHORISATION", "true"), testHMAC), itemJSON(defaultItem("CAPTURE", "true"), strings.Repeat("CD", 32)))
	if _, err := a.VerifyWebhook(context.Background(), conn, input(bad)); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatal("one bad item must reject the request")
	}
	// The dedupe key ignores unsigned fields: a replay with an edited eventDate, reason or
	// additionalData is the same webhook.
	edited := defaultItem("AUTHORISATION", "true")
	edited.reason = "edited"
	edited.extra = map[string]string{"metadata.note": "replayed"}
	body2 := []byte(strings.Replace(string(notificationBody("true", itemJSON(edited, testHMAC))), "2026-12-04T10:00:00", "2027-01-01T00:00:00", 1))
	if v3, err := a.VerifyWebhook(context.Background(), conn, input(body2)); err != nil || v3.DedupeKey != v.DedupeKey {
		t.Fatalf("edited unsigned fields: %+v %v", v3, err)
	}
	for _, b := range []string{``, `{}`, `{"notificationItems":[]}`, `[accepted]`,
		`{"notificationItems":[{"NotificationRequestItem":{"pspReference":"1","eventCode":"X","success":"true"}}]}`} {
		if _, err := a.VerifyWebhook(context.Background(), conn, input([]byte(b))); !errors.Is(err, sdk.ErrInvalidSignature) {
			t.Fatalf("%q: %v", b, err)
		}
	}
	notHex := testkit.Conn(sdk.EnvTest, map[string]string{credHMACKey: "not-hex"}, settings(), nil, nil)
	if _, err := a.VerifyWebhook(context.Background(), notHex, input(body)); !errors.Is(err, sdk.ErrMissingSecret) {
		t.Fatalf("non-hex key: %v", err)
	}
	if _, err := a.VerifyWebhook(context.Background(), testkit.Conn(sdk.EnvTest, nil, nil, nil, nil), input(body)); !errors.Is(err, sdk.ErrMissingSecret) {
		t.Fatalf("missing key: %v", err)
	}
}

func parseOne(t *testing.T, conn sdk.Connection, it item) sdk.Observation {
	t.Helper()
	a := New()
	v, err := a.VerifyWebhook(context.Background(), conn, input(notificationBody("false", itemJSON(it, testHMAC))))
	if err != nil {
		t.Fatal(err)
	}
	obs, err := a.ParseWebhook(context.Background(), conn, v)
	if err != nil || len(obs) != 1 {
		t.Fatalf("%v %v", obs, err)
	}
	return obs[0]
}

func TestParseWebhookPayments(t *testing.T) {
	manualConn := newConn(nil)
	manualConn.Settings = map[string]string{"merchant_account": testMA, "capture_mode": "manual"}
	withMeta := defaultItem("AUTHORISATION", "true")
	withMeta.extra = map[string]string{"metadata.paymesh_capture": "manual", "cardSummary": "1111"}
	refused := defaultItem("AUTHORISATION", "false")
	refused.reason = "Not enough balance"
	capture := defaultItem("CAPTURE", "true")
	capture.psp, capture.orig = "8835511210681373", "7914073381342284"
	captureFailed := capture
	captureFailed.code = "CAPTURE_FAILED"
	cancel := capture
	cancel.code = "CANCELLATION"
	technical := capture
	technical.code = "TECHNICAL_CANCEL"
	// The signed reference says how the payment is captured; it works without metadata.
	manualRef, directRef := defaultItem("AUTHORISATION", "true"), defaultItem("AUTHORISATION", "true")
	manualRef.ref, directRef.ref = testRef+"-manual", testRef+"-direct"
	captureManualRef := capture
	captureManualRef.ref = testRef + "-manual"
	cor := capture
	cor.code, cor.extra = "CANCEL_OR_REFUND", map[string]string{"modification.action": "cancel"}

	cases := []struct {
		name  string
		conn  sdk.Connection
		it    item
		state sdk.AttemptState
		pid   string
		fail  sdk.FailureCode
	}{
		{"auth auto capture", newConn(nil), defaultItem("AUTHORISATION", "true"), sdk.AttemptSucceeded, "7914073381342284", ""},
		{"auth manual account", manualConn, defaultItem("AUTHORISATION", "true"), sdk.AttemptAuthorized, "7914073381342284", ""},
		{"auth manual metadata", newConn(nil), withMeta, sdk.AttemptAuthorized, "7914073381342284", ""},
		{"auth manual reference", newConn(nil), manualRef, sdk.AttemptAuthorized, "7914073381342284", ""},
		{"auth direct capture, manual account", manualConn, directRef, sdk.AttemptSucceeded, "7914073381342284", ""},
		{"capture of manual reference", newConn(nil), captureManualRef, sdk.AttemptSucceeded, "7914073381342284", ""},
		{"technical cancel", newConn(nil), technical, sdk.AttemptCancelled, "7914073381342284", sdk.FailCancelled},
		{"expire keeps the payment id", newConn(nil), defaultItem("EXPIRE", "true"), sdk.AttemptExpired, "", sdk.FailExpired},
		{"auth refused", newConn(nil), refused, sdk.AttemptFailed, "7914073381342284", sdk.FailInsufficientFunds},
		{"capture", newConn(nil), capture, sdk.AttemptSucceeded, "7914073381342284", ""},
		{"capture failed", newConn(nil), captureFailed, sdk.AttemptAuthorized, "7914073381342284", sdk.FailProcessingError},
		{"cancellation", newConn(nil), cancel, sdk.AttemptCancelled, "7914073381342284", sdk.FailCancelled},
		{"cancel_or_refund cancel", newConn(nil), cor, sdk.AttemptCancelled, "7914073381342284", sdk.FailCancelled},
		{"offer closed", newConn(nil), defaultItem("OFFER_CLOSED", "true"), sdk.AttemptExpired, "7914073381342284", sdk.FailExpired},
		{"pending", newConn(nil), defaultItem("PENDING", "true"), sdk.AttemptProcessing, "7914073381342284", ""},
	}
	for _, tc := range cases {
		o := parseOne(t, tc.conn, tc.it)
		if o.Ignored || o.Payment == nil || o.Payment.State != tc.state || o.Payment.ProviderPaymentID != tc.pid ||
			o.Payment.Source != sdk.SourceWebhook || o.Payment.ObservedAt.IsZero() {
			t.Fatalf("%s: %+v", tc.name, o.Payment)
		}
		if o.PaymentRef == nil || o.PaymentRef.ProviderReference != testRef || o.PaymentRef.ProviderPaymentID != tc.pid {
			t.Fatalf("%s ref %+v", tc.name, o.PaymentRef)
		}
		if tc.fail != "" && (o.Payment.Failure == nil || o.Payment.Failure.Code != tc.fail) {
			t.Fatalf("%s failure %+v", tc.name, o.Payment.Failure)
		}
	}
	// Only CAPTURE_FAILED takes back a confirmed capture; a refused CAPTURE request does not.
	captureRefused := capture
	captureRefused.success, captureRefused.reason = "false", "Insufficient balance on payment"
	if o := parseOne(t, newConn(nil), captureRefused); o.Payment.State != sdk.AttemptAuthorized || o.Payment.CaptureFailed ||
		o.Payment.Failure.Message != captureRefused.reason {
		t.Fatalf("refused capture %+v", o.Payment)
	}
	if o := parseOne(t, newConn(nil), captureFailed); !o.Payment.CaptureFailed {
		t.Fatal("CAPTURE_FAILED does not say that the capture was taken back")
	}
	if o := parseOne(t, newConn(nil), withMeta); o.Payment.AmountAuthorized != 1130 || o.Payment.MethodDetails.CardLast4 != "1111" {
		t.Fatalf("amount/details %+v", o.Payment)
	}
	// Unsigned metadata can downgrade to authorized but never promote to succeeded.
	promote := defaultItem("AUTHORISATION", "true")
	promote.extra = map[string]string{"metadata.paymesh_capture": "automatic"}
	if o := parseOne(t, manualConn, promote); o.Payment.State != sdk.AttemptAuthorized {
		t.Fatal("unsigned metadata promoted the state")
	}
}

func TestParseWebhookRefundsDisputesIgnored(t *testing.T) {
	rf := defaultItem("REFUND", "true")
	rf.psp, rf.orig, rf.ref, rf.value = "REF123", "7914073381342284", "rfd_ref_1", 300
	o := parseOne(t, newConn(nil), rf)
	if o.Kind != sdk.ObsRefund || o.Refund.State != sdk.RefundSucceeded || o.Refund.Amount.Amount != 300 ||
		o.RefundRef.ProviderReference != "rfd_ref_1" || o.RefundRef.ProviderRefundID != "REF123" || o.RefundRef.Payment.ProviderPaymentID != "7914073381342284" {
		t.Fatalf("refund %+v %+v", o.Refund, o.RefundRef)
	}
	for _, c := range []struct{ code, success string }{{"REFUND", "false"}, {"REFUND_FAILED", "true"}, {"REFUNDED_REVERSED", "true"}} {
		it := rf
		it.code, it.success = c.code, c.success
		if o := parseOne(t, newConn(nil), it); o.Refund == nil || o.Refund.State != sdk.RefundFailed || o.Refund.Failure == nil {
			t.Fatalf("%s/%s: %+v", c.code, c.success, o.Refund)
		}
	}
	coded := rf
	coded.code, coded.reason = "REFUND_FAILED", "Error when attempting transfer : NO_RESPONSE_WITHIN_TIMEOUT"
	coded.extra = map[string]string{"refusalReasonCode": "4", "refusalReason": "Acquirer Error"}
	if o := parseOne(t, newConn(nil), coded); o.Refund.Failure.Code != sdk.FailProcessingError {
		t.Fatalf("refund failure code: %+v", o.Refund.Failure)
	}
	cor := rf
	cor.code, cor.extra = "CANCEL_OR_REFUND", map[string]string{"modification.action": "refund"}
	if o := parseOne(t, newConn(nil), cor); o.Refund == nil || o.Refund.State != sdk.RefundSucceeded {
		t.Fatal("cancel_or_refund refund")
	}

	for code, want := range map[string]sdk.DisputeStatus{"NOTIFICATION_OF_CHARGEBACK": sdk.DisputeNeedsResponse,
		"CHARGEBACK": sdk.DisputeNeedsResponse, "CHARGEBACK_REVERSED": sdk.DisputeUnderReview, "SECOND_CHARGEBACK": sdk.DisputeLost,
		"DISPUTE_DEFENSE_PERIOD_ENDED": sdk.DisputeLost, "ISSUER_RESPONSE_TIMEFRAME_EXPIRED": sdk.DisputeWon,
		"DISPUTE_OPENED_WITH_CHARGEBACK": sdk.DisputeNeedsResponse, "SCHEME_ARBITRATION": sdk.DisputeUnderReview,
		"SCHEME_ARBITRATION_WON": sdk.DisputeWon, "SCHEME_ARBITRATION_LOST": sdk.DisputeLost,
		"REQUEST_FOR_INFORMATION": sdk.DisputeWarningNeedsResponse} {
		it := defaultItem(code, "true")
		it.psp, it.orig = "CB1", "7914073381342284"
		it.extra = map[string]string{"chargebackReasonCode": "10.4", "defensePeriodEndsAt": "2026-12-20T00:00:00+00:00"}
		o := parseOne(t, newConn(nil), it)
		if o.Kind != sdk.ObsDispute || o.Dispute.Status != want || o.Dispute.Payment.ProviderPaymentID != "7914073381342284" ||
			o.Dispute.NetworkReasonCode != "10.4" || o.Dispute.EvidenceDueBy.IsZero() || o.Dispute.Amount.Amount != 1130 {
			t.Fatalf("%s: %+v", code, o.Dispute)
		}
	}

	// A refused void: still authorized.
	if o := parseOne(t, newConn(nil), defaultItem("CANCELLATION", "false")); o.Ignored || o.Payment.State != sdk.AttemptAuthorized || o.Payment.Failure == nil {
		t.Fatalf("refused void: %+v", o)
	}

	ign := []item{defaultItem("REPORT_AVAILABLE", "true"), defaultItem("OFFER_CLOSED", "false")}
	other := defaultItem("AUTHORISATION", "true")
	other.ma = "SomeOtherAccount"
	ign = append(ign, other)
	for _, it := range ign {
		if o := parseOne(t, newConn(nil), it); !o.Ignored {
			t.Fatalf("%s/%s/%s should be ignored: %+v", it.code, it.success, it.ma, o)
		}
	}
	// live=true notification on a test connection is ignored.
	body := notificationBody("true", itemJSON(defaultItem("AUTHORISATION", "true"), testHMAC))
	a := New()
	v, err := a.VerifyWebhook(context.Background(), newConn(nil), input(body))
	if err != nil {
		t.Fatal(err)
	}
	obs, _ := a.ParseWebhook(context.Background(), newConn(nil), v)
	if !obs[0].Ignored {
		t.Fatal("environment mismatch must be ignored")
	}
}
