package payments

import (
	"context"
	"errors"
	"fmt"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
)

// removeMethodTimeout bounds the provider call of removeMethod.
const removeMethodTimeout = 30 * time.Second

// checkSavable rejects setup_future_usage for methods no provider saves this way, instead of
// taking the payment and silently saving nothing.
func checkSavable(m *sdk.PaymentMethod) error {
	if m.Type != sdk.MethodCard {
		return apierr.Invalid("setup_future_usage", "only card payments can save the method; use a mandate for recurring %s payments", m.Type)
	}
	if m.Card != nil && m.Card.Token != "" {
		return apierr.Invalid("setup_future_usage", "the payment method is already saved")
	}
	return nil
}

// removeMethod removes a detached saved method at its provider and deletes the stored provider
// token. With last, a removal that still fails deletes the token anyway: the stored copy must
// not outlive an erasure because a provider account is closed.
func (e *Engine) removeMethod(ctx context.Context, s db.Scope, id string, last bool) error {
	var r *customers.Removal
	if err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		var err error
		r, err = e.Customers.PendingRemoval(ctx, tx, s, id)
		return err
	}); err != nil || r == nil {
		return err
	}
	confirmed, callErr := e.removeAtProvider(ctx, s, r)
	if callErr != nil && !last {
		return callErr
	}
	if err := e.DB.Tenant(ctx, s, func(tx db.Tx) error { return e.Customers.FinishRemoval(ctx, tx, s, r, confirmed) }); err != nil {
		return errors.Join(callErr, err)
	}
	if callErr != nil {
		return fmt.Errorf("saved method %s could not be removed at the provider; remove it in the provider's dashboard (its token is deleted here): %w", id, callErr)
	}
	return nil
}

// removeAtProvider reports whether the provider confirmed the removal. An adapter without
// MethodRemover has nothing to call.
func (e *Engine) removeAtProvider(ctx context.Context, s db.Scope, r *customers.Removal) (confirmed bool, err error) {
	conn, err := e.Registry.Get(ctx, s, r.ConnectionID)
	if err != nil {
		return false, fmt.Errorf("connection %s: %w", r.ConnectionID, err)
	}
	if conn.Adapter == nil {
		return false, fmt.Errorf("adapter %q is not available", conn.AdapterCode)
	}
	mr, ok := sdk.Optional[sdk.MethodRemover](conn.Adapter.Provider)
	if !ok {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, removeMethodTimeout)
	defer cancel()
	ctx, call := startAdapterCall(ctx, conn, "remove_method")
	err = mr.RemoveMethod(ctx, e.Registry.SDKConn(conn), sdk.SavedMethodRef{Token: r.Token, ProviderCustomerID: r.ProviderCustomerID,
		EraseCustomer: r.EraseCustomer})
	call.end(err)
	return err == nil, err
}
