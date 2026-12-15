package paymesh

import (
	"context"
	"net/http"
	"time"
)

// ===================== UPI QR codes =====================

// QRCodeStatus is the state of a UPI QR code.
type QRCodeStatus string

// QR code statuses. A code is creating until the provider confirms it, and failed when the
// provider refused it (FailureMessage).
const (
	QRCodeCreating QRCodeStatus = "creating"
	QRCodeActive   QRCodeStatus = "active"
	QRCodeClosed   QRCodeStatus = "closed"
	QRCodeFailed   QRCodeStatus = "failed"
)

// QRCodeUsage is how many payments a code takes.
type QRCodeUsage string

// QR code usages. A single-use code takes one payment of its fixed amount and closes.
const (
	QRCodeSingleUse   QRCodeUsage = "single_use"
	QRCodeMultipleUse QRCodeUsage = "multiple_use"
)

// QRCodeCloseReason is why a closed code closed.
type QRCodeCloseReason string

// QR code close reasons.
const (
	QRCodeClosePaid    QRCodeCloseReason = "paid"    // a single-use code was paid
	QRCodeCloseClosed  QRCodeCloseReason = "closed"  // you closed it
	QRCodeCloseExpired QRCodeCloseReason = "expired" // ExpiresAt passed
)

// QRCode is a UPI QR code that customers scan to pay. Its payments are payments with QRCodeID.
type QRCode struct {
	ID     string       `json:"id"`
	Object string       `json:"object"`
	Status QRCodeStatus `json:"status"`
	Usage  QRCodeUsage  `json:"usage"`
	// Amount is the fixed amount in minor units; nil when the customer types the amount.
	Amount   *int64 `json:"amount"`
	Currency string `json:"currency"`
	// Name is shown on the code or in the customer's app where the provider supports it.
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// Reference is your own, unique in the account and mode. Payments of the code start their
	// OrderID with it.
	Reference    string `json:"reference,omitempty"`
	CustomerID   string `json:"customer_id,omitempty"`
	ConnectionID string `json:"connection_id"`
	Provider     string `json:"provider,omitempty"`  // the adapter of the connection, e.g. razorpay
	ImageURL     string `json:"image_url,omitempty"` // the provider's image of the code, when it hosts one
	UPIURI       string `json:"upi_uri,omitempty"`   // the text the code encodes (upi://pay?...), when the provider gives it
	// SVG is an SVG image of the code drawn by PayMesh from UPIURI. Lists leave it out: retrieve
	// the code for its image.
	SVG string `json:"svg,omitempty"`
	// ExpiresAt is when PayMesh closes the code; nil for none.
	ExpiresAt      *time.Time        `json:"expires_at"`
	CloseReason    QRCodeCloseReason `json:"close_reason,omitempty"`
	ClosedAt       *time.Time        `json:"closed_at,omitempty"`
	FailureMessage string            `json:"failure_message,omitempty"` // why a failed code was not made
	PaymentsCount  int               `json:"payments_count"`            // payments received with the code
	AmountReceived int64             `json:"amount_received"`           // their sum in minor units, before refunds
	Metadata       map[string]string `json:"metadata,omitempty"`
	Livemode       bool              `json:"livemode"`
	CreatedAt      time.Time         `json:"created_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
}

// QRCode decodes data.object as a QRCode (qr_code.created, qr_code.closed).
func (d EventData) QRCode() (*QRCode, error) { return decodeAs[QRCode](d.Object) }

// QRCodeCreateParams is the body of POST /v1/qr_codes.
type QRCodeCreateParams struct {
	Params `json:"-"`
	Usage  QRCodeUsage `json:"usage,omitempty"` // default multiple_use
	// Amount is a fixed amount in minor units. Needed for single_use; without it a multiple_use
	// code lets the customer type the amount.
	Amount      int64  `json:"amount,omitempty"`
	Currency    string `json:"currency"`
	Name        string `json:"name,omitempty"` // up to 40 characters
	Description string `json:"description,omitempty"`
	Reference   string `json:"reference,omitempty"` // unique in the account and mode; up to 64 characters
	CustomerID  string `json:"customer_id,omitempty"`
	// ConnectionID is the connection that makes the code; by default the first active one, in
	// routing order, whose provider makes codes.
	ConnectionID string `json:"connection_id,omitempty"`
	// ExpiresAt is when the code closes, at most five years ahead. A single_use code closes after
	// 24 hours by default.
	ExpiresAt *time.Time        `json:"expires_at,omitempty"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

// QRCodeListParams filters GET /v1/qr_codes.
type QRCodeListParams struct {
	ListParams
	Status    QRCodeStatus `query:"status"`
	Usage     QRCodeUsage  `query:"usage"`
	Reference string       `query:"reference"` // the code with this reference
}

// QRCodeTestPaymentParams is the body of POST /v1/qr_codes/{id}/test_payment.
type QRCodeTestPaymentParams struct {
	Params `json:"-"`
	// Amount in minor units; needed only for a code without a fixed amount.
	Amount int64 `json:"amount,omitempty"`
}

// QRCodesService accesses /v1/qr_codes: UPI QR codes customers scan to pay.
type QRCodesService struct{ c *Client }

// Create makes a code at a connection that makes them (Razorpay, or the sandbox in test mode). It
// is usually active in the answer, with SVG and/or ImageURL; creating for a minute or two when the
// provider did not answer, and failed when the provider refused it.
func (s *QRCodesService) Create(ctx context.Context, params *QRCodeCreateParams, opts ...RequestOption) (*QRCode, error) {
	return doObj[QRCode](ctx, s.c, http.MethodPost, "/v1/qr_codes", nil, params, opts)
}

// Retrieve fetches a code with its image: SVG when PayMesh can draw it, ImageURL when the provider
// hosts it.
func (s *QRCodesService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*QRCode, error) {
	return doObj[QRCode](ctx, s.c, http.MethodGet, pathf("/v1/qr_codes/%s", id), nil, nil, opts)
}

// List returns one page of codes, newest first, without SVG.
func (s *QRCodesService) List(ctx context.Context, params *QRCodeListParams, opts ...RequestOption) (*List[QRCode], error) {
	return getList[QRCode](ctx, s.c, "/v1/qr_codes", encodeQuery(params), opts)
}

// Iter iterates over all codes.
func (s *QRCodesService) Iter(ctx context.Context, params *QRCodeListParams, opts ...RequestOption) *Iter[QRCode] {
	return iterList[QRCode](ctx, s.c, "/v1/qr_codes", encodeQuery(params), opts)
}

// Close stops the code taking payments; a printed copy stops working. Closing a closed or failed
// code changes nothing; a code still creating cannot be closed yet (409).
func (s *QRCodesService) Close(ctx context.Context, id string, opts ...RequestOption) (*QRCode, error) {
	return doObj[QRCode](ctx, s.c, http.MethodPost, pathf("/v1/qr_codes/%s/close", id), nil, nil, opts)
}

// TestPayment pays a sandbox code as a customer scanning it would (test mode only). params may be
// nil for a code with a fixed amount. It returns the code; the payment arrives through the
// sandbox's webhook.
func (s *QRCodesService) TestPayment(ctx context.Context, id string, params *QRCodeTestPaymentParams, opts ...RequestOption) (*QRCode, error) {
	return doObj[QRCode](ctx, s.c, http.MethodPost, pathf("/v1/qr_codes/%s/test_payment", id), nil, params, opts)
}
