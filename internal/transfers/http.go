package transfers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Routes registers the transfer API. Recipients are destinations for money: adding or enabling one needs
// connections:write (and, for dashboard users in live mode, the password again). Transfers, reversals
// and holds need payments:write; reading payments:read.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/transfer_recipients", s.handleCreateRecipient)
	httpx.Route(m, "GET /v1/transfer_recipients", s.handleListRecipients)
	httpx.Route(m, "GET /v1/transfer_recipients/{id}", s.handleGetRecipient)
	httpx.Route(m, "PATCH /v1/transfer_recipients/{id}", s.handleUpdateRecipient)
	httpx.Route(m, "POST /v1/payments/{id}/transfers", s.handleCreate)
	httpx.Route(m, "GET /v1/payments/{id}/transfer_plan", s.handleGetPlan)
	httpx.Route(m, "GET /v1/refunds/{id}/transfer_reversal", s.handleGetRefundReversal)
	httpx.Route(m, "GET /v1/transfer_entries", s.handleListEntries)
	httpx.Route(m, "GET /v1/transfer_totals", s.handleTotals)
	httpx.Route(m, "GET /v1/transfers", s.handleList)
	httpx.Route(m, "GET /v1/transfers/{id}", s.handleGet)
	httpx.Route(m, "POST /v1/transfers/{id}/reversals", s.handleReverse)
	httpx.Route(m, "GET /v1/transfers/{id}/reversals", s.handleListReversals)
	httpx.Route(m, "POST /v1/transfers/{id}/hold", s.handleHold)
	httpx.Route(m, "POST /v1/transfers/{id}/release", s.handleRelease)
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

func writeAudit(ctx context.Context, tx db.Tx, e audit.Event, action, typ, id string, details map[string]any) error {
	e.Action, e.ObjectType, e.ObjectID, e.Details = action, typ, id, details
	_, err := audit.Write(ctx, tx, e)
	return err
}

func cleanText(name, v string, limit int, required bool) error {
	if required && strings.TrimSpace(v) == "" {
		return apierr.Invalid(name, "%s is required", name)
	}
	if utf8.RuneCountInString(v) > limit || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return apierr.Invalid(name, "%s must be at most %d characters, without control characters", name, limit)
	}
	return nil
}

// ---------------- recipients ----------------

// RecipientParams is POST /v1/transfer_recipients.
type RecipientParams struct {
	ConnectionID      string            `json:"connection_id,omitempty"`
	ProviderAccountID string            `json:"provider_account_id"`
	Name              string            `json:"name"`
	Reference         string            `json:"reference,omitempty"`
	Metadata          map[string]string `json:"metadata,omitempty"`
}

func (s *Service) handleCreateRecipient(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsWrite); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	if sc.Environment == "live" {
		if err := httpx.RequireReauth(r, s.now()); err != nil {
			return err
		}
	}
	var in RecipientParams
	if err := httpx.Decode(w, r, &in); err != nil {
		return err
	}
	if !accountIDPattern.MatchString(in.ProviderAccountID) {
		return apierr.Invalid("provider_account_id", "provider_account_id is the provider's account id (e.g. Razorpay's acc_...)")
	}
	for _, f := range []error{cleanText("name", in.Name, 100, true), cleanText("reference", in.Reference, 64, false),
		customers.ValidateMetadata(in.Metadata)} {
		if f != nil {
			return f
		}
	}
	conn, err := s.pickConnection(ctx, sc, in.ConnectionID)
	if err != nil {
		return err
	}
	if in.Metadata == nil {
		in.Metadata = map[string]string{}
	}
	actor := actorOf(r)
	var out *recipient
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		out, err = scanRecipient(tx.QueryRow(ctx, `INSERT INTO transfer_recipients (id, tenant_id, environment, connection_id, provider_account_id,
			name, reference, metadata, created_by) VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8,$9) RETURNING `+recipientCols,
			ids.New(ids.TransferRecipient), sc.TenantID, sc.Environment, conn.ID, in.ProviderAccountID, in.Name, in.Reference, in.Metadata, actor.ActorID))
		if db.IsUniqueViolation(err) {
			return apierr.Param("order_id_duplicate", "provider_account_id", "the account is a recipient already, or the reference is taken")
		}
		if err != nil {
			return err
		}
		if err := idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), out.ID); err != nil {
			return err
		}
		return writeAudit(ctx, tx, actor, "transfer_recipient.create", "transfer_recipient", out.ID,
			map[string]any{"connection_id": conn.ID, "provider_account_id": in.ProviderAccountID})
	})
	if err != nil {
		return err
	}
	httpx.Created(w, out.Recipient)
	return nil
}

// pickConnection is the connection asked for, else the first active one (in routing order) whose
// provider makes transfers.
func (s *Service) pickConnection(ctx context.Context, sc db.Scope, id string) (*registry.Conn, error) {
	if id != "" {
		conn, err := s.Registry.Get(ctx, sc, id)
		if err != nil {
			return nil, apierr.Param("resource_missing", "connection_id", "no such connection: '%s'", id)
		}
		if _, _, err := s.transferrer(ctx, conn); err != nil {
			return nil, apierr.Invalid("connection_id", "the connection's provider does not make transfers")
		}
		return conn, nil
	}
	var conns []*registry.Conn
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		conns, err = s.Registry.ListScope(ctx, tx, sc)
		return err
	}); err != nil {
		return nil, err
	}
	for _, c := range conns {
		if c.Status != "active" {
			continue
		}
		conn, err := s.Registry.Get(ctx, sc, c.ID)
		if err != nil {
			continue
		}
		if _, _, err := s.transferrer(ctx, conn); err == nil {
			return conn, nil
		}
	}
	return nil, apierr.New("invalid_request", "no active connection makes transfers: add one whose provider does (Razorpay Route, or the sandbox in test mode)")
}

func (s *Service) loadRecipient(ctx context.Context, sc db.Scope, id string) (*recipient, error) {
	var out *recipient
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		out, err = scanRecipient(tx.QueryRow(ctx, `SELECT `+recipientCols+` FROM transfer_recipients WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			id, sc.TenantID, sc.Environment))
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("transfer_recipient", id)
	}
	return out, err
}

func (s *Service) handleGetRecipient(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.TransferRecipient)
	if err != nil {
		return err
	}
	rc, err := s.loadRecipient(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	httpx.OK(w, rc.Recipient)
	return nil
}

func (s *Service) handleListRecipients(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	if pg.StartingAfter != "" && !ids.Valid(pg.StartingAfter, ids.TransferRecipient) {
		return apierr.Invalid("starting_after", "starting_after must be a trcp_ id")
	}
	status := r.URL.Query().Get("status")
	if status != "" && status != "active" && status != "disabled" {
		return apierr.Invalid("status", "status must be active or disabled")
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	out := []Recipient{}
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		q, args := `SELECT `+recipientCols+` FROM transfer_recipients WHERE tenant_id = $1 AND environment = $2`, []any{sc.TenantID, sc.Environment}
		arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
		if status != "" {
			q += ` AND status = ` + arg(status)
		}
		if ref := r.URL.Query().Get("reference"); ref != "" {
			q += ` AND reference = ` + arg(ref)
		}
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM transfer_recipients WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			q += ` AND (created_at, id) < (` + arg(at) + `, ` + arg(pg.StartingAfter) + `)`
		}
		rows, err := tx.Query(ctx, q+fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT %d`, pg.Limit+1), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rc, err := scanRecipient(rows)
			if err != nil {
				return err
			}
			out = append(out, rc.Recipient)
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

// RecipientUpdate is PATCH /v1/transfer_recipients/{id}.
type RecipientUpdate struct {
	Name     *string           `json:"name,omitempty"`
	Status   *string           `json:"status,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

func (s *Service) handleUpdateRecipient(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.TransferRecipient)
	if err != nil {
		return err
	}
	var in RecipientUpdate
	if err := httpx.Decode(w, r, &in); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	if in.Name != nil {
		if err := cleanText("name", *in.Name, 100, true); err != nil {
			return err
		}
	}
	if in.Status != nil {
		switch *in.Status {
		case "active":
			// Enabling a destination for money, like adding one.
			if sc.Environment == "live" {
				if err := httpx.RequireReauth(r, s.now()); err != nil {
					return err
				}
			}
		case "disabled":
		default:
			return apierr.Invalid("status", "status must be active or disabled")
		}
	}
	if in.Metadata != nil {
		if err := customers.ValidateMetadata(in.Metadata); err != nil {
			return err
		}
	}
	actor := actorOf(r)
	var out *recipient
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		cur, err := scanRecipient(tx.QueryRow(ctx, `SELECT `+recipientCols+` FROM transfer_recipients WHERE id = $1 AND tenant_id = $2
			AND environment = $3 FOR UPDATE`, id, sc.TenantID, sc.Environment))
		if errors.Is(err, db.ErrNotFound) {
			return apierr.Missing("transfer_recipient", id)
		}
		if err != nil {
			return err
		}
		name, status, meta := cur.Name, cur.Status, cur.Metadata
		if in.Name != nil {
			name = *in.Name
		}
		if in.Status != nil {
			status = *in.Status
		}
		if in.Metadata != nil {
			meta = in.Metadata
		}
		if out, err = scanRecipient(tx.QueryRow(ctx, `UPDATE transfer_recipients SET name = $4, status = $5, metadata = $6
			WHERE id = $1 AND tenant_id = $2 AND environment = $3 RETURNING `+recipientCols, id, sc.TenantID, sc.Environment, name, status, meta)); err != nil {
			return err
		}
		return writeAudit(ctx, tx, actor, "transfer_recipient.update", "transfer_recipient", id, map[string]any{"status": status, "name": name})
	})
	if err != nil {
		return err
	}
	httpx.OK(w, out.Recipient)
	return nil
}

// ---------------- transfers ----------------

// TransferInput is one transfer of POST /v1/payments/{id}/transfers.
type TransferInput struct {
	RecipientID string            `json:"recipient_id"`
	Amount      int64             `json:"amount"`
	OnHold      bool              `json:"on_hold,omitempty"`
	HoldUntil   *time.Time        `json:"hold_until,omitempty"`
	Description string            `json:"description,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// CreateParams is POST /v1/payments/{id}/transfers.
type CreateParams struct {
	Transfers []TransferInput `json:"transfers"`
}

func (p *CreateParams) check(now time.Time) error {
	if len(p.Transfers) == 0 || len(p.Transfers) > maxPerRequest {
		return apierr.Invalid("transfers", "transfers holds 1 to %d transfers", maxPerRequest)
	}
	for i := range p.Transfers {
		t := &p.Transfers[i]
		param := fmt.Sprintf("transfers[%d]", i)
		if !ids.Valid(t.RecipientID, ids.TransferRecipient) {
			return apierr.Invalid(param+".recipient_id", "recipient_id must be a trcp_ id")
		}
		if t.Amount <= 0 {
			return apierr.Invalid(param+".amount", "amount must be a positive number of minor units")
		}
		if t.HoldUntil != nil {
			u := t.HoldUntil.UTC()
			if !t.OnHold {
				return apierr.Invalid(param+".hold_until", "hold_until needs on_hold")
			}
			if !u.After(now.Add(time.Minute)) || u.After(now.Add(maxHold)) {
				return apierr.Invalid(param+".hold_until", "hold_until must be in the future and within a year")
			}
			t.HoldUntil = &u
		}
		if err := cleanText(param+".description", t.Description, 255, false); err != nil {
			return err
		}
		if err := customers.ValidateMetadata(t.Metadata); err != nil {
			return err
		}
	}
	return nil
}

// paid is what a payment allows to transfer.
type paid struct {
	status                                          string
	captured, refunded, refundPending               int64
	currency, connectionID, providerPaymentID, pref string
	orderID                                         string
	updatedAt                                       time.Time // about when it was captured (it changes little after)
}

// tooEarly: the provider takes transfers of the payment only from until (TransferCaps.MinDelay).
type tooEarly struct{ until time.Time }

func (e tooEarly) Error() string { return "transfers: too early for the provider" }

// DisputesWithMoney are the dispute statuses in which the provider has taken the money from the
// merchant (a chargeback open, lost or accepted). Early warnings and won disputes take none.
const DisputesWithMoney = `('needs_response','under_review','lost','accepted')`

// disputeOpen: the payment's money is held by an open chargeback, which the merchant may win yet.
type disputeOpen struct{}

func (disputeOpen) Error() string { return "transfers: the payment has an open chargeback" }

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsWrite); err != nil {
		return err
	}
	paymentID, err := httpx.IDParam(r, "id", ids.Payment)
	if err != nil {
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
	rows, conn, pay, err := s.makeTransfers(ctx, sc, paymentID, in.Transfers, actorOf(r), nil)
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
	defer cancel()
	if err := s.send(call, conn, pay, rows, false); err != nil {
		s.log().Warn("transfers not confirmed by the provider yet", "payment_id", paymentID, "error", err)
	}
	out := make([]*Object, 0, len(rows))
	for _, t := range rows {
		o, err := s.get(ctx, sc, t.ID)
		if err != nil {
			return err
		}
		out = append(out, o)
	}
	httpx.JSON(w, http.StatusCreated, httpx.ListEnvelope{Object: "list", Data: out})
	return nil
}

func (s *Service) get(ctx context.Context, sc db.Scope, id string) (*Object, error) {
	t, err := s.load(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	return t.render(), nil
}

func (s *Service) load(ctx context.Context, sc db.Scope, id string) (*transfer, error) {
	var t *transfer
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		t, err = scanTransfer(tx.QueryRow(ctx, `SELECT `+transferCols+` FROM transfers WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			id, sc.TenantID, sc.Environment))
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("transfer", id)
	}
	return t, err
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Transfer)
	if err != nil {
		return err
	}
	o, err := s.get(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	if pg.StartingAfter != "" && !ids.Valid(pg.StartingAfter, ids.Transfer) {
		return apierr.Invalid("starting_after", "starting_after must be a xfr_ id")
	}
	q := r.URL.Query()
	status := q.Get("status")
	switch status {
	case "", StatusCreating, sdk.TransferPending, sdk.TransferProcessed, sdk.TransferFailed, sdk.TransferReversed, sdk.TransferPartiallyReversed:
	default:
		return apierr.Invalid("status", "unknown status %q", status)
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	out := []*Object{}
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		query, args := `SELECT `+transferCols+` FROM transfers WHERE tenant_id = $1 AND environment = $2`, []any{sc.TenantID, sc.Environment}
		arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
		if status != "" {
			query += ` AND status = ` + arg(status)
		}
		if v := q.Get("payment_id"); v != "" {
			query += ` AND payment_id = ` + arg(v)
		}
		if v := q.Get("recipient_id"); v != "" {
			query += ` AND recipient_id = ` + arg(v)
		}
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM transfers WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			query += ` AND (created_at, id) < (` + arg(at) + `, ` + arg(pg.StartingAfter) + `)`
		}
		rows, err := tx.Query(ctx, query+fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT %d`, pg.Limit+1), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			t, err := scanTransfer(rows)
			if err != nil {
				return err
			}
			out = append(out, t.render())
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

// ---------------- reversals ----------------

// ReverseParams is POST /v1/transfers/{id}/reversals.
type ReverseParams struct {
	Amount *int64 `json:"amount,omitempty"` // default: all that is left
}

func (s *Service) handleReverse(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Transfer)
	if err != nil {
		return err
	}
	var in ReverseParams
	if err := httpx.Decode(w, r, &in); err != nil {
		return err
	}
	if in.Amount != nil && *in.Amount <= 0 {
		return apierr.Invalid("amount", "amount must be a positive number of minor units")
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	actor := actorOf(r)
	var t *transfer
	var rv Reversal
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		t, err = scanTransfer(tx.QueryRow(ctx, `SELECT `+transferCols+` FROM transfers WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR UPDATE`,
			id, sc.TenantID, sc.Environment))
		if errors.Is(err, db.ErrNotFound) {
			return apierr.Missing("transfer", id)
		}
		if err != nil {
			return err
		}
		if t.Status != sdk.TransferProcessed && t.Status != sdk.TransferPartiallyReversed {
			return apierr.Transition("only a processed transfer can be reversed; this one is %s", t.Status)
		}
		var pending int64
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount), 0) FROM transfer_reversals WHERE transfer_id = $1 AND tenant_id = $2 AND status = 'creating'`,
			id, sc.TenantID).Scan(&pending); err != nil {
			return err
		}
		left := t.Amount - t.AmountReversed - pending
		amount := left
		if in.Amount != nil {
			amount = *in.Amount
		}
		if amount <= 0 || amount > left {
			return apierr.Invalid("amount", "at most %d of the transfer is left to reverse", max(left, 0))
		}
		now := s.now()
		rv = Reversal{ID: ids.New(ids.TransferReversal), Object: "transfer_reversal", TransferID: id, Amount: amount, Status: StatusCreating,
			Livemode: sc.Environment == "live", CreatedAt: stamp.At(now)}
		if _, err := tx.Exec(ctx, `INSERT INTO transfer_reversals (id, tenant_id, environment, transfer_id, amount, create_tries, check_at, created_by, created_at)
			VALUES ($1,$2,$3,$4,$5,1,$6,$7,$8)`, rv.ID, sc.TenantID, sc.Environment, id, amount, now.Add(recoverAfter), actor.ActorID, now); err != nil {
			return err
		}
		if err := idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), rv.ID); err != nil {
			return err
		}
		return writeAudit(ctx, tx, actor, "transfer.reverse", "transfer", id, map[string]any{"reversal_id": rv.ID, "amount": amount})
	})
	if err != nil {
		return err
	}
	conn, err := s.Registry.Get(ctx, sc, t.ConnectionID)
	if err == nil {
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
		defer cancel()
		if err := s.reverse(call, conn, t, rv.ID, rv.Amount, false); err != nil {
			s.log().Warn("reversal not confirmed by the provider yet", "reversal_id", rv.ID, "error", err)
		}
	}
	out, err := s.reversal(ctx, sc, rv.ID)
	if err != nil {
		return err
	}
	httpx.Created(w, out)
	return nil
}

func (s *Service) reversal(ctx context.Context, sc db.Scope, id string) (*Reversal, error) {
	var rv Reversal
	var created time.Time
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT id, transfer_id, amount, status, coalesce(failure_message,''), coalesce(refund_id,''), created_at
			FROM transfer_reversals WHERE id = $1 AND tenant_id = $2 AND environment = $3`, id, sc.TenantID, sc.Environment).
			Scan(&rv.ID, &rv.TransferID, &rv.Amount, &rv.Status, &rv.FailureMessage, &rv.RefundID, &created)
	})
	if err != nil {
		return nil, err
	}
	rv.Object, rv.Livemode, rv.CreatedAt = "transfer_reversal", sc.Environment == "live", stamp.At(created)
	return &rv, nil
}

func (s *Service) handleListReversals(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Transfer)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	if _, err := s.load(ctx, sc, id); err != nil {
		return err
	}
	out := []*Reversal{}
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM transfer_reversals WHERE transfer_id = $1 AND tenant_id = $2 AND environment = $3
			ORDER BY created_at, id`, id, sc.TenantID, sc.Environment)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, rid := range ids {
			var rv Reversal
			var created time.Time
			if err := tx.QueryRow(ctx, `SELECT id, transfer_id, amount, status, coalesce(failure_message,''), coalesce(refund_id,''), created_at
				FROM transfer_reversals WHERE id = $1 AND tenant_id = $2`, rid, sc.TenantID).
				Scan(&rv.ID, &rv.TransferID, &rv.Amount, &rv.Status, &rv.FailureMessage, &rv.RefundID, &created); err != nil {
				return err
			}
			rv.Object, rv.Livemode, rv.CreatedAt = "transfer_reversal", sc.Environment == "live", stamp.At(created)
			out = append(out, &rv)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.ListShort(w, r, out, func(r *Reversal) string { return r.ID })
}

// ---------------- holds ----------------

// HoldParams is POST /v1/transfers/{id}/hold.
type HoldParams struct {
	HoldUntil *time.Time `json:"hold_until,omitempty"` // default: until released
}

func (s *Service) handleHold(w http.ResponseWriter, r *http.Request) error {
	var in HoldParams
	if err := httpx.Decode(w, r, &in); err != nil {
		return err
	}
	if in.HoldUntil != nil {
		u := in.HoldUntil.UTC()
		if !u.After(s.now().Add(time.Minute)) || u.After(s.now().Add(maxHold)) {
			return apierr.Invalid("hold_until", "hold_until must be in the future and within a year")
		}
		in.HoldUntil = &u
	}
	return s.setHold(w, r, true, in.HoldUntil)
}

func (s *Service) handleRelease(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	return s.setHold(w, r, false, nil)
}

func (s *Service) setHold(w http.ResponseWriter, r *http.Request, onHold bool, until *time.Time) error {
	if err := httpx.Require(r, auth.ScopePaymentsWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Transfer)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	t, err := s.load(ctx, sc, id)
	if err != nil {
		return err
	}
	// A partly reversed transfer still has money with the recipient: a hold on it must be releasable.
	if t.ProviderTransferID == "" || t.Status != sdk.TransferPending && t.Status != sdk.TransferProcessed && t.Status != sdk.TransferPartiallyReversed {
		return apierr.Transition("only a pending, processed or partly reversed transfer can be held or released; this one is %s", t.Status)
	}
	conn, err := s.Registry.Get(ctx, sc, t.ConnectionID)
	if err != nil {
		return err
	}
	tr, caps, err := s.transferrer(ctx, conn)
	if err != nil || !caps.Hold {
		return apierr.Transition("the connection's provider does not hold transfers")
	}
	var u time.Time
	if until != nil {
		u = *until
	}
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
	defer cancel()
	obs, err := tr.SetTransferHold(call, s.Registry.SDKConn(conn), t.ProviderTransferID, onHold, u)
	if err != nil {
		if ae := sdk.AsAdapterError(err); ae.Definitive() {
			return apierr.New("provider_rejected", "the provider did not change the hold").Wrap(err)
		}
		return apierr.New("provider_unavailable", "the provider did not answer; try again").Wrap(err)
	}
	actor := actorOf(r)
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if err := s.observe(ctx, tx, t, obs); err != nil {
			return err
		}
		action := "transfer.release"
		if onHold {
			action = "transfer.hold"
		}
		return writeAudit(ctx, tx, actor, action, "transfer", id, map[string]any{"hold_until": until})
	})
	if err != nil {
		return err
	}
	o, err := s.get(ctx, sc, id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

// resumePrefix marks the idempotency resource of POST /v1/payments/{id}/transfers: the first transfer of
// the request, rendered with the others made with it (they share their creation time).
const resumePrefix = "xfrl_"

// Resolvers render, for an idempotent retry after a crash, what a request of this package created: keyed
// by id prefix, they return the object and whether it is final (nothing is still being confirmed).
func (s *Service) Resolvers() map[string]func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
	return map[string]func(ctx context.Context, sc db.Scope, id string) (any, bool, error){
		resumePrefix: func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
			first, err := s.load(ctx, sc, strings.TrimPrefix(id, resumePrefix))
			if err != nil {
				return nil, false, err
			}
			out := []*Object{}
			final := true
			err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
				rows, err := tx.Query(ctx, `SELECT `+transferCols+` FROM transfers WHERE payment_id = $1 AND tenant_id = $2 AND environment = $3
					AND created_at = $4 ORDER BY id`, first.PaymentID, sc.TenantID, sc.Environment, first.CreatedAt)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					t, err := scanTransfer(rows)
					if err != nil {
						return err
					}
					final = final && t.Status != StatusCreating
					out = append(out, t.render())
				}
				return rows.Err()
			})
			return httpx.ListEnvelope{Object: "list", Data: out}, final, err
		},
		ids.TransferRecipient: func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
			rc, err := s.loadRecipient(ctx, sc, id)
			if err != nil {
				return nil, false, err
			}
			return rc.Recipient, true, nil
		},
		ids.TransferReversal: func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
			rv, err := s.reversal(ctx, sc, id)
			if err != nil {
				return nil, false, err
			}
			return rv, rv.Status != StatusCreating, nil
		},
	}
}

// makeTransfers stores transfers of a payment as creating, after checking them against the payment (locked
// while they are counted) and its connection; within runs in the same transaction. The caller then asks the
// provider (send). Validation problems are API errors.
func (s *Service) makeTransfers(ctx context.Context, sc db.Scope, paymentID string, inputs []TransferInput, actor audit.Event,
	within func(ctx context.Context, tx db.Tx, rows []*transfer) error) ([]*transfer, *registry.Conn, paid, error) {
	in := CreateParams{Transfers: inputs}
	now := s.now()
	var rows []*transfer
	var conn *registry.Conn
	var pay paid
	err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		// The payment row stays locked until the transfers are stored: two requests cannot both count the
		// same captured money.
		err := tx.QueryRow(ctx, `SELECT p.status, p.amount_captured, p.amount_refunded, p.amount_refund_pending, p.currency,
			coalesce(a.connection_id,''), coalesce(a.provider_payment_id,''), coalesce(a.provider_reference,''), coalesce(a.provider_order_id,''),
			p.updated_at
			FROM payments p LEFT JOIN payment_attempts a ON a.id = p.current_attempt_id
			WHERE p.id = $1 AND p.tenant_id = $2 AND p.environment = $3 FOR UPDATE OF p`, paymentID, sc.TenantID, sc.Environment).
			Scan(&pay.status, &pay.captured, &pay.refunded, &pay.refundPending, &pay.currency, &pay.connectionID, &pay.providerPaymentID,
				&pay.pref, &pay.orderID, &pay.updatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.Missing("payment", paymentID)
		}
		if err != nil {
			return err
		}
		if pay.status != "succeeded" || pay.captured <= 0 {
			return apierr.Transition("only a captured payment can be transferred; this one is %s", pay.status)
		}
		if pay.refunded > 0 || pay.refundPending > 0 {
			return apierr.Transition("the payment has refunds: providers do not transfer a payment once a refund has started")
		}
		// A chargeback (open, lost or accepted) has taken the money back, for now or for good:
		// sending it on to recipients as well would pay it out twice. An early warning (an
		// inquiry, warning_*) takes no money.
		var disputed, lost bool
		if err := tx.QueryRow(ctx, `SELECT count(*) > 0, coalesce(bool_or(status IN ('lost','accepted')), false) FROM disputes
			WHERE payment_id=$1 AND tenant_id=$2 AND status IN `+DisputesWithMoney, paymentID, sc.TenantID).Scan(&disputed, &lost); err != nil {
			return err
		}
		if disputed {
			e := apierr.Transition("the payment is disputed: it can be transferred only once the dispute is won")
			if !lost {
				return e.Wrap(disputeOpen{})
			}
			return e
		}
		if conn, err = s.Registry.Get(ctx, sc, pay.connectionID); err != nil {
			if errors.Is(err, registry.ErrNotFound) {
				return apierr.Transition("the payment's connection is gone")
			}
			return err // a passing failure: a plan is tried again, not failed
		}
		_, caps, err := s.transferrer(ctx, conn)
		if err != nil {
			return apierr.Transition("the payment was captured at a connection whose provider does not make transfers")
		}
		if !slices.Contains(caps.Currencies, pay.currency) {
			return apierr.Transition("the connection makes transfers only in %s", strings.Join(caps.Currencies, ", "))
		}
		if caps.MaxPerRequest > 0 && len(in.Transfers) > caps.MaxPerRequest {
			return apierr.Invalid("transfers", "the connection takes at most %d transfers at once", caps.MaxPerRequest)
		}
		// The transfers of one request share their creation time, which keeps them apart from another
		// request's: resend asks an idempotent provider again with exactly the transfers of the first call
		// (Cashfree keys a split by that set). A request at the same instant takes the next microsecond; the
		// payment row is locked, so the requests of a payment come one after the other.
		var last *time.Time
		if err := tx.QueryRow(ctx, `SELECT max(created_at) FROM transfers WHERE payment_id = $1 AND tenant_id = $2 AND environment = $3`,
			paymentID, sc.TenantID, sc.Environment).Scan(&last); err != nil {
			return err
		}
		now = now.Truncate(time.Microsecond) // as stored
		if last != nil && !now.After(*last) {
			now = last.Add(time.Microsecond)
		}
		if until := pay.updatedAt.Add(caps.MinDelay); caps.MinDelay > 0 && now.Before(until) {
			e := apierr.Transition("the provider takes transfers of this payment from %s; try again then",
				until.UTC().Format(time.RFC3339))
			// Retry-After: nothing was done, so the Idempotency-Key is not kept for this answer and the
			// same request can be sent again then.
			e.RetryAfter = int((until.Sub(now) + time.Second - 1) / time.Second)
			return e.Wrap(tooEarly{until})
		}
		var want int64
		for i, t := range in.Transfers {
			if t.Amount > pay.captured-want { // more than was captured; also keeps the sum from overflowing
				return apierr.Invalid("transfers", "the transfers come to more than the captured %d", pay.captured)
			}
			want += t.Amount
			if t.OnHold && !caps.Hold {
				return apierr.Invalid(fmt.Sprintf("transfers[%d].on_hold", i), "the connection's provider does not hold transfers")
			}
			rc, err := scanRecipient(tx.QueryRow(ctx, `SELECT `+recipientCols+` FROM transfer_recipients WHERE id = $1 AND tenant_id = $2
				AND environment = $3`, t.RecipientID, sc.TenantID, sc.Environment))
			if errors.Is(err, db.ErrNotFound) {
				return apierr.Param("resource_missing", fmt.Sprintf("transfers[%d].recipient_id", i), "no such recipient: '%s'", t.RecipientID)
			}
			if err != nil {
				return err
			}
			if rc.Status != "active" {
				return apierr.Invalid(fmt.Sprintf("transfers[%d].recipient_id", i), "the recipient is disabled")
			}
			if rc.ConnectionID != conn.ID {
				return apierr.Invalid(fmt.Sprintf("transfers[%d].recipient_id", i), "the recipient belongs to another connection than the one that captured the payment")
			}
		}
		// A transfer PayMesh stopped waiting for (provider_unconfirmed) may still have been made, and
		// then comes back as made: its amount stays used.
		var used int64
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount - amount_reversed), 0) FROM transfers WHERE payment_id = $1 AND tenant_id = $2
			AND environment = $3 AND (status <> 'failed' OR failure_code = $4)`, paymentID, sc.TenantID, sc.Environment, codeUnconfirmed).Scan(&used); err != nil {
			return err
		}
		if used+want > pay.captured {
			return apierr.Invalid("transfers", "the transfers come to %d, but only %d of the captured %d is left to transfer", want,
				max(pay.captured-used, 0), pay.captured)
		}
		for _, t := range in.Transfers {
			meta := t.Metadata
			if meta == nil {
				meta = map[string]string{}
			}
			row, err := scanTransfer(tx.QueryRow(ctx, `INSERT INTO transfers (id, tenant_id, environment, payment_id, recipient_id, connection_id,
				amount, currency, on_hold, hold_until, description, metadata, create_tries, check_at, created_by, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,NULLIF($11,''),$12,1,$13,$14,$15) RETURNING `+transferCols,
				ids.New(ids.Transfer), sc.TenantID, sc.Environment, paymentID, t.RecipientID, conn.ID, t.Amount, pay.currency, t.OnHold,
				t.HoldUntil, t.Description, meta, now.Add(recoverAfter), actor.ActorID, now))
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
		ids := make([]string, len(rows))
		for i, t := range rows {
			ids[i] = t.ID
		}
		// A retry after a crash answers with the transfers of this request (ResumeCreate).
		if err := idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), resumePrefix+rows[0].ID); err != nil {
			return err
		}
		if within != nil {
			if err := within(ctx, tx, rows); err != nil {
				return err
			}
		}
		return writeAudit(ctx, tx, actor, "transfer.create", "payment", paymentID, map[string]any{"transfers": ids, "amount": want})
	})
	return rows, conn, pay, err
}
