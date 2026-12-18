package paymesh

import (
	"context"
	"net/http"
)

// PaymentsService accesses /v1/payments.
type PaymentsService struct{ c *Client }

// PaymentCreateParams is the body of POST /v1/payments (04 §4.3.1).
type PaymentCreateParams struct {
	Params              `json:"-"`
	Amount              int64            `json:"amount"`
	Currency            string           `json:"currency"`
	OrderID             string           `json:"order_id"`
	PaymentMethod       *PaymentMethod   `json:"payment_method,omitempty"`
	CaptureMethod       CaptureMethod    `json:"capture_method,omitempty"`
	Customer            *CustomerInput   `json:"customer,omitempty"`
	Description         string           `json:"description,omitempty"`
	ReturnURL           string           `json:"return_url,omitempty"`
	CancelURL           string           `json:"cancel_url,omitempty"`
	Confirm             *bool            `json:"confirm,omitempty"`
	Routing             *RoutingOverride `json:"routing,omitempty"`
	ExpiresIn           int              `json:"expires_in,omitempty"`
	StatementDescriptor string           `json:"statement_descriptor,omitempty"`
	BillingAddress      *Address         `json:"billing_address,omitempty"`
	ShippingAddress     *Address         `json:"shipping_address,omitempty"`
	BrowserInfo         *BrowserInfo     `json:"browser_info,omitempty"`
	Mandate             map[string]any   `json:"mandate,omitempty"`
	SetupFutureUsage    string           `json:"setup_future_usage,omitempty"`
	// OffSession charges a saved method while the customer is not there.
	OffSession bool              `json:"off_session,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
	// Transfers is a split plan (1 to 10 items): PayMesh makes these transfers once the payment is
	// captured. The payment is then captured at the recipients' connection.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`
}

// PaymentRetrieveParams are query params for GET /v1/payments/{id}.
type PaymentRetrieveParams struct {
	// Expand related objects, e.g. []string{"attempts", "refunds"}.
	Expand []string `query:"expand"`
}

// PaymentListParams filters GET /v1/payments (04 §4.3.4).
type PaymentListParams struct {
	ListParams
	Status            PaymentStatus     `query:"status"`
	OrderID           string            `query:"order_id"`
	CustomerID        string            `query:"customer_id"`
	Provider          string            `query:"provider"`
	ConnectionID      string            `query:"connection_id"`
	PaymentMethodType PaymentMethodType `query:"payment_method_type"`
	PaymentLinkID     string            `query:"payment_link_id"`
	QRCodeID          string            `query:"qr_code_id"`         // payments made with this UPI QR code
	VirtualAccountID  string            `query:"virtual_account_id"` // credits to this virtual account
	Currency          string            `query:"currency"`
	Created           *TimeRange        `query:"created"`
	Amount            *AmountRange      `query:"amount"`
	OutcomeUncertain  *bool             `query:"outcome_uncertain"`
	Expand            []string          `query:"expand"`
}

// PaymentConfirmParams is the body of POST /v1/payments/{id}/confirm.
type PaymentConfirmParams struct {
	Params        `json:"-"`
	PaymentMethod *PaymentMethod `json:"payment_method,omitempty"`
	ReturnURL     string         `json:"return_url,omitempty"`
	BrowserInfo   *BrowserInfo   `json:"browser_info,omitempty"`
}

// PaymentCaptureParams is the body of POST /v1/payments/{id}/capture. Amount
// defaults to the full authorized amount.
type PaymentCaptureParams struct {
	Params `json:"-"`
	Amount *int64 `json:"amount,omitempty"`
}

// PaymentCancelParams is the body of POST /v1/payments/{id}/cancel. Reason is one
// of requested_by_customer, duplicate, fraudulent, abandoned.
type PaymentCancelParams struct {
	Params `json:"-"`
	Reason string `json:"reason,omitempty"`
}

// ReviewDecision is the decision for a payment in requires_review.
type ReviewDecision string

// Review decisions.
const (
	ReviewApprove ReviewDecision = "approve"
	ReviewReject  ReviewDecision = "reject"
)

// PaymentReviewParams is the body of POST /v1/payments/{id}/review.
type PaymentReviewParams struct {
	Params   `json:"-"`
	Decision ReviewDecision `json:"decision"`
}

// Create creates (and by default confirms) a payment. A decline is returned as a
// payment with status failed, not as an error.
func (s *PaymentsService) Create(ctx context.Context, params *PaymentCreateParams, opts ...RequestOption) (*Payment, error) {
	return doObj[Payment](ctx, s.c, http.MethodPost, "/v1/payments", nil, params, opts)
}

// Retrieve fetches a payment. params may be nil.
func (s *PaymentsService) Retrieve(ctx context.Context, id string, params *PaymentRetrieveParams, opts ...RequestOption) (*Payment, error) {
	return doObj[Payment](ctx, s.c, http.MethodGet, pathf("/v1/payments/%s", id), encodeQuery(params), nil, opts)
}

// List returns one page of payments.
func (s *PaymentsService) List(ctx context.Context, params *PaymentListParams, opts ...RequestOption) (*List[Payment], error) {
	return getList[Payment](ctx, s.c, "/v1/payments", encodeQuery(params), opts)
}

// Iter iterates over all payments matching params, fetching pages lazily.
func (s *PaymentsService) Iter(ctx context.Context, params *PaymentListParams, opts ...RequestOption) *Iter[Payment] {
	return iterList[Payment](ctx, s.c, "/v1/payments", encodeQuery(params), opts)
}

// Confirm confirms a payment created with Confirm=false (or changes its method
// before any attempt reached the provider). params may be nil.
func (s *PaymentsService) Confirm(ctx context.Context, id string, params *PaymentConfirmParams, opts ...RequestOption) (*Payment, error) {
	return doObj[Payment](ctx, s.c, http.MethodPost, pathf("/v1/payments/%s/confirm", id), nil, params, opts)
}

// Capture captures an authorized payment. params may be nil (full capture).
func (s *PaymentsService) Capture(ctx context.Context, id string, params *PaymentCaptureParams, opts ...RequestOption) (*Payment, error) {
	return doObj[Payment](ctx, s.c, http.MethodPost, pathf("/v1/payments/%s/capture", id), nil, params, opts)
}

// Cancel cancels (or voids) a payment. params may be nil.
func (s *PaymentsService) Cancel(ctx context.Context, id string, params *PaymentCancelParams, opts ...RequestOption) (*Payment, error) {
	return doObj[Payment](ctx, s.c, http.MethodPost, pathf("/v1/payments/%s/cancel", id), nil, params, opts)
}

// Sync forces an immediate provider status inquiry (rate limited to 1 per
// payment per 10 s).
func (s *PaymentsService) Sync(ctx context.Context, id string, opts ...RequestOption) (*Payment, error) {
	return doObj[Payment](ctx, s.c, http.MethodPost, pathf("/v1/payments/%s/sync", id), nil, nil, opts)
}

// Review approves or rejects a payment in requires_review.
func (s *PaymentsService) Review(ctx context.Context, id string, params *PaymentReviewParams, opts ...RequestOption) (*Payment, error) {
	return doObj[Payment](ctx, s.c, http.MethodPost, pathf("/v1/payments/%s/review", id), nil, params, opts)
}

// Timeline returns the payment's timeline (attempts, routing decisions,
// observations, events, deliveries).
func (s *PaymentsService) Timeline(ctx context.Context, id string, opts ...RequestOption) (*Timeline, error) {
	return doObj[Timeline](ctx, s.c, http.MethodGet, pathf("/v1/payments/%s/timeline", id), nil, nil, opts)
}
