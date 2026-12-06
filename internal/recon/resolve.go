package recon

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
)

// ResolveParams is the manual resolution request (08 §8.10).
type ResolveParams struct {
	Resolution string `json:"resolution"`
	Note       string `json:"note"`
	// AttemptID is required with link_to_attempt.
	AttemptID string `json:"attempt_id,omitempty"`
}

// Actor identifies who resolves (audit).
type Actor struct {
	Type      string
	ID        string
	IP        string
	RequestID string
}

func validResolution(r string) bool {
	switch r {
	case ResolutionAcceptProvider, ResolutionAcceptPayMesh, ResolutionLinkToAttempt, ResolutionWriteOff, ResolutionIgnore:
		return true
	}
	return false
}

// Resolve closes an open item. When the resolution implies a state change (accept_provider on a
// status or refund mismatch, link_to_attempt), it submits an observation through the state
// machine with source = manual; it never edits payment records directly (TST-RCN-009). Every
// resolution is audited.
func (s *Service) Resolve(ctx context.Context, sc db.Scope, itemID string, p ResolveParams, actor Actor) (*Item, error) {
	p.Note = strings.TrimSpace(p.Note)
	switch {
	case !validResolution(p.Resolution):
		return nil, apierr.Invalid("resolution", "resolution must be one of accept_provider, accept_paymesh, link_to_attempt, write_off, ignore")
	case p.Note == "":
		return nil, apierr.Invalid("note", "a note is required")
	case utf8.RuneCountInString(p.Note) > 2000:
		return nil, apierr.Invalid("note", "note is limited to 2000 characters")
	case p.Resolution == ResolutionLinkToAttempt && p.AttemptID == "":
		return nil, apierr.Invalid("attempt_id", "attempt_id is required with link_to_attempt")
	case p.Resolution != ResolutionLinkToAttempt && p.AttemptID != "":
		return nil, apierr.Invalid("attempt_id", "attempt_id is only allowed with link_to_attempt")
	}
	it, err := s.GetItem(ctx, sc, itemID)
	if errors.Is(err, ErrNotFound) {
		return nil, apierr.Missing("reconciliation_item", itemID)
	}
	if err != nil {
		return nil, err
	}
	if it.Status != ItemOpen {
		return nil, apierr.Transition("the reconciliation item is already %s", it.Status)
	}
	run, err := s.GetRun(ctx, sc, it.RunID)
	if err != nil {
		return nil, err
	}
	conn, err := s.Registry.Get(ctx, sc, run.ConnectionID)
	if err != nil {
		return nil, err
	}
	var rec *Record
	if len(it.RecordIDs) > 0 {
		if rec, err = s.loadRecord(ctx, sc, it.RecordIDs[0]); err != nil {
			return nil, err
		}
	}
	var act *Action
	objType, objID := it.ObjectType, it.ObjectID
	switch p.Resolution {
	case ResolutionAcceptProvider:
		if act, err = s.providerAction(ctx, sc, it, rec); err != nil {
			return nil, err
		}
	case ResolutionLinkToAttempt:
		if rec == nil || rec.Kind != string(sdk.TxnPayment) {
			return nil, apierr.Invalid("resolution", "only items about a provider payment record can be linked to an attempt")
		}
		if it.ObjectType == "attempt" {
			return nil, apierr.Invalid("resolution", "the item is already linked to attempt %s", it.ObjectID)
		}
		if rec.State == "" {
			return nil, apierr.Invalid("resolution", "the provider record has no status to apply; resolve with accept_paymesh, write_off or ignore")
		}
		att, err := s.loadAttempt(ctx, sc, p.AttemptID)
		if err != nil {
			return nil, err
		}
		if att == nil || att.ConnectionID != run.ConnectionID {
			e := apierr.Missing("attempt", p.AttemptID)
			e.Param = "attempt_id"
			return nil, e
		}
		act = &Action{Kind: "payment", State: rec.State, Attempt: att, Record: rec}
		objType, objID = "attempt", att.ID
	}
	details := map[string]any{"resolution": p.Resolution, "note": p.Note, "run_id": it.RunID, "outcome": it.Outcome}
	if act != nil {
		if s.Observer == nil {
			return nil, apierr.New("capability_not_supported", "state changes from reconciliation are not available in this deployment")
		}
		if err := s.Observer.ApplyObservation(ctx, conn, observation(act, sdk.SourceManual, s.now())); err != nil {
			if ae, ok := apierr.As(err); ok {
				return nil, ae
			}
			return nil, apierr.Internal(err)
		}
		details["observation"] = map[string]any{"kind": act.Kind, "state": act.State, "source": string(sdk.SourceManual)}
		if act.Attempt != nil {
			details["attempt_id"] = act.Attempt.ID
		}
		if act.Refund != nil {
			details["refund_id"] = act.Refund.ID
		}
	}
	var out *Item
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		out, err = scanItem(tx.QueryRow(ctx, `UPDATE reconciliation_items SET status='resolved', resolution=$4, resolved_by=$5,
				resolved_at=now(), note=$6, paymesh_object_type=NULLIF($7,''), paymesh_object_id=NULLIF($8,'')
			WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND status='open' RETURNING `+itemCols,
			itemID, sc.TenantID, sc.Environment, p.Resolution, actor.ID, p.Note, objType, objID))
		if errors.Is(err, ErrNotFound) {
			return apierr.Transition("the reconciliation item was resolved concurrently")
		}
		if err != nil {
			return err
		}
		_, err = audit.Write(ctx, tx, audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: actor.Type,
			ActorID: actor.ID, Action: "reconciliation_item.resolved", ObjectType: "reconciliation_item", ObjectID: itemID,
			Details: details, IP: actor.IP, RequestID: actor.RequestID})
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// providerAction returns the state change implied by accepting the provider's view, or nil
// when accepting it changes no state (amounts are immutable; missing objects are not created).
func (s *Service) providerAction(ctx context.Context, sc db.Scope, it *Item, rec *Record) (*Action, error) {
	if rec == nil || rec.State == "" {
		return nil, nil
	}
	switch {
	case it.ObjectType == "attempt" && rec.Kind == string(sdk.TxnPayment):
		att, err := s.loadAttempt(ctx, sc, it.ObjectID)
		if err != nil || att == nil {
			return nil, err
		}
		if stateClass(att.Status) == stateClass(rec.State) {
			return nil, nil
		}
		return &Action{Kind: "payment", State: rec.State, Attempt: att, Record: rec}, nil
	case it.ObjectType == "refund" && rec.Kind == string(sdk.TxnRefund):
		var f Refund
		err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT id, payment_id, attempt_id, provider_reference, coalesce(provider_refund_id,''), status, amount, currency
				FROM refunds WHERE id=$1 AND tenant_id=$2 AND environment=$3`, it.ObjectID, sc.TenantID, sc.Environment).
				Scan(&f.ID, &f.PaymentID, &f.AttemptID, &f.ProviderReference, &f.ProviderRefundID, &f.Status, &f.Amount, &f.Currency)
		})
		if err != nil {
			return nil, db.NotFound(err)
		}
		if refundClass(f.Status) == refundClass(rec.State) {
			return nil, nil
		}
		return &Action{Kind: "refund", State: rec.State, Refund: &f, Record: rec}, nil
	}
	return nil, nil
}

func (s *Service) loadRecord(ctx context.Context, sc db.Scope, id int64) (*Record, error) {
	var r *Record
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		r, err = scanRecord(tx.QueryRow(ctx, `SELECT `+recordCols+` FROM recon_records WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
			id, sc.TenantID, sc.Environment))
		return err
	})
	if err != nil {
		return nil, db.NotFound(err)
	}
	return r, nil
}

// loadAttempt returns nil when the attempt does not exist in the scope.
func (s *Service) loadAttempt(ctx context.Context, sc db.Scope, id string) (*Attempt, error) {
	var out []*Attempt
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		out, err = queryAttempts(ctx, tx, `SELECT `+attemptCols+` FROM payment_attempts a WHERE a.id=$1 AND a.tenant_id=$2 AND a.environment=$3`,
			id, sc.TenantID, sc.Environment)
		return err
	})
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return out[0], nil
}
