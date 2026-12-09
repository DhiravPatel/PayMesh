package disputes

import (
	"context"
	"errors"
	"fmt"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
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
	r.Handle(JobPoll, time.Minute, func(ctx context.Context, _ *jobs.Job) error { return s.Poll(ctx) })
	r.Every(jobs.Cron{Kind: JobPoll, Interval: pollEvery})
	r.Handle(JobList, 5*time.Minute, func(ctx context.Context, j *jobs.Job) error {
		sc, ok := j.Scope()
		var p map[string]string
		if !ok || j.Decode(&p) != nil || p["connection_id"] == "" {
			return &jobs.Permanent{Err: fmt.Errorf("%s job: bad payload", j.Kind)}
		}
		return s.List(ctx, sc, p["connection_id"])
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
	if s.statusByWebhook(ctx, conn) {
		return s.expireClaim(ctx, sc, id)
	}
	if conn.Adapter == nil || !s.disputeAPI(ctx, conn) {
		return nil // nothing to poll; webhooks remain the source
	}
	dp, ok := sdk.Optional[sdk.DisputeProvider](conn.Adapter.Provider)
	if !ok {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ref := s.ref(ctx, sc, d)
	start, asked := time.Now(), s.now()
	obs, err := dp.GetDispute(pctx, s.reg.SDKConn(conn), ref)
	registry.ObserveCall(conn.AdapterCode, "get_dispute", start, err)
	if err != nil {
		ae := sdk.AsAdapterError(err)
		switch ae.Class {
		case sdk.ErrNotFound, sdk.ErrUnsupported, sdk.ErrAuthentication, sdk.ErrBadRequest:
			// Not a transient problem: try again at the next daily refresh, not with backoff.
			s.log.Warn("dispute refresh failed", "dispute_id", id, "class", ae.Class.String())
			after := s.sync
			if d.idle() != nil {
				after = min(after, 10*time.Minute) // the merchant waits for this answer
			}
			return &jobs.RetryAfter{After: after, Reason: "provider: " + ae.Class.String()}
		}
		return fmt.Errorf("dispute %s refresh: %w", id, err)
	}
	obs.ObservedAt = asked // a change made since is newer than this answer
	if obs.ProviderDisputeID == "" {
		obs.ProviderDisputeID = d.ProviderDisputeID
	}
	if obs.Status != "" && !statuses[obs.Status] {
		return &jobs.Permanent{Err: fmt.Errorf("%w: unknown dispute status %q", ErrInvalidObservation, obs.Status)}
	}
	var cur *Dispute
	sending := false
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		cur, err = s.applyTx(ctx, tx, conn, obs)
		if err != nil || cur.idle() == nil {
			return err
		}
		if sending = cur.claimedAfter(asked.Add(-answerTimeout)); sending {
			return nil // the request may still be on its way
		}
		// The provider's view settles an unconfirmed answer: a dispute that still needs a response
		// did not take it, so a new one is allowed (update cleared the others).
		cur.unclaim()
		_, err = tx.Exec(ctx, `UPDATE disputes SET evidence=$2, evidence_submitted_at=$3 WHERE id=$1 AND tenant_id=$4 AND environment=$5`,
			id, mustJSON(cur.Evidence), cur.EvidenceSubmittedAt, sc.TenantID, sc.Environment)
		return err
	})
	if err != nil {
		return err
	}
	if sm.DisputeClosed(sdk.DisputeStatus(cur.Status)) {
		return nil
	}
	if sending {
		return &jobs.RetryAfter{After: 2 * time.Minute, Reason: "an answer is being sent"}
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

// Provider lists (contract 2.5): a dispute whose webhook never arrived, for example because the
// merchant did not subscribe to it, must not run into its deadline unseen.
const (
	pollEvery = 6 * time.Hour
	listDays  = 30
	listPages = 50
)

// Poll schedules a list job for every connection whose provider can list disputes (JobPoll).
func (s *Service) Poll(ctx context.Context) error {
	type target struct{ id, tenant, env string }
	var targets []target
	if err := s.db.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT c.id, c.tenant_id, c.environment FROM provider_connections c JOIN tenants t ON t.id = c.tenant_id
			WHERE t.status = 'active' AND (c.status <> 'disabled' OR c.disabled_at > now() - interval '180 days') ORDER BY c.id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t target
			if err := rows.Scan(&t.id, &t.tenant, &t.env); err != nil {
				return err
			}
			targets = append(targets, t)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	for _, t := range targets {
		sc := db.Scope{TenantID: t.tenant, Environment: t.env}
		conn, err := s.reg.Get(ctx, sc, t.id)
		if err != nil || s.lister(ctx, conn) == nil {
			continue
		}
		if err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
			return jobs.EnqueueIfAbsent(ctx, tx, jobs.Spec{Kind: JobList, TenantID: sc.TenantID, Environment: sc.Environment,
				Payload: map[string]string{"connection_id": t.id}, MaxAttempts: 3, UniqueKey: JobList + ":" + t.id})
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) lister(ctx context.Context, conn *registry.Conn) sdk.DisputeLister {
	if conn.Adapter == nil {
		return nil
	}
	l, ok := sdk.Optional[sdk.DisputeLister](conn.Adapter.Provider)
	if !ok {
		return nil
	}
	if caps, err := s.reg.Capabilities(ctx, conn); err != nil || caps.Disputes == nil || !caps.Disputes.List {
		return nil
	}
	return l
}

// List applies the provider's disputes of the last listDays days. Disputes of payments that
// PayMesh did not make are skipped.
func (s *Service) List(ctx context.Context, sc db.Scope, connID string) error {
	conn, err := s.reg.Get(ctx, sc, connID)
	if errors.Is(err, registry.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	l := s.lister(ctx, conn)
	if l == nil {
		return nil
	}
	q := sdk.DisputeQuery{From: s.now().AddDate(0, 0, -listDays)}
	for range listPages {
		start, asked := time.Now(), s.now()
		pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		page, err := l.ListDisputes(pctx, s.reg.SDKConn(conn), q)
		cancel()
		registry.ObserveCall(conn.AdapterCode, "list_disputes", start, err)
		if err != nil {
			ae := sdk.AsAdapterError(err)
			switch ae.Class {
			case sdk.ErrAuthentication, sdk.ErrUnsupported, sdk.ErrBadRequest, sdk.ErrNotFound:
				// A key without this permission, for example. The next poll tries again.
				s.log.Warn("disputes could not be listed", "connection_id", connID, "class", ae.Class.String())
				return nil
			}
			return fmt.Errorf("list disputes of %s: %w", connID, err)
		}
		for i := range page.Disputes {
			o := page.Disputes[i]
			o.ObservedAt = asked
			err := s.Apply(ctx, conn, sdk.Observation{Kind: sdk.ObsDispute, Dispute: &o})
			switch {
			case err == nil, errors.Is(err, ErrUnmatched):
			case errors.Is(err, ErrAmbiguous), errors.Is(err, ErrInvalidObservation):
				s.log.Warn("listed dispute skipped", "connection_id", connID, "provider_dispute_id", o.ProviderDisputeID, "error", err)
			default:
				return err
			}
		}
		if page.NextCursor == "" || page.NextCursor == q.Cursor {
			return nil
		}
		q.Cursor = page.NextCursor
	}
	s.log.Warn("too many disputes to list: the oldest were left out", "connection_id", connID)
	return nil
}

// expireClaim ends an unconfirmed answer at a provider that cannot be asked for a dispute's
// status, once answerRetry has passed: the merchant may then send it again, and the adapter
// recognises one that did arrive. Webhooks that moved the dispute on have cleared it already.
func (s *Service) expireClaim(ctx context.Context, sc db.Scope, id string) error {
	var wait time.Duration
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		d, err := get(ctx, tx, sc, id, true)
		if err != nil || d.Evidence == nil || d.idle() == nil {
			return err
		}
		since := s.now().Add(-answerRetry)
		if d.claimedAfter(since) {
			for _, p := range []*stamp.Time{d.Evidence.SubmissionPending, d.Evidence.AcceptPending} {
				if p != nil && p.After(since) {
					wait = max(wait, p.Sub(since))
				}
			}
			return nil
		}
		action := "dispute.evidence_unconfirmed"
		if d.Evidence.AcceptPending != nil {
			action = "dispute.accept_unconfirmed"
		}
		d.unclaim()
		if _, err := tx.Exec(ctx, `UPDATE disputes SET evidence=$2, evidence_submitted_at=$3 WHERE id=$1 AND tenant_id=$4 AND environment=$5`,
			id, mustJSON(d.Evidence), d.EvidenceSubmittedAt, sc.TenantID, sc.Environment); err != nil {
			return err
		}
		_, err = audit.Write(ctx, tx, audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: audit.ActorSystem,
			Action: action, ObjectType: "dispute", ObjectID: id})
		return err
	})
	if err != nil {
		if ae, ok := apierr.As(err); ok && ae.Code == "resource_missing" {
			return nil
		}
		return err
	}
	if wait > 0 {
		return &jobs.RetryAfter{After: wait + time.Second, Reason: "an unconfirmed answer may still arrive"}
	}
	return nil
}
