// Package vaccounts implements virtual accounts: a bank account number with IFSC, or a UPI ID, that a
// provider connection opens for the merchant, usually one per customer or invoice. Customers pay into
// it by bank transfer (NEFT, RTGS, IMPS) or UPI from their own bank.
//
// The customer starts each payment, not PayMesh. The provider reports each credit (webhook, or the
// listing the background job reads) and the payments engine records it once as a payment of the
// account (payments.RecordVAPayment): a bank transfer, or a UPI payment, that behaves like any other.
//
// It works like package qrcodes: an account is stored as creating, then asked for at the provider; after
// a lost answer the job looks it up (VirtualAccounter.FindVA) before asking again. Expiry is PayMesh's,
// and the job also reads each account's state, because a provider may close an idle account without an
// event.
package vaccounts

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Event types.
const (
	EvCreated = "virtual_account.created"
	EvClosed  = "virtual_account.closed"
)

// Statuses.
const (
	StatusCreating = "creating"
	StatusActive   = "active"
	StatusClosed   = "closed"
	StatusFailed   = "failed"
)

const (
	maxLife        = 5 * 366 * 24 * time.Hour
	createTimeout  = 20 * time.Second // one call to the provider
	maxCreateTries = 3                // asks at the provider after lost answers
	giveUpAfter    = 24 * time.Hour   // a creating account whose lookups keep failing fails then
	recoverAfter   = 2 * time.Minute  // an account still creating is looked up then
	lateWindow     = 30 * time.Minute // a closed account is listed once more after this
	listOverlap    = 10 * time.Minute // listings start before the last credit seen
	busyEvery      = 15 * time.Minute // listing of an account paid lately or new
	quietEvery     = 6 * time.Hour    // listing of an account without credits lately
	listLimit      = 100
)

// Simulator credits a sandbox account as a customer's bank would (test mode).
type Simulator interface {
	CreditVA(ctx context.Context, connID, providerVAID string, amount int64, mode string) error
}

// Service manages virtual accounts.
type Service struct {
	DB        *db.DB
	Registry  *registry.Registry
	Payments  *payments.Engine
	Simulator Simulator // nil: no test transfers
	Log       *slog.Logger
	Now       func() time.Time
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

// account is a virtual_accounts row.
type account struct {
	ID, TenantID, Environment, ConnectionID, ProviderVAID, Currency string
	Receivers                                                       []string
	Name, Description, Reference, CustomerID                        string
	Metadata                                                        map[string]string
	Status, CloseReason, FailureMessage                             string
	AccountNumber, IFSC, BankName, BeneficiaryName, VPA             string
	ExpiresAt, SyncedAt, CheckAt, ClosedAt, LastPaidAt              *time.Time
	PaymentsCount                                                   int
	AmountReceived                                                  int64
	CreateTries, Version                                            int
	CreatedAt, UpdatedAt                                            time.Time
	Provider                                                        string
}

func (a *account) scope() db.Scope { return db.Scope{TenantID: a.TenantID, Environment: a.Environment} }

const accountCols = `v.id, v.tenant_id, v.environment, v.connection_id, coalesce(v.provider_va_id,''), v.currency, v.receivers,
	coalesce(v.name,''), coalesce(v.description,''), coalesce(v.reference,''), coalesce(v.customer_id,''), v.metadata, v.status,
	coalesce(v.close_reason,''), coalesce(v.failure_message,''), coalesce(v.account_number,''), coalesce(v.ifsc,''),
	coalesce(v.bank_name,''), coalesce(v.beneficiary_name,''), coalesce(v.vpa,''), v.expires_at, v.synced_at, v.check_at,
	v.closed_at, v.last_paid_at, v.payments_count, v.amount_received, v.create_tries, v.version, v.created_at, v.updated_at,
	coalesce(c.adapter_code,'')`

const accountFrom = ` FROM virtual_accounts v LEFT JOIN provider_connections c ON c.id = v.connection_id `

func scanAccount(row pgx.Row) (*account, error) {
	var a account
	var meta []byte
	err := row.Scan(&a.ID, &a.TenantID, &a.Environment, &a.ConnectionID, &a.ProviderVAID, &a.Currency, &a.Receivers, &a.Name,
		&a.Description, &a.Reference, &a.CustomerID, &meta, &a.Status, &a.CloseReason, &a.FailureMessage, &a.AccountNumber, &a.IFSC,
		&a.BankName, &a.BeneficiaryName, &a.VPA, &a.ExpiresAt, &a.SyncedAt, &a.CheckAt, &a.ClosedAt, &a.LastPaidAt, &a.PaymentsCount,
		&a.AmountReceived, &a.CreateTries, &a.Version, &a.CreatedAt, &a.UpdatedAt, &a.Provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(meta, &a.Metadata)
	if a.Metadata == nil {
		a.Metadata = map[string]string{}
	}
	return &a, nil
}

// BankAccount is where customers send a bank transfer.
type BankAccount struct {
	AccountNumber   string `json:"account_number"`
	IFSC            string `json:"ifsc"`
	BankName        string `json:"bank_name,omitempty"`
	BeneficiaryName string `json:"beneficiary_name,omitempty"`
}

// Object is the API representation of a virtual account.
type Object struct {
	ID             string            `json:"id"`
	Object         string            `json:"object"`
	Status         string            `json:"status"`
	Receivers      []string          `json:"receivers"`
	BankAccount    *BankAccount      `json:"bank_account,omitempty"`
	VPA            string            `json:"vpa,omitempty"`
	Currency       string            `json:"currency"`
	Name           string            `json:"name,omitempty"`
	Description    string            `json:"description,omitempty"`
	Reference      string            `json:"reference,omitempty"`
	CustomerID     string            `json:"customer_id,omitempty"`
	ConnectionID   string            `json:"connection_id"`
	Provider       string            `json:"provider,omitempty"`
	ExpiresAt      *stamp.Time       `json:"expires_at"`
	CloseReason    string            `json:"close_reason,omitempty"`
	ClosedAt       *stamp.Time       `json:"closed_at,omitempty"`
	FailureMessage string            `json:"failure_message,omitempty"`
	PaymentsCount  int               `json:"payments_count"`
	AmountReceived int64             `json:"amount_received"`
	Metadata       map[string]string `json:"metadata"`
	Livemode       bool              `json:"livemode"`
	CreatedAt      stamp.Time        `json:"created_at"`
	UpdatedAt      stamp.Time        `json:"updated_at"`
}

func (a *account) render() *Object {
	o := &Object{ID: a.ID, Object: "virtual_account", Status: a.Status, Receivers: a.Receivers, Currency: a.Currency, Name: a.Name,
		Description: a.Description, Reference: a.Reference, CustomerID: a.CustomerID, ConnectionID: a.ConnectionID, Provider: a.Provider,
		ExpiresAt: stamp.Ptr(a.ExpiresAt), CloseReason: a.CloseReason, ClosedAt: stamp.Ptr(a.ClosedAt), FailureMessage: a.FailureMessage,
		PaymentsCount: a.PaymentsCount, AmountReceived: a.AmountReceived, Metadata: a.Metadata, Livemode: a.Environment == "live",
		CreatedAt: stamp.At(a.CreatedAt), UpdatedAt: stamp.At(a.UpdatedAt)}
	if a.AccountNumber != "" {
		o.BankAccount = &BankAccount{AccountNumber: a.AccountNumber, IFSC: a.IFSC, BankName: a.BankName, BeneficiaryName: a.BeneficiaryName}
	}
	o.VPA = a.VPA
	return o
}

// CreateParams is POST /v1/virtual_accounts.
type CreateParams struct {
	Receivers    []string          `json:"receivers,omitempty"`
	Currency     string            `json:"currency,omitempty"`
	Name         string            `json:"name,omitempty"`
	Description  string            `json:"description,omitempty"`
	Reference    string            `json:"reference,omitempty"`
	CustomerID   string            `json:"customer_id,omitempty"`
	ConnectionID string            `json:"connection_id,omitempty"`
	ExpiresAt    *time.Time        `json:"expires_at,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
}

// check validates what does not depend on the connection.
func (p *CreateParams) check(now time.Time) error {
	if len(p.Receivers) == 0 {
		p.Receivers = []string{sdk.VAReceiverBankAccount}
	}
	seen := map[string]bool{}
	for _, r := range p.Receivers {
		if r != sdk.VAReceiverBankAccount && r != sdk.VAReceiverVPA || seen[r] {
			return apierr.Invalid("receivers", "receivers holds bank_account and/or vpa, each once")
		}
		seen[r] = true
	}
	slices.Sort(p.Receivers)
	if p.Currency == "" {
		p.Currency = "INR"
	}
	p.Currency = strings.ToUpper(p.Currency)
	if !sdk.ValidCurrency(p.Currency) {
		return apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
	}
	for _, f := range []struct {
		name, v string
		max     int
	}{{"name", p.Name, 40}, {"description", p.Description, 255}, {"reference", p.Reference, 64}} {
		if utf8.RuneCountInString(f.v) > f.max || strings.ContainsFunc(f.v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return apierr.Invalid(f.name, "%s must be at most %d characters, without control characters", f.name, f.max)
		}
	}
	if err := customers.ValidateMetadata(p.Metadata); err != nil {
		return err
	}
	if p.ExpiresAt != nil {
		t := p.ExpiresAt.UTC()
		if !t.After(now.Add(time.Minute)) {
			return apierr.Invalid("expires_at", "expires_at must be at least one minute in the future")
		}
		if t.After(now.Add(maxLife)) {
			return apierr.Invalid("expires_at", "expires_at must be within five years")
		}
		p.ExpiresAt = &t
	}
	return nil
}

// fit checks the request against the connection's capabilities.
func (p *CreateParams) fit(v *sdk.VACaps, now time.Time) error {
	for _, r := range p.Receivers {
		if !slices.Contains(v.Receivers, r) {
			return apierr.Invalid("receivers", "this connection does not open %s receivers", r)
		}
	}
	if !slices.Contains(v.Currencies, p.Currency) {
		return apierr.Param("currency_invalid", "currency", "this connection opens accounts only in %s", strings.Join(v.Currencies, ", "))
	}
	if p.ExpiresAt != nil && v.MinLife > 0 && p.ExpiresAt.Sub(now) < v.MinLife {
		return apierr.Invalid("expires_at", "an account must stay open at least %s at this connection", v.MinLife)
	}
	return nil
}

// accounter returns the virtual account side of a connection's adapter and its capabilities.
func (s *Service) accounter(ctx context.Context, conn *registry.Conn) (sdk.VirtualAccounter, *sdk.VACaps, error) {
	if conn.Adapter == nil {
		return nil, nil, errNoAccounts
	}
	va, ok := sdk.Optional[sdk.VirtualAccounter](conn.Adapter.Provider)
	if !ok {
		return nil, nil, errNoAccounts
	}
	caps, err := s.Registry.Capabilities(ctx, conn)
	if err != nil {
		return nil, nil, err
	}
	if caps.VirtualAccounts == nil {
		return nil, nil, errNoAccounts
	}
	return va, caps.VirtualAccounts, nil
}

var errNoAccounts = errors.New("vaccounts: the connection does not open virtual accounts")

// usable reports whether a connection may open a new account in a currency.
func usable(c *registry.Conn, currency string) bool {
	return c.Status == "active" && (len(c.Currencies) == 0 || slices.Contains(c.Currencies, currency))
}

// pick chooses the connection of a new account: the one asked for, else the first active connection (in
// routing order) whose adapter opens such accounts.
func (s *Service) pick(ctx context.Context, sc db.Scope, p *CreateParams) (*registry.Conn, sdk.VirtualAccounter, *sdk.VACaps, error) {
	if p.ConnectionID != "" {
		conn, err := s.Registry.Get(ctx, sc, p.ConnectionID)
		if err != nil {
			return nil, nil, nil, apierr.Param("resource_missing", "connection_id", "no such connection: '%s'", p.ConnectionID)
		}
		va, v, err := s.accounter(ctx, conn)
		if errors.Is(err, errNoAccounts) {
			return nil, nil, nil, apierr.Invalid("connection_id", "the connection's provider does not open virtual accounts")
		}
		if err != nil {
			return nil, nil, nil, err
		}
		if !usable(conn, p.Currency) {
			return nil, nil, nil, apierr.Invalid("connection_id", "the connection must be active, with %s enabled", p.Currency)
		}
		return conn, va, v, nil
	}
	var conns []*registry.Conn
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		conns, err = s.Registry.ListScope(ctx, tx, sc)
		return err
	}); err != nil {
		return nil, nil, nil, err
	}
	for _, c := range conns {
		if !usable(c, p.Currency) {
			continue
		}
		conn, err := s.Registry.Get(ctx, sc, c.ID) // with its adapter
		if err != nil {
			continue
		}
		va, v, err := s.accounter(ctx, conn)
		if err != nil || !slices.Contains(v.Currencies, p.Currency) || slices.ContainsFunc(p.Receivers, func(r string) bool { return !slices.Contains(v.Receivers, r) }) {
			continue
		}
		return conn, va, v, nil
	}
	return nil, nil, nil, apierr.New("invalid_request", "no active connection opens virtual accounts in %s: add one whose provider does (Razorpay, or the sandbox in test mode)", p.Currency)
}
