package api

import (
	"context"
	"net/http"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/payments"
)

func (s *Server) mandateRoutes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/mandates", s.createMandate)
	httpx.Route(m, "GET /v1/mandates", s.listMandates)
	httpx.Route(m, "GET /v1/mandates/{id}", s.getMandate)
	httpx.Route(m, "POST /v1/mandates/{id}/executions", s.executeMandate)
	httpx.Route(m, "POST /v1/mandates/{id}/pause", s.mandateAction("pause"))
	httpx.Route(m, "POST /v1/mandates/{id}/resume", s.mandateAction("resume"))
	httpx.Route(m, "POST /v1/mandates/{id}/revoke", s.mandateAction("revoke"))
}

type mandateRequest struct {
	CustomerID   string       `json:"customer_id"`
	Method       *methodInput `json:"method"`
	AmountRule   string       `json:"amount_rule"`
	MaxAmount    int64        `json:"max_amount"`
	Currency     string       `json:"currency"`
	Frequency    string       `json:"frequency"`
	StartAt      *time.Time   `json:"start_at"`
	EndAt        *time.Time   `json:"end_at"`
	FirstPayment *struct {
		Amount int64 `json:"amount"`
	} `json:"first_payment"`
	ReturnURL    string            `json:"return_url"`
	ApproveBy    *time.Time        `json:"approve_by"`
	ConnectionID string            `json:"connection_id"`
	Metadata     map[string]string `json:"metadata"`
}

func (s *Server) createMandate(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeMandatesWrite); err != nil {
		return err
	}
	if _, err := requireMerchant(r); err != nil {
		return err
	}
	var req mandateRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	m := req.Method.method()
	if m == nil {
		return apierr.Invalid("method", "method is required")
	}
	mp := payments.CreateMandateParams{CustomerID: req.CustomerID, ConnectionID: req.ConnectionID, Method: *m,
		AmountRule: req.AmountRule, MaxAmount: req.MaxAmount, Currency: req.Currency, Frequency: req.Frequency,
		StartAt: req.StartAt, EndAt: req.EndAt, ReturnURL: req.ReturnURL, ApproveBy: req.ApproveBy, Metadata: req.Metadata}
	if req.FirstPayment != nil {
		amt := req.FirstPayment.Amount
		mp.FirstPayment = &amt
	}
	o, err := s.cfg.Payments.CreateMandate(r.Context(), httpx.Scope(r), mp)
	if err != nil {
		return err
	}
	s.audit(r, "mandate.created", "mandate", o.ID, map[string]any{"customer_id": o.CustomerID, "max_amount": o.MaxAmount, "currency": o.Currency})
	httpx.Created(w, o)
	return nil
}

func (s *Server) getMandate(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeMandatesRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "mdt_")
	if err != nil {
		return err
	}
	o, err := s.cfg.Payments.GetMandate(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

func (s *Server) listMandates(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeMandatesRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	f := payments.MandateFilter{CustomerID: q.Get("customer_id"), Status: queryList(r, "status"), ConnectionID: q.Get("connection_id"),
		Limit: pg.Limit, StartingAfter: pg.StartingAfter, EndingBefore: q.Get("ending_before")}
	list, more, err := s.cfg.Payments.ListMandates(r.Context(), httpx.Scope(r), f)
	if err != nil {
		return err
	}
	if list == nil {
		list = []payments.MandateObject{}
	}
	next := ""
	if len(list) > 0 {
		next = list[len(list)-1].ID
	}
	httpx.List(w, list, more, next)
	return nil
}

type executionRequest struct {
	Amount      int64             `json:"amount"`
	DebitAt     *time.Time        `json:"debit_at"`
	OrderID     string            `json:"order_id"`
	Description string            `json:"description"`
	Metadata    map[string]string `json:"metadata"`
	// Transfers splits the debit once it is captured (a split plan).
	Transfers []payments.PlanItem `json:"transfers"`
}

func (s *Server) executeMandate(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeMandatesWrite); err != nil {
		return err
	}
	p, err := requireMerchant(r)
	if err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "mdt_")
	if err != nil {
		return err
	}
	var req executionRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if len(req.Transfers) > 0 { // sends money on, as POST /v1/payments/{id}/transfers does
		if err := httpx.Require(r, auth.ScopePaymentsWrite); err != nil {
			return err
		}
	}
	o, err := s.cfg.Payments.ExecuteMandate(r.Context(), httpx.Scope(r), id, payments.ExecuteParams{Amount: req.Amount,
		DebitAt: req.DebitAt, OrderID: req.OrderID, Description: req.Description, Metadata: req.Metadata,
		IdempotencyKey: IdempotencyKey(r.Context()), ActorID: p.ActorID(), TransferPlan: req.Transfers})
	if err != nil {
		return err
	}
	d := map[string]any{"payment_id": o.ID, "amount": o.Amount, "currency": o.Currency}
	if len(req.Transfers) > 0 {
		d["transfers"] = req.Transfers
	}
	s.audit(r, "mandate.debit_requested", "mandate", id, d)
	httpx.Created(w, o)
	return nil
}

func (s *Server) mandateAction(action string) httpx.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if err := httpx.Require(r, auth.ScopeMandatesWrite); err != nil {
			return err
		}
		if _, err := requireMerchant(r); err != nil {
			return err
		}
		id, err := httpx.IDParam(r, "id", "mdt_")
		if err != nil {
			return err
		}
		if err := httpx.Decode(w, r, &struct{}{}); err != nil {
			return err
		}
		var fn func(context.Context, db.Scope, string) (*payments.MandateObject, error)
		switch action {
		case "pause":
			fn = s.cfg.Payments.PauseMandate
		case "resume":
			fn = s.cfg.Payments.ResumeMandate
		default:
			fn = s.cfg.Payments.RevokeMandate
		}
		o, err := fn(r.Context(), httpx.Scope(r), id)
		if err != nil {
			return err
		}
		s.audit(r, "mandate."+action+"_requested", "mandate", id, map[string]any{"status": o.Status})
		httpx.OK(w, o)
		return nil
	}
}
