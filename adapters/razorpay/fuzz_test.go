package razorpay

import (
	"context"
	"net/http"
	"testing"
)

// FuzzParseWebhook feeds arbitrary bodies through VerifyWebhook (with a valid signature, so
// the parser is reached) and ParseWebhook. Neither may panic (CNF-WHK-10).
func FuzzParseWebhook(f *testing.F) {
	f.Add([]byte(`{"event":"payment.captured","payload":{"payment":{"entity":{"id":"pay_1","status":"captured","notes":[]}}}}`), "evt")
	f.Add([]byte(`{"event":"order.paid","payload":{"order":{"entity":{"id":"order_1","status":"paid"}},"payment":{"entity":null}}}`), "")
	f.Add([]byte(`{"event":"refund.processed","payload":{"refund":{"entity":{"id":"rfnd_1","acquirer_data":[]}}}}`), "e")
	f.Add([]byte(`{"event":"payment.failed","payload":{"payment":{"entity":{"id":"p","notes":{"paymesh_ref":7},"acquirer_data":"x","card":{}}}}}`), "e")
	f.Add([]byte(`null`), "")
	f.Add([]byte{}, "")
	a := New()
	conn := newConn(nil, nil)
	f.Fuzz(func(t *testing.T, body []byte, eventID string) {
		in := webhookInput(body)
		in.Headers = http.Header{"X-Razorpay-Signature": {sign(body, testWebhookSecret)}, "X-Razorpay-Event-Id": {eventID}}
		v, err := a.VerifyWebhook(context.Background(), conn, in)
		if err != nil {
			t.Fatalf("valid signature rejected: %v", err)
		}
		_, _ = a.ParseWebhook(context.Background(), conn, v)
		// Unsigned/garbage signature must never panic either.
		in.Headers.Set("X-Razorpay-Signature", eventID)
		_, _ = a.VerifyWebhook(context.Background(), conn, in)
	})
}
