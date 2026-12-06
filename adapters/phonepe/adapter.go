// Package phonepe implements the PayMesh adapter for the PhonePe Payment Gateway using the
// legacy "PG v1" checksum scheme (spec 11.9):
//
//	X-VERIFY = hex(SHA-256(base64(payload) + apiPath + saltKey)) + "###" + saltIndex
//
// CreatePayment calls /pg/v1/pay with merchantTransactionId = ProviderReference and returns a
// hosted-page redirect (PAY_PAGE) or a UPI intent/QR/collect next action. Status inquiry and
// refund status use /pg/v1/status/{merchantId}/{merchantTransactionId}. Callbacks are verified
// with X-VERIFY over the base64 response. PhonePe's newer API generations use OAuth client
// credentials instead; see README.md. Maturity: experimental.
package phonepe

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
const Code = "phonepe"

// Credential names (see manifest.yaml).
const (
	credMerchantID = "merchant_id"
	credSaltKey    = "salt_key"
	credSaltIndex  = "salt_index"
)

// Base URLs [Verified 2026-12 via search result snippets of developer.phonepe.com]. The
// X-VERIFY path is the API path without these prefixes (e.g. "/pg/v1/pay").
const (
	baseURLTest = "https://api-preprod.phonepe.com/apis/pg-sandbox"
	baseURLLive = "https://api.phonepe.com/apis/hermes"
)

// maxBody bounds provider responses read into memory.
const maxBody = 1 << 20

// Option configures the adapter.
type Option func(*Adapter)

// WithLogger sets a debug logger. Bodies are always logged through sdk.LogRedacted.
func WithLogger(l *slog.Logger) Option { return func(a *Adapter) { a.logger = l } }

// Adapter is the PhonePe provider adapter. It holds no credentials.
type Adapter struct {
	logger *slog.Logger
}

// New returns a PhonePe adapter.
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
	_ sdk.HealthProber     = (*Adapter)(nil)
)

// Code implements sdk.Provider.
func (a *Adapter) Code() string { return Code }

// Info implements sdk.Provider.
func (a *Adapter) Info() sdk.AdapterInfo { return manifest.Info() }

// Manifest implements sdk.ManifestProvider.
func (a *Adapter) Manifest() sdk.Manifest { return manifest }

func baseURL(env sdk.Environment) string {
	if env == sdk.EnvLive {
		return baseURLLive
	}
	return baseURLTest
}

// Capabilities implements sdk.Provider. Everything is experimental: nothing has been verified
// against a PhonePe UAT account (REQ-ADP-001).
func (a *Adapter) Capabilities(_ context.Context, conn sdk.Connection) (sdk.Capabilities, error) {
	upiFlows := []string{"intent", "qr"}
	if conn.Setting("upi_collect", "false") == "true" {
		upiFlows = append(upiFlows, "collect")
	}
	exp := sdk.MaturityExperimental
	return sdk.Capabilities{
		Methods: []sdk.MethodCapability{
			{Type: sdk.MethodUPI, Flows: upiFlows, Verified: exp},
			// Cards, net banking and wallets only through the PhonePe-hosted page (PAY_PAGE).
			{Type: sdk.MethodCard, Flows: []string{"hosted"}, Verified: exp},
			{Type: sdk.MethodNetbanking, Flows: []string{"redirect"}, Verified: exp},
			{Type: sdk.MethodWallet, Flows: []string{"redirect"}, Verified: exp},
		},
		Currencies: []string{"INR"},
		Countries:  []string{"IN"},
		Payment: sdk.PaymentCaps{
			ThreeDS:                  false, // 3DS/AFA runs on the hosted page on its own; no per-request field to honour RequestThreeDS (contract 2.1)
			ProviderReferenceMaxLen:  maxReference,
			ProviderReferenceCharset: referenceCharset,
		},
		Refund: sdk.RefundCaps{
			Supported: true, Partial: true, Multiple: true, Instant: false, StatusInquiry: true,
			WindowDays: 0, // unknown
		},
		Webhooks: sdk.WebhookCaps{
			Supported:       true,
			SignatureScheme: "sha256-salted-base64-response",
			HasEventID:      false,
			HasTimestamp:    false,
			Events:          []string{"payment_callback", "refund_callback"},
		},
		Idempotency: sdk.IdempotencyCaps{
			CreatePayment: sdk.IdempotencyWeak, // merchantTransactionId uniqueness [Unverified]
			CreateRefund:  sdk.IdempotencyWeak, // refund merchantTransactionId uniqueness [Unverified]
		},
		Status: sdk.StatusCaps{
			ByProviderReference: true, // status is keyed by merchantTransactionId = our reference
			ByProviderID:        false,
			VisibilityDelay:     60 * time.Second, // [Unverified] conservative
			ConsistentRead:      false,
			RefundStatus:        true,
		},
		Sandbox: true,
	}, nil
}

// credCheckReference is a reference that never belongs to a real transaction: a status call
// for it exercises authentication without side effects.
const credCheckReference = "pm-credcheck" //nolint:gosec // G101: a fixed lookup reference, not a credential

// ValidateCredentials performs a status call for a non-existent reference. TRANSACTION_NOT_FOUND
// (or any state) means the checksum and merchant ID were accepted.
func (a *Adapter) ValidateCredentials(ctx context.Context, conn sdk.Connection) error {
	_, _, err := a.status(ctx, conn, "validate_credentials", credCheckReference)
	return err
}

// Probe implements sdk.HealthProber with the same cheap read.
func (a *Adapter) Probe(ctx context.Context, conn sdk.Connection) error {
	return a.ValidateCredentials(ctx, conn)
}
