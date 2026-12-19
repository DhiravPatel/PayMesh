package checkout

import (
	"context"
	"net/http"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
)

// requireAny authorises a merchant request holding any of the scopes. Checkout clients and
// publishable keys hold no scopes and are rejected.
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

// Scopes: the OpenAPI contract lists payments:write / payments:read for these routes;
// checkout:write (04 §4.1.2) is accepted as well for keys restricted to checkout.
func requireWrite(r *http.Request) error {
	return requireAny(r, auth.ScopePaymentsWrite, auth.ScopeCheckoutWrite)
}

// requireSplit: a split plan sends money on, so setting or ending one needs payments:write, which making
// transfers needs, whatever else the key may do.
func requireSplit(r *http.Request, given bool) error {
	if !given {
		return nil
	}
	return httpx.Require(r, auth.ScopePaymentsWrite)
}

func requireRead(r *http.Request) error {
	return requireAny(r, auth.ScopePaymentsRead, auth.ScopeCheckoutWrite)
}

func idParam(r *http.Request, name, prefix, object string) (string, error) {
	v := r.PathValue(name)
	if !ids.Valid(v, prefix) {
		return "", apierr.Missing(object, v)
	}
	return v, nil
}

func (s *Service) handleCreateSession(w http.ResponseWriter, r *http.Request) error {
	if err := requireWrite(r); err != nil {
		return err
	}
	var p CreateSessionParams
	if err := httpx.Decode(w, r, &p); err != nil {
		return err
	}
	if err := requireSplit(r, len(p.Transfers) > 0); err != nil {
		return err
	}
	o, err := s.CreateSession(r.Context(), httpx.Scope(r), p)
	if err != nil {
		return err
	}
	httpx.Created(w, o)
	return nil
}

func (s *Service) handleGetSession(w http.ResponseWriter, r *http.Request) error {
	if err := requireRead(r); err != nil {
		return err
	}
	id, err := idParam(r, "id", ids.CheckoutSession, "checkout_session")
	if err != nil {
		return err
	}
	o, err := s.GetSession(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

func (s *Service) handleExpireSession(w http.ResponseWriter, r *http.Request) error {
	if err := requireWrite(r); err != nil {
		return err
	}
	id, err := idParam(r, "id", ids.CheckoutSession, "checkout_session")
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	o, err := s.ExpireSession(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	s.audit(r, "checkout_session.expire", "checkout_session", id, nil)
	httpx.OK(w, o)
	return nil
}

// handlePaymentMethods is GET /v1/payment_methods?currency=&amount=&type=: the methods (and net
// banking banks with availability) the tenant can accept now, across eligible healthy
// connections (10 §10.4, §10.9). Secret/restricted keys need payments:read; publishable keys
// are accepted (browser method pickers).
func (s *Service) handlePaymentMethods(w http.ResponseWriter, r *http.Request) error {
	p := httpx.Principal(r)
	if p == nil {
		return apierr.New("authentication_required", "authentication required")
	}
	publishable := p.Kind == auth.KindAPIKey && p.KeyKind == "publishable"
	if !publishable {
		if err := requireRead(r); err != nil {
			return err
		}
	}
	sc := httpx.Scope(r)
	q := r.URL.Query()
	cur := strings.ToUpper(strings.TrimSpace(q.Get("currency")))
	if cur == "" {
		t, err := s.tenants.Get(r.Context(), sc.TenantID)
		if err != nil {
			return err
		}
		cur = t.DefaultCurrency
	}
	if !sdk.ValidCurrency(cur) {
		return apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
	}
	amount, err := httpx.Int64(r, "amount")
	if err != nil {
		return err
	}
	var amt int64
	if amount != nil {
		if *amount < 1 || sdk.ValidateAmount(*amount) != nil {
			return apierr.Param("amount_invalid", "amount", "amount must be a positive integer in minor units")
		}
		amt = *amount
	}
	typ := q.Get("type")
	if typ != "" && !sdk.MethodType(typ).Valid() {
		return apierr.Invalid("type", "unknown payment method type %q", typ)
	}
	methods, err := s.eligibleMethods(r.Context(), sc, eligQuery{Amount: amt, Currency: cur})
	if err != nil {
		return err
	}
	out := make([]EligibleMethod, 0, len(methods))
	for _, m := range methods {
		if typ == "" || m.Type == typ {
			out = append(out, m)
		}
	}
	httpx.List(w, out, false, "")
	return nil
}

// audit records a merchant action; failures are logged, never surfaced (the action committed).
func (s *Service) audit(r *http.Request, action, objType, objID string, details map[string]any) {
	p := httpx.Principal(r)
	if p == nil {
		return
	}
	ip := ""
	if a := httpx.ClientIP(r); a.IsValid() {
		ip = a.String()
	}
	sc := httpx.Scope(r)
	e := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(),
		Action: action, ObjectType: objType, ObjectID: objID, Details: details, IP: ip, RequestID: httpx.RequestID(r.Context())}
	ctx := context.WithoutCancel(r.Context())
	if err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := audit.Write(ctx, tx, e)
		return err
	}); err != nil {
		s.log.Error("audit write failed", "action", action, "object_id", objID, "error", err)
	}
}
