package paymesh

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// ===================== Batches =====================

// BatchType is what a batch makes.
type BatchType string

// Batch types.
const (
	BatchPaymentLinks BatchType = "payment_links"
	BatchRefunds      BatchType = "refunds"
)

// BatchStatus is a batch state.
type BatchStatus string

// Batch statuses. A completed batch tried every row; some may have failed.
const (
	BatchPending   BatchStatus = "pending"
	BatchRunning   BatchStatus = "running"
	BatchCompleted BatchStatus = "completed"
	BatchCancelled BatchStatus = "cancelled"
)

// BatchRowStatus is the state of one row of a batch.
type BatchRowStatus string

// Batch row statuses.
const (
	BatchRowPending BatchRowStatus = "pending"
	BatchRowCreated BatchRowStatus = "created"
	BatchRowFailed  BatchRowStatus = "failed"
	BatchRowSkipped BatchRowStatus = "skipped" // the batch was cancelled first
)

// Batch makes many payment links or refunds in the background.
type Batch struct {
	ID     string      `json:"id"`
	Object string      `json:"object"`
	Type   BatchType   `json:"type"`
	Name   string      `json:"name,omitempty"`
	Status BatchStatus `json:"status"`
	// Error is why PayMesh stopped the batch, e.g. because its API key was revoked.
	Error   string `json:"error,omitempty"`
	Total   int    `json:"total"`
	Pending int    `json:"pending"`
	// Created counts the rows whose payment link or refund exists. A refund may still fail at the
	// provider.
	Created int `json:"created"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
	// WaitUntil is when a batch that waits for a limit (WaitReason) goes on.
	WaitUntil   *time.Time `json:"wait_until,omitempty"`
	WaitReason  string     `json:"wait_reason,omitempty"`
	Livemode    bool       `json:"livemode"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// Batch decodes data.object as a Batch (batch.completed).
func (d EventData) Batch() (*Batch, error) { return decodeAs[Batch](d.Object) }

// BatchRow is one row of a batch, with what it made or why it was not made.
type BatchRow struct {
	ID        string         `json:"id"`
	Object    string         `json:"object"`
	RowNumber int            `json:"row_number"` // the row's place in the request, from 1
	Status    BatchRowStatus `json:"status"`
	ObjectID  string         `json:"object_id,omitempty"` // the payment link or refund made
	URL       string         `json:"url,omitempty"`       // the payment link's URL
	Error     *BatchRowError `json:"error,omitempty"`
	Amount    *int64         `json:"amount,omitempty"`
	Currency  string         `json:"currency,omitempty"`
	Reference string         `json:"reference,omitempty"` // the link's reference or the refund's refund_reference
	PaymentID string         `json:"payment_id,omitempty"`
	OrderID   string         `json:"order_id,omitempty"`
}

// BatchRowError is why a row was not made.
type BatchRowError struct {
	Code    string `json:"code"`
	Param   string `json:"param,omitempty"`
	Message string `json:"message"`
}

// BatchRefundRow is a row of a refunds batch. It names the payment by PaymentID or OrderID, not
// both.
type BatchRefundRow struct {
	PaymentID string `json:"payment_id,omitempty"`
	OrderID   string `json:"order_id,omitempty"` // the order whose paid payment is refunded
	Amount    *int64 `json:"amount,omitempty"`   // nil: all that can still be refunded
	// Currency is the one Amount was worked out in; the row fails if the payment is in another one.
	Currency string `json:"currency,omitempty"`
	// Reason: requested_by_customer, duplicate, fraudulent, order_cancelled, other.
	Reason string `json:"reason,omitempty"`
	Speed  string `json:"speed,omitempty"` // normal or instant
	// RefundReference is your own, unique among your refunds. With one in every row, sending the
	// same rows again refunds nothing twice.
	RefundReference string            `json:"refund_reference,omitempty"`
	Metadata        map[string]string `json:"metadata,omitempty"`
	// ReverseTransfers takes the payment's transfers back in proportion, as RefundCreateParams.ReverseTransfers.
	ReverseTransfers bool `json:"reverse_transfers,omitempty"`
}

// BatchCreateParams is the body of POST /v1/batches.
type BatchCreateParams struct {
	Params `json:"-"`
	Type   BatchType `json:"type"`
	Name   string    `json:"name,omitempty"` // to find the batch again
	// Rows are 1-1000 PaymentLinkCreateParams (type payment_links) or BatchRefundRow (type
	// refunds), or pointers to them. The whole request may be at most 256 KiB.
	Rows []any `json:"rows"`
}

// MarshalJSON encodes each row as its own create call would, Extra included.
func (p BatchCreateParams) MarshalJSON() ([]byte, error) {
	rows := make([]json.RawMessage, len(p.Rows))
	for i, r := range p.Rows {
		b, err := encodeBody(http.MethodPost, r)
		if err != nil {
			return nil, err
		}
		rows[i] = b
	}
	return json.Marshal(struct {
		Type BatchType         `json:"type"`
		Name string            `json:"name,omitempty"`
		Rows []json.RawMessage `json:"rows"`
	}{p.Type, p.Name, rows})
}

// BatchListParams filters GET /v1/batches.
type BatchListParams struct {
	ListParams
	Type   BatchType   `query:"type"`
	Status BatchStatus `query:"status"`
}

// BatchRowListParams filters GET /v1/batches/{id}/rows.
type BatchRowListParams struct {
	ListParams
	Status BatchRowStatus `query:"status"`
}

// BatchesService accesses /v1/batches.
type BatchesService struct{ c *Client }

// Create creates a batch. Every row is checked first: if any has a mistake, nothing is made and
// the error's Details["rows"] lists them.
func (s *BatchesService) Create(ctx context.Context, params *BatchCreateParams, opts ...RequestOption) (*Batch, error) {
	return doObj[Batch](ctx, s.c, http.MethodPost, "/v1/batches", nil, params, opts)
}

// Retrieve fetches a batch.
func (s *BatchesService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*Batch, error) {
	return doObj[Batch](ctx, s.c, http.MethodGet, pathf("/v1/batches/%s", id), nil, nil, opts)
}

// List returns one page of batches, newest first.
func (s *BatchesService) List(ctx context.Context, params *BatchListParams, opts ...RequestOption) (*List[Batch], error) {
	return getList[Batch](ctx, s.c, "/v1/batches", encodeQuery(params), opts)
}

// Iter iterates over all batches.
func (s *BatchesService) Iter(ctx context.Context, params *BatchListParams, opts ...RequestOption) *Iter[Batch] {
	return iterList[Batch](ctx, s.c, "/v1/batches", encodeQuery(params), opts)
}

// ListRows returns one page of a batch's rows, in the order of the request.
func (s *BatchesService) ListRows(ctx context.Context, id string, params *BatchRowListParams, opts ...RequestOption) (*List[BatchRow], error) {
	return getList[BatchRow](ctx, s.c, pathf("/v1/batches/%s/rows", id), encodeQuery(params), opts)
}

// IterRows iterates over all of a batch's rows.
func (s *BatchesService) IterRows(ctx context.Context, id string, params *BatchRowListParams, opts ...RequestOption) *Iter[BatchRow] {
	return iterList[BatchRow](ctx, s.c, pathf("/v1/batches/%s/rows", id), encodeQuery(params), opts)
}

// Cancel skips the rows not made yet. What was made stays.
func (s *BatchesService) Cancel(ctx context.Context, id string, opts ...RequestOption) (*Batch, error) {
	return doObj[Batch](ctx, s.c, http.MethodPost, pathf("/v1/batches/%s/cancel", id), nil, nil, opts)
}
