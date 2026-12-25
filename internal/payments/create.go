package payments

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/outbox"
	sm "github.com/paymesh/paymesh/internal/statemachine"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/tracing"
)

// CustomerParams is the request's customer object: {id} or inline details.
type CustomerParams struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Email     string `json:"email,omitempty"`
	Phone     string `json:"phone,omitempty"`
	Reference string `json:"reference,omitempty"`
}

// ChannelRecurring is the channel of mandate executions; merchants choose among web, app, pos
// and api.
const ChannelRecurring = "recurring"

// CreateParams is a validated create request (04 §4.3.1).
type CreateParams struct {
	Amount              int64
	Currency            string
	OrderID             string
	Method              *sdk.PaymentMethod
	CaptureMethod       sdk.CaptureMethod
	Customer            *CustomerParams
	Description         string
	ReturnURL           string
	CancelURL           string
	Confirm             bool
	Routing             *RoutingOverride
	ExpiresIn           int
	StatementDescriptor string
	Billing             *Address
	Shipping            *Address
	BrowserInfo         *sdk.BrowserInfo
	Mandate             *MandateParams
	SetupFutureUsage    string
	OffSession          bool // the customer is not there; only with a saved method
	Metadata            map[string]string
	Channel             string
	// TransferPlan splits the payment once it is captured; the payment is then captured at the
	// recipients' connection.
	TransferPlan []PlanItem
	// PlanChecked: the plan was checked when it was set, and does not choose the connection (debits of a
	// mandate, and a customer's payment the recipients' connection cannot take); it fails if it does not fit.
	PlanChecked bool

	// Set by the API layer.
	IdempotencyKey string
	ClientIP       string
	IPCountry      string
	// Sandbox scenario override header (test environment only).
	Scenario string

	// Internal callers.
	CheckoutSessionID string
	MandateID         string // mandate execution
	MandateConnection string
	DebitAt           time.Time // mandate execution: scheduled debit
	DebitWindow       time.Duration
	OrderOnce         bool      // refuse a used order_id even when the tenant allows reuse
	ExpiresAt         time.Time // mandate execution: overrides ExpiresIn and the default
	ActorID           string

	anyFrequency bool // mandate execution: not held to one debit per frequency period
}

var (
	vpaRe       = regexp.MustCompile(`^[a-zA-Z0-9._-]{2,256}@[a-zA-Z][a-zA-Z0-9.-]{1,64}$`)
	bankCodeRe  = regexp.MustCompile(`^[A-Z0-9_]{2,20}$`)
	redirectFor = map[sdk.MethodType]bool{sdk.MethodCard: true, sdk.MethodNetbanking: true, sdk.MethodWallet: true,
		sdk.MethodEMI: true, sdk.MethodBNPL: true, sdk.MethodInternationalAPM: true, sdk.MethodPaylater: true}
)

// ValidateMethod checks a payment method object (04 §4.3.2).
func ValidateMethod(m *sdk.PaymentMethod) error {
	if m == nil {
		return nil
	}
	if !m.Type.Valid() {
		return apierr.Invalid("payment_method.type", "unknown payment method type %q", m.Type)
	}
	switch m.Type {
	case sdk.MethodUPI:
		if m.UPI == nil {
			m.UPI = &sdk.UPIMethod{Flow: "intent"}
		}
		switch m.UPI.Flow {
		case "":
			m.UPI.Flow = "intent"
		case "intent", "qr":
		case "collect":
			if m.UPI.VPA == "" {
				return apierr.Invalid("payment_method.upi.vpa", "vpa is required for the collect flow")
			}
		default:
			return apierr.Invalid("payment_method.upi.flow", "flow must be intent, qr or collect")
		}
		if m.UPI.VPA != "" && !vpaRe.MatchString(m.UPI.VPA) {
			return apierr.Param("invalid_request", "payment_method.upi.vpa", "vpa must look like name@handle")
		}
	case sdk.MethodCard:
		if m.Card == nil {
			m.Card = &sdk.CardMethod{ProviderHosted: true}
		}
		if m.Card.Token != "" && !ids.Valid(m.Card.Token, ids.PaymentMethod) {
			return apierr.Invalid("payment_method.card.token", "token must be a pmt_ id")
		}
		if m.Card.Installments != nil && (*m.Card.Installments < 1 || *m.Card.Installments > 60) {
			return apierr.Invalid("payment_method.card.installments", "installments must be 1–60")
		}
	case sdk.MethodNetbanking:
		if m.Netbanking == nil || !bankCodeRe.MatchString(m.Netbanking.BankCode) {
			return apierr.Invalid("payment_method.netbanking.bank_code", "bank_code is required (normalized bank code, 10 §10.4)")
		}
	case sdk.MethodWallet:
		if m.Wallet == nil || m.Wallet.Provider == "" {
			return apierr.Invalid("payment_method.wallet.provider", "wallet.provider is required")
		}
	case sdk.MethodEMI:
		if m.EMI == nil || (m.EMI.Kind != "card" && m.EMI.Kind != "cardless") {
			return apierr.Invalid("payment_method.emi.kind", "emi.kind must be card or cardless")
		}
	case sdk.MethodBNPL:
		if m.BNPL == nil || m.BNPL.Provider == "" {
			return apierr.Invalid("payment_method.bnpl.provider", "bnpl.provider is required")
		}
	case sdk.MethodBankTransfer:
		if m.BankTransfer == nil {
			m.BankTransfer = &sdk.BankTransferMethod{Kind: "virtual_account"}
		}
		switch m.BankTransfer.Kind {
		case "virtual_account", "sepa", "ach":
		default:
			return apierr.Invalid("payment_method.bank_transfer.kind", "kind must be virtual_account, sepa or ach")
		}
	case sdk.MethodInternationalAPM:
		if m.APM == nil || m.APM.Type == "" {
			return apierr.Invalid("payment_method.apm.type", "apm.type is required")
		}
	}
	return nil
}

// ValidURL checks a merchant URL: https, or http for localhost in test.
func ValidURL(raw string, env string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || len(raw) > 2048 {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	h := u.Hostname()
	return u.Scheme == "http" && env == "test" && (h == "localhost" || h == "127.0.0.1" || h == "::1")
}

// CheckReturnDomain refuses a return_url outside the domains the account allows
// (settings.return_url_domains, ASVS V5.1.5). Empty means none was given.
func CheckReturnDomain(t *tenant.Tenant, raw, env string) error {
	if raw == "" || t.Settings.AllowsReturnURL(raw, env) {
		return nil
	}
	return apierr.Invalid("return_url", "the domain of return_url is not in this account's allowed return domains (settings.return_url_domains)")
}

func (e *Engine) validate(p *CreateParams, s db.Scope, t *tenant.Tenant) error {
	if err := sdk.ValidateAmount(p.Amount); err != nil || p.Amount <= 0 {
		return apierr.Param("amount_invalid", "amount", "amount must be a positive integer in minor units")
	}
	// ISO 4217 codes are upper case; "inr" is refused rather than guessed (TST-PAY-005).
	if !sdk.ValidCurrency(p.Currency) {
		return apierr.Param("currency_invalid", "currency", "currency must be an upper-case ISO 4217 code")
	}
	if len(t.Settings.AllowedCurrencies) > 0 && !contains(t.Settings.AllowedCurrencies, p.Currency) {
		return apierr.Param("currency_invalid", "currency", "currency %s is not enabled for this account", p.Currency)
	}
	if p.OrderID == "" || len(p.OrderID) > 64 {
		return apierr.Invalid("order_id", "order_id is required (at most 64 characters)")
	}
	if sdk.ContainsPAN(p.OrderID) || sdk.ContainsPAN(p.Description) {
		return apierr.New("invalid_request", "card numbers must not be sent to PayMesh") // REQ-PCI-001
	}
	if len(p.Description) > 255 {
		return apierr.Invalid("description", "description must be at most 255 characters")
	}
	if len(p.StatementDescriptor) > 22 {
		return apierr.Invalid("statement_descriptor", "statement_descriptor must be at most 22 characters")
	}
	if err := customers.ValidateMetadata(p.Metadata); err != nil {
		return err
	}
	// A mandate debit reuses the mandate's method, validated when the mandate was created; its
	// VPA is not kept (the provider debits against the mandate, with no customer step).
	if p.MandateID == "" {
		if err := ValidateMethod(p.Method); err != nil {
			return err
		}
	}
	switch p.CaptureMethod {
	case "":
		p.CaptureMethod = sdk.CaptureAutomatic
	case sdk.CaptureAutomatic:
	case sdk.CaptureManual:
		if p.Method != nil && p.Method.Type != sdk.MethodCard && p.Method.Type != sdk.MethodWallet {
			return apierr.Param("capability_not_supported", "capture_method", "manual capture is available only for cards and wallets")
		}
	default:
		return apierr.Invalid("capture_method", "capture_method must be automatic or manual")
	}
	if p.ExpiresIn != 0 && (p.ExpiresIn < 60 || p.ExpiresIn > 86400) {
		return apierr.Invalid("expires_in", "expires_in must be between 60 and 86400 seconds")
	}
	if p.ReturnURL != "" && !ValidURL(p.ReturnURL, s.Environment) {
		return apierr.Invalid("return_url", "return_url must be an https URL")
	}
	// The session's return_url was checked when the merchant created the session: a domain removed
	// since must not stop the customer from paying (the hosted page re-checks before it links there).
	if p.CheckoutSessionID == "" {
		if err := CheckReturnDomain(t, p.ReturnURL, s.Environment); err != nil {
			return err
		}
	}
	if p.CancelURL != "" && !ValidURL(p.CancelURL, s.Environment) {
		return apierr.Invalid("cancel_url", "cancel_url must be an https URL")
	}
	if p.Confirm && p.Method != nil && redirectFor[p.Method.Type] && p.ReturnURL == "" && p.CheckoutSessionID == "" && p.MandateID == "" &&
		(p.Method.Card == nil || p.Method.Card.Token == "") {
		return apierr.Invalid("return_url", "return_url is required for %s payments, which can redirect the customer", p.Method.Type)
	}
	switch p.Channel {
	case "", "web", "app", "pos", "api", ChannelRecurring:
	default:
		return apierr.Invalid("channel", "channel must be web, app, pos or api")
	}
	switch p.SetupFutureUsage {
	case "", "on_session", "off_session":
	default:
		return apierr.Invalid("setup_future_usage", "setup_future_usage must be on_session or off_session")
	}
	if p.SetupFutureUsage != "" && p.Method != nil {
		if err := checkSavable(p.Method); err != nil {
			return err
		}
	}
	if p.OffSession && (p.Method == nil || p.Method.Card == nil || p.Method.Card.Token == "") {
		return apierr.Invalid("off_session", "off_session needs a saved payment method (payment_method.card.token)")
	}
	if (p.SetupFutureUsage != "" || p.Mandate != nil) && (p.Customer == nil || (p.Customer.ID == "" && p.Customer.Reference == "")) {
		return apierr.Invalid("customer", "a customer id or reference is required to save a method or set up a mandate")
	}
	if p.Mandate != nil {
		if p.Mandate.AmountRule != "max" && p.Mandate.AmountRule != "fixed" {
			return apierr.Invalid("mandate.amount_rule", "amount_rule must be max or fixed")
		}
		if p.Mandate.MaxAmount <= 0 {
			return apierr.Invalid("mandate.max_amount", "max_amount must be positive")
		}
		if !validFrequency(p.Mandate.Frequency) {
			return apierr.Invalid("mandate.frequency", "frequency must be daily, weekly, monthly, yearly or as_presented")
		}
	}
	if p.Customer != nil {
		cp := customers.Params{}
		if p.Customer.Email != "" {
			cp.Email = &p.Customer.Email
		}
		if p.Customer.Phone != "" {
			cp.Phone = &p.Customer.Phone
		}
		if p.Customer.Name != "" {
			cp.Name = &p.Customer.Name
		}
		if p.Customer.Reference != "" {
			cp.Reference = &p.Customer.Reference
		}
		if err := cp.Validate(); err != nil {
			if ae, ok := apierr.As(err); ok && ae.Param != "" {
				ae.Param = "customer." + ae.Param
			}
			return err
		}
		if p.Customer.ID != "" && !ids.Valid(p.Customer.ID, ids.Customer) {
			return apierr.Invalid("customer.id", "customer.id must be a cus_ id")
		}
	}
	if p.Routing != nil {
		if p.Routing.Test && p.CheckoutSessionID == "" {
			return apierr.Invalid("routing.test", "unknown field: routing.test")
		}
		if p.Routing.ConnectionID != "" && !ids.Valid(p.Routing.ConnectionID, ids.Connection) {
			return apierr.Invalid("routing.connection_id", "routing.connection_id must be a conn_ id")
		}
		if p.Routing.PolicyID != "" && !ids.Valid(p.Routing.PolicyID, ids.RoutingPolicy) {
			return apierr.Invalid("routing.policy_id", "routing.policy_id must be a rtp_ id")
		}
		if len(p.Routing.Exclude) > 20 {
			return apierr.Invalid("routing.exclude", "at most 20 exclusions")
		}
	}
	if p.Scenario != "" && s.Environment != "test" {
		p.Scenario = ""
	}
	return nil
}

func validFrequency(f string) bool {
	switch f {
	case "daily", "weekly", "monthly", "yearly", "as_presented", "quarterly", "half_yearly":
		return true
	}
	return false
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// Create creates a payment and, when confirm is true and a method is given, routes and sends
// the first attempt synchronously. Declines are payment results, not errors.
// tenantActive refuses to start money movement for a suspended account. API keys and sessions of
// a suspended account stop working already; this stops what customers start on hosted pages
// (links, payment pages, checkout sessions, mandate set-ups). Debits of mandates customers
// approved earlier (execution) are scheduled by PayMesh and are not refused here.
func (e *Engine) tenantActive(ctx context.Context, s db.Scope, execution bool) error {
	if e.Tenants == nil || execution {
		return nil
	}
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		return err
	}
	if t.Status != "active" {
		return apierr.New("permission_denied", "this account is suspended and cannot take payments")
	}
	return nil
}

func (e *Engine) Create(ctx context.Context, s db.Scope, p CreateParams) (*Object, error) {
	ctx, span := tracing.Start(ctx, "payments.create", tracing.String(tracing.AttrTenantID, s.TenantID),
		tracing.String(tracing.AttrEnvironment, s.Environment))
	var obj *Object
	err := e.tenantActive(ctx, s, p.MandateID != "")
	if err == nil {
		obj, err = e.create(ctx, s, p)
	}
	if span != nil {
		if p.Method != nil {
			span.SetAttr(tracing.String(tracing.AttrMethodType, string(p.Method.Type)))
		}
		if obj != nil {
			span.SetAttr(tracing.String(tracing.AttrPaymentID, obj.ID), tracing.String(tracing.AttrPaymentStatus, obj.Status))
		}
		endSpan(span, err)
	}
	return obj, err
}

func (e *Engine) create(ctx context.Context, s db.Scope, p CreateParams) (*Object, error) {
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		return nil, err
	}
	if err := e.validate(&p, s, t); err != nil {
		return nil, err
	}
	if err := e.pinPlan(ctx, s, &p); err != nil {
		return nil, err
	}
	now := e.now()
	pay := &Payment{ID: ids.Payment + ids.ULIDAt(now), TenantID: s.TenantID, Environment: s.Environment, OrderID: p.OrderID,
		Amount: p.Amount, Currency: p.Currency, Status: sm.PaymentCreated, CaptureMethod: p.CaptureMethod,
		Method: p.Method, Description: p.Description, StatementDescriptor: p.StatementDescriptor, ReturnURL: p.ReturnURL,
		CancelURL: p.CancelURL, SetupFutureUsage: p.SetupFutureUsage, Channel: p.Channel, Metadata: p.Metadata,
		RoutingOverride: p.Routing, CheckoutSessionID: p.CheckoutSessionID, MandateID: p.MandateID, CreatedAt: now}
	if pay.Metadata == nil {
		pay.Metadata = map[string]string{}
	}
	if p.Scenario != "" {
		pay.Metadata["paymesh_sandbox_scenario"] = p.Scenario
	}
	if p.MandateID != "" {
		debit := now
		if p.DebitAt.After(now) {
			debit = p.DebitAt
		}
		pay.MandateRole, pay.DebitAt = "execution", &debit
	}
	if p.Routing != nil && p.Routing.PolicyID != "" {
		pay.RoutingPolicyID = p.Routing.PolicyID
	}
	pay.ExpiresAt = now.Add(t.Settings.DefaultExpiry(pay.MethodType()))
	if p.ExpiresIn > 0 {
		pay.ExpiresAt = now.Add(time.Duration(p.ExpiresIn) * time.Second)
	}
	if !p.ExpiresAt.IsZero() {
		pay.ExpiresAt = p.ExpiresAt
	}
	d := &Details{OffSession: p.OffSession, Billing: p.Billing, Shipping: p.Shipping, BrowserInfo: p.BrowserInfo, IP: p.ClientIP, IPCountry: p.IPCountry, Mandate: p.Mandate,
		DebitAt: p.DebitAt, DebitWindow: p.DebitWindow, ExpiresIn: p.ExpiresIn}
	if p.Method != nil && p.Method.UPI != nil && p.Method.UPI.VPA != "" {
		d.VPA = strings.ToLower(p.Method.UPI.VPA)
		m := *p.Method
		u := *m.UPI
		u.VPA = ""
		m.UPI = &u
		pay.Method = &m
	}

	err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		if p.MandateID != "" && !p.anyFrequency {
			if err := checkDebitFrequency(ctx, tx, s, p.MandateID, p.OrderID, p.OrderOnce || t.Settings.OrderIDUniqueOn(), *pay.DebitAt); err != nil {
				return err
			}
		}
		if err := e.attachCustomer(ctx, tx, s, pay, d, p.Customer); err != nil {
			return err
		}
		if p.Mandate != nil && p.MandateID == "" {
			// Mandate set up with the first payment (04 §4.8): the mandate is bound to the
			// connection the payment is routed to.
			if err := insertSetupMandate(ctx, tx, pay, p.Mandate, p.ReturnURL); err != nil {
				return err
			}
		}
		if pay.Method != nil && pay.Method.Card != nil && pay.Method.Card.Token != "" {
			tok, err := e.Customers.ResolveTokenForShare(ctx, tx, s, pay.Method.Card.Token)
			if errors.Is(err, customers.ErrNotFound) {
				return apierr.Param("resource_missing", "payment_method.card.token", "no such payment method: '%s'", pay.Method.Card.Token)
			}
			if err != nil {
				return err
			}
			if tok.CustomerID != "" && pay.CustomerID != "" && tok.CustomerID != pay.CustomerID {
				return apierr.Invalid("payment_method.card.token", "the token belongs to another customer")
			}
			pay.TokenID = tok.ID
		}
		if err := e.sealDetails(ctx, tx, pay, d); err != nil {
			return err
		}
		if p.OrderOnce || t.Settings.OrderIDUniqueOn() {
			// ON CONFLICT keeps the transaction usable, so the existing payment can be named
			// (a unique violation would abort it and the lookup would silently fail).
			tag, err := tx.Exec(ctx, `INSERT INTO payment_order_ids (tenant_id, environment, order_id, payment_id) VALUES ($1,$2,$3,$4)
				ON CONFLICT DO NOTHING`, s.TenantID, s.Environment, p.OrderID, pay.ID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				var existing string
				if err := tx.QueryRow(ctx, `SELECT payment_id FROM payment_order_ids WHERE tenant_id=$1 AND environment=$2 AND order_id=$3`,
					s.TenantID, s.Environment, p.OrderID).Scan(&existing); err != nil {
					return err
				}
				return apierr.Param("order_id_duplicate", "order_id", "order_id %q was already used; use a new order_id for each payment", p.OrderID).
					WithDetails(map[string]any{"payment_id": existing})
			}
		}
		if err := insertPayment(ctx, tx, pay); err != nil {
			return err
		}
		if len(p.TransferPlan) > 0 {
			if err := e.Plans.SavePlan(ctx, tx, s, pay.ID, p.TransferPlan); err != nil {
				return err
			}
		}
		if p.IdempotencyKey != "" {
			if err := idempotency.AttachResource(ctx, tx, s, p.IdempotencyKey, pay.ID); err != nil {
				return err
			}
		}
		fresh, err := loadPayment(ctx, tx, s, pay.ID, false)
		if err != nil {
			return err
		}
		obj := e.Render(fresh, maskOrEmpty(d.VPA), nil, nil)
		_, err = outbox.Emit(ctx, tx, s, outbox.Event{Type: sm.EvPaymentCreated, ObjectType: "payment", ObjectID: pay.ID,
			Sequence: int64(fresh.Version), Object: obj})
		return err
	})
	if err != nil {
		return nil, err
	}
	if p.Confirm && pay.Method != nil {
		if err := e.confirm(ctx, s, pay.ID, t); err != nil {
			return nil, err
		}
	}
	return e.Get(ctx, s, pay.ID, Expand{})
}

// insertSetupMandate creates the mandate a setup payment establishes.
func insertSetupMandate(ctx context.Context, tx db.Tx, pay *Payment, mp *MandateParams, returnURL string) error {
	if pay.CustomerID == "" {
		return apierr.Invalid("customer", "a saved customer (id or reference) is required to set up a mandate")
	}
	id := ids.New(ids.Mandate)
	var start, end *time.Time
	if !mp.StartAt.IsZero() {
		start = &mp.StartAt
	}
	if !mp.EndAt.IsZero() {
		end = &mp.EndAt
	}
	method := pay.Method
	if method == nil {
		return apierr.Invalid("payment_method", "a payment method is required to set up a mandate")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO mandates (id, tenant_id, environment, customer_id, connection_id, method_type, method, status,
		amount_rule, max_amount, currency, frequency, start_at, end_at, provider_reference, setup_payment_id, return_url)
		VALUES ($1,$2,$3,$4,'',$5,$6,'created',$7,$8,$9,$10,$11,$12,$1,$13,NULLIF($14,''))`,
		id, pay.TenantID, pay.Environment, pay.CustomerID, string(method.Type), jsonb(method), mp.AmountRule, mp.MaxAmount,
		pay.Currency, mp.Frequency, start, end, pay.ID, returnURL); err != nil {
		return err
	}
	pay.MandateID, pay.MandateRole = id, "setup"
	return nil
}

func maskOrEmpty(v string) string {
	if v == "" {
		return ""
	}
	return sdk.MaskVPA(v)
}

func insertPayment(ctx context.Context, tx db.Tx, p *Payment) error {
	if err := db.Later(ctx, tx, `INSERT INTO payment_index (payment_id, tenant_id, environment, created_at) VALUES ($1,$2,$3,$4)`,
		p.ID, p.TenantID, p.Environment, p.CreatedAt); err != nil {
		return err
	}
	var method, ro any
	if p.Method != nil {
		method = jsonb(p.Method)
	}
	if p.RoutingOverride != nil {
		ro = jsonb(p.RoutingOverride)
	}
	var firstCheck *time.Time // ExpirePayment keeps asking about debits
	if p.MandateRole == "execution" {
		t := minTime(p.ExpiresAt, p.CreatedAt.Add(debitCheck))
		firstCheck = &t
	}
	_, err := tx.Exec(ctx, `INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method,
		method_type, method_options, customer_id, mandate_id, mandate_role, token_id, checkout_session_id, routing_policy_id,
		routing_override, description, statement_descriptor, return_url, cancel_url, setup_future_usage, channel, details_enc,
		expires_at, metadata, created_at, updated_at, next_expiry_check_at, qr_code_id, virtual_account_id, debit_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,''),$10,NULLIF($11,''),NULLIF($12,''),NULLIF($13,''),NULLIF($14,''),NULLIF($15,''),
		NULLIF($16,''),$17,NULLIF($18,''),NULLIF($19,''),NULLIF($20,''),NULLIF($21,''),NULLIF($22,''),NULLIF($23,''),$24,$25,$26,$27,$27,$28,NULLIF($29,''),NULLIF($30,''),$31)`,
		p.ID, p.TenantID, p.Environment, p.OrderID, p.Amount, p.Currency, string(p.Status), string(p.CaptureMethod),
		string(p.MethodType()), method, p.CustomerID, p.MandateID, p.MandateRole, p.TokenID, p.CheckoutSessionID, p.RoutingPolicyID,
		ro, p.Description, p.StatementDescriptor, p.ReturnURL, p.CancelURL, p.SetupFutureUsage, p.Channel, p.DetailsEnc,
		p.ExpiresAt, jsonb(p.Metadata), p.CreatedAt, firstCheck, p.QRCodeID, p.VirtualAccountID, p.DebitAt)
	if err == nil {
		countPaymentCreated(tx, p)
	}
	return err
}

// attachCustomer resolves {id} or inline customer details. Inline details with a reference
// upsert a customer object; without a reference they are kept only (encrypted) on the payment.
func (e *Engine) attachCustomer(ctx context.Context, tx db.Tx, s db.Scope, pay *Payment, d *Details, cp *CustomerParams) error {
	if cp == nil {
		return nil
	}
	if cp.ID != "" {
		// Share lock: a concurrent erasure either waits for this payment (and then erases its
		// copy of the details) or has committed (and the customer is refused below).
		c, err := e.Customers.GetForShare(ctx, tx, s, cp.ID)
		if errors.Is(err, customers.ErrNotFound) {
			return apierr.Param("resource_missing", "customer.id", "no such customer: '%s'", cp.ID)
		}
		if err != nil {
			return err
		}
		if c.Anonymised {
			return apierr.Invalid("customer.id", "customer %s was deleted", cp.ID)
		}
		pay.CustomerID = c.ID
		d.Customer = &sdk.Customer{ID: c.ID, Name: c.Name, Email: c.Email, Phone: c.Phone, Reference: c.Reference}
		return nil
	}
	d.Customer = &sdk.Customer{Name: cp.Name, Email: strings.ToLower(cp.Email), Phone: customers.NormalizePhone(cp.Phone), Reference: cp.Reference}
	if cp.Reference != "" {
		params := customers.Params{Reference: &cp.Reference}
		if cp.Name != "" {
			params.Name = &cp.Name
		}
		if cp.Email != "" {
			params.Email = &cp.Email
		}
		if cp.Phone != "" {
			params.Phone = &cp.Phone
		}
		c, err := e.Customers.Upsert(ctx, tx, s, params)
		if err != nil {
			return err
		}
		pay.CustomerID = c.ID
		d.Customer.ID = c.ID
	}
	return nil
}

// ConfirmParams may add or override the method before routing (04 §4.3.5).
type ConfirmParams struct {
	Method      *sdk.PaymentMethod
	ReturnURL   string
	BrowserInfo *sdk.BrowserInfo
	ClientIP    string
	Scenario    string
}

// Confirm routes a created payment (or changes the method of a payment awaiting customer
// action whose attempts never reached the provider).
func (e *Engine) Confirm(ctx context.Context, s db.Scope, id string, cp ConfirmParams) (*Object, error) {
	ctx, span := tracing.Start(ctx, "payments.confirm", tracing.String(tracing.AttrTenantID, s.TenantID),
		tracing.String(tracing.AttrEnvironment, s.Environment), tracing.String(tracing.AttrPaymentID, id))
	var obj *Object
	err := e.tenantActive(ctx, s, false)
	if err == nil {
		obj, err = e.confirmPayment(ctx, s, id, cp)
	}
	if span != nil && obj != nil {
		span.SetAttr(tracing.String(tracing.AttrPaymentStatus, obj.Status))
	}
	endSpan(span, err)
	return obj, err
}

func (e *Engine) confirmPayment(ctx context.Context, s db.Scope, id string, cp ConfirmParams) (*Object, error) {
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		return nil, err
	}
	if err := ValidateMethod(cp.Method); err != nil {
		return nil, err
	}
	if cp.ReturnURL != "" && !ValidURL(cp.ReturnURL, s.Environment) {
		return nil, apierr.Invalid("return_url", "return_url must be an https URL")
	}
	if err := CheckReturnDomain(t, cp.ReturnURL, s.Environment); err != nil {
		return nil, err
	}
	err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		p, err := loadPayment(ctx, tx, s, id, true)
		if err != nil {
			return err
		}
		switch p.Status {
		case sm.PaymentCreated:
		case sm.PaymentRequiresCustomerAction:
			atts, err := loadAttempts(ctx, tx, s, p.ID)
			if err != nil {
				return err
			}
			for _, a := range atts {
				if a.ReachedProvider != sdk.ReachNo {
					return apierr.Transition("the payment method cannot change after an attempt reached the provider")
				}
			}
		default:
			return apierr.Transition("payment %s cannot be confirmed in status %s", id, p.Status)
		}
		d, err := e.details(ctx, tx, p)
		if err != nil {
			return err
		}
		if p.Status == sm.PaymentCreated {
			atts, err := loadAttempts(ctx, tx, s, p.ID)
			if err != nil {
				return err
			}
			for _, a := range atts {
				if !sm.AttemptTerminal(a.Status) {
					return apierr.Transition("payment %s is being sent to the provider", id)
				}
			}
		}
		if cp.Method != nil {
			if p.SetupFutureUsage != "" {
				if err := checkSavable(cp.Method); err != nil {
					return err
				}
			}
			p.TokenID = ""
			if cp.Method.Card != nil && cp.Method.Card.Token != "" {
				tok, err := e.Customers.ResolveTokenForShare(ctx, tx, s, cp.Method.Card.Token)
				if err != nil {
					return apierr.Param("resource_missing", "payment_method.card.token", "no such payment method: '%s'", cp.Method.Card.Token)
				}
				if tok.CustomerID != "" && p.CustomerID != "" && tok.CustomerID != p.CustomerID {
					return apierr.Invalid("payment_method.card.token", "the token belongs to another customer")
				}
				p.TokenID = tok.ID
			}
			m := *cp.Method
			if m.UPI != nil && m.UPI.VPA != "" {
				d.VPA = strings.ToLower(m.UPI.VPA)
				u := *m.UPI
				u.VPA = ""
				m.UPI = &u
			}
			if p.CaptureMethod == sdk.CaptureManual && m.Type != sdk.MethodCard && m.Type != sdk.MethodWallet {
				return apierr.Param("capability_not_supported", "capture_method", "manual capture is available only for cards and wallets")
			}
			p.Method = &m
			if p.Status == sm.PaymentCreated && d.ExpiresIn == 0 {
				p.ExpiresAt = maxTime(p.ExpiresAt, e.now().Add(t.Settings.DefaultExpiry(m.Type)))
			}
		}
		if p.Method == nil {
			return apierr.Invalid("payment_method", "payment_method is required to confirm")
		}
		if cp.ReturnURL != "" {
			p.ReturnURL = cp.ReturnURL
		}
		if p.ReturnURL == "" && redirectFor[p.Method.Type] && p.CheckoutSessionID == "" && p.TokenID == "" {
			return apierr.Invalid("return_url", "return_url is required for %s payments", p.Method.Type)
		}
		if cp.BrowserInfo != nil {
			d.BrowserInfo = cp.BrowserInfo
		}
		if cp.ClientIP != "" && d.IP == "" {
			d.IP = cp.ClientIP
		}
		if cp.Scenario != "" && s.Environment == "test" {
			p.Metadata["paymesh_sandbox_scenario"] = cp.Scenario
		}
		if err := e.sealDetails(ctx, tx, p, d); err != nil {
			return err
		}
		c := newChange(p)
		return e.commit(ctx, tx, c)
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, apierr.Missing("payment", id)
		}
		return nil, err
	}
	if err := e.confirm(ctx, s, id, t); err != nil {
		return nil, err
	}
	return e.Get(ctx, s, id, Expand{})
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
