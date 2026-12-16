// Package razorpay implements the PayMesh adapter for Razorpay (spec 11.4).
//
// Model: Orders API. CreatePayment creates an order with receipt = ProviderReference and hands
// off to Razorpay Checkout (sdk_handoff), or — when the connection enables S2S UPI — creates a
// UPI intent/collect payment server-to-server. Status inquiry fetches the order and its
// payments; when the order ID is unknown (lost create response) the order is looked up by
// receipt. Every provider fact this package relies on is listed in README.md with its
// verification status. Maturity: experimental.
package razorpay

import (
	"context"
	_ "embed"
	"log/slog"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sdk.MustParseManifest(manifestYAML)

// Code is the stable adapter code.
const Code = "razorpay"

// Credential names (see manifest.yaml).
const (
	credKeyID         = "key_id"
	credKeySecret     = "key_secret"
	credWebhookSecret = "webhook_secret"
)

const baseURL = "https://api.razorpay.com"

// maxBody bounds provider responses read into memory.
const maxBody = 4 << 20

// Option configures the adapter.
type Option func(*Adapter)

// WithLogger sets a debug logger. Bodies are always logged through sdk.LogRedacted.
func WithLogger(l *slog.Logger) Option { return func(a *Adapter) { a.logger = l } }

// Adapter is the Razorpay provider adapter. It holds no credentials.
type Adapter struct {
	logger  *slog.Logger
	baseURL string
}

// New returns a Razorpay adapter.
func New(opts ...Option) *Adapter {
	a := &Adapter{baseURL: baseURL}
	for _, o := range opts {
		o(a)
	}
	return a
}

var (
	_ sdk.Provider           = (*Adapter)(nil)
	_ sdk.ManifestProvider   = (*Adapter)(nil)
	_ sdk.Capturer           = (*Adapter)(nil)
	_ sdk.TransactionLister  = (*Adapter)(nil)
	_ sdk.SettlementReporter = (*Adapter)(nil)
	_ sdk.HealthProber       = (*Adapter)(nil)
	_ sdk.MandateProvider    = (*Adapter)(nil)
)

// Code implements sdk.Provider.
func (a *Adapter) Code() string { return Code }

// Info implements sdk.Provider.
func (a *Adapter) Info() sdk.AdapterInfo { return manifest.Info() }

// Manifest implements sdk.ManifestProvider.
func (a *Adapter) Manifest() sdk.Manifest { return manifest }

// Capabilities implements sdk.Provider. Every method is declared experimental: nothing here
// has been verified against a Razorpay test account (REQ-ADP-001).
func (a *Adapter) Capabilities(_ context.Context, conn sdk.Connection) (sdk.Capabilities, error) {
	upiFlows := []string{"intent", "qr"}
	if conn.Setting("upi_s2s", "false") == "true" && conn.Setting("upi_collect", "false") == "true" {
		upiFlows = append(upiFlows, "collect")
	}
	// unique_receipt makes the order create idempotent. With S2S UPI a second call creates the
	// payment, and that one has no idempotency key.
	create := sdk.IdempotencyStrong
	if conn.Setting("upi_s2s", "false") == "true" {
		create = sdk.IdempotencyWeak
	}
	exp := sdk.MaturityExperimental
	return sdk.Capabilities{
		Methods: []sdk.MethodCapability{
			{Type: sdk.MethodUPI, Flows: upiFlows, Verified: exp},
			{Type: sdk.MethodCard, Flows: []string{"hosted", "sdk"},
				Networks: []string{"visa", "mastercard", "rupay", "amex", "diners"}, Verified: exp},
			{Type: sdk.MethodNetbanking, Flows: []string{"redirect"}, Verified: exp},
			{Type: sdk.MethodWallet, Flows: []string{"redirect"}, Verified: exp},
			{Type: sdk.MethodEMI, Flows: []string{"card", "cardless"}, Verified: exp},
			{Type: sdk.MethodPaylater, Verified: exp},
		},
		Currencies: []string{"INR"},
		Countries:  []string{"IN"},
		Payment: sdk.PaymentCaps{
			ManualCapture: true,
			// "Capture amount must be equal to the amount authorized" [Verified 2026-12].
			PartialCapture:           false,
			ThreeDS:                  false, // 3DS/AFA runs inside Checkout on its own; no per-request field to honour RequestThreeDS (contract 2.1)
			ProviderReferenceMaxLen:  40,    // receipt ≤ 40 chars [Verified 2026-12]
			ProviderReferenceCharset: `^[\x20-\x7E]{1,40}$`,
		},
		Refund: sdk.RefundCaps{
			Supported: true, Partial: true, Multiple: true, Instant: true, StatusInquiry: true,
			OnDisputed: false, // "refund ... blocked due to ongoing dispute investigation" [Verified 2026-12]
			ByPayment:  true,  // POST /v1/payments/{id}/refund
			WindowDays: 180,   // normal refunds fail for payments older than 6 months [Verified 2026-12]
		},
		Webhooks: sdk.WebhookCaps{
			Supported:       true,
			SignatureScheme: "hmac-sha256-raw-body-hex",
			HasEventID:      true,
			HasTimestamp:    false,
			Events:          subscribedEvents,
		},
		Idempotency: sdk.IdempotencyCaps{
			CreatePayment: create,
			CreateRefund:  sdk.IdempotencyWeak, // receipt + X-Refund-Idempotency (see README)
			Capture:       sdk.IdempotencyWeak, // a second capture is rejected ("already captured")
			Mandate:       sdk.IdempotencyNone, // a lost set-up or debit is resolved by inquiry
		},
		Status: sdk.StatusCaps{
			ByProviderReference: true, // GET /v1/orders?receipt= [Verified 2026-12]
			ByProviderID:        true,
			VisibilityDelay:     60 * time.Second, // [Unverified] conservative
			ConsistentRead:      false,
			RefundStatus:        true,
		},
		Mandates:        mandateCaps(conn),
		QRCodes:         qrCaps(),
		VirtualAccounts: vaCaps(),
		Transfers:       transferCaps(),
		Settlement:      &sdk.SettlementCaps{Settlements: true, Transactions: true},
		Disputes: &sdk.DisputeCaps{Webhooks: true, API: true, Evidence: true, Accept: true, List: true, Rules: &sdk.EvidenceRules{
			FileTypes: evidenceFileTypes, FileRequired: true, MaxText: 1000}},
		Sandbox: true,
	}, nil
}

// ValidateCredentials lists one order: harmless and authenticated.
func (a *Adapter) ValidateCredentials(ctx context.Context, conn sdk.Connection) error {
	return a.call(ctx, conn, "validate_credentials", "GET", "/v1/orders", map[string]string{"count": "1"}, nil, nil, nil)
}

// Probe implements sdk.HealthProber with the same cheap read.
func (a *Adapter) Probe(ctx context.Context, conn sdk.Connection) error {
	return a.ValidateCredentials(ctx, conn)
}
