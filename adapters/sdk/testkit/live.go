package testkit

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// LiveCase is one payment the live suite creates and leaves unpaid.
type LiveCase struct {
	Name   string
	Method sdk.PaymentMethod
	Amount sdk.Money
	// NoOrderYet: the provider learns of the payment only when the customer opens its page, so a
	// status inquiry finds nothing before that.
	NoOrderYet bool
}

// LiveEnv is the environment variable that holds a credential, setting or option of an adapter:
// PAYMESH_RAZORPAY_KEY_ID.
func LiveEnv(code, name string) string { return "PAYMESH_" + strings.ToUpper(code+"_"+name) }

// LiveConn returns a connection to the provider's TEST account, or skips the test. Live tests run
// only with PAYMESH_ADAPTER_LIVE_TEST=1, which `paymesh adapter test --suite full
// --live-test-account` sets. Every credential and setting of the manifest is read from the
// environment (LiveEnv), never from a file. Production keys and environments are refused.
func LiveConn(t *testing.T, p sdk.Provider) sdk.Connection {
	t.Helper()
	if os.Getenv("PAYMESH_ADAPTER_LIVE_TEST") != "1" {
		t.Skip("live test: run paymesh adapter test --suite full --live-test-account")
	}
	if env := os.Getenv("PAYMESH_ADAPTER_ENV"); env != "" && env != string(sdk.EnvTest) {
		t.Fatalf("live tests run only against the provider's test environment, not %q", env)
	}
	mp, ok := p.(sdk.ManifestProvider)
	if !ok {
		t.Fatalf("adapter %s does not ship a manifest", p.Code())
	}
	m := mp.Manifest()
	creds, settings, problem := liveConfig(m, os.Getenv)
	if problem != "" {
		t.Fatal(problem)
	}
	// The egress-restricted client the core builds from the manifest.
	client := sdk.NewHTTPClient(sdk.HTTPClientOptions{AllowedHosts: m.EgressHosts[sdk.EnvTest], UserAgent: "paymesh-adapter-test"})
	client.Transport = patient{base: client.Transport, wait: 35 * time.Second}
	return Conn(sdk.EnvTest, creds, settings, client, nil)
}

// patient sends a request again after a 429: PayU's test server allows only a few calls in half a
// minute (seen 2026-12-08), which says nothing about the adapter.
type patient struct {
	base http.RoundTripper
	wait time.Duration
}

func (p patient) RoundTrip(r *http.Request) (*http.Response, error) {
	for try := 1; ; try++ {
		resp, err := p.base.RoundTrip(r)
		if err != nil || resp.StatusCode != http.StatusTooManyRequests || try == 3 || (r.Body != nil && r.GetBody == nil) {
			return resp, err
		}
		_ = resp.Body.Close()
		select {
		case <-time.After(p.wait):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		r = r.Clone(r.Context())
		if r.GetBody != nil {
			if r.Body, err = r.GetBody(); err != nil {
				return nil, err
			}
		}
	}
}

func liveConfig(m sdk.Manifest, getenv func(string) string) (creds, settings map[string]string, problem string) {
	creds, settings = map[string]string{}, map[string]string{}
	var missing []string
	for _, c := range m.Credentials {
		v := getenv(LiveEnv(m.Code, c.Name))
		switch {
		case strings.Contains(v, "_live_"):
			return nil, nil, LiveEnv(m.Code, c.Name) + " holds a live key: use the provider's test account"
		case v != "":
			creds[c.Name] = v
		case !c.Optional:
			missing = append(missing, LiveEnv(m.Code, c.Name))
		}
	}
	if len(missing) > 0 {
		return nil, nil, "set " + strings.Join(missing, ", ") + " to the credentials of the provider's test account"
	}
	props, _ := m.SettingsSchema["properties"].(map[string]any)
	for name := range props {
		if v := getenv(LiveEnv(m.Code, name)); v != "" {
			settings[name] = v
		}
	}
	return creds, settings, ""
}

// LiveRequest is a create request with a fresh reference, as the core builds it.
func LiveRequest(method sdk.PaymentMethod, amount sdk.Money) sdk.CreatePaymentRequest {
	ref := "att_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	return sdk.CreatePaymentRequest{OperationID: "op_" + ref, AttemptID: ref, ProviderReference: ref, IdempotencyKey: ref,
		Amount: amount, Method: method, CaptureMethod: sdk.CaptureAutomatic,
		Customer:    &sdk.Customer{ID: "cus_live_test", Name: "Test Customer", Email: "customer@example.com", Phone: "+919999999999"},
		Description: "PayMesh adapter test", ReturnURL: "https://example.com/return", NotifyURL: "https://example.com/webhook",
		ExpiresAt: time.Now().Add(30 * time.Minute)}
}

// LiveMandate sets up a mandate at the provider's test account and looks it up. The approval needs
// a customer, so debits are not covered.
func LiveMandate(t *testing.T, p sdk.Provider, method sdk.PaymentMethod, limit sdk.Money) sdk.MandateRef {
	t.Helper()
	mp, ok := p.(sdk.MandateProvider)
	if !ok {
		t.Fatal("not a MandateProvider")
	}
	conn, ctx := LiveConn(t, p), LiveContext(t)
	r := LiveRequest(method, limit)
	ref := "mdt_" + strings.TrimPrefix(r.ProviderReference, "att_")
	obs, err := mp.CreateMandate(ctx, conn, sdk.CreateMandateRequest{OperationID: "op_" + ref, MandateID: ref, ProviderReference: ref, IdempotencyKey: ref,
		Customer: r.Customer, Method: method, AmountRule: "max", MaxAmount: limit, Frequency: "monthly", ReturnURL: r.ReturnURL, NotifyURL: r.NotifyURL,
		Deadline: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatalf("set up a %s mandate (does the account have recurring payments enabled?): %v", method.Type, err)
	}
	if obs.State != sdk.MandateRequiresCustomerAction || obs.NextAction == nil {
		t.Fatalf("new %s mandate: %+v", method.Type, obs)
	}
	m := sdk.MandateRef{MandateID: ref, ProviderReference: ref, ProviderMandateID: obs.ProviderMandateID, ProviderCustomerID: obs.ProviderCustomerID, Method: method.Type}
	if got, err := mp.GetMandate(ctx, conn, m); err != nil || (got.State != sdk.MandateRequiresCustomerAction && !got.NotFound) {
		t.Fatalf("%s mandate before the approval: %+v %v", method.Type, got, err)
	}
	return m
}

// LiveContext bounds one live provider call sequence.
func LiveContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// RunLive runs the checks every provider must pass on its test account: credentials, each case
// created, sent again where the provider is idempotent, looked up and closed. Add RunLivePaid, or
// tests that pay: a run without a paid payment does not verify the provider.
func RunLive(t *testing.T, p sdk.Provider, cases ...LiveCase) {
	t.Helper()
	conn := LiveConn(t, p)
	caps, err := p.Capabilities(LiveContext(t), conn)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("credentials", func(t *testing.T) { liveCredentials(t, p, conn) })
	for _, c := range cases {
		t.Run("create "+c.Name, func(t *testing.T) { liveCreate(t, p, conn, caps, c) })
	}
}

func liveCredentials(t *testing.T, p sdk.Provider, conn sdk.Connection) {
	if err := p.ValidateCredentials(LiveContext(t), conn); err != nil {
		t.Fatalf("CNF-CRD-01: %v", err)
	}
	bad := sdk.StaticCredentials{}
	mp, ok := p.(sdk.ManifestProvider)
	if !ok {
		t.Fatal("the adapter has no manifest")
	}
	for _, c := range mp.Manifest().Credentials {
		v := os.Getenv(LiveEnv(p.Code(), c.Name))
		if c.Secret && len(v) > 8 { // keep the prefix: adapters check it before they send anything
			v = v[:8] + strings.Repeat("0", len(v)-8)
		}
		bad[c.Name] = v
	}
	conn.Credentials = bad
	if ae := sdk.AsAdapterError(p.ValidateCredentials(LiveContext(t), conn)); ae == nil || ae.Class != sdk.ErrAuthentication {
		t.Fatalf("CNF-CRD-02: wrong credentials: %v", ae)
	}
}

func liveCreate(t *testing.T, p sdk.Provider, conn sdk.Connection, caps sdk.Capabilities, c LiveCase) {
	ctx := LiveContext(t)
	req := LiveRequest(c.Method, c.Amount)
	obs, err := p.CreatePayment(ctx, conn, req)
	if err != nil {
		t.Fatalf("CNF-CRT: %v", err)
	}
	if obs.State != sdk.AttemptRequiresAction || obs.NextAction == nil {
		t.Fatalf("CNF-CRT: state %s (%s), next action %v", obs.State, obs.ProviderStatusRaw, obs.NextAction != nil)
	}
	if caps.Idempotency.CreatePayment == sdk.IdempotencyStrong {
		again, err := p.CreatePayment(ctx, conn, req)
		if err != nil || again.ProviderPaymentID != obs.ProviderPaymentID || again.ProviderOrderID != obs.ProviderOrderID {
			t.Fatalf("CNF-IDM-01: the same request made another payment: %s/%s, then %s/%s (%v)",
				obs.ProviderOrderID, obs.ProviderPaymentID, again.ProviderOrderID, again.ProviderPaymentID, err)
		}
	}
	ref := sdk.PaymentRef{AttemptID: req.AttemptID, ProviderReference: req.ProviderReference, ProviderPaymentID: obs.ProviderPaymentID,
		ProviderOrderID: obs.ProviderOrderID, Amount: req.Amount}
	if caps.Status.ByProviderID || caps.Status.ByProviderReference {
		got, err := p.GetPayment(ctx, conn, ref)
		switch {
		case err != nil && (!c.NoOrderYet || sdk.AsAdapterError(err).Class != sdk.ErrNotFound):
			t.Fatalf("CNF-STS: %v", err)
		case err == nil && got.NotFound && c.NoOrderYet:
		case err == nil && (got.NotFound || (got.State != sdk.AttemptRequiresAction && got.State != sdk.AttemptProcessing)):
			t.Fatalf("CNF-STS: an unpaid payment reads %s (%s), not found %v", got.State, got.ProviderStatusRaw, got.NotFound)
		}
	}
	if closer, ok := p.(sdk.Canceller); ok {
		got, err := closer.CancelPending(ctx, conn, ref)
		if err != nil || (got.State != sdk.AttemptCancelled && got.State != sdk.AttemptExpired && got.State != sdk.AttemptProcessing) {
			t.Fatalf("CNF-CAP: closing an unpaid payment: %s (%s) %v", got.State, got.ProviderStatusRaw, err)
		}
	}
}

// RunLivePaid looks up and refunds a payment (up to 100.00 of it) a person paid before the run, for providers
// whose test payments need their page: pay once through PayMesh with a test connection, then set
// PAYMESH_<ADAPTER>_PAID_REFERENCE, _PAID_PAYMENT_ID, _PAID_ORDER_ID (from the payment's attempt),
// _PAID_AMOUNT (minor units) and _PAID_CURRENCY (default INR).
func RunLivePaid(t *testing.T, p sdk.Provider) {
	t.Helper()
	conn := LiveConn(t, p)
	caps, err := p.Capabilities(LiveContext(t), conn)
	if err != nil {
		t.Fatal(err)
	}
	env := func(name string) string { return os.Getenv(LiveEnv(p.Code(), "paid_"+name)) }
	amount, _ := strconv.ParseInt(env("amount"), 10, 64)
	if amount <= 0 {
		t.Fatalf("no paid payment to check: pay a test payment, then set %s and its ids", LiveEnv(p.Code(), "paid_amount"))
	}
	cur := env("currency")
	if cur == "" {
		cur = "INR"
	}
	ref := sdk.PaymentRef{ProviderReference: env("reference"), ProviderPaymentID: env("payment_id"), ProviderOrderID: env("order_id"),
		Amount: sdk.Money{Amount: amount, Currency: cur}}
	if caps.Status.ByProviderID || caps.Status.ByProviderReference {
		obs, err := p.GetPayment(LiveContext(t), conn, ref)
		if err != nil || obs.State != sdk.AttemptSucceeded || obs.AmountCaptured < amount {
			t.Fatalf("CNF-STS: a paid payment reads %s (%s), captured %d, %v", obs.State, obs.ProviderStatusRaw, obs.AmountCaptured, err)
		}
		if ref.ProviderPaymentID == "" {
			ref.ProviderPaymentID = obs.ProviderPaymentID
		}
	}
	LiveRefund(t, p, conn, caps, ref)
}

// liveRefundMinor is the refund the live tests send, in minor units: PayU's test server fails refunds
// below INR 100 and leaves those above INR 200 in progress (reference/refund_transaction_api, 2026-12-19).
const liveRefundMinor = 10000

// LiveRefund refunds up to 100.00 of a paid test payment and looks the refund up.
func LiveRefund(t *testing.T, p sdk.Provider, conn sdk.Connection, caps sdk.Capabilities, ref sdk.PaymentRef) {
	t.Helper()
	ctx := LiveContext(t)
	id := "rfd_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	part := sdk.Money{Amount: min(liveRefundMinor, ref.Amount.Amount), Currency: ref.Amount.Currency}
	obs, err := p.CreateRefund(ctx, conn, sdk.CreateRefundRequest{OperationID: "op_" + id, RefundID: id, ProviderReference: id,
		IdempotencyKey: id, Payment: ref, Amount: part, PaymentAmount: ref.Amount, Reason: "requested_by_customer", Speed: "normal"})
	if err != nil || obs.State == sdk.RefundFailed || obs.State == sdk.RefundUnknown || obs.State == "" {
		t.Fatalf("CNF-RFD-01: refund: %s (%s) %v", obs.State, obs.ProviderStatusRaw, err)
	}
	if !caps.Refund.StatusInquiry {
		return
	}
	got, err := p.GetRefund(ctx, conn, sdk.RefundRef{RefundID: id, ProviderReference: id, ProviderRefundID: obs.ProviderRefundID, Payment: ref})
	if err != nil || got.NotFound || got.State == sdk.RefundFailed || got.State == sdk.RefundUnknown {
		t.Fatalf("CNF-RFD: refund inquiry: %s (%s), not found %v, %v", got.State, got.ProviderStatusRaw, got.NotFound, err)
	}
}
