// Package qrcodes implements UPI QR codes: a code made at a provider connection that customers
// scan with any UPI app to pay the merchant, at a counter, on an invoice or on a delivery.
//
// The customer starts each payment, not PayMesh. The provider reports it (webhook, or the listing
// the background job reads) and the payments engine records it once as a payment of the code
// (payments.RecordQRPayment), which then behaves like any other payment: events, refunds,
// reconciliation, analytics.
//
// A code is first stored as creating, then asked for at the provider. Providers do not document
// idempotent creation, so after a lost answer the job looks the code up (QRCoder.FindQR) before
// asking again. Expiry is PayMesh's: the job closes a code when it expires, because providers do not
// report a code that closed by itself.
package qrcodes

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
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Event types.
const (
	EvCreated = "qr_code.created"
	EvClosed  = "qr_code.closed"
)

// Statuses.
const (
	StatusCreating = "creating"
	StatusActive   = "active"
	StatusClosed   = "closed"
	StatusFailed   = "failed"
)

const (
	defaultSingleLife = 24 * time.Hour // single-use code without expires_at
	maxLife           = 5 * 366 * 24 * time.Hour
	createTimeout     = 20 * time.Second // one call to the provider
	maxCreateTries    = 3                // asks at the provider after lost answers
	recoverAfter      = 2 * time.Minute  // a code still creating is looked up then
	giveUpAfter       = 24 * time.Hour   // a code the provider has not confirmed by then fails
	lateWindow        = 30 * time.Minute // a closed code is listed once more after this
	listOverlap       = 10 * time.Minute // listings start before the last payment seen
	busyEvery         = 15 * time.Minute // listing of a code paid lately or new
	quietEvery        = 6 * time.Hour    // listing of a code without payments lately
	listLimit         = 100
)

// Simulator pays a sandbox code as a customer would (test mode).
type Simulator interface {
	PayQR(ctx context.Context, connID, providerQRID string, amount int64) error
}

// Service manages QR codes.
type Service struct {
	DB        *db.DB
	Registry  *registry.Registry
	Payments  *payments.Engine
	Simulator Simulator // nil: no test payments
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

// code is a qr_codes row.
type code struct {
	ID, TenantID, Environment, ConnectionID, ProviderQRID, Usage, Currency string
	Amount                                                                 *int64
	Name, Description, Reference, CustomerID                               string
	Metadata                                                               map[string]string
	Status, CloseReason, FailureMessage, ImageURL, Payload                 string
	ExpiresAt, SyncedAt, CheckAt, ClosedAt, LastPaidAt                     *time.Time
	PaymentsCount                                                          int
	AmountReceived                                                         int64
	CreateTries, Version                                                   int
	CreatedAt, UpdatedAt                                                   time.Time
	Provider                                                               string
}

func (c *code) scope() db.Scope { return db.Scope{TenantID: c.TenantID, Environment: c.Environment} }

const codeCols = `q.id, q.tenant_id, q.environment, q.connection_id, coalesce(q.provider_qr_id,''), q.usage, q.currency, q.amount,
	coalesce(q.name,''), coalesce(q.description,''), coalesce(q.reference,''), coalesce(q.customer_id,''), q.metadata, q.status,
	coalesce(q.close_reason,''), coalesce(q.failure_message,''), coalesce(q.image_url,''), coalesce(q.payload,''), q.expires_at,
	q.synced_at, q.check_at, q.closed_at, q.last_paid_at, q.payments_count, q.amount_received, q.create_tries, q.version,
	q.created_at, q.updated_at,
	coalesce(c.adapter_code,'')`

const codeFrom = ` FROM qr_codes q LEFT JOIN provider_connections c ON c.id = q.connection_id `

func scanCode(row pgx.Row) (*code, error) {
	var c code
	var meta []byte
	err := row.Scan(&c.ID, &c.TenantID, &c.Environment, &c.ConnectionID, &c.ProviderQRID, &c.Usage, &c.Currency, &c.Amount,
		&c.Name, &c.Description, &c.Reference, &c.CustomerID, &meta, &c.Status, &c.CloseReason, &c.FailureMessage, &c.ImageURL,
		&c.Payload, &c.ExpiresAt, &c.SyncedAt, &c.CheckAt, &c.ClosedAt, &c.LastPaidAt, &c.PaymentsCount, &c.AmountReceived,
		&c.CreateTries, &c.Version, &c.CreatedAt, &c.UpdatedAt, &c.Provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(meta, &c.Metadata)
	if c.Metadata == nil {
		c.Metadata = map[string]string{}
	}
	return &c, nil
}

// Object is the API representation of a code.
type Object struct {
	ID             string            `json:"id"`
	Object         string            `json:"object"`
	Status         string            `json:"status"`
	Usage          string            `json:"usage"`
	Amount         *int64            `json:"amount"`
	Currency       string            `json:"currency"`
	Name           string            `json:"name,omitempty"`
	Description    string            `json:"description,omitempty"`
	Reference      string            `json:"reference,omitempty"`
	CustomerID     string            `json:"customer_id,omitempty"`
	ConnectionID   string            `json:"connection_id"`
	Provider       string            `json:"provider,omitempty"`
	ImageURL       string            `json:"image_url,omitempty"`
	UPIURI         string            `json:"upi_uri,omitempty"`
	SVG            string            `json:"svg,omitempty"`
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

func (c *code) render() *Object {
	o := &Object{ID: c.ID, Object: "qr_code", Status: c.Status, Usage: c.Usage, Amount: c.Amount, Currency: c.Currency, Name: c.Name,
		Description: c.Description, Reference: c.Reference, CustomerID: c.CustomerID, ConnectionID: c.ConnectionID, Provider: c.Provider,
		ExpiresAt: stamp.Ptr(c.ExpiresAt), CloseReason: c.CloseReason, ClosedAt: stamp.Ptr(c.ClosedAt), FailureMessage: c.FailureMessage,
		PaymentsCount: c.PaymentsCount, AmountReceived: c.AmountReceived, Metadata: c.Metadata, Livemode: c.Environment == "live",
		CreatedAt: stamp.At(c.CreatedAt), UpdatedAt: stamp.At(c.UpdatedAt)}
	if c.Status == StatusActive || c.Status == StatusClosed {
		o.ImageURL, o.UPIURI = c.ImageURL, c.Payload
		if c.Payload != "" {
			if svg, err := checkout.QRSVG(c.Payload); err == nil {
				o.SVG = svg
			}
		}
	}
	return o
}

// CreateParams is POST /v1/qr_codes.
type CreateParams struct {
	Usage        string            `json:"usage"`
	Amount       *int64            `json:"amount,omitempty"`
	Currency     string            `json:"currency"`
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
	if p.Usage == "" {
		p.Usage = sdk.QRMultipleUse
	}
	if p.Usage != sdk.QRSingleUse && p.Usage != sdk.QRMultipleUse {
		return apierr.Invalid("usage", "usage must be single_use or multiple_use")
	}
	p.Currency = strings.ToUpper(p.Currency)
	if !sdk.ValidCurrency(p.Currency) {
		return apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
	}
	if p.Amount != nil && *p.Amount <= 0 {
		return apierr.Invalid("amount", "amount must be a positive number of minor units")
	}
	if p.Usage == sdk.QRSingleUse && p.Amount == nil {
		return apierr.Invalid("amount", "a single_use code needs an amount")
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

// fit checks the request against the connection's QR capabilities and sets a single-use code's
// default expiry.
func (p *CreateParams) fit(q *sdk.QRCaps, now time.Time) error {
	if !slices.Contains(q.Usages, p.Usage) {
		return apierr.Invalid("usage", "this connection does not make %s codes", p.Usage)
	}
	if !slices.Contains(q.Currencies, p.Currency) {
		return apierr.Param("currency_invalid", "currency", "this connection makes codes only in %s", strings.Join(q.Currencies, ", "))
	}
	if p.Usage == sdk.QRMultipleUse && p.Amount != nil && !q.FixedMultiple {
		return apierr.Invalid("amount", "this connection makes multiple_use codes only without a fixed amount")
	}
	if p.Amount != nil && q.MaxAmount > 0 && *p.Amount > q.MaxAmount {
		return apierr.Invalid("amount", "amount must be at most %d at this connection", q.MaxAmount)
	}
	if p.Usage != sdk.QRSingleUse {
		return nil
	}
	if p.ExpiresAt == nil {
		at := now.Add(defaultSingleLife)
		if q.SingleUseMaxLife > 0 && q.SingleUseMaxLife < defaultSingleLife {
			at = now.Add(q.SingleUseMaxLife)
		}
		p.ExpiresAt = &at
	}
	life := p.ExpiresAt.Sub(now)
	if q.SingleUseMinLife > 0 && life < q.SingleUseMinLife {
		return apierr.Invalid("expires_at", "a single_use code must stay open at least %s at this connection", q.SingleUseMinLife)
	}
	if q.SingleUseMaxLife > 0 && life > q.SingleUseMaxLife {
		return apierr.Invalid("expires_at", "a single_use code can stay open at most %s at this connection", q.SingleUseMaxLife)
	}
	return nil
}

// coder returns the QR side of a connection's adapter and its capabilities.
func (s *Service) coder(ctx context.Context, conn *registry.Conn) (sdk.QRCoder, *sdk.QRCaps, error) {
	if conn.Adapter == nil {
		return nil, nil, errNoCoder
	}
	qc, ok := sdk.Optional[sdk.QRCoder](conn.Adapter.Provider)
	if !ok {
		return nil, nil, errNoCoder
	}
	caps, err := s.Registry.Capabilities(ctx, conn)
	if err != nil {
		return nil, nil, err
	}
	if caps.QRCodes == nil {
		return nil, nil, errNoCoder
	}
	return qc, caps.QRCodes, nil
}

var errNoCoder = errors.New("qrcodes: the connection does not make QR codes")

// usable reports whether a connection may make a new code in a currency.
func usable(c *registry.Conn, currency string) bool {
	if c.Status != "active" || (len(c.Currencies) > 0 && !slices.Contains(c.Currencies, currency)) {
		return false
	}
	_, upi := c.EnabledMethods[sdk.MethodUPI]
	return upi
}

// pick chooses the connection of a new code: the one asked for, else the first active connection (in
// routing order) whose adapter makes codes in the currency.
func (s *Service) pick(ctx context.Context, sc db.Scope, p *CreateParams) (*registry.Conn, sdk.QRCoder, *sdk.QRCaps, error) {
	if p.ConnectionID != "" {
		conn, err := s.Registry.Get(ctx, sc, p.ConnectionID)
		if err != nil {
			return nil, nil, nil, apierr.Param("resource_missing", "connection_id", "no such connection: '%s'", p.ConnectionID)
		}
		qc, q, err := s.coder(ctx, conn)
		if errors.Is(err, errNoCoder) {
			return nil, nil, nil, apierr.Invalid("connection_id", "the connection's provider does not make UPI QR codes")
		}
		if err != nil {
			return nil, nil, nil, err
		}
		if !usable(conn, p.Currency) {
			return nil, nil, nil, apierr.Invalid("connection_id", "the connection must be active, with UPI and %s enabled", p.Currency)
		}
		return conn, qc, q, nil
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
		qc, q, err := s.coder(ctx, conn)
		if err != nil || !slices.Contains(q.Currencies, p.Currency) || !slices.Contains(q.Usages, p.Usage) {
			continue
		}
		return conn, qc, q, nil
	}
	return nil, nil, nil, apierr.New("invalid_request", "no active connection makes UPI QR codes in %s: add one whose provider does (Razorpay, or the sandbox in test mode)", p.Currency)
}
