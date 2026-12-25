package api

import (
	"context"
	"net/http"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/payments"
)

func (s *Server) refundRoutes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/refunds", s.createRefund)
	httpx.Route(m, "GET /v1/refunds", s.listRefunds)
	httpx.Route(m, "GET /v1/refunds/{id}", s.getRefund)
	httpx.Route(m, "POST /v1/refunds/{id}/sync", s.syncRefund)
	httpx.Route(m, "POST /v1/refunds/{id}/cancel", s.cancelRefund)
}

type refundRequest struct {
	PaymentID       string            `json:"payment_id"`
	ProviderPayment string            `json:"provider_payment_id"`
	Amount          *int64            `json:"amount"`
	Reason          string            `json:"reason"`
	Speed           string            `json:"speed"`
	RefundReference string            `json:"refund_reference"`
	Metadata        map[string]string `json:"metadata"`
	// ReverseTransfers takes the payment's transfers back in proportion once the refund succeeded.
	ReverseTransfers bool `json:"reverse_transfers"`
}

// paymentRefundRequest is the body of POST /v1/payments/{id}/refunds (payment in the path).
type paymentRefundRequest struct {
	ProviderPayment  string            `json:"provider_payment_id"`
	Amount           *int64            `json:"amount"`
	Reason           string            `json:"reason"`
	Speed            string            `json:"speed"`
	RefundReference  string            `json:"refund_reference"`
	Metadata         map[string]string `json:"metadata"`
	ReverseTransfers bool              `json:"reverse_transfers"`
}

func (s *Server) createRefund(w http.ResponseWriter, r *http.Request) error {
	// Authorize before validating, so a caller without refunds:write learns nothing from
	// validation errors (09 §9.4).
	if err := httpx.Require(r, auth.ScopeRefundsWrite); err != nil {
		return err
	}
	var req refundRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.PaymentID == "" {
		return apierr.Invalid("payment_id", "payment_id is required")
	}
	return s.refund(w, r, req)
}

func (s *Server) createPaymentRefund(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.IDParam(r, "id", "pay_")
	if err != nil {
		return err
	}
	var req paymentRefundRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	return s.refund(w, r, refundRequest{PaymentID: id, ProviderPayment: req.ProviderPayment, Amount: req.Amount, Reason: req.Reason, Speed: req.Speed,
		RefundReference: req.RefundReference, Metadata: req.Metadata, ReverseTransfers: req.ReverseTransfers})
}

func (s *Server) refund(w http.ResponseWriter, r *http.Request, req refundRequest) error {
	if err := httpx.Require(r, auth.ScopeRefundsWrite); err != nil {
		return err
	}
	if req.ReverseTransfers {
		// Taking money back from recipients is a transfer operation: it needs what reversing one needs.
		if err := httpx.Require(r, auth.ScopePaymentsWrite); err != nil {
			return err
		}
	}
	sc := httpx.Scope(r)
	rp := payments.RefundParams{PaymentID: req.PaymentID, ProviderPaymentID: req.ProviderPayment, Amount: req.Amount, Reason: req.Reason, Speed: req.Speed,
		RefundReference: req.RefundReference, Metadata: req.Metadata, IdempotencyKey: IdempotencyKey(r.Context()), ReverseTransfers: req.ReverseTransfers}
	if err := s.RefundControls(r, &rp); err != nil {
		return err
	}
	o, err := s.cfg.Payments.CreateRefund(r.Context(), sc, rp)
	if err != nil {
		return err
	}
	s.audit(r, "refund.created", "refund", o.ID, map[string]any{"payment_id": o.PaymentID, "amount": o.Amount,
		"currency": o.Currency, "reason": o.Reason, "status": o.Status, "reverse_transfers": req.ReverseTransfers})
	httpx.Created(w, o)
	return nil
}

// RefundControls sets who makes the refunds of request r and the limits they are held to; the engine
// enforces them over the actor's refunds of the last 24 hours. It refuses a caller who may not refund.
func (s *Server) RefundControls(r *http.Request, rp *payments.RefundParams) error {
	if err := httpx.Require(r, auth.ScopeRefundsWrite); err != nil {
		return err
	}
	p, err := requireMerchant(r)
	if err != nil {
		return err
	}
	// Support refunds "≤ limit" (09 §9.4): without a limit set on the membership, fail closed.
	if p.Role == auth.RoleSupport && p.RefundLimit == nil {
		return apierr.New("permission_denied", "the support role can refund only up to a limit set on your membership, and none is set; ask an owner or admin to set refund_limit")
	}
	rp.ActorID, rp.RefundLimit, rp.RefundBudgetActors, rp.RefundLimitHolder = p.ActorID(), p.RefundLimit, nil, ""
	if p.Kind == auth.KindAPIKey && s.cfg.Keys != nil {
		// 09 §9.3 "refund limits per day per key", shared with the keys it was rolled from.
		budget, err := s.cfg.Keys.RefundBudget(r.Context(), p.KeyID)
		if err != nil {
			return err
		}
		rp.RefundLimit, rp.RefundBudgetActors = budget.Limit, budget.Keys
		rp.RefundLimitHolder = "this API key's"
	}
	s.refundReauth(r, p, rp)
	return nil
}

// refundReauth sets the re-authentication threshold for dashboard refunds in live (09 §9.4
// "refunds above threshold"). The engine compares it with the user's refunds of the last 24
// hours plus this one, under the same lock as the refund limits, so splitting a large refund
// into small ones does not avoid re-authentication.
func (s *Server) refundReauth(r *http.Request, p *auth.Principal, rp *payments.RefundParams) {
	if p.Kind != auth.KindUser || p.Environment != "live" || s.cfg.Tenants == nil {
		return
	}
	t, err := s.cfg.Tenants.Get(r.Context(), p.TenantID)
	if err != nil || t.Settings.RefundApprovalThreshold <= 0 {
		return
	}
	rp.ReauthThreshold = t.Settings.RefundApprovalThreshold
	rp.Reauthenticated = p.RecentlyReauthenticated(s.cfg.Now())
}

func (s *Server) getRefund(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRefundsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "rfd_")
	if err != nil {
		return err
	}
	o, err := s.cfg.Payments.GetRefund(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

func (s *Server) listRefunds(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRefundsRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	f := payments.RefundFilter{PaymentID: r.URL.Query().Get("payment_id"), Status: queryList(r, "status"),
		Limit: pg.Limit, StartingAfter: pg.StartingAfter}
	if f.CreatedGTE, f.CreatedLT, err = createdRange(r); err != nil {
		return err
	}
	list, more, err := s.cfg.Payments.ListRefunds(r.Context(), httpx.Scope(r), f)
	if err != nil {
		return err
	}
	if list == nil {
		list = []payments.RefundObject{}
	}
	next := ""
	if len(list) > 0 {
		next = list[len(list)-1].ID
	}
	httpx.List(w, list, more, next)
	return nil
}

func (s *Server) syncRefund(w http.ResponseWriter, r *http.Request) error {
	if err := requireAny(r, auth.ScopeRefundsWrite, auth.ScopeRefundsRead); err != nil {
		return err
	}
	if _, err := requireMerchant(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "rfd_")
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	o, err := s.cfg.Payments.SyncRefund(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

// refundCanceller is implemented by engines that support cancelling a refund that was not
// dispatched yet. payments.Engine does not provide it today; the route answers with a state
// error until it does (see the package report).
type refundCanceller interface {
	CancelRefund(ctx context.Context, s db.Scope, id string) (*payments.RefundObject, error)
}

func (s *Server) cancelRefund(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRefundsWrite); err != nil {
		return err
	}
	if _, err := requireMerchant(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "rfd_")
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	sc := httpx.Scope(r)
	if c, ok := any(s.cfg.Payments).(refundCanceller); ok {
		o, err := c.CancelRefund(r.Context(), sc, id)
		if err != nil {
			return err
		}
		s.audit(r, "refund.cancelled", "refund", id, nil)
		httpx.OK(w, o)
		return nil
	}
	o, err := s.cfg.Payments.GetRefund(r.Context(), sc, id)
	if err != nil {
		return err
	}
	if o.Status != "pending" {
		return apierr.Transition("refund %s is %s; only pending refunds can be cancelled", id, o.Status)
	}
	return apierr.Transition("refund %s is already being dispatched to the provider and can no longer be cancelled", id)
}
