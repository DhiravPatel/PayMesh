// Package phonepe implements the PayMesh adapter for PhonePe Payment Gateway Standard Checkout
// (API v2, OAuth client credentials).
//
// CreatePayment creates an order with merchantOrderId = ProviderReference and returns a redirect
// to PhonePe's page. Status and refund calls are keyed by our own references. A webhook carries
// only a fixed credential hash, not a signature of its body, so the adapter takes nothing but the
// reference from it and reports what the status API says. PG v1 (salt key, X-VERIFY) is
// discontinued by PhonePe and no longer supported. See README.md. Maturity: experimental.
package phonepe

import (
	"context"
	_ "embed"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sdk.MustParseManifest(manifestYAML)

// Code is the stable adapter code.
const Code = "phonepe"

// Credential names (see manifest.yaml).
const (
	credClientID        = "client_id"
	credClientVersion   = "client_version"
	credClientSecret    = "client_secret"
	credWebhookUsername = "webhook_username"
	credWebhookPassword = "webhook_password"
)

// Base URLs [Verified 2026-12-08, api-reference/authorization and api-reference/create-payment].
const (
	apiBaseTest  = "https://api-preprod.phonepe.com/apis/pg-sandbox"
	apiBaseLive  = "https://api.phonepe.com/apis/pg"
	authBaseTest = apiBaseTest
	authBaseLive = "https://api.phonepe.com/apis/identity-manager"
)

// maxBody bounds provider responses read into memory.
const maxBody = 1 << 20

// Option configures the adapter.
type Option func(*Adapter)

// WithLogger sets a debug logger. Bodies are always logged through sdk.LogRedacted.
func WithLogger(l *slog.Logger) Option { return func(a *Adapter) { a.logger = l } }

// Adapter is the PhonePe provider adapter. It holds no credentials, only the short-lived access
// tokens PhonePe issued for them (token.go).
type Adapter struct {
	logger *slog.Logger

	mu     sync.Mutex
	tokens map[string]*tokenEntry
}

// New returns a PhonePe adapter.
func New(opts ...Option) *Adapter {
	a := &Adapter{tokens: map[string]*tokenEntry{}}
	for _, o := range opts {
		o(a)
	}
	return a
}

var (
	_ sdk.Provider         = (*Adapter)(nil)
	_ sdk.ManifestProvider = (*Adapter)(nil)
	_ sdk.HealthProber     = (*Adapter)(nil)
	_ sdk.MandateProvider  = (*Adapter)(nil)
)

// Code implements sdk.Provider.
func (a *Adapter) Code() string { return Code }

// Info implements sdk.Provider.
func (a *Adapter) Info() sdk.AdapterInfo { return manifest.Info() }

// Manifest implements sdk.ManifestProvider.
func (a *Adapter) Manifest() sdk.Manifest { return manifest }

func apiBase(env sdk.Environment) string {
	if env == sdk.EnvLive {
		return apiBaseLive
	}
	return apiBaseTest
}

func authBase(env sdk.Environment) string {
	if env == sdk.EnvLive {
		return authBaseLive
	}
	return authBaseTest
}

// limits: orders start at Rs. 1 [Verified 2026-12-08, api-reference/create-payment/initiate-payment].
var limits = func() (out []sdk.Limit) {
	for m := range modeTypes {
		out = append(out, sdk.Limit{Method: m, Currency: "INR", Min: minAmount})
	}
	slices.SortFunc(out, func(a, b sdk.Limit) int { return strings.Compare(string(a.Method), string(b.Method)) })
	return out
}()

// Capabilities implements sdk.Provider. Everything is experimental: nothing has been verified
// against a PhonePe account (REQ-ADP-001).
func (a *Adapter) Capabilities(_ context.Context, _ sdk.Connection) (sdk.Capabilities, error) {
	exp := sdk.MaturityExperimental
	return sdk.Capabilities{
		// Every method runs on PhonePe's page. UPI collect is not offered: the page asks for the
		// UPI ID itself and takes none from us.
		Methods: []sdk.MethodCapability{
			{Type: sdk.MethodUPI, Flows: []string{"intent", "qr"}, Verified: exp},
			{Type: sdk.MethodCard, Flows: []string{"hosted"}, Verified: exp},
			{Type: sdk.MethodNetbanking, Flows: []string{"redirect"}, Verified: exp},
			{Type: sdk.MethodWallet, Flows: []string{"redirect"}, Wallets: []string{"phonepe"}, Verified: exp},
			{Type: sdk.MethodEMI, Flows: []string{"card"}, Verified: exp},
		},
		Currencies: []string{"INR"},
		Countries:  []string{"IN"},
		Payment: sdk.PaymentCaps{
			// ThreeDS stays off: 3DS/AFA runs on PhonePe's page on its own, no request field.
			// SaveMethod stays off: see "Saved cards" in README.md.
			ProviderReferenceMaxLen:  maxReference,
			ProviderReferenceCharset: referenceCharset,
		},
		Refund: sdk.RefundCaps{
			Supported: true, Partial: true, Multiple: true, StatusInquiry: true,
			WindowDays: 90, // REFUND_FOR_TXN_OLDER_THAN_LIMIT, error-codes/common-errors
		},
		Webhooks: sdk.WebhookCaps{
			Supported:       true,
			SignatureScheme: "sha256-username-password",
			Events:          subscribedEvents,
		},
		Idempotency: sdk.IdempotencyCaps{
			CreatePayment: sdk.IdempotencyWeak, // merchantOrderId is unique; a repeat is rejected
			CreateRefund:  sdk.IdempotencyWeak, // merchantRefundId is unique
			Mandate:       sdk.IdempotencyWeak, // as orders
		},
		Status: sdk.StatusCaps{
			ByProviderReference: true,
			VisibilityDelay:     60 * time.Second, // not documented; conservative
			RefundStatus:        true,
		},
		Mandates: &sdk.MandateCaps{
			Methods:          []sdk.MethodType{sdk.MethodUPI},
			PreDebitLeadTime: 24 * time.Hour,
			MaxAmount:        map[string]int64{"INR": maxMandate},
			MaxAmountNoAuth:  map[string]int64{"INR": maxMandate},
			DebitWindow:      debitWindow,
		},
		Limits:  limits,
		Sandbox: true,
	}, nil
}

// credCheckReference is an order that never exists: asking for it has no side effect.
const credCheckReference = "pm-credcheck" //nolint:gosec // G101: a fixed lookup reference, not a credential

// ValidateCredentials asks for a new access token and checks that the order API accepts it. Other
// answers of the order API do not matter: the test environment replays canned responses.
func (a *Adapter) ValidateCredentials(ctx context.Context, conn sdk.Connection) error {
	c, err := loadCreds(ctx, conn)
	if err != nil {
		return err
	}
	if _, _, err := a.token(ctx, conn, c, true); err != nil {
		return err
	}
	_, _, err = a.orderStatus(ctx, conn, "validate_credentials", credCheckReference)
	if ae := sdk.AsAdapterError(err); ae != nil && ae.Class == sdk.ErrAuthentication {
		return err
	}
	return nil
}

// Probe implements sdk.HealthProber: any answer about the order means PhonePe is up.
func (a *Adapter) Probe(ctx context.Context, conn sdk.Connection) error {
	_, _, err := a.orderStatus(ctx, conn, "probe", credCheckReference)
	if rejected(err) {
		return nil
	}
	return err
}
