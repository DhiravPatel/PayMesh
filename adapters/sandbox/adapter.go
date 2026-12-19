// Package sandbox implements PayMesh's in-process simulated provider (spec 12.2).
//
// The sandbox needs no network access and no provider credentials (REQ-SBX-001) and refuses
// live connections (REQ-SBX-002). Provider-side state lives in the sandbox_* tables, so
// simulated payments survive restarts and work across several PayMesh processes. Outcomes
// are chosen by magic values (amount and VPA, 12.2.2) or a named scenario sent in the
// PayMesh-Sandbox-Scenario header, and are deterministic for a given input (REQ-SBX-004):
// even the "random" rates of a simulated provider profile (12.2.3) are derived from a hash of
// the provider reference.
//
// Time-based behaviour (delayed results, late success, authorization expiry) runs on a
// per-tenant sandbox clock that `paymesh sandbox clock advance` moves forward. Tick, called
// by the worker every few seconds, applies due transitions and delivers simulated webhooks
// through the same inbound pipeline real provider webhooks use.
package sandbox

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sdk.MustParseManifest(manifestYAML)

// Code is the adapter code.
const Code = "sandbox"

// Header names of simulated webhooks ("same format as outbound PayMesh webhooks", 07 §7.1.3).
const (
	HeaderSignature = "PayMesh-Sandbox-Signature"
	HeaderTimestamp = "PayMesh-Timestamp"
)

const credWebhookSecret = "webhook_secret"

// DeliverFunc hands a simulated webhook to the core's inbound webhook pipeline for the
// connection (verification, dedupe and processing happen there, exactly as for HTTP).
type DeliverFunc func(ctx context.Context, connectionID string, in sdk.WebhookInput) error

// ConnFunc resolves a connection id to the adapter's view of it (credentials, settings).
type ConnFunc func(ctx context.Context, connectionID string) (sdk.Connection, error)

// Config wires the sandbox to its store and to the core.
type Config struct {
	// Pool is the PayMesh database (tables sandbox_objects, sandbox_webhooks, sandbox_clocks).
	Pool *pgxpool.Pool
	// BaseURL is PayMesh's public base URL; simulator pages live under /sandbox/.
	BaseURL string
	// Deliver and Conn are set by the core; without them Tick cannot send webhooks.
	Deliver DeliverFunc
	Conn    ConnFunc
	// Now is the real-time clock (tests); the tenant's sandbox offset is added to it.
	Now func() time.Time
}

// Adapter is the sandbox provider.
type Adapter struct {
	cfg Config
}

// New returns a sandbox adapter.
func New(cfg Config) *Adapter {
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Adapter{cfg: cfg}
}

// SetHooks sets the core callbacks after construction (the registry that resolves
// connections is built from the adapter list, so it cannot exist before the adapter).
func (a *Adapter) SetHooks(deliver DeliverFunc, conn ConnFunc) {
	a.cfg.Deliver, a.cfg.Conn = deliver, conn
}

var (
	_ sdk.Provider           = (*Adapter)(nil)
	_ sdk.ManifestProvider   = (*Adapter)(nil)
	_ sdk.Capturer           = (*Adapter)(nil)
	_ sdk.Voider             = (*Adapter)(nil)
	_ sdk.Canceller          = (*Adapter)(nil)
	_ sdk.MandateProvider    = (*Adapter)(nil)
	_ sdk.TransactionLister  = (*Adapter)(nil)
	_ sdk.SettlementReporter = (*Adapter)(nil)
	_ sdk.DisputeProvider    = (*Adapter)(nil)
	_ sdk.DisputeAccepter    = (*Adapter)(nil)
	_ sdk.HealthProber       = (*Adapter)(nil)
	_ sdk.QRCoder            = (*Adapter)(nil)
	_ sdk.VirtualAccounter   = (*Adapter)(nil)
	_ sdk.Transferrer        = (*Adapter)(nil)
)

// Code implements sdk.Provider.
func (a *Adapter) Code() string { return Code }

// Info implements sdk.Provider.
func (a *Adapter) Info() sdk.AdapterInfo { return manifest.Info() }

// Manifest implements sdk.ManifestProvider.
func (a *Adapter) Manifest() sdk.Manifest { return manifest }

// errLive is returned for any call on a live connection (REQ-SBX-002).
var errLive = &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, NotProcessed: true,
	Err: errors.New("the sandbox adapter cannot be used on live connections")}

func checkEnv(conn sdk.Connection) error {
	if conn.Environment == "live" {
		return errLive
	}
	return nil
}

// Profile is a simulated provider profile (12.2.3).
type Profile struct {
	// Emulate names a provider family (Families) whose status vocabulary and webhook shape the
	// sandbox uses; empty for the sandbox's own (emulate.go).
	Emulate              string        `json:"emulate,omitempty"`
	Idempotency          string        `json:"idempotency,omitempty"`
	StatusByReference    *bool         `json:"status_by_reference,omitempty"`
	VisibilityDelay      time.Duration `json:"-"`
	WebhookDelayMin      time.Duration `json:"-"`
	WebhookDelayMax      time.Duration `json:"-"`
	WebhookDuplicateRate float64       `json:"webhook_duplicate_rate,omitempty"`
	WebhookReorderRate   float64       `json:"webhook_reorder_rate,omitempty"`
	ErrorRate5xx         float64       `json:"error_rate_5xx,omitempty"`
	LatencyP50           time.Duration `json:"-"`
	LatencyP99           time.Duration `json:"-"`
	// TransferIdempotent makes transfers and reversals idempotent by PayMesh's id, as Cashfree's are
	// (TransferCaps.Idempotent); TransferDelay takes transfers only that long after the capture.
	TransferIdempotent bool          `json:"transfer_idempotent,omitempty"`
	TransferDelay      time.Duration `json:"-"`
	// TransferNoMandates takes no transfers of mandate debits, as Cashfree (TransferCaps.MandateDebits).
	TransferNoMandates bool `json:"transfer_no_mandates,omitempty"`
	// visibilityLag: visibility_delay was set explicitly, so new payments really stay
	// invisible to status inquiry for that long (the default only declares the window).
	visibilityLag bool
}

// Defaults: a well-behaved provider with strong idempotency and quick webhooks.
func defaultProfile() Profile {
	t := true
	return Profile{Idempotency: "strong", StatusByReference: &t, VisibilityDelay: 90 * time.Second,
		WebhookDelayMin: time.Second, WebhookDelayMax: 3 * time.Second}
}

// ParseProfile reads the sandbox_profile connection setting (JSON).
func ParseProfile(raw string) (Profile, error) {
	p := defaultProfile()
	if strings.TrimSpace(raw) == "" {
		return p, nil
	}
	var doc struct {
		Profile
		VisibilityDelay string `json:"visibility_delay"`
		WebhookDelay    string `json:"webhook_delay"`
		LatencyP50      string `json:"latency_p50"`
		LatencyP99      string `json:"latency_p99"`
		TransferDelay   string `json:"transfer_delay"`
	}
	doc.Profile = p
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return p, fmt.Errorf("sandbox_profile: %w", err)
	}
	p = doc.Profile
	switch p.Idempotency {
	case "none", "weak", "strong":
	case "":
		p.Idempotency = "strong"
	default:
		return p, fmt.Errorf("sandbox_profile.idempotency must be none, weak or strong")
	}
	for _, r := range []float64{p.WebhookDuplicateRate, p.WebhookReorderRate, p.ErrorRate5xx} {
		if r < 0 || r > 1 {
			return p, fmt.Errorf("sandbox_profile rates must be between 0 and 1")
		}
	}
	dur := func(s string, dst *time.Duration, name string) error {
		if s == "" {
			return nil
		}
		d, err := time.ParseDuration(s)
		if err != nil || d < 0 {
			return fmt.Errorf("sandbox_profile.%s: invalid duration %q", name, s)
		}
		*dst = d
		return nil
	}
	if err := dur(doc.VisibilityDelay, &p.VisibilityDelay, "visibility_delay"); err != nil {
		return p, err
	}
	p.visibilityLag = doc.VisibilityDelay != ""
	if err := dur(doc.LatencyP50, &p.LatencyP50, "latency_p50"); err != nil {
		return p, err
	}
	if err := dur(doc.LatencyP99, &p.LatencyP99, "latency_p99"); err != nil {
		return p, err
	}
	if err := dur(doc.TransferDelay, &p.TransferDelay, "transfer_delay"); err != nil {
		return p, err
	}
	if doc.WebhookDelay != "" {
		lo, hi, isRange := strings.Cut(doc.WebhookDelay, "..")
		if err := dur(lo, &p.WebhookDelayMin, "webhook_delay"); err != nil {
			return p, err
		}
		p.WebhookDelayMax = p.WebhookDelayMin
		if isRange {
			if err := dur(hi, &p.WebhookDelayMax, "webhook_delay"); err != nil {
				return p, err
			}
		}
		if p.WebhookDelayMax < p.WebhookDelayMin {
			return p, fmt.Errorf("sandbox_profile.webhook_delay: range is reversed")
		}
	}
	// Checked last, so the rest of the profile is complete when only the family is unknown.
	if _, ok := familyByName(p.Emulate); p.Emulate != "" && !ok {
		name := p.Emulate
		p.Emulate = ""
		return p, fmt.Errorf("%w: sandbox_profile.emulate %q is not supported (supported: %s)", errUnknownFamily, name,
			strings.Join(Families(), ", "))
	}
	return p, nil
}

func profileOf(conn sdk.Connection) Profile {
	p, err := ParseProfile(conn.Setting("sandbox_profile", ""))
	switch {
	case errors.Is(err, errUnknownFamily):
		// Stored before families were validated: the rest of the profile still applies and the
		// sandbox keeps its own vocabulary, as it did then.
		conn.Log().Warn("sandbox_profile.emulate ignored", "error", err)
	case err != nil:
		conn.Log().Warn("invalid sandbox_profile; using defaults", "error", err)
		return defaultProfile()
	}
	return p
}

// family returns the emulated provider family, nil for the sandbox's own vocabulary.
func (p Profile) family() *family {
	f, _ := familyByName(p.Emulate)
	return f
}

func (p Profile) byReference() bool { return p.StatusByReference == nil || *p.StatusByReference }

// frac maps a key to a deterministic number in [0,1).
func frac(parts ...string) float64 {
	h := fnv.New64a()
	for _, s := range parts {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	return float64(h.Sum64()%1_000_000) / 1_000_000
}

func (p Profile) webhookDelay(key string) time.Duration {
	if p.WebhookDelayMax <= p.WebhookDelayMin {
		return p.WebhookDelayMin
	}
	span := p.WebhookDelayMax - p.WebhookDelayMin
	return p.WebhookDelayMin + time.Duration(frac(key, "delay")*float64(span))
}

func (p Profile) latency(key string) time.Duration {
	if p.LatencyP99 > 0 && frac(key, "p99") >= 0.99 {
		return p.LatencyP99
	}
	return p.LatencyP50
}

// Capabilities implements sdk.Provider. Every capability is exercised by the sandbox test
// suite; idempotency and status-by-reference follow the connection's profile so the core can
// be tested against weak provider semantics.
func (a *Adapter) Capabilities(_ context.Context, conn sdk.Connection) (sdk.Capabilities, error) {
	p := profileOf(conn)
	idem := sdk.IdempotencyStrength(p.Idempotency)
	v := sdk.MaturitySandboxVerified
	return sdk.Capabilities{
		Methods: []sdk.MethodCapability{
			{Type: sdk.MethodUPI, Flows: []string{"intent", "qr", "collect"}, Verified: v},
			{Type: sdk.MethodCard, Flows: []string{"hosted", "token"}, Networks: []string{"visa", "mastercard", "rupay", "amex"}, Verified: v},
			{Type: sdk.MethodNetbanking, Flows: []string{"redirect"}, Banks: []string{"HDFC", "ICIC", "SBIN", "UTIB", "KKBK"}, Verified: v},
			{Type: sdk.MethodWallet, Flows: []string{"redirect"}, Wallets: []string{"paytm", "phonepe", "amazonpay", "mobikwik"}, Verified: v},
		},
		Currencies: []string{"INR", "USD", "EUR", "GBP", "SGD", "AED"},
		Payment: sdk.PaymentCaps{ManualCapture: true, PartialCapture: true, Void: true, CancelPending: true, ThreeDS: true,
			SaveMethod: true, ProviderReferenceMaxLen: 40, ProviderReferenceCharset: `^[A-Za-z0-9_-]+$`},
		Refund: sdk.RefundCaps{Supported: true, Partial: true, Multiple: true, Instant: true, StatusInquiry: true, WindowDays: 180, ByPayment: true},
		Webhooks: sdk.WebhookCaps{Supported: true, SignatureScheme: "hmac-sha256-v1", HasEventID: true, HasTimestamp: true,
			ReplayWindow: 5 * time.Minute, Events: []string{"payment.*", "refund.*", "mandate.*", "dispute.*", "qr_code.*", "virtual_account.*", "transfer.*"}},
		Idempotency: sdk.IdempotencyCaps{CreatePayment: idem, CreateRefund: idem, Capture: idem, Void: idem, Mandate: idem,
			KeyHeader: "Idempotency-Key", KeyMaxLen: 64, KeyValidity: 24 * time.Hour},
		Status: sdk.StatusCaps{ByProviderReference: p.byReference(), ByProviderID: true, VisibilityDelay: p.VisibilityDelay,
			ConsistentRead: true, RefundStatus: true},
		Mandates: &sdk.MandateCaps{Methods: []sdk.MethodType{sdk.MethodUPI, sdk.MethodCard}, MaxAmountNoAuth: map[string]int64{"INR": 1_500_000},
			SetupWithPayment: true, ScheduleAhead: 90 * 24 * time.Hour},
		Settlement:      &sdk.SettlementCaps{Settlements: true, Transactions: true},
		Disputes:        &sdk.DisputeCaps{Webhooks: true, API: true, Evidence: true, Accept: true},
		QRCodes:         qrCaps(),
		VirtualAccounts: vaCaps(),
		Transfers:       transferCaps(p),
		Sandbox:         true,
	}, nil
}

// ValidateCredentials implements sdk.Provider: the only credential is the webhook secret.
func (a *Adapter) ValidateCredentials(ctx context.Context, conn sdk.Connection) error {
	if err := checkEnv(conn); err != nil {
		return err
	}
	s, err := conn.Credentials.Get(ctx, credWebhookSecret)
	if err != nil || s.Empty() {
		return &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, NotProcessed: true,
			Err: errors.New("webhook_secret is required")}
	}
	s.Close()
	if _, err := ParseProfile(conn.Setting("sandbox_profile", "")); err != nil {
		return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true, Err: err}
	}
	return nil
}

// Probe implements sdk.HealthProber.
func (a *Adapter) Probe(ctx context.Context, conn sdk.Connection) error {
	if err := checkEnv(conn); err != nil {
		return err
	}
	return a.cfg.Pool.Ping(ctx)
}

// magic returns the two-digit scenario code for an amount (12.2.2).
func magic(amount int64) string {
	return fmt.Sprintf("%02d", amount%100)
}

// Scenarios lists the named scenarios (for docs and the dashboard).
func Scenarios() map[string]string {
	out := make(map[string]string, len(scenarioNames))
	for k, v := range scenarioNames {
		out[k] = v
	}
	return out
}

func scenarioFor(header string, amount int64) string {
	if header != "" {
		if c, ok := scenarioNames[header]; ok {
			return c
		}
		if n, err := strconv.Atoi(header); err == nil && n >= 0 && n < 100 {
			return fmt.Sprintf("%02d", n)
		}
	}
	return magic(amount)
}
