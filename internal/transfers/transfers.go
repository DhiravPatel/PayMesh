// Package transfers implements transfers of payments: part of a captured payment sent on to a recipient
// account at the same provider (a marketplace's seller, a platform's partner; Razorpay Route's linked
// accounts), optionally held from settlement until the merchant releases it, and taken back by reversals.
//
// Money leaves the merchant's account, so nothing is ever sent twice: a transfer is stored as creating
// before the provider is asked, the provider's transfer carries PayMesh's id, and after a lost answer the
// job only looks for it (Transferrer.FindTransfers); it never asks again. A transfer the provider never
// confirms fails after a day with a message to check the provider's dashboard. Reversals work the same
// way. A payment's transfers, less what was reversed, never exceed what was captured: the payment row is
// locked while they are counted.
package transfers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Event types.
const (
	EvProcessed = "transfer.processed"
	EvFailed    = "transfer.failed"
	EvReversed  = "transfer.reversed"
)

// Transfer statuses (sdk states, and creating).
const (
	StatusCreating = "creating"
)

const (
	maxPerRequest = 10
	callTimeout   = 20 * time.Second
	recoverAfter  = 2 * time.Minute  // a transfer or reversal still creating is looked up then
	giveUpAfter   = 24 * time.Hour   // and fails if the provider never shows it
	pendingEvery  = 15 * time.Minute // a pending transfer is read then
	maxHold       = 366 * 24 * time.Hour
)

// accountIDPattern bounds a provider's recipient account id (Razorpay: acc_ and up to 14 more).
var accountIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{3,64}$`)

// Service manages recipients, transfers and reversals.
type Service struct {
	DB       *db.DB
	Registry *registry.Registry
	Log      *slog.Logger
	Now      func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.DiscardHandler)
}

// ---------------- recipients ----------------

// Recipient is the API representation of a recipient account.
type Recipient struct {
	ID                string            `json:"id"`
	Object            string            `json:"object"`
	ConnectionID      string            `json:"connection_id"`
	ProviderAccountID string            `json:"provider_account_id"`
	Name              string            `json:"name"`
	Reference         string            `json:"reference,omitempty"`
	Status            string            `json:"status"`
	Metadata          map[string]string `json:"metadata"`
	Livemode          bool              `json:"livemode"`
	CreatedAt         stamp.Time        `json:"created_at"`
	UpdatedAt         stamp.Time        `json:"updated_at"`
}

const recipientCols = `id, tenant_id, environment, connection_id, provider_account_id, name, coalesce(reference,''), status, metadata,
	created_at, updated_at`

type recipient struct {
	Recipient
	tenantID, environment string
}

func scanRecipient(row pgx.Row) (*recipient, error) {
	var r recipient
	var meta []byte
	var created, updated time.Time
	err := row.Scan(&r.ID, &r.tenantID, &r.environment, &r.ConnectionID, &r.ProviderAccountID, &r.Name, &r.Reference, &r.Status, &meta,
		&created, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(meta, &r.Metadata)
	if r.Metadata == nil {
		r.Metadata = map[string]string{}
	}
	r.Object, r.Livemode, r.CreatedAt, r.UpdatedAt = "transfer_recipient", r.environment == "live", stamp.At(created), stamp.At(updated)
	return &r, nil
}

// ---------------- transfers ----------------

// transfer is a transfers row.
type transfer struct {
	ID, TenantID, Environment, PaymentID, RecipientID, ConnectionID, ProviderTransferID, Currency string
	Amount, AmountReversed                                                                        int64
	Status, SettlementStatus, FailureCode, FailureMessage, Description                            string
	OnHold                                                                                        bool
	HoldUntil, CheckAt, ProcessedAt                                                               *time.Time
	Metadata                                                                                      map[string]string
	CreateTries, Version                                                                          int
	CreatedAt, UpdatedAt                                                                          time.Time
}

func (t *transfer) scope() db.Scope {
	return db.Scope{TenantID: t.TenantID, Environment: t.Environment}
}

const transferCols = `id, tenant_id, environment, payment_id, recipient_id, connection_id, coalesce(provider_transfer_id,''), currency,
	amount, amount_reversed, status, coalesce(settlement_status,''), coalesce(failure_code,''), coalesce(failure_message,''),
	coalesce(description,''), on_hold, hold_until, check_at, processed_at, metadata, create_tries, version, created_at, updated_at`

func scanTransfer(row pgx.Row) (*transfer, error) {
	var t transfer
	var meta []byte
	err := row.Scan(&t.ID, &t.TenantID, &t.Environment, &t.PaymentID, &t.RecipientID, &t.ConnectionID, &t.ProviderTransferID, &t.Currency,
		&t.Amount, &t.AmountReversed, &t.Status, &t.SettlementStatus, &t.FailureCode, &t.FailureMessage, &t.Description, &t.OnHold,
		&t.HoldUntil, &t.CheckAt, &t.ProcessedAt, &meta, &t.CreateTries, &t.Version, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(meta, &t.Metadata)
	if t.Metadata == nil {
		t.Metadata = map[string]string{}
	}
	return &t, nil
}

// Object is the API representation of a transfer.
type Object struct {
	ID               string            `json:"id"`
	Object           string            `json:"object"`
	PaymentID        string            `json:"payment_id"`
	RecipientID      string            `json:"recipient_id"`
	Amount           int64             `json:"amount"`
	Currency         string            `json:"currency"`
	Status           string            `json:"status"`
	AmountReversed   int64             `json:"amount_reversed"`
	OnHold           bool              `json:"on_hold"`
	HoldUntil        *stamp.Time       `json:"hold_until"`
	SettlementStatus string            `json:"settlement_status,omitempty"`
	FailureCode      string            `json:"failure_code,omitempty"`
	FailureMessage   string            `json:"failure_message,omitempty"`
	Description      string            `json:"description,omitempty"`
	Metadata         map[string]string `json:"metadata"`
	Livemode         bool              `json:"livemode"`
	CreatedAt        stamp.Time        `json:"created_at"`
	ProcessedAt      *stamp.Time       `json:"processed_at,omitempty"`
}

func (t *transfer) render() *Object {
	return &Object{ID: t.ID, Object: "transfer", PaymentID: t.PaymentID, RecipientID: t.RecipientID, Amount: t.Amount, Currency: t.Currency,
		Status: t.Status, AmountReversed: t.AmountReversed, OnHold: t.OnHold, HoldUntil: stamp.Ptr(t.HoldUntil),
		SettlementStatus: t.SettlementStatus, FailureCode: t.FailureCode, FailureMessage: t.FailureMessage, Description: t.Description,
		Metadata: t.Metadata, Livemode: t.Environment == "live", CreatedAt: stamp.At(t.CreatedAt), ProcessedAt: stamp.Ptr(t.ProcessedAt)}
}

// Reversal is the API representation of a reversal.
type Reversal struct {
	ID             string     `json:"id"`
	Object         string     `json:"object"`
	TransferID     string     `json:"transfer_id"`
	Amount         int64      `json:"amount"`
	Status         string     `json:"status"` // creating, succeeded or failed
	FailureMessage string     `json:"failure_message,omitempty"`
	RefundID       string     `json:"refund_id,omitempty"` // the refund that took it back (reverse_transfers)
	Livemode       bool       `json:"livemode"`
	CreatedAt      stamp.Time `json:"created_at"`
}

// transferrer returns the transfer side of a connection's adapter and its capabilities.
func (s *Service) transferrer(ctx context.Context, conn *registry.Conn) (sdk.Transferrer, *sdk.TransferCaps, error) {
	if conn.Adapter == nil {
		return nil, nil, errNoTransfers
	}
	t, ok := sdk.Optional[sdk.Transferrer](conn.Adapter.Provider)
	if !ok {
		return nil, nil, errNoTransfers
	}
	caps, err := s.Registry.Capabilities(ctx, conn)
	if err != nil {
		return nil, nil, err
	}
	if caps.Transfers == nil {
		return nil, nil, errNoTransfers
	}
	return t, caps.Transfers, nil
}

var errNoTransfers = errors.New("transfers: the connection does not make transfers")
