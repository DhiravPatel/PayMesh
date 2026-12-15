package qrcodes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
)

// Routes registers the QR code API. Codes ask for payments like payment links: making and closing
// them needs payments:write or payment_links:write, reading payments:read or payment_links:read.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/qr_codes", s.handleCreate)
	httpx.Route(m, "GET /v1/qr_codes", s.handleList)
	httpx.Route(m, "GET /v1/qr_codes/{id}", s.handleGet)
	httpx.Route(m, "POST /v1/qr_codes/{id}/close", s.handleClose)
	httpx.Route(m, "POST /v1/qr_codes/{id}/test_payment", s.handleTestPayment)
}

func requireAny(r *http.Request, scopes ...string) error {
	p := httpx.Principal(r)
	if p == nil {
		return apierr.New("authentication_required", "authentication required")
	}
	for _, sc := range scopes {
		if p.Can(sc) {
			return nil
		}
	}
	return httpx.Require(r, scopes[0])
}

func requireWrite(r *http.Request) error {
	return requireAny(r, auth.ScopePaymentsWrite, auth.ScopePaymentLinksWrite)
}

func requireRead(r *http.Request) error {
	return requireAny(r, auth.ScopePaymentsRead, auth.ScopePaymentLinksRead)
}

func actorOf(r *http.Request) audit.Event {
	p, sc := httpx.Principal(r), httpx.Scope(r)
	e := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(),
		RequestID: httpx.RequestID(r.Context())}
	if a := httpx.ClientIP(r); a.IsValid() {
		e.IP = a.String()
	}
	return e
}

func writeAudit(ctx context.Context, tx db.Tx, e audit.Event, action, id string, details map[string]any) error {
	e.Action, e.ObjectType, e.ObjectID, e.Details = action, "qr_code", id, details
	_, err := audit.Write(ctx, tx, e)
	return err
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) error {
	if err := requireWrite(r); err != nil {
		return err
	}
	var in CreateParams
	if err := httpx.Decode(w, r, &in); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	now := s.now()
	if err := in.check(now); err != nil {
		return err
	}
	conn, qc, q, err := s.pick(ctx, sc, &in)
	if err != nil {
		return err
	}
	if err := in.fit(q, now); err != nil {
		return err
	}
	c := &code{ID: ids.New(ids.QRCode), TenantID: sc.TenantID, Environment: sc.Environment, ConnectionID: conn.ID, Usage: in.Usage,
		Currency: in.Currency, Amount: in.Amount, Name: in.Name, Description: in.Description, Reference: in.Reference,
		CustomerID: in.CustomerID, Metadata: in.Metadata, ExpiresAt: in.ExpiresAt}
	if c.Metadata == nil {
		c.Metadata = map[string]string{}
	}
	actor := actorOf(r)
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if c.CustomerID != "" {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM customers WHERE id = $1 AND tenant_id = $2 AND environment = $3)`,
				c.CustomerID, sc.TenantID, sc.Environment).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return apierr.Param("resource_missing", "customer_id", "no such customer: '%s'", c.CustomerID)
			}
		}
		if c.Reference != "" {
			var taken string
			err := tx.QueryRow(ctx, `SELECT id FROM qr_codes WHERE tenant_id = $1 AND environment = $2 AND reference = $3`,
				sc.TenantID, sc.Environment, c.Reference).Scan(&taken)
			if err == nil {
				return apierr.Param("order_id_duplicate", "reference", "reference %q is used by %s", c.Reference, taken)
			}
			if !errors.Is(db.NotFound(err), db.ErrNotFound) {
				return err
			}
		}
		// The job looks the code up if this request dies before the provider's answer is stored.
		if _, err := tx.Exec(ctx, `INSERT INTO qr_codes (id, tenant_id, environment, connection_id, usage, amount, currency, name, description,
			reference, customer_id, metadata, expires_at, check_at, create_tries, created_by, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),NULLIF($9,''),NULLIF($10,''),NULLIF($11,''),$12,$13,$14,1,$15,$16)`,
			c.ID, sc.TenantID, sc.Environment, c.ConnectionID, c.Usage, c.Amount, c.Currency, c.Name, c.Description, c.Reference,
			c.CustomerID, c.Metadata, c.ExpiresAt, now.Add(recoverAfter), actor.ActorID, now); err != nil {
			if db.IsUniqueViolation(err) {
				return apierr.Param("order_id_duplicate", "reference", "reference %q is used by another code", c.Reference)
			}
			return err
		}
		if err := idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), c.ID); err != nil {
			return err
		}
		return writeAudit(ctx, tx, actor, "qr_code.create", c.ID, map[string]any{"usage": c.Usage, "amount": c.Amount,
			"connection_id": c.ConnectionID})
	})
	if err != nil {
		return err
	}
	c.CreatedAt = now
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), createTimeout)
	defer cancel()
	if err := s.ask(call, conn, qc, c, false); err != nil {
		// The code stays creating: the job finds out what happened.
		s.log().Warn("qr code not confirmed by the provider yet", "qr_code_id", c.ID, "error", err)
	}
	o, err := s.Get(ctx, sc, c.ID)
	if err != nil {
		return err
	}
	httpx.Created(w, o)
	return nil
}

// Get returns a code.
func (s *Service) Get(ctx context.Context, sc db.Scope, id string) (*Object, error) {
	var c *code
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		c, err = scanCode(tx.QueryRow(ctx, `SELECT `+codeCols+codeFrom+` WHERE q.id = $1 AND q.tenant_id = $2 AND q.environment = $3`,
			id, sc.TenantID, sc.Environment))
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("qr_code", id)
	}
	if err != nil {
		return nil, err
	}
	return c.render(), nil
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) error {
	if err := requireRead(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.QRCode)
	if err != nil {
		return err
	}
	o, err := s.Get(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) error {
	if err := requireRead(r); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	if pg.StartingAfter != "" && !ids.Valid(pg.StartingAfter, ids.QRCode) {
		return apierr.Invalid("starting_after", "starting_after must be a qrc_ id")
	}
	q := r.URL.Query()
	status, usage, ref := q.Get("status"), q.Get("usage"), q.Get("reference")
	switch status {
	case "", StatusCreating, StatusActive, StatusClosed, StatusFailed:
	default:
		return apierr.Invalid("status", "status must be creating, active, closed or failed")
	}
	switch usage {
	case "", sdk.QRSingleUse, sdk.QRMultipleUse:
	default:
		return apierr.Invalid("usage", "usage must be single_use or multiple_use")
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	out := []*Object{}
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		query, args := `SELECT `+codeCols+codeFrom+` WHERE q.tenant_id = $1 AND q.environment = $2`, []any{sc.TenantID, sc.Environment}
		arg := func(v any) string {
			args = append(args, v)
			return "$" + strconv.Itoa(len(args))
		}
		if status != "" {
			query += ` AND q.status = ` + arg(status)
		}
		if usage != "" {
			query += ` AND q.usage = ` + arg(usage)
		}
		if ref != "" {
			query += ` AND q.reference = ` + arg(ref)
		}
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM qr_codes WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			query += ` AND (q.created_at, q.id) < (` + arg(at) + `, ` + arg(pg.StartingAfter) + `)`
		}
		rows, err := tx.Query(ctx, query+fmt.Sprintf(` ORDER BY q.created_at DESC, q.id DESC LIMIT %d`, pg.Limit+1), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			c, err := scanCode(rows)
			if err != nil {
				return err
			}
			o := c.render()
			o.SVG = "" // lists stay small: the code's own page has the image
			out = append(out, o)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	more := len(out) > pg.Limit
	if more {
		out = out[:pg.Limit]
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

func (s *Service) handleClose(w http.ResponseWriter, r *http.Request) error {
	if err := requireWrite(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.QRCode)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	c, err := s.load(ctx, sc, id)
	if err != nil {
		return err
	}
	switch c.Status {
	case StatusCreating:
		return apierr.Transition("the code is still being made at the provider; try again in a minute")
	case StatusActive:
		actor := actorOf(r)
		if err := s.closeAt(context.WithoutCancel(ctx), c, sdk.QRClosedClosed, &actor); err != nil {
			return err
		}
	}
	o, err := s.Get(ctx, sc, id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

// TestPaymentParams is POST /v1/qr_codes/{id}/test_payment.
type TestPaymentParams struct {
	Amount *int64 `json:"amount,omitempty"`
}

// handleTestPayment pays a sandbox code as a customer would, in test mode.
func (s *Service) handleTestPayment(w http.ResponseWriter, r *http.Request) error {
	if err := requireWrite(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.QRCode)
	if err != nil {
		return err
	}
	var in TestPaymentParams
	if err := httpx.Decode(w, r, &in); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	if sc.Environment != "test" {
		return apierr.New("invalid_request", "test payments are made in test mode only")
	}
	c, err := s.load(ctx, sc, id)
	if err != nil {
		return err
	}
	if c.Provider != "sandbox" || s.Simulator == nil {
		return apierr.New("invalid_request", "only codes of the sandbox can be paid with a test payment; pay a provider's test code with its own test app")
	}
	if c.Status != StatusActive {
		return apierr.Transition("the code is %s", c.Status)
	}
	if c.ExpiresAt != nil && !s.now().Before(*c.ExpiresAt) {
		return apierr.Transition("the code expired; it closes within a minute")
	}
	var amount int64
	switch {
	case c.Amount != nil:
		if in.Amount != nil && *in.Amount != *c.Amount {
			return apierr.Invalid("amount", "the code is for a fixed amount of %d", *c.Amount)
		}
	case in.Amount == nil || *in.Amount <= 0:
		return apierr.Invalid("amount", "the code has no fixed amount: give the amount to pay")
	default:
		amount = *in.Amount
	}
	if err := s.Simulator.PayQR(ctx, c.ConnectionID, c.ProviderQRID, amount); err != nil {
		if errors.Is(err, all.ErrSandboxQRClosed) {
			// The sandbox's clock may be ahead of PayMesh's: the code closed there first.
			return apierr.Transition("the code is closed at the sandbox")
		}
		return fmt.Errorf("qrcodes: test payment: %w", err)
	}
	o, err := s.Get(ctx, sc, id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

// load reads a code for the API.
func (s *Service) load(ctx context.Context, sc db.Scope, id string) (*code, error) {
	var c *code
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		c, err = scanCode(tx.QueryRow(ctx, `SELECT `+codeCols+codeFrom+` WHERE q.id = $1 AND q.tenant_id = $2 AND q.environment = $3`,
			id, sc.TenantID, sc.Environment))
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("qr_code", id)
	}
	return c, err
}
