package sandbox

import (
	"context"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// FuzzParseWebhook feeds arbitrary bodies through VerifyWebhook (signed with the connection's
// secret, so the parser is reached) and ParseWebhook, as the provider adapters' fuzz targets do.
// Neither may panic (CNF-WHK-10), and a wrong signature is never accepted.
func FuzzParseWebhook(f *testing.F) {
	f.Add(paymentEvent("succeeded"))
	f.Add(paymentEvent("failed"))
	f.Add([]byte(`{"id":"sbxevt_1","type":"refund.succeeded","data":{"object":"refund","id":"sbx_rfd_1","amount":-5}}`))
	f.Add([]byte(`{"id":"evt_1","type":"payment_intent.succeeded","data":{"object":{"id":"pi_1","status":"succeeded","amount":1}}}`))
	f.Add([]byte(`{"id":"","type":""}`))
	f.Add([]byte(`null`))
	f.Add([]byte{})
	a := New(Config{})
	c, _ := conn(sdk.EnvTest, nil)
	ctx := context.Background()
	f.Fuzz(func(t *testing.T, body []byte) {
		v, err := a.VerifyWebhook(ctx, c, signed(body, t0, secret))
		if err == nil {
			_, _ = a.ParseWebhook(ctx, c, v)
		}
		if _, err := a.VerifyWebhook(ctx, c, signed(body, t0, "whsec_other")); err == nil {
			t.Fatal("a body signed with another secret was accepted")
		}
	})
}
