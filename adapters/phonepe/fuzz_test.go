package phonepe

import (
	"net/http"
	"testing"

	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// FuzzParseWebhook feeds arbitrary bodies to the webhook parser and to the parser of the order and
// refund status they lead to. Nothing may panic (CNF-WHK-10).
func FuzzParseWebhook(f *testing.F) {
	f.Add([]byte(`{"event":"checkout.order.completed","payload":{"merchantOrderId":"att_1"}}`), []byte(`{"state":"COMPLETED","amount":100,"paymentDetails":[`+upiDone+`]}`))
	f.Add([]byte(`{"event":"pg.refund.failed","payload":{"merchantRefundId":"rfd_1"}}`), []byte(`{"state":"FAILED","amount":"7","errorCode":"X"}`))
	f.Add([]byte(`{"event":7,"payload":"x"}`), []byte(`null`))
	f.Add([]byte(`null`), []byte{})
	ps := testkit.NewProviderServer(f)
	var answer []byte
	ps.Handle("POST", pathToken, tokenRoute(nil))
	ps.Handle("GET", prefix, func(testkit.Call) (int, http.Header, []byte) { return 200, nil, answer })
	a, conn := New(), newConn(ps, nil)
	f.Fuzz(func(t *testing.T, body, status []byte) {
		answer = status
		v, err := a.VerifyWebhook(ctx, conn, webhook(string(body)))
		if err != nil {
			t.Fatalf("valid credentials rejected: %v", err)
		}
		_, _ = a.ParseWebhook(ctx, conn, v)
	})
}
