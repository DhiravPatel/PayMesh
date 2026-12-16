package paymesh

import (
	"context"
	"net/http"
	"time"
)

// ===================== Virtual accounts =====================

// VirtualAccountStatus is the state of a virtual account.
type VirtualAccountStatus string

// Virtual account statuses. An account is creating until the provider confirms it, and failed when
// the provider refused it (FailureMessage).
const (
	VirtualAccountCreating VirtualAccountStatus = "creating"
	VirtualAccountActive   VirtualAccountStatus = "active"
	VirtualAccountClosed   VirtualAccountStatus = "closed"
	VirtualAccountFailed   VirtualAccountStatus = "failed"
)

// VirtualAccountReceiver is a way customers pay into a virtual account.
type VirtualAccountReceiver string

// Virtual account receivers.
const (
	ReceiverBankAccount VirtualAccountReceiver = "bank_account" // an account number with IFSC
	ReceiverVPA         VirtualAccountReceiver = "vpa"          // a UPI ID
)

// VirtualAccountCloseReason is why a closed account closed.
type VirtualAccountCloseReason string

// Virtual account close reasons.
const (
	VirtualAccountCloseClosed  VirtualAccountCloseReason = "closed"  // you closed it
	VirtualAccountCloseExpired VirtualAccountCloseReason = "expired" // ExpiresAt passed
	VirtualAccountCloseIdle    VirtualAccountCloseReason = "idle"    // the provider closed it after long without credits
)

// BankTransferMode is how the payer's bank sent the money.
type BankTransferMode string

// Bank transfer modes.
const (
	TransferNEFT BankTransferMode = "NEFT"
	TransferRTGS BankTransferMode = "RTGS"
	TransferIMPS BankTransferMode = "IMPS"
	TransferUPI  BankTransferMode = "UPI"
)

// VirtualBankAccount is where customers send a bank transfer. Give it to your customer; it is not
// secret.
type VirtualBankAccount struct {
	AccountNumber   string `json:"account_number"`
	IFSC            string `json:"ifsc"`
	BankName        string `json:"bank_name,omitempty"`
	BeneficiaryName string `json:"beneficiary_name,omitempty"`
}

// VirtualAccount is a bank account number (and IFSC), or a UPI ID, that customers pay into. Its
// credits are payments with VirtualAccountID.
type VirtualAccount struct {
	ID        string                   `json:"id"`
	Object    string                   `json:"object"`
	Status    VirtualAccountStatus     `json:"status"`
	Receivers []VirtualAccountReceiver `json:"receivers"`
	// BankAccount is set for a bank_account receiver.
	BankAccount *VirtualBankAccount `json:"bank_account,omitempty"`
	// VPA is the UPI ID customers can pay, for a vpa receiver.
	VPA         string `json:"vpa,omitempty"`
	Currency    string `json:"currency"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// Reference is your own, unique in the account and mode. Credits start their OrderID with it.
	Reference    string `json:"reference,omitempty"`
	CustomerID   string `json:"customer_id,omitempty"`
	ConnectionID string `json:"connection_id"`
	Provider     string `json:"provider,omitempty"` // the adapter of the connection, e.g. razorpay
	// ExpiresAt is when the account closes; nil when it stays open until closed.
	ExpiresAt      *time.Time                `json:"expires_at"`
	CloseReason    VirtualAccountCloseReason `json:"close_reason,omitempty"`
	ClosedAt       *time.Time                `json:"closed_at,omitempty"`
	FailureMessage string                    `json:"failure_message,omitempty"` // why a failed account was not opened
	PaymentsCount  int                       `json:"payments_count"`            // credits received
	AmountReceived int64                     `json:"amount_received"`           // their sum in minor units, before refunds
	Metadata       map[string]string         `json:"metadata,omitempty"`
	Livemode       bool                      `json:"livemode"`
	CreatedAt      time.Time                 `json:"created_at"`
	UpdatedAt      time.Time                 `json:"updated_at"`
}

// VirtualAccount decodes data.object as a VirtualAccount (virtual_account.created,
// virtual_account.closed).
func (d EventData) VirtualAccount() (*VirtualAccount, error) {
	return decodeAs[VirtualAccount](d.Object)
}

// VirtualAccountCreateParams is the body of POST /v1/virtual_accounts. Every field is optional.
type VirtualAccountCreateParams struct {
	Params `json:"-"`
	// Receivers is bank_account (the default), vpa, or both.
	Receivers   []VirtualAccountReceiver `json:"receivers,omitempty"`
	Currency    string                   `json:"currency,omitempty"`
	Name        string                   `json:"name,omitempty"`        // up to 40 characters
	Description string                   `json:"description,omitempty"` // up to 255 characters; copied to each credit
	Reference   string                   `json:"reference,omitempty"`   // unique in the account and mode; up to 64 characters
	CustomerID  string                   `json:"customer_id,omitempty"`
	// ConnectionID is the connection that opens the account; by default the first active one, in
	// routing order, whose provider opens them.
	ConnectionID string `json:"connection_id,omitempty"`
	// ExpiresAt is when the account closes, at most five years ahead (Razorpay at least 15 minutes
	// ahead). Without it the account stays open until you close it, or the provider closes it unused.
	ExpiresAt *time.Time        `json:"expires_at,omitempty"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

// VirtualAccountListParams filters GET /v1/virtual_accounts.
type VirtualAccountListParams struct {
	ListParams
	Status     VirtualAccountStatus `query:"status"`
	CustomerID string               `query:"customer_id"` // accounts of this customer
	Reference  string               `query:"reference"`   // the account with this reference
}

// VirtualAccountTestTransferParams is the body of POST /v1/virtual_accounts/{id}/test_transfer.
type VirtualAccountTestTransferParams struct {
	Params `json:"-"`
	Amount int64 `json:"amount"` // minor units
	// Mode is NEFT (the default), RTGS, IMPS, or UPI for an account with a UPI ID.
	Mode BankTransferMode `json:"mode,omitempty"`
}

// VirtualAccountsService accesses /v1/virtual_accounts: bank account numbers (with IFSC) and UPI IDs
// customers pay into.
type VirtualAccountsService struct{ c *Client }

// Create opens an account at a connection that opens them (Razorpay Smart Collect, or the sandbox in
// test mode). It is usually active in the answer, with BankAccount and/or VPA; creating for a minute
// or two when the provider did not answer, and failed when the provider refused it. params may be
// nil for a bank account at the default connection.
func (s *VirtualAccountsService) Create(ctx context.Context, params *VirtualAccountCreateParams, opts ...RequestOption) (*VirtualAccount, error) {
	return doObj[VirtualAccount](ctx, s.c, http.MethodPost, "/v1/virtual_accounts", nil, params, opts)
}

// Retrieve fetches an account.
func (s *VirtualAccountsService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*VirtualAccount, error) {
	return doObj[VirtualAccount](ctx, s.c, http.MethodGet, pathf("/v1/virtual_accounts/%s", id), nil, nil, opts)
}

// List returns one page of accounts, newest first.
func (s *VirtualAccountsService) List(ctx context.Context, params *VirtualAccountListParams, opts ...RequestOption) (*List[VirtualAccount], error) {
	return getList[VirtualAccount](ctx, s.c, "/v1/virtual_accounts", encodeQuery(params), opts)
}

// Iter iterates over all accounts.
func (s *VirtualAccountsService) Iter(ctx context.Context, params *VirtualAccountListParams, opts ...RequestOption) *Iter[VirtualAccount] {
	return iterList[VirtualAccount](ctx, s.c, "/v1/virtual_accounts", encodeQuery(params), opts)
}

// Close stops the account taking money; the provider returns later transfers to the payer. Closing a
// closed or failed account changes nothing; an account still creating cannot be closed yet (409).
func (s *VirtualAccountsService) Close(ctx context.Context, id string, opts ...RequestOption) (*VirtualAccount, error) {
	return doObj[VirtualAccount](ctx, s.c, http.MethodPost, pathf("/v1/virtual_accounts/%s/close", id), nil, nil, opts)
}

// TestTransfer sends money to a sandbox account as a customer's bank would (test mode only). It
// returns the account; the credit arrives as a payment through the sandbox's webhook.
func (s *VirtualAccountsService) TestTransfer(ctx context.Context, id string, params *VirtualAccountTestTransferParams, opts ...RequestOption) (*VirtualAccount, error) {
	return doObj[VirtualAccount](ctx, s.c, http.MethodPost, pathf("/v1/virtual_accounts/%s/test_transfer", id), nil, params, opts)
}
