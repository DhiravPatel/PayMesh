package connections

import (
	"context"
	"errors"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Connection events (07 §7.2.4).
const (
	EventHealthChanged      = "connection.health_changed"
	EventCredentialsInvalid = "connection.credentials_invalid"
)

// recoverAfter is how long credentials stay marked invalid before a successful call clears the
// mark, so a provider that refuses some calls and accepts others does not cause an event each time.
const recoverAfter = 10 * time.Minute

// HealthChange is data.health of connection.health_changed.
type HealthChange struct {
	Method        sdk.MethodType `json:"method"`
	State         string         `json:"state"` // open | degraded | closed
	PreviousState string         `json:"previous_state"`
	Since         stamp.Time     `json:"since"`
}

// HealthChanged emits connection.health_changed (healthsync.Syncer.Changed).
func (s *Service) HealthChanged(ctx context.Context, tx db.Tx, sc db.Scope, id string, c HealthChange) error {
	return s.emit(ctx, tx, sc, id, outbox.Event{Type: EventHealthChanged, Extra: map[string]any{"health": c}})
}

// emit sends an event about connection id. The sequence is time-based: connection events have no
// per-object version column.
func (s *Service) emit(ctx context.Context, tx db.Tx, sc db.Scope, id string, e outbox.Event) error {
	c, err := s.loadTx(ctx, tx, sc, id)
	if err != nil {
		return err
	}
	if e.Object, err = s.object(ctx, tx, c); err != nil {
		return err
	}
	e.ObjectType, e.ObjectID, e.Sequence = "provider_connection", id, s.now().UnixMicro()
	_, err = outbox.Emit(ctx, tx, sc, e)
	return err
}

// CredentialsSeen records what a live call said about a connection's credentials
// (payments.Engine.Credentials): a refusal marks them invalid and emits
// connection.credentials_invalid once; a later success clears the mark.
func (s *Service) CredentialsSeen(ctx context.Context, sc db.Scope, id string, accepted bool) error {
	changed := false
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		changed = false
		now := s.now()
		if accepted {
			tag, err := tx.Exec(ctx, `UPDATE provider_connections SET credentials_status='valid', credentials_checked_at=$4
				WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND credentials_status='invalid'
				AND coalesce(credentials_checked_at, '-infinity') < $5`, id, sc.TenantID, sc.Environment, now, now.Add(-recoverAfter))
			changed = err == nil && tag.RowsAffected() > 0
			return err
		}
		var previous string
		err := tx.QueryRow(ctx, `SELECT credentials_status FROM provider_connections
			WHERE id=$1 AND tenant_id=$2 AND environment=$3 FOR UPDATE`, id, sc.TenantID, sc.Environment).Scan(&previous)
		if errors.Is(db.NotFound(err), db.ErrNotFound) || (err == nil && previous == "invalid") {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE provider_connections SET credentials_status='invalid', credentials_checked_at=$4
			WHERE id=$1 AND tenant_id=$2 AND environment=$3`, id, sc.TenantID, sc.Environment, now); err != nil {
			return err
		}
		changed = true
		return s.emit(ctx, tx, sc, id, outbox.Event{Type: EventCredentialsInvalid, Previous: map[string]any{"credentials_status": previous}})
	})
	if err == nil && changed {
		s.reg.Invalidate(ctx, id)
	}
	return err
}
