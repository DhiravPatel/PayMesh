// Package cashfree implements the PayMesh adapter for Cashfree Payments PG (spec 11.5).
//
// Model: Orders API. CreatePayment creates an order with order_id = ProviderReference and
// returns the payment_session_id as an sdk_handoff (or a redirect when a hosted checkout URL
// template is configured). Status inquiry fetches the order and its payments by our own
// order_id. CancelPending terminates the order. Every provider fact this package relies on is
// listed in README.md with its verification status. Maturity: experimental.
package cashfree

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
const Code = "cashfree"

// Credential names (see manifest.yaml).
const (
	credClientID     = "client_id"
	credClientSecret = "client_secret"
)

const (
	baseURLTest = "https://sandbox.cashfree.com/pg"
	baseURLLive = "https://api.cashfree.com/pg"

	defaultAPIVersion = "2023-08-01"
)

// maxBody bounds provider responses read into memory.
const maxBody = 4 << 20

// Option configures the adapter.
type Option func(*Adapter)

// WithLogger sets a debug logger. Bodies are always logged through sdk.LogRedacted.
func WithLogger(l *slog.Logger) Option { return func(a *Adapter) { a.logger = l } }

// Adapter is the Cashfree provider adapter. It holds no credentials.
type Adapter struct {
	logger *slog.Logger
}

// New returns a Cashfree adapter.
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
	_ sdk.Canceller          = (*Adapter)(nil)
	_ sdk.HealthProber       = (*Adapter)(nil)
	_ sdk.SettlementReporter = (*Adapter)(nil)
	_ sdk.TransactionLister  = (*Adapter)(nil)
	_ sdk.MandateProvider    = (*Adapter)(nil)
)

// Code implements sdk.Provider.
func (a *Adapter) Code() string { return Code }

// Info implements sdk.Provider.
func (a *Adapter) Info() sdk.AdapterInfo { return manifest.Info() }

// Manifest implements sdk.ManifestProvider.
func (a *Adapter) Manifest() sdk.Manifest { return manifest }

func baseURL(conn sdk.Connection) string {
	if conn.Environment == sdk.EnvLive {
		return baseURLLive
	}
	return baseURLTest
}

// Capabilities implements sdk.Provider. Every method is declared experimental: nothing here
// has been verified against a Cashfree test account (REQ-ADP-001).
func (a *Adapter) Capabilities(_ context.Context, conn sdk.Connection) (sdk.Capabilities, error) {
	upiFlows := []string{"intent", "qr"}
	if conn.Setting("upi_collect", "false") == "true" {
		upiFlows = append(upiFlows, "collect")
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
			CancelPending:            true,  // PATCH order_status=TERMINATED
			ThreeDS:                  false, // 3DS/AFA runs inside Cashfree checkout on its own; no per-request field to honour RequestThreeDS (contract 2.1)
			ProviderReferenceMaxLen:  45,    // order_id 3–45 chars [Verified 2026-12-08]
			ProviderReferenceCharset: `^[A-Za-z0-9_-]{3,45}$`,
		},
		Refund: sdk.RefundCaps{
			Supported: true, Partial: true, Multiple: true, Instant: true, StatusInquiry: true,
			WindowDays: 180, // "only within six months" [Verified 2026-12-08]
		},
		Webhooks: sdk.WebhookCaps{
			Supported:       true,
			SignatureScheme: "hmac-sha256-ts-body-base64",
			HasEventID:      false,
			HasTimestamp:    true,
			ReplayWindow:    replayWindow,
			Events:          subscribedEvents,
		},
		Idempotency: sdk.IdempotencyCaps{
			// "Retry with the same key to avoid duplicate actions" [Verified 2026-12-08: errors and
			// best-practices pages]; order_id and refund_id are unique on top of that (409).
			CreatePayment: sdk.IdempotencyStrong,
			CreateRefund:  sdk.IdempotencyStrong,
			Void:          sdk.IdempotencyWeak,   // no key: an old answer would hide the order's real status
			Mandate:       sdk.IdempotencyStrong, // subscription_id and payment_id are unique too
			KeyHeader:     "x-idempotency-key",
		},
		Status: sdk.StatusCaps{
			ByProviderReference: true, // order_id is our reference
			ByProviderID:        false,
			VisibilityDelay:     60 * time.Second, // [Unverified] conservative
			ConsistentRead:      false,
			RefundStatus:        true,
		},
		Disputes: &sdk.DisputeCaps{Webhooks: true, API: true, Evidence: true, Accept: true, Rules: &sdk.EvidenceRules{
			FileTypes: evidenceFileTypes, FileRequired: true, MaxText: 1000}},
		Mandates:   mandateCaps(),
		Settlement: &sdk.SettlementCaps{Settlements: true, Transactions: true},
		Transfers:  transferCaps(),
		Sandbox:    true,
	}, nil
}

// ValidateCredentials fetches an order ID that cannot exist: 404 proves the credentials were
// accepted, 401 maps to ErrAuthentication.
func (a *Adapter) ValidateCredentials(ctx context.Context, conn sdk.Connection) error {
	err := a.call(ctx, conn, "validate_credentials", "GET", "/orders/pm_credential_probe", nil, nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

// Probe implements sdk.HealthProber with the same cheap read.
func (a *Adapter) Probe(ctx context.Context, conn sdk.Connection) error {
	return a.ValidateCredentials(ctx, conn)
}
