package disputes

import (
	"context"
	"errors"
	"fmt"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// Register installs the dispute job handlers on a runner (worker process).
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobSync, 60*time.Second, func(ctx context.Context, j *jobs.Job) error {
		sc, id, err := disputeJob(j)
		if err != nil {
			return err
		}
		return s.Sync(ctx, sc, id)
	})
	r.Handle(JobReminder, 30*time.Second, func(ctx context.Context, j *jobs.Job) error {
		sc, ok := j.Scope()
		var p reminderPayload
		if !ok || j.Decode(&p) != nil || p.DisputeID == "" {
			return &jobs.Permanent{Err: fmt.Errorf("%s job: bad payload", j.Kind)}
		}
		return s.Remind(ctx, sc, p.DisputeID, p.Days, time.Unix(p.Due, 0))
	})
}

func disputeJob(j *jobs.Job) (db.Scope, string, error) {
	sc, ok := j.Scope()
	var p map[string]string
	if !ok || j.Decode(&p) != nil || p["dispute_id"] == "" {
		return sc, "", &jobs.Permanent{Err: fmt.Errorf("%s job: bad payload", j.Kind)}
	}
	return sc, p["dispute_id"], nil
}

// Sync refreshes an open dispute from the provider's dispute API and applies the answer. It
// returns *jobs.RetryAfter to run again after the sync interval while the dispute is open.
func (s *Service) Sync(ctx context.Context, sc db.Scope, id string) error {
	var d *Dispute
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		d, err = get(ctx, tx, sc, id, false)
		return err
	})
	if ae, ok := apierr.As(err); ok && ae.Code == "resource_missing" {
		return nil
	}
	if err != nil {
		return err
	}
	if sm.DisputeClosed(sdk.DisputeStatus(d.Status)) {
		return nil
	}
	conn, err := s.reg.Get(ctx, sc, d.ConnectionID)
	if errors.Is(err, registry.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if conn.Adapter == nil || !s.disputeAPI(ctx, conn) {
		return nil // nothing to poll; webhooks remain the source
	}
	dp, ok := conn.Adapter.Provider.(sdk.DisputeProvider)
	if !ok {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ref := s.ref(ctx, sc, d)
	start := time.Now()
	obs, err := dp.GetDispute(pctx, s.reg.SDKConn(conn), ref)
	registry.ObserveCall(conn.AdapterCode, "get_dispute", start, err)
	if err != nil {
		ae := sdk.AsAdapterError(err)
		switch ae.Class {
		case sdk.ErrNotFound, sdk.ErrUnsupported, sdk.ErrAuthentication, sdk.ErrBadRequest:
			// Not a transient problem: try again at the next daily refresh, not with backoff.
			s.log.Warn("dispute refresh failed", "dispute_id", id, "class", ae.Class.String())
			return &jobs.RetryAfter{After: s.sync, Reason: "provider: " + ae.Class.String()}
		}
		return fmt.Errorf("dispute %s refresh: %w", id, err)
	}
	if obs.ProviderDisputeID == "" {
		obs.ProviderDisputeID = d.ProviderDisputeID
	}
	if obs.Status != "" && !statuses[obs.Status] {
		return &jobs.Permanent{Err: fmt.Errorf("%w: unknown dispute status %q", ErrInvalidObservation, obs.Status)}
	}
	var cur *Dispute
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		cur, err = s.applyTx(ctx, tx, conn, obs)
		if err != nil || cur.Evidence == nil || cur.Evidence.SubmissionPending == nil {
			return err
		}
		// An uncertain evidence submission is settled by the provider's view: a dispute that
		// moved past the response stage took the evidence; one that still needs a response did
		// not, so a new submission is allowed.
		next := *cur
		ev := *cur.Evidence
		ev.SubmissionPending = nil
		next.Evidence = &ev
		if open(cur.Status) {
			next.EvidenceSubmittedAt = nil
			ev.SubmittedBy = ""
		}
		_, err = tx.Exec(ctx, `UPDATE disputes SET evidence=$2, evidence_submitted_at=$3 WHERE id=$1 AND tenant_id=$4 AND environment=$5`,
			id, mustJSON(&ev), next.EvidenceSubmittedAt, sc.TenantID, sc.Environment)
		*cur = next
		return err
	})
	if err != nil {
		return err
	}
	if sm.DisputeClosed(sdk.DisputeStatus(cur.Status)) {
		return nil
	}
	return &jobs.RetryAfter{After: s.sync, Reason: "next daily dispute refresh"}
}

// Remind emits dispute.evidence_due_soon for an open dispute still awaiting evidence whose
// deadline is the one the reminder was scheduled for.
func (s *Service) Remind(ctx context.Context, sc db.Scope, id string, days int, due time.Time) error {
	return s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		d, err := get(ctx, tx, sc, id, true)
		if ae, ok := apierr.As(err); ok && ae.Code == "resource_missing" {
			return nil
		}
		if err != nil {
			return err
		}
		if !open(d.Status) || d.EvidenceSubmittedAt != nil || d.EvidenceDueBy == nil || d.EvidenceDueBy.Unix() != due.Unix() ||
			!d.EvidenceDueBy.After(s.now()) {
			return nil
		}
		// The reminder gets its own sequence: bump the version so per-object ordering (07
		// §7.2.1) stays monotonic across reminder and lifecycle events.
		if err := tx.QueryRow(ctx, `UPDATE disputes SET version=version+1 WHERE id=$1 AND tenant_id=$2 AND environment=$3 RETURNING version, updated_at`,
			id, sc.TenantID, sc.Environment).
			Scan(&d.version, &d.UpdatedAt); err != nil {
			return err
		}
		d.UpdatedAt = stamp.At(d.UpdatedAt.UTC())
		_, err = outbox.Emit(ctx, tx, sc, outbox.Event{Type: EventEvidenceDueSoon, ObjectType: "dispute", ObjectID: id,
			Sequence: int64(d.version), Object: d.eventObject(), Extra: map[string]any{"days_remaining": days}})
		return err
	})
}
