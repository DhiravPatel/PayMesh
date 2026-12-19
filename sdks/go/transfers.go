package paymesh

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// ===================== Transfers (split payments) =====================

// TransferRecipientStatus is the state of a transfer recipient.
type TransferRecipientStatus string

// Transfer recipient statuses. A disabled recipient takes no new transfers.
const (
	TransferRecipientActive   TransferRecipientStatus = "active"
	TransferRecipientDisabled TransferRecipientStatus = "disabled"
)

// TransferStatus is the state of a transfer.
type TransferStatus string

// Transfer statuses. A transfer is creating until the provider confirms it; PayMesh then looks for
// it at the provider and never sends it again.
const (
	TransferCreating          TransferStatus = "creating"
	TransferPending           TransferStatus = "pending"
	TransferProcessed         TransferStatus = "processed"
	TransferFailed            TransferStatus = "failed"
	TransferReversed          TransferStatus = "reversed"
	TransferPartiallyReversed TransferStatus = "partially_reversed"
)

// TransferReversalStatus is the state of a transfer reversal.
type TransferReversalStatus string

// Transfer reversal statuses.
const (
	TransferReversalCreating  TransferReversalStatus = "creating"
	TransferReversalSucceeded TransferReversalStatus = "succeeded"
	TransferReversalFailed    TransferReversalStatus = "failed"
)

// TransferPlanStatus is the state of a payment's split plan.
type TransferPlanStatus string

// Transfer plan statuses: pending until the payment is captured; done once its transfers were made
// (see each transfer's own status); failed when they could not be (FailureMessage); skipped when the
// payment was not captured.
const (
	TransferPlanPending TransferPlanStatus = "pending"
	TransferPlanDone    TransferPlanStatus = "done"
	TransferPlanFailed  TransferPlanStatus = "failed"
	TransferPlanSkipped TransferPlanStatus = "skipped"
)

// RefundTransferReversalStatus is the state of a refund's transfer reversal (RefundCreateParams.ReverseTransfers).
type RefundTransferReversalStatus string

// Refund transfer reversal statuses: pending until the refund succeeds (nothing is taken back before);
// reversing while its reversals are being made; done once every one succeeded (or nothing was left to
// take back); failed when one could not be made (FailureMessage; reverse the rest yourself); skipped
// when the refund did not succeed.
const (
	RefundTransferReversalPending   RefundTransferReversalStatus = "pending"
	RefundTransferReversalReversing RefundTransferReversalStatus = "reversing"
	RefundTransferReversalDone      RefundTransferReversalStatus = "done"
	RefundTransferReversalFailed    RefundTransferReversalStatus = "failed"
	RefundTransferReversalSkipped   RefundTransferReversalStatus = "skipped"
)

// TransferPlanItem is one transfer of a split plan, made once the payment is captured: the
// Transfers of PaymentCreateParams, CheckoutSessionCreateParams, PaymentLinkCreateParams,
// PaymentPageCreateParams, SubscriptionCreateParams and MandateExecutionParams. Give either Amount
// or Percent.
type TransferPlanItem struct {
	RecipientID string `json:"recipient_id"`
	Amount      int64  `json:"amount,omitempty"` // minor units
	// Percent is a share of the captured amount (0.01 to 100, at most two decimals), rounded down to
	// the minor unit; sent as a JSON number. The only choice for payments whose amount varies
	// (subscriptions, payment pages, and links paid in parts or at the customer's choice).
	Percent float64 `json:"percent,omitempty"`
	OnHold  bool    `json:"on_hold,omitempty"`
	// HoldDays, with OnHold, releases the transfer this many days after it is made (0 to 365); 0
	// holds it until released.
	HoldDays    int    `json:"hold_days,omitempty"`
	Description string `json:"description,omitempty"` // up to 255 characters, copied to the transfer
}

// TransferPlan is the split plan of a payment and what became of it.
type TransferPlan struct {
	Object         string             `json:"object"` // transfer_plan
	PaymentID      string             `json:"payment_id"`
	Status         TransferPlanStatus `json:"status"`
	Transfers      []TransferPlanItem `json:"transfers"`
	TransferIDs    []string           `json:"transfer_ids"` // the transfers made, once done
	FailureMessage string             `json:"failure_message,omitempty"`
	Livemode       bool               `json:"livemode"`
	CreatedAt      time.Time          `json:"created_at"`
	UpdatedAt      time.Time          `json:"updated_at"`
}

// RefundTransferReversal is how a refund created with ReverseTransfers took the payment's transfers
// back.
type RefundTransferReversal struct {
	Object    string                       `json:"object"` // refund_transfer_reversal
	RefundID  string                       `json:"refund_id"`
	PaymentID string                       `json:"payment_id"`
	Status    RefundTransferReversalStatus `json:"status"`
	// ReversalIDs are the reversals made, one per transfer with something to give back
	// (Transfers.ListReversals).
	ReversalIDs    []string  `json:"reversal_ids"`
	FailureMessage string    `json:"failure_message,omitempty"`
	Livemode       bool      `json:"livemode"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// TransferRecipient is an account at the provider that payments can be transferred to: a Razorpay
// Route linked account (acc_...), or any id on the sandbox. PayMesh keeps only the provider's id and
// your label.
type TransferRecipient struct {
	ID                string                  `json:"id"`
	Object            string                  `json:"object"`
	ConnectionID      string                  `json:"connection_id"`
	ProviderAccountID string                  `json:"provider_account_id"` // e.g. Razorpay's acc_...
	Name              string                  `json:"name"`
	Reference         string                  `json:"reference,omitempty"`
	Status            TransferRecipientStatus `json:"status"`
	Metadata          map[string]string       `json:"metadata,omitempty"`
	Livemode          bool                    `json:"livemode"`
	CreatedAt         time.Time               `json:"created_at"`
	UpdatedAt         time.Time               `json:"updated_at"`
}

// Transfer is part of a captured payment sent on to a recipient account.
type Transfer struct {
	ID             string         `json:"id"`
	Object         string         `json:"object"`
	PaymentID      string         `json:"payment_id"`
	RecipientID    string         `json:"recipient_id"`
	Amount         int64          `json:"amount"` // minor units
	Currency       string         `json:"currency"`
	Status         TransferStatus `json:"status"`
	AmountReversed int64          `json:"amount_reversed"` // minor units taken back so far
	OnHold         bool           `json:"on_hold"`
	// HoldUntil is when the provider releases a held transfer by itself; nil when it is held until
	// released (or not held).
	HoldUntil *time.Time `json:"hold_until"`
	// SettlementStatus is the provider's state of the recipient's money (e.g. pending, on_hold,
	// settled).
	SettlementStatus string            `json:"settlement_status,omitempty"`
	FailureCode      string            `json:"failure_code,omitempty"` // e.g. provider_unconfirmed
	FailureMessage   string            `json:"failure_message,omitempty"`
	Description      string            `json:"description,omitempty"`
	Metadata         map[string]string `json:"metadata,omitempty"`
	Livemode         bool              `json:"livemode"`
	CreatedAt        time.Time         `json:"created_at"`
	ProcessedAt      *time.Time        `json:"processed_at,omitempty"`
}

// TransferReversal is money taken back from a transfer's recipient.
type TransferReversal struct {
	ID             string                 `json:"id"`
	Object         string                 `json:"object"`
	TransferID     string                 `json:"transfer_id"`
	Amount         int64                  `json:"amount"` // minor units
	Status         TransferReversalStatus `json:"status"`
	FailureMessage string                 `json:"failure_message,omitempty"` // why the provider refused it
	RefundID       string                 `json:"refund_id,omitempty"`       // the refund that took this back (ReverseTransfers)
	Livemode       bool                   `json:"livemode"`
	CreatedAt      time.Time              `json:"created_at"`
}

// TransferEntryType is the type of a TransferEntry.
type TransferEntryType string

const (
	TransferEntryTransfer TransferEntryType = "transfer" // money reached the recipient
	TransferEntryReversal TransferEntryType = "reversal" // money was taken back
)

// TransferEntry is one movement of a recipient's money: a line of their statement.
type TransferEntry struct {
	ID          string            `json:"id"`
	Object      string            `json:"object"`
	Type        TransferEntryType `json:"type"`
	RecipientID string            `json:"recipient_id"`
	TransferID  string            `json:"transfer_id"`
	PaymentID   string            `json:"payment_id"`
	OrderID     string            `json:"order_id,omitempty"`
	ReversalID  string            `json:"reversal_id,omitempty"` // empty for one made in the provider's dashboard
	RefundID    string            `json:"refund_id,omitempty"`   // the refund that took it back (ReverseTransfers)
	Amount      int64             `json:"amount"`                // minor units; negative when taken back
	Currency    string            `json:"currency"`
	Description string            `json:"description,omitempty"`
	Livemode    bool              `json:"livemode"`
	CreatedAt   time.Time         `json:"created_at"` // when PayMesh recorded the movement
}

// TransferTotal is what moved in a period for one recipient and currency, or (grouped by currency) for
// all recipients. Amounts are in minor units.
type TransferTotal struct {
	ID                 string `json:"id"`
	Object             string `json:"object"`
	RecipientID        string `json:"recipient_id,omitempty"`
	RecipientName      string `json:"recipient_name,omitempty"`
	RecipientReference string `json:"recipient_reference,omitempty"`
	Currency           string `json:"currency"`
	Transferred        int64  `json:"transferred"`
	TransferCount      int64  `json:"transfer_count"`
	Reversed           int64  `json:"reversed"`
	ReversalCount      int64  `json:"reversal_count"`
	Net                int64  `json:"net"` // Transferred less Reversed; may be negative
	Livemode           bool   `json:"livemode"`
}

// Transfer decodes data.object as a Transfer (transfer.processed, transfer.failed,
// transfer.reversed).
func (d EventData) Transfer() (*Transfer, error) {
	return decodeAs[Transfer](d.Object)
}

// TransferPlan decodes data.object as a TransferPlan (transfer_plan.failed).
func (d EventData) TransferPlan() (*TransferPlan, error) {
	return decodeAs[TransferPlan](d.Object)
}

// RefundTransferReversal decodes data.object as a RefundTransferReversal
// (refund_transfer_reversal.failed).
func (d EventData) RefundTransferReversal() (*RefundTransferReversal, error) {
	return decodeAs[RefundTransferReversal](d.Object)
}

// TransferRecipientCreateParams is the body of POST /v1/transfer_recipients.
type TransferRecipientCreateParams struct {
	Params `json:"-"`
	// ConnectionID is the connection the account belongs to; by default the first active one, in
	// routing order, whose provider makes transfers.
	ConnectionID      string            `json:"connection_id,omitempty"`
	ProviderAccountID string            `json:"provider_account_id"` // required, e.g. acc_...
	Name              string            `json:"name"`                // required, up to 100 characters
	Reference         string            `json:"reference,omitempty"` // up to 64 characters
	Metadata          map[string]string `json:"metadata,omitempty"`
}

// TransferRecipientUpdateParams is the body of PATCH /v1/transfer_recipients/{id}. Fields left
// nil are not changed.
type TransferRecipientUpdateParams struct {
	Params `json:"-"`
	Name   *string                 `json:"name,omitempty"`
	Status TransferRecipientStatus `json:"status,omitempty"` // disabled: no new transfers
	// Metadata replaces all metadata; an empty, non-nil map clears it.
	Metadata map[string]string `json:"metadata,omitempty"`
}

// MarshalJSON keeps a Metadata map that is empty but not nil, to clear it.
func (p TransferRecipientUpdateParams) MarshalJSON() ([]byte, error) {
	type plain TransferRecipientUpdateParams
	b, err := json.Marshal(plain(p))
	if err != nil || p.Metadata == nil || len(p.Metadata) != 0 {
		return b, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	m["metadata"] = json.RawMessage("{}")
	return json.Marshal(m)
}

// TransferRecipientListParams filters GET /v1/transfer_recipients.
type TransferRecipientListParams struct {
	ListParams
	Status    TransferRecipientStatus `query:"status"`
	Reference string                  `query:"reference"` // the recipient with this reference
}

// TransferCreateItem is one transfer of a TransferCreateParams.
type TransferCreateItem struct {
	RecipientID string `json:"recipient_id"`
	Amount      int64  `json:"amount"` // minor units
	// OnHold keeps the money at the provider until released (or until HoldUntil).
	OnHold bool `json:"on_hold,omitempty"`
	// HoldUntil needs OnHold; at most a year ahead.
	HoldUntil   *time.Time        `json:"hold_until,omitempty"`
	Description string            `json:"description,omitempty"` // up to 255 characters
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// TransferCreateParams is the body of POST /v1/payments/{id}/transfers.
type TransferCreateParams struct {
	Params    `json:"-"`
	Transfers []TransferCreateItem `json:"transfers"` // 1 to 10
}

// TransferListParams filters GET /v1/transfers.
type TransferListParams struct {
	ListParams
	PaymentID   string         `query:"payment_id"`   // transfers of this payment
	RecipientID string         `query:"recipient_id"` // transfers to this recipient
	Status      TransferStatus `query:"status"`
}

// TransferEntryListParams filters GET /v1/transfer_entries. From is included, To is not.
type TransferEntryListParams struct {
	ListParams
	From        *time.Time `query:"from"`
	To          *time.Time `query:"to"`
	RecipientID string     `query:"recipient_id"`
	TransferID  string     `query:"transfer_id"`
	Currency    string     `query:"currency"`
}

// TransferTotalListParams filters GET /v1/transfer_totals. From (included) and To (not included) are
// required and at most 366 days apart.
type TransferTotalListParams struct {
	ListParams
	From        *time.Time `query:"from"`
	To          *time.Time `query:"to"`
	GroupBy     string     `query:"group_by"` // "recipient" (default) or "currency"
	RecipientID string     `query:"recipient_id"`
	Currency    string     `query:"currency"`
}

// TransferReversalParams is the body of POST /v1/transfers/{id}/reversals.
type TransferReversalParams struct {
	Params `json:"-"`
	Amount int64 `json:"amount,omitempty"` // minor units; by default all that is left of the transfer
}

// TransferHoldParams is the body of POST /v1/transfers/{id}/hold.
type TransferHoldParams struct {
	Params `json:"-"`
	// HoldUntil is when the provider releases it by itself, at most a year ahead; by default it is
	// held until released.
	HoldUntil *time.Time `json:"hold_until,omitempty"`
}

// TransferRecipientsService accesses /v1/transfer_recipients: accounts at the provider that payments
// can be transferred to.
type TransferRecipientsService struct{ c *Client }

// Create registers an account at the provider as a recipient. A destination for money: it needs
// connections:write.
func (s *TransferRecipientsService) Create(ctx context.Context, params *TransferRecipientCreateParams, opts ...RequestOption) (*TransferRecipient, error) {
	return doObj[TransferRecipient](ctx, s.c, http.MethodPost, "/v1/transfer_recipients", nil, params, opts)
}

// Retrieve fetches a recipient.
func (s *TransferRecipientsService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*TransferRecipient, error) {
	return doObj[TransferRecipient](ctx, s.c, http.MethodGet, pathf("/v1/transfer_recipients/%s", id), nil, nil, opts)
}

// Update renames a recipient, changes its metadata, or disables it (no new transfers) and enables
// it again.
func (s *TransferRecipientsService) Update(ctx context.Context, id string, params *TransferRecipientUpdateParams, opts ...RequestOption) (*TransferRecipient, error) {
	return doObj[TransferRecipient](ctx, s.c, http.MethodPatch, pathf("/v1/transfer_recipients/%s", id), nil, params, opts)
}

// List returns one page of recipients, newest first.
func (s *TransferRecipientsService) List(ctx context.Context, params *TransferRecipientListParams, opts ...RequestOption) (*List[TransferRecipient], error) {
	return getList[TransferRecipient](ctx, s.c, "/v1/transfer_recipients", encodeQuery(params), opts)
}

// Iter iterates over all recipients.
func (s *TransferRecipientsService) Iter(ctx context.Context, params *TransferRecipientListParams, opts ...RequestOption) *Iter[TransferRecipient] {
	return iterList[TransferRecipient](ctx, s.c, "/v1/transfer_recipients", encodeQuery(params), opts)
}

// TransfersService accesses /v1/transfers: parts of captured payments sent on to recipients.
type TransfersService struct{ c *Client }

// Create sends parts of a captured payment to recipients of the connection that captured it (up to
// 10 at once). It returns the transfers made, each pending or processed, failed if the provider
// refused it, or creating when the provider did not answer.
func (s *TransfersService) Create(ctx context.Context, paymentID string, params *TransferCreateParams, opts ...RequestOption) (*List[Transfer], error) {
	return doObj[List[Transfer]](ctx, s.c, http.MethodPost, pathf("/v1/payments/%s/transfers", paymentID), nil, params, opts)
}

// Retrieve fetches a transfer.
func (s *TransfersService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*Transfer, error) {
	return doObj[Transfer](ctx, s.c, http.MethodGet, pathf("/v1/transfers/%s", id), nil, nil, opts)
}

// List returns one page of transfers, newest first.
func (s *TransfersService) List(ctx context.Context, params *TransferListParams, opts ...RequestOption) (*List[Transfer], error) {
	return getList[Transfer](ctx, s.c, "/v1/transfers", encodeQuery(params), opts)
}

// Iter iterates over all transfers.
func (s *TransfersService) Iter(ctx context.Context, params *TransferListParams, opts ...RequestOption) *Iter[Transfer] {
	return iterList[Transfer](ctx, s.c, "/v1/transfers", encodeQuery(params), opts)
}

// Reverse takes money back from the recipient of a processed (or partially reversed) transfer: all
// that is left, or params.Amount. params may be nil.
func (s *TransfersService) Reverse(ctx context.Context, id string, params *TransferReversalParams, opts ...RequestOption) (*TransferReversal, error) {
	return doObj[TransferReversal](ctx, s.c, http.MethodPost, pathf("/v1/transfers/%s/reversals", id), nil, params, opts)
}

// ListReversals lists the reversals of a transfer, oldest first (all of them, in one list).
func (s *TransfersService) ListReversals(ctx context.Context, id string, opts ...RequestOption) (*List[TransferReversal], error) {
	return getList[TransferReversal](ctx, s.c, pathf("/v1/transfers/%s/reversals", id), nil, opts)
}

// Hold has the recipient's provider hold the money until released, or until params.HoldUntil.
// params may be nil.
func (s *TransfersService) Hold(ctx context.Context, id string, params *TransferHoldParams, opts ...RequestOption) (*Transfer, error) {
	return doObj[Transfer](ctx, s.c, http.MethodPost, pathf("/v1/transfers/%s/hold", id), nil, params, opts)
}

// Release releases a held transfer; the provider's settlement schedule still applies.
func (s *TransfersService) Release(ctx context.Context, id string, opts ...RequestOption) (*Transfer, error) {
	return doObj[Transfer](ctx, s.c, http.MethodPost, pathf("/v1/transfers/%s/release", id), nil, nil, opts)
}

// RetrievePlan fetches the split plan a payment was created with (directly, or through its checkout
// session or payment link) and what became of it: pending, done (TransferIDs), failed
// (FailureMessage) or skipped.
func (s *TransfersService) RetrievePlan(ctx context.Context, paymentID string, opts ...RequestOption) (*TransferPlan, error) {
	return doObj[TransferPlan](ctx, s.c, http.MethodGet, pathf("/v1/payments/%s/transfer_plan", paymentID), nil, nil, opts)
}

// ListEntries returns one page of what reached recipients and what was taken back, newest first: the
// lines of their statements. Entries of a period that is over do not change.
func (s *TransfersService) ListEntries(ctx context.Context, params *TransferEntryListParams, opts ...RequestOption) (*List[TransferEntry], error) {
	return getList[TransferEntry](ctx, s.c, "/v1/transfer_entries", encodeQuery(params), opts)
}

// IterEntries iterates over all entries.
func (s *TransfersService) IterEntries(ctx context.Context, params *TransferEntryListParams, opts ...RequestOption) *Iter[TransferEntry] {
	return iterList[TransferEntry](ctx, s.c, "/v1/transfer_entries", encodeQuery(params), opts)
}

// ListTotals returns one page of what each recipient received in a period, a row per currency, or with
// GroupBy "currency" what all of them did.
func (s *TransfersService) ListTotals(ctx context.Context, params *TransferTotalListParams, opts ...RequestOption) (*List[TransferTotal], error) {
	return getList[TransferTotal](ctx, s.c, "/v1/transfer_totals", encodeQuery(params), opts)
}

// IterTotals iterates over all totals.
func (s *TransfersService) IterTotals(ctx context.Context, params *TransferTotalListParams, opts ...RequestOption) *Iter[TransferTotal] {
	return iterList[TransferTotal](ctx, s.c, "/v1/transfer_totals", encodeQuery(params), opts)
}
