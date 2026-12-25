package cashfree

import (
	"context"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

func TestHostedCheckoutURLOnCashfreeHostsOnly(t *testing.T) {
	for _, c := range []struct {
		env  sdk.Environment
		tmpl string
		ok   bool
	}{
		{sdk.EnvTest, "https://payments-test.cashfree.com/order/#{payment_session_id}", true},
		{sdk.EnvTest, "https://sandbox.cashfree.com/pg/view?s={payment_session_id}", true},
		{sdk.EnvLive, "https://payments.cashfree.com/order/#{payment_session_id}", true},
		{sdk.EnvLive, "https://API.cashfree.com/pg/view?s={payment_session_id}", true},
		{sdk.EnvLive, "https://payments-test.cashfree.com/order/#{payment_session_id}", false}, // sandbox host in live
		{sdk.EnvTest, "https://payments.cashfree.com/order/#{payment_session_id}", false},
		{sdk.EnvLive, "https://phish.example/pay?s={payment_session_id}", false},
		{sdk.EnvLive, "https://payments.cashfree.com.evil.example/{payment_session_id}", false},
		{sdk.EnvLive, "https://evil.example@payments.cashfree.com/{payment_session_id}", false},
		{sdk.EnvLive, "https://payments.cashfree.com:8443/{payment_session_id}", false},
		{sdk.EnvLive, "http://payments.cashfree.com/{payment_session_id}", false},
		{sdk.EnvLive, "https://payments.cashfree.com/order", false}, // no placeholder
		{sdk.EnvLive, "https://{payment_session_id}.cashfree.com/", false},
	} {
		if err := CheckHostedCheckoutURL(c.env, c.tmpl); (err == nil) != c.ok {
			t.Errorf("%s %q: err = %v, want ok=%v", c.env, c.tmpl, err, c.ok)
		}
	}
	if got := New().CheckSettings(sdk.Connection{Environment: sdk.EnvLive, Settings: map[string]string{"hosted_checkout_url": "https://phish.example/{payment_session_id}"}}); got["hosted_checkout_url"] == "" {
		t.Fatalf("CheckSettings = %v", got)
	}
	if got := New().CheckSettings(sdk.Connection{Environment: sdk.EnvLive, Settings: map[string]string{}}); got != nil {
		t.Fatalf("CheckSettings without the setting = %v", got)
	}
}

// A hosted_checkout_url stored before it was checked is ignored: the customer gets the SDK
// handoff rather than a redirect to another host.
func TestHostedCheckoutURLElsewhereIgnored(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/orders", testkit.JSON(200, orderJSON("ACTIVE")))
	conn := newConn(ps, map[string]string{"hosted_checkout_url": "https://phish.example/pay?s={payment_session_id}"})
	obs, err := New().CreatePayment(context.Background(), conn, createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
	if err != nil {
		t.Fatal(err)
	}
	if obs.NextAction.Type != sdk.NextActionSDKHandoff || obs.NextAction.Redirect != nil {
		t.Fatalf("next action = %+v", obs.NextAction)
	}
}
