package vaccounts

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

// Routes registers the virtual account API. Accounts ask for payments like payment links: opening and
// closing them needs payments:write or payment_links:write, reading payments:read or payment_links:read.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/virtual_accounts", s.handleCreate)
	httpx.Route(m, "GET /v1/virtual_accounts", s.handleList)
	httpx.Route(m, "GET /v1/virtual_accounts/{id}", s.handleGet)
	httpx.Route(m, "POST /v1/virtual_accounts/{id}/close", s.handleClose)
	httpx.Route(m, "POST /v1/virtual_accounts/{id}/test_transfer", s.handleTestTransfer)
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
	conn, va, v, err := s.pick(ctx, sc, &in)
	if err != nil {
		return err
	}
	if err := in.fit(v, now); err != nil {
		return err
	}
	a := &account{ID: ids.New(ids.VirtualAccount), TenantID: sc.TenantID, Environment: sc.Environment, ConnectionID: conn.ID,
		Receivers: in.Receivers, Currency: in.Currency, Name: in.Name, Description: in.Description, Reference: in.Reference,
		CustomerID: in.CustomerID, Metadata: in.Metadata, ExpiresAt: in.ExpiresAt}
	if a.Metadata == nil {
		a.Metadata = map[string]string{}
	}
	actor := actorOf(r)
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if a.CustomerID != "" {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM customers WHERE id = $1 AND tenant_id = $2 AND environment = $3)`,
				a.CustomerID, sc.TenantID, sc.Environment).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return apierr.Param("resource_missing", "customer_id", "no such customer: '%s'", a.CustomerID)
			}
		}
		if a.Reference != "" {
			var taken string
			err := tx.QueryRow(ctx, `SELECT id FROM virtual_accounts WHERE tenant_id = $1 AND environment = $2 AND reference = $3`,
				sc.TenantID, sc.Environment, a.Reference).Scan(&taken)
			if err == nil {
				return apierr.Param("order_id_duplicate", "reference", "reference %q is used by %s", a.Reference, taken)
			}
			if !errors.Is(db.NotFound(err), db.ErrNotFound) {
				return err
			}
		}
		// The job looks the account up if this request dies before the provider's answer is stored.
		if _, err := tx.Exec(ctx, `INSERT INTO virtual_accounts (id, tenant_id, environment, connection_id, receivers, currency, name,
			description, reference, customer_id, metadata, expires_at, check_at, create_tries, created_by, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,''),NULLIF($9,''),NULLIF($10,''),$11,$12,$13,1,$14,$15)`,
			a.ID, sc.TenantID, sc.Environment, a.ConnectionID, a.Receivers, a.Currency, a.Name, a.Description, a.Reference,
			a.CustomerID, a.Metadata, a.ExpiresAt, now.Add(recoverAfter), actor.ActorID, now); err != nil {
			if db.IsUniqueViolation(err) {
				return apierr.Param("order_id_duplicate", "reference", "reference %q is used by another account", a.Reference)
			}
			return err
		}
		if err := idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), a.ID); err != nil {
			return err
		}
		e := actor
		e.Action, e.ObjectType, e.ObjectID = "virtual_account.create", "virtual_account", a.ID
		e.Details = map[string]any{"receivers": a.Receivers, "connection_id": a.ConnectionID, "customer_id": a.CustomerID}
		_, err := audit.Write(ctx, tx, e)
		return err
	})
	if err != nil {
		return err
	}
	a.CreatedAt = now
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), createTimeout)
	defer cancel()
	if err := s.ask(call, conn, va, a, false); err != nil {
		// The account stays creating: the job finds out what happened.
		s.log().Warn("virtual account not confirmed by the provider yet", "virtual_account_id", a.ID, "error", err)
	}
	o, err := s.Get(ctx, sc, a.ID)
	if err != nil {
		return err
	}
	httpx.Created(w, o)
	return nil
}

// Get returns an account.
func (s *Service) Get(ctx context.Context, sc db.Scope, id string) (*Object, error) {
	a, err := s.load(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	return a.render(), nil
}

// load reads an account for the API.
func (s *Service) load(ctx context.Context, sc db.Scope, id string) (*account, error) {
	var a *account
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		a, err = scanAccount(tx.QueryRow(ctx, `SELECT `+accountCols+accountFrom+` WHERE v.id = $1 AND v.tenant_id = $2 AND v.environment = $3`,
			id, sc.TenantID, sc.Environment))
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("virtual_account", id)
	}
	return a, err
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) error {
	if err := requireRead(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.VirtualAccount)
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
	if pg.StartingAfter != "" && !ids.Valid(pg.StartingAfter, ids.VirtualAccount) {
		return apierr.Invalid("starting_after", "starting_after must be a vacc_ id")
	}
	q := r.URL.Query()
	status, customer, ref := q.Get("status"), q.Get("customer_id"), q.Get("reference")
	switch status {
	case "", StatusCreating, StatusActive, StatusClosed, StatusFailed:
	default:
		return apierr.Invalid("status", "status must be creating, active, closed or failed")
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	out := []*Object{}
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		query, args := `SELECT `+accountCols+accountFrom+` WHERE v.tenant_id = $1 AND v.environment = $2`, []any{sc.TenantID, sc.Environment}
		arg := func(v any) string {
			args = append(args, v)
			return "$" + strconv.Itoa(len(args))
		}
		if status != "" {
			query += ` AND v.status = ` + arg(status)
		}
		if customer != "" {
			query += ` AND v.customer_id = ` + arg(customer)
		}
		if ref != "" {
			query += ` AND v.reference = ` + arg(ref)
		}
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM virtual_accounts WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			query += ` AND (v.created_at, v.id) < (` + arg(at) + `, ` + arg(pg.StartingAfter) + `)`
		}
		rows, err := tx.Query(ctx, query+fmt.Sprintf(` ORDER BY v.created_at DESC, v.id DESC LIMIT %d`, pg.Limit+1), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			a, err := scanAccount(rows)
			if err != nil {
				return err
			}
			out = append(out, a.render())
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
	id, err := httpx.IDParam(r, "id", ids.VirtualAccount)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	a, err := s.load(ctx, sc, id)
	if err != nil {
		return err
	}
	switch a.Status {
	case StatusCreating:
		return apierr.Transition("the account is still being opened at the provider; try again in a minute")
	case StatusActive:
		actor := actorOf(r)
		if err := s.closeAt(context.WithoutCancel(ctx), a, sdk.VAClosedClosed, &actor); err != nil {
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

// TestTransferParams is POST /v1/virtual_accounts/{id}/test_transfer.
type TestTransferParams struct {
	Amount int64  `json:"amount"`
	Mode   string `json:"mode,omitempty"` // NEFT (default), RTGS, IMPS or UPI
}

// handleTestTransfer credits a sandbox account as a customer's bank would, in test mode.
func (s *Service) handleTestTransfer(w http.ResponseWriter, r *http.Request) error {
	if err := requireWrite(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.VirtualAccount)
	if err != nil {
		return err
	}
	var in TestTransferParams
	if err := httpx.Decode(w, r, &in); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	if sc.Environment != "test" {
		return apierr.New("invalid_request", "test transfers are made in test mode only")
	}
	if in.Amount <= 0 {
		return apierr.Invalid("amount", "amount must be a positive number of minor units")
	}
	if in.Mode == "" {
		in.Mode = sdk.TransferNEFT
	}
	switch in.Mode {
	case sdk.TransferNEFT, sdk.TransferRTGS, sdk.TransferIMPS:
	case sdk.TransferUPI:
	default:
		return apierr.Invalid("mode", "mode must be NEFT, RTGS, IMPS or UPI")
	}
	a, err := s.load(ctx, sc, id)
	if err != nil {
		return err
	}
	if a.Provider != "sandbox" || s.Simulator == nil {
		return apierr.New("invalid_request", "only accounts of the sandbox take test transfers; use the provider's own test tools")
	}
	if a.Status != StatusActive {
		return apierr.Transition("the account is %s", a.Status)
	}
	if a.ExpiresAt != nil && !s.now().Before(*a.ExpiresAt) {
		return apierr.Transition("the account expired; it closes within a minute")
	}
	if in.Mode == sdk.TransferUPI && a.VPA == "" || in.Mode != sdk.TransferUPI && a.AccountNumber == "" {
		return apierr.Invalid("mode", "the account has no receiver for %s", in.Mode)
	}
	if err := s.Simulator.CreditVA(ctx, a.ConnectionID, a.ProviderVAID, in.Amount, in.Mode); err != nil {
		if errors.Is(err, all.ErrSandboxVAClosed) {
			return apierr.Transition("the account is closed at the sandbox")
		}
		return fmt.Errorf("vaccounts: test transfer: %w", err)
	}
	o, err := s.Get(ctx, sc, id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}
