package paymesh

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// AdminService groups the administration API (/v1/admin). Keys need the scopes
// listed in 04 §4.1.2 (connections:*, routing:*, webhooks:*, reconciliation:*,
// analytics:read, ...).
type AdminService struct {
	Adapters         *AdaptersService
	Connections      *ConnectionsService
	RoutingPolicies  *RoutingPoliciesService
	RoutingDecisions *RoutingDecisionsService
	WebhookEndpoints *WebhookEndpointsService
	Alerts           *AlertsService
	AlertChannels    *AlertChannelsService
	MessageEndpoints *MessageEndpointsService
	CustomerMessages *CustomerMessagesService
	ReportSchedules  *ReportSchedulesService
	Events           *AdminEventsService
	APIKeys          *APIKeysService
	Reconciliation   *ReconciliationService
	Analytics        *AnalyticsService
	GoLive           *GoLiveService
}

func newAdminService(c *Client) *AdminService {
	return &AdminService{
		Adapters:         &AdaptersService{c},
		Connections:      &ConnectionsService{c},
		RoutingPolicies:  &RoutingPoliciesService{c},
		RoutingDecisions: &RoutingDecisionsService{c},
		WebhookEndpoints: &WebhookEndpointsService{c},
		Alerts:           &AlertsService{c},
		AlertChannels:    &AlertChannelsService{c},
		MessageEndpoints: &MessageEndpointsService{c},
		CustomerMessages: &CustomerMessagesService{c},
		ReportSchedules:  &ReportSchedulesService{c},
		Events:           &AdminEventsService{c},
		APIKeys:          &APIKeysService{c},
		Reconciliation:   &ReconciliationService{c},
		Analytics:        &AnalyticsService{c},
		GoLive:           &GoLiveService{c},
	}
}

// ValidationIssue is one problem found by a validate call.
type ValidationIssue struct {
	Path    string `json:"path,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ValidationResult is returned by validate endpoints.
type ValidationResult struct {
	Valid  bool              `json:"valid"`
	Issues []ValidationIssue `json:"issues,omitempty"`
}

// ===================== Adapters =====================

// Adapter is an adapter manifest (/v1/admin/adapters).
type Adapter struct {
	Code           string              `json:"code"`
	DisplayName    string              `json:"display_name"`
	Version        string              `json:"version"`
	Maturity       string              `json:"maturity"`
	DocsURL        string              `json:"docs_url,omitempty"`
	Credentials    []AdapterCredential `json:"credentials,omitempty"`
	SettingsSchema json.RawMessage     `json:"settings_schema,omitempty"`
	Methods        []AdapterMethod     `json:"methods,omitempty"`
	Currencies     []string            `json:"currencies,omitempty"`
	LiveAllowed    bool                `json:"live_allowed"`
	// Setup is what to do in the provider's dashboard, in order; WebhookEvents are the events to
	// choose for the webhook there.
	Setup         []string `json:"setup,omitempty"`
	WebhookEvents []string `json:"webhook_events,omitempty"`
	// Plugin is set for an out-of-process adapter plugin.
	Plugin *AdapterPlugin `json:"plugin,omitempty"`
}

// AdapterPlugin is the state of an out-of-process adapter plugin.
type AdapterPlugin struct {
	Kind     string    `json:"kind"`  // launched | socket | address
	State    string    `json:"state"` // up | down | starting
	Since    time.Time `json:"since"`
	Restarts int       `json:"restarts"`
}

// AdapterCredential describes one credential field.
type AdapterCredential struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Secret   bool   `json:"secret"`
	Optional bool   `json:"optional"`
	// Webhook marks the credential that verifies inbound webhooks.
	Webhook bool `json:"webhook,omitempty"`
	// Help says where to find the value; Prefixes are its beginnings in this environment.
	Help     string   `json:"help,omitempty"`
	Prefixes []string `json:"prefixes,omitempty"`
	// AfterWebhook: the provider issues it once it has the webhook URL. Create the connection
	// without it and add it with RotateCredentials.
	AfterWebhook bool `json:"after_webhook,omitempty"`
}

// AdapterMethod is a method supported by an adapter.
type AdapterMethod struct {
	Type     PaymentMethodType `json:"type"`
	Flows    []string          `json:"flows,omitempty"`
	Verified bool              `json:"verified"`
}

// AdaptersService accesses /v1/admin/adapters.
type AdaptersService struct{ c *Client }

// List returns the installed adapter manifests. The server may return either a
// list envelope or a plain array; both are accepted.
func (s *AdaptersService) List(ctx context.Context, opts ...RequestOption) ([]Adapter, error) {
	var raw json.RawMessage
	if err := s.c.call(ctx, http.MethodGet, "/v1/admin/adapters", nil, nil, &raw, opts); err != nil {
		return nil, err
	}
	var arr []Adapter
	if json.Unmarshal(raw, &arr) == nil {
		return arr, nil
	}
	var l List[Adapter]
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, err
	}
	return l.Data, nil
}

// ===================== Connections =====================

// ConnectionStatus is a provider connection status.
type ConnectionStatus string

// Connection statuses.
const (
	ConnectionActive                 ConnectionStatus = "active"
	ConnectionDisabledForNewPayments ConnectionStatus = "disabled_for_new_payments"
	ConnectionDisabled               ConnectionStatus = "disabled"
)

// Connection is a provider connection (never contains credential values).
type Connection struct {
	ID                    string                    `json:"id"`
	Object                string                    `json:"object"`
	Provider              string                    `json:"provider"`
	DisplayName           string                    `json:"display_name"`
	Environment           string                    `json:"environment"`
	Status                ConnectionStatus          `json:"status"`
	EnabledMethods        []PaymentMethodType       `json:"enabled_methods,omitempty"`
	Currencies            []string                  `json:"currencies,omitempty"`
	Limits                map[string]map[string]any `json:"limits,omitempty"`
	Fees                  []ConnectionFee           `json:"fees,omitempty"`
	Settings              map[string]any            `json:"settings,omitempty"`
	AllowExperimental     bool                      `json:"allow_experimental"`
	CredentialFingerprint string                    `json:"credential_fingerprint,omitempty"`
	WebhookURL            string                    `json:"webhook_url,omitempty"`
	Adapter               *ConnectionAdapter        `json:"adapter,omitempty"`
	VerifiedAt            *time.Time                `json:"verified_at,omitempty"` // set once every check has passed
	CreatedAt             time.Time                 `json:"created_at"`
	UpdatedAt             time.Time                 `json:"updated_at"`
	Livemode              bool                      `json:"livemode"`
}

// ConnectionAdapter identifies the adapter behind a connection.
type ConnectionAdapter struct {
	Code     string `json:"code"`
	Version  string `json:"version"`
	Maturity string `json:"maturity"`
}

// ConnectionFee is one fee rule of a connection.
type ConnectionFee struct {
	Method     PaymentMethodType `json:"method,omitempty"`
	Network    string            `json:"network,omitempty"`
	PercentBps int64             `json:"percent_bps"`
	Fixed      int64             `json:"fixed"`
	TaxBps     int64             `json:"tax_bps,omitempty"`
	Currency   string            `json:"currency,omitempty"`
}

// ConnectionHealth is the per-method circuit breaker state of a connection.
type ConnectionHealth struct {
	ConnectionID string                `json:"connection_id"`
	Methods      []ConnectionHealthRow `json:"methods"`
}

// ConnectionHealthRow is the breaker state for one method. State is one of
// closed, half_open, open, forced_open, forced_closed, degraded.
type ConnectionHealthRow struct {
	Method    string       `json:"method"`
	State     string       `json:"state"`
	OpenedAt  *time.Time   `json:"opened_at,omitempty"`
	Window    HealthWindow `json:"window"`
	UpdatedAt time.Time    `json:"updated_at"`
}

// HealthWindow holds the breaker's rolling window statistics.
type HealthWindow struct {
	Requests         int64   `json:"requests"`
	ProviderFailures int64   `json:"provider_failures"`
	FailureRatio     float64 `json:"failure_ratio"`
	P95Ms            float64 `json:"p95_ms"`
}

// ConnectionCreateParams is the body of POST /v1/admin/connections.
type ConnectionCreateParams struct {
	Params            `json:"-"`
	Provider          string                    `json:"provider"`
	DisplayName       string                    `json:"display_name,omitempty"`
	Environment       string                    `json:"environment,omitempty"`
	Credentials       map[string]string         `json:"credentials"`
	EnabledMethods    []PaymentMethodType       `json:"enabled_methods,omitempty"`
	Currencies        []string                  `json:"currencies,omitempty"`
	Limits            map[string]map[string]any `json:"limits,omitempty"`
	Fees              []ConnectionFee           `json:"fees,omitempty"`
	Settings          map[string]any            `json:"settings,omitempty"`
	AllowExperimental *bool                     `json:"allow_experimental,omitempty"`
	// Status "disabled_for_new_payments" keeps customers away until the connection is tested and enabled.
	// A live connection must send it, unless SkipCheck is set.
	Status ConnectionStatus `json:"status,omitempty"`
	// SkipCheck makes a live connection active before its connection check has passed. It needs
	// SkipCheckReason (10 to 500 characters), which the audit log keeps.
	SkipCheck       bool   `json:"skip_check,omitempty"`
	SkipCheckReason string `json:"skip_check_reason,omitempty"`
}

// ConnectionVerification is what a connection has proved with real traffic.
type ConnectionVerification struct {
	ConnectionID string            `json:"connection_id"`
	Verified     bool              `json:"verified"`
	VerifiedAt   *time.Time        `json:"verified_at,omitempty"`
	Checks       []ConnectionCheck `json:"checks"`
	Livemode     bool              `json:"livemode"`
}

// ConnectionCheck is one check: credentials, payment, webhook, status_lookup or refund.
type ConnectionCheck struct {
	Name      string     `json:"name"`
	Status    string     `json:"status"` // passed, pending or failed
	PassedAt  *time.Time `json:"passed_at,omitempty"`
	Message   string     `json:"message,omitempty"`
	PaymentID string     `json:"payment_id,omitempty"`
	RefundID  string     `json:"refund_id,omitempty"`
}

// ConnectionTestPaymentParams is the body of POST .../test_payment.
type ConnectionTestPaymentParams struct {
	Params   `json:"-"`
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

// ConnectionUpdateParams is the body of PATCH /v1/admin/connections/{id}.
type ConnectionUpdateParams struct {
	Params            `json:"-"`
	DisplayName       string                    `json:"display_name,omitempty"`
	EnabledMethods    []PaymentMethodType       `json:"enabled_methods,omitempty"`
	Currencies        []string                  `json:"currencies,omitempty"`
	Limits            map[string]map[string]any `json:"limits,omitempty"`
	Fees              []ConnectionFee           `json:"fees,omitempty"`
	Settings          map[string]any            `json:"settings,omitempty"`
	AllowExperimental *bool                     `json:"allow_experimental,omitempty"`
}

// ConnectionRotateCredentialsParams is the body of POST .../rotate_credentials.
type ConnectionRotateCredentialsParams struct {
	Params       `json:"-"`
	Credentials  map[string]string `json:"credentials"`
	OverlapHours int               `json:"overlap_hours,omitempty"`
}

// HealthOverrideParams is the body of POST .../health/override. State is
// forced_open, forced_closed or auto.
type HealthOverrideParams struct {
	Params `json:"-"`
	Method string `json:"method"`
	State  string `json:"state"`
}

// ConnectionsService accesses /v1/admin/connections.
type ConnectionsService struct{ c *Client }

// Create creates a provider connection.
func (s *ConnectionsService) Create(ctx context.Context, params *ConnectionCreateParams, opts ...RequestOption) (*Connection, error) {
	return doObj[Connection](ctx, s.c, http.MethodPost, "/v1/admin/connections", nil, params, opts)
}

// Retrieve fetches a connection.
func (s *ConnectionsService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*Connection, error) {
	return doObj[Connection](ctx, s.c, http.MethodGet, pathf("/v1/admin/connections/%s", id), nil, nil, opts)
}

// List returns one page of connections.
func (s *ConnectionsService) List(ctx context.Context, params *ListParams, opts ...RequestOption) (*List[Connection], error) {
	return getList[Connection](ctx, s.c, "/v1/admin/connections", encodeQuery(params), opts)
}

// Iter iterates over all connections.
func (s *ConnectionsService) Iter(ctx context.Context, params *ListParams, opts ...RequestOption) *Iter[Connection] {
	return iterList[Connection](ctx, s.c, "/v1/admin/connections", encodeQuery(params), opts)
}

// Update updates a connection (PATCH).
func (s *ConnectionsService) Update(ctx context.Context, id string, params *ConnectionUpdateParams, opts ...RequestOption) (*Connection, error) {
	return doObj[Connection](ctx, s.c, http.MethodPatch, pathf("/v1/admin/connections/%s", id), nil, params, opts)
}

// Validate validates the connection's credentials at the provider.
func (s *ConnectionsService) Validate(ctx context.Context, id string, opts ...RequestOption) (*ValidationResult, error) {
	return doObj[ValidationResult](ctx, s.c, http.MethodPost, pathf("/v1/admin/connections/%s/validate", id), nil, nil, opts)
}

// RotateCredentials replaces credentials; old ones keep verifying webhooks for OverlapHours.
func (s *ConnectionsService) RotateCredentials(ctx context.Context, id string, params *ConnectionRotateCredentialsParams, opts ...RequestOption) (*Connection, error) {
	return doObj[Connection](ctx, s.c, http.MethodPost, pathf("/v1/admin/connections/%s/rotate_credentials", id), nil, params, opts)
}

// Disable disables a connection.
func (s *ConnectionsService) Disable(ctx context.Context, id string, opts ...RequestOption) (*Connection, error) {
	return doObj[Connection](ctx, s.c, http.MethodPost, pathf("/v1/admin/connections/%s/disable", id), nil, nil, opts)
}

// Enable re-enables a connection. A live one must have passed its connection check, or the call
// fails with connection_not_verified (see EnableSkippingCheck).
func (s *ConnectionsService) Enable(ctx context.Context, id string, opts ...RequestOption) (*Connection, error) {
	return doObj[Connection](ctx, s.c, http.MethodPost, pathf("/v1/admin/connections/%s/enable", id), nil, nil, opts)
}

// EnableSkippingCheck enables a live connection whose connection check has not passed. reason
// (10 to 500 characters) says why customers may use it now; the audit log keeps it.
func (s *ConnectionsService) EnableSkippingCheck(ctx context.Context, id, reason string, opts ...RequestOption) (*Connection, error) {
	body := map[string]any{"skip_check": true, "skip_check_reason": reason}
	return doObj[Connection](ctx, s.c, http.MethodPost, pathf("/v1/admin/connections/%s/enable", id), nil, body, opts)
}

// Health returns per-method breaker health.
func (s *ConnectionsService) Health(ctx context.Context, id string, opts ...RequestOption) (*ConnectionHealth, error) {
	return doObj[ConnectionHealth](ctx, s.c, http.MethodGet, pathf("/v1/admin/connections/%s/health", id), nil, nil, opts)
}

// OverrideHealth forces a method's breaker open/closed or returns it to auto.
func (s *ConnectionsService) OverrideHealth(ctx context.Context, id string, params *HealthOverrideParams, opts ...RequestOption) (*ConnectionHealth, error) {
	return doObj[ConnectionHealth](ctx, s.c, http.MethodPost, pathf("/v1/admin/connections/%s/health/override", id), nil, params, opts)
}

// Capabilities returns the connection's adapter capabilities (shape defined by
// the adapter contract; returned as a generic map).
func (s *ConnectionsService) Capabilities(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	out := map[string]any{}
	if err := s.c.call(ctx, http.MethodGet, pathf("/v1/admin/connections/%s/capabilities", id), nil, nil, &out, opts); err != nil {
		return nil, err
	}
	return out, nil
}

// Verification returns what the connection has proved with real traffic.
func (s *ConnectionsService) Verification(ctx context.Context, id string, opts ...RequestOption) (*ConnectionVerification, error) {
	return doObj[ConnectionVerification](ctx, s.c, http.MethodGet, pathf("/v1/admin/connections/%s/verification", id), nil, nil, opts)
}

// TestPayment creates a checkout session whose payment can only use this connection: open its URL
// and pay. Live mode takes real money.
func (s *ConnectionsService) TestPayment(ctx context.Context, id string, params *ConnectionTestPaymentParams, opts ...RequestOption) (*CheckoutSession, error) {
	return doObj[CheckoutSession](ctx, s.c, http.MethodPost, pathf("/v1/admin/connections/%s/test_payment", id), nil, params, opts)
}

// ===================== Routing =====================

// RoutingPolicy is a routing policy with its draft document and versions.
type RoutingPolicy struct {
	ID            string                 `json:"id"`
	Object        string                 `json:"object"`
	Name          string                 `json:"name"`
	Description   string                 `json:"description,omitempty"`
	ActiveVersion *int                   `json:"active_version,omitempty"`
	Draft         map[string]any         `json:"draft,omitempty"`
	Versions      []RoutingPolicyVersion `json:"versions,omitempty"`
	CreatedAt     time.Time              `json:"created_at"`
}

// RoutingPolicyVersion is an immutable activated version.
type RoutingPolicyVersion struct {
	Version        int       `json:"version"`
	CreatedBy      string    `json:"created_by,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	DocumentSHA256 string    `json:"document_sha256,omitempty"`
}

// RoutingPolicyParams is the body of POST and PUT /v1/admin/routing_policies.
// Draft is the policy document (06 §6.3).
type RoutingPolicyParams struct {
	Params      `json:"-"`
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
	Draft       map[string]any `json:"draft,omitempty"`
}

// RoutingRollbackParams is the body of POST .../rollback.
type RoutingRollbackParams struct {
	Params  `json:"-"`
	Version int `json:"version"`
}

// RoutingSimulateParams is the body of POST /v1/admin/routing/simulate.
type RoutingSimulateParams struct {
	Params   `json:"-"`
	Payment  RoutingSimulatePayment `json:"payment"`
	PolicyID string                 `json:"policy_id,omitempty"`
	Document map[string]any         `json:"document,omitempty"`
}

// RoutingSimulatePayment is the sample payment for a simulation.
type RoutingSimulatePayment struct {
	Amount        int64             `json:"amount"`
	Currency      string            `json:"currency"`
	PaymentMethod *PaymentMethod    `json:"payment_method,omitempty"`
	Customer      *CustomerInput    `json:"customer,omitempty"`
	Metadata      map[string]string `json:"metadata,omitempty"`
	Channel       string            `json:"channel,omitempty"`
}

// RoutingDecision is a routing decision record (06 §6.11).
type RoutingDecision struct {
	ID            string             `json:"id,omitempty"`
	PaymentID     string             `json:"payment_id,omitempty"`
	PolicyID      string             `json:"policy_id,omitempty"`
	PolicyVersion int                `json:"policy_version,omitempty"`
	MatchedRule   string             `json:"matched_rule,omitempty"`
	Strategy      string             `json:"strategy,omitempty"`
	Candidates    []RoutingCandidate `json:"candidates"`
	Excluded      []RoutingExclusion `json:"excluded,omitempty"`
	Risk          map[string]any     `json:"risk,omitempty"`
	RandomDraw    *float64           `json:"random_draw,omitempty"`
	EvaluatedAt   *time.Time         `json:"evaluated_at,omitempty"`
	EvaluationMs  float64            `json:"evaluation_ms,omitempty"`
	Explanation   json.RawMessage    `json:"explanation,omitempty"`
}

// RoutingCandidate is a ranked eligible connection.
type RoutingCandidate struct {
	ConnectionID string  `json:"connection_id"`
	Rank         int     `json:"rank"`
	Health       string  `json:"health,omitempty"`
	EstimatedFee float64 `json:"estimated_fee"`
}

// RoutingExclusion is a connection excluded from routing, with the reason.
type RoutingExclusion struct {
	ConnectionID string     `json:"connection_id"`
	Reason       string     `json:"reason"`
	Since        *time.Time `json:"since,omitempty"`
}

// RoutingPoliciesService accesses /v1/admin/routing_policies and routing/simulate.
type RoutingPoliciesService struct{ c *Client }

// Create creates a routing policy draft.
func (s *RoutingPoliciesService) Create(ctx context.Context, params *RoutingPolicyParams, opts ...RequestOption) (*RoutingPolicy, error) {
	return doObj[RoutingPolicy](ctx, s.c, http.MethodPost, "/v1/admin/routing_policies", nil, params, opts)
}

// Retrieve fetches a routing policy.
func (s *RoutingPoliciesService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*RoutingPolicy, error) {
	return doObj[RoutingPolicy](ctx, s.c, http.MethodGet, pathf("/v1/admin/routing_policies/%s", id), nil, nil, opts)
}

// List returns one page of routing policies.
func (s *RoutingPoliciesService) List(ctx context.Context, params *ListParams, opts ...RequestOption) (*List[RoutingPolicy], error) {
	return getList[RoutingPolicy](ctx, s.c, "/v1/admin/routing_policies", encodeQuery(params), opts)
}

// Iter iterates over all routing policies.
func (s *RoutingPoliciesService) Iter(ctx context.Context, params *ListParams, opts ...RequestOption) *Iter[RoutingPolicy] {
	return iterList[RoutingPolicy](ctx, s.c, "/v1/admin/routing_policies", encodeQuery(params), opts)
}

// Update replaces a policy draft (PUT).
func (s *RoutingPoliciesService) Update(ctx context.Context, id string, params *RoutingPolicyParams, opts ...RequestOption) (*RoutingPolicy, error) {
	return doObj[RoutingPolicy](ctx, s.c, http.MethodPut, pathf("/v1/admin/routing_policies/%s", id), nil, params, opts)
}

// Validate validates the policy draft.
func (s *RoutingPoliciesService) Validate(ctx context.Context, id string, opts ...RequestOption) (*ValidationResult, error) {
	return doObj[ValidationResult](ctx, s.c, http.MethodPost, pathf("/v1/admin/routing_policies/%s/validate", id), nil, nil, opts)
}

// Activate creates an immutable version from the draft and activates it.
func (s *RoutingPoliciesService) Activate(ctx context.Context, id string, opts ...RequestOption) (*RoutingPolicy, error) {
	return doObj[RoutingPolicy](ctx, s.c, http.MethodPost, pathf("/v1/admin/routing_policies/%s/activate", id), nil, nil, opts)
}

// Rollback re-activates an earlier version.
func (s *RoutingPoliciesService) Rollback(ctx context.Context, id string, params *RoutingRollbackParams, opts ...RequestOption) (*RoutingPolicy, error) {
	return doObj[RoutingPolicy](ctx, s.c, http.MethodPost, pathf("/v1/admin/routing_policies/%s/rollback", id), nil, params, opts)
}

// Versions lists a policy's versions.
func (s *RoutingPoliciesService) Versions(ctx context.Context, id string, params *ListParams, opts ...RequestOption) (*List[RoutingPolicyVersion], error) {
	return getList[RoutingPolicyVersion](ctx, s.c, pathf("/v1/admin/routing_policies/%s/versions", id), encodeQuery(params), opts)
}

// Simulate evaluates routing for a sample payment without persisting anything.
func (s *RoutingPoliciesService) Simulate(ctx context.Context, params *RoutingSimulateParams, opts ...RequestOption) (*RoutingDecision, error) {
	return doObj[RoutingDecision](ctx, s.c, http.MethodPost, "/v1/admin/routing/simulate", nil, params, opts)
}

// RoutingDecisionListParams filters GET /v1/admin/routing/decisions.
type RoutingDecisionListParams struct {
	ListParams
	PaymentID string `query:"payment_id"`
}

// RoutingDecisionsService accesses /v1/admin/routing/decisions.
type RoutingDecisionsService struct{ c *Client }

// List returns one page of routing decisions.
func (s *RoutingDecisionsService) List(ctx context.Context, params *RoutingDecisionListParams, opts ...RequestOption) (*List[RoutingDecision], error) {
	return getList[RoutingDecision](ctx, s.c, "/v1/admin/routing/decisions", encodeQuery(params), opts)
}

// Retrieve fetches a routing decision.
func (s *RoutingDecisionsService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*RoutingDecision, error) {
	return doObj[RoutingDecision](ctx, s.c, http.MethodGet, pathf("/v1/admin/routing/decisions/%s", id), nil, nil, opts)
}

// Replay re-evaluates a decision from its stored inputs.
func (s *RoutingDecisionsService) Replay(ctx context.Context, id string, opts ...RequestOption) (*RoutingDecision, error) {
	return doObj[RoutingDecision](ctx, s.c, http.MethodPost, pathf("/v1/admin/routing/decisions/%s/replay", id), nil, nil, opts)
}

// ===================== Webhook endpoints =====================

// WebhookEndpoint is a merchant webhook endpoint.
type WebhookEndpoint struct {
	ID          string   `json:"id"`
	Object      string   `json:"object"`
	URL         string   `json:"url"`
	Events      []string `json:"events"`
	APIVersion  string   `json:"api_version,omitempty"`
	Description string   `json:"description,omitempty"`
	// Status: active, paused, disabled.
	Status string `json:"status"`
	// Secret (whsec_...) is returned only by create and rotate_secret.
	Secret    string    `json:"secret,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Livemode  bool      `json:"livemode"`
}

// WebhookDelivery is one delivery of an event to an endpoint.
type WebhookDelivery struct {
	ID         string `json:"id"`
	Object     string `json:"object,omitempty"`
	EndpointID string `json:"endpoint_id"`
	EventID    string `json:"event_id"`
	EventType  string `json:"event_type"`
	// Status: pending, succeeded, failed, dead.
	Status              string     `json:"status"`
	AttemptCount        int        `json:"attempt_count"`
	NextAttemptAt       *time.Time `json:"next_attempt_at,omitempty"`
	LastStatusCode      int        `json:"last_status_code,omitempty"`
	LastError           string     `json:"last_error,omitempty"`
	LastResponseExcerpt string     `json:"last_response_excerpt,omitempty"`
	DeliveredAt         *time.Time `json:"delivered_at,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
}

// WebhookEndpointParams is the body of POST and PATCH /v1/admin/webhook_endpoints.
type WebhookEndpointParams struct {
	Params      `json:"-"`
	URL         string   `json:"url,omitempty"`
	Events      []string `json:"events,omitempty"`
	APIVersion  string   `json:"api_version,omitempty"`
	Description string   `json:"description,omitempty"`
}

// WebhookRotateSecretParams is the body of POST .../rotate_secret.
type WebhookRotateSecretParams struct {
	Params       `json:"-"`
	OverlapHours int `json:"overlap_hours,omitempty"`
}

// WebhookTestParams is the body of POST .../test.
type WebhookTestParams struct {
	Params    `json:"-"`
	EventType string `json:"event_type"`
}

// WebhookDeliveryListParams filters GET .../deliveries.
type WebhookDeliveryListParams struct {
	ListParams
	Status  string `query:"status"`
	EventID string `query:"event_id"`
}

// WebhookEndpointsService accesses /v1/admin/webhook_endpoints.
type WebhookEndpointsService struct{ c *Client }

// Create creates an endpoint. The response carries Secret once.
func (s *WebhookEndpointsService) Create(ctx context.Context, params *WebhookEndpointParams, opts ...RequestOption) (*WebhookEndpoint, error) {
	return doObj[WebhookEndpoint](ctx, s.c, http.MethodPost, "/v1/admin/webhook_endpoints", nil, params, opts)
}

// Retrieve fetches an endpoint.
func (s *WebhookEndpointsService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*WebhookEndpoint, error) {
	return doObj[WebhookEndpoint](ctx, s.c, http.MethodGet, pathf("/v1/admin/webhook_endpoints/%s", id), nil, nil, opts)
}

// List returns one page of endpoints.
func (s *WebhookEndpointsService) List(ctx context.Context, params *ListParams, opts ...RequestOption) (*List[WebhookEndpoint], error) {
	return getList[WebhookEndpoint](ctx, s.c, "/v1/admin/webhook_endpoints", encodeQuery(params), opts)
}

// Iter iterates over all endpoints.
func (s *WebhookEndpointsService) Iter(ctx context.Context, params *ListParams, opts ...RequestOption) *Iter[WebhookEndpoint] {
	return iterList[WebhookEndpoint](ctx, s.c, "/v1/admin/webhook_endpoints", encodeQuery(params), opts)
}

// Update updates an endpoint (PATCH).
func (s *WebhookEndpointsService) Update(ctx context.Context, id string, params *WebhookEndpointParams, opts ...RequestOption) (*WebhookEndpoint, error) {
	return doObj[WebhookEndpoint](ctx, s.c, http.MethodPatch, pathf("/v1/admin/webhook_endpoints/%s", id), nil, params, opts)
}

// Delete deletes an endpoint.
func (s *WebhookEndpointsService) Delete(ctx context.Context, id string, opts ...RequestOption) error {
	return s.c.call(ctx, http.MethodDelete, pathf("/v1/admin/webhook_endpoints/%s", id), nil, nil, nil, opts)
}

// RotateSecret issues a new signing secret; the old one keeps signing for OverlapHours.
func (s *WebhookEndpointsService) RotateSecret(ctx context.Context, id string, params *WebhookRotateSecretParams, opts ...RequestOption) (*WebhookEndpoint, error) {
	return doObj[WebhookEndpoint](ctx, s.c, http.MethodPost, pathf("/v1/admin/webhook_endpoints/%s/rotate_secret", id), nil, params, opts)
}

// Test sends a test event to the endpoint.
func (s *WebhookEndpointsService) Test(ctx context.Context, id string, params *WebhookTestParams, opts ...RequestOption) (*WebhookDelivery, error) {
	return doObj[WebhookDelivery](ctx, s.c, http.MethodPost, pathf("/v1/admin/webhook_endpoints/%s/test", id), nil, params, opts)
}

// Pause pauses deliveries to the endpoint.
func (s *WebhookEndpointsService) Pause(ctx context.Context, id string, opts ...RequestOption) (*WebhookEndpoint, error) {
	return doObj[WebhookEndpoint](ctx, s.c, http.MethodPost, pathf("/v1/admin/webhook_endpoints/%s/pause", id), nil, nil, opts)
}

// Resume resumes deliveries to the endpoint.
func (s *WebhookEndpointsService) Resume(ctx context.Context, id string, opts ...RequestOption) (*WebhookEndpoint, error) {
	return doObj[WebhookEndpoint](ctx, s.c, http.MethodPost, pathf("/v1/admin/webhook_endpoints/%s/resume", id), nil, nil, opts)
}

// Deliveries returns one page of the endpoint's deliveries.
func (s *WebhookEndpointsService) Deliveries(ctx context.Context, id string, params *WebhookDeliveryListParams, opts ...RequestOption) (*List[WebhookDelivery], error) {
	return getList[WebhookDelivery](ctx, s.c, pathf("/v1/admin/webhook_endpoints/%s/deliveries", id), encodeQuery(params), opts)
}

// IterDeliveries iterates over all of the endpoint's deliveries.
func (s *WebhookEndpointsService) IterDeliveries(ctx context.Context, id string, params *WebhookDeliveryListParams, opts ...RequestOption) *Iter[WebhookDelivery] {
	return iterList[WebhookDelivery](ctx, s.c, pathf("/v1/admin/webhook_endpoints/%s/deliveries", id), encodeQuery(params), opts)
}

// ===================== Alerts =====================

// Alert is something that needs attention; it ends by itself when the problem is gone.
type Alert struct {
	ID     string `json:"id"`
	Object string `json:"object"`
	// Kind is for example breaker_open or dispute_deadline; new kinds can be added.
	Kind     string         `json:"kind"`
	Severity string         `json:"severity"` // warning or critical
	Status   string         `json:"status"`   // open or ended
	Summary  string         `json:"summary"`
	Details  map[string]any `json:"details"`
	URL      string         `json:"url"` // the affected object in the dashboard
	OpenedAt time.Time      `json:"opened_at"`
	EndedAt  *time.Time     `json:"ended_at"`
	Livemode bool           `json:"livemode"`
}

// AlertListParams filters GET /v1/admin/alerts.
type AlertListParams struct {
	ListParams
	Status string `query:"status"` // open or ended
}

// AlertsService accesses /v1/admin/alerts.
type AlertsService struct{ c *Client }

// List returns one page of alerts, newest first.
func (s *AlertsService) List(ctx context.Context, params *AlertListParams, opts ...RequestOption) (*List[Alert], error) {
	return getList[Alert](ctx, s.c, "/v1/admin/alerts", encodeQuery(params), opts)
}

// Iter iterates over all alerts.
func (s *AlertsService) Iter(ctx context.Context, params *AlertListParams, opts ...RequestOption) *Iter[Alert] {
	return iterList[Alert](ctx, s.c, "/v1/admin/alerts", encodeQuery(params), opts)
}

// AlertChannel is where alerts are sent. Secret is returned only when a webhook channel is created.
type AlertChannel struct {
	ID          string     `json:"id"`
	Object      string     `json:"object"`
	Type        string     `json:"type"` // email, slack, teams or webhook
	Name        string     `json:"name"`
	Target      string     `json:"target"` // the e-mail address, or the host of the URL
	Alerts      []string   `json:"alerts"`
	Status      string     `json:"status"` // active or paused
	LastSentAt  *time.Time `json:"last_sent_at"`
	LastError   string     `json:"last_error"`
	LastErrorAt *time.Time `json:"last_error_at"`
	Livemode    bool       `json:"livemode"`
	CreatedAt   time.Time  `json:"created_at"`
	Secret      string     `json:"secret,omitempty"`
}

// AlertChannelCreateParams is the body of POST /v1/admin/alert_channels.
type AlertChannelCreateParams struct {
	Params `json:"-"`
	Type   string   `json:"type"`
	Name   string   `json:"name"`
	Email  string   `json:"email,omitempty"`  // for email
	URL    string   `json:"url,omitempty"`    // for slack, teams and webhook
	Alerts []string `json:"alerts,omitempty"` // default: every alert
}

// AlertChannelUpdateParams is the body of PATCH /v1/admin/alert_channels/{id}.
type AlertChannelUpdateParams struct {
	Params `json:"-"`
	Name   string   `json:"name,omitempty"`
	Alerts []string `json:"alerts,omitempty"`
	Status string   `json:"status,omitempty"` // active or paused
}

// AlertChannelTest is the result of a test message.
type AlertChannelTest struct {
	Object string `json:"object"`
	Sent   bool   `json:"sent"`
	Error  string `json:"error"`
}

// AlertChannelsService accesses /v1/admin/alert_channels.
type AlertChannelsService struct{ c *Client }

// Create creates a channel.
func (s *AlertChannelsService) Create(ctx context.Context, params *AlertChannelCreateParams, opts ...RequestOption) (*AlertChannel, error) {
	return doObj[AlertChannel](ctx, s.c, http.MethodPost, "/v1/admin/alert_channels", nil, params, opts)
}

// List returns one page of channels.
func (s *AlertChannelsService) List(ctx context.Context, params *ListParams, opts ...RequestOption) (*List[AlertChannel], error) {
	return getList[AlertChannel](ctx, s.c, "/v1/admin/alert_channels", encodeQuery(params), opts)
}

// Update updates a channel (PATCH).
func (s *AlertChannelsService) Update(ctx context.Context, id string, params *AlertChannelUpdateParams, opts ...RequestOption) (*AlertChannel, error) {
	return doObj[AlertChannel](ctx, s.c, http.MethodPatch, pathf("/v1/admin/alert_channels/%s", id), nil, params, opts)
}

// Delete deletes a channel.
func (s *AlertChannelsService) Delete(ctx context.Context, id string, opts ...RequestOption) error {
	return s.c.call(ctx, http.MethodDelete, pathf("/v1/admin/alert_channels/%s", id), nil, nil, nil, opts)
}

// Test sends a test message.
func (s *AlertChannelsService) Test(ctx context.Context, id string, opts ...RequestOption) (*AlertChannelTest, error) {
	return doObj[AlertChannelTest](ctx, s.c, http.MethodPost, pathf("/v1/admin/alert_channels/%s/test", id), nil, nil, opts)
}

// ===================== Customer messages =====================

// Message kinds a message endpoint can ask for.
const (
	MessageKindPaymentLink               = "payment_link"
	MessageKindPaymentLinkReminder       = "payment_link_reminder"
	MessageKindSubscriptionApproval      = "subscription_approval"
	MessageKindSubscriptionStarted       = "subscription_started"
	MessageKindSubscriptionPaymentFailed = "subscription_payment_failed"
	MessageKindSubscriptionCancelled     = "subscription_cancelled"
	MessageKindSubscriptionContinues     = "subscription_continues"
	MessageKindSubscriptionPriceChange   = "subscription_price_change"
	MessageKindReceipt                   = "receipt"
	MessageKindTest                      = "test" // only sent by MessageEndpointsService.Test
)

// MessageEndpoint is the merchant's https endpoint for SMS or WhatsApp messages to customers.
// PayMesh posts each message there (CustomerMessagePayload, signed like a webhook) and the
// endpoint sends it with the merchant's own provider. Secret is returned only by Create.
type MessageEndpoint struct {
	ID          string     `json:"id"`
	Object      string     `json:"object"`
	Channel     string     `json:"channel"` // sms or whatsapp
	Target      string     `json:"target"`  // the host of the URL; the URL itself is kept secret
	Kinds       []string   `json:"kinds"`
	Status      string     `json:"status"` // active or paused
	LastSentAt  *time.Time `json:"last_sent_at"`
	LastError   string     `json:"last_error"`
	LastErrorAt *time.Time `json:"last_error_at"`
	Livemode    bool       `json:"livemode"`
	CreatedAt   time.Time  `json:"created_at"`
	Secret      string     `json:"secret,omitempty"`
	Deleted     bool       `json:"deleted,omitempty"`
}

// MessageEndpointCreateParams is the body of POST /v1/admin/message_endpoints.
type MessageEndpointCreateParams struct {
	Params  `json:"-"`
	URL     string   `json:"url"`     // https, public, as for webhook endpoints
	Channel string   `json:"channel"` // sms or whatsapp; one endpoint per channel and environment
	Kinds   []string `json:"kinds"`   // at least one MessageKind*
}

// MessageEndpointUpdateParams is the body of PATCH /v1/admin/message_endpoints/{id}.
type MessageEndpointUpdateParams struct {
	Params `json:"-"`
	Kinds  []string `json:"kinds,omitempty"`
	Status string   `json:"status,omitempty"` // active or paused
}

// MessageEndpointTestParams is the body of POST /v1/admin/message_endpoints/{id}/test.
type MessageEndpointTestParams struct {
	Params `json:"-"`
	To     string `json:"to"` // a phone number in international format, such as +919800000000
}

// MessageEndpointTest is the result of a test message.
type MessageEndpointTest struct {
	Object    string `json:"object"`
	MessageID string `json:"message_id"`
	Delivered bool   `json:"delivered"`
	Error     string `json:"error"`
}

// MessageEndpointsService accesses /v1/admin/message_endpoints.
type MessageEndpointsService struct{ c *Client }

// Create registers the endpoint of a channel. The returned Secret is shown only once.
func (s *MessageEndpointsService) Create(ctx context.Context, params *MessageEndpointCreateParams, opts ...RequestOption) (*MessageEndpoint, error) {
	return doObj[MessageEndpoint](ctx, s.c, http.MethodPost, "/v1/admin/message_endpoints", nil, params, opts)
}

// List returns the endpoints of this environment (at most one per channel).
func (s *MessageEndpointsService) List(ctx context.Context, opts ...RequestOption) (*List[MessageEndpoint], error) {
	return getList[MessageEndpoint](ctx, s.c, "/v1/admin/message_endpoints", nil, opts)
}

// Update changes the kinds or pauses an endpoint (PATCH).
func (s *MessageEndpointsService) Update(ctx context.Context, id string, params *MessageEndpointUpdateParams, opts ...RequestOption) (*MessageEndpoint, error) {
	return doObj[MessageEndpoint](ctx, s.c, http.MethodPatch, pathf("/v1/admin/message_endpoints/%s", id), nil, params, opts)
}

// Delete deletes an endpoint; messages still queued for it are given up.
func (s *MessageEndpointsService) Delete(ctx context.Context, id string, opts ...RequestOption) (*MessageEndpoint, error) {
	return doObj[MessageEndpoint](ctx, s.c, http.MethodDelete, pathf("/v1/admin/message_endpoints/%s", id), nil, nil, opts)
}

// Test sends a message of kind test to params.To at once and reports whether the endpoint accepted it.
func (s *MessageEndpointsService) Test(ctx context.Context, id string, params *MessageEndpointTestParams, opts ...RequestOption) (*MessageEndpointTest, error) {
	return doObj[MessageEndpointTest](ctx, s.c, http.MethodPost, pathf("/v1/admin/message_endpoints/%s/test", id), nil, params, opts)
}

// CustomerMessage is a message sent to a customer: the phone number is masked and the text is not kept.
type CustomerMessage struct {
	ID         string     `json:"id"`
	Object     string     `json:"object"`
	EndpointID string     `json:"endpoint_id"`
	Channel    string     `json:"channel"` // sms or whatsapp
	Kind       string     `json:"kind"`
	ObjectType string     `json:"object_type"` // payment_link, subscription, payment or message_endpoint
	ObjectID   string     `json:"object_id"`
	To         string     `json:"to"`     // masked
	Status     string     `json:"status"` // queued, sent or failed
	Attempts   int        `json:"attempts"`
	LastError  string     `json:"last_error"`
	Livemode   bool       `json:"livemode"`
	CreatedAt  time.Time  `json:"created_at"`
	SentAt     *time.Time `json:"sent_at"`
}

// CustomerMessagePayload is what a message endpoint receives. Text is ready to send as SMS; for
// WhatsApp use Template (the kind) and Variables with an approved template. Dedupe on ID. Verify
// and parse it with webhook.ConstructCustomerMessage.
type CustomerMessagePayload struct {
	ID         string            `json:"id"`
	Object     string            `json:"object"`
	Kind       string            `json:"kind"`
	Channel    string            `json:"channel"`
	To         string            `json:"to"` // in international format
	Text       string            `json:"text"`
	Template   string            `json:"template"`
	Variables  map[string]string `json:"variables"`
	ObjectType string            `json:"object_type"`
	ObjectID   string            `json:"object_id"`
	Livemode   bool              `json:"livemode"`
	CreatedAt  time.Time         `json:"created_at"`
}

// CustomerMessageListParams filters GET /v1/admin/customer_messages.
type CustomerMessageListParams struct {
	ListParams
	Status   string `query:"status"`    // queued, sent or failed
	ObjectID string `query:"object_id"` // messages about this payment link, subscription or payment
}

// CustomerMessagesService accesses /v1/admin/customer_messages.
type CustomerMessagesService struct{ c *Client }

// List returns one page of messages, newest first.
func (s *CustomerMessagesService) List(ctx context.Context, params *CustomerMessageListParams, opts ...RequestOption) (*List[CustomerMessage], error) {
	return getList[CustomerMessage](ctx, s.c, "/v1/admin/customer_messages", encodeQuery(params), opts)
}

// Iter iterates over all messages.
func (s *CustomerMessagesService) Iter(ctx context.Context, params *CustomerMessageListParams, opts ...RequestOption) *Iter[CustomerMessage] {
	return iterList[CustomerMessage](ctx, s.c, "/v1/admin/customer_messages", encodeQuery(params), opts)
}

// AdminEventsService accesses /v1/admin/events.
type AdminEventsService struct{ c *Client }

// EventRedeliverParams is the body of POST /v1/admin/events/{id}/redeliver.
type EventRedeliverParams struct {
	Params     `json:"-"`
	EndpointID string `json:"endpoint_id"`
}

// Redeliver re-sends an event (same event ID) to an endpoint.
func (s *AdminEventsService) Redeliver(ctx context.Context, eventID string, params *EventRedeliverParams, opts ...RequestOption) (*WebhookDelivery, error) {
	return doObj[WebhookDelivery](ctx, s.c, http.MethodPost, pathf("/v1/admin/events/%s/redeliver", eventID), nil, params, opts)
}

// ===================== API keys =====================

// APIKey is an API key. Secret is returned only by create and roll.
type APIKey struct {
	ID     string `json:"id"`
	Object string `json:"object"`
	Name   string `json:"name"`
	// Kind: secret, restricted, publishable.
	Kind        string     `json:"kind"`
	Environment string     `json:"environment"`
	Scopes      []string   `json:"scopes,omitempty"`
	IPAllowlist []string   `json:"ip_allowlist,omitempty"`
	Prefix      string     `json:"prefix"`
	Secret      string     `json:"secret,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	// DailyRefundLimit caps the refunds this key may create in any 24 hours, in minor units
	// of the refund's currency; nil means no limit.
	DailyRefundLimit *int64    `json:"daily_refund_limit,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// APIKeyCreateParams is the body of POST /v1/admin/api_keys.
type APIKeyCreateParams struct {
	Params      `json:"-"`
	Name        string     `json:"name"`
	Kind        string     `json:"kind,omitempty"`
	Environment string     `json:"environment,omitempty"`
	Scopes      []string   `json:"scopes,omitempty"`
	IPAllowlist []string   `json:"ip_allowlist,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	// DailyRefundLimit sets a rolling 24-hour refund cap for the key (minor units). Rolling the
	// key keeps it; APIKeysService.Update changes it.
	DailyRefundLimit *int64 `json:"daily_refund_limit,omitempty"`
}

// APIKeyUpdateParams is the body of PATCH /v1/admin/api_keys/{id}. Nil fields stay as they are;
// scopes and kind never change.
type APIKeyUpdateParams struct {
	Params `json:"-"`
	Name   *string `json:"name,omitempty"`
	// DailyRefundLimit sets the key's rolling 24-hour refund cap (minor units).
	DailyRefundLimit *int64 `json:"daily_refund_limit,omitempty"`
	// RemoveDailyRefundLimit removes the cap (sends daily_refund_limit: null); it wins over
	// DailyRefundLimit.
	RemoveDailyRefundLimit bool `json:"-"`
	// IPAllowlist replaces the allowlist; a pointer to an empty slice removes it.
	IPAllowlist *[]string `json:"ip_allowlist,omitempty"`
}

// MarshalJSON sends daily_refund_limit: null for RemoveDailyRefundLimit.
func (p *APIKeyUpdateParams) MarshalJSON() ([]byte, error) {
	type plain APIKeyUpdateParams
	if !p.RemoveDailyRefundLimit {
		return json.Marshal((*plain)(p))
	}
	return json.Marshal(struct {
		*plain
		DailyRefundLimit *int64 `json:"daily_refund_limit"`
	}{plain: (*plain)(p)})
}

// APIKeyRollParams is the body of POST /v1/admin/api_keys/{id}/roll. The old key
// stays valid for up to 7 days (REQ-AUTH-003). Field name is not pinned by the
// specification; use Params.Extra if the server expects a different one.
type APIKeyRollParams struct {
	Params `json:"-"`
	// OldKeyExpiresInHours is how long the old key keeps working (0-168).
	OldKeyExpiresInHours *int `json:"old_key_expires_in_hours,omitempty"`
}

// APIKeysService accesses /v1/admin/api_keys.
type APIKeysService struct{ c *Client }

// Create creates an API key. The response carries Secret once.
func (s *APIKeysService) Create(ctx context.Context, params *APIKeyCreateParams, opts ...RequestOption) (*APIKey, error) {
	return doObj[APIKey](ctx, s.c, http.MethodPost, "/v1/admin/api_keys", nil, params, opts)
}

// List returns one page of API keys.
func (s *APIKeysService) List(ctx context.Context, params *ListParams, opts ...RequestOption) (*List[APIKey], error) {
	return getList[APIKey](ctx, s.c, "/v1/admin/api_keys", encodeQuery(params), opts)
}

// Iter iterates over all API keys.
func (s *APIKeysService) Iter(ctx context.Context, params *ListParams, opts ...RequestOption) *Iter[APIKey] {
	return iterList[APIKey](ctx, s.c, "/v1/admin/api_keys", encodeQuery(params), opts)
}

// Update renames a key or changes its refund limit and IP allowlist. The refund limit and the
// allowlist also apply to the old key of a roll while it still works.
func (s *APIKeysService) Update(ctx context.Context, id string, params *APIKeyUpdateParams, opts ...RequestOption) (*APIKey, error) {
	return doObj[APIKey](ctx, s.c, http.MethodPatch, pathf("/v1/admin/api_keys/%s", id), nil, params, opts)
}

// Roll issues a replacement key. params may be nil.
func (s *APIKeysService) Roll(ctx context.Context, id string, params *APIKeyRollParams, opts ...RequestOption) (*APIKey, error) {
	return doObj[APIKey](ctx, s.c, http.MethodPost, pathf("/v1/admin/api_keys/%s/roll", id), nil, params, opts)
}

// Delete revokes an API key.
func (s *APIKeysService) Delete(ctx context.Context, id string, opts ...RequestOption) (*APIKey, error) {
	return doObj[APIKey](ctx, s.c, http.MethodDelete, pathf("/v1/admin/api_keys/%s", id), nil, nil, opts)
}

// ===================== Reconciliation =====================

// ReconciliationRun is a reconciliation run.
type ReconciliationRun struct {
	ID           string `json:"id"`
	Object       string `json:"object"`
	ConnectionID string `json:"connection_id"`
	// Source: provider_api or file.
	Source      string    `json:"source"`
	FileID      string    `json:"file_id,omitempty"`
	PeriodStart time.Time `json:"period_start"`
	PeriodEnd   time.Time `json:"period_end"`
	// Status: queued, running, completed, failed.
	Status  string                    `json:"status"`
	Summary *ReconciliationRunSummary `json:"summary,omitempty"`
	// Origin says who started the run: ReconciliationOriginManual,
	// ReconciliationOriginScheduled or ReconciliationOriginProviderReport.
	Origin      string     `json:"origin,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// Reconciliation run origins.
const (
	// ReconciliationOriginManual: started on request.
	ReconciliationOriginManual = "manual"
	// ReconciliationOriginScheduled: started by the daily schedule.
	ReconciliationOriginScheduled = "scheduled"
	// ReconciliationOriginProviderReport: a report the provider announced, downloaded and
	// imported by PayMesh.
	ReconciliationOriginProviderReport = "provider_report"
)

// ReconciliationRunSummary aggregates a completed run.
type ReconciliationRunSummary struct {
	Counts        map[string]int64 `json:"counts,omitempty"`
	Amounts       map[string]int64 `json:"amounts,omitempty"`
	FeesActual    int64            `json:"fees_actual"`
	FeesEstimated int64            `json:"fees_estimated"`
	NetSettled    int64            `json:"net_settled"`
}

// ReconciliationItem is one matched/unmatched row of a run.
type ReconciliationItem struct {
	ID                string         `json:"id"`
	Object            string         `json:"object,omitempty"`
	RunID             string         `json:"run_id"`
	Outcome           string         `json:"outcome"`
	PayMeshObjectType string         `json:"paymesh_object_type,omitempty"`
	PayMeshObjectID   string         `json:"paymesh_object_id,omitempty"`
	Details           map[string]any `json:"details,omitempty"`
	Resolution        string         `json:"resolution,omitempty"`
	ResolvedBy        string         `json:"resolved_by,omitempty"`
	ResolvedAt        *time.Time     `json:"resolved_at,omitempty"`
	Note              string         `json:"note,omitempty"`
}

// ReconciliationRunCreateParams is the body of POST /v1/admin/reconciliation/runs.
type ReconciliationRunCreateParams struct {
	Params       `json:"-"`
	ConnectionID string    `json:"connection_id"`
	Source       string    `json:"source"`
	PeriodStart  time.Time `json:"period_start"`
	PeriodEnd    time.Time `json:"period_end"`
	FileID       string    `json:"file_id,omitempty"`
}

// ReconciliationRunListParams filters GET /v1/admin/reconciliation/runs.
type ReconciliationRunListParams struct {
	ListParams
	ConnectionID string `query:"connection_id"`
	Status       string `query:"status"`
}

// ReconciliationItemListParams filters GET .../runs/{id}/items.
type ReconciliationItemListParams struct {
	ListParams
	Outcome string `query:"outcome"`
}

// ReconciliationResolveParams is the body of POST .../items/{id}/resolve.
type ReconciliationResolveParams struct {
	Params     `json:"-"`
	Resolution string `json:"resolution"`
	Note       string `json:"note,omitempty"`
}

// FeeAuditParams are query params for GET /v1/admin/reconciliation/fee_audit.
type FeeAuditParams struct {
	ConnectionID string     `query:"connection_id"`
	From         *time.Time `query:"from"`
	To           *time.Time `query:"to"`
}

// ReconciliationService accesses /v1/admin/reconciliation.
type ReconciliationService struct{ c *Client }

// CreateRun starts a reconciliation run.
func (s *ReconciliationService) CreateRun(ctx context.Context, params *ReconciliationRunCreateParams, opts ...RequestOption) (*ReconciliationRun, error) {
	return doObj[ReconciliationRun](ctx, s.c, http.MethodPost, "/v1/admin/reconciliation/runs", nil, params, opts)
}

// RetrieveRun fetches a run.
func (s *ReconciliationService) RetrieveRun(ctx context.Context, id string, opts ...RequestOption) (*ReconciliationRun, error) {
	return doObj[ReconciliationRun](ctx, s.c, http.MethodGet, pathf("/v1/admin/reconciliation/runs/%s", id), nil, nil, opts)
}

// ListRuns returns one page of runs.
func (s *ReconciliationService) ListRuns(ctx context.Context, params *ReconciliationRunListParams, opts ...RequestOption) (*List[ReconciliationRun], error) {
	return getList[ReconciliationRun](ctx, s.c, "/v1/admin/reconciliation/runs", encodeQuery(params), opts)
}

// IterRuns iterates over all runs.
func (s *ReconciliationService) IterRuns(ctx context.Context, params *ReconciliationRunListParams, opts ...RequestOption) *Iter[ReconciliationRun] {
	return iterList[ReconciliationRun](ctx, s.c, "/v1/admin/reconciliation/runs", encodeQuery(params), opts)
}

// ListItems returns one page of a run's items.
func (s *ReconciliationService) ListItems(ctx context.Context, runID string, params *ReconciliationItemListParams, opts ...RequestOption) (*List[ReconciliationItem], error) {
	return getList[ReconciliationItem](ctx, s.c, pathf("/v1/admin/reconciliation/runs/%s/items", runID), encodeQuery(params), opts)
}

// IterItems iterates over all of a run's items.
func (s *ReconciliationService) IterItems(ctx context.Context, runID string, params *ReconciliationItemListParams, opts ...RequestOption) *Iter[ReconciliationItem] {
	return iterList[ReconciliationItem](ctx, s.c, pathf("/v1/admin/reconciliation/runs/%s/items", runID), encodeQuery(params), opts)
}

// ResolveItem records a manual resolution for an item.
func (s *ReconciliationService) ResolveItem(ctx context.Context, itemID string, params *ReconciliationResolveParams, opts ...RequestOption) (*ReconciliationItem, error) {
	return doObj[ReconciliationItem](ctx, s.c, http.MethodPost, pathf("/v1/admin/reconciliation/items/%s/resolve", itemID), nil, params, opts)
}

// Settlement is a provider payout. The parts are nil when the provider did not list its
// transactions.
type Settlement struct {
	ID                   string `json:"id"`
	Object               string `json:"object"`
	ConnectionID         string `json:"connection_id"`
	Provider             string `json:"provider"`
	ProviderSettlementID string `json:"provider_settlement_id"`
	// State: in_transit, paid, failed, unknown. Status is the provider's own word.
	State       string     `json:"state"`
	Status      string     `json:"status,omitempty"`
	Currency    string     `json:"currency"`
	Gross       *int64     `json:"gross,omitempty"`
	Refunds     *int64     `json:"refunds,omitempty"`
	Chargebacks *int64     `json:"chargebacks,omitempty"`
	Fees        *int64     `json:"fees,omitempty"`
	Tax         *int64     `json:"tax,omitempty"`
	Adjustments *int64     `json:"adjustments,omitempty"`
	Net         int64      `json:"net"`
	ItemCount   int        `json:"item_count"`
	UTR         string     `json:"utr,omitempty"`
	SettledAt   *time.Time `json:"settled_at,omitempty"`
	// BankStatus: unconfirmed, received, missing. You set it with CheckSettlementBank.
	BankStatus    string     `json:"bank_status"`
	BankNote      string     `json:"bank_note,omitempty"`
	BankCheckedBy string     `json:"bank_checked_by,omitempty"`
	BankCheckedAt *time.Time `json:"bank_checked_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	Livemode      bool       `json:"livemode"`
}

// SettlementTransaction is one transaction of a settlement. PaymentID and RefundID are set when
// PayMesh knows it.
type SettlementTransaction struct {
	ID                string     `json:"id"`
	Object            string     `json:"object"`
	SettlementID      string     `json:"settlement_id"`
	Kind              string     `json:"kind"`
	Amount            int64      `json:"amount"`
	Currency          string     `json:"currency"`
	Fee               *int64     `json:"fee,omitempty"`
	Tax               *int64     `json:"tax,omitempty"`
	Net               *int64     `json:"net,omitempty"`
	ProviderPaymentID string     `json:"provider_payment_id,omitempty"`
	ProviderRefundID  string     `json:"provider_refund_id,omitempty"`
	PaymentID         string     `json:"payment_id,omitempty"`
	RefundID          string     `json:"refund_id,omitempty"`
	OccurredAt        *time.Time `json:"occurred_at,omitempty"`
}

// SettlementListParams filters GET /v1/admin/settlements.
type SettlementListParams struct {
	ListParams
	ConnectionID string `query:"connection_id"`
	State        string `query:"state"`
	BankStatus   string `query:"bank_status"`
}

// SettlementBankCheckParams is the body of POST /v1/admin/settlements/{id}/bank_check.
type SettlementBankCheckParams struct {
	Params `json:"-"`
	// Status: received, missing or unconfirmed.
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

// ListSettlements returns one page of provider payouts, newest first.
func (s *ReconciliationService) ListSettlements(ctx context.Context, params *SettlementListParams, opts ...RequestOption) (*List[Settlement], error) {
	return getList[Settlement](ctx, s.c, "/v1/admin/settlements", encodeQuery(params), opts)
}

// IterSettlements iterates over all provider payouts.
func (s *ReconciliationService) IterSettlements(ctx context.Context, params *SettlementListParams, opts ...RequestOption) *Iter[Settlement] {
	return iterList[Settlement](ctx, s.c, "/v1/admin/settlements", encodeQuery(params), opts)
}

// RetrieveSettlement fetches a payout.
func (s *ReconciliationService) RetrieveSettlement(ctx context.Context, id string, opts ...RequestOption) (*Settlement, error) {
	return doObj[Settlement](ctx, s.c, http.MethodGet, pathf("/v1/admin/settlements/%s", id), nil, nil, opts)
}

// ListSettlementTransactions returns one page of a payout's transactions.
func (s *ReconciliationService) ListSettlementTransactions(ctx context.Context, id string, params *ListParams, opts ...RequestOption) (*List[SettlementTransaction], error) {
	return getList[SettlementTransaction](ctx, s.c, pathf("/v1/admin/settlements/%s/transactions", id), encodeQuery(params), opts)
}

// CheckSettlementBank records whether the payout reached your bank account.
func (s *ReconciliationService) CheckSettlementBank(ctx context.Context, id string, params *SettlementBankCheckParams, opts ...RequestOption) (*Settlement, error) {
	return doObj[Settlement](ctx, s.c, http.MethodPost, pathf("/v1/admin/settlements/%s/bank_check", id), nil, params, opts)
}

// SettlementSummary adds up the payouts of the last 30 days and the payments waiting for one.
func (s *ReconciliationService) SettlementSummary(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	out := map[string]any{}
	if err := s.c.call(ctx, http.MethodGet, "/v1/admin/settlements/summary", nil, nil, &out, opts); err != nil {
		return nil, err
	}
	return out, nil
}

// FeeAudit compares actual and estimated fees (shape not pinned; generic map).
func (s *ReconciliationService) FeeAudit(ctx context.Context, params *FeeAuditParams, opts ...RequestOption) (map[string]any, error) {
	out := map[string]any{}
	if err := s.c.call(ctx, http.MethodGet, "/v1/admin/reconciliation/fee_audit", encodeQuery(params), nil, &out, opts); err != nil {
		return nil, err
	}
	return out, nil
}

// ===================== Analytics =====================

// AnalyticsOverview is the dashboard home summary.
type AnalyticsOverview struct {
	Today struct {
		Payments        int64   `json:"payments"`
		AmountSucceeded int64   `json:"amount_succeeded"`
		SuccessRate     float64 `json:"success_rate"`
	} `json:"today"`
	ByMethod []struct {
		Method      string  `json:"method"`
		SuccessRate float64 `json:"success_rate"`
		N           int64   `json:"n"`
	} `json:"by_method"`
	BreakersOpen []struct {
		ConnectionID string     `json:"connection_id"`
		Method       string     `json:"method"`
		Since        *time.Time `json:"since,omitempty"`
	} `json:"breakers_open"`
	UnknownOutcomes int64 `json:"unknown_outcomes"`
	WebhookHealth   struct {
		Pending   int64 `json:"pending"`
		Failed24h int64 `json:"failed_24h"`
		DLQ       int64 `json:"dlq"`
	} `json:"webhook_health"`
	ReconciliationDiscrepancies int64 `json:"reconciliation_discrepancies"`
}

// AnalyticsSummary is the grouped analytics summary.
type AnalyticsSummary struct {
	From time.Time             `json:"from"`
	To   time.Time             `json:"to"`
	Rows []AnalyticsSummaryRow `json:"rows"`
}

// AnalyticsSummaryRow is one group of the summary.
type AnalyticsSummaryRow struct {
	ConnectionID    string    `json:"connection_id,omitempty"`
	Provider        string    `json:"provider,omitempty"`
	Method          string    `json:"method,omitempty"`
	Attempts        int64     `json:"attempts"`
	Succeeded       int64     `json:"succeeded"`
	Failed          int64     `json:"failed"`
	Abandoned       int64     `json:"abandoned"`
	SuccessRate     float64   `json:"success_rate"`
	SuccessRateCI   []float64 `json:"success_rate_ci,omitempty"`
	EnoughData      bool      `json:"enough_data"`
	LatencyP50Ms    float64   `json:"latency_p50_ms"`
	LatencyP95Ms    float64   `json:"latency_p95_ms"`
	AmountSucceeded int64     `json:"amount_succeeded"`
	EstimatedFees   int64     `json:"estimated_fees"`
}

// AnalyticsTimeseries is a metric over time.
type AnalyticsTimeseries struct {
	Metric   string `json:"metric"`
	Interval string `json:"interval"`
	Points   []struct {
		T     time.Time `json:"t"`
		Value float64   `json:"value"`
		N     int64     `json:"n"`
	} `json:"points"`
}

// AnalyticsSummaryParams are query params for GET /v1/admin/analytics/summary.
type AnalyticsSummaryParams struct {
	From *time.Time `query:"from"`
	To   *time.Time `query:"to"`
	// GroupBy, e.g. "connection,method".
	GroupBy      string `query:"group_by"`
	ConnectionID string `query:"connection_id"`
	Method       string `query:"method"`
}

// AnalyticsTimeseriesParams are query params for GET /v1/admin/analytics/timeseries.
type AnalyticsTimeseriesParams struct {
	// Metric, e.g. "success_rate".
	Metric string `query:"metric"`
	// Interval, e.g. "hour".
	Interval     string     `query:"interval"`
	From         *time.Time `query:"from"`
	To           *time.Time `query:"to"`
	ConnectionID string     `query:"connection_id"`
	Method       string     `query:"method"`
}

// AnalyticsService accesses /v1/admin/analytics.
type AnalyticsService struct{ c *Client }

// Overview returns the dashboard home summary.
func (s *AnalyticsService) Overview(ctx context.Context, opts ...RequestOption) (*AnalyticsOverview, error) {
	return doObj[AnalyticsOverview](ctx, s.c, http.MethodGet, "/v1/admin/analytics/overview", nil, nil, opts)
}

// Summary returns grouped volumes, success rates and latency.
func (s *AnalyticsService) Summary(ctx context.Context, params *AnalyticsSummaryParams, opts ...RequestOption) (*AnalyticsSummary, error) {
	return doObj[AnalyticsSummary](ctx, s.c, http.MethodGet, "/v1/admin/analytics/summary", encodeQuery(params), nil, opts)
}

// Timeseries returns a metric over time.
func (s *AnalyticsService) Timeseries(ctx context.Context, params *AnalyticsTimeseriesParams, opts ...RequestOption) (*AnalyticsTimeseries, error) {
	return doObj[AnalyticsTimeseries](ctx, s.c, http.MethodGet, "/v1/admin/analytics/timeseries", encodeQuery(params), nil, opts)
}

// SubscriptionMetrics is GET /v1/admin/analytics/subscriptions: monthly recurring revenue (MRR)
// now and its movements per period, in one currency, with periods in the account's time zone.
// A subscription counts from its first billed period while it is active or past due, at the price
// of its next payment after its coupon's discount, normalised to a month. Amounts are in minor
// units.
type SubscriptionMetrics struct {
	Object   string `json:"object"` // subscription_metrics
	Currency string `json:"currency"`
	// Timezone is the account's time zone; periods start at its midnight.
	Timezone string `json:"timezone"`
	Interval string `json:"interval"` // day, week or month
	// From is the start of the first period, To the end of the last.
	From    time.Time                   `json:"from"`
	To      time.Time                   `json:"to"`
	Current SubscriptionMetricsCurrent  `json:"current"`
	Periods []SubscriptionMetricsPeriod `json:"periods"`
}

// SubscriptionMetricsCurrent is the state at the moment of the request.
type SubscriptionMetricsCurrent struct {
	MRR int64 `json:"mrr"`
	ARR int64 `json:"arr"` // MRR × 12
	// Subscriptions that count in MRR.
	Subscriptions int64 `json:"subscriptions"`
	Customers     int64 `json:"customers"`
	ARPU          int64 `json:"arpu"` // MRR per customer, rounded down
}

// SubscriptionMetricsPeriod is one day, week or month. Contraction and Churn are negative; NetNew
// is the sum of the five movements, so MRREnd is MRRStart plus NetNew. The rates are fractions
// (0.05 is 5 %), nil when the period started with nothing to lose.
type SubscriptionMetricsPeriod struct {
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	MRRStart     int64     `json:"mrr_start"`
	MRREnd       int64     `json:"mrr_end"`
	New          int64     `json:"new"`
	Expansion    int64     `json:"expansion"`
	Reactivation int64     `json:"reactivation"`
	Contraction  int64     `json:"contraction"`
	Churn        int64     `json:"churn"`
	NetNew       int64     `json:"net_new"`
	// Subscriptions that count at the start and end of the period.
	SubscriptionsStart int64 `json:"subscriptions_start"`
	SubscriptionsEnd   int64 `json:"subscriptions_end"`
	// NewSubscriptions started counting (new or reactivated), ChurnedSubscriptions stopped.
	NewSubscriptions     int64 `json:"new_subscriptions"`
	ChurnedSubscriptions int64 `json:"churned_subscriptions"`
	// SubscriptionChurnRate is ChurnedSubscriptions ÷ SubscriptionsStart.
	SubscriptionChurnRate *float64 `json:"subscription_churn_rate"`
	// RevenueChurnRate is -(Churn + Contraction) ÷ MRRStart, a positive fraction.
	RevenueChurnRate *float64 `json:"revenue_churn_rate"`
}

// MRRMovementKind is the kind of an MRR movement. New values may be added: keep a default branch.
type MRRMovementKind string

// MRR movement kinds. Churn: the subscription was cancelled, completed, became unpaid or was
// paused. Reactivation: it counts again after a churn.
const (
	MRRMovementNew          MRRMovementKind = "new"
	MRRMovementExpansion    MRRMovementKind = "expansion"
	MRRMovementContraction  MRRMovementKind = "contraction"
	MRRMovementChurn        MRRMovementKind = "churn"
	MRRMovementReactivation MRRMovementKind = "reactivation"
)

// MRRMovement is one change of a subscription's MRR.
type MRRMovement struct {
	ID             string          `json:"id"`
	Object         string          `json:"object"` // mrr_movement
	SubscriptionID string          `json:"subscription_id"`
	CustomerID     string          `json:"customer_id"`
	PlanID         string          `json:"plan_id"`
	Currency       string          `json:"currency"`
	Kind           MRRMovementKind `json:"kind"`
	// MRRDelta is the change in minor units, never 0; MRRAfter the subscription's MRR after it.
	MRRDelta int64 `json:"mrr_delta"`
	MRRAfter int64 `json:"mrr_after"`
	// SubscriberDelta is 1 when the subscription starts counting, -1 when it stops, else 0.
	SubscriberDelta int `json:"subscriber_delta"`
	// Status is the subscription's status after the change.
	Status     string    `json:"status"`
	OccurredAt time.Time `json:"occurred_at"`
	Livemode   bool      `json:"livemode"`
}

// SubscriptionMetricsParams are query params for GET /v1/admin/analytics/subscriptions.
type SubscriptionMetricsParams struct {
	// Interval is day, week (starting Monday) or month (the default).
	Interval string `query:"interval"`
	// Currency defaults to the account's.
	Currency string `query:"currency"`
	// From and To default to the last 12 months, or 30 days for day and week.
	From *time.Time `query:"from"`
	To   *time.Time `query:"to"`
}

// MRRMovementListParams filters GET /v1/admin/analytics/subscriptions/movements.
type MRRMovementListParams struct {
	ListParams
	Currency       string          `query:"currency"`
	Kind           MRRMovementKind `query:"kind"`
	SubscriptionID string          `query:"subscription_id"`
	From           *time.Time      `query:"from"`
	To             *time.Time      `query:"to"`
}

// SubscriptionMetrics returns MRR now and its movements per period.
func (s *AnalyticsService) SubscriptionMetrics(ctx context.Context, params *SubscriptionMetricsParams, opts ...RequestOption) (*SubscriptionMetrics, error) {
	return doObj[SubscriptionMetrics](ctx, s.c, http.MethodGet, "/v1/admin/analytics/subscriptions", encodeQuery(params), nil, opts)
}

// ListMRRMovements returns one page of MRR movements, newest first.
func (s *AnalyticsService) ListMRRMovements(ctx context.Context, params *MRRMovementListParams, opts ...RequestOption) (*List[MRRMovement], error) {
	return getList[MRRMovement](ctx, s.c, "/v1/admin/analytics/subscriptions/movements", encodeQuery(params), opts)
}

// IterMRRMovements iterates over all MRR movements, newest first.
func (s *AnalyticsService) IterMRRMovements(ctx context.Context, params *MRRMovementListParams, opts ...RequestOption) *Iter[MRRMovement] {
	return iterList[MRRMovement](ctx, s.c, "/v1/admin/analytics/subscriptions/movements", encodeQuery(params), opts)
}

// AnalyticsRevenueKPIs are the totals of a period, amounts in minor units. SuccessRate is
// Succeeded ÷ payments that reached a provider and ended; RefundRate is RefundedAmount ÷
// GrossVolume; DisputeRate is Disputes ÷ Succeeded; NetVolume is GrossVolume − RefundedAmount −
// DisputesLostAmount.
type AnalyticsRevenueKPIs struct {
	Payments    int64   `json:"payments"` // created in the period
	Succeeded   int64   `json:"succeeded"`
	Failed      int64   `json:"failed"`
	SuccessRate float64 `json:"success_rate"`
	// GrossVolume is the captured amount of the succeeded payments.
	GrossVolume       int64   `json:"gross_volume"`
	AverageOrderValue int64   `json:"average_order_value"` // GrossVolume ÷ Succeeded, rounded down
	Refunds           int64   `json:"refunds"`             // refunds made in the period that succeeded
	RefundedAmount    int64   `json:"refunded_amount"`
	RefundRate        float64 `json:"refund_rate"`
	Disputes          int64   `json:"disputes"` // opened in the period
	DisputedAmount    int64   `json:"disputed_amount"`
	// DisputesLostAmount is the amount of the period's disputes that were lost or accepted.
	DisputesLostAmount int64   `json:"disputes_lost_amount"`
	DisputeRate        float64 `json:"dispute_rate"`
	NetVolume          int64   `json:"net_volume"`
	// FeesReported are the fees and taxes providers reported on the period's successes;
	// EstimatedFees come from the connections' fee schedules, by whole days.
	FeesReported  int64 `json:"fees_reported"`
	EstimatedFees int64 `json:"estimated_fees"`
	Customers     int64 `json:"customers"` // distinct customers with a succeeded payment
}

// AnalyticsRevenueChange compares a period with the one before. Changes of amounts and counts are
// fractions (0.12 is 12 % more), nil when the period before had none; changes of rates are
// differences.
type AnalyticsRevenueChange struct {
	GrossVolume       *float64 `json:"gross_volume"`
	NetVolume         *float64 `json:"net_volume"`
	Succeeded         *float64 `json:"succeeded"`
	AverageOrderValue *float64 `json:"average_order_value"`
	Customers         *float64 `json:"customers"`
	SuccessRate       float64  `json:"success_rate"`
	RefundRate        float64  `json:"refund_rate"`
	DisputeRate       float64  `json:"dispute_rate"`
}

// AnalyticsRevenuePeriod is one day, week or month of the revenue series.
type AnalyticsRevenuePeriod struct {
	Start              time.Time `json:"start"`
	End                time.Time `json:"end"`
	Payments           int64     `json:"payments"`
	Succeeded          int64     `json:"succeeded"`
	SuccessRate        float64   `json:"success_rate"`
	GrossVolume        int64     `json:"gross_volume"`
	RefundedAmount     int64     `json:"refunded_amount"`
	DisputesLostAmount int64     `json:"disputes_lost_amount"`
	NetVolume          int64     `json:"net_volume"`
	AverageOrderValue  int64     `json:"average_order_value"`
}

// AnalyticsRevenue is GET /v1/admin/analytics/revenue: the revenue of a range in one currency,
// compared with the period of the same length before it, and per day, week or month in the
// account's time zone. Computed from the payment records directly.
type AnalyticsRevenue struct {
	Object   string               `json:"object"` // analytics_revenue
	Currency string               `json:"currency"`
	Timezone string               `json:"timezone"`
	Interval string               `json:"interval"` // day, week or month
	From     time.Time            `json:"from"`
	To       time.Time            `json:"to"`
	Current  AnalyticsRevenueKPIs `json:"current"`
	// Previous is the period of the same length before From.
	Previous AnalyticsRevenueKPIs     `json:"previous"`
	Change   AnalyticsRevenueChange   `json:"change"`
	Periods  []AnalyticsRevenuePeriod `json:"periods"`
	// Label says what the figures are (PayMesh records, not bank settlement).
	Label string `json:"label"`
}

// AnalyticsRevenueParams are query params for GET /v1/admin/analytics/revenue.
type AnalyticsRevenueParams struct {
	// From and To default to the last 30 days; at most 366 days.
	From *time.Time `query:"from"`
	To   *time.Time `query:"to"`
	// Interval is day (the default), week (starting Monday) or month.
	Interval string `query:"interval"`
	// Currency defaults to the account's.
	Currency string `query:"currency"`
}

// AnalyticsBreakdownDimension is what a breakdown splits payments by. New values may be added.
type AnalyticsBreakdownDimension string

// Breakdown dimensions. The method details (card network and type, issuer country, UPI app, bank,
// wallet) are those the provider reported. The failure dimensions split failed payments only.
// HourOfDay (0–23), DayOfWeek (1 Monday – 7 Sunday) and WeekdayHour ("<day>-<hour>") are local
// time and return every key, in order.
const (
	BreakdownMethod          AnalyticsBreakdownDimension = "method"
	BreakdownProvider        AnalyticsBreakdownDimension = "provider"
	BreakdownConnection      AnalyticsBreakdownDimension = "connection"
	BreakdownSource          AnalyticsBreakdownDimension = "source" // subscription, mandate, payment_link, payment_page, checkout, saved_method, api
	BreakdownChannel         AnalyticsBreakdownDimension = "channel"
	BreakdownCardNetwork     AnalyticsBreakdownDimension = "card_network"
	BreakdownCardType        AnalyticsBreakdownDimension = "card_type"
	BreakdownCardCountry     AnalyticsBreakdownDimension = "card_country"
	BreakdownUPIApp          AnalyticsBreakdownDimension = "upi_app"
	BreakdownBank            AnalyticsBreakdownDimension = "bank"
	BreakdownWallet          AnalyticsBreakdownDimension = "wallet"
	BreakdownFailureCode     AnalyticsBreakdownDimension = "failure_code"
	BreakdownFailureCategory AnalyticsBreakdownDimension = "failure_category"
	BreakdownHourOfDay       AnalyticsBreakdownDimension = "hour_of_day"
	BreakdownDayOfWeek       AnalyticsBreakdownDimension = "day_of_week"
	BreakdownWeekdayHour     AnalyticsBreakdownDimension = "weekday_hour"
)

// AnalyticsBreakdownRow is one value of the dimension. Amounts in minor units.
type AnalyticsBreakdownRow struct {
	// Key is the value of the dimension; empty when the payments have none.
	Key string `json:"key"`
	// Label names the key where there is a name (a connection's display name, a weekday).
	Label       string  `json:"label,omitempty"`
	Provider    string  `json:"provider,omitempty"` // the adapter of a connection row
	Payments    int64   `json:"payments"`
	Succeeded   int64   `json:"succeeded"`
	Failed      int64   `json:"failed"`
	SuccessRate float64 `json:"success_rate"`
	GrossVolume int64   `json:"gross_volume"`
	// FailedAmount is the amount of the failed payments.
	FailedAmount      int64 `json:"failed_amount"`
	AverageOrderValue int64 `json:"average_order_value"`
	// PaymentShare is the share of all payments (of failed payments for failure dimensions);
	// VolumeShare the share of the gross volume.
	PaymentShare float64 `json:"payment_share"`
	VolumeShare  float64 `json:"volume_share"`
}

// AnalyticsBreakdown is GET /v1/admin/analytics/breakdown: the payments of a range in one
// currency split by a dimension.
type AnalyticsBreakdown struct {
	Object    string                      `json:"object"` // analytics_breakdown
	Dimension AnalyticsBreakdownDimension `json:"dimension"`
	Currency  string                      `json:"currency"`
	Timezone  string                      `json:"timezone"`
	From      time.Time                   `json:"from"`
	To        time.Time                   `json:"to"`
	Rows      []AnalyticsBreakdownRow     `json:"rows"`
	// Other sums the rows past the limit; nil when there are none.
	Other *AnalyticsBreakdownRow `json:"other,omitempty"`
	Label string                 `json:"label"`
}

// AnalyticsBreakdownParams are query params for GET /v1/admin/analytics/breakdown.
type AnalyticsBreakdownParams struct {
	// Dimension defaults to BreakdownMethod.
	Dimension AnalyticsBreakdownDimension `query:"dimension"`
	// From and To default to the last 30 days; at most 366 days.
	From *time.Time `query:"from"`
	To   *time.Time `query:"to"`
	// Currency defaults to the account's.
	Currency string `query:"currency"`
	// Limit is the rows to return, 1–100 (default 20); the rest are summed in Other.
	Limit int `query:"limit"`
}

// AnalyticsTopCustomer is a customer by what they paid in the range.
type AnalyticsTopCustomer struct {
	CustomerID  string `json:"customer_id"`
	Reference   string `json:"reference,omitempty"`
	Payments    int64  `json:"payments"`
	GrossVolume int64  `json:"gross_volume"`
	// LifetimeValue counts all their succeeded payments to date in the currency.
	LifetimeValue int64     `json:"lifetime_value"`
	FirstPaidAt   time.Time `json:"first_paid_at"`
	LastPaidAt    time.Time `json:"last_paid_at"`
}

// AnalyticsCustomers is GET /v1/admin/analytics/customers: who paid in a range, in one currency.
type AnalyticsCustomers struct {
	Object   string    `json:"object"` // analytics_customers
	Currency string    `json:"currency"`
	Timezone string    `json:"timezone"`
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	// Paying customers had a succeeded payment in the range: new ones had their first then,
	// returning ones had paid before. Repeat customers paid more than once in the range.
	PayingCustomers    int64   `json:"paying_customers"`
	NewCustomers       int64   `json:"new_customers"`
	ReturningCustomers int64   `json:"returning_customers"`
	RepeatCustomers    int64   `json:"repeat_customers"`
	RepeatRate         float64 `json:"repeat_rate"` // RepeatCustomers ÷ PayingCustomers
	// CustomersCreated counts the customer records created in the range.
	CustomersCreated int64 `json:"customers_created"`
	// Averages per paying customer, rounded down.
	RevenuePerCustomer   int64   `json:"revenue_per_customer"`
	PaymentsPerCustomer  float64 `json:"payments_per_customer"`
	AverageLifetimeValue int64   `json:"average_lifetime_value"`
	// Guest payments succeeded without a customer.
	GuestPayments  int64                  `json:"guest_payments"`
	GuestVolume    int64                  `json:"guest_volume"`
	CustomerVolume int64                  `json:"customer_volume"`
	TopCustomers   []AnalyticsTopCustomer `json:"top_customers"`
	Label          string                 `json:"label"`
}

// AnalyticsCustomersParams are query params for GET /v1/admin/analytics/customers.
type AnalyticsCustomersParams struct {
	// From and To default to the last 30 days; at most 366 days.
	From *time.Time `query:"from"`
	To   *time.Time `query:"to"`
	// Currency defaults to the account's.
	Currency string `query:"currency"`
	// Limit is the top customers to return, 1–100 (default 10).
	Limit int `query:"limit"`
}

// AnalyticsFunnelStep is one step of a funnel; Rate is its count over the first step's.
type AnalyticsFunnelStep struct {
	Step  string  `json:"step"`
	Count int64   `json:"count"`
	Rate  float64 `json:"rate"`
}

// AnalyticsFunnel is GET /v1/admin/analytics/funnel: where payments are lost. Counts of every
// currency.
type AnalyticsFunnel struct {
	Object string    `json:"object"` // analytics_funnel
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	// Checkout: sessions created → a payment was started → completed.
	Checkout []AnalyticsFunnelStep `json:"checkout"`
	// CheckoutClosed counts the sessions that expired or were cancelled without a payment.
	CheckoutClosed int64 `json:"checkout_closed"`
	// Payments: created → reached a provider → succeeded.
	Payments []AnalyticsFunnelStep `json:"payments"`
	// Drop-offs of the payments that reached a provider.
	Failed    int64 `json:"failed"`
	Abandoned int64 `json:"abandoned"` // expired or cancelled
	Pending   int64 `json:"pending"`   // not ended yet
	// RecoveredByRetry counts succeeded payments that needed more than one attempt.
	RecoveredByRetry int64 `json:"recovered_by_retry"`
	// PaymentLinks: created in the range → paid in part or whole → completed.
	PaymentLinks []AnalyticsFunnelStep `json:"payment_links"`
	Label        string                `json:"label"`
}

// AnalyticsFunnelParams are query params for GET /v1/admin/analytics/funnel.
type AnalyticsFunnelParams struct {
	// From and To default to the last 30 days; at most 366 days.
	From *time.Time `query:"from"`
	To   *time.Time `query:"to"`
}

// Revenue returns gross and net volume, refunds, disputes, fees and average order value of a
// range, compared with the period before it, per day, week or month.
func (s *AnalyticsService) Revenue(ctx context.Context, params *AnalyticsRevenueParams, opts ...RequestOption) (*AnalyticsRevenue, error) {
	return doObj[AnalyticsRevenue](ctx, s.c, http.MethodGet, "/v1/admin/analytics/revenue", encodeQuery(params), nil, opts)
}

// Breakdown returns the payments of a range split by a dimension.
func (s *AnalyticsService) Breakdown(ctx context.Context, params *AnalyticsBreakdownParams, opts ...RequestOption) (*AnalyticsBreakdown, error) {
	return doObj[AnalyticsBreakdown](ctx, s.c, http.MethodGet, "/v1/admin/analytics/breakdown", encodeQuery(params), nil, opts)
}

// Customers returns the paying, new, returning and repeat customers of a range and the top ones.
func (s *AnalyticsService) Customers(ctx context.Context, params *AnalyticsCustomersParams, opts ...RequestOption) (*AnalyticsCustomers, error) {
	return doObj[AnalyticsCustomers](ctx, s.c, http.MethodGet, "/v1/admin/analytics/customers", encodeQuery(params), nil, opts)
}

// Funnel returns the conversion funnels of checkout sessions, payments and payment links.
func (s *AnalyticsService) Funnel(ctx context.Context, params *AnalyticsFunnelParams, opts ...RequestOption) (*AnalyticsFunnel, error) {
	return doObj[AnalyticsFunnel](ctx, s.c, http.MethodGet, "/v1/admin/analytics/funnel", encodeQuery(params), nil, opts)
}

// GoLiveService reads the go-live report.
type GoLiveService struct{ c *Client }

// GoLiveReport says what the live environment and the server still need before real payments.
type GoLiveReport struct {
	// Ready: no item failed, so real payments can work. Warnings may remain.
	Ready bool `json:"ready"`
	// Status is "ready", "ready_with_warnings" or "not_ready".
	Status       string       `json:"status"`
	Passed       int          `json:"passed"`
	Warnings     int          `json:"warnings"`
	Failed       int          `json:"failed"`
	Items        []GoLiveItem `json:"items"`
	ChecklistURL string       `json:"checklist_url"`
	CheckedAt    time.Time    `json:"checked_at"`
}

// GoLiveItem is one check of the go-live report.
type GoLiveItem struct {
	ID      string `json:"id"`
	Group   string `json:"group"` // instance, providers, operations or security
	Title   string `json:"title"`
	Status  string `json:"status"` // pass, warn or fail
	Message string `json:"message"`
	// Fix is the dashboard path where it is fixed; empty for instance settings.
	Fix     string             `json:"fix,omitempty"`
	Objects []GoLiveItemObject `json:"objects,omitempty"`
}

// GoLiveItemObject is a record an item is about: a connection, a webhook endpoint or an alert channel.
type GoLiveItemObject struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Get checks the live environment of the tenant and the server settings. It needs a live secret
// key: test keys are refused, since the report always reads live mode.
func (s *GoLiveService) Get(ctx context.Context, opts ...RequestOption) (*GoLiveReport, error) {
	return doObj[GoLiveReport](ctx, s.c, http.MethodGet, "/v1/admin/go_live", nil, nil, opts)
}
