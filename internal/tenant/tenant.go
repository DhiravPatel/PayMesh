// Package tenant loads tenant records and their typed settings. Settings live in
// tenants.settings (jsonb); unknown keys are rejected on update so typos do not silently
// disable a safety setting.
package tenant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/tax"
)

// Settings are the per-tenant knobs used by the engines. Zero values mean "default".
type Settings struct {
	// OrderIDUnique enforces unique order_id per tenant+environment (03 §3.4, default on).
	OrderIDUnique *bool `json:"order_id_unique,omitempty"`
	// AutoRefundDuplicates refunds the second successful attempt of a payment (REQ-SM-003,
	// default off; owner only, audited).
	AutoRefundDuplicates bool `json:"auto_refund_duplicates,omitempty"`
	// DeclineAsError returns 402 for declined payments created with confirm=true.
	DeclineAsError bool `json:"decline_as_error,omitempty"`
	// ExposeProviderCodes shows raw provider codes in errors (default on in test, off in live).
	ExposeProviderCodes *bool `json:"expose_provider_codes,omitempty"`
	// ExpirySeconds per payment method type overrides the default payment expiry.
	ExpirySeconds map[string]int `json:"expiry_seconds,omitempty"`
	// ExpiryGraceSeconds per method type: wait after expiry when status inquiry is unsupported.
	ExpiryGraceSeconds map[string]int `json:"expiry_grace_seconds,omitempty"`
	// ReviewWindowHours bounds how long a payment may stay in requires_review (default 24).
	ReviewWindowHours int `json:"review_window_hours,omitempty"`
	// MetadataForwardKeys are metadata keys forwarded to providers (default none).
	MetadataForwardKeys []string `json:"metadata_forward_keys,omitempty"`
	// AutoVoidOnExpiry voids authorizations past capture_before (08 §8.2).
	AutoVoidOnExpiry bool `json:"auto_void_on_expiry,omitempty"`
	// RefundApprovalThreshold, in minor units: a live dashboard refund above it needs a fresh
	// re-authentication. Nothing requires a second approver. 0 switches it off.
	RefundApprovalThreshold int64 `json:"refund_approval_threshold,omitempty"`
	// ReconciliationAlertThreshold, in minor units: open amount differences of a connection up to
	// this total raise no alert. 0: any difference does.
	ReconciliationAlertThreshold int64 `json:"reconciliation_alert_threshold,omitempty"`
	// AllowedCurrencies restricts currencies accepted by the API (empty = any ISO 4217).
	AllowedCurrencies []string `json:"allowed_currencies,omitempty"`
	// RequestLogBodies has no effect: request logs hold metadata only (IMPLEMENTATION_NOTES
	// §10.8). Check refuses true, so nobody relies on it; false and stored values are accepted.
	RequestLogBodies bool `json:"request_log_bodies,omitempty"`
	// RiskFailMode applies when risk evaluation times out or fails and the rule set does not
	// name its own fail_mode (02 §2.3.1): open (default) or closed.
	RiskFailMode string `json:"risk_fail_mode,omitempty"`
	// StorePayerVPA keeps the full payer VPA (encrypted) after a payment is final (10 §10.2.8);
	// otherwise only the masked form is kept once it is no longer needed for sending.
	StorePayerVPA bool `json:"store_payer_vpa,omitempty"`
	// UPICollectEnabled offers the UPI collect flow on hosted checkout (default off: collect
	// requests are being phased out in favour of intent and QR).
	UPICollectEnabled bool `json:"upi_collect_enabled,omitempty"`
	// ReconciliationLocalTime is when scheduled reconciliation runs, tenant-local "HH:MM"
	// (default 06:00).
	ReconciliationLocalTime string `json:"reconciliation_local_time,omitempty"`
	// RequireMFA names the members who must use a second factor in the dashboard (ASVS V4.3.1;
	// owner only, audited): off (default), admins (owners and admins) or all.
	RequireMFA string `json:"require_mfa,omitempty"`
	// ReturnURLDomains limits return_url to these hosts (ASVS V5.1.5; owner only, audited):
	// "shop.example.com", or "*.example.com" for every subdomain. Empty: any https host.
	// Loopback hosts stay allowed in the test environment.
	ReturnURLDomains []string `json:"return_url_domains,omitempty"`
	// CustomerRetentionDays erases customers with no activity for this many days (ASVS V8.3.8;
	// owner only, audited). 0 keeps them until the merchant erases them.
	CustomerRetentionDays int `json:"customer_retention_days,omitempty"`
	// SubscriptionSelfCancel lets customers cancel on their subscription page (default on).
	SubscriptionSelfCancel *bool `json:"subscription_self_cancel,omitempty"`
	// EmailReceipts e-mails customers a receipt for every live payment (default off).
	EmailReceipts bool `json:"email_receipts,omitempty"`
	// Invoicing is the seller's side of tax invoices (internal/invoices). Absent: none can be made.
	Invoicing *Invoicing `json:"invoicing,omitempty"`
}

// Invoicing is what invoices say about the seller, and how they are taxed. Prices include tax.
type Invoicing struct {
	// Automatic makes an invoice for every payment that succeeds. Without it they are made one by one.
	Automatic bool        `json:"automatic,omitempty"`
	LegalName string      `json:"legal_name"`
	Address   tax.Address `json:"address"`
	// TaxID is the seller's tax number (in India the GSTIN). Without one, no tax can be charged.
	TaxID string `json:"tax_id,omitempty"`
	// TaxName is what the tax is called outside India, e.g. VAT.
	TaxName string `json:"tax_name,omitempty"`
	// TaxRate in basis points: 1800 is 18%. ForeignTaxRate is that of buyers in other countries
	// (default: the same).
	TaxRate        int  `json:"tax_rate,omitempty"`
	ForeignTaxRate *int `json:"foreign_tax_rate,omitempty"`
	// Code is the HSN or SAC code of what is sold.
	Code string `json:"code,omitempty"`
	// Prefix starts the numbers of invoices, e.g. INV-2627-00001. Credit notes use CreditPrefix.
	Prefix       string `json:"prefix,omitempty"`
	CreditPrefix string `json:"credit_prefix,omitempty"`
	// AssumeHomeState takes the seller's own state when the buyer's is not known (India). Otherwise the
	// invoice waits as a draft.
	AssumeHomeState bool `json:"assume_home_state,omitempty"`
	// Email sends live invoices to customers.
	Email bool   `json:"email,omitempty"`
	Note  string `json:"note,omitempty"`
}

var (
	invoicePrefixRe = regexp.MustCompile(`^[A-Z0-9]{1,3}$`)
	taxCodeRe       = regexp.MustCompile(`^[0-9]{4,8}$`)
)

// Numbers returns the prefixes of invoices and credit notes.
func (v *Invoicing) Numbers() (invoice, credit string) {
	invoice, credit = v.Prefix, v.CreditPrefix
	if invoice == "" {
		invoice = "INV"
	}
	if credit == "" {
		credit = "CN"
	}
	return invoice, credit
}

func (v *Invoicing) check() error {
	if v == nil {
		return nil
	}
	india := v.Address.Country == "IN"
	invoice, credit := v.Numbers()
	msg := v.Address.Problem()
	switch {
	case msg != "":
	case strings.TrimSpace(v.LegalName) == "" || len(v.LegalName) > 200:
		msg = "legal_name must be 1 to 200 characters"
	case v.Address.Line1 == "" || v.Address.Country == "":
		msg = "address needs line1 and country"
	case v.TaxRate < 0 || v.TaxRate > tax.MaxRate || v.ForeignTaxRate != nil && (*v.ForeignTaxRate < 0 || *v.ForeignTaxRate > tax.MaxRate):
		msg = "tax rates are basis points from 0 to 10000 (1800 is 18%)"
	case india && v.TaxID != "" && !tax.ValidGSTIN(v.TaxID):
		msg = "tax_id is not a valid GSTIN"
	case india && v.TaxID == "" && tax.State(v.Address.State) == "":
		msg = "address.state must be an Indian state"
	case v.TaxID == "" && (v.TaxRate > 0 || v.ForeignTaxRate != nil && *v.ForeignTaxRate > 0):
		msg = "without a tax_id you cannot charge tax: set tax_rate to 0"
	case india && v.TaxID != "" && v.Code == "":
		msg = "code (HSN or SAC) is required"
	case india && v.Code != "" && !taxCodeRe.MatchString(v.Code):
		msg = "code must be an HSN or SAC code of 4 to 8 digits"
	case !invoicePrefixRe.MatchString(invoice) || !invoicePrefixRe.MatchString(credit) || invoice == credit:
		msg = "prefix and credit_prefix must be 1 to 3 capital letters or digits, and differ"
	case len(v.TaxID) > 30 || len(v.TaxName) > 20 || len(v.Code) > 20 || len(v.Note) > 500:
		msg = "tax_id, tax_name, code or note is too long"
	}
	if msg != "" {
		return errors.New(msg)
	}
	return nil
}

// SelfCancelOn reports whether customers can cancel their own subscriptions.
func (s Settings) SelfCancelOn() bool {
	return s.SubscriptionSelfCancel == nil || *s.SubscriptionSelfCancel
}

// Bounds of CustomerRetentionDays and ReturnURLDomains.
const (
	MinCustomerRetentionDays = 30
	MaxCustomerRetentionDays = 3650
	maxReturnURLDomains      = 50
)

var domainRe = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

// AllowsReturnURL reports whether raw, an already validated absolute URL, points to a host the
// tenant allows.
func (s Settings) AllowsReturnURL(raw, env string) bool {
	if len(s.ReturnURLDomains) == 0 {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if env == string(sdk.EnvTest) {
		if ip, err := netip.ParseAddr(host); host == "localhost" || (err == nil && ip.IsLoopback()) {
			return true
		}
	}
	for _, d := range s.ReturnURLDomains {
		if parent, ok := strings.CutPrefix(d, "*"); host == d || (ok && strings.HasSuffix(host, parent)) {
			return true
		}
	}
	return false
}

// Tenant is a tenant record.
type Tenant struct {
	ID              string     `json:"id"`
	OrganizationID  string     `json:"organization_id,omitempty"`
	ParentTenantID  string     `json:"parent_tenant_id,omitempty"`
	Name            string     `json:"name"`
	Status          string     `json:"status"`
	Country         string     `json:"country"`
	DefaultCurrency string     `json:"default_currency"`
	Timezone        string     `json:"timezone"`
	APIVersion      string     `json:"api_version"`
	Settings        Settings   `json:"settings"`
	CreatedAt       stamp.Time `json:"created_at"`
}

// OrderIDUniqueOn reports the effective order_id uniqueness.
func (s Settings) OrderIDUniqueOn() bool { return s.OrderIDUnique == nil || *s.OrderIDUnique }

// ExposeCodes reports whether raw provider codes are shown in env.
func (s Settings) ExposeCodes(env sdk.Environment) bool {
	if s.ExposeProviderCodes != nil {
		return *s.ExposeProviderCodes
	}
	return env == sdk.EnvTest
}

// DefaultExpiry is the default payment lifetime (03 §3.4): 15 min for UPI, 30 min for redirect
// methods and everything else.
func (s Settings) DefaultExpiry(m sdk.MethodType) time.Duration {
	if v, ok := s.ExpirySeconds[string(m)]; ok && v >= 60 {
		return time.Duration(v) * time.Second
	}
	if m == sdk.MethodUPI {
		return 15 * time.Minute
	}
	return 30 * time.Minute
}

// ExpiryGrace is how long to wait after expiry when status inquiry is unsupported (03 §3.10).
func (s Settings) ExpiryGrace(m sdk.MethodType) time.Duration {
	if v, ok := s.ExpiryGraceSeconds[string(m)]; ok && v >= 0 {
		return time.Duration(v) * time.Second
	}
	switch m {
	case sdk.MethodUPI:
		return 30 * time.Minute
	case sdk.MethodNetbanking:
		return 2 * time.Hour
	}
	return time.Hour
}

// ReviewWindow bounds requires_review.
func (s Settings) ReviewWindow() time.Duration {
	if s.ReviewWindowHours > 0 {
		return time.Duration(s.ReviewWindowHours) * time.Hour
	}
	return 24 * time.Hour
}

// ParseSettings decodes settings strictly (unknown keys rejected).
func ParseSettings(b []byte) (Settings, error) {
	var s Settings
	if len(bytes.TrimSpace(b)) == 0 {
		return s, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return s, fmt.Errorf("tenant settings: %w", err)
	}
	if s.RiskFailMode != "" && s.RiskFailMode != "open" && s.RiskFailMode != "closed" {
		return s, errors.New("tenant settings: risk_fail_mode must be open or closed")
	}
	switch s.RequireMFA {
	case "", "off", "admins", "all":
	default:
		return s, errors.New("tenant settings: require_mfa must be off, admins or all")
	}
	if len(s.ReturnURLDomains) > maxReturnURLDomains {
		return s, fmt.Errorf("tenant settings: return_url_domains may list at most %d domains", maxReturnURLDomains)
	}
	for _, d := range s.ReturnURLDomains {
		if len(d) > 253 || !domainRe.MatchString(d) {
			return s, fmt.Errorf("tenant settings: return_url_domains: %q is not a lower-case domain such as shop.example.com or *.example.com", d)
		}
	}
	if n := s.CustomerRetentionDays; n != 0 && (n < MinCustomerRetentionDays || n > MaxCustomerRetentionDays) {
		return s, fmt.Errorf("tenant settings: customer_retention_days must be 0 or %d to %d", MinCustomerRetentionDays, MaxCustomerRetentionDays)
	}
	if t := s.ReconciliationLocalTime; t != "" {
		if _, err := time.Parse("15:04", t); err != nil || len(t) != 5 {
			return s, errors.New("tenant settings: reconciliation_local_time must be HH:MM")
		}
	}
	return s, nil
}

// Check validates the values of the changed keys. ParseSettings also reads stored settings, so
// it cannot refuse a value that an earlier version accepted (and ignored).
func (s Settings) Check(changed []string) error {
	for _, key := range changed {
		var err error
		switch key {
		case "expiry_seconds":
			err = checkSeconds(s.ExpirySeconds, 60, maxExpirySeconds)
		case "expiry_grace_seconds":
			err = checkSeconds(s.ExpiryGraceSeconds, 0, maxGraceSeconds)
		case "review_window_hours":
			if s.ReviewWindowHours < 0 || s.ReviewWindowHours > maxReviewHours {
				err = fmt.Errorf("must be 0 (default) to %d", maxReviewHours)
			}
		case "refund_approval_threshold":
			if s.RefundApprovalThreshold < 0 {
				err = errors.New("must not be negative")
			}
		case "reconciliation_alert_threshold":
			if s.ReconciliationAlertThreshold < 0 {
				err = errors.New("must not be negative")
			}
		case "allowed_currencies":
			for _, c := range s.AllowedCurrencies {
				if !sdk.ValidCurrency(c) {
					err = fmt.Errorf("%q is not a supported ISO 4217 code such as INR", c)
				}
			}
		case "invoicing":
			if s.Invoicing == nil {
				err = errors.New("cannot be removed once set up: its numbers and credit notes go on. Set automatic to false to stop new invoices")
			} else {
				err = s.Invoicing.check()
			}
		case "request_log_bodies":
			if s.RequestLogBodies {
				err = errors.New("is not supported: request logs never store bodies")
			}
		}
		if err != nil {
			return fmt.Errorf("tenant settings: %s: %w", key, err)
		}
	}
	return nil
}

// Upper bounds of time settings: a longer payment lifetime could outlive its provider order.
const (
	maxExpirySeconds = 30 * 24 * 3600
	maxGraceSeconds  = 7 * 24 * 3600
	maxReviewHours   = 30 * 24
)

func checkSeconds(m map[string]int, lo, hi int) error {
	for k, v := range m {
		if !sdk.MethodType(k).Valid() {
			return fmt.Errorf("%q is not a payment method type", k)
		}
		if v < lo || v > hi {
			return fmt.Errorf("%s must be %d to %d seconds", k, lo, hi)
		}
	}
	return nil
}

// ErrNotFound is returned for unknown tenants.
var ErrNotFound = errors.New("tenant not found")

const cols = `id, coalesce(organization_id,''), coalesce(parent_tenant_id,''), name, status, country, default_currency, timezone, api_version, settings, created_at`

func scan(row interface{ Scan(...any) error }) (*Tenant, error) {
	var t Tenant
	var raw []byte
	if err := row.Scan(&t.ID, &t.OrganizationID, &t.ParentTenantID, &t.Name, &t.Status, &t.Country, &t.DefaultCurrency,
		&t.Timezone, &t.APIVersion, &raw, &t.CreatedAt); err != nil {
		return nil, err
	}
	// Stored settings were validated on write; tolerate keys from newer versions on read.
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &t.Settings); err != nil {
			return nil, fmt.Errorf("tenant %s settings: %w", t.ID, err)
		}
	}
	return &t, nil
}

// Get reads a tenant inside a transaction.
func Get(ctx context.Context, tx db.Tx, id string) (*Tenant, error) {
	t, err := scan(tx.QueryRow(ctx, `SELECT `+cols+` FROM tenants WHERE id = $1`, id))
	if err != nil {
		if errors.Is(db.NotFound(err), db.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return t, nil
}

// List lists tenants visible to the caller (children included when parent is given).
func List(ctx context.Context, tx db.Tx, ids []string) ([]*Tenant, error) {
	rows, err := tx.Query(ctx, `SELECT `+cols+` FROM tenants WHERE id = ANY($1) OR parent_tenant_id = ANY($1) ORDER BY created_at`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Tenant
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Cache memoises tenants for a short time (settings changes propagate within TTL; writers
// call Invalidate on this replica).
type Cache struct {
	// DB serves cache misses. Get is called while callers hold transactions, so production
	// passes the small lookup pool, not the main one (see registry.Registry.Lookup).
	DB  *db.DB
	TTL time.Duration

	mu sync.Mutex
	m  map[string]cacheEntry
}

type cacheEntry struct {
	t   *Tenant
	exp time.Time
}

// Get returns a cached tenant.
func (c *Cache) Get(ctx context.Context, id string) (*Tenant, error) {
	ttl := c.TTL
	if ttl == 0 {
		ttl = 10 * time.Second
	}
	c.mu.Lock()
	if e, ok := c.m[id]; ok && time.Now().Before(e.exp) {
		c.mu.Unlock()
		return e.t, nil
	}
	c.mu.Unlock()
	var t *Tenant
	err := c.DB.System(ctx, func(tx db.Tx) error {
		var err error
		t, err = Get(ctx, tx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]cacheEntry{}
	}
	c.m[id] = cacheEntry{t: t, exp: time.Now().Add(ttl)}
	c.mu.Unlock()
	return t, nil
}

// Invalidate drops a cached tenant.
func (c *Cache) Invalidate(id string) {
	c.mu.Lock()
	delete(c.m, id)
	c.mu.Unlock()
}
