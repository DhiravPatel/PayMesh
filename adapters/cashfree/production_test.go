package cashfree

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Regression tests for the review against the official docs of 2026-12-08.

func sentOrder(t *testing.T, settings map[string]string, mut func(*sdk.CreatePaymentRequest)) (map[string]any, testkit.Call) {
	t.Helper()
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/orders", testkit.JSON(200, orderJSON("ACTIVE")))
	req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
	mut(&req)
	if _, err := New().CreatePayment(context.Background(), newConn(ps, settings), req); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(ps.Calls()[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	return body, ps.Calls()[0]
}

// An optional field Cashfree would reject is left out instead of losing the sale.
func TestOptionalFieldsNeverLoseASale(t *testing.T) {
	body, _ := sentOrder(t, nil, func(r *sdk.CreatePaymentRequest) {
		r.Customer = &sdk.Customer{ID: "c", Email: "not an address", Name: "Al", Phone: "+91 99999-88888"}
		r.Description, r.ReturnURL = "ab", "https://paymesh.test/"+strings.Repeat("x", 250)
		r.NotifyURL = "http://paymesh.test/hook"
	})
	cust, meta := body["customer_details"].(map[string]any), body["order_meta"].(map[string]any)
	if cust["customer_phone"] != "9999988888" || cust["customer_email"] != nil || cust["customer_name"] != nil ||
		body["order_note"] != nil || meta["return_url"] != nil || meta["notify_url"] != nil {
		t.Fatalf("body = %v", body)
	}
	body, _ = sentOrder(t, nil, func(r *sdk.CreatePaymentRequest) {
		r.Description, r.Customer.Name = "Preauth_Transaction", strings.Repeat("é", 120)
	})
	if name := body["customer_details"].(map[string]any)["customer_name"].(string); body["order_note"] != nil || name != strings.Repeat("é", 100) {
		t.Fatalf("body = %v", body)
	}
	body, _ = sentOrder(t, map[string]string{"default_customer_phone": "8888888888"}, func(r *sdk.CreatePaymentRequest) { r.Customer.Phone = "123" })
	if body["customer_details"].(map[string]any)["customer_phone"] != "8888888888" {
		t.Fatalf("invalid phone not replaced: %v", body)
	}
}

// PayMesh's signed return link can be longer than Cashfree's return_url: it then goes without its
// signature (the customer still comes back), and the shortening is logged, without the signature.
func TestLongReturnLinkLosesItsSignatureLoudly(t *testing.T) {
	base := "https://paymesh.test/" + strings.Repeat("p", 180) + "/checkout/return/att_01JX/done"
	link := base + "?rt=1766500000.abcdefghijklmnopqrstuvwxyz012345"
	if len(base) > maxURL || len(link) <= maxURL {
		t.Fatalf("lengths %d %d", len(base), len(link))
	}
	var logs bytes.Buffer
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/orders", testkit.JSON(200, orderJSON("ACTIVE")))
	req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
	req.ReturnURL = link
	if _, err := New(WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))).CreatePayment(context.Background(), newConn(ps, nil), req); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(ps.Calls()[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	if got := body["order_meta"].(map[string]any)["return_url"]; got != base {
		t.Fatalf("return_url %v", got)
	}
	if l := logs.String(); !strings.Contains(l, "return_url too long") || strings.Contains(l, "abcdefghij") {
		t.Fatalf("log %q", l)
	}
	for in, want := range map[string]string{"https://a.test/x?rt=1": "https://a.test/x?rt=1", link: base, "https://a.test/" + strings.Repeat("y", 260): ""} {
		if got := fitURL(in); got != want {
			t.Errorf("fitURL(%.40q) = %.40q", in, got)
		}
	}
}

func TestPhone(t *testing.T) {
	for in, want := range map[string]string{"9999999999": "9999999999", "+919999999999": "9999999999", "919999999999": "9999999999",
		"09999999999": "9999999999", "+1 (415) 555-0100": "+14155550100", "+6591234567": "+6591234567",
		"": "", "+": "", "12345": "", "+9199": "", "+91999999999": "", "99999abcde": ""} {
		if got := phone(in); got != want {
			t.Errorf("phone(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEMIKind(t *testing.T) {
	for kind, want := range map[string]string{"card": "ccemi,dcemi", "cardless": "cardlessemi", "": "cardlessemi,ccemi,dcemi"} {
		body, _ := sentOrder(t, nil, func(r *sdk.CreatePaymentRequest) {
			r.Method = sdk.PaymentMethod{Type: sdk.MethodEMI, EMI: &sdk.EMIMethod{Kind: kind, TenureMonths: 6}}
		})
		if got := body["order_meta"].(map[string]any)["payment_methods"]; got != want {
			t.Errorf("%q: payment_methods = %v", kind, got)
		}
	}
}

// Addresses and the statement text have no order field; they must not leave PayMesh.
func TestNoUndocumentedData(t *testing.T) {
	_, c := sentOrder(t, nil, func(r *sdk.CreatePaymentRequest) {
		r.BillingAddress = &sdk.Address{Line1: "1 Secret Street", Country: "IN"}
		r.ShippingAddress, r.StatementDescriptor = r.BillingAddress, "STATEMENT"
	})
	if b := string(c.Body); strings.Contains(b, "Secret") || strings.Contains(b, "STATEMENT") {
		t.Fatalf("body = %s", b)
	}
}

// Cashfree rejects the expiry: the order is made with a later one, and a resend sends the same.
func TestRejectedExpiry(t *testing.T) {
	var bodies, keys []string
	for range 2 {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/pg/orders", func(c testkit.Call) (int, http.Header, []byte) {
			if strings.Contains(string(c.Body), "10:30:00Z") {
				return 400, nil, []byte(`{"message":"order_expiry_time invalid","code":"order_expiry_time_invalid","type":"invalid_request_error"}`)
			}
			b, _ := json.Marshal(orderJSON("ACTIVE"))
			return 200, nil, b
		})
		obs, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
		if err != nil || obs.NextAction == nil || len(ps.Calls()) != 2 {
			t.Fatalf("obs=%+v err=%v calls=%d", obs, err, len(ps.Calls()))
		}
		a, b := ps.Calls()[0], ps.Calls()[1]
		if !strings.Contains(string(b.Body), `"order_expiry_time":"2026-12-04T10:50:00Z"`) || a.Header.Get("x-idempotency-key") == b.Header.Get("x-idempotency-key") {
			t.Fatalf("second request = %s", b.Body)
		}
		bodies, keys = append(bodies, string(b.Body)), append(keys, b.Header.Get("x-idempotency-key"))
	}
	if bodies[0] != bodies[1] || keys[0] != keys[1] {
		t.Fatal("a resend must repeat the same bytes and key")
	}
}

func TestCreatedOrderWithOtherAmount(t *testing.T) {
	o := orderJSON("ACTIVE")
	o["order_amount"] = json.Number("25.00")
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/orders", testkit.JSON(200, o))
	_, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrProtocol || ae.Definitive() {
		t.Fatalf("err = %v", err)
	}
}

// The customer pays a service fee on top: the captured amount is the order amount. With an offer
// the customer pays less.
func TestCapturedAmount(t *testing.T) {
	for paid, want := range map[string]int64{"2550.42": 250000, "2500": 250000, "2400.00": 240000} {
		ps := getServer(t, orderJSON("PAID"), paymentJSON("1", "SUCCESS", "2026-12-04T15:31:00+05:30", map[string]any{"payment_amount": json.Number(paid)}))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil || obs.State != sdk.AttemptSucceeded || obs.AmountCaptured != want || obs.AmountAuthorized != want {
			t.Fatalf("inquiry %s: obs=%+v err=%v", paid, obs, err)
		}
		ev := strings.Replace(string(paymentEvent("PAYMENT_SUCCESS_WEBHOOK", "SUCCESS")), `"payment_amount":2500.00`, `"payment_amount":`+paid, 1)
		if o := parse(t, []byte(ev)); o.Payment.AmountCaptured != want || o.PaymentRef.Amount.Amount != 250000 {
			t.Fatalf("webhook %s: %+v %+v", paid, o.Payment, o.PaymentRef)
		}
	}
}

// Nothing may look finished while a payment can still succeed.
func TestOpenPaymentKeepsTheAttemptOpen(t *testing.T) {
	early, late := "2026-12-04T15:30:00+05:30", "2026-12-04T15:31:00+05:30"
	for _, c := range []struct {
		name, order string
		payments    []any
		want        sdk.AttemptState
	}{
		{"expired order, pending payment", "EXPIRED", []any{paymentJSON("1", "PENDING", early, nil)}, sdk.AttemptProcessing},
		{"expired order, payment without bank answer", "EXPIRED", []any{paymentJSON("1", "NOT_ATTEMPTED", early, nil)}, sdk.AttemptProcessing},
		{"newer try failed, older one pending", "ACTIVE", []any{paymentJSON("1", "PENDING", early, nil), paymentJSON("2", "FAILED", late, nil)}, sdk.AttemptProcessing},
		{"under review", "ACTIVE", []any{paymentJSON("1", "FLAGGED", early, nil)}, sdk.AttemptProcessing},
		{"blocked, not captured", "PAID", []any{paymentJSON("1", "SUCCESS", early, map[string]any{"is_captured": false})}, sdk.AttemptProcessing},
		{"blocked, then captured", "PAID", []any{paymentJSON("1", "SUCCESS", early, map[string]any{"is_captured": false,
			"authorization": map[string]any{"action": "CAPTURE", "status": "SUCCESS", "captured_amount": json.Number("2500.00")}})}, sdk.AttemptSucceeded},
		{"terminated order", "TERMINATED", []any{paymentJSON("1", "FAILED", early, nil)}, sdk.AttemptCancelled},
	} {
		ps := getServer(t, orderJSON(c.order), c.payments...)
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil || obs.State != c.want {
			t.Errorf("%s: obs=%+v err=%v", c.name, obs, err)
		}
	}
}

// A webhook about blocked money must not mark the payment as paid.
func TestPreauthWebhook(t *testing.T) {
	ev := strings.Replace(string(paymentEvent("PAYMENT_SUCCESS_WEBHOOK", "SUCCESS")), `"is_captured":true,`, "", 1)
	if o := parse(t, []byte(ev)); o.Payment.State != sdk.AttemptSucceeded {
		t.Fatalf("plain payment: %+v", o.Payment)
	}
	ev = strings.Replace(ev, `"payment_message":"msg"`, `"payment_message":"PRE_AUTH|Transaction Success"`, 1)
	if o := parse(t, []byte(ev)); o.Payment.State != sdk.AttemptProcessing {
		t.Fatalf("pre-authorised payment: %+v", o.Payment)
	}
}

// A PAID order without its payment in the list must not take over the id of a failed one, and of
// two successful payments the first one counts, whatever the order of the list.
func TestPaymentIDOfPaidOrder(t *testing.T) {
	ref := sdk.PaymentRef{ProviderReference: attemptRef}
	ps := getServer(t, orderJSON("PAID"), paymentJSON("1", "FAILED", "2026-12-04T15:30:00+05:30", nil))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), ref)
	if err != nil || obs.State != sdk.AttemptSucceeded || obs.ProviderPaymentID != "" || obs.AmountCaptured != 250000 {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	ps = getServer(t, orderJSON("PAID"), paymentJSON("9", "SUCCESS", "2026-12-04T15:32:00+05:30", nil), paymentJSON("8", "SUCCESS", "2026-12-04T15:31:00+05:30", nil))
	obs, err = New().GetPayment(context.Background(), newConn(ps, nil), ref)
	if err != nil || obs.ProviderPaymentID != "8" || len(obs.DuplicateProviderPayments) != 1 || obs.DuplicateProviderPayments[0] != "9" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

// When the create response was lost, the inquiry brings the checkout session; later inquiries
// do not replace the next action.
func TestLostCreateResponse(t *testing.T) {
	for id, want := range map[string]bool{"": true, "2149460581": false} {
		ps := getServer(t, orderJSON("ACTIVE"))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef, ProviderOrderID: id})
		if err != nil || obs.State != sdk.AttemptRequiresAction || (obs.NextAction != nil) != want {
			t.Fatalf("order id %q: obs=%+v err=%v", id, obs, err)
		}
	}
}

// Cashfree refuses to terminate a paid order: the inquiry tells that it was paid.
func TestCancelPendingRefused(t *testing.T) {
	for _, code := range []string{"order_already_paid", "order_inactive"} {
		ps := getServer(t, orderJSON("PAID"), paymentJSON("7", "SUCCESS", "2026-12-04T15:31:00+05:30", nil))
		ps.Handle("PATCH", "/pg/orders/"+attemptRef, testkit.Raw(400, "application/json", []byte(`{"message":"no","code":"`+code+`","type":"invalid_request_error"}`)))
		obs, err := New().CancelPending(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil || obs.State != sdk.AttemptSucceeded || obs.ProviderPaymentID != "7" {
			t.Fatalf("%s: obs=%+v err=%v", code, obs, err)
		}
	}
	ps := getServer(t, orderJSON("ACTIVE"))
	ps.Handle("PATCH", "/pg/orders/"+attemptRef, testkit.Raw(500, "application/json", []byte(`{}`)))
	if _, err := New().CancelPending(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef}); err == nil {
		t.Fatal("a server error is no answer")
	}
}

func TestBankReferencePlaceholders(t *testing.T) {
	for in, want := range map[string]string{"NA": "", "null": "", "433812345678": "433812345678"} {
		ps := getServer(t, orderJSON("PAID"), paymentJSON("1", "SUCCESS", "2026-12-04T15:31:00+05:30", map[string]any{"bank_reference": in}))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil || obs.RRN != want || obs.UTR != want {
			t.Fatalf("%q: obs=%+v err=%v", in, obs, err)
		}
	}
}

// The documented AUTO_REFUND_STATUS_WEBHOOK has data.auto_refund: the refund of a second or late
// payment, not of the one that paid the order.
func TestAutoRefundWebhookIgnored(t *testing.T) {
	o := parse(t, []byte(`{"data":{"auto_refund":{"event":"AUTO-REFUND","cf_refund_id":1243460973,"cf_payment_id":"2148333968","order_id":"`+attemptRef+`",
		"refund_amount":39,"refund_currency":"INR","refund_type":"PAYMENT_AUTO_REFUND","refund_status":"SUCCESS",
		"refund_reason":"Multiple payments were performed against same order."}},"event_time":"2023-08-11T14:10:21+05:30","type":"AUTO_REFUND_STATUS_WEBHOOK"}`))
	if !o.Ignored {
		t.Fatalf("obs = %+v", o)
	}
}

func TestRefundWebhookSpeed(t *testing.T) {
	r := refundJSON("SUCCESS")
	delete(r, "refund_speed")
	r["requested_speed"], r["processed_speed"], r["cf_refund_id"] = "INSTANT", "STANDARD", 11325632
	b, _ := json.Marshal(map[string]any{"data": map[string]any{"refund": r}, "type": "REFUND_STATUS_WEBHOOK"})
	if o := parse(t, b); o.Refund.SpeedProcessed != "normal" || o.RefundRef.ProviderRefundID != "11325632" {
		t.Fatalf("refund = %+v", o.Refund)
	}
}

// These notes simulate an outcome in the sandbox.
func TestRefundNote(t *testing.T) {
	for note, want := range map[string]any{"failed": nil, "ab": nil, "damaged": "damaged"} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/pg/orders/", testkit.JSON(200, refundJSON("PENDING")))
		if _, err := New().CreateRefund(context.Background(), newConn(ps, nil), sdk.CreateRefundRequest{OperationID: "op_r", ProviderReference: refundRef,
			Payment: sdk.PaymentRef{ProviderReference: attemptRef}, Amount: sdk.Money{Amount: 100000, Currency: "INR"}, Reason: note}); err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(ps.Calls()[0].Body, &body)
		if body["refund_note"] != want {
			t.Fatalf("%q: body = %v", note, body)
		}
	}
}

func TestDisputeWebhooks(t *testing.T) {
	for _, c := range []struct {
		typ, status string
		want        sdk.DisputeStatus
	}{
		{"DISPUTE_CREATED", "DISPUTE_CREATED", sdk.DisputeNeedsResponse},
		{"DISPUTE_CREATED", "RETRIEVAL_CREATED", sdk.DisputeWarningNeedsResponse},
		{"DISPUTE_UPDATED", "PRE_ARBITRATION_CREATED", sdk.DisputeNeedsResponse},
		{"DISPUTE_UPDATED", "CHARGEBACK_DOCS_RECEIVED", sdk.DisputeUnderReview},
		{"DISPUTE_UPDATED", "CHARGEBACK_MERCHANT_WON", sdk.DisputeUnderReview}, // not closed yet
		{"DISPUTE_CLOSED", "CHARGEBACK_MERCHANT_WON", sdk.DisputeWon},
		{"DISPUTE_CLOSED", "ARBITRATION_MERCHANT_LOST", sdk.DisputeLost},
		{"DISPUTE_CLOSED", "CHARGEBACK_MERCHANT_ACCEPTED", sdk.DisputeAccepted},
		{"DISPUTE_CLOSED", "RETRIEVAL_MERCHANT_WON", sdk.DisputeWarningClosed},
		{"DISPUTE_UPDATED", "RETRIEVAL_DOCS_RECEIVED", sdk.DisputeUnderReview},
		{"DISPUTE_UPDATED", "RETRIEVAL_INSUFFICIENT_EVIDENCE", sdk.DisputeWarningNeedsResponse},
		{"DISPUTE_UPDATED", "SOMETHING_NEW", ""},
	} {
		o := parse(t, []byte(`{"data":{"dispute":{"dispute_id":"433475258","dispute_type":"CHARGEBACK","reason_code":"1402","reason_description":"Duplicate Processing",
			"dispute_amount":3,"respond_by":"2023-06-18T23:59:59+05:30","dispute_status":"`+c.status+`"},"order_details":{"order_id":"`+attemptRef+`","order_amount":3,
			"order_currency":"INR","cf_payment_id":885473311,"payment_amount":3,"payment_currency":"INR"},"customer_details":{"customer_phone":"8000000000"}},
			"event_time":"2023-06-15T21:50:04+05:30","type":"`+c.typ+`"}`))
		if c.want == "" {
			if !o.Ignored {
				t.Errorf("%s %s not ignored", c.typ, c.status)
			}
			continue
		}
		if d := o.Dispute; o.Kind != sdk.ObsDispute || d.Status != c.want || d.ProviderDisputeID != "433475258" || d.Amount != (sdk.Money{Amount: 300, Currency: "INR"}) ||
			d.Payment.ProviderReference != attemptRef || d.Payment.ProviderPaymentID != "885473311" || d.NetworkReasonCode != "1402" ||
			!d.EvidenceDueBy.Equal(time.Date(2023, 6, 18, 18, 29, 59, 0, time.UTC)) {
			t.Errorf("%s %s: %+v", c.typ, c.status, o.Dispute)
		}
	}
}

func TestErrorsCarryNoPersonalData(t *testing.T) {
	if got := safeMessage("customer_phone : +14155550100 and someone@okbank c@example.com are invalid"); got != "customer_phone : [redacted] and [redacted] [redacted] are invalid" {
		t.Fatalf("message = %q", got)
	}
}
