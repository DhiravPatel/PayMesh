package adaptersdk

import (
	"context"
	"time"
)

// Virtual accounts (contract 2.12): a bank account number (and IFSC), or a UPI ID, that the provider
// opens for the merchant, usually one per customer or invoice. Customers pay by bank transfer (NEFT,
// RTGS, IMPS) or UPI from their own bank; the provider reports each credit and the core records it as a
// payment of the account. Like QR codes (contract 2.11), the customer starts each payment.

// Receivers of a virtual account.
const (
	VAReceiverBankAccount = "bank_account"
	VAReceiverVPA         = "vpa"
)

// Virtual account states.
const (
	VAActive = "active"
	VAClosed = "closed"
)

// Reasons a virtual account closed.
const (
	VAClosedClosed  = "closed"  // closed on request
	VAClosedExpired = "expired" // its expiry passed
	VAClosedIdle    = "idle"    // the provider closed it after it was not used for long
)

// Transfer modes.
const (
	TransferNEFT = "NEFT"
	TransferRTGS = "RTGS"
	TransferIMPS = "IMPS"
	TransferUPI  = "UPI"
)

// VACaps declares virtual accounts. Implemented iff VirtualAccounter is.
type VACaps struct {
	Receivers  []string `json:"receivers"`  // VAReceiverBankAccount, VAReceiverVPA
	Currencies []string `json:"currencies"` // usually INR
	// MinLife is the shortest time to an expiry the provider accepts (0: none). An account without an
	// expiry stays open until it is closed.
	MinLife time.Duration `json:"min_life,omitempty"`
	// IdleClose is how long the provider keeps an account open that takes no payment (0: for ever); the
	// core then sees it closed (VAClosedIdle).
	IdleClose time.Duration `json:"idle_close,omitempty"`
}

// CreateVARequest asks the provider for a virtual account.
type CreateVARequest struct {
	// VirtualAccountID is PayMesh's id (vacc_...). The adapter stores it at the provider (notes) so
	// that FindVA can find the account after a lost response.
	VirtualAccountID string
	Receivers        []string
	// Name is the label the payer may see; Description the merchant's note.
	Name, Description string
	ExpiresAt         time.Time // zero: no expiry
	NotifyURL         string
}

// VARef identifies a virtual account at the provider.
type VARef struct {
	VirtualAccountID string
	ProviderVAID     string    // empty when the create response was lost
	CreatedAt        time.Time // when PayMesh asked for it: FindVA searches around it
}

// VABankAccount is where customers send a bank transfer. Not secret: the merchant gives it out.
type VABankAccount struct {
	AccountNumber string
	IFSC          string
	BankName      string
	Name          string // the beneficiary name the payer's bank shows
}

// VAObservation is the provider's view of a virtual account.
type VAObservation struct {
	ProviderVAID     string
	VirtualAccountID string // PayMesh's id when the provider returns what CreateVA stored
	State            string // VAActive or VAClosed
	CloseReason      string // VAClosedClosed, VAClosedExpired or VAClosedIdle when closed
	BankAccount      *VABankAccount
	VPA              string // the UPI ID customers can pay, when the account has one
	// Payment is set for a credit (ObsVirtualAccount observations and ListVAPayments).
	Payment *VAPayment
}

// VAPayment is a credit to a virtual account.
type VAPayment struct {
	Amount Money
	Mode   string // TransferNEFT, TransferRTGS, TransferIMPS or TransferUPI
	// PayerAccountLast4 and PayerIFSC say where the money came from, when the payer's bank sent it;
	// PayerVPAMasked for UPI. The payer's name and full account number are not passed on.
	PayerAccountLast4, PayerIFSC, PayerVPAMasked string
	// Payment carries the provider's ids, state (only AttemptSucceeded and AttemptAuthorized are
	// recorded), the transfer's reference as UTR (RRN for UPI), fees and the provider's time of the credit.
	Payment PaymentObservation
}

// VirtualAccounter opens and closes virtual accounts. Optional; declared with Capabilities.VirtualAccounts.
type VirtualAccounter interface {
	// CreateVA opens an account. A definitive refusal is ErrBadRequest (or another non-retryable
	// AdapterError); after a timeout or 5xx the core calls FindVA before asking again.
	CreateVA(ctx context.Context, conn Connection, req CreateVARequest) (VAObservation, error)
	// FindVA returns the account made for ref.VirtualAccountID (searching around ref.CreatedAt) or with
	// ref.ProviderVAID, with its current state; nil, nil when the provider has none.
	FindVA(ctx context.Context, conn Connection, ref VARef) (*VAObservation, error)
	// CloseVA closes an account so that it takes no more money. Idempotent.
	CloseVA(ctx context.Context, conn Connection, ref VARef) (VAObservation, error)
	// ListVAPayments returns the credits since a time, oldest first, at most limit of them; Payment
	// .ObservedAt is the provider's time of each credit. The core asks again from the last one.
	ListVAPayments(ctx context.Context, conn Connection, ref VARef, since time.Time, limit int) ([]VAPayment, error)
}
