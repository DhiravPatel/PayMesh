// Package edition is the boundary between the Community and Enterprise editions (01 §1.6).
//
// Core code asks an edition.Provider whether an Enterprise feature is enabled; it never imports
// ee/ (REQ-ED-001). The Community build uses Community{}, which enables nothing. The Enterprise
// build (cmd/paymesh with -tags enterprise) installs a provider backed by an offline-verified,
// Ed25519-signed licence (REQ-ED-003).
//
// Only features the edition table lists as Enterprise are gated here. Correctness, security and
// data-export capabilities are never gated (REQ-ED-002), and an expired licence never stops
// payment processing: gated features become read-only during the grace period and are then
// disabled, while payments keep routing with Community strategies.
package edition

import (
	"encoding/json"

	"github.com/paymesh/paymesh/internal/stamp"
)

// Enterprise features (01 §1.6). The string values appear in licence files.
const (
	// FeatureAdvancedRouting enables success-rate and hybrid (cost/latency) routing strategies (06 §6.6, §6.8).
	FeatureAdvancedRouting = "advanced_routing"
	// FeatureAdvancedReconciliation enables 3-way reconciliation, auto-rules and fee audit (08).
	FeatureAdvancedReconciliation = "advanced_reconciliation"
	// FeatureAdvancedAnalytics enables cohorts, cost attribution and anomaly alerts (14.3).
	FeatureAdvancedAnalytics = "advanced_analytics"
	// FeatureSSO enables SAML 2.0 / OIDC single sign-on and SCIM.
	FeatureSSO = "sso"
	// FeatureCustomRoles enables custom RBAC roles.
	FeatureCustomRoles = "custom_roles"
	// FeatureExternalKMS enables external KMS/HSM key providers other than Vault Transit.
	FeatureExternalKMS = "external_kms"
	// FeatureWhiteLabelCheckout enables white-label hosted checkout.
	FeatureWhiteLabelCheckout = "white_label_checkout"
	// FeatureAuditSIEM enables audit export to SIEM and extended retention controls.
	FeatureAuditSIEM = "audit_siem"
)

// Features lists every gated feature.
var Features = []string{FeatureAdvancedRouting, FeatureAdvancedReconciliation, FeatureAdvancedAnalytics, FeatureSSO,
	FeatureCustomRoles, FeatureExternalKMS, FeatureWhiteLabelCheckout, FeatureAuditSIEM}

// Licence states.
const (
	StateNone    = "none"    // no licence installed (or Community build)
	StateValid   = "valid"   // within its validity period
	StateGrace   = "grace"   // expired; gated features are read-only until GraceUntil
	StateExpired = "expired" // grace over; gated features disabled
	StateInvalid = "invalid" // signature, key or format problem; treated like none
)

// Status is the licence view returned by GET /v1/admin/license and `paymesh license show`.
type Status struct {
	Object      string      `json:"object"`
	Edition     string      `json:"edition"` // community | enterprise
	State       string      `json:"state"`
	LicenceID   string      `json:"license_id,omitempty"`
	Licensee    string      `json:"licensee,omitempty"`
	Features    []string    `json:"features"`
	IssuedAt    *stamp.Time `json:"issued_at,omitempty"`
	NotBefore   *stamp.Time `json:"not_before,omitempty"`
	ExpiresAt   *stamp.Time `json:"expires_at,omitempty"`
	GraceUntil  *stamp.Time `json:"grace_until,omitempty"`
	Problem     string      `json:"problem,omitempty"`
	BuildTagged bool        `json:"enterprise_build"`
}

// MarshalJSON repeats state as status, the name in the API contract.
func (s Status) MarshalJSON() ([]byte, error) {
	type plain Status
	return json.Marshal(struct {
		plain
		Status string `json:"status"`
	}{plain(s), s.State})
}

// Provider answers feature questions. Implementations must be safe for concurrent use and
// cheap: they are called on hot paths (routing).
type Provider interface {
	// Status describes the installed licence.
	Status() Status
	// Enabled reports whether a feature may be used, including read-only use during grace.
	Enabled(feature string) bool
	// Writable reports whether configuration of a feature may be changed (false during grace).
	Writable(feature string) bool
}

// Community is the Community-edition provider: nothing gated is enabled.
type Community struct{}

// Status implements Provider.
func (Community) Status() Status {
	return Status{Object: "license", Edition: "community", State: StateNone, Features: []string{}}
}

// Enabled implements Provider.
func (Community) Enabled(string) bool { return false }

// Writable implements Provider.
func (Community) Writable(string) bool { return false }

// Func adapts a provider to the `func() bool` hooks used by core engines for one feature.
func Func(p Provider, feature string) func() bool {
	if p == nil {
		return func() bool { return false }
	}
	return func() bool { return p.Enabled(feature) }
}
