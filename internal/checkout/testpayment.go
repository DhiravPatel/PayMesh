package checkout

import (
	"context"
	"errors"
	"net/http"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/registry"
)

// testPaymentRequest is POST /v1/admin/connections/{id}/test_payment.
type testPaymentRequest struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

// handleTestPayment opens a checkout session whose payment can only go through one connection,
// to prove that the connection works. In live mode it takes real money. A connection that is
// disabled_for_new_payments can be tested before customers use it.
func (s *Service) handleTestPayment(w http.ResponseWriter, r *http.Request) error {
	// It opens a checkout session customers could pay, through a connection routing may not
	// use yet: both permissions are needed, and in live a recent re-authentication too.
	if err := httpx.Require(r, auth.ScopeConnectionsWrite); err != nil {
		return err
	}
	if err := httpx.Require(r, auth.ScopeCheckoutWrite); err != nil {
		return err
	}
	if httpx.Scope(r).Environment == "live" {
		if err := httpx.RequireReauth(r, s.now()); err != nil {
			return err
		}
	}
	id, err := httpx.IDParam(r, "id", ids.Connection)
	if err != nil {
		return err
	}
	var req testPaymentRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	o, err := s.testSession(r.Context(), httpx.Scope(r), id, req)
	if err != nil {
		return err
	}
	p := httpx.Principal(r)
	ev := audit.Event{TenantID: p.TenantID, Environment: p.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(),
		Action: "connection.test_payment", ObjectType: "provider_connection", ObjectID: id, RequestID: httpx.RequestID(r.Context()),
		Details: map[string]any{"checkout_session_id": o.ID, "amount": o.Amount, "currency": o.Currency}}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		ev.IP = ip.String()
	}
	if err := s.db.Tenant(r.Context(), httpx.Scope(r), func(tx db.Tx) error {
		_, err := audit.Write(r.Context(), tx, ev)
		return err
	}); err != nil {
		return err
	}
	httpx.Created(w, o)
	return nil
}

func (s *Service) testSession(ctx context.Context, sc db.Scope, id string, req testPaymentRequest) (*SessionObject, error) {
	c, err := s.registry.Get(ctx, sc, id)
	if errors.Is(err, registry.ErrNotFound) {
		return nil, apierr.Missing("connection", id)
	}
	if err != nil {
		return nil, err
	}
	if c.Adapter == nil {
		return nil, apierr.New("connection_disabled", "the %s adapter is not available in this build", c.AdapterCode)
	}
	if c.Status == "disabled" {
		return nil, apierr.New("connection_disabled", "connection %s is disabled; enable it, or set it to disabled_for_new_payments to test it first", id)
	}
	p := CreateSessionParams{Amount: req.Amount, Currency: req.Currency, OrderID: "test-" + ids.Random(16), Description: "Test payment", connectionID: id}
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return nil, err
	}
	if err := validateSession(&p, sc.Environment, t.Settings.AllowedCurrencies); err != nil {
		return nil, err
	}
	methods, err := s.eligibleMethods(ctx, sc, eligQuery{Amount: p.Amount, Currency: p.Currency, ConnectionID: id})
	if err != nil {
		return nil, err
	}
	if len(methods) == 0 {
		return nil, apierr.New("routing_no_eligible_provider", "this connection cannot take %s %d now: check its methods, currencies, amount limits, maintenance, health and (live) allow_experimental", p.Currency, p.Amount)
	}
	return s.CreateSession(ctx, sc, p)
}
