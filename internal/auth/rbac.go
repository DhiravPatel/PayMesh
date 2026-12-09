// Package auth implements API keys, scopes, role-based access control, dashboard sessions with
// CSRF protection, Argon2id passwords, TOTP and re-authentication (spec 04 §4.1.2, 09 §9.4–9.5).
package auth

import (
	"slices"
	"strings"
	"time"
)

// Scopes (04 §4.1.2) plus administrative scopes used by the admin API.
const (
	ScopePaymentsRead      = "payments:read"
	ScopePaymentsWrite     = "payments:write"
	ScopeRefundsRead       = "refunds:read"
	ScopeRefundsWrite      = "refunds:write"
	ScopeCustomersRead     = "customers:read"
	ScopeCustomersWrite    = "customers:write"
	ScopeCustomersPII      = "customers:read_pii"
	ScopeMandatesRead      = "mandates:read"
	ScopeMandatesWrite     = "mandates:write"
	ScopeDisputesRead      = "disputes:read"
	ScopeDisputesWrite     = "disputes:write"
	ScopeConnectionsRead   = "connections:read"
	ScopeConnectionsWrite  = "connections:write"
	ScopeRoutingRead       = "routing:read"
	ScopeRoutingWrite      = "routing:write"
	ScopeWebhooksRead      = "webhooks:read"
	ScopeWebhooksWrite     = "webhooks:write"
	ScopeReconRead         = "reconciliation:read"
	ScopeReconWrite        = "reconciliation:write"
	ScopeAnalyticsRead     = "analytics:read"
	ScopeEventsRead        = "events:read"
	ScopeAuditRead         = "audit:read"
	ScopePlatformActAs     = "platform:act_as"
	ScopeRiskRead          = "risk:read"
	ScopeRiskWrite         = "risk:write"
	ScopeAPIKeysWrite      = "api_keys:write"
	ScopeUsersWrite        = "users:write"
	ScopeExports           = "exports:write"
	ScopeTenantWrite       = "tenant:write"
	ScopeTenantDangerous   = "tenant:dangerous" // parallel-on-unknown, auto-refund duplicates
	ScopeSandbox           = "sandbox:write"
	ScopePaymentLinksRead  = "payment_links:read"
	ScopePaymentLinksWrite = "payment_links:write"
	ScopeCheckoutWrite     = "checkout:write"
	ScopeRequestLogsRead   = "request_logs:read"
)

// AllScopes lists every grantable scope.
var AllScopes = []string{
	ScopePaymentsRead, ScopePaymentsWrite, ScopeRefundsRead, ScopeRefundsWrite, ScopeCustomersRead,
	ScopeCustomersWrite, ScopeCustomersPII, ScopeMandatesRead, ScopeMandatesWrite, ScopeDisputesRead,
	ScopeDisputesWrite, ScopeConnectionsRead, ScopeConnectionsWrite, ScopeRoutingRead, ScopeRoutingWrite,
	ScopeWebhooksRead, ScopeWebhooksWrite, ScopeReconRead, ScopeReconWrite, ScopeAnalyticsRead,
	ScopeEventsRead, ScopeAuditRead, ScopePlatformActAs, ScopeRiskRead, ScopeRiskWrite, ScopeAPIKeysWrite,
	ScopeUsersWrite, ScopeExports, ScopeTenantWrite, ScopeSandbox, ScopePaymentLinksRead,
	ScopePaymentLinksWrite, ScopeCheckoutWrite, ScopeRequestLogsRead,
}

// namedScopes reach other tenants or lift a safety rule: no wildcard grants them.
var namedScopes = []string{ScopePlatformActAs, ScopeTenantDangerous}

// ExpandScope returns the scopes that a granted scope stands for: itself, or those of its resource
// for "<resource>:*".
func ExpandScope(s string) []string {
	res, ok := strings.CutSuffix(s, ":*")
	if !ok {
		return []string{s}
	}
	var out []string
	for _, a := range AllScopes {
		if strings.HasPrefix(a, res+":") && !slices.Contains(namedScopes, a) {
			out = append(out, a)
		}
	}
	return out
}

// ValidScope accepts exact scopes and "<resource>:*" wildcards.
func ValidScope(s string) bool {
	return slices.Contains(AllScopes, s) || strings.HasSuffix(s, ":*") && len(ExpandScope(s)) > 0
}

// scopeGranted reports whether a scope list grants want ("customers:*" grants customers:read).
func scopeGranted(granted []string, want string) bool {
	if slices.Contains(namedScopes, want) {
		return slices.Contains(granted, want)
	}
	res, _, _ := strings.Cut(want, ":")
	for _, g := range granted {
		if g == want || g == res+":*" || g == "*" {
			return true
		}
		// write implies read for the same resource.
		if strings.HasSuffix(want, ":read") && g == res+":write" {
			return true
		}
	}
	return false
}

// Roles (09 §9.4).
const (
	RoleOwner     = "owner"
	RoleAdmin     = "admin"
	RoleDeveloper = "developer"
	RoleFinance   = "finance"
	RoleSupport   = "support"
	RoleReadOnly  = "read_only"
	RoleAuditor   = "auditor"
)

// Roles lists valid roles.
var Roles = []string{RoleOwner, RoleAdmin, RoleDeveloper, RoleFinance, RoleSupport, RoleReadOnly, RoleAuditor}

var readScopes = []string{ScopePaymentsRead, ScopeRefundsRead, ScopeCustomersRead, ScopeMandatesRead,
	ScopeDisputesRead, ScopeConnectionsRead, ScopeRoutingRead, ScopeWebhooksRead, ScopeReconRead,
	ScopeAnalyticsRead, ScopeEventsRead, ScopeRiskRead, ScopePaymentLinksRead, ScopeRequestLogsRead}

// rolePerm is a role grant; testOnly grants apply only in the test environment.
type rolePerm struct {
	scopes   []string
	testOnly []string
}

var roleGrants = map[string]rolePerm{
	RoleOwner: {scopes: append(append([]string{}, readScopes...), ScopePaymentsWrite, ScopeRefundsWrite, ScopeCustomersWrite,
		ScopeCustomersPII, ScopeMandatesWrite, ScopeDisputesWrite, ScopeConnectionsWrite, ScopeRoutingWrite, ScopeWebhooksWrite,
		ScopeReconWrite, ScopeAuditRead, ScopeRiskWrite, ScopeAPIKeysWrite, ScopeUsersWrite, ScopeExports, ScopeTenantWrite,
		ScopeTenantDangerous, ScopeSandbox, ScopePaymentLinksWrite, ScopeCheckoutWrite)},
	RoleAdmin: {scopes: append(append([]string{}, readScopes...), ScopePaymentsWrite, ScopeRefundsWrite, ScopeCustomersWrite,
		ScopeCustomersPII, ScopeMandatesWrite, ScopeDisputesWrite, ScopeConnectionsWrite, ScopeRoutingWrite, ScopeWebhooksWrite,
		ScopeReconWrite, ScopeAuditRead, ScopeRiskWrite, ScopeAPIKeysWrite, ScopeUsersWrite, ScopeExports, ScopeTenantWrite,
		ScopeSandbox, ScopePaymentLinksWrite, ScopeCheckoutWrite)},
	RoleDeveloper: {scopes: append(append([]string{}, readScopes...), ScopeWebhooksWrite, ScopeSandbox),
		testOnly: []string{ScopePaymentsWrite, ScopeRefundsWrite, ScopeCustomersWrite, ScopeMandatesWrite, ScopeConnectionsWrite,
			ScopeRoutingWrite, ScopeAPIKeysWrite, ScopeRiskWrite, ScopePaymentLinksWrite, ScopeCheckoutWrite}},
	RoleFinance: {scopes: append(append([]string{}, readScopes...), ScopePaymentsWrite, ScopeRefundsWrite, ScopeCustomersPII,
		ScopeMandatesWrite, ScopeDisputesWrite, ScopeReconWrite, ScopeExports, ScopePaymentLinksWrite)},
	RoleSupport:  {scopes: append(append([]string{}, readScopes...), ScopeRefundsWrite, ScopeCustomersPII, ScopeDisputesWrite)},
	RoleReadOnly: {scopes: append([]string{}, readScopes...)},
	RoleAuditor:  {scopes: append(append([]string{}, readScopes...), ScopeAuditRead, ScopeExports)},
}

// RoleScopes returns the effective scopes of a role in an environment.
func RoleScopes(role, env string) []string {
	g, ok := roleGrants[role]
	if !ok {
		return nil
	}
	out := append([]string{}, g.scopes...)
	if env == "test" {
		out = append(out, g.testOnly...)
	}
	return out
}

// ValidRole reports a known role.
func ValidRole(r string) bool { return slices.Contains(Roles, r) }

// tenantWideScopes change state that both environments share: the tenant's users and roles and
// its settings. API keys of the test environment never hold them, so a test key (handed to
// developers and CI, and mintable by the developer role) can never reach live access (09 §9.4).
var tenantWideScopes = []string{ScopeUsersWrite, ScopeTenantWrite}

// TenantWideScope reports a scope that changes state shared by both environments.
func TenantWideScope(scope string) bool { return slices.Contains(tenantWideScopes, scope) }

// Principal kinds.
const (
	KindAPIKey   = "api_key"
	KindUser     = "user"
	KindCheckout = "checkout_client"
)

// Principal is the authenticated caller of a request.
type Principal struct {
	Kind        string
	TenantID    string
	Environment string
	Scopes      []string

	// API key
	KeyID   string
	KeyKind string // secret | restricted | publishable

	// Dashboard user
	UserID      string
	Email       string
	Role        string
	RefundLimit *int64
	SessionHash []byte
	MFAVerified bool
	ReauthAt    *time.Time
	// HasMFA: the account has a second factor. TenantRequireMFA is the tenant's require_mfa
	// setting. PasswordChangeRequired: the password was generated by the server (paymesh init).
	HasMFA                 bool
	TenantRequireMFA       string
	PasswordChangeRequired bool

	// Checkout session client secret
	CheckoutSessionID string
}

// MFAEnrollmentRequired reports a dashboard session that must verify a second factor before it
// may do anything else: its tenant requires one for the member's role and the session has none.
func (p *Principal) MFAEnrollmentRequired() bool {
	return p != nil && p.Kind == KindUser && !p.MFAVerified && RequiresMFA(p.TenantRequireMFA, p.Role)
}

// Can reports whether the principal holds a scope. Publishable keys and checkout clients hold
// no scopes: their endpoints check the kind explicitly. Test-environment keys hold no
// tenant-wide scope (TenantWideScope).
func (p *Principal) Can(scope string) bool {
	if p == nil {
		return false
	}
	switch p.Kind {
	case KindAPIKey:
		if p.Environment != "live" && TenantWideScope(scope) {
			return false
		}
		if p.KeyKind == "secret" {
			return scope != ScopePlatformActAs && scope != ScopeTenantDangerous
		}
		if p.KeyKind == "publishable" {
			return false
		}
		return scopeGranted(p.Scopes, scope)
	case KindUser:
		return scopeGranted(RoleScopes(p.Role, p.Environment), scope)
	}
	return false
}

// ActorType returns the audit actor type.
func (p *Principal) ActorType() string {
	switch p.Kind {
	case KindUser:
		return "user"
	case KindAPIKey:
		return "api_key"
	}
	return "system"
}

// ActorID returns the audit actor id.
func (p *Principal) ActorID() string {
	if p.Kind == KindUser {
		return p.UserID
	}
	if p.Kind == KindAPIKey {
		return p.KeyID
	}
	return p.CheckoutSessionID
}

// ReauthWindow is how recent re-authentication must be for sensitive actions (09 §9.4).
const ReauthWindow = 10 * time.Minute

// RecentlyReauthenticated reports re-authentication within the window. API keys are exempt
// (they are not interactive) but sensitive live actions with keys are still audited.
func (p *Principal) RecentlyReauthenticated(now time.Time) bool {
	if p.Kind != KindUser {
		return true
	}
	return p.ReauthAt != nil && now.Sub(*p.ReauthAt) <= ReauthWindow
}
