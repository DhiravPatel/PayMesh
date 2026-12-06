package phonepe

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// FuzzParseWebhook wraps fuzzed JSON in a validly signed PG v1 callback envelope so the parser
// is reached, and also feeds the raw bytes as an unsigned body. Nothing may panic (CNF-WHK-10).
func FuzzParseWebhook(f *testing.F) {
	f.Add([]byte(`{"success":true,"code":"PAYMENT_SUCCESS","data":{"merchantTransactionId":"att_1","transactionId":"T1","amount":100,"state":"COMPLETED","paymentInstrument":{"type":"UPI","utr":"1"}}}`), "")
	f.Add([]byte(`{"success":false,"code":"PAYMENT_ERROR","data":{"merchantTransactionId":"att_1","responseCode":"ZA"}}`), "paymesh_kind=refund")
	f.Add([]byte(`{"code":"TIMED_OUT","data":null}`), "")
	f.Add([]byte(`{"code":7,"data":"x"}`), "%zz")
	f.Add([]byte(`null`), "")
	f.Add([]byte{}, "")
	a := New()
	conn := newConn(nil, nil)
	ctx := context.Background()
	f.Fuzz(func(t *testing.T, payload []byte, query string) {
		b64 := base64.StdEncoding.EncodeToString(payload)
		body, _ := json.Marshal(map[string]string{"response": b64})
		in := callback(nil, testSaltKey)
		in.RawBody = body
		in.Query = query
		in.Headers = http.Header{"X-Verify": {sdk.SHA256Hex(b64+testSaltKey) + "###" + testSaltIndex}}
		v, err := a.VerifyWebhook(ctx, conn, in)
		if err != nil {
			if len(payload) == 0 {
				return // empty response string is rejected as malformed
			}
			t.Fatalf("valid signature rejected: %v", err)
		}
		_, _ = a.ParseWebhook(ctx, conn, v)

		// Raw garbage as the whole body, with an arbitrary header.
		in.RawBody = payload
		in.Headers.Set("X-Verify", string(payload))
		if v, err := a.VerifyWebhook(ctx, conn, in); err == nil {
			_, _ = a.ParseWebhook(ctx, conn, v)
		}
	})
}
