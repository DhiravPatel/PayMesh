package template

import (
	"context"
	"os"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Live tests run against the provider's TEST account. They skip unless
// PAYMESH_ADAPTER_LIVE_TEST=1, which `paymesh adapter test --suite full --live-test-account`
// sets (together with PAYMESH_ADAPTER_ENV=test). Credentials come from environment variables
// only, never from files in the repository:
//
//	export PAYMESH_TEMPLATE_KEY_ID=...          # test-mode key ID
//	export PAYMESH_TEMPLATE_KEY_SECRET=...      # test-mode key secret
//	export PAYMESH_TEMPLATE_BASE_URL=...        # optional: alternate sandbox base URL
//	paymesh adapter test --adapter template --suite full --env test --live-test-account
//
// Live runs never touch a live (production) account: PAYMESH_ADAPTER_ENV must be "test".
//
// TEMPLATE: add one live test per declared method/flow, refund path and status inquiry, and
// save scrubbed responses as fixtures (fixtures/README.md).

func liveConn(t *testing.T) sdk.Connection {
	t.Helper()
	if os.Getenv("PAYMESH_ADAPTER_LIVE_TEST") != "1" {
		t.Skip("live test: set PAYMESH_ADAPTER_LIVE_TEST=1 (paymesh adapter test --suite full --live-test-account)")
	}
	if env := os.Getenv("PAYMESH_ADAPTER_ENV"); env != "" && env != string(sdk.EnvTest) {
		t.Fatalf("live tests run only against the provider's test environment, not %q", env)
	}
	keyID, keySecret := os.Getenv("PAYMESH_TEMPLATE_KEY_ID"), os.Getenv("PAYMESH_TEMPLATE_KEY_SECRET")
	if keyID == "" || keySecret == "" {
		t.Fatal("set PAYMESH_TEMPLATE_KEY_ID and PAYMESH_TEMPLATE_KEY_SECRET to the provider's test credentials")
	}
	settings := map[string]string{}
	if u := os.Getenv("PAYMESH_TEMPLATE_BASE_URL"); u != "" {
		settings[settingBaseURL] = u
	}
	// The same egress-restricted client the core builds from the manifest.
	client := sdk.NewHTTPClient(sdk.HTTPClientOptions{AllowedHosts: manifest.EgressHosts[sdk.EnvTest], UserAgent: "paymesh-adapter-test"})
	return testkit.Conn(sdk.EnvTest, map[string]string{credKeyID: keyID, credKeySecret: keySecret}, settings, client, nil)
}

func liveCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestLiveValidateCredentials(t *testing.T) {
	conn := liveConn(t)
	if err := New().ValidateCredentials(liveCtx(t), conn); err != nil {
		t.Fatal(err)
	}
	bad := conn
	bad.Credentials = sdk.StaticCredentials{credKeyID: "invalid", credKeySecret: "invalid"}
	err := New().ValidateCredentials(liveCtx(t), bad)
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrAuthentication {
		t.Fatalf("invalid credentials: err = %v", err)
	}
}

func TestLiveCreateAndInquireUPIIntent(t *testing.T) {
	conn := liveConn(t)
	ref := "att_live_" + time.Now().UTC().Format("20060102T150405")
	req := createReq(upiIntent)
	req.OperationID, req.AttemptID, req.ProviderReference = "op_"+ref, ref, ref
	req.Amount = sdk.Money{Amount: 100, Currency: "INR"}
	obs, err := New().CreatePayment(liveCtx(t), conn, req)
	if err != nil {
		t.Fatal(err)
	}
	if obs.State != sdk.AttemptRequiresAction || obs.NextAction == nil {
		t.Fatalf("create: obs = %+v", obs)
	}
	got, err := New().GetPayment(liveCtx(t), conn, sdk.PaymentRef{ProviderReference: ref})
	if err != nil || got.ProviderPaymentID != obs.ProviderPaymentID {
		t.Fatalf("inquiry by reference: obs = %+v err = %v", got, err)
	}
}
