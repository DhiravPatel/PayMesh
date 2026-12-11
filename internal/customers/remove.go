package customers

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
)

// JobMethodRemove removes a detached saved method at its provider and then deletes the stored
// provider token. The payment engine handles it.
const JobMethodRemove = "payment_method.remove"

// RemovalJob is the payload of JobMethodRemove.
type RemovalJob struct {
	PaymentMethodID string `json:"payment_method_id"`
}

// queueRemoval queues JobMethodRemove. An erasure has its own unique key, because a removal that
// is running right now may have read the customer before it was erased.
func queueRemoval(ctx context.Context, tx db.Tx, sc db.Scope, id string, erase bool) error {
	key := JobMethodRemove + ":" + id
	if erase {
		key = JobMethodRemove + ":erase:" + id
	}
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobMethodRemove, TenantID: sc.TenantID, Environment: sc.Environment,
		Payload: RemovalJob{PaymentMethodID: id}, UniqueKey: key})
}

// detachAll detaches every saved method of an erased customer and queues the removal at the
// provider, also for methods detached earlier whose customer record is still there.
func (s *Store) detachAll(ctx context.Context, tx db.Tx, sc db.Scope, customerID string) error {
	active, err := tx.Query(ctx, `SELECT id FROM payment_method_tokens WHERE customer_id=$1 AND tenant_id=$2 AND environment=$3
		AND status='active' FOR UPDATE`, customerID, sc.TenantID, sc.Environment)
	if err != nil {
		return err
	}
	wasActive, err := pgx.CollectRows(active, pgx.RowTo[string])
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `UPDATE payment_method_tokens SET status='detached'
		WHERE customer_id=$1 AND tenant_id=$2 AND environment=$3
		AND (status='active' OR provider_token_enc IS NOT NULL OR provider_customer_id IS NOT NULL) RETURNING id`,
		customerID, sc.TenantID, sc.Environment)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := queueRemoval(ctx, tx, sc, id, true); err != nil {
			return err
		}
	}
	for _, id := range wasActive {
		if err := emitMethod(ctx, tx, sc, id, EvMethodDetached); err != nil {
			return err
		}
	}
	return nil
}

// ProviderCustomer returns the provider's customer record of an active saved method of the
// customer on a connection, or "". Only active methods count: after the merchant detached the
// last one, the next save starts a new record, which is the way out when the old one was
// deleted at the provider.
func (s *Store) ProviderCustomer(ctx context.Context, tx db.Tx, sc db.Scope, customerID, connectionID string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT provider_customer_id FROM payment_method_tokens
		WHERE tenant_id=$1 AND environment=$2 AND customer_id=$3 AND connection_id=$4 AND status='active' AND provider_customer_id IS NOT NULL
		ORDER BY created_at DESC, id DESC LIMIT 1`, sc.TenantID, sc.Environment, customerID, connectionID).Scan(&id)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return "", nil
	}
	return id, err
}

// Removal is a detached method that is still to be removed at the provider.
type Removal struct {
	ID                 string
	ConnectionID       string
	Token              string
	ProviderCustomerID string
	// EraseCustomer: the customer was erased, so the provider's customer record goes too.
	EraseCustomer bool
}

// PendingRemoval loads what JobMethodRemove has to do, or nil when nothing is left.
func (s *Store) PendingRemoval(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*Removal, error) {
	r := Removal{ID: id}
	var enc []byte
	err := tx.QueryRow(ctx, `SELECT t.connection_id, t.provider_token_enc, coalesce(t.provider_customer_id,''),
			t.customer_id IS NULL OR EXISTS (SELECT 1 FROM customers c WHERE c.id=t.customer_id AND c.tenant_id=$2 AND c.environment=$3 AND c.anonymised_at IS NOT NULL)
		FROM payment_method_tokens t WHERE t.id=$1 AND t.tenant_id=$2 AND t.environment=$3 AND t.status='detached'`,
		id, sc.TenantID, sc.Environment).Scan(&r.ConnectionID, &enc, &r.ProviderCustomerID, &r.EraseCustomer)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if enc == nil && (r.ProviderCustomerID == "" || !r.EraseCustomer) {
		return nil, nil
	}
	if enc != nil {
		pt, err := s.Vault.DecryptField(ctx, tx, sc, "payment_method_tokens", id, "provider_token_enc", enc)
		if err != nil {
			return nil, err
		}
		r.Token = string(pt)
	}
	return &r, nil
}

// FinishRemoval deletes the stored provider token, and the provider's customer id when the
// customer was erased. confirmed records that the provider removed the method.
func (s *Store) FinishRemoval(ctx context.Context, tx db.Tx, sc db.Scope, r *Removal, confirmed bool) error {
	_, err := tx.Exec(ctx, `UPDATE payment_method_tokens SET provider_token_enc=NULL,
			provider_customer_id = CASE WHEN $4 THEN NULL ELSE provider_customer_id END,
			provider_removed_at = CASE WHEN $5 THEN coalesce(provider_removed_at, now()) ELSE provider_removed_at END
		WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND status='detached'`, r.ID, sc.TenantID, sc.Environment, r.EraseCustomer, confirmed)
	return err
}
