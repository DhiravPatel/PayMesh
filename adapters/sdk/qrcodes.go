package adaptersdk

import (
	"context"
	"time"
)

// UPI QR codes (contract 2.11): a code the merchant prints or shows, which customers scan with any
// UPI app. The customer starts the payment, not PayMesh: the provider reports each payment made with
// a code, and the core records it as a payment of the code.

// QR code usages.
const (
	QRSingleUse   = "single_use"   // one payment of a fixed amount, then the code closes
	QRMultipleUse = "multiple_use" // any number of payments until the code is closed
)

// QR code states.
const (
	QRActive = "active"
	QRClosed = "closed"
)

// Reasons a QR code closed.
const (
	QRClosedPaid    = "paid"    // a single-use code was paid
	QRClosedClosed  = "closed"  // closed on request
	QRClosedExpired = "expired" // its expiry passed
)

// QRCaps declares UPI QR codes. Implemented iff QRCoder is.
type QRCaps struct {
	Usages     []string `json:"usages"`     // QRSingleUse, QRMultipleUse
	Currencies []string `json:"currencies"` // usually INR
	// FixedMultiple: a multiple-use code may have a fixed amount. Single-use codes always have one.
	FixedMultiple bool `json:"fixed_multiple"`
	// SingleUseMinLife and SingleUseMaxLife bound the expiry of a single-use code from its creation
	// (0: no bound); the provider closes it then. Multiple-use codes take no expiry at the provider:
	// the core closes them.
	SingleUseMinLife time.Duration `json:"single_use_min_life,omitempty"`
	SingleUseMaxLife time.Duration `json:"single_use_max_life,omitempty"`
	// MaxAmount in minor units (0: none).
	MaxAmount int64 `json:"max_amount,omitempty"`
}

// CreateQRRequest asks the provider for a code.
type CreateQRRequest struct {
	// QRCodeID is PayMesh's id of the code (qrc_...). The adapter stores it at the provider (notes,
	// metadata) so that FindQR can find the code after a lost response: providers do not document
	// idempotent creation of codes.
	QRCodeID string
	Usage    string
	Amount   *Money // fixed amount; nil lets the customer type it (multiple use only)
	Currency string
	// Name is shown on the code or in the customer's app where the provider supports it (at most 40
	// characters); Description is the merchant's note.
	Name, Description string
	// ExpiresAt closes a single-use code (zero for multiple use).
	ExpiresAt time.Time
	NotifyURL string
}

// QRRef identifies a code at the provider.
type QRRef struct {
	QRCodeID     string
	ProviderQRID string    // empty when the create response was lost
	CreatedAt    time.Time // when PayMesh asked for it: FindQR searches around it
}

// QRCodeObservation is the provider's view of a code.
type QRCodeObservation struct {
	ProviderQRID string
	QRCodeID     string // PayMesh's id when the provider returns what CreateQR stored, else empty
	State        string // QRActive or QRClosed
	CloseReason  string // QRClosedPaid, QRClosedClosed or QRClosedExpired when State is QRClosed
	// ImageURL is the provider's image of the code; Payload is the text the code encodes (a UPI
	// intent, upi://pay?...), when the provider gives it, so that PayMesh can draw the code itself.
	// At least one of them is set for an active code.
	ImageURL string
	Payload  string
	// Payment is set for a payment made with the code (ObsQRCode observations and ListQRPayments).
	Payment *QRPayment
}

// QRPayment is a payment a customer made with a code.
type QRPayment struct {
	Amount Money
	// Payment carries the provider's ids, state (only AttemptSucceeded and AttemptAuthorized are
	// recorded), method details (masked VPA), fees, RRN and the provider's time of the payment.
	Payment PaymentObservation
}

// QRCoder makes and closes UPI QR codes. Optional; declared with Capabilities.QRCodes.
type QRCoder interface {
	// CreateQR makes a code. A definitive refusal is ErrBadRequest (or another non-retryable
	// AdapterError); a timeout or 5xx leaves it unknown whether the code exists: the core then calls
	// FindQR before asking again.
	CreateQR(ctx context.Context, conn Connection, req CreateQRRequest) (QRCodeObservation, error)
	// FindQR returns the code made for ref.QRCodeID (searching around ref.CreatedAt) or with
	// ref.ProviderQRID; nil, nil when the provider has none.
	FindQR(ctx context.Context, conn Connection, ref QRRef) (*QRCodeObservation, error)
	// CloseQR closes a code so that it accepts no more payments. Idempotent: a code that is closed
	// already (also by expiry) is a success.
	CloseQR(ctx context.Context, conn Connection, ref QRRef) (QRCodeObservation, error)
	// ListQRPayments returns the payments made with a code since a time, oldest first, so that a
	// missed webhook is caught up. At most limit of them; the core asks again from the last one.
	ListQRPayments(ctx context.Context, conn Connection, ref QRRef, since time.Time, limit int) ([]QRPayment, error)
}
