// Package payments is the payment engine: payment and attempt lifecycle, risk and routing,
// the operations journal, state-aware failover, unknown-outcome resolution, expiry, captures,
// voids, refunds and mandate executions (spec chapters 03, 06, 08).
//
// Concurrency model: every change to a payment happens in a transaction that holds
// SELECT ... FOR UPDATE on the payment row. Provider calls never run inside a transaction;
// an operation row is committed before every side-effecting call (REQ-OP-001).
package payments

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// Address is a billing or shipping address.
type Address struct {
	Line1      string `json:"line1,omitempty"`
	Line2      string `json:"line2,omitempty"`
	City       string `json:"city,omitempty"`
	State      string `json:"state,omitempty"`
	PostalCode string `json:"postal_code,omitempty"`
	Country    string `json:"country,omitempty"`
}

// MandateParams requests a mandate set up with the first payment (04 §4.8).
type MandateParams struct {
	AmountRule string    `json:"amount_rule"`
	MaxAmount  int64     `json:"max_amount"`
	Frequency  string    `json:"frequency"`
	StartAt    time.Time `json:"start_at,omitempty"`
	EndAt      time.Time `json:"end_at,omitempty"`
}

// Details is the encrypted part of a payment (personal data needed to (re)build provider
// requests after a crash or on failover). Stored in payments.details_enc.
type Details struct {
	Customer *sdk.Customer `json:"customer,omitempty"`
	VPA      string        `json:"vpa,omitempty"`
	// VPAMasked is kept when the full VPA is dropped after the payment is final
	// (store_payer_vpa off, 10 §10.2.8).
	VPAMasked   string           `json:"vpa_masked,omitempty"`
	Billing     *Address         `json:"billing,omitempty"`
	Shipping    *Address         `json:"shipping,omitempty"`
	BrowserInfo *sdk.BrowserInfo `json:"browser_info,omitempty"`
	IP          string           `json:"ip,omitempty"`
	IPCountry   string           `json:"ip_country,omitempty"`
	Mandate     *MandateParams   `json:"mandate,omitempty"`
	// DebitAt is the scheduled debit time of a mandate execution.
	DebitAt time.Time `json:"debit_at,omitempty"`
	// DebitWindow is how long after the debit date its result can take. A review must not shorten it.
	DebitWindow time.Duration `json:"debit_window,omitempty"`
	// ExpiresIn is the lifetime in seconds the merchant asked for (0: the method's default). It
	// keeps confirm and review approval from stretching it.
	ExpiresIn int `json:"expires_in,omitempty"`
	// OffSession: a saved method is charged while the customer is not there.
	OffSession bool `json:"off_session,omitempty"`
}

// RoutingOverride is the request's routing object.
type RoutingOverride struct {
	ConnectionID string   `json:"connection_id,omitempty"`
	PolicyID     string   `json:"policy_id,omitempty"`
	Exclude      []string `json:"exclude,omitempty"`
	// Test marks the dashboard's test payment of ConnectionID, which may also use a connection that
	// is disabled_for_new_payments. Only the checkout package sets it; the API refuses it.
	Test bool `json:"test,omitempty"`
}

// Payment is a payments row.
type Payment struct {
	ID                  string
	TenantID            string
	Environment         string
	OrderID             string
	Amount              int64
	Currency            string
	AmountCapturable    int64
	AmountCaptured      int64
	AmountRefunded      int64
	AmountRefundPending int64
	Status              sm.PaymentStatus
	OutcomeUncertain    bool
	LateSuccess         bool
	DuplicateDetected   bool
	CaptureFailedAt     *time.Time // the provider took an accepted capture back
	CaptureMethod       sdk.CaptureMethod
	Method              *sdk.PaymentMethod // VPA removed (kept encrypted in Details)
	CustomerID          string
	MandateID           string
	MandateRole         string // setup | execution
	// DebitAt is when a mandate execution is debited (payments.debit_at): now, or the later date it
	// was scheduled for.
	DebitAt              *time.Time
	TokenID              string
	CheckoutSessionID    string
	QRCodeID             string // a payment a customer made with a UPI QR code (RecordQRPayment)
	VirtualAccountID     string // a credit to a virtual account (RecordVAPayment)
	CurrentAttemptID     string
	SelectedConnectionID string
	RoutingPolicyID      string
	RoutingOverride      *RoutingOverride
	AttemptCount         int
	NextAction           *sdk.NextAction
	FailureCode          string
	FailureMessage       string
	CancellationReason   string
	Risk                 json.RawMessage
	Description          string
	StatementDescriptor  string
	ReturnURL            string
	CancelURL            string
	SetupFutureUsage     string
	Channel              string
	DetailsEnc           []byte
	ExpiresAt            time.Time
	Metadata             map[string]string
	Version              int
	CreatedAt            time.Time
	UpdatedAt            time.Time

	// From the current attempt (read-only joins).
	Provider      string
	MethodDetails *sdk.MethodDetails
	// ExpiredWithoutConfirmation (03 §3.10).
	ExpiredWithoutConfirmation bool
}

// Scope returns the payment's tenant scope.
func (p *Payment) Scope() db.Scope { return db.Scope{TenantID: p.TenantID, Environment: p.Environment} }

// cancelledByCustomer reports a payment that ended because the customer (or the merchant)
// called it off: the customer then goes to cancel_url instead of return_url.
func (p *Payment) cancelledByCustomer() bool {
	return p.Status == sm.PaymentCancelled ||
		p.Status == sm.PaymentFailed && sdk.FailureCode(p.FailureCode).Category() == sdk.CatCustomerAbandoned
}

// MethodType returns the payment method type ("" when not chosen yet).
func (p *Payment) MethodType() sdk.MethodType {
	if p.Method == nil {
		return ""
	}
	return p.Method.Type
}

const paymentCols = `p.id, p.tenant_id, p.environment, p.order_id, p.amount, p.currency, p.amount_capturable, p.amount_captured,
	p.amount_refunded, p.amount_refund_pending, p.status, p.outcome_uncertain, p.late_success, p.duplicate_detected,
	p.expired_unconfirmed, coalesce(p.mandate_role,''), p.capture_method, p.method_options, coalesce(p.customer_id,''), coalesce(p.mandate_id,''), coalesce(p.token_id,''),
	coalesce(p.checkout_session_id,''), coalesce(p.current_attempt_id,''), coalesce(p.selected_connection_id,''),
	coalesce(p.routing_policy_id,''), p.routing_override, p.attempt_count, p.next_action, coalesce(p.failure_code,''),
	coalesce(p.failure_message,''), coalesce(p.cancellation_reason,''), p.risk, coalesce(p.description,''),
	coalesce(p.statement_descriptor,''), coalesce(p.return_url,''), coalesce(p.cancel_url,''), coalesce(p.setup_future_usage,''),
	coalesce(p.channel,''), p.details_enc, p.expires_at, p.metadata, p.version, p.created_at, p.updated_at,
	coalesce(a.adapter_code,''), a.method_details, p.capture_failed_at, coalesce(p.qr_code_id,''),
	coalesce(p.virtual_account_id,'')`

const paymentFrom = ` FROM payments p LEFT JOIN payment_attempts a ON a.id = p.current_attempt_id `

func scanPayment(row interface{ Scan(...any) error }) (*Payment, error) {
	var p Payment
	var method, override, nextAction, meta, details []byte
	var status, capture string
	err := row.Scan(&p.ID, &p.TenantID, &p.Environment, &p.OrderID, &p.Amount, &p.Currency, &p.AmountCapturable, &p.AmountCaptured,
		&p.AmountRefunded, &p.AmountRefundPending, &status, &p.OutcomeUncertain, &p.LateSuccess, &p.DuplicateDetected,
		&p.ExpiredWithoutConfirmation, &p.MandateRole, &capture, &method, &p.CustomerID, &p.MandateID, &p.TokenID, &p.CheckoutSessionID, &p.CurrentAttemptID,
		&p.SelectedConnectionID, &p.RoutingPolicyID, &override, &p.AttemptCount, &nextAction, &p.FailureCode,
		&p.FailureMessage, &p.CancellationReason, &p.Risk, &p.Description, &p.StatementDescriptor, &p.ReturnURL,
		&p.CancelURL, &p.SetupFutureUsage, &p.Channel, &p.DetailsEnc, &p.ExpiresAt, &meta, &p.Version, &p.CreatedAt,
		&p.UpdatedAt, &p.Provider, &details, &p.CaptureFailedAt, &p.QRCodeID, &p.VirtualAccountID)
	if err != nil {
		return nil, err
	}
	p.Status, p.CaptureMethod = sm.PaymentStatus(status), sdk.CaptureMethod(capture)
	if len(method) > 0 && string(method) != "null" {
		p.Method = &sdk.PaymentMethod{}
		if err := json.Unmarshal(method, p.Method); err != nil {
			return nil, err
		}
	}
	if len(override) > 0 && string(override) != "null" {
		p.RoutingOverride = &RoutingOverride{}
		if err := json.Unmarshal(override, p.RoutingOverride); err != nil {
			return nil, err
		}
	}
	if len(nextAction) > 0 && string(nextAction) != "null" {
		p.NextAction = &sdk.NextAction{}
		if err := json.Unmarshal(nextAction, p.NextAction); err != nil {
			return nil, err
		}
	}
	if len(meta) > 0 {
		if err := json.Unmarshal(meta, &p.Metadata); err != nil {
			return nil, err
		}
	}
	if len(details) > 0 && string(details) != "null" {
		p.MethodDetails = &sdk.MethodDetails{}
		_ = json.Unmarshal(details, p.MethodDetails)
	}
	return &p, nil
}

// ErrNotFound is returned when a payment does not exist in the scope.
var ErrNotFound = errors.New("payment not found")

// loadPayment reads a payment; forUpdate locks the row.
func loadPayment(ctx context.Context, tx db.Tx, s db.Scope, id string, forUpdate bool) (*Payment, error) {
	q := `SELECT ` + paymentCols + paymentFrom + ` WHERE p.id = $1 AND p.tenant_id = $2 AND p.environment = $3`
	lock := ""
	if forUpdate {
		lock = ` FOR UPDATE OF p`
	}
	from, to := ids.CreatedAround(id)
	p, err := scanPayment(tx.QueryRow(ctx, q+` AND p.created_at BETWEEN $4 AND $5`+lock, id, s.TenantID, s.Environment, from, to))
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		// Not in the month its id names: look everywhere before saying it does not exist.
		p, err = scanPayment(tx.QueryRow(ctx, q+lock, id, s.TenantID, s.Environment))
	}
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, ErrNotFound
	}
	return p, err
}

func jsonb(v any) any {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return nil
	}
	return b
}

// save writes every mutable column and bumps the version (the outbox sequence).
func savePayment(ctx context.Context, tx db.Tx, p *Payment) error {
	var na, ro, method any
	if p.NextAction != nil {
		na = jsonb(p.NextAction)
	}
	if p.RoutingOverride != nil {
		ro = jsonb(p.RoutingOverride)
	}
	if p.Method != nil {
		method = jsonb(p.Method)
	}
	meta := p.Metadata
	if meta == nil {
		meta = map[string]string{}
	}
	var risk any
	if len(p.Risk) > 0 {
		risk = []byte(p.Risk)
	}
	tag, err := tx.Exec(ctx, `UPDATE payments SET amount_capturable=$3, amount_captured=$4, amount_refunded=$5, amount_refund_pending=$6,
		status=$7, outcome_uncertain=$8, late_success=$9, duplicate_detected=$10, method_type=NULLIF($11,''), method_options=$12,
		customer_id=NULLIF($13,''), mandate_id=NULLIF($14,''), token_id=NULLIF($15,''), checkout_session_id=NULLIF($16,''),
		current_attempt_id=NULLIF($17,''), selected_connection_id=NULLIF($18,''), routing_policy_id=NULLIF($19,''),
		routing_override=$20, attempt_count=$21, next_action=$22, failure_code=NULLIF($23,''), failure_message=NULLIF($24,''),
		cancellation_reason=NULLIF($25,''), risk=$26, return_url=NULLIF($27,''), details_enc=$28, expires_at=$29, metadata=$30,
		expired_unconfirmed=$31, mandate_role=NULLIF($32,''), capture_failed_at=$36, version=version+1
		WHERE id=$1 AND version=$2 AND tenant_id=$33 AND created_at BETWEEN $34 AND $35`,
		p.ID, p.Version, p.AmountCapturable, p.AmountCaptured, p.AmountRefunded, p.AmountRefundPending, string(p.Status),
		p.OutcomeUncertain, p.LateSuccess, p.DuplicateDetected, string(p.MethodType()), method, p.CustomerID, p.MandateID,
		p.TokenID, p.CheckoutSessionID, p.CurrentAttemptID, p.SelectedConnectionID, p.RoutingPolicyID, ro, p.AttemptCount, na,
		p.FailureCode, p.FailureMessage, p.CancellationReason, risk, p.ReturnURL, p.DetailsEnc, p.ExpiresAt, jsonb(meta),
		p.ExpiredWithoutConfirmation, p.MandateRole, p.TenantID, p.CreatedAt.Add(-time.Second), p.CreatedAt.Add(time.Second), p.CaptureFailedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("payment version conflict")
	}
	p.Version++
	return nil
}

// Attempt is a payment_attempts row.
type Attempt struct {
	ID                  string
	PaymentID           string
	TenantID            string
	Environment         string
	Sequence            int
	ConnectionID        string
	AdapterCode         string
	AdapterVersion      string
	RoutingDecisionID   string
	ProviderReference   string
	ProviderPaymentID   string
	ProviderOrderID     string
	Amount              int64
	Currency            string
	MethodType          sdk.MethodType
	Flow                string
	Status              sdk.AttemptState
	ReachedProvider     sdk.Reach
	ReachedCustomer     bool
	CustomerActed       bool
	FailureCategory     string
	FailureCode         string
	FailureCodeProvider string
	FailureMessage      string
	FailoverReason      string
	ThreeDSRequested    bool   // sent with CreatePaymentRequest.RequestThreeDS
	ReattemptReason     string // why a same-connection re-attempt exists (not a failover), e.g. authentication_required
	DuplicateCapture    bool
	DuplicateIDs        []string // further provider payments that took the money for this attempt
	LateSuccess         bool
	AmountAuthorized    int64
	AmountCaptured      int64
	CaptureBefore       *time.Time
	ProviderFee         *int64
	ProviderTax         *int64
	MethodDetails       *sdk.MethodDetails
	NextAction          *sdk.NextAction
	ProviderStatusRaw   string
	RRN, UTR, ARN       string
	LatencyMS           *int
	StatusCheckCount    int
	NextStatusCheckAt   *time.Time
	NotFoundCount       int
	FirstNotFoundAt     *time.Time
	ManualReview        bool
	LastObservationAt   *time.Time
	LastObservationSeq  int64
	CreatedAt           time.Time
	UpdatedAt           time.Time
	RequestSentAt       *time.Time
	CompletedAt         *time.Time
}

const attemptCols = `id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version,
	routing_decision_id, provider_reference, coalesce(provider_payment_id,''), coalesce(provider_order_id,''), amount, currency,
	coalesce(method_type,''), coalesce(flow,''), status, reached_provider, reached_customer, customer_acted,
	coalesce(failure_category,''), coalesce(failure_code,''), coalesce(failure_code_provider,''), coalesce(failure_message,''),
	coalesce(failover_reason,''), duplicate_capture, late_success, amount_authorized, amount_captured, capture_before,
	provider_fee, provider_tax, method_details, next_action, coalesce(provider_status_raw,''), coalesce(rrn,''), coalesce(utr,''),
	coalesce(arn,''), latency_ms, status_check_count, next_status_check_at, not_found_count, first_not_found_at, manual_review,
	last_observation_at, last_observation_seq,
	created_at, updated_at, request_sent_at, completed_at, three_ds_requested, coalesce(reattempt_reason,''),
	duplicate_provider_payment_ids`

func scanAttempt(row interface{ Scan(...any) error }) (*Attempt, error) {
	var a Attempt
	var mt, status, reached string
	var details, na []byte
	err := row.Scan(&a.ID, &a.PaymentID, &a.TenantID, &a.Environment, &a.Sequence, &a.ConnectionID, &a.AdapterCode, &a.AdapterVersion,
		&a.RoutingDecisionID, &a.ProviderReference, &a.ProviderPaymentID, &a.ProviderOrderID, &a.Amount, &a.Currency,
		&mt, &a.Flow, &status, &reached, &a.ReachedCustomer, &a.CustomerActed,
		&a.FailureCategory, &a.FailureCode, &a.FailureCodeProvider, &a.FailureMessage,
		&a.FailoverReason, &a.DuplicateCapture, &a.LateSuccess, &a.AmountAuthorized, &a.AmountCaptured, &a.CaptureBefore,
		&a.ProviderFee, &a.ProviderTax, &details, &na, &a.ProviderStatusRaw, &a.RRN, &a.UTR,
		&a.ARN, &a.LatencyMS, &a.StatusCheckCount, &a.NextStatusCheckAt, &a.NotFoundCount, &a.FirstNotFoundAt, &a.ManualReview,
		&a.LastObservationAt, &a.LastObservationSeq,
		&a.CreatedAt, &a.UpdatedAt, &a.RequestSentAt, &a.CompletedAt, &a.ThreeDSRequested, &a.ReattemptReason, &a.DuplicateIDs)
	if err != nil {
		return nil, err
	}
	a.MethodType, a.Status, a.ReachedProvider = sdk.MethodType(mt), sdk.AttemptState(status), sdk.Reach(reached)
	if len(details) > 0 && string(details) != "null" {
		a.MethodDetails = &sdk.MethodDetails{}
		_ = json.Unmarshal(details, a.MethodDetails)
	}
	if len(na) > 0 && string(na) != "null" {
		a.NextAction = &sdk.NextAction{}
		_ = json.Unmarshal(na, a.NextAction)
	}
	return &a, nil
}

// Scope is the tenant scope of the attempt.
func (a *Attempt) Scope() db.Scope { return db.Scope{TenantID: a.TenantID, Environment: a.Environment} }

// loadAttempts, like every loader here, filters tenant_id as well as relying on row-level
// security (the second layer of 0001_init.sql, checked by testdb.TenantGuard).
func loadAttempts(ctx context.Context, tx db.Tx, s db.Scope, paymentID string) ([]*Attempt, error) {
	rows, err := tx.Query(ctx, `SELECT `+attemptCols+` FROM payment_attempts WHERE payment_id = $1 AND tenant_id = $2 ORDER BY sequence`,
		paymentID, s.TenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Attempt
	for rows.Next() {
		a, err := scanAttempt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func loadAttempt(ctx context.Context, tx db.Tx, s db.Scope, id string) (*Attempt, error) {
	a, err := scanAttempt(tx.QueryRow(ctx, `SELECT `+attemptCols+` FROM payment_attempts WHERE id = $1 AND tenant_id = $2`, id, s.TenantID))
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, ErrNotFound
	}
	return a, err
}

func saveAttempt(ctx context.Context, tx db.Tx, a *Attempt) error {
	var na, details any
	if a.NextAction != nil {
		na = jsonb(a.NextAction)
	}
	if a.MethodDetails != nil && *a.MethodDetails != (sdk.MethodDetails{}) {
		details = jsonb(a.MethodDetails)
	}
	return db.Later(ctx, tx, `UPDATE payment_attempts SET provider_payment_id=NULLIF($2,''), provider_order_id=NULLIF($3,''), status=$4,
		reached_provider=$5, reached_customer=$6, customer_acted=$7, failure_category=NULLIF($8,''), failure_code=NULLIF($9,''),
		failure_code_provider=NULLIF($10,''), failure_message=NULLIF($11,''), failover_reason=NULLIF($12,''), duplicate_capture=$13,
		late_success=$14, amount_authorized=$15, amount_captured=$16, capture_before=$17, provider_fee=$18, provider_tax=$19,
		method_details=$20, next_action=$21, provider_status_raw=NULLIF($22,''), rrn=NULLIF($23,''), utr=NULLIF($24,''),
		arn=NULLIF($25,''), latency_ms=$26, status_check_count=$27, next_status_check_at=$28, last_observation_at=$29,
		last_observation_seq=$30, request_sent_at=$31, completed_at=$32, not_found_count=$33, first_not_found_at=$34,
		manual_review=$35, duplicate_provider_payment_ids=coalesce($37, '{}'::text[])
		WHERE id=$1 AND tenant_id=$36`,
		a.ID, a.ProviderPaymentID, a.ProviderOrderID, string(a.Status), string(a.ReachedProvider), a.ReachedCustomer,
		a.CustomerActed, a.FailureCategory, a.FailureCode, a.FailureCodeProvider, a.FailureMessage, a.FailoverReason,
		a.DuplicateCapture, a.LateSuccess, a.AmountAuthorized, a.AmountCaptured, a.CaptureBefore, a.ProviderFee, a.ProviderTax,
		details, na, a.ProviderStatusRaw, a.RRN, a.UTR, a.ARN, a.LatencyMS, a.StatusCheckCount, a.NextStatusCheckAt,
		a.LastObservationAt, a.LastObservationSeq, a.RequestSentAt, a.CompletedAt, a.NotFoundCount, a.FirstNotFoundAt,
		a.ManualReview, a.TenantID, a.DuplicateIDs)
}

// uncertain reports attempt states that block failover and terminal payment failure.
func uncertain(s sdk.AttemptState) bool {
	return s == sdk.AttemptUnknown || s == sdk.AttemptRequestSent || s == sdk.AttemptInitialized
}

// ---------------- API / event representation (04 §4.3.1, IMPLEMENTATION_NOTES §6) ----------------

// AttemptObject is the attempt representation.
type AttemptObject struct {
	ID                string      `json:"id"`
	Object            string      `json:"object"`
	Sequence          int         `json:"sequence"`
	Provider          string      `json:"provider"`
	ConnectionID      string      `json:"connection_id"`
	Status            string      `json:"status"`
	ReachedProvider   string      `json:"reached_provider"`
	ReachedCustomer   bool        `json:"reached_customer"`
	FailureCode       string      `json:"failure_code,omitempty"`
	FailureCategory   string      `json:"failure_category,omitempty"`
	FailureMessage    string      `json:"failure_message,omitempty"`
	FailoverReason    string      `json:"failover_reason,omitempty"`
	ThreeDSRequested  bool        `json:"three_ds_requested,omitempty"`
	ReattemptReason   string      `json:"reattempt_reason,omitempty"`
	ProviderPaymentID string      `json:"provider_payment_id,omitempty"`
	ProviderOrderID   string      `json:"provider_order_id,omitempty"`
	ProviderReference string      `json:"provider_reference"`
	RRN               string      `json:"rrn,omitempty"`
	UTR               string      `json:"utr,omitempty"`
	ARN               string      `json:"arn,omitempty"`
	DuplicateCapture  bool        `json:"duplicate_capture,omitempty"`
	DuplicateIDs      []string    `json:"duplicate_provider_payment_ids,omitempty"`
	LateSuccess       bool        `json:"late_success,omitempty"`
	RoutingDecisionID string      `json:"routing_decision_id"`
	CreatedAt         stamp.Time  `json:"created_at"`
	RequestSentAt     *stamp.Time `json:"request_sent_at,omitempty"`
	CompletedAt       *stamp.Time `json:"completed_at,omitempty"`
}

// Object renders an attempt.
func (a *Attempt) Object() AttemptObject {
	return AttemptObject{ID: a.ID, Object: "payment_attempt", Sequence: a.Sequence, Provider: a.AdapterCode,
		ConnectionID: a.ConnectionID, Status: string(a.Status), ReachedProvider: string(a.ReachedProvider),
		ReachedCustomer: a.ReachedCustomer, FailureCode: a.FailureCode, FailureCategory: a.FailureCategory,
		FailureMessage: a.FailureMessage, FailoverReason: a.FailoverReason, ThreeDSRequested: a.ThreeDSRequested,
		ReattemptReason: a.ReattemptReason, ProviderPaymentID: a.ProviderPaymentID,
		ProviderOrderID: a.ProviderOrderID, ProviderReference: a.ProviderReference, RRN: a.RRN, UTR: a.UTR, ARN: a.ARN,
		DuplicateCapture: a.DuplicateCapture, DuplicateIDs: a.DuplicateIDs, LateSuccess: a.LateSuccess, RoutingDecisionID: a.RoutingDecisionID,
		CreatedAt: stamp.At(a.CreatedAt), RequestSentAt: stamp.Ptr(a.RequestSentAt), CompletedAt: stamp.Ptr(a.CompletedAt)}
}

// MethodObject is payment_method in responses: the request object with the VPA masked and
// provider-reported masked details.
type MethodObject struct {
	sdk.PaymentMethod
	// UPI replaces the request's upi object, which can hold the full VPA.
	UPI            *UPIObject     `json:"upi,omitempty"`
	PayerVPAMasked string         `json:"payer_vpa_masked,omitempty"`
	Details        *DetailsObject `json:"details,omitempty"`
}

// UPIObject is payment_method.upi in responses.
type UPIObject struct {
	Flow           string `json:"flow"`
	PayerVPAMasked string `json:"payer_vpa_masked,omitempty"`
}

// DetailsObject is payment_method.details: the contract's card, upi and netbanking objects, and
// the same values in the flat fields of earlier responses.
type DetailsObject struct {
	sdk.MethodDetails
	Card       *CardDetails       `json:"card,omitempty"`
	UPI        *UPIDetails        `json:"upi,omitempty"`
	Netbanking *NetbankingDetails `json:"netbanking,omitempty"`
	// BankTransfer: a credit to a virtual account (contract 2.12).
	BankTransfer *BankTransferDetails `json:"bank_transfer,omitempty"`
}

// BankTransferDetails is payment_method.details.bank_transfer: how the money came, never the payer's
// name or full account number.
type BankTransferDetails struct {
	Mode              string `json:"mode,omitempty"`
	PayerAccountLast4 string `json:"payer_account_last4,omitempty"`
	PayerIFSC         string `json:"payer_ifsc,omitempty"`
}

// CardDetails is payment_method.details.card.
type CardDetails struct {
	Brand         string `json:"brand,omitempty"`
	Last4         string `json:"last4,omitempty"`
	IssuerCountry string `json:"issuer_country,omitempty"`
	Funding       string `json:"funding,omitempty"`
}

// UPIDetails is payment_method.details.upi.
type UPIDetails struct {
	PayerVPAMasked string `json:"payer_vpa_masked,omitempty"`
	UPIApp         string `json:"upi_app,omitempty"`
	PayerBank      string `json:"payer_bank,omitempty"`
}

// NetbankingDetails is payment_method.details.netbanking.
type NetbankingDetails struct {
	BankCode string `json:"bank_code,omitempty"`
}

// funding reduces a provider's card type ("CREDIT", "debit_card") to the contract's values.
func funding(cardType string) string {
	t := strings.ToLower(cardType)
	for _, f := range []string{"prepaid", "credit", "debit"} {
		if strings.Contains(t, f) {
			return f
		}
	}
	if t != "" {
		return "unknown"
	}
	return ""
}

// methodObject renders the payment method with masked details (nil when unknown).
func methodObject(m sdk.PaymentMethod, vpaMasked string, d *sdk.MethodDetails) *MethodObject {
	o := &MethodObject{PaymentMethod: m, PayerVPAMasked: vpaMasked}
	if d != nil {
		if d.PayerVPAMasked != "" {
			o.PayerVPAMasked = d.PayerVPAMasked
		}
		do := &DetailsObject{MethodDetails: *d}
		if c := (CardDetails{Brand: cmp.Or(d.CardBrand, d.CardNetwork), Last4: d.CardLast4, IssuerCountry: d.CardIssuerCountry,
			Funding: funding(d.CardType)}); c != (CardDetails{}) {
			do.Card = &c
		}
		if u := (UPIDetails{PayerVPAMasked: d.PayerVPAMasked, UPIApp: d.UPIApp, PayerBank: d.PayerBank}); u != (UPIDetails{}) {
			do.UPI = &u
		}
		if d.BankCode != "" {
			do.Netbanking = &NetbankingDetails{BankCode: d.BankCode}
		}
		if b := (BankTransferDetails{Mode: d.TransferMode, PayerAccountLast4: d.PayerAccountLast4, PayerIFSC: d.PayerIFSC}); b != (BankTransferDetails{}) {
			do.BankTransfer = &b
		}
		o.Details = do
	}
	if m.UPI != nil {
		o.UPI = &UPIObject{Flow: m.UPI.Flow, PayerVPAMasked: o.PayerVPAMasked}
	}
	return o
}

// Object is the payment representation (canonical, version-neutral).
type Object struct {
	ID                  string            `json:"id"`
	Object              string            `json:"object"`
	OrderID             string            `json:"order_id"`
	Amount              int64             `json:"amount"`
	Currency            string            `json:"currency"`
	Status              string            `json:"status"`
	OutcomeUncertain    bool              `json:"outcome_uncertain"`
	LateSuccess         bool              `json:"late_success"`
	PaymentMethod       *MethodObject     `json:"payment_method,omitempty"`
	CaptureMethod       string            `json:"capture_method"`
	Provider            string            `json:"provider,omitempty"`
	ConnectionID        string            `json:"connection_id,omitempty"`
	NextAction          *sdk.NextAction   `json:"next_action,omitempty"`
	CheckoutURL         string            `json:"checkout_url,omitempty"`
	ReceiptURL          string            `json:"receipt_url,omitempty"`
	AmountCapturable    int64             `json:"amount_capturable"`
	AmountCaptured      int64             `json:"amount_captured"`
	AmountRefunded      int64             `json:"amount_refunded"`
	AmountRefundPending int64             `json:"amount_refund_pending"`
	RefundStatus        string            `json:"refund_status"`
	FailureCode         string            `json:"failure_code,omitempty"`
	FailureMessage      string            `json:"failure_message,omitempty"`
	CancellationReason  string            `json:"cancellation_reason,omitempty"`
	CustomerID          string            `json:"customer_id,omitempty"`
	MandateID           string            `json:"mandate_id,omitempty"`
	CheckoutSessionID   string            `json:"checkout_session_id,omitempty"`
	QRCodeID            string            `json:"qr_code_id,omitempty"`
	VirtualAccountID    string            `json:"virtual_account_id,omitempty"`
	Description         string            `json:"description,omitempty"`
	ReturnURL           string            `json:"return_url,omitempty"`
	DuplicateDetected   bool              `json:"duplicate_detected,omitempty"`
	CaptureFailed       bool              `json:"capture_failed,omitempty"`
	ExpiredUnconfirmed  bool              `json:"expired_without_confirmation,omitempty"`
	Risk                json.RawMessage   `json:"risk,omitempty"`
	ExpiresAt           stamp.Time        `json:"expires_at"`
	CreatedAt           stamp.Time        `json:"created_at"`
	UpdatedAt           stamp.Time        `json:"updated_at"`
	Livemode            bool              `json:"livemode"`
	Simulated           bool              `json:"simulated,omitempty"`
	Metadata            map[string]string `json:"metadata"`
	Attempts            []AttemptObject   `json:"attempts,omitempty"`
	Refunds             []RefundObject    `json:"refunds,omitempty"`

	CurrentAttemptID string `json:"-"` // for the hosted pages
}

// riskSummary keeps only non-sensitive risk fields in API output.
func riskSummary(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var d struct {
		Outcome string `json:"outcome"`
		Score   int    `json:"score"`
		RuleID  string `json:"rule_id,omitempty"`
		Reason  string `json:"reason,omitempty"`
	}
	if json.Unmarshal(raw, &d) != nil || d.Outcome == "" {
		return nil
	}
	b, _ := json.Marshal(d)
	return b
}
