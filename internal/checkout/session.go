package checkout

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// Session states (03 §3.14).
const (
	StatusOpen      = sm.SessionOpen
	StatusComplete  = sm.SessionComplete
	StatusExpired   = sm.SessionExpired
	StatusCancelled = sm.SessionCancelled
)

// Events (07 §7.2.4).
const (
	EvSessionCompleted = "checkout_session.completed"
	EvSessionExpired   = "checkout_session.expired"
)

const (
	defaultSessionTTL = 30 * time.Minute
	secretSep         = "_secret_"
	secretRandomLen   = 32
)

// DefaultMethodOrder is the default method order for checkout (10 §10.9); merchants override
// it with method_order.
var DefaultMethodOrder = []string{"upi", "card", "netbanking", "wallet", "emi", "bnpl", "paylater", "bank_transfer", "international_apm"}

// UI is the session's ui object (04 §4.4).
type UI struct {
	Mode   string `json:"mode,omitempty"`
	Locale string `json:"locale,omitempty"`
	Theme  *Theme `json:"theme,omitempty"`
}

// Theme customises the hosted page and checkout.js.
type Theme struct {
	PrimaryColor string `json:"primary_color,omitempty"`
}

// session is a checkout_sessions row.
type session struct {
	ID             string
	TenantID       string
	Environment    string
	Status         string
	Amount         int64
	Currency       string
	OrderID        string
	AllowedMethods []string
	MethodOrder    []string
	CustomerID     string
	CustomerEnc    []byte
	Description    string
	ReturnURL      string
	UI             UI
	SecretHash     []byte
	PaymentID      string
	PaymentLinkID  string
	PaymentPageID  string // its order is in payment_page_orders
	ConnectionID   string // test payment of this connection (testpayment.go)
	ChargeID       string // the subscription charge it pays
	TransferPlan   []payments.PlanItem
	Metadata       map[string]string
	ExpiresAt      time.Time
	CompletedAt    *time.Time
	Version        int
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (cs *session) scope() db.Scope {
	return db.Scope{TenantID: cs.TenantID, Environment: cs.Environment}
}

// expiredAt reports whether the session no longer accepts new payments.
func (cs *session) expiredAt(now time.Time) bool { return !now.Before(cs.ExpiresAt) }

const sessionCols = `id, tenant_id, environment, status, amount, currency, order_id, allowed_methods, method_order,
	coalesce(customer_id,''), customer_enc, coalesce(description,''), coalesce(return_url,''), ui, client_secret_hash,
	coalesce(payment_id,''), coalesce(payment_link_id,''), coalesce(connection_id,''), metadata, expires_at, completed_at, version, created_at, updated_at,
	coalesce(subscription_charge_id,''), coalesce(payment_page_id,''), transfer_plan`

func scanSession(row pgx.Row) (*session, error) {
	var cs session
	var ui, meta, plan []byte
	if err := row.Scan(&cs.ID, &cs.TenantID, &cs.Environment, &cs.Status, &cs.Amount, &cs.Currency, &cs.OrderID, &cs.AllowedMethods,
		&cs.MethodOrder, &cs.CustomerID, &cs.CustomerEnc, &cs.Description, &cs.ReturnURL, &ui, &cs.SecretHash, &cs.PaymentID,
		&cs.PaymentLinkID, &cs.ConnectionID, &meta, &cs.ExpiresAt, &cs.CompletedAt, &cs.Version, &cs.CreatedAt, &cs.UpdatedAt, &cs.ChargeID, &cs.PaymentPageID,
		&plan); err != nil {
		return nil, db.NotFound(err)
	}
	if len(plan) > 0 && string(plan) != "null" {
		_ = json.Unmarshal(plan, &cs.TransferPlan)
	}
	cs.Currency = strings.TrimSpace(cs.Currency)
	_ = json.Unmarshal(ui, &cs.UI)
	_ = json.Unmarshal(meta, &cs.Metadata)
	if cs.Metadata == nil {
		cs.Metadata = map[string]string{}
	}
	return &cs, nil
}

func loadSession(ctx context.Context, tx db.Tx, sc db.Scope, id string, forUpdate bool) (*session, error) {
	q := `SELECT ` + sessionCols + ` FROM checkout_sessions WHERE id = $1 AND tenant_id = $2 AND environment = $3`
	if forUpdate {
		q += ` FOR UPDATE`
	}
	return scanSession(tx.QueryRow(ctx, q, id, sc.TenantID, sc.Environment))
}

func insertSession(ctx context.Context, tx db.Tx, cs *session) error {
	_, err := tx.Exec(ctx, `INSERT INTO checkout_sessions (id, tenant_id, environment, status, amount, currency, order_id, allowed_methods,
		method_order, customer_id, customer_enc, description, return_url, ui, client_secret_hash, payment_link_id, metadata, expires_at,
		created_at, updated_at, connection_id, subscription_charge_id, payment_page_id, transfer_plan)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,''),$11,NULLIF($12,''),NULLIF($13,''),$14,$15,NULLIF($16,''),$17,$18,$19,$19,NULLIF($20,''),NULLIF($21,''),NULLIF($22,''),$23)`,
		cs.ID, cs.TenantID, cs.Environment, cs.Status, cs.Amount, cs.Currency, cs.OrderID, cs.AllowedMethods, cs.MethodOrder,
		cs.CustomerID, cs.CustomerEnc, cs.Description, cs.ReturnURL, mustJSON(cs.UI), cs.SecretHash, cs.PaymentLinkID,
		mustJSON(cs.Metadata), cs.ExpiresAt, cs.CreatedAt, cs.ConnectionID, cs.ChargeID, cs.PaymentPageID, planJSON(cs.TransferPlan))
	return err
}

// saveSession writes the mutable fields and bumps the version (the event sequence).
func saveSession(ctx context.Context, tx db.Tx, cs *session) error {
	cs.Version++
	_, err := tx.Exec(ctx, `UPDATE checkout_sessions SET status=$2, payment_id=NULLIF($3,''), completed_at=$4, version=$5
		WHERE id=$1 AND tenant_id=$6 AND environment=$7`,
		cs.ID, cs.Status, cs.PaymentID, cs.CompletedAt, cs.Version, cs.TenantID, cs.Environment)
	return err
}

// planJSON stores a split plan, NULL without one.
func planJSON(p []payments.PlanItem) any {
	if len(p) == 0 {
		return nil
	}
	return mustJSON(p)
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("checkout: marshal %T: %v", v, err))
	}
	return b
}

// ---------------- client secrets ----------------

// newClientSecret returns cs_<id>_secret_<32 random [0-9A-Za-z]> (≈190 bits of entropy).
func newClientSecret(sessionID string) string {
	return sessionID + secretSep + ids.Random(secretRandomLen)
}

// secretHash is the stored verifier. The secret is high-entropy random, so an unkeyed hash is
// sufficient: a database reader cannot recover or brute-force it.
func secretHash(secret string) []byte {
	h := sha256.New()
	h.Write([]byte("paymesh-checkout-client-secret-v1\x00"))
	h.Write([]byte(secret))
	return h.Sum(nil)
}

// SessionIDFromSecret extracts cs_<id> from a client secret ("" when malformed).
func SessionIDFromSecret(secret string) string {
	id, rest, ok := strings.Cut(secret, secretSep)
	if !ok || !ids.Valid(id, ids.CheckoutSession) || len(rest) != secretRandomLen {
		return ""
	}
	return id
}

// errClientSecret is the uniform authentication failure (no hint about which part failed).
func errClientSecret() *apierr.Error {
	return apierr.New("authentication_failed", "invalid checkout session client secret")
}

// AuthenticateClientSecret verifies a checkout session client secret and returns the checkout
// principal (Kind auth.KindCheckout, scoped to the session's tenant and environment). sessionID
// may be empty, in which case it is taken from the secret; when given it must match. The
// verifier comparison is constant-time and a lookup miss does the same work. Expired and
// completed sessions still authenticate so the browser can show their final state. The API
// middleware calls this for IsPublicAPIPath requests that carry a PayMesh-Client-Secret header
// or client_secret query parameter.
func (s *Service) AuthenticateClientSecret(ctx context.Context, sessionID, secret string) (*auth.Principal, error) {
	id := SessionIDFromSecret(secret)
	if id == "" || (sessionID != "" && sessionID != id) {
		return nil, errClientSecret()
	}
	var tenantID, env, tenantStatus string
	var stored []byte
	err := s.db.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT cs.tenant_id, cs.environment, cs.client_secret_hash, t.status
			FROM checkout_sessions cs JOIN tenants t ON t.id = cs.tenant_id WHERE cs.id = $1`, id).
			Scan(&tenantID, &env, &stored, &tenantStatus)
	})
	want := secretHash(secret)
	if errors.Is(err, pgx.ErrNoRows) {
		subtle.ConstantTimeCompare(want, want)
		return nil, errClientSecret()
	}
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(want, stored) != 1 || tenantStatus != "active" {
		return nil, errClientSecret()
	}
	return &auth.Principal{Kind: auth.KindCheckout, TenantID: tenantID, Environment: env, CheckoutSessionID: id}, nil
}

// ---------------- create ----------------

// CustomerInput is the session's customer object: {id} or prefill details.
type CustomerInput struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Email     string `json:"email,omitempty"`
	Phone     string `json:"phone,omitempty"`
	Reference string `json:"reference,omitempty"`
}

// CreateSessionParams is POST /v1/checkout/sessions (04 §4.4).
type CreateSessionParams struct {
	Amount         int64             `json:"amount"`
	Currency       string            `json:"currency"`
	OrderID        string            `json:"order_id"`
	AllowedMethods []string          `json:"allowed_methods,omitempty"`
	MethodOrder    []string          `json:"method_order,omitempty"`
	Customer       *CustomerInput    `json:"customer,omitempty"`
	ReturnURL      string            `json:"return_url"`
	UI             *UI               `json:"ui,omitempty"`
	ExpiresIn      int               `json:"expires_in,omitempty"`
	Description    string            `json:"description,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	// Transfers splits the session's payment once it is captured (a split plan).
	Transfers []payments.PlanItem `json:"transfers,omitempty"`

	// Internal: sessions created by a payment link (return_url optional).
	paymentLinkID string
	// Internal: the test payment of one connection (return_url optional).
	connectionID string
	// Internal: pays a subscription charge (return_url optional).
	chargeID string
	// Internal: sessions created by a payment page (return_url optional), and what is saved with them.
	paymentPageID string
	withSession   func(ctx context.Context, tx db.Tx, cs *session) error
}

var (
	localeRe = regexp.MustCompile(`^[a-z]{2,3}(-[A-Z]{2})?$`)
	colorRe  = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
)

// validateSession checks and normalises a create request.
func validateSession(p *CreateSessionParams, env string, allowedCurrencies []string) error {
	if err := sdk.ValidateAmount(p.Amount); err != nil || p.Amount <= 0 {
		return apierr.Param("amount_invalid", "amount", "amount must be a positive integer in minor units")
	}
	p.Currency = strings.ToUpper(strings.TrimSpace(p.Currency))
	if !sdk.ValidCurrency(p.Currency) {
		return apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
	}
	if len(allowedCurrencies) > 0 && !slices.ContainsFunc(allowedCurrencies, func(c string) bool { return strings.EqualFold(c, p.Currency) }) {
		return apierr.Param("currency_invalid", "currency", "currency %s is not enabled for this account", p.Currency)
	}
	if p.OrderID == "" || len(p.OrderID) > 64 {
		return apierr.Invalid("order_id", "order_id is required (at most 64 characters)")
	}
	if len(p.Description) > 255 {
		return apierr.Invalid("description", "description must be at most 255 characters")
	}
	if sdk.ContainsPAN(p.OrderID) {
		return apierr.Invalid("order_id", "card numbers must not be sent to PayMesh") // REQ-PCI-001
	}
	if sdk.ContainsPAN(p.Description) {
		return apierr.Invalid("description", "card numbers must not be sent to PayMesh")
	}
	allowed, err := methodList("allowed_methods", p.AllowedMethods)
	if err != nil {
		return err
	}
	if len(allowed) == 0 {
		allowed = slices.Clone(DefaultMethodOrder)
	}
	order, err := methodList("method_order", p.MethodOrder)
	if err != nil {
		return err
	}
	for _, t := range order {
		if !slices.Contains(allowed, t) {
			return apierr.Invalid("method_order", "method_order contains %s, which is not in allowed_methods", t)
		}
	}
	// Complete the order: merchant order first, then the default order for the rest.
	for _, t := range DefaultMethodOrder {
		if slices.Contains(allowed, t) && !slices.Contains(order, t) {
			order = append(order, t)
		}
	}
	p.AllowedMethods, p.MethodOrder = allowed, order
	if p.ReturnURL == "" && p.paymentLinkID == "" && p.connectionID == "" && p.chargeID == "" && p.paymentPageID == "" {
		return apierr.Invalid("return_url", "return_url is required")
	}
	if p.ReturnURL != "" && !payments.ValidURL(p.ReturnURL, env) {
		return apierr.Invalid("return_url", "return_url must be an https URL")
	}
	if p.UI == nil {
		p.UI = &UI{}
	}
	switch p.UI.Mode {
	case "":
		p.UI.Mode = "hosted"
	case "hosted", "embedded":
	default:
		return apierr.Invalid("ui.mode", "ui.mode must be hosted or embedded")
	}
	if p.UI.Locale != "" && !localeRe.MatchString(p.UI.Locale) {
		return apierr.Invalid("ui.locale", "ui.locale must be a language tag such as en-IN")
	}
	if p.UI.Theme != nil {
		if p.UI.Theme.PrimaryColor != "" && !colorRe.MatchString(p.UI.Theme.PrimaryColor) {
			return apierr.Invalid("ui.theme.primary_color", "primary_color must be a #RRGGBB colour")
		}
		if p.UI.Theme.PrimaryColor == "" {
			p.UI.Theme = nil
		}
	}
	switch {
	case p.ExpiresIn == 0:
		p.ExpiresIn = int(defaultSessionTTL / time.Second)
	case p.ExpiresIn < 60 || p.ExpiresIn > 86400:
		return apierr.Invalid("expires_in", "expires_in must be between 60 and 86400 seconds")
	}
	if c := p.Customer; c != nil {
		if c.ID != "" {
			if !ids.Valid(c.ID, ids.Customer) {
				return apierr.Invalid("customer.id", "customer.id must be a cus_ id")
			}
			if c.Name != "" || c.Email != "" || c.Phone != "" || c.Reference != "" {
				return apierr.Invalid("customer", "give either customer.id or customer details, not both")
			}
		}
		cp := customers.Params{}
		if c.Email != "" {
			cp.Email = &c.Email
		}
		if c.Phone != "" {
			cp.Phone = &c.Phone
		}
		if c.Name != "" {
			cp.Name = &c.Name
		}
		if c.Reference != "" {
			cp.Reference = &c.Reference
		}
		if err := cp.Validate(); err != nil {
			if ae, ok := apierr.As(err); ok && ae.Param != "" {
				ae.Param = "customer." + ae.Param
			}
			return err
		}
		if *c == (CustomerInput{}) {
			p.Customer = nil
		}
	}
	return customers.ValidateMetadata(p.Metadata)
}

// methodList validates a list of method types (known, unique).
func methodList(param string, in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, t := range in {
		if !sdk.MethodType(t).Valid() {
			return nil, apierr.Invalid(param, "unknown payment method type %q", t)
		}
		if slices.Contains(out, t) {
			return nil, apierr.Invalid(param, "%s lists %s twice", param, t)
		}
		out = append(out, t)
	}
	return out, nil
}

// SessionObject is the checkout_session representation (IMPLEMENTATION_NOTES §6).
type SessionObject struct {
	ID             string              `json:"id"`
	Object         string              `json:"object"`
	Status         string              `json:"status"`
	Amount         int64               `json:"amount"`
	Currency       string              `json:"currency"`
	OrderID        string              `json:"order_id"`
	AllowedMethods []string            `json:"allowed_methods"`
	MethodOrder    []string            `json:"method_order"`
	URL            string              `json:"url"`
	ClientSecret   string              `json:"client_secret,omitempty"`
	PaymentID      string              `json:"payment_id,omitempty"`
	PaymentLinkID  string              `json:"payment_link_id,omitempty"`
	PaymentPageID  string              `json:"payment_page_id,omitempty"`
	ReturnURL      string              `json:"return_url"`
	UI             UI                  `json:"ui"`
	Description    string              `json:"description,omitempty"`
	Metadata       map[string]string   `json:"metadata"`
	Transfers      []payments.PlanItem `json:"transfers,omitempty"`
	ExpiresAt      stamp.Time          `json:"expires_at"`
	CompletedAt    *stamp.Time         `json:"completed_at,omitempty"`
	CreatedAt      stamp.Time          `json:"created_at"`
	Livemode       bool                `json:"livemode"`
}

// render builds the merchant representation. secret is set only in the create response; the
// stored verifier cannot reproduce it, so later reads return the page URL without it.
func (s *Service) render(cs *session, secret string) SessionObject {
	o := SessionObject{ID: cs.ID, Object: "checkout_session", Status: cs.Status, Amount: cs.Amount, Currency: cs.Currency,
		OrderID: cs.OrderID, AllowedMethods: cs.AllowedMethods, MethodOrder: cs.MethodOrder, URL: s.sessionURL(cs.ID, secret),
		ClientSecret: secret, PaymentID: cs.PaymentID, PaymentLinkID: cs.PaymentLinkID, PaymentPageID: cs.PaymentPageID, ReturnURL: cs.ReturnURL, UI: cs.UI,
		Description: cs.Description, Metadata: cs.Metadata, Transfers: cs.TransferPlan, ExpiresAt: stamp.At(ms(cs.ExpiresAt)), CreatedAt: stamp.At(ms(cs.CreatedAt)),
		Livemode: cs.Environment == "live"}
	if o.UI.Mode == "" {
		o.UI.Mode = "hosted"
	}
	if cs.CompletedAt != nil {
		t := ms(*cs.CompletedAt)
		o.CompletedAt = stamp.Ptr(&t)
	}
	if o.AllowedMethods == nil {
		o.AllowedMethods = []string{}
	}
	if o.MethodOrder == nil {
		o.MethodOrder = []string{}
	}
	return o
}

func (s *Service) sessionURL(id, secret string) string {
	u := s.baseURL + "/checkout/" + id
	if secret != "" {
		u += "?client_secret=" + url.QueryEscape(secret)
	}
	return u
}

func ms(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

// CreateSession creates a checkout session and returns it with its client secret (shown once).
func (s *Service) CreateSession(ctx context.Context, sc db.Scope, p CreateSessionParams) (*SessionObject, error) {
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return nil, err
	}
	if err := validateSession(&p, sc.Environment, t.Settings.AllowedCurrencies); err != nil {
		return nil, err
	}
	// A payment link or page was checked when it was created. A domain removed since must not stop its
	// customers from paying; they just are not sent there afterwards (allowedReturn).
	if p.paymentLinkID == "" && p.paymentPageID == "" {
		if err := payments.CheckReturnDomain(t, p.ReturnURL, sc.Environment); err != nil {
			return nil, err
		}
	}
	// A split plan is checked here; one a payment link, page or subscription passes on was checked when it
	// was set.
	if len(p.Transfers) > 0 && p.paymentLinkID == "" && p.paymentPageID == "" && p.chargeID == "" {
		if p.connectionID != "" {
			return nil, apierr.Invalid("transfers", "this session cannot be split")
		}
		if s.engine.Plans == nil {
			return nil, apierr.Invalid("transfers", "this server does not make transfers")
		}
		if _, err := s.engine.Plans.CheckPlan(ctx, sc, p.Transfers, payments.PlanCheck{Amount: p.Amount, Currency: p.Currency}); err != nil {
			return nil, err
		}
	}
	now := s.now()
	cs := &session{ID: ids.New(ids.CheckoutSession), TenantID: sc.TenantID, Environment: sc.Environment, Status: StatusOpen,
		Amount: p.Amount, Currency: p.Currency, OrderID: p.OrderID, AllowedMethods: p.AllowedMethods, MethodOrder: p.MethodOrder,
		Description: p.Description, ReturnURL: p.ReturnURL, UI: *p.UI, PaymentLinkID: p.paymentLinkID, PaymentPageID: p.paymentPageID, ConnectionID: p.connectionID, ChargeID: p.chargeID, Metadata: p.Metadata,
		ExpiresAt: now.Add(time.Duration(p.ExpiresIn) * time.Second), CreatedAt: now, Version: 1, TransferPlan: p.Transfers}
	if cs.Metadata == nil {
		cs.Metadata = map[string]string{}
	}
	secret := newClientSecret(cs.ID)
	cs.SecretHash = secretHash(secret)
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if cs.ChargeID != "" || t.Settings.OrderIDUniqueOn() {
			if err := checkOrderID(ctx, tx, sc, p.OrderID); err != nil {
				return err
			}
		}
		if c := p.Customer; c != nil {
			if c.ID != "" {
				// FOR SHARE holds off a concurrent erasure until this
				// session row is written, so it cannot link a customer
				// that is anonymised a moment later.
				cu, err := s.engine.Customers.GetForShare(ctx, tx, sc, c.ID)
				if errors.Is(err, customers.ErrNotFound) {
					return apierr.Param("resource_missing", "customer.id", "no such customer: '%s'", c.ID)
				}
				if err != nil {
					return err
				}
				if cu.Anonymised {
					return apierr.Invalid("customer.id", "customer %s was deleted", c.ID)
				}
				cs.CustomerID = c.ID
			} else {
				enc, err := s.vault.EncryptField(ctx, tx, sc, "checkout_sessions", cs.ID, "customer_enc", mustJSON(c))
				if err != nil {
					return err
				}
				cs.CustomerEnc = enc
			}
		}
		if err := insertSession(ctx, tx, cs); err != nil {
			return err
		}
		if p.withSession != nil {
			if err := p.withSession(ctx, tx, cs); err != nil {
				return err
			}
		}
		return idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), cs.ID)
	})
	if err != nil {
		return nil, err
	}
	o := s.render(cs, secret)
	return &o, nil
}

// checkOrderID rejects an order_id already used by an active or successful payment when order
// uniqueness is on (03 §3.4). Order ids whose only payment failed, was cancelled or expired stay
// usable, so a merchant can open a new session for an order whose earlier checkout failed.
func checkOrderID(ctx context.Context, tx db.Tx, sc db.Scope, orderID string) error {
	var paymentID, status string
	err := tx.QueryRow(ctx, `SELECT o.payment_id, coalesce(p.status,'') FROM payment_order_ids o
		LEFT JOIN payments p ON p.id = o.payment_id WHERE o.tenant_id=$1 AND o.environment=$2 AND o.order_id=$3`,
		sc.TenantID, sc.Environment, orderID).Scan(&paymentID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if terminalFailure(status) {
		return nil
	}
	return apierr.Param("order_id_duplicate", "order_id", "order_id %q was already used; use a new order_id for each payment", orderID).
		WithDetails(map[string]any{"payment_id": paymentID})
}

// releaseOrderID frees the order_id reservation held by an earlier checkout payment that
// failed, was cancelled or expired, so the session's next payment can reuse the merchant's
// order_id. The engine enforces uniqueness on create; without this a customer could never
// "try another method" when order uniqueness is on (the default).
func releaseOrderID(ctx context.Context, tx db.Tx, sc db.Scope, orderID string) error {
	_, err := tx.Exec(ctx, `DELETE FROM payment_order_ids o WHERE o.tenant_id=$1 AND o.environment=$2 AND o.order_id=$3
		AND EXISTS (SELECT 1 FROM payments p WHERE p.id = o.payment_id AND p.checkout_session_id IS NOT NULL
			AND p.status IN ('failed','cancelled','expired'))`, sc.TenantID, sc.Environment, orderID)
	return err
}

func terminalFailure(status string) bool {
	switch sm.PaymentStatus(status) {
	case sm.PaymentFailed, sm.PaymentCancelled, sm.PaymentExpired:
		return true
	}
	return false
}

func paymentSuccess(status string) bool {
	return status == string(sm.PaymentSucceeded) || status == string(sm.PaymentAuthorized)
}

// GetSession returns the merchant view of a session.
func (s *Service) GetSession(ctx context.Context, sc db.Scope, id string) (*SessionObject, error) {
	var cs *session
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		cs, err = loadSession(ctx, tx, sc, id, false)
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("checkout_session", id)
	}
	if err != nil {
		return nil, err
	}
	o := s.render(cs, "")
	return &o, nil
}

// ---------------- expiry ----------------

// ExpireSession expires an open session at the merchant's request (POST .../expire). A payment
// that was created but never sent is cancelled first; a payment the customer or provider is
// still working on blocks expiry (409), because its outcome may still be a success.
func (s *Service) ExpireSession(ctx context.Context, sc db.Scope, id string) (*SessionObject, error) {
	cs, err := s.expire(ctx, sc, id, false)
	if err != nil {
		return nil, err
	}
	o := s.render(cs, "")
	return &o, nil
}

// expire implements merchant expiry (auto=false) and the expiry job (auto=true; returns nil
// session when nothing was done).
func (s *Service) expire(ctx context.Context, sc db.Scope, id string, auto bool) (*session, error) {
	unlock, ok, err := s.trySessionLock(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		if auto {
			return nil, nil
		}
		return nil, inProgress()
	}
	defer unlock()
	var cs *session
	err = s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		cs, err = loadSession(ctx, tx, sc, id, false)
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("checkout_session", id)
	}
	if err != nil {
		return nil, err
	}
	switch {
	case cs.Status == StatusExpired && !auto:
		return cs, nil // idempotent
	case cs.Status != StatusOpen:
		if auto {
			return nil, nil
		}
		return nil, apierr.New("checkout_session_closed", "checkout session %s is %s", id, cs.Status)
	case auto && !cs.expiredAt(s.now()):
		return nil, nil
	}
	if cs.PaymentID != "" {
		p, err := s.engine.Get(ctx, sc, cs.PaymentID, payments.Expand{})
		if err != nil {
			return nil, err
		}
		switch {
		case p.Status == string(sm.PaymentCreated):
			// Never sent to a provider: cancelling is local and safe.
			if _, err := s.engine.Cancel(ctx, sc, p.ID, "abandoned"); err != nil {
				if auto {
					s.log.Warn("cannot cancel unsent checkout payment", "checkout_session_id", id, "payment_id", p.ID, "error", err)
					return nil, nil
				}
				return nil, err
			}
		case paymentSuccess(p.Status):
			if auto {
				return nil, nil
			}
			return nil, apierr.New("checkout_session_closed", "the payment of checkout session %s succeeded", id)
		case !terminalFailure(p.Status):
			if auto {
				return nil, nil
			}
			return nil, apierr.Transition("a payment of checkout session %s is in progress (%s); it cannot expire until the payment is final", id, p.Status)
		}
	}
	var out *session
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		cs, err := loadSession(ctx, tx, sc, id, true)
		if err != nil {
			return err
		}
		if cs.Status != StatusOpen {
			out = cs
			return nil
		}
		if err := s.transition(ctx, tx, cs, StatusExpired); err != nil {
			return err
		}
		out = cs
		return nil
	})
	if err != nil {
		return nil, err
	}
	if auto && out.Status != StatusExpired {
		return nil, nil
	}
	return out, nil
}

// transition moves a locked session to a final state, saves it and emits the event.
func (s *Service) transition(ctx context.Context, tx db.Tx, cs *session, to string) error {
	if err := sm.SessionTransition(cs.Status, to); err != nil {
		return apierr.Transition("checkout session %s is %s", cs.ID, cs.Status)
	}
	prev := cs.Status
	cs.Status = to
	if to == StatusComplete {
		now := s.now()
		cs.CompletedAt = &now
	}
	if err := saveSession(ctx, tx, cs); err != nil {
		return err
	}
	typ := EvSessionExpired
	if to == StatusComplete {
		typ = EvSessionCompleted
	} else if to != StatusExpired {
		return nil // cancelled has no event in the catalogue (07 §7.2.4)
	}
	_, err := outbox.Emit(ctx, tx, cs.scope(), outbox.Event{Type: typ, ObjectType: "checkout_session", ObjectID: cs.ID,
		Sequence: int64(cs.Version), Object: s.render(cs, ""), Previous: map[string]any{"status": prev}})
	return err
}

// ExpireDue expires due sessions and payment links (cron checkout.sessions_expire). Sessions
// whose current payment is still in flight are skipped: the payment hook expires them once the
// payment fails, or completes them if it succeeds.
func (s *Service) ExpireDue(ctx context.Context) error {
	now := s.now()
	type due struct {
		sc db.Scope
		id string
	}
	var list []due
	if err := s.expireLinks(ctx, now); err != nil {
		return err
	}
	err := s.db.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT cs.id, cs.tenant_id, cs.environment FROM checkout_sessions cs
			WHERE cs.status = 'open' AND cs.expires_at <= $1
			AND NOT EXISTS (SELECT 1 FROM payments p WHERE p.id = cs.payment_id
				AND p.status IN ('requires_review','requires_customer_action','processing','authorized','succeeded'))
			ORDER BY cs.expires_at LIMIT 200`, now)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d due
			if err := rows.Scan(&d.id, &d.sc.TenantID, &d.sc.Environment); err != nil {
				return err
			}
			list = append(list, d)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	for _, d := range list {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := s.expire(ctx, d.sc, d.id, true); err != nil {
			s.log.Error("checkout session expiry failed", "checkout_session_id", d.id, "error", err)
		}
	}
	return nil
}

func inProgress() *apierr.Error {
	e := apierr.New("idempotency_request_in_progress", "another request for this checkout session is in progress; retry shortly")
	e.RetryAfter = 1
	return e
}
