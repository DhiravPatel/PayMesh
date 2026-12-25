package subscriptions

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/payments"
)

// A subscription moves to another mandate when the customer changes bank account, card or UPI app,
// or the mandate is about to end. The new mandate is pending until the customer approves it; the
// subscription goes on debiting the old one meanwhile. Once the new one is active the
// subscription debits it from the next debit on, and an old mandate PayMesh created for the
// subscription is revoked (after the debits already sent on it have had time to finish).

// changeWindow is how long the customer has to approve the new mandate.
const changeWindow = 7 * day

// revokeGrace delays revoking the old mandate while a debit sent on it may still be taken (a UPI
// debit is taken a day after it is announced).
const revokeGrace = 3 * day

type mandateChangeRequest struct {
	// MandateID is an existing mandate of the customer; Method asks the customer for a new one.
	MandateID    string             `json:"mandate_id"`
	Method       *sdk.PaymentMethod `json:"method"`
	MaxAmount    *int64             `json:"max_amount"`
	ConnectionID string             `json:"connection_id"`
	ReturnURL    string             `json:"return_url"`
}

func (q *mandateChangeRequest) validate() error {
	switch {
	case (q.MandateID == "") == (q.Method == nil):
		return apierr.Invalid("method", "give either method, to ask the customer for a new mandate, or mandate_id")
	case q.MandateID != "" && !ids.Valid(q.MandateID, ids.Mandate):
		return apierr.Invalid("mandate_id", "mandate_id must be an mdt_ id")
	case q.MandateID != "" && (q.MaxAmount != nil || q.ConnectionID != "" || q.ReturnURL != ""):
		return apierr.Invalid("mandate_id", "max_amount, connection_id and return_url are only for a new mandate")
	case q.ConnectionID != "" && !ids.Valid(q.ConnectionID, ids.Connection):
		return apierr.Invalid("connection_id", "connection_id must be a conn_ id")
	}
	return nil
}

// changeable reports why x cannot move to another mandate now, or nil.
func changeable(x *sub) error {
	switch {
	case x.ended():
		return apierr.Transition("subscription %s is %s", x.ID, x.Status)
	case x.Status == StatusIncomplete:
		return apierr.Transition("subscription %s waits for the approval of its first mandate; cancel it and create a new one instead", x.ID)
	}
	return nil
}

// nextDebit is the most the next debit of x can be: its price and what a prorated change still owes.
func (x *sub) nextDebit() int64 {
	return max(x.Amount, x.Amount+x.PendingAmount)
}

// checkSwitch reports whether mandate m can replace the mandate of x.
func checkSwitch(x *sub, m *payments.Mandate, caps *sdk.MandateCaps) error {
	switch {
	case m.ID == x.MandateID:
		return apierr.Invalid("mandate_id", "mandate %s is the subscription's mandate already", m.ID)
	case m.ID == x.PendingMandateID:
		return apierr.Invalid("mandate_id", "the subscription is moving to mandate %s already", m.ID)
	case m.CustomerID != x.CustomerID:
		return apierr.Invalid("mandate_id", "mandate %s belongs to another customer", m.ID)
	case m.RevokeRequestedAt != nil || !slices.Contains([]sdk.MandateState{sdk.MandateCreated, sdk.MandateRequiresCustomerAction,
		sdk.MandatePendingConfirmation, sdk.MandateActive}, m.Status):
		return apierr.New("mandate_not_active", "mandate %s is %s", m.ID, m.Status)
	case cycleRule(m.MethodType, m.Frequency) && !x.BankCycles:
		// The schedule of x is not kept in the bank's cycles; a cycled UPI mandate would need it.
		return apierr.Invalid("mandate_id", "a %s UPI mandate allows one debit per bank cycle, which this subscription's schedule does not follow; "+
			"use an as_presented UPI mandate", m.Frequency)
	}
	if err := checkMandate(m, caps, x.nextDebit(), x.Currency, x.Frequency); err != nil {
		if ae, ok := apierr.As(err); ok && ae.Param == "plan_id" {
			ae.Param = "mandate_id"
		}
		return err
	}
	return nil
}

func (s *Service) changeMandate(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Subscription)
	if err != nil {
		return err
	}
	var req mandateChangeRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if err := req.validate(); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var x *sub
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		x, err = readSub(ctx, tx, sc, id)
		return err
	}); err != nil {
		return missing(err, "subscription", id)
	}
	if err := changeable(x); err != nil {
		return err
	}
	// start records the new mandate on the locked subscription, in the transaction that locks
	// (or creates) the mandate.
	start := func(ctx context.Context, tx db.Tx, m *payments.Mandate, caps *sdk.MandateCaps, owns bool) error {
		x, err := lockSub(ctx, tx, sc, id)
		if err != nil {
			return missing(err, "subscription", id)
		}
		if err := changeable(x); err != nil {
			return err
		}
		if err := checkSwitch(x, m, caps); err != nil {
			return err
		}
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM subscriptions WHERE tenant_id=$1 AND environment=$2 AND id<>$3
			AND status NOT IN ('cancelled','completed') AND (mandate_id=$4 OR pending_mandate_id=$4))`, sc.TenantID, sc.Environment, id, m.ID).Scan(&used); err != nil {
			return err
		}
		if used {
			return apierr.Invalid("mandate_id", "mandate %s belongs to another subscription; every subscription needs its own mandate", m.ID)
		}
		replaced := x.PendingMandateID
		if replaced != "" && x.PendingOwns {
			if err := s.revokeLater(ctx, tx, x, replaced, time.Time{}); err != nil {
				return err
			}
		}
		until := s.now().Add(changeWindow)
		x.PendingMandateID, x.PendingOwns, x.PendingUntil = m.ID, owns, &until
		if err := writeAudit(ctx, tx, r, "subscription.mandate_change", "subscription", id,
			map[string]any{"mandate_id": x.MandateID, "new_mandate_id": m.ID, "replaced_mandate_id": replaced}); err != nil {
			return err
		}
		if m.Status == sdk.MandateActive {
			return s.switchMandate(ctx, tx, x, m)
		}
		if err := s.emit(ctx, tx, x, "subscription.updated"); err != nil {
			return err
		}
		if !owns && m.Status == sdk.MandateRequiresCustomerAction { // a new mandate is mailed about when it reaches that status
			return s.mailApproval(ctx, tx, x, m)
		}
		return nil
	}
	if req.MandateID != "" {
		err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
			m, caps, err := s.Engine.LockMandate(ctx, tx, sc, req.MandateID)
			if err != nil {
				return err
			}
			// A mandate PayMesh made for this subscription before (it moves back to it) is still its own to revoke.
			return start(ctx, tx, m, caps, m.Metadata["subscription_id"] == id)
		})
	} else {
		limit := x.nextDebit()
		if req.MaxAmount != nil {
			if *req.MaxAmount < limit {
				return apierr.Invalid("max_amount", "max_amount must be at least the subscription's next payment of %d", limit)
			}
			limit = *req.MaxAmount
		}
		freq := dailyMandate(x.Frequency, req.Method.Type)
		if req.Method.Type == sdk.MethodUPI && !x.BankCycles {
			freq = "as_presented" // the schedule of x does not follow the bank's cycles
		}
		approveBy := s.now().Add(changeWindow)
		_, err = s.Engine.CreateMandate(ctx, sc, payments.CreateMandateParams{CustomerID: x.CustomerID, ConnectionID: req.ConnectionID, Method: *req.Method,
			AmountRule: "max", MaxAmount: limit, Currency: x.Currency, Frequency: freq, ReturnURL: req.ReturnURL, ApproveBy: &approveBy,
			Metadata: map[string]string{"subscription_id": id},
			OnCreate: func(ctx context.Context, tx db.Tx, m *payments.Mandate, caps *sdk.MandateCaps) error {
				return start(ctx, tx, m, caps, true)
			}})
	}
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && (pe.ConstraintName == "subscriptions_one_per_mandate" || pe.ConstraintName == "subscriptions_one_per_pending_mandate") {
			return apierr.Invalid("mandate_id", "the mandate belongs to another subscription; every subscription needs its own mandate")
		}
		return missing(err, "subscription", id)
	}
	return s.respond(w, r, http.StatusOK, id)
}

func (s *Service) cancelMandateChange(w http.ResponseWriter, r *http.Request) error {
	var body struct{}
	return s.changeChecked(w, r, &body, "mandate_change_cancel", nil, nil, func(ctx context.Context, tx db.Tx, x *sub, _ *payments.Mandate) error {
		if x.PendingMandateID == "" {
			return apierr.Transition("subscription %s is not moving to another mandate", x.ID)
		}
		return s.dropPending(ctx, tx, x)
	})
}

// dropPending ends the move of x to its pending mandate: a mandate PayMesh created for it is
// withdrawn (or revoked, should the customer have approved it meanwhile).
func (s *Service) dropPending(ctx context.Context, tx db.Tx, x *sub) error {
	if x.PendingOwns {
		if err := s.revokeLater(ctx, tx, x, x.PendingMandateID, time.Time{}); err != nil {
			return err
		}
	}
	x.PendingMandateID, x.PendingOwns, x.PendingUntil = "", false, nil
	if x.Status == StatusPaused && x.PauseReason == "mandate" && !x.ended() {
		// Paused because its mandate ended while the move waited: with the move gone nothing is left to debit.
		var status sdk.MandateState
		if err := tx.QueryRow(ctx, `SELECT status FROM mandates WHERE id=$1 AND tenant_id=$2`, x.MandateID, x.TenantID).Scan(&status); err != nil {
			return err
		}
		if status == sdk.MandateRevoked || status == sdk.MandateExpired || status == sdk.MandateFailed {
			return s.end(ctx, tx, x, StatusCancelled, "mandate_"+string(status))
		}
	}
	return s.emit(ctx, tx, x, "subscription.updated")
}

// revokeLater queues the revocation of a mandate PayMesh created for x, at runAt (zero: now).
func (s *Service) revokeLater(ctx context.Context, tx db.Tx, x *sub, mandateID string, runAt time.Time) error {
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobRevoke, TenantID: x.TenantID, Environment: x.Environment, RunAt: runAt,
		Payload: map[string]string{"mandate_id": mandateID}, UniqueKey: JobRevoke + ":" + mandateID})
}

// switchMandate makes the active pending mandate m the subscription's mandate.
func (s *Service) switchMandate(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate) error {
	var other bool // made another subscription's mandate meanwhile (by a version without the check)
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM subscriptions WHERE tenant_id=$1 AND environment=$2 AND id<>$3 AND mandate_id=$4
		AND status NOT IN ('cancelled','completed'))`, x.TenantID, x.Environment, x.ID, m.ID).Scan(&other); err != nil {
		return err
	}
	if other {
		s.Log.Warn("the subscription's new mandate belongs to another subscription; the move is given up", "subscription_id", x.ID, "mandate_id", m.ID)
		return s.dropPending(ctx, tx, x)
	}
	if err := checkMandate(m, nil, x.nextDebit(), x.Currency, x.Frequency); err != nil {
		// The plan changed since the move began and the new mandate no longer covers it.
		s.Log.Warn("the subscription's new mandate does not allow its debits any more; the move is given up",
			"subscription_id", x.ID, "mandate_id", m.ID, "error", err)
		return s.dropPending(ctx, tx, x)
	}
	old, ownedOld := x.MandateID, x.OwnsMandate
	x.MandateID, x.OwnsMandate, x.BankCycles = m.ID, x.PendingOwns, cycleRule(m.MethodType, m.Frequency)
	x.PendingMandateID, x.PendingOwns, x.PendingUntil = "", false, nil
	if ownedOld {
		// A debit already sent on the old mandate keeps its order id, so it is never sent again on
		// the new one; it is only given time to be taken before the old mandate goes.
		var sending bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM subscription_charges WHERE subscription_id=$1 AND tenant_id=$2 AND status='processing')`,
			x.ID, x.TenantID).Scan(&sending); err != nil {
			return err
		}
		var at time.Time
		if sending {
			at = s.now().Add(revokeGrace)
		}
		if err := s.revokeLater(ctx, tx, x, old, at); err != nil {
			return err
		}
	}
	// Charges that waited for a usable mandate are tried again at once.
	if _, err := tx.Exec(ctx, `UPDATE subscription_charges SET next_attempt_at = $3 WHERE subscription_id=$1 AND tenant_id=$2
		AND status = 'retrying' AND next_attempt_at > $3`, x.ID, x.TenantID, s.now()); err != nil {
		return err
	}
	if err := s.emit(ctx, tx, x, "subscription.updated"); err != nil {
		return err
	}
	if x.Status == StatusPaused && x.PauseReason == "mandate" && debitable(m, s.now()) {
		return s.resume(ctx, tx, x)
	}
	return nil
}

// onPendingMandate is onMandate for the pending mandate of x.
func (s *Service) onPendingMandate(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate) error {
	switch m.Status {
	case sdk.MandateRequiresCustomerAction:
		return s.mailApproval(ctx, tx, x, m)
	case sdk.MandateActive:
		if m.RevokeRequestedAt != nil {
			return nil // withdrawn: the engine revokes it
		}
		if x.ended() {
			return s.dropPending(ctx, tx, x)
		}
		return s.switchMandate(ctx, tx, x, m)
	case sdk.MandateRevoked, sdk.MandateExpired, sdk.MandateFailed:
		x.PendingMandateID, x.PendingOwns, x.PendingUntil = "", false, nil
		if x.Status == StatusPaused && x.PauseReason == "mandate" {
			// The old mandate is gone too (see onMandate): nothing is left to debit.
			var status sdk.MandateState
			if err := tx.QueryRow(ctx, `SELECT status FROM mandates WHERE id=$1 AND tenant_id=$2`, x.MandateID, x.TenantID).Scan(&status); err != nil {
				return err
			}
			if status == sdk.MandateRevoked || status == sdk.MandateExpired || status == sdk.MandateFailed {
				return s.end(ctx, tx, x, StatusCancelled, "mandate_"+string(status))
			}
		}
		return s.emit(ctx, tx, x, "subscription.updated")
	}
	return nil
}
