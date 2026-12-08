// Package payu implements the PayMesh adapter for PayU India (spec 11.7).
//
// Model: hosted checkout via browser form POST. CreatePayment returns a `redirect` next action
// (method POST) whose form fields carry the request hash
// sha512(key|txnid|amount|productinfo|firstname|email|udf1..udf5||||||SALT). Status inquiry uses
// the postservice `verify_payment` command by txnid; refunds use `cancel_refund_transaction`;
// callbacks/webhooks are authenticated with the reverse hash. PayU's txnid (≤ 25) and refund
// token (≤ 23) are shorter than PayMesh references, so references are compacted reversibly
// (refs.go). Every provider fact is listed in README.md with its verification status.
// Maturity: experimental.
package payu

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
const Code = "payu"

// Credential names (see manifest.yaml).
const (
	credKey  = "merchant_key"
	credSalt = "merchant_salt"
)

// Endpoints per environment [Verified 2026-12-08: docs/prebuilt-checkout-page-integration,
// reference/verify_payment_api, and PayU's own web-sdk-go].
const (
	paymentURLTest     = "https://test.payu.in/_payment"
	paymentURLLive     = "https://secure.payu.in/_payment"
	postserviceURLTest = "https://test.payu.in/merchant/postservice.php?form=2"
	postserviceURLLive = "https://info.payu.in/merchant/postservice.php?form=2"
)

// maxBody bounds provider responses read into memory.
const maxBody = 4 << 20

// Option configures the adapter.
type Option func(*Adapter)

// WithLogger sets a debug logger. Bodies are always logged through sdk.LogRedacted.
func WithLogger(l *slog.Logger) Option { return func(a *Adapter) { a.logger = l } }

// Adapter is the PayU India provider adapter. It holds no credentials.
type Adapter struct {
	logger *slog.Logger
}

// New returns a PayU adapter.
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
	_ sdk.HealthProber       = (*Adapter)(nil)
	_ sdk.SettlementReporter = (*Adapter)(nil)
)

// Code implements sdk.Provider.
func (a *Adapter) Code() string { return Code }

// Info implements sdk.Provider.
func (a *Adapter) Info() sdk.AdapterInfo { return manifest.Info() }

// Manifest implements sdk.ManifestProvider.
func (a *Adapter) Manifest() sdk.Manifest { return manifest }

func paymentURL(env sdk.Environment) string {
	if env == sdk.EnvLive {
		return paymentURLLive
	}
	return paymentURLTest
}

func postserviceURL(env sdk.Environment) string {
	if env == sdk.EnvLive {
		return postserviceURLLive
	}
	return postserviceURLTest
}

// Capabilities implements sdk.Provider. Every method is declared experimental: nothing here
// has been verified against a PayU test account (REQ-ADP-001).
func (a *Adapter) Capabilities(_ context.Context, conn sdk.Connection) (sdk.Capabilities, error) {
	upiFlows := []string{"intent", "qr"}
	if conn.Setting("upi_collect", "false") == "true" {
		upiFlows = append(upiFlows, "collect")
	}
	exp := sdk.MaturityExperimental
	return sdk.Capabilities{
		Methods: []sdk.MethodCapability{
			{Type: sdk.MethodUPI, Flows: upiFlows, Verified: exp},
			{Type: sdk.MethodCard, Flows: []string{"hosted"}, Verified: exp},
			{Type: sdk.MethodNetbanking, Flows: []string{"redirect"}, Verified: exp},
			{Type: sdk.MethodWallet, Flows: []string{"redirect"}, Verified: exp},
			{Type: sdk.MethodEMI, Flows: []string{"card", "cardless"}, Verified: exp},
		},
		Currencies: []string{"INR"},
		Countries:  []string{"IN"},
		Payment: sdk.PaymentCaps{
			ThreeDS: false, // 3DS/AFA runs on the PayU hosted page on its own; no per-request field to honour RequestThreeDS (contract 2.1)
			// SaveMethod stays off: see "Saved cards" in README.md.
			// txnid ≤ 25 [Verified 2026-12-08]; longer PayMesh references (att_/rfd_ + ULID) are
			// compacted reversibly to 23 characters (refs.go).
			ProviderReferenceMaxLen:  30,
			ProviderReferenceCharset: `^([A-Za-z0-9_-]{1,25}|(att|rfd)_[0-9A-HJKMNP-TV-Z]{26})$`,
		},
		Refund: sdk.RefundCaps{
			Supported: true, Partial: true, Multiple: true, Instant: false, StatusInquiry: true,
			WindowDays: 0, // depends on the bank (refund error codes 130, 241)
		},
		Webhooks: sdk.WebhookCaps{
			Supported:       true,
			SignatureScheme: "sha512-reverse-hash-chain",
			HasEventID:      false,
			HasTimestamp:    false,
			Events:          subscribedEvents,
		},
		Idempotency: sdk.IdempotencyCaps{
			CreatePayment: sdk.IdempotencyWeak, // txnid must be unique per transaction
			CreateRefund:  sdk.IdempotencyWeak, // token uniqueness ("token already used")
		},
		Status: sdk.StatusCaps{
			ByProviderReference: true, // verify_payment by txnid
			ByProviderID:        false,
			VisibilityDelay:     60 * time.Second, // not documented; conservative
			ConsistentRead:      false,
			RefundStatus:        true,
		},
		Settlement: &sdk.SettlementCaps{Settlements: true},
		Sandbox:    true,
	}, nil
}

// credentialCheckTxnID is a txnid that never exists; verify_payment on it is harmless.
const credentialCheckTxnID = "paymesh-credential-check" //nolint:gosec // G101: a fixed lookup reference, not a credential

// ValidateCredentials runs verify_payment on a non-existent txnid: valid credentials yield
// "Not Found", invalid ones a status-0 hash/key error.
func (a *Adapter) ValidateCredentials(ctx context.Context, conn sdk.Connection) error {
	_, _, err := a.verify(ctx, conn, "validate_credentials", credentialCheckTxnID)
	return err
}

// Probe implements sdk.HealthProber with the same cheap read.
func (a *Adapter) Probe(ctx context.Context, conn sdk.Connection) error {
	return a.ValidateCredentials(ctx, conn)
}
