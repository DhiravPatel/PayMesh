// Package stripe implements the PayMesh adapter for Stripe's PaymentIntents API
// (spec 11.6). Maturity: experimental — no fixtures recorded against a Stripe test account.
//
// Model:
//   - card sdk / wallets / international APMs: create an unconfirmed PaymentIntent and hand
//     the client_secret to Stripe.js (next_action sdk_handoff);
//   - card token: create and confirm a PaymentIntent server-side with a PaymentMethod ID;
//   - card hosted: create a Checkout Session and redirect the customer to its URL;
//   - saved cards: see saved.go.
//
// Every POST carries an Idempotency-Key derived from the PayMesh operation ID, so the core
// resolves lost responses by idempotent replay (Status.ByProviderReference is false: the
// Search API is eventually consistent).
package stripe

import (
	"context"
	_ "embed"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Code is the stable adapter code.
const Code = "stripe"

const (
	baseURL           = "https://api.stripe.com"
	defaultAPIVersion = "2026-07-29.dahlia"
	// idempotencyKeyMaxLen is Stripe's key limit (https://docs.stripe.com/api/idempotent_requests).
	idempotencyKeyMaxLen = 255
	// metaValueMaxLen is the longest metadata value (https://docs.stripe.com/metadata).
	metaValueMaxLen = 500
	referenceMaxLen = metaValueMaxLen
	maxBody         = 4 << 20

	credSecretKey      = "secret_key"
	credPublishableKey = "publishable_key"
	credWebhookSecret  = "webhook_secret"
	metaRef            = "paymesh_ref"
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sdk.MustParseManifest(manifestYAML)

// Adapter is the Stripe provider adapter. It is stateless and safe for concurrent use.
type Adapter struct {
	logger *slog.Logger
}

// Option configures the adapter.
type Option func(*Adapter)

// WithLogger sets a debug logger. Bodies are always passed through sdk.LogRedacted.
func WithLogger(l *slog.Logger) Option { return func(a *Adapter) { a.logger = l } }

// New returns a Stripe adapter.
func New(opts ...Option) *Adapter {
	a := &Adapter{}
	for _, o := range opts {
		o(a)
	}
	return a
}

var (
	_ sdk.Provider           = (*Adapter)(nil)
	_ sdk.ManifestProvider   = (*Adapter)(nil)
	_ sdk.Capturer           = (*Adapter)(nil)
	_ sdk.Voider             = (*Adapter)(nil)
	_ sdk.TransactionLister  = (*Adapter)(nil)
	_ sdk.SettlementReporter = (*Adapter)(nil)
	_ sdk.HealthProber       = (*Adapter)(nil)
	_ sdk.MethodRemover      = (*Adapter)(nil)
	_ sdk.MandateProvider    = (*Adapter)(nil)
)

// Code implements sdk.Provider.
func (a *Adapter) Code() string { return Code }

// Info implements sdk.Provider.
func (a *Adapter) Info() sdk.AdapterInfo { return manifest.Info() }

// Manifest implements sdk.ManifestProvider.
func (a *Adapter) Manifest() sdk.Manifest { return manifest }

// Capabilities implements sdk.Provider. Every method is experimental (REQ-ADP-001): nothing
// here has been verified against a Stripe test account.
func (a *Adapter) Capabilities(_ context.Context, _ sdk.Connection) (sdk.Capabilities, error) {
	apmFlows := make([]string, 0, len(apmTable))
	apmFlows = append(apmFlows, apmOrder...)
	return sdk.Capabilities{
		Methods: []sdk.MethodCapability{
			{Type: sdk.MethodCard, Flows: []string{"hosted", "sdk", "token"},
				Networks: []string{"visa", "mastercard", "amex", "discover", "diners", "jcb"},
				Verified: sdk.MaturityExperimental},
			// Apple Pay / Google Pay are card wallets in Stripe, confirmed by Stripe.js.
			{Type: sdk.MethodWallet, Flows: []string{"sdk"}, Wallets: []string{"apple_pay", "google_pay"},
				Verified: sdk.MaturityExperimental},
			{Type: sdk.MethodInternationalAPM, Flows: apmFlows, Verified: sdk.MaturityExperimental},
		},
		Currencies: append([]string(nil), currencies...),
		Mandates:   mandateCaps(),
		Payment: sdk.PaymentCaps{
			ManualCapture: true, PartialCapture: true, MultipleCapture: false, Void: true,
			CancelPending: true, ThreeDS: true, SaveMethod: true,
			ProviderReferenceMaxLen: referenceMaxLen,
		},
		Refund: sdk.RefundCaps{Supported: true, Partial: true, Multiple: true, Instant: false,
			StatusInquiry: true, OnDisputed: false, WindowDays: 0},
		Webhooks: sdk.WebhookCaps{
			Supported: true, SignatureScheme: "hmac-sha256-ts-dot-body-hex", HasEventID: true,
			HasTimestamp: true, ReplayWindow: webhookTolerance, Events: subscribedEvents(),
		},
		Idempotency: sdk.IdempotencyCaps{
			CreatePayment: sdk.IdempotencyStrong, CreateRefund: sdk.IdempotencyStrong,
			Capture: sdk.IdempotencyStrong, Void: sdk.IdempotencyStrong, Mandate: sdk.IdempotencyStrong,
			KeyHeader: "Idempotency-Key", KeyMaxLen: idempotencyKeyMaxLen, KeyValidity: 24 * time.Hour,
		},
		Status: sdk.StatusCaps{
			// The Search API (metadata['paymesh_ref']) is eventually consistent, so lost create
			// responses are resolved by idempotent replay instead.
			ByProviderReference: false, ByProviderID: true, ConsistentRead: true, RefundStatus: true,
		},
		Settlement: &sdk.SettlementCaps{Settlements: true, Transactions: true},
		Disputes: &sdk.DisputeCaps{Webhooks: true, API: true, Evidence: true, Accept: true, List: true, Rules: &sdk.EvidenceRules{
			FileTypes: evidenceFileTypes, OneFilePerType: true, MaxText: 20000, MaxBytes: 4_500_000}},
		Sandbox: true,
	}, nil
}

// ValidateCredentials lists one PaymentIntent: harmless, and needs the same read permission
// the adapter needs for status inquiry.
func (a *Adapter) ValidateCredentials(ctx context.Context, conn sdk.Connection) error {
	q := url.Values{"limit": {"1"}}
	_, _, err := a.call(ctx, conn, http.MethodGet, "/v1/payment_intents", q, "")
	return err
}

// Probe implements sdk.HealthProber.
func (a *Adapter) Probe(ctx context.Context, conn sdk.Connection) error {
	return a.ValidateCredentials(ctx, conn)
}
