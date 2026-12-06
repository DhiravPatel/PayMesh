package stripe

import (
	"context"
	"net/http"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// FuzzParseWebhook checks that verification and parsing never panic on arbitrary input
// (CNF-WHK-10) and that parsed observations are well-formed.
func FuzzParseWebhook(f *testing.F) {
	f.Add([]byte(`{"id":"evt_1","type":"payment_intent.succeeded","created":1,"livemode":false,"data":{"object":{"id":"pi_1","status":"succeeded","currency":"usd","amount":100,"amount_received":100,"metadata":{"paymesh_ref":"att_1"}}}}`), "t=1,v1=00")
	f.Add([]byte(`{"id":"evt_2","type":"refund.updated","data":{"object":{"id":"re_1","object":"refund","status":"failed","currency":"isk","amount":501}}}`), "")
	f.Add([]byte(`{"id":"evt_3","type":"charge.dispute.created","data":{"object":{"id":"dp_1","status":"lost","currency":"zzz","amount":-1}}}`), "t=,v1=")
	f.Add([]byte(`{"type":"checkout.session.completed","data":{"object":{"id":"cs_1","payment_intent":{"id":"pi_1","status":"requires_capture","latest_charge":{"payment_method_details":{"card":null}}}}}}`), "v1=zz,t=9999999999")
	f.Add([]byte(`{"type":"charge.refunded","data":{"object":{"refunds":{"data":[{}]}}}}`), ",,,=")
	f.Add([]byte(`null`), "t=1")
	f.Add([]byte(`{"data":{"object":[1,2]},"type":"payment_intent.created"}`), "")
	f.Fuzz(func(t *testing.T, body []byte, header string) {
		a, conn := New(), newConn(nil)
		_, _ = a.VerifyWebhook(context.Background(), conn, sdk.WebhookInput{RawBody: body, ReceivedAt: t0,
			Headers: http.Header{"Stripe-Signature": {header}}})
		obs, err := a.ParseWebhook(context.Background(), conn, sdk.VerifiedWebhook{RawBody: body, Timestamp: t0})
		if err != nil {
			return
		}
		for _, o := range obs {
			if o.Ignored {
				continue
			}
			switch o.Kind {
			case sdk.ObsPayment:
				if o.Payment == nil || o.PaymentRef == nil {
					t.Fatalf("payment observation without payload: %+v", o)
				}
			case sdk.ObsRefund:
				if o.Refund == nil || o.RefundRef == nil {
					t.Fatalf("refund observation without payload: %+v", o)
				}
			case sdk.ObsDispute:
				if o.Dispute == nil {
					t.Fatalf("dispute observation without payload: %+v", o)
				}
			}
		}
	})
}
