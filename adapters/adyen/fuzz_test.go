package adyen

import (
	"context"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// FuzzParseWebhook checks that verification and parsing never panic on arbitrary input
// (CNF-WHK-10) and that parsed observations are well-formed.
func FuzzParseWebhook(f *testing.F) {
	f.Add([]byte(notificationBody("false", itemJSON(defaultItem("AUTHORISATION", "true"), testHMAC))))
	f.Add([]byte(notificationBody("false", itemJSON(defaultItem("REFUND", "false"), testHMAC), itemJSON(defaultItem("CHARGEBACK", "true"), testHMAC))))
	f.Add([]byte(`{"notificationItems":[{"NotificationRequestItem":{"pspReference":"1","eventCode":"CAPTURE","success":"true","amount":{"value":1e30,"currency":"IDR"},"additionalData":{"hmacSignature":7}}}]}`))
	f.Add([]byte(`{"notificationItems":[{"NotificationRequestItem":{"pspReference":"1","eventCode":"CANCEL_OR_REFUND","success":"true","amount":{"value":"12","currency":"zzz"},"additionalData":{"modification.action":"refund"}}}]}`))
	f.Add([]byte(`{"notificationItems":[null,{}]}`))
	f.Add([]byte(`[accepted]`))
	f.Fuzz(func(t *testing.T, body []byte) {
		a, conn := New(), newConn(nil)
		_, _ = a.VerifyWebhook(context.Background(), conn, sdk.WebhookInput{RawBody: body, ReceivedAt: t0})
		obs, err := a.ParseWebhook(context.Background(), conn, sdk.VerifiedWebhook{RawBody: body})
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
