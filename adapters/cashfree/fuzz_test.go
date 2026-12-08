package cashfree

import (
	"context"
	"net/http"
	"strconv"
	"testing"
)

// FuzzParseWebhook feeds arbitrary bodies through VerifyWebhook (with a valid signature and a
// fresh timestamp, so the parser is reached) and ParseWebhook. Neither may panic (CNF-WHK-10).
func FuzzParseWebhook(f *testing.F) {
	f.Add([]byte(`{"type":"PAYMENT_SUCCESS_WEBHOOK","data":{"order":{"order_id":"a"},"payment":{"cf_payment_id":1,"payment_status":"SUCCESS","payment_amount":1.00,"payment_currency":"INR","payment_method":{"card":{"card_number":"1"}}}}}`), "sig")
	f.Add([]byte(`{"type":"PAYMENT_FAILED_WEBHOOK","data":{"order":{"order_id":"a"},"payment":{"payment_status":"FAILED","payment_method":[]},"error_details":null}}`), "")
	f.Add([]byte(`{"type":"REFUND_STATUS_WEBHOOK","data":{"refund":{"cf_refund_id":{},"refund_speed":"INSTANT","refund_amount":"x"}}}`), "x")
	f.Add([]byte(`{"type":"AUTO_REFUND_STATUS_WEBHOOK","data":{"refund":{"refund_id":"r","refund_speed":{"processed":5}}},"event_time":7}`), "")
	f.Add([]byte(`{"type":"DISPUTE_CREATED","data":{"dispute":{"dispute_id":1,"dispute_amount":"x"},"order_details":{"order_id":"a"}}}`), "")
	f.Add([]byte(`null`), "")
	f.Add([]byte{}, "")
	a := New()
	conn := newConn(nil, nil)
	ts := strconv.FormatInt(t0.Unix(), 10)
	f.Fuzz(func(t *testing.T, body []byte, garbage string) {
		in := webhookInput(body)
		v, err := a.VerifyWebhook(context.Background(), conn, in)
		if err != nil {
			t.Fatalf("valid signature rejected: %v", err)
		}
		_, _ = a.ParseWebhook(context.Background(), conn, v)
		// Garbage signature/timestamp must never panic either.
		in.Headers = http.Header{"X-Webhook-Timestamp": {garbage}, "X-Webhook-Signature": {garbage}}
		_, _ = a.VerifyWebhook(context.Background(), conn, in)
		in.Headers = http.Header{"X-Webhook-Timestamp": {ts}, "X-Webhook-Signature": {garbage}}
		_, _ = a.VerifyWebhook(context.Background(), conn, in)
	})
}
