package adaptersdk

import (
	"context"
	"time"
)

// Transfers (contract 2.13): part of a captured payment sent on to an account the merchant's provider
// account controls (a marketplace's seller, a platform's partner: Razorpay calls them linked accounts),
// optionally held from settlement until the merchant releases it, and taken back (reversed) when needed.

// Transfer states.
const (
	TransferPending           = "pending"
	TransferProcessed         = "processed"
	TransferFailed            = "failed"
	TransferReversed          = "reversed"
	TransferPartiallyReversed = "partially_reversed"
)

// TransferCaps declares transfers. Implemented iff Transferrer is.
type TransferCaps struct {
	Currencies []string `json:"currencies"`
	// Hold: transfers can be held from settlement (SetTransferHold).
	Hold bool `json:"hold"`
	// MaxPerRequest bounds the transfers of one CreateTransfers call (0: none).
	MaxPerRequest int `json:"max_per_request,omitempty"`
	// Idempotent: CreateTransfers with the same TransferIDs, or ReverseTransfer with the same
	// ReversalID, returns the original result and never moves money again. The core then asks again
	// after a lost answer, instead of only looking the transfer up. Contract 2.14.
	Idempotent bool `json:"idempotent,omitempty"`
	// MinDelay: the provider takes transfers of a payment only this long after its capture. Contract 2.14.
	MinDelay time.Duration `json:"min_delay,omitempty"`
	// MandateDebits: CreateTransfers also takes payments made by ExecuteMandate. Without it the core refuses
	// split plans on mandates and subscriptions of the connection. Contract 2.15.
	MandateDebits bool `json:"mandate_debits,omitempty"`
}

// TransferSpec is one transfer to make.
type TransferSpec struct {
	// TransferID is PayMesh's id (xfr_...). The adapter stores it at the provider (notes) so that
	// FindTransfers can match transfers after a lost response: providers do not document idempotent
	// transfers, and a second transfer sends the money twice.
	TransferID string
	Account    string // the provider's id of the recipient account
	Amount     Money
	OnHold     bool
	HoldUntil  time.Time // zero: until released
}

// CreateTransfersRequest makes the transfers of one payment in one call.
type CreateTransfersRequest struct {
	Payment   PaymentRef
	Transfers []TransferSpec
}

// TransferObservation is the provider's view of a transfer.
type TransferObservation struct {
	ProviderTransferID string
	TransferID         string // PayMesh's id when the provider returns what CreateTransfers stored
	State              string
	Amount             Money
	AmountReversed     int64
	OnHold             bool
	HoldUntil          *time.Time
	SettlementStatus   string // the provider's (pending, on_hold, settled), shown as is
	Failure            *Failure
	ObservedAt         time.Time
}

// ReverseTransferRequest takes money back from a transfer's recipient.
type ReverseTransferRequest struct {
	// ReversalID is PayMesh's id (xfrv_...), stored at the provider so that FindReversals can match a
	// reversal after a lost response.
	ReversalID         string
	ProviderTransferID string
	Amount             Money
}

// ReversalObservation is a reversal the provider made. It exists only once it succeeded.
type ReversalObservation struct {
	ProviderReversalID string
	ReversalID         string
	Amount             Money
	ObservedAt         time.Time
}

// Transferrer makes, reads, holds and reverses transfers. Optional; declared with Capabilities.Transfers.
type Transferrer interface {
	// CreateTransfers makes the transfers of a captured payment. A definitive refusal is ErrBadRequest
	// (nothing was made); after a timeout or 5xx the core calls FindTransfers before asking again, and
	// asks only for the transfers it does not find.
	CreateTransfers(ctx context.Context, conn Connection, req CreateTransfersRequest) ([]TransferObservation, error)
	// FindTransfers returns the transfers of a payment, each with PayMesh's id when it has one.
	FindTransfers(ctx context.Context, conn Connection, payment PaymentRef) ([]TransferObservation, error)
	// GetTransfer reads one transfer.
	GetTransfer(ctx context.Context, conn Connection, providerTransferID string) (TransferObservation, error)
	// ReverseTransfer takes amount back. After a timeout the core calls FindReversals first.
	ReverseTransfer(ctx context.Context, conn Connection, req ReverseTransferRequest) (ReversalObservation, error)
	// FindReversals returns the reversals of a transfer.
	FindReversals(ctx context.Context, conn Connection, providerTransferID string) ([]ReversalObservation, error)
	// SetTransferHold holds a transfer from settlement (until a time, or until released) or releases it.
	SetTransferHold(ctx context.Context, conn Connection, providerTransferID string, onHold bool, until time.Time) (TransferObservation, error)
}
