// Package adyen implements the PayMesh adapter for Adyen's Checkout API v71 (spec 11.8).
// Maturity: experimental — no fixtures recorded against an Adyen test account.
//
// Model:
//   - card sdk / wallets / session APMs: POST /sessions → sdk_handoff (Drop-in) with the
//     session id, sessionData and the public client key;
//   - card hosted: POST /sessions with mode=hosted → redirect to the Adyen-hosted page;
//   - redirect APMs: POST /payments → redirect action.
//
// The Checkout API has no general "get payment"; Status.ByProviderReference and ByProviderID
// are both false. Lost responses are resolved by idempotent replay (idempotency-key, strong,
// valid ≥ 7 days) and by webhooks. Modifications (capture, cancel, refund) are asynchronous:
// the API acknowledges with status "received" and the final result arrives by webhook.
package adyen

import (
	"context"
	_ "embed"
	"log/slog"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Code is the stable adapter code.
const Code = "adyen"

const (
	apiVersion = "v71"
	testBase   = "https://checkout-test.adyen.com/" + apiVersion
	// idempotencyKeyMaxLen: https://docs.adyen.com/development-resources/api-idempotency.
	idempotencyKeyMaxLen = 64
	// referenceMaxLen: 80 characters (v71 specification of /payments), minus the longest suffix (refManual).
	referenceMaxLen = 80 - len(refManual)
	maxBody         = 4 << 20

	credAPIKey    = "api_key"
	credClientKey = "client_key"
	credHMACKey   = "hmac_key"

	metaRef     = "paymesh_ref"
	metaCapture = "paymesh_capture"
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sdk.MustParseManifest(manifestYAML)

// Adapter is the Adyen provider adapter. It is stateless and safe for concurrent use.
type Adapter struct {
	logger *slog.Logger
}

// Option configures the adapter.
type Option func(*Adapter)

// WithLogger sets a debug logger. Bodies are always passed through sdk.LogRedacted.
func WithLogger(l *slog.Logger) Option { return func(a *Adapter) { a.logger = l } }

// New returns an Adyen adapter.
func New(opts ...Option) *Adapter {
	a := &Adapter{}
	for _, o := range opts {
		o(a)
	}
	return a
}

var (
	_ sdk.Provider         = (*Adapter)(nil)
	_ sdk.ManifestProvider = (*Adapter)(nil)
	_ sdk.Capturer         = (*Adapter)(nil)
	_ sdk.Voider           = (*Adapter)(nil)
	_ sdk.HealthProber     = (*Adapter)(nil)
	_ sdk.MandateProvider  = (*Adapter)(nil)
)

// Code implements sdk.Provider.
func (a *Adapter) Code() string { return Code }

// Info implements sdk.Provider.
func (a *Adapter) Info() sdk.AdapterInfo { return manifest.Info() }

// Manifest implements sdk.ManifestProvider.
func (a *Adapter) Manifest() sdk.Manifest { return manifest }

// Capabilities implements sdk.Provider. Everything is experimental (REQ-ADP-001).
func (a *Adapter) Capabilities(_ context.Context, conn sdk.Connection) (sdk.Capabilities, error) {
	return sdk.Capabilities{
		Methods: []sdk.MethodCapability{
			{Type: sdk.MethodCard, Flows: []string{"hosted", "sdk"},
				Networks: []string{"visa", "mastercard", "amex", "discover", "diners", "jcb"},
				Verified: sdk.MaturityExperimental},
			{Type: sdk.MethodWallet, Flows: []string{"sdk"}, Wallets: []string{"apple_pay", "google_pay"},
				Verified: sdk.MaturityExperimental},
			{Type: sdk.MethodInternationalAPM, Flows: append([]string(nil), apmOrder...), Verified: sdk.MaturityExperimental},
		},
		Currencies: append([]string(nil), currencies...),
		Payment: sdk.PaymentCaps{
			ManualCapture: true, PartialCapture: true, MultipleCapture: false, Void: true,
			CancelPending: false, ThreeDS: true, SaveMethod: false,
			ProviderReferenceMaxLen: referenceMaxLen,
		},
		Refund: sdk.RefundCaps{Supported: true, Partial: true, Multiple: true, Instant: false,
			StatusInquiry: false, OnDisputed: false, WindowDays: 0},
		Webhooks: sdk.WebhookCaps{
			Supported: true, SignatureScheme: "adyen-hmac-sha256-item-fields-base64",
			HasEventID: false, HasTimestamp: false, RequiresAckBody: ackBody, Events: subscribedEvents(),
		},
		Idempotency: sdk.IdempotencyCaps{
			CreatePayment: sdk.IdempotencyStrong, CreateRefund: sdk.IdempotencyStrong,
			Capture: sdk.IdempotencyStrong, Void: sdk.IdempotencyStrong, Mandate: sdk.IdempotencyStrong,
			KeyHeader: "idempotency-key", KeyMaxLen: idempotencyKeyMaxLen, KeyValidity: 7 * 24 * time.Hour,
		},
		// No general payment lookup in the Checkout API: unknown outcomes resolve through
		// idempotent replay (safe: strong) and webhooks.
		Status:   sdk.StatusCaps{ByProviderReference: false, ByProviderID: false, RefundStatus: false},
		Disputes: &sdk.DisputeCaps{Webhooks: true, API: false, Evidence: false},
		Mandates: mandateCaps(conn),
		Sandbox:  true,
	}, nil
}

// ValidateCredentials calls POST /paymentMethods for the merchant account (read-only).
func (a *Adapter) ValidateCredentials(ctx context.Context, conn sdk.Connection) error {
	ma, err := merchantAccount(conn)
	if err != nil {
		return err
	}
	_, _, err = a.call(ctx, conn, "/paymentMethods", map[string]any{"merchantAccount": ma}, "")
	return err
}

// Probe implements sdk.HealthProber.
func (a *Adapter) Probe(ctx context.Context, conn sdk.Connection) error {
	return a.ValidateCredentials(ctx, conn)
}
