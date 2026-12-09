package invoices

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/payments"
)

// Routes implements api.Module. Invoices belong to payments, so they use the payments scopes.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/payments/{id}/invoice", s.create)
	httpx.Route(m, "GET /v1/invoices", s.list)
	httpx.Route(m, "GET /v1/invoices/{id}", s.get)
	httpx.Route(m, "POST /v1/invoices/{id}/credit_notes", s.createCreditNote)
}

// Register adds the job that makes invoices and credit notes.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(payments.JobInvoice, time.Minute, func(ctx context.Context, j *jobs.Job) error {
		sc, ok := j.Scope()
		var p struct {
			PaymentID string `json:"payment_id"`
			RefundID  string `json:"refund_id"`
		}
		if err := j.Decode(&p); err != nil || !ok || p.PaymentID == "" {
			return &jobs.Permanent{Err: errors.New("invoice job without a payment")}
		}
		var err error
		if p.RefundID != "" {
			err = s.Credit(ctx, sc, p.PaymentID, p.RefundID)
		} else {
			_, err = s.Make(ctx, sc, p.PaymentID, nil, false, "system")
		}
		var ae *apierr.Error
		if errors.As(err, &ae) && ae.Status() < http.StatusInternalServerError {
			s.Log.Warn("no invoice made", "payment_id", p.PaymentID, "error", err)
			return nil // invoicing was switched off meanwhile, or the like
		}
		return err
	})
}

func allow(r *http.Request, scope string) error {
	if err := httpx.Require(r, scope); err != nil {
		return err
	}
	if p := httpx.Principal(r); p.Kind == auth.KindCheckout || p.KeyKind == "publishable" {
		return apierr.New("permission_denied", "this credential cannot access the merchant API")
	}
	return nil
}

// full: the buyer's details are shown, with expand[]=customer_pii and customers:read_pii, and the
// read is audited.
func full(r *http.Request) (bool, error) {
	if !httpx.Expand(r)["customer_pii"] {
		return false, nil
	}
	return true, httpx.Require(r, auth.ScopeCustomersPII)
}

func (s *Service) audit(ctx context.Context, r *http.Request, sc db.Scope, action, id string, details map[string]any) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		p := httpx.Principal(r)
		e := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(), Action: action,
			ObjectType: "invoice", ObjectID: id, Details: details, RequestID: httpx.RequestID(ctx)}
		if ip := httpx.ClientIP(r); ip.IsValid() {
			e.IP = ip.String()
		}
		_, err := audit.Write(ctx, tx, e)
		return err
	})
}

func (s *Service) respond(w http.ResponseWriter, r *http.Request, status int, i *Invoice) error {
	show, err := full(r)
	if err != nil {
		return err
	}
	if show {
		if err := s.audit(r.Context(), r, i.scope(), "invoice.buyer_read", i.ID, nil); err != nil {
			return err
		}
	}
	httpx.JSON(w, status, s.Render(i, show))
	return nil
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopePaymentsWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Payment)
	if err != nil {
		return err
	}
	var q Request
	if err := httpx.Decode(w, r, &q); err != nil {
		return err
	}
	if _, err := full(r); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	i, err := s.Make(ctx, sc, id, &q, true, httpx.Principal(r).ActorID())
	if err != nil {
		return err
	}
	if err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error { return idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), i.ID) }); err != nil {
		return err
	}
	return s.respond(w, r, http.StatusCreated, i)
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Invoice)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var i *Invoice
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		i, err = s.read(ctx, tx, sc, `i.id=$3`, id)
		return err
	})
	if isMissing(err) {
		return apierr.Missing("invoice", id)
	}
	if err != nil {
		return err
	}
	return s.respond(w, r, http.StatusOK, i)
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	show, err := full(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	gte, lt, err := httpx.TimeRange(r, "created")
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	where, args := `true`, []any{}
	add := func(cond string, v any) {
		args = append(args, v)
		where += fmt.Sprintf(" AND "+cond, len(args)+2)
	}
	for _, f := range []struct{ param, col, prefix string }{{"payment_id", "i.payment_id", ids.Payment}, {"customer_id", "i.customer_id", ids.Customer},
		{"invoice_id", "i.invoice_id", ids.Invoice}} {
		if v := q.Get(f.param); v != "" {
			if !ids.Valid(v, f.prefix) {
				return apierr.Invalid(f.param, "%s must be a %s id", f.param, f.prefix)
			}
			add(f.col+" = $%d", v)
		}
	}
	if v := q.Get("number"); v != "" {
		if len(v) > 30 {
			return apierr.Invalid("number", "unknown number")
		}
		add("i.number = $%d", strings.ToUpper(strings.TrimSpace(v)))
	}
	if v := q.Get("kind"); v != "" {
		if v != KindInvoice && v != KindCreditNote {
			return apierr.Invalid("kind", "kind must be invoice or credit_note")
		}
		add("i.kind = $%d", v)
	}
	if v := q.Get("status"); v != "" {
		if v != StatusDraft && v != StatusIssued {
			return apierr.Invalid("status", "status must be draft or issued")
		}
		add("i.status = $%d", v)
	}
	if gte != nil {
		add("i.created_at >= $%d", *gte)
	}
	if lt != nil {
		add("i.created_at <= $%d", *lt)
	}
	if pg.StartingAfter != "" {
		add("(i.created_at, i.id) < (SELECT created_at, id FROM invoices WHERE id = $%d)", pg.StartingAfter)
	}
	var out []*Invoice
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+cols+from+`WHERE i.tenant_id=$1 AND i.environment=$2 AND `+where+
			fmt.Sprintf(` ORDER BY i.created_at DESC, i.id DESC LIMIT %d`, pg.Limit+1), append([]any{sc.TenantID, sc.Environment}, args...)...)
		if err != nil {
			return err
		}
		var raw []*Invoice
		for rows.Next() {
			i, err := s.scan(ctx, tx, rows)
			if err != nil {
				rows.Close()
				return err
			}
			raw = append(raw, i)
		}
		rows.Close()
		out = raw
		return rows.Err()
	})
	if err != nil {
		return err
	}
	more := len(out) > pg.Limit
	if more {
		out = out[:pg.Limit]
	}
	list, next := make([]Object, 0, len(out)), ""
	for _, i := range out {
		list = append(list, s.Render(i, show))
		next = i.ID
	}
	if show && len(out) > 0 {
		if err := s.audit(ctx, r, sc, "invoice.buyer_read", "", map[string]any{"count": len(out)}); err != nil {
			return err
		}
	}
	httpx.List(w, list, more, next)
	return nil
}

func (s *Service) createCreditNote(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopePaymentsWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Invoice)
	if err != nil {
		return err
	}
	var q struct {
		Amount int64  `json:"amount"`
		Reason string `json:"reason"`
	}
	if err := httpx.Decode(w, r, &q); err != nil {
		return err
	}
	if _, err := full(r); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	cn, err := s.CreditNote(ctx, sc, id, q.Amount, q.Reason, httpx.Principal(r).ActorID())
	if err != nil {
		return err
	}
	if err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error { return idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), cn.ID) }); err != nil {
		return err
	}
	return s.respond(w, r, http.StatusCreated, cn)
}
