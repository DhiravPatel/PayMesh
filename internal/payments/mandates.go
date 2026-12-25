package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/failover"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// Mandate is a mandates row (03 §3.12). A mandate is bound to one connection and never fails
// over (REQ-MDT-001).
type Mandate struct {
	ID                string
	TenantID          string
	Environment       string
	CustomerID        string
	ConnectionID      string
	MethodType        sdk.MethodType
	Method            *sdk.PaymentMethod
	Status            sdk.MandateState
	AmountRule        string
	MaxAmount         int64
	Currency          string
	Frequency         string
	StartAt, EndAt    *time.Time
	ProviderReference string
	ProviderMandateID string
	SetupPaymentID    string
	NextAction        *sdk.NextAction
	ReturnURL         string
	FailureCode       string
	FailureMessage    string
	StatusCheckCount  int
	NextStatusCheckAt *time.Time
	Metadata          map[string]string
	Version           int
	CreatedAt         time.Time
	// ProviderCustomerID is the provider's customer record the mandate belongs to.
	ProviderCustomerID string
	PausedByMerchant   bool
	RevokeRequestedAt  *time.Time // the approval was withdrawn, if there is none yet
	ApproveBy          *time.Time // until then the customer can start the approval again
	UpdatedAt          time.Time

	Provider string // adapter code (join)
}

// Scope of the mandate.
func (m *Mandate) Scope() db.Scope { return db.Scope{TenantID: m.TenantID, Environment: m.Environment} }

const mandateCols = `m.id, m.tenant_id, m.environment, m.customer_id, m.connection_id, m.method_type, m.method, m.status, m.amount_rule,
	m.max_amount, m.currency, m.frequency, m.start_at, m.end_at, m.provider_reference, coalesce(m.provider_mandate_id,''),
	coalesce(m.setup_payment_id,''), m.next_action, coalesce(m.return_url,''), coalesce(m.failure_code,''), coalesce(m.failure_message,''),
	m.status_check_count, m.next_status_check_at, m.metadata, m.version, m.created_at, m.updated_at, coalesce(c.adapter_code,''),
	coalesce(m.provider_customer_id,''), m.paused_by_merchant, m.revoke_requested_at, m.approve_by`

const mandateFrom = ` FROM mandates m LEFT JOIN provider_connections c ON c.id = m.connection_id `

func scanMandate(row interface{ Scan(...any) error }) (*Mandate, error) {
	var m Mandate
	var method, na, meta []byte
	var mt, st string
	err := row.Scan(&m.ID, &m.TenantID, &m.Environment, &m.CustomerID, &m.ConnectionID, &mt, &method, &st, &m.AmountRule,
		&m.MaxAmount, &m.Currency, &m.Frequency, &m.StartAt, &m.EndAt, &m.ProviderReference, &m.ProviderMandateID,
		&m.SetupPaymentID, &na, &m.ReturnURL, &m.FailureCode, &m.FailureMessage, &m.StatusCheckCount, &m.NextStatusCheckAt,
		&meta, &m.Version, &m.CreatedAt, &m.UpdatedAt, &m.Provider, &m.ProviderCustomerID, &m.PausedByMerchant, &m.RevokeRequestedAt, &m.ApproveBy)
	if err != nil {
		return nil, err
	}
	m.MethodType, m.Status = sdk.MethodType(mt), sdk.MandateState(st)
	if len(method) > 0 && string(method) != "{}" && string(method) != "null" {
		m.Method = &sdk.PaymentMethod{}
		if err := json.Unmarshal(method, m.Method); err != nil {
			return nil, err
		}
	}
	if len(na) > 0 && string(na) != "null" {
		m.NextAction = &sdk.NextAction{}
		if err := json.Unmarshal(na, m.NextAction); err != nil {
			return nil, err
		}
	}
	m.Metadata = map[string]string{}
	if len(meta) > 0 {
		if err := json.Unmarshal(meta, &m.Metadata); err != nil {
			return nil, err
		}
	}
	return &m, nil
}

// ErrMandateNotFound is returned for unknown mandate ids.
var ErrMandateNotFound = errors.New("mandate not found")

func loadMandate(ctx context.Context, tx db.Tx, s db.Scope, id string, forUpdate bool) (*Mandate, error) {
	q := `SELECT ` + mandateCols + mandateFrom + ` WHERE m.id=$1 AND m.tenant_id=$2`
	if forUpdate {
		q += ` FOR UPDATE OF m`
	}
	m, err := scanMandate(tx.QueryRow(ctx, q, id, s.TenantID))
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, ErrMandateNotFound
	}
	return m, err
}

func saveMandate(ctx context.Context, tx db.Tx, m *Mandate) error {
	var na any
	if m.NextAction != nil {
		na = jsonb(m.NextAction)
	}
	tag, err := tx.Exec(ctx, `UPDATE mandates SET connection_id=$3, status=$4, provider_mandate_id=NULLIF($5,''), next_action=$6,
		failure_code=NULLIF($7,''), failure_message=NULLIF($8,''), status_check_count=$9, next_status_check_at=$10, provider_customer_id=NULLIF($12,''), paused_by_merchant=$13,
		revoke_requested_at=$14, version=version+1
		WHERE id=$1 AND version=$2 AND tenant_id=$11`,
		m.ID, m.Version, m.ConnectionID, string(m.Status), m.ProviderMandateID, na, m.FailureCode, m.FailureMessage,
		m.StatusCheckCount, m.NextStatusCheckAt, m.TenantID, m.ProviderCustomerID, m.PausedByMerchant, m.RevokeRequestedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("mandate version conflict")
	}
	m.Version++
	return nil
}

// MandateObject is the mandate representation (IMPLEMENTATION_NOTES §2.3).
type MandateObject struct {
	ID                string             `json:"id"`
	Object            string             `json:"object"`
	CustomerID        string             `json:"customer_id"`
	ConnectionID      string             `json:"connection_id,omitempty"`
	Provider          string             `json:"provider,omitempty"`
	Method            *sdk.PaymentMethod `json:"method,omitempty"`
	Status            sdk.MandateState   `json:"status"`
	AmountRule        string             `json:"amount_rule"`
	MaxAmount         int64              `json:"max_amount"`
	Currency          string             `json:"currency"`
	Frequency         string             `json:"frequency"`
	StartAt           *stamp.Time        `json:"start_at,omitempty"`
	EndAt             *stamp.Time        `json:"end_at,omitempty"`
	ProviderMandateID string             `json:"provider_mandate_id,omitempty"`
	SetupPaymentID    string             `json:"setup_payment_id,omitempty"`
	NextAction        *sdk.NextAction    `json:"next_action,omitempty"`
	CheckoutURL       string             `json:"checkout_url,omitempty"` // hosted page where the customer approves
	ApproveBy         *stamp.Time        `json:"approve_by,omitempty"`
	RevokeRequestedAt *stamp.Time        `json:"revoke_requested_at,omitempty"`
	FailureCode       string             `json:"failure_code,omitempty"`
	FailureMessage    string             `json:"failure_message,omitempty"`
	Metadata          map[string]string  `json:"metadata"`
	CreatedAt         stamp.Time         `json:"created_at"`
	UpdatedAt         stamp.Time         `json:"updated_at"`
	Livemode          bool               `json:"livemode"`
}

// mandateObject renders a mandate with the link to its approval page.
func (e *Engine) mandateObject(m *Mandate) MandateObject {
	o := m.Object()
	if m.Status == sdk.MandateRequiresCustomerAction && (m.NextAction != nil || m.ApproveBy != nil) && m.RevokeRequestedAt == nil &&
		m.SetupPaymentID == "" && e.BaseURL != "" {
		o.CheckoutURL = e.mandatePage(m.ID)
	}
	return o
}

func (e *Engine) mandatePage(id string) string {
	return e.BaseURL + "/checkout/mandate/" + id + "?token=" + url.QueryEscape(e.PageToken(id))
}

// Object renders the mandate.
func (m *Mandate) Object() MandateObject {
	meta := m.Metadata
	if meta == nil {
		meta = map[string]string{}
	}
	method := m.Method
	if method == nil && m.MethodType != "" {
		method = &sdk.PaymentMethod{Type: m.MethodType}
	}
	return MandateObject{ID: m.ID, Object: "mandate", CustomerID: m.CustomerID, ConnectionID: m.ConnectionID, Provider: m.Provider,
		Method: method, Status: m.Status, AmountRule: m.AmountRule, MaxAmount: m.MaxAmount, Currency: m.Currency,
		Frequency: m.Frequency, StartAt: stamp.Ptr(m.StartAt), EndAt: stamp.Ptr(m.EndAt), ProviderMandateID: m.ProviderMandateID,
		SetupPaymentID: m.SetupPaymentID, NextAction: m.NextAction, ApproveBy: stamp.Ptr(m.ApproveBy), RevokeRequestedAt: stamp.Ptr(m.RevokeRequestedAt), FailureCode: m.FailureCode, FailureMessage: m.FailureMessage,
		Metadata: meta, CreatedAt: stamp.At(m.CreatedAt), UpdatedAt: stamp.At(m.UpdatedAt), Livemode: m.Environment == "live"}
}

func (e *Engine) emitMandate(ctx context.Context, tx db.Tx, m *Mandate, types ...string) error {
	fresh, err := loadMandate(ctx, tx, m.Scope(), m.ID, false)
	if err != nil {
		return err
	}
	evs := make([]outbox.Event, 0, len(types))
	for _, t := range types {
		if t != "" {
			evs = append(evs, outbox.Event{Type: t, ObjectType: "mandate", ObjectID: m.ID, Sequence: int64(fresh.Version), Object: e.mandateObject(fresh)})
		}
	}
	if len(evs) == 0 {
		return nil
	}
	_, err = outbox.Emit(ctx, tx, m.Scope(), evs...)
	return err
}

// mandatePoll is the inquiry schedule for mandates awaiting the customer or the bank (eNACH
// confirmation can take days).
func mandatePoll(n int) (time.Duration, bool) {
	s := []time.Duration{5 * time.Second, time.Minute, 3 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour,
		3 * time.Hour, 6 * time.Hour, 12 * time.Hour}
	if n < len(s) {
		return s[n], true
	}
	if n < len(s)+7 {
		return 24 * time.Hour, true
	}
	return 0, false
}

func scheduleMandateCheck(m *Mandate, now time.Time, reset bool) {
	if reset {
		m.StatusCheckCount = 0
	}
	m.NextStatusCheckAt = nil
	switch m.Status {
	case sdk.MandateCreated, sdk.MandateRequiresCustomerAction, sdk.MandatePendingConfirmation:
		if m.idle() {
			m.NextStatusCheckAt = m.ApproveBy
			return
		}
		d, ok := mandatePoll(m.StatusCheckCount)
		if !ok && m.ApproveBy != nil && now.Before(m.ApproveBy.Add(approvalGrace)) {
			d, ok = 24*time.Hour, true
		}
		if !ok {
			return
		}
		t := now.Add(d)
		if m.Status == sdk.MandateRequiresCustomerAction && m.ApproveBy != nil && m.ApproveBy.After(now) && t.After(*m.ApproveBy) {
			t = *m.ApproveBy
		}
		m.NextStatusCheckAt = &t
	case sdk.MandateActive, sdk.MandatePaused:
		// Once a day, in case the webhook of a customer's cancellation was lost; sooner while the
		// provider confirms a revocation.
		d := 24 * time.Hour
		if m.RevokeRequestedAt != nil {
			if p, ok := mandatePoll(m.StatusCheckCount); ok {
				d = p
			}
		}
		t := now.Add(d)
		m.NextStatusCheckAt = &t
	}
}

// mandateEnded translates the end of a mandate that never became active: it failed.
func mandateEnded(from sdk.MandateState, obs sdk.MandateObservation) sdk.MandateObservation {
	switch {
	case obs.State == sdk.MandateRevoked && (from == sdk.MandateCreated || from == sdk.MandateRequiresCustomerAction || from == sdk.MandatePendingConfirmation),
		obs.State == sdk.MandateExpired && (from == sdk.MandateCreated || from == sdk.MandatePendingConfirmation):
		if obs.Failure == nil {
			code := sdk.FailCancelled
			if obs.State == sdk.MandateExpired {
				code = sdk.FailExpired
			}
			obs.Failure = sdk.NewFailure(code, "", "the mandate was not set up")
		}
		obs.State = sdk.MandateFailed
	}
	return obs
}

// applyMandate applies a provider observation of a mandate (out-of-table moves are logged
// and ignored, facts are merged).
func (e *Engine) applyMandate(ctx context.Context, tx db.Tx, m *Mandate, obs sdk.MandateObservation) error {
	now := e.now()
	if m.Status == sdk.MandateRequiresCustomerAction && (obs.State == sdk.MandateExpired || obs.State == sdk.MandateFailed || obs.State == sdk.MandateRevoked) &&
		m.ApproveBy != nil && now.Before(*m.ApproveBy) && m.RevokeRequestedAt == nil {
		return e.waitAgain(ctx, tx, m, obs.Failure)
	}
	obs = mandateEnded(m.Status, obs)
	if m.Status == sdk.MandatePaused && m.PausedByMerchant && obs.State == sdk.MandateActive && obs.Source != sdk.SourceManual {
		obs.State = m.Status // the provider does not know about the merchant's pause
	}
	refused := obs.State != "" && obs.State != m.Status && sm.MandateTransition(m.Status, obs.State) != nil
	if !refused || m.final() { // an answer that comes too late must not bring back an old id
		if obs.ProviderMandateID != "" {
			m.ProviderMandateID = obs.ProviderMandateID
		}
		if obs.ProviderCustomerID != "" {
			m.ProviderCustomerID = obs.ProviderCustomerID
		}
	}
	if obs.NextAction != nil && !refused && !m.final() {
		m.NextAction = obs.NextAction
	}
	if obs.State == "" || obs.State == m.Status {
		if obs.State == m.Status {
			scheduleMandateCheck(m, now, false)
		}
		return saveMandate(ctx, tx, m)
	}
	if refused {
		e.Log.Warn("mandate observation ignored", "mandate_id", m.ID, "from", m.Status, "to", obs.State, "source", obs.Source)
		scheduleMandateCheck(m, now, false)
		if err := saveMandate(ctx, tx, m); err != nil {
			return err
		}
		if (m.Status == sdk.MandateFailed || m.Status == sdk.MandateExpired) && (obs.State == sdk.MandateActive || obs.State == sdk.MandatePaused) && obs.Source != sdk.SourceManual {
			return e.revokeAgain(ctx, tx, m) // approved after PayMesh gave up: nobody would ever use it
		}
		return nil
	}
	m.Status = obs.State
	m.PausedByMerchant = m.Status == sdk.MandatePaused && obs.Source == sdk.SourceManual
	if m.Status != sdk.MandateRequiresCustomerAction {
		m.NextAction = nil
	}
	if m.Status == sdk.MandateFailed && obs.Failure != nil {
		m.FailureCode, m.FailureMessage = string(obs.Failure.Code), obs.Failure.Message
	}
	scheduleMandateCheck(m, now, true)
	if m.Status == sdk.MandateActive {
		m.FailureCode, m.FailureMessage = "", "" // of an earlier try
	}
	if err := saveMandate(ctx, tx, m); err != nil {
		return err
	}
	if (m.Status == sdk.MandateActive || m.Status == sdk.MandatePaused) && m.RevokeRequestedAt != nil { // approved after it was withdrawn
		if err := e.revokeAgain(ctx, tx, m); err != nil {
			return err
		}
	}
	if e.MandateHook != nil {
		if err := e.MandateHook(ctx, tx, m); err != nil {
			return err
		}
	}
	return e.emitMandate(ctx, tx, m, sm.MandateEvent(m.Status))
}

// onSetupPayment keeps a mandate set up through its first payment in step with the payment
// (called from commit on every status change of a setup payment).
func (e *Engine) onSetupPayment(ctx context.Context, tx db.Tx, p *Payment) error {
	m, err := loadMandate(ctx, tx, p.Scope(), p.MandateID, true)
	if errors.Is(err, ErrMandateNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	obs := sdk.MandateObservation{Source: sdk.SourceSyncResponse}
	switch p.Status {
	case sm.PaymentRequiresCustomerAction:
		obs.State, obs.NextAction = sdk.MandateRequiresCustomerAction, p.NextAction
	case sm.PaymentSucceeded, sm.PaymentAuthorized:
		// The customer approved; the provider confirms the mandate (webhook or inquiry).
		obs.State = sdk.MandatePendingConfirmation
	case sm.PaymentFailed, sm.PaymentExpired, sm.PaymentCancelled:
		obs.State = sdk.MandateFailed
		code := p.FailureCode
		if code == "" {
			code = string(sdk.FailCancelled)
		}
		obs.Failure = sdk.NewFailure(sdk.FailureCode(code), "", "the mandate setup payment did not succeed")
	default:
		return nil
	}
	if m.Status == obs.State || sm.MandateTransition(m.Status, obs.State) != nil {
		return nil
	}
	if err := e.applyMandate(ctx, tx, m, obs); err != nil {
		return err
	}
	if m.Status == sdk.MandatePendingConfirmation {
		t := e.now().Add(5 * time.Second)
		m.NextStatusCheckAt = &t
		return saveMandate(ctx, tx, m)
	}
	return nil
}

// CreateMandateParams is a standalone mandate request (04 §4.8).
type CreateMandateParams struct {
	CustomerID   string
	ConnectionID string // optional: pin the connection
	Method       sdk.PaymentMethod
	AmountRule   string
	MaxAmount    int64
	Currency     string
	Frequency    string
	StartAt      *time.Time
	EndAt        *time.Time
	FirstPayment *int64
	ReturnURL    string
	ApproveBy    *time.Time // default: 7 days
	Metadata     map[string]string
	// OnCreate, when set, runs in the transaction that creates the mandate.
	OnCreate func(ctx context.Context, tx db.Tx, m *Mandate, caps *sdk.MandateCaps) error
}

func (p *CreateMandateParams) validate(env string, now time.Time) error {
	if !ids.Valid(p.CustomerID, ids.Customer) {
		return apierr.Invalid("customer_id", "customer_id must be a cus_ id")
	}
	if err := ValidateMethod(&p.Method); err != nil {
		return err
	}
	if p.AmountRule != "max" && p.AmountRule != "fixed" {
		return apierr.Invalid("amount_rule", "amount_rule must be max or fixed")
	}
	if err := sdk.ValidateAmount(p.MaxAmount); err != nil || p.MaxAmount <= 0 {
		return apierr.Invalid("max_amount", "max_amount must be a positive integer in minor units")
	}
	p.Currency = strings.ToUpper(p.Currency)
	if !sdk.ValidCurrency(p.Currency) {
		return apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
	}
	if !validFrequency(p.Frequency) {
		return apierr.Invalid("frequency", "frequency must be daily, weekly, monthly, quarterly, half_yearly, yearly or as_presented")
	}
	if p.StartAt != nil && p.EndAt != nil && !p.EndAt.After(*p.StartAt) {
		return apierr.Invalid("end_at", "end_at must be after start_at")
	}
	if p.ApproveBy == nil {
		t := now.Add(defaultApproval)
		p.ApproveBy = &t
	} else if !p.ApproveBy.After(now) || p.ApproveBy.After(now.Add(MaxApproval+time.Minute)) {
		return apierr.Invalid("approve_by", "approve_by must be in the next 30 days")
	}
	if p.EndAt != nil && p.EndAt.Before(*p.ApproveBy) {
		p.ApproveBy = p.EndAt
	}
	if p.FirstPayment != nil && (*p.FirstPayment <= 0 || *p.FirstPayment > p.MaxAmount) {
		return apierr.Invalid("first_payment.amount", "first_payment.amount must be positive and at most max_amount")
	}
	if p.ReturnURL != "" && !ValidURL(p.ReturnURL, env) {
		return apierr.Invalid("return_url", "return_url must be an https URL")
	}
	if p.ConnectionID != "" && !ids.Valid(p.ConnectionID, ids.Connection) {
		return apierr.Invalid("connection_id", "connection_id must be a conn_ id")
	}
	return customers.ValidateMetadata(p.Metadata)
}

// mandateConnection selects the connection a new mandate is bound to: the pinned one, or the
// first active connection (routing order) whose adapter supports mandates for the method and
// currency.
func (e *Engine) mandateConnection(ctx context.Context, tx db.Tx, s db.Scope, p *CreateMandateParams) (*registry.Conn, sdk.Capabilities, error) {
	ok := func(c *registry.Conn) (sdk.Capabilities, bool) {
		if c.Status != "active" || c.Adapter == nil || !contains(c.Currencies, p.Currency) {
			return sdk.Capabilities{}, false
		}
		if _, enabled := c.EnabledMethods[p.Method.Type]; !enabled {
			return sdk.Capabilities{}, false
		}
		if _, isMP := sdk.Optional[sdk.MandateProvider](c.Adapter.Provider); !isMP {
			return sdk.Capabilities{}, false
		}
		caps, err := e.Registry.Capabilities(ctx, c)
		if err != nil || caps.Mandates == nil {
			return sdk.Capabilities{}, false
		}
		// Live mode needs allow_experimental for adapters not proven on a test account, as routing does.
		if s.Environment == "live" && !c.AllowExperimental {
			if mc, _ := caps.SupportsMethod(p.Method.Type, ""); !mc.Verified.AtLeast(sdk.MaturityTestAccountVerified) {
				return sdk.Capabilities{}, false
			}
		}
		mc, t := caps.Mandates, p.Method.Type
		allows := func(list []string, v string) bool { return len(list) == 0 || slices.Contains(list, v) }
		return caps, slices.Contains(mc.Methods, t) && allows(mc.Flows[t], p.Method.Flow()) && allows(mc.Currencies[t], p.Currency) &&
			allows(mc.Frequencies[t], p.Frequency) && (p.FirstPayment == nil || mc.FirstPayment) &&
			(mc.MaxAmount[p.Currency] == 0 || p.MaxAmount <= mc.MaxAmount[p.Currency])
	}
	if p.ConnectionID != "" {
		c, err := e.Registry.Get(ctx, s, p.ConnectionID)
		if err != nil {
			return nil, sdk.Capabilities{}, apierr.Missing("provider_connection", p.ConnectionID)
		}
		caps, good := ok(c)
		if !good {
			return nil, sdk.Capabilities{}, apierr.New("capability_not_supported",
				"connection %s cannot set up this mandate: check its status and methods, the currency, max_amount, the frequency (%s) and first_payment", c.ID, p.Frequency)
		}
		return c, caps, nil
	}
	conns, err := e.Registry.ListScope(ctx, tx, s)
	if err != nil {
		return nil, sdk.Capabilities{}, err
	}
	var best *registry.Conn
	var bestCaps sdk.Capabilities
	for _, c := range conns {
		if string(c.Environment) != s.Environment {
			continue
		}
		caps, good := ok(c)
		if !good {
			continue
		}
		if best == nil || c.RoutingOrder < best.RoutingOrder {
			best, bestCaps = c, caps
		}
	}
	if best == nil {
		return nil, sdk.Capabilities{}, apierr.New("routing_no_eligible_provider",
			"no active connection can set up a %s %s mandate in %s with these options", p.Frequency, p.Method.Type, p.Currency)
	}
	return best, bestCaps, nil
}

// CreateMandate sets up a mandate with the provider (POST /v1/mandates).
func (e *Engine) CreateMandate(ctx context.Context, s db.Scope, p CreateMandateParams) (*MandateObject, error) {
	if err := p.validate(s.Environment, e.now()); err != nil {
		return nil, err
	}
	if err := e.tenantActive(ctx, s, false); err != nil {
		return nil, err
	}
	if p.ReturnURL != "" {
		t, err := e.Tenants.Get(ctx, s.TenantID)
		if err != nil {
			return nil, err
		}
		if err := CheckReturnDomain(t, p.ReturnURL, s.Environment); err != nil {
			return nil, err
		}
	}
	var opID, mandateID string
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		// FOR SHARE: an erasure running at the same time waits for this
		// mandate row, then scrubs it with the customer's other mandates.
		cu, err := e.Customers.GetForShare(ctx, tx, s, p.CustomerID)
		if err != nil {
			if errors.Is(err, customers.ErrNotFound) {
				return apierr.Missing("customer", p.CustomerID)
			}
			return err
		}
		if cu.Anonymised {
			return apierr.Invalid("customer_id", "customer %s was deleted", p.CustomerID)
		}
		conn, caps, err := e.mandateConnection(ctx, tx, s, &p)
		if err != nil {
			return err
		}
		if caps.Mandates.NeedsContact && (cu.Email == "" || cu.Phone == "") {
			return apierr.Invalid("customer_id", "%s mandates need a customer with an e-mail address and a phone number", conn.AdapterCode)
		}
		mandateID = ids.New(ids.Mandate)
		method := p.Method
		if method.UPI != nil && method.UPI.VPA != "" {
			// The VPA travels in the encrypted operation payload, not the mandate row.
			u := *method.UPI
			u.VPA = ""
			method.UPI = &u
		}
		if _, err := tx.Exec(ctx, `INSERT INTO mandates (id, tenant_id, environment, customer_id, connection_id, method_type, method, status,
			amount_rule, max_amount, currency, frequency, start_at, end_at, provider_reference, return_url, metadata, approve_by)
			VALUES ($1,$2,$3,$4,$5,$6,$7,'created',$8,$9,$10,$11,$12,$13,$14,NULLIF($15,''),$16,$17)`,
			mandateID, s.TenantID, s.Environment, p.CustomerID, conn.ID, string(p.Method.Type), jsonb(method), p.AmountRule,
			p.MaxAmount, p.Currency, p.Frequency, p.StartAt, p.EndAt, ProviderReference(mandateID, caps.Payment), p.ReturnURL,
			jsonb(nonNilMap(p.Metadata)), p.ApproveBy); err != nil {
			return err
		}
		payload, _ := json.Marshal(mandatePayload{VPA: vpaOf(p.Method), FirstPayment: p.FirstPayment})
		m, err := loadMandate(ctx, tx, s, mandateID, false)
		if err != nil {
			return err
		}
		if opID, err = e.setupOp(ctx, tx, m, caps, payload); err != nil {
			return err
		}
		if p.OnCreate == nil {
			return idempotency.AttachResource(ctx, tx, s, idempotency.Key(ctx), m.ID)
		}
		return p.OnCreate(ctx, tx, m, caps.Mandates)
	})
	if err != nil {
		return nil, err
	}
	if err := e.sendMandateOp(ctx, s, opID); err != nil {
		return nil, err
	}
	return e.GetMandate(ctx, s, mandateID)
}

// mandatePayload is the encrypted part of a mandate_create operation.
type mandatePayload struct {
	VPA          string `json:"vpa,omitempty"`
	FirstPayment *int64 `json:"first_payment,omitempty"`
}

func vpaOf(m sdk.PaymentMethod) string {
	if m.UPI != nil {
		return strings.ToLower(m.UPI.VPA)
	}
	return ""
}

// sendMandateOp sends a pending mandate_create / mandate_revoke operation and applies the
// result. Merchant-facing rejections are returned after the outcome is committed.
func (e *Engine) sendMandateOp(ctx context.Context, s db.Scope, opID string) error {
	ctx = context.WithoutCancel(ctx)
	var conn *registry.Conn
	var create *sdk.CreateMandateRequest
	var ref sdk.MandateRef
	var kind, mandateID string
	uncertain, again := false, false
	deadline := e.CreateDeadline
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		op, err := loadOp(ctx, tx, s, opID)
		if err != nil {
			return err
		}
		if op.Status != opPending {
			return nil
		}
		m, err := loadMandate(ctx, tx, s, op.TargetID, true)
		if err != nil {
			return err
		}
		c, err := e.Registry.Get(ctx, s, m.ConnectionID)
		if err != nil {
			return err
		}
		if c.Adapter == nil {
			return fmt.Errorf("adapter %q is not available", c.AdapterCode)
		}
		if mf := c.Adapter.Manifest; mf != nil {
			deadline = mf.Deadline(op.Kind, deadline)
		}
		now := e.now()
		ref = m.ref()
		if op.Kind == opMandateCreate {
			if m.Status != sdk.MandateCreated && !m.renewable(now) {
				return finishOp(ctx, tx, op, opFailed, sdk.ReachNo, "mandate no longer awaiting setup", nil, now)
			}
			var pl mandatePayload
			if op.PayloadEnc != nil {
				b, err := e.Vault.DecryptField(ctx, tx, s, "operations", op.ID, "payload_enc", op.PayloadEnc)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(b, &pl); err != nil {
					return err
				}
			}
			cu, err := e.Customers.Get(ctx, tx, s, m.CustomerID)
			if err != nil {
				return err
			}
			method := sdk.PaymentMethod{Type: m.MethodType}
			if m.Method != nil {
				method = *m.Method
			}
			if method.UPI != nil {
				u := *method.UPI
				u.VPA = pl.VPA
				method.UPI = &u
			}
			req := &sdk.CreateMandateRequest{OperationID: op.ID, MandateID: m.ID, ProviderReference: m.ProviderReference,
				IdempotencyKey: op.IdempotencyKey, Customer: &sdk.Customer{ID: cu.ID, Name: cu.Name, Email: cu.Email, Phone: cu.Phone},
				Method: method, AmountRule: m.AmountRule, MaxAmount: sdk.Money{Amount: m.MaxAmount, Currency: m.Currency},
				Frequency: m.Frequency, ReturnURL: e.MandateReturnLink(m.ID, m.ApproveBy), NotifyURL: e.Registry.NotifyURL(c), Deadline: now.Add(deadline)}
			if m.StartAt != nil {
				req.StartAt = *m.StartAt
			}
			if m.EndAt != nil {
				req.EndAt = *m.EndAt
			}
			if pl.FirstPayment != nil {
				req.FirstPayment = &sdk.Money{Amount: *pl.FirstPayment, Currency: m.Currency}
			}
			create = req
		}
		uncertain = op.uncertain()
		if err := markSent(ctx, tx, op, now); err != nil {
			return err
		}
		conn, kind, mandateID, again = c, op.Kind, m.ID, m.Status == sdk.MandateRequiresCustomerAction
		return nil
	})
	if err != nil || conn == nil {
		return err
	}
	mp, isMP := sdk.Optional[sdk.MandateProvider](conn.Adapter.Provider)
	var obs sdk.MandateObservation
	var callErr error
	callOp := "create_mandate"
	if kind == opMandateRevoke {
		callOp = "revoke_mandate"
	}
	sctx, call := startAdapterCall(ctx, conn, callOp)
	if !isMP {
		callErr = &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo}
	} else {
		cctx, cancel := context.WithTimeout(sctx, deadline)
		sc := e.Registry.SDKConn(conn)
		if kind == opMandateCreate {
			obs, callErr = mp.CreateMandate(cctx, sc, *create)
		} else {
			obs, callErr = mp.RevokeMandate(cctx, sc, ref)
		}
		cancel()
	}
	call.end(callErr)
	if obs.Source == "" {
		obs.Source = sdk.SourceSyncResponse
	}
	var result error
	err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		op, err := loadOp(ctx, tx, s, opID)
		if err != nil {
			return err
		}
		m, err := loadMandate(ctx, tx, s, mandateID, true)
		if err != nil {
			return err
		}
		now := e.now()
		if kind == opMandateCreate && m.ProviderReference != ref.ProviderReference {
			// A newer set-up has replaced this one.
			return finishOp(ctx, tx, op, opFailed, sdk.ReachMaybe, "replaced", nil, now)
		}
		if callErr == nil {
			if err := finishOp(ctx, tx, op, opSucceeded, sdk.ReachYes, "", opResult{State: string(obs.State)}, now); err != nil {
				return err
			}
			if obs.State == "" && kind == opMandateCreate {
				obs.State = sdk.MandateRequiresCustomerAction
			}
			if kind == opMandateRevoke && obs.State != sdk.MandateRevoked {
				scheduleMandateCheck(m, now, true) // accepted; the provider confirms it later
			}
			return e.applyMandate(ctx, tx, m, obs)
		}
		ae := sdk.AsAdapterError(callErr)
		res := failover.Result{State: sdk.AttemptUnknown, Reach: sdk.ReachMaybe, Err: ae}
		if ae.Definitive() {
			res = failover.Result{State: sdk.AttemptFailed, Reach: ae.ReachedProvider, Err: ae, Failure: definitive(ae)}
		}
		if uncertain {
			res = failover.AfterUncertainSend(res)
		}
		caps, _ := e.Registry.Capabilities(ctx, conn)
		fop := failover.OpMandateCreate
		if kind == opMandateRevoke {
			fop = failover.OpMandateRevoke
		}
		d := failover.Decide(failover.Input{Operation: fop, Result: res, Idempotency: caps.Idempotency.Mandate,
			SameOpRetries: max(0, op.Attempts-1), PreSendRetries: max(0, op.Attempts-1)})
		if ae.Class == sdk.ErrUnsupported {
			d = failover.Decision{Outcome: failover.NoFailover, Failure: sdk.NewFailure(sdk.FailProviderConfiguration, "", "not supported")}
		}
		switch d.Outcome {
		case failover.RetrySameConnection, failover.RetrySameOperation:
			if err := finishOp(ctx, tx, op, opPending, res.Reach, errString(callErr), opResult{ErrorClass: errClass(callErr)}, now); err != nil {
				return err
			}
			return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobMandateSend, TenantID: s.TenantID, Environment: s.Environment,
				Payload: map[string]string{"operation_id": op.ID}, RunAt: now.Add(d.Backoff), UniqueKey: "mandate.send:" + op.ID})
		case failover.NoFailover:
			if err := finishOp(ctx, tx, op, opFailed, res.Reach, errString(callErr), opResult{ErrorClass: errClass(callErr)}, now); err != nil {
				return err
			}
			if kind == opMandateRevoke {
				if ae.Class == sdk.ErrUnsupported {
					m.RevokeRequestedAt = nil
					if err := saveMandate(ctx, tx, m); err != nil {
						return err
					}
					result = apierr.New("capability_not_supported", "connection %s does not support revoking mandates", conn.ID)
				} else {
					result = apierr.New("provider_rejected", "the provider rejected the revocation; PayMesh takes no more debits and tries again")
				}
				return nil
			}
			f := d.Failure
			if f == nil {
				f = res.Failure
			}
			return e.applyMandate(ctx, tx, m, sdk.MandateObservation{State: sdk.MandateFailed, Failure: f, Source: sdk.SourceSyncResponse})
		default: // unknown: resolved by inquiry
			if err := finishOp(ctx, tx, op, opUnknown, sdk.ReachMaybe, errString(callErr), opResult{ErrorClass: errClass(callErr)}, now); err != nil {
				return err
			}
			if kind == opMandateRevoke {
				scheduleMandateCheck(m, now, false) // the check sends it again (revokeAgain), ever more slowly
				return saveMandate(ctx, tx, m)
			}
			if again {
				m.FailureCode, m.FailureMessage = string(sdk.FailProviderUnavailable), "the provider did not answer"
				return saveMandate(ctx, tx, m) // the customer can start again
			}
			t := now.Add(5 * time.Second)
			m.NextStatusCheckAt, m.StatusCheckCount = &t, 0
			return saveMandate(ctx, tx, m)
		}
	})
	if err != nil {
		return err
	}
	return result
}

// RetryMandateOp resends a mandate operation (job mandate.send).
func (e *Engine) RetryMandateOp(ctx context.Context, s db.Scope, opID string) error {
	err := e.sendMandateOp(ctx, s, opID)
	if _, ok := apierr.As(err); ok {
		return nil // a merchant-facing rejection is a final outcome, already recorded
	}
	return err
}

// GetMandate returns a mandate.
func (e *Engine) GetMandate(ctx context.Context, s db.Scope, id string) (*MandateObject, error) {
	var out MandateObject
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		m, err := loadMandate(ctx, tx, s, id, false)
		if err != nil {
			return err
		}
		out = e.mandateObject(m)
		return nil
	})
	if errors.Is(err, ErrMandateNotFound) {
		return nil, apierr.Missing("mandate", id)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// MandateFilter filters mandate lists.
type MandateFilter struct {
	CustomerID    string
	Status        []string
	ConnectionID  string
	Limit         int
	StartingAfter string
	EndingBefore  string
}

// ListMandates lists mandates newest first (keyset pagination).
func (e *Engine) ListMandates(ctx context.Context, s db.Scope, f MandateFilter) ([]MandateObject, bool, error) {
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var out []MandateObject
	more := false
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		q := `SELECT ` + mandateCols + mandateFrom + ` WHERE m.tenant_id=$1 AND m.environment=$2`
		args := []any{s.TenantID, s.Environment}
		add := func(cond string, v any) {
			args = append(args, v)
			q += fmt.Sprintf(" AND "+cond, len(args))
		}
		if f.CustomerID != "" {
			add("m.customer_id=$%d", f.CustomerID)
		}
		if f.ConnectionID != "" {
			add("m.connection_id=$%d", f.ConnectionID)
		}
		if len(f.Status) > 0 {
			add("m.status = ANY($%d)", f.Status)
		}
		order := " ORDER BY m.created_at DESC, m.id DESC"
		reverse := false
		switch {
		case f.StartingAfter != "":
			add("(m.created_at, m.id) < (SELECT created_at, id FROM mandates WHERE id=$%d)", f.StartingAfter)
		case f.EndingBefore != "":
			add("(m.created_at, m.id) > (SELECT created_at, id FROM mandates WHERE id=$%d)", f.EndingBefore)
			order, reverse = " ORDER BY m.created_at ASC, m.id ASC", true
		}
		args = append(args, limit+1)
		q += order + fmt.Sprintf(" LIMIT $%d", len(args))
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			m, err := scanMandate(rows)
			if err != nil {
				return err
			}
			out = append(out, e.mandateObject(m))
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out) > limit {
			out, more = out[:limit], true
		}
		if reverse {
			for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
				out[i], out[j] = out[j], out[i]
			}
		}
		return nil
	})
	return out, more, err
}

// PauseMandate / ResumeMandate pause executions. The adapter contract has no pause call, so
// pausing is enforced by PayMesh: a paused mandate accepts no executions (IMPLEMENTATION_NOTES
// §10). Customer-initiated pauses arrive as provider observations.
func (e *Engine) PauseMandate(ctx context.Context, s db.Scope, id string) (*MandateObject, error) {
	return e.localMandateMove(ctx, s, id, sdk.MandatePaused)
}

// ResumeMandate resumes a paused mandate.
func (e *Engine) ResumeMandate(ctx context.Context, s db.Scope, id string) (*MandateObject, error) {
	return e.localMandateMove(ctx, s, id, sdk.MandateActive)
}

func (e *Engine) localMandateMove(ctx context.Context, s db.Scope, id string, to sdk.MandateState) (*MandateObject, error) {
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		m, err := loadMandate(ctx, tx, s, id, true)
		if err != nil {
			return err
		}
		if to == sdk.MandateActive && m.Status != sdk.MandatePaused {
			return apierr.Transition("mandate %s is %s; only paused mandates can be resumed", id, m.Status)
		}
		if to == sdk.MandateActive && !m.PausedByMerchant {
			return apierr.Transition("mandate %s was paused by the customer or their bank; only they can resume it", id)
		}
		if err := sm.MandateTransition(m.Status, to); err != nil {
			return apierr.Transition("mandate %s cannot move from %s to %s", id, m.Status, to)
		}
		if err := e.applyMandate(ctx, tx, m, sdk.MandateObservation{State: to, Source: sdk.SourceManual}); err != nil || to != sdk.MandateActive {
			return err
		}
		// The customer may have paused or cancelled it in the meantime: ask now, not tomorrow.
		soon := e.now().Add(5 * time.Second)
		m.NextStatusCheckAt = &soon
		return saveMandate(ctx, tx, m)
	})
	if errors.Is(err, ErrMandateNotFound) {
		return nil, apierr.Missing("mandate", id)
	}
	if err != nil {
		return nil, err
	}
	return e.GetMandate(ctx, s, id)
}

// revokeOp records a revocation that is sent next.
func (e *Engine) revokeOp(ctx context.Context, tx db.Tx, m *Mandate) (*Operation, error) {
	conn, err := e.Registry.Get(ctx, m.Scope(), m.ConnectionID)
	if err != nil {
		return nil, err
	}
	caps, _ := e.Registry.Capabilities(ctx, conn)
	return insertOp(ctx, tx, m.Scope(), opMandateRevoke, m.ID, "", conn.ID, caps.Idempotency.Mandate, caps.Idempotency.KeyMaxLen,
		requestHash(opMandateRevoke, m.ID), nil)
}

// RevokeMandate revokes an active or paused mandate at the provider, or withdraws the approval.
func (e *Engine) RevokeMandate(ctx context.Context, s db.Scope, id string) (*MandateObject, error) {
	var opID string
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		m, err := loadMandate(ctx, tx, s, id, true)
		if err != nil {
			return err
		}
		if m.Status == sdk.MandateRevoked {
			return nil
		}
		if m.waiting() && m.SetupPaymentID == "" {
			return e.withdraw(ctx, tx, m)
		}
		if err := sm.MandateTransition(m.Status, sdk.MandateRevoked); err != nil {
			return apierr.Transition("mandate %s is %s and cannot be revoked", id, m.Status)
		}
		if prev, err := latestOp(ctx, tx, s, m.ID, opMandateRevoke); err != nil {
			return err
		} else if prev != nil && (prev.Status == opPending || prev.Status == opSent) {
			return apierr.New("idempotency_request_in_progress", "a revocation of this mandate is already in progress")
		}
		// No debits from now on, whatever happens to the request. It is sent again until the provider
		// has cancelled the mandate (revokeAgain).
		if m.RevokeRequestedAt == nil {
			now := e.now()
			m.RevokeRequestedAt = &now
		}
		scheduleMandateCheck(m, e.now(), true)
		if err := saveMandate(ctx, tx, m); err != nil {
			return err
		}
		op, err := e.revokeOp(ctx, tx, m)
		if err != nil {
			return err
		}
		opID = op.ID
		return nil
	})
	if errors.Is(err, ErrMandateNotFound) {
		return nil, apierr.Missing("mandate", id)
	}
	if err != nil {
		return nil, err
	}
	if opID != "" {
		if err := e.sendMandateOp(ctx, s, opID); err != nil {
			return nil, err
		}
	}
	return e.GetMandate(ctx, s, id)
}

// ExecuteParams is a mandate debit request (POST /v1/mandates/{id}/executions).
type ExecuteParams struct {
	Amount         int64
	DebitAt        *time.Time
	OrderID        string
	Description    string
	Metadata       map[string]string
	IdempotencyKey string
	ActorID        string
	OrderOnce      bool // see CreateParams
	// TransferPlan splits the debit once it is captured; PlanChecked: see CreateParams.
	TransferPlan []PlanItem
	PlanChecked  bool
}

// ExecuteMandate creates and sends a mandate execution payment. Executions never fail over
// (REQ-MDT-001): routing binds them to the mandate's connection.
func (e *Engine) ExecuteMandate(ctx context.Context, s db.Scope, id string, xp ExecuteParams) (*Object, error) {
	var m *Mandate
	var caps sdk.Capabilities
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		var err error
		if m, err = loadMandate(ctx, tx, s, id, false); err != nil {
			return err
		}
		conn, err := e.Registry.Get(ctx, s, m.ConnectionID)
		if err != nil {
			return err
		}
		caps, _ = e.Registry.Capabilities(ctx, conn)
		return nil
	})
	if errors.Is(err, ErrMandateNotFound) {
		return nil, apierr.Missing("mandate", id)
	}
	if err != nil {
		return nil, err
	}
	if m.Status != sdk.MandateActive {
		return nil, apierr.New("mandate_not_active", "mandate %s is %s; only active mandates can be debited", id, m.Status)
	}
	now := e.now()
	if m.RevokeRequestedAt != nil {
		return nil, apierr.New("mandate_not_active", "a revocation of mandate %s is waiting for the provider", id)
	}
	debit := now
	if xp.DebitAt != nil && xp.DebitAt.After(now) {
		debit = *xp.DebitAt
	}
	if m.StartAt != nil && debit.Before(*m.StartAt) {
		return nil, apierr.New("mandate_not_active", "mandate %s starts at %s", id, m.StartAt.Format(time.RFC3339))
	}
	if m.EndAt != nil && debit.After(*m.EndAt) {
		return nil, apierr.New("mandate_not_active", "mandate %s ended at %s", id, m.EndAt.Format(time.RFC3339))
	}
	switch {
	case xp.Amount <= 0:
		return nil, apierr.Param("amount_invalid", "amount", "amount must be a positive integer in minor units")
	case xp.Amount > m.MaxAmount:
		return nil, apierr.Param("mandate_amount_exceeds_limit", "amount", "amount exceeds the mandate's maximum of %d", m.MaxAmount)
	case m.AmountRule == "fixed" && xp.Amount != m.MaxAmount:
		return nil, apierr.Param("mandate_amount_exceeds_limit", "amount", "amount must be the mandate's fixed amount of %d", m.MaxAmount)
	}
	window := 24 * time.Hour
	if caps.Mandates != nil {
		if caps.Mandates.DebitWindow > 0 {
			window = caps.Mandates.DebitWindow
		}
		if ahead := caps.Mandates.ScheduleAhead; xp.DebitAt != nil && xp.DebitAt.After(now.Add(ahead)) {
			if ahead == 0 {
				return nil, apierr.Invalid("debit_at", "%s takes no debit date: leave debit_at out and create the debit when it is due", m.Provider)
			}
			return nil, apierr.Invalid("debit_at", "%s takes debits at most %d days ahead", m.Provider, int(ahead.Hours()/24))
		}
		if lim := caps.Mandates.MaxAmountNoAuth[m.Currency]; lim > 0 && xp.Amount > lim {
			return nil, apierr.Param("mandate_amount_exceeds_limit", "amount",
				"amount exceeds the connection's limit of %d for debits without customer authentication", lim)
		}
	}
	method := sdk.PaymentMethod{Type: m.MethodType}
	if m.Method != nil {
		method = *m.Method
	}
	cp := CreateParams{Amount: xp.Amount, Currency: m.Currency, OrderID: xp.OrderID, Method: &method,
		CaptureMethod: sdk.CaptureAutomatic, Customer: &CustomerParams{ID: m.CustomerID}, Description: xp.Description,
		Confirm: true, Metadata: xp.Metadata, IdempotencyKey: xp.IdempotencyKey, MandateID: m.ID,
		MandateConnection: m.ConnectionID, ActorID: xp.ActorID, Channel: ChannelRecurring, OrderOnce: xp.OrderOnce,
		TransferPlan: xp.TransferPlan, PlanChecked: xp.PlanChecked}
	// Subscription billing is the only caller that uses order ids once (no API request can ask for
	// it). Its schedule keeps one debit per period in the subscription's own time zone, with retries
	// and bill_now in test mode; calendar periods here would refuse a month-end renewal that lands
	// in the same IST month as the one before.
	cp.anyFrequency = xp.OrderOnce
	// Pre-debit notifications are the provider's: the payment stays open until its result is due.
	cp.ExpiresAt, cp.DebitWindow = now.Add(window), window
	if xp.DebitAt != nil {
		cp.DebitAt = *xp.DebitAt
		if xp.DebitAt.After(now) {
			cp.ExpiresAt = xp.DebitAt.Add(window)
		}
	}
	return e.Create(ctx, s, cp)
}

// indiaTime is where banks count the cycles of rupee mandates.
var indiaTime = time.FixedZone("IST", 5*3600+1800)

// debitPeriod is the frequency period of a mandate that holds t: a calendar day, week (Monday to
// Sunday), month, quarter, half year or year, in India time for rupee mandates (where the banks
// count them) and UTC otherwise. ok is false for as_presented, which has none.
func debitPeriod(frequency, currency string, t time.Time) (start, end time.Time, ok bool) {
	loc := time.UTC
	if strings.EqualFold(currency, "INR") {
		loc = indiaTime
	}
	l := t.In(loc)
	day := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc)
	months := 0
	switch frequency {
	case "daily":
		return day, day.AddDate(0, 0, 1), true
	case "weekly":
		start = day.AddDate(0, 0, -((int(l.Weekday()) + 6) % 7))
		return start, start.AddDate(0, 0, 7), true
	case "monthly":
		months = 1
	case "quarterly":
		months = 3
	case "half_yearly":
		months = 6
	case "yearly":
		months = 12
	default:
		return time.Time{}, time.Time{}, false
	}
	start = time.Date(l.Year(), time.Month((int(l.Month())-1)/months*months+1), 1, 0, 0, 0, 0, loc)
	return start, start.AddDate(0, months, 0), true
}

// checkDebitFrequency keeps a mandate to the debits its customer approved: one per frequency
// period. It locks the mandate, so two debits sent at once cannot both pass, and refuses a debit
// at debit when another execution of the mandate made in the same period has not failed (failed,
// cancelled and expired debits took no money, so a retry passes). An execution with the same
// order id is left to the order id check when order ids are used once (sameOrderRefused): a
// resend then names the existing payment.
func checkDebitFrequency(ctx context.Context, tx db.Tx, s db.Scope, mandateID, orderID string, sameOrderRefused bool, debit time.Time) error {
	m, err := loadMandate(ctx, tx, s, mandateID, true)
	if errors.Is(err, ErrMandateNotFound) {
		return apierr.Missing("mandate", mandateID)
	}
	if err != nil {
		return err
	}
	start, end, ok := debitPeriod(m.Frequency, m.Currency, debit)
	if !ok {
		return nil
	}
	var other string
	err = tx.QueryRow(ctx, `SELECT id FROM payments WHERE tenant_id=$1 AND environment=$2 AND mandate_id=$3 AND mandate_role='execution'
		AND status NOT IN ('failed','cancelled','expired') AND coalesce(debit_at, created_at) >= $4 AND coalesce(debit_at, created_at) < $5
		AND NOT ($6 AND order_id=$7)
		ORDER BY created_at LIMIT 1`, s.TenantID, s.Environment, m.ID, start, end, sameOrderRefused, orderID).Scan(&other)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return apierr.New("mandate_not_active", "mandate %s allows one debit per %s period, and payment %s is the debit of the period %s to %s",
		m.ID, strings.ReplaceAll(m.Frequency, "_", "-"), other, start.Format(time.DateOnly), end.Add(-time.Second).Format(time.DateOnly)).
		WithDetails(map[string]any{"reason": "frequency_exceeded", "payment_id": other, "frequency": m.Frequency,
			"period_start": start.UTC().Format(time.RFC3339), "period_end": end.UTC().Format(time.RFC3339)})
}

// LockMandate loads a mandate in the caller's transaction and keeps its status from changing
// until the transaction ends. It also returns what the mandate's connection can do.
func (e *Engine) LockMandate(ctx context.Context, tx db.Tx, s db.Scope, id string) (*Mandate, *sdk.MandateCaps, error) {
	m, err := loadMandate(ctx, tx, s, id, true)
	if errors.Is(err, ErrMandateNotFound) || (err == nil && m.Environment != s.Environment) {
		return nil, nil, apierr.Missing("mandate", id)
	}
	if err != nil {
		return nil, nil, err
	}
	conn, err := e.Registry.Get(ctx, s, m.ConnectionID)
	if err != nil {
		return m, nil, nil // not routed yet, or the connection is gone
	}
	caps, _ := e.Registry.Capabilities(ctx, conn)
	return m, caps.Mandates, nil
}

// MandatePage is the page where the customer approves a mandate.
func (e *Engine) MandatePage(m *Mandate) string { return e.mandateObject(m).CheckoutURL }

// ReplayDebit tells DebitHook the current state of a mandate debit again.
func (e *Engine) ReplayDebit(ctx context.Context, s db.Scope, paymentID string) error {
	return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		p, err := loadPayment(ctx, tx, s, paymentID, true)
		if err != nil || e.DebitHook == nil || p.MandateRole != "execution" {
			return err
		}
		return e.DebitHook(ctx, tx, p)
	})
}

// observeMandate applies a provider mandate observation from a webhook.
func (e *Engine) observeMandate(ctx context.Context, conn *registry.Conn, o sdk.Observation) error {
	if o.Mandate == nil {
		return fmt.Errorf("payments: mandate observation without payload")
	}
	obs := *o.Mandate
	if obs.Source == "" {
		obs.Source = sdk.SourceWebhook
	}
	var ref sdk.MandateRef
	if o.MandateRef != nil {
		ref = *o.MandateRef
	}
	if ref.ProviderMandateID == "" {
		ref.ProviderMandateID = obs.ProviderMandateID
	}
	s := conn.Scope()
	return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `SELECT id FROM ( -- as AttemptsByReference
				SELECT id, tenant_id FROM mandates WHERE id=$2 AND connection_id=(SELECT $1::text)
				UNION ALL SELECT id, tenant_id FROM mandates WHERE connection_id=(SELECT $1::text) AND provider_reference=$3 AND $3 <> ''
				UNION ALL SELECT id, tenant_id FROM mandates WHERE connection_id=(SELECT $1::text) AND provider_mandate_id=$4 AND $4 <> ''
			) m WHERE tenant_id=$5 LIMIT 1`,
			conn.ID, ref.MandateID, ref.ProviderReference, ref.ProviderMandateID, s.TenantID).Scan(&id)
		if errors.Is(db.NotFound(err), db.ErrNotFound) {
			return ErrUnmatched
		}
		if err != nil {
			return err
		}
		m, err := loadMandate(ctx, tx, s, id, true)
		if err != nil {
			return err
		}
		return e.applyMandate(ctx, tx, m, obs)
	})
}

// InquireMandate asks the provider for a mandate's status.
func (e *Engine) InquireMandate(ctx context.Context, s db.Scope, id string) error {
	var ref sdk.MandateRef
	var connID string
	var idle bool
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		m, err := loadMandate(ctx, tx, s, id, false)
		if err != nil {
			return err
		}
		ref, connID, idle = m.ref(), m.ConnectionID, m.idle()
		return nil
	})
	if err != nil {
		return err
	}
	if idle {
		return e.endWaiting(ctx, s, id)
	}
	conn, err := e.Registry.Get(ctx, s, connID)
	if err != nil {
		return err
	}
	var obs sdk.MandateObservation
	var callErr error
	if mp, ok := adapterMandates(conn); ok {
		sctx, call := startAdapterCall(ctx, conn, "get_mandate")
		cctx, cancel := context.WithTimeout(sctx, e.InquiryDeadline)
		obs, callErr = mp.GetMandate(cctx, e.Registry.SDKConn(conn), ref)
		cancel()
		call.end(callErr)
	} else {
		callErr = errNoInfo
	}
	return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		m, err := loadMandate(ctx, tx, s, id, true)
		if err != nil {
			return err
		}
		if m.ProviderReference != ref.ProviderReference {
			return nil // the answer is about an earlier set-up
		}
		m.StatusCheckCount++
		now := e.now()
		if callErr != nil || obs.NotFound || obs.State == "" {
			if m.Status == sdk.MandateCreated && obs.NotFound && m.RevokeRequestedAt != nil && m.StatusCheckCount >= lostSetupChecks {
				return e.applyMandate(ctx, tx, m, withdrawn())
			}
			if m.Status == sdk.MandateCreated && obs.NotFound && m.ApproveBy != nil && m.StatusCheckCount >= lostSetupChecks {
				// The set-up request got lost. Nobody has its page, so the customer can start a new one.
				return e.applyMandate(ctx, tx, m, sdk.MandateObservation{State: sdk.MandateRequiresCustomerAction, Source: sdk.SourceStatusInquiry})
			}
			scheduleMandateCheck(m, now, false)
			if m.NextStatusCheckAt == nil && m.Status == sdk.MandateRequiresCustomerAction {
				// The customer never approved within the polling window.
				return e.applyMandate(ctx, tx, m, sdk.MandateObservation{State: sdk.MandateExpired, Source: sdk.SourceStatusInquiry})
			}
			if m.NextStatusCheckAt == nil && m.Status == sdk.MandateCreated && obs.NotFound {
				// The set-up request got lost: the provider has never heard of the mandate.
				return e.applyMandate(ctx, tx, m, sdk.MandateObservation{State: sdk.MandateFailed, Source: sdk.SourceStatusInquiry,
					Failure: sdk.NewFailure(sdk.FailProviderUnavailable, "", "the provider did not receive the mandate")})
			}
			if err := saveMandate(ctx, tx, m); err != nil || m.Status != sdk.MandateRequiresCustomerAction {
				return err
			}
			return e.closeApproval(ctx, tx, m)
		}
		if obs.Source == "" {
			obs.Source = sdk.SourceStatusInquiry
		}
		if err := e.applyMandate(ctx, tx, m, obs); err != nil {
			return err
		}
		switch m.Status {
		case sdk.MandateActive, sdk.MandatePaused:
			if m.RevokeRequestedAt != nil {
				return e.revokeAgain(ctx, tx, m)
			}
		case sdk.MandateRequiresCustomerAction:
			if m.NextStatusCheckAt == nil { // the provider's page stays open, but nobody approved in time
				return e.applyMandate(ctx, tx, m, sdk.MandateObservation{State: sdk.MandateExpired, Source: sdk.SourceStatusInquiry})
			}
			return e.closeApproval(ctx, tx, m)
		}
		return nil
	})
}

// ref identifies the mandate at its provider.
func (m *Mandate) ref() sdk.MandateRef {
	return sdk.MandateRef{MandateID: m.ID, ProviderReference: m.ProviderReference, ProviderMandateID: m.ProviderMandateID,
		ProviderCustomerID: m.ProviderCustomerID, Method: m.MethodType}
}

// MandateScope finds the tenant scope of a mandate id (hosted pages).
func (e *Engine) MandateScope(ctx context.Context, id string) (db.Scope, error) {
	var s db.Scope
	err := e.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT tenant_id, environment FROM mandates WHERE id=$1`, id).Scan(&s.TenantID, &s.Environment)
	})
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return s, ErrNotFound
	}
	return s, err
}

// MandateReturn handles the customer coming back from the provider's approval page: it asks the
// provider and returns where the browser goes next. What the browser brings is not read. Only a
// valid return signature (rt, see CheckReturn) puts the page token into the address; without
// one the browser needs the page cookie.
func (e *Engine) MandateReturn(ctx context.Context, id, rt string) (string, error) {
	s, err := e.MandateScope(ctx, id)
	if err != nil {
		return "", err
	}
	if limiter.allow("return|"+s.TenantID+"|"+id, e.now()) {
		if err := e.InquireMandate(ctx, s, id); err != nil {
			e.Log.Warn("mandate return inquiry failed", "mandate_id", id, "error", err)
		}
	}
	var m *Mandate
	if err := e.DB.TenantRead(ctx, s, func(tx db.Tx) (err error) {
		m, err = loadMandate(ctx, tx, s, id, false)
		return err
	}); err != nil {
		return "", err
	}
	if u := e.MandateReturnURL(ctx, m); u != "" && m.Status != sdk.MandateRequiresCustomerAction {
		return u, nil
	}
	if !e.CheckReturn(id, rt) {
		return e.BaseURL + "/checkout/mandate/" + id, nil
	}
	return e.mandatePage(id), nil
}

// MandateReturnURL is the merchant's return_url with the mandate's id and status (hints only), or
// "" when there is none or the account no longer allows its domain.
func (e *Engine) MandateReturnURL(ctx context.Context, m *Mandate) string {
	if m.ReturnURL == "" {
		return ""
	}
	t, err := e.Tenants.Get(ctx, m.TenantID)
	if err != nil || CheckReturnDomain(t, m.ReturnURL, m.Environment) != nil {
		return ""
	}
	u, err := url.Parse(m.ReturnURL)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set("mandate_id", m.ID)
	q.Set("status", string(m.Status))
	u.RawQuery = q.Encode()
	return u.String()
}

// LoadMandate reads a mandate for the hosted pages.
func (e *Engine) LoadMandate(ctx context.Context, s db.Scope, id string) (*Mandate, error) {
	var m *Mandate
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) (err error) {
		m, err = loadMandate(ctx, tx, s, id, false)
		return err
	})
	return m, err
}

// mandateOf names the mandate of a debit in its provider reference: some providers keep debits
// apart from other payments.
func mandateOf(ctx context.Context, tx db.Tx, a *Attempt, ref *sdk.PaymentRef) error {
	var id, role string
	if err := tx.QueryRow(ctx, `SELECT coalesce(mandate_id,''), coalesce(mandate_role,'') FROM payments WHERE id=$1 AND tenant_id=$2`,
		a.PaymentID, a.TenantID).Scan(&id, &role); err != nil || role != "execution" {
		return err
	}
	mr, err := mandateRef(ctx, tx, db.Scope{TenantID: a.TenantID, Environment: a.Environment}, id)
	ref.Mandate = &mr
	return err
}

func adapterMandates(c *registry.Conn) (sdk.MandateProvider, bool) {
	if c.Adapter == nil {
		return nil, false
	}
	mp, ok := sdk.Optional[sdk.MandateProvider](c.Adapter.Provider)
	return mp, ok
}

// PollMandates runs due mandate inquiries and expires mandates past their end date (cron
// mandates.poll).
func (e *Engine) PollMandates(ctx context.Context) error {
	due, err := e.claimDue(ctx, `UPDATE mandates SET next_status_check_at=$2 WHERE id IN (
		SELECT id FROM mandates WHERE next_status_check_at <= $1
		AND status IN ('created','requires_customer_action','pending_confirmation','active','paused')
		ORDER BY next_status_check_at LIMIT 100 FOR UPDATE SKIP LOCKED) RETURNING id, tenant_id, environment`)
	if err != nil {
		return err
	}
	if err := forEach(ctx, len(due), 8, func(i int) {
		if err := e.InquireMandate(ctx, due[i].s, due[i].id); err != nil && !errors.Is(err, errNoInfo) {
			e.Log.Warn("mandate status check failed", "mandate_id", due[i].id, "error", err)
		}
	}); err != nil {
		return err
	}
	var ended []dueItem
	err = e.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, tenant_id, environment FROM mandates WHERE status IN ('active','paused')
			AND end_at IS NOT NULL AND end_at < $1 LIMIT 100`, e.now())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d dueItem
			if err := rows.Scan(&d.id, &d.s.TenantID, &d.s.Environment); err != nil {
				return err
			}
			ended = append(ended, d)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	for _, d := range ended {
		err := e.DB.Tenant(ctx, d.s, func(tx db.Tx) error {
			m, err := loadMandate(ctx, tx, d.s, d.id, true)
			if err != nil {
				return err
			}
			return e.applyMandate(ctx, tx, m, sdk.MandateObservation{State: sdk.MandateExpired, Source: sdk.SourceManual})
		})
		if err != nil {
			e.Log.Error("mandate expiry failed", "mandate_id", d.id, "error", err)
		}
	}
	return nil
}
