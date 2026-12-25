package payments

import (
	"context"
	"encoding/json"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
)

// The provider's approval page works for an hour to a day, the mandate's own page until approve_by.
// When a set-up ends without an approval, the mandate waits without a next action ("idle") and the
// customer can start a new set-up, under a new provider reference. There is never a second one that
// the customer can still reach: an idle mandate has no page at the provider, or nobody knows its
// address because the answer was lost.

const (
	defaultApproval = 7 * 24 * time.Hour
	// MaxApproval is the longest time a customer gets to approve a mandate.
	MaxApproval = 30 * 24 * time.Hour
	// maxSetups bounds the set-ups of one mandate: whoever has the link can start them.
	maxSetups = 20
	// setupBusy: a set-up request this young may still be answered.
	setupBusy = time.Minute
	// lostSetupChecks: after so many answers "not found" (about 4 minutes) a set-up request is lost.
	lostSetupChecks = 3
	// approvalGrace: how long after approve_by the provider is still asked about an open set-up.
	approvalGrace = 3 * 24 * time.Hour
	// revokeRetry: a revocation the provider accepted but did not carry out is sent again.
	revokeRetry = 48 * time.Hour
)

func (m *Mandate) final() bool {
	return m.Status == sdk.MandateRevoked || m.Status == sdk.MandateExpired || m.Status == sdk.MandateFailed
}

// waiting reports a mandate that is not approved yet.
func (m *Mandate) waiting() bool {
	return m.Status == sdk.MandateCreated || m.Status == sdk.MandateRequiresCustomerAction || m.Status == sdk.MandatePendingConfirmation
}

// idle reports a mandate that waits for the customer to start a new set-up.
func (m *Mandate) idle() bool {
	return m.Status == sdk.MandateRequiresCustomerAction && m.NextAction == nil && m.ApproveBy != nil && m.SetupPaymentID == ""
}

func (m *Mandate) renewable(now time.Time) bool {
	return m.idle() && now.Before(*m.ApproveBy) && m.RevokeRequestedAt == nil
}

// CanRenew reports whether the customer can start the approval again.
func (e *Engine) CanRenew(m *Mandate) bool { return m.renewable(e.now()) }

// waitAgain keeps a mandate open whose set-up ended without an approval.
func (e *Engine) waitAgain(ctx context.Context, tx db.Tx, m *Mandate, f *sdk.Failure) error {
	m.NextAction, m.ProviderMandateID, m.ProviderCustomerID = nil, "", ""
	m.FailureCode, m.FailureMessage = "", ""
	if f != nil {
		m.FailureCode, m.FailureMessage = string(f.Code), f.Message
	}
	scheduleMandateCheck(m, e.now(), true)
	return saveMandate(ctx, tx, m)
}

// endWaiting expires an idle mandate after approve_by.
func (e *Engine) endWaiting(ctx context.Context, s db.Scope, id string) error {
	return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		m, err := loadMandate(ctx, tx, s, id, true)
		if err != nil || !m.idle() {
			return err
		}
		busy, err := e.settingUp(ctx, tx, m)
		if err != nil {
			return err
		}
		if busy {
			t := e.now().Add(setupBusy)
			m.NextStatusCheckAt = &t
			return saveMandate(ctx, tx, m)
		}
		if m.renewable(e.now()) {
			scheduleMandateCheck(m, e.now(), true)
			return saveMandate(ctx, tx, m)
		}
		return e.applyMandate(ctx, tx, m, sdk.MandateObservation{State: sdk.MandateExpired, Source: sdk.SourceStatusInquiry})
	})
}

// withdraw ends the approval of a mandate. The customer may still have the provider's page open: if
// they approve there, the mandate is revoked at once.
func (e *Engine) withdraw(ctx context.Context, tx db.Tx, m *Mandate) error {
	if m.RevokeRequestedAt != nil {
		return nil
	}
	now := e.now()
	m.RevokeRequestedAt = &now
	busy, err := e.settingUp(ctx, tx, m)
	if err != nil {
		return err
	}
	if m.idle() && !busy {
		return e.applyMandate(ctx, tx, m, withdrawn())
	}
	return saveMandate(ctx, tx, m)
}

func withdrawn() sdk.MandateObservation {
	return sdk.MandateObservation{State: sdk.MandateFailed, Source: sdk.SourceManual, Failure: sdk.NewFailure(sdk.FailCancelled, "", "the approval was withdrawn")}
}

// settingUp reports a set-up request that may still be answered.
func (e *Engine) settingUp(ctx context.Context, tx db.Tx, m *Mandate) (bool, error) {
	op, err := latestOp(ctx, tx, m.Scope(), m.ID, opMandateCreate)
	return op != nil && (op.open() || op.Status == opPending) && e.now().Sub(op.CreatedAt) < setupBusy, err
}

// closeApproval takes the link back when approve_by has passed but the provider's page is still open.
// A late approval there is revoked.
func (e *Engine) closeApproval(ctx context.Context, tx db.Tx, m *Mandate) error {
	now := e.now()
	if m.idle() || m.ApproveBy == nil || now.Before(*m.ApproveBy) || m.RevokeRequestedAt != nil || m.SetupPaymentID != "" {
		return nil
	}
	m.RevokeRequestedAt = &now
	return saveMandate(ctx, tx, m)
}

// revokeAgain sends a revocation, unless one is under way or was accepted a short while ago. Revoking
// is idempotent at every provider.
func (e *Engine) revokeAgain(ctx context.Context, tx db.Tx, m *Mandate) error {
	prev, err := latestOp(ctx, tx, m.Scope(), m.ID, opMandateRevoke)
	if err != nil {
		return err
	}
	now := e.now()
	if prev != nil && (prev.Status == opPending || prev.Status == opSent ||
		prev.Status == opSucceeded && prev.CompletedAt != nil && now.Sub(*prev.CompletedAt) < revokeRetry) {
		return nil
	}
	op, err := e.revokeOp(ctx, tx, m)
	if err != nil {
		return err
	}
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobMandateSend, TenantID: m.TenantID, Environment: m.Environment,
		Payload: map[string]string{"operation_id": op.ID}, RunAt: now, UniqueKey: "mandate.send:" + op.ID})
}

// setupOp records a set-up request that is sent next.
func (e *Engine) setupOp(ctx context.Context, tx db.Tx, m *Mandate, caps sdk.Capabilities, payload []byte) (string, error) {
	s := m.Scope()
	op, err := insertOp(ctx, tx, s, opMandateCreate, m.ID, "", m.ConnectionID, caps.Idempotency.Mandate, caps.Idempotency.KeyMaxLen,
		requestHash(opMandateCreate, m.ID, m.MaxAmount, m.Currency, m.Frequency), nil)
	if err != nil {
		return "", err
	}
	enc, err := e.Vault.EncryptField(ctx, tx, s, "operations", op.ID, "payload_enc", payload)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `UPDATE operations SET payload_enc=$2 WHERE id=$1 AND tenant_id=$3`, op.ID, enc, op.TenantID)
	return op.ID, err
}

// RenewMandate starts a new set-up of an idle mandate at the customer's request. It does nothing
// when one is under way or the mandate does not wait any more; the page then shows its state.
func (e *Engine) RenewMandate(ctx context.Context, id string) error {
	s, err := e.MandateScope(ctx, id)
	if err != nil {
		return err
	}
	if err := e.tenantActive(ctx, s, false); err != nil {
		return err
	}
	opID := ""
	if err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		m, err := loadMandate(ctx, tx, s, id, true)
		if err != nil || !m.renewable(e.now()) {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM operations WHERE target_id=$1 AND kind=$2 AND tenant_id=$3`, m.ID, opMandateCreate, s.TenantID).Scan(&n); err != nil {
			return err
		}
		if n >= maxSetups {
			return apierr.Transition("mandate %s was started too often", m.ID)
		}
		cu, err := e.Customers.GetForShare(ctx, tx, s, m.CustomerID) // an erasure waits, then scrubs this set-up too
		if err != nil {
			return err
		}
		if cu.Anonymised {
			return apierr.Transition("the customer of mandate %s was deleted", m.ID)
		}
		var pl mandatePayload
		if prev, err := latestOp(ctx, tx, s, m.ID, opMandateCreate); err != nil {
			return err
		} else if prev != nil {
			if (prev.open() || prev.Status == opPending) && e.now().Sub(prev.CreatedAt) < setupBusy {
				return nil
			}
			if prev.PayloadEnc != nil {
				b, err := e.Vault.DecryptField(ctx, tx, s, "operations", prev.ID, "payload_enc", prev.PayloadEnc)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(b, &pl); err != nil {
					return err
				}
			}
		}
		conn, err := e.Registry.Get(ctx, s, m.ConnectionID)
		if err != nil {
			return err
		}
		if conn.Status != "active" || conn.Adapter == nil {
			return apierr.Transition("connection %s is not active", conn.ID)
		}
		caps, err := e.Registry.Capabilities(ctx, conn)
		if err != nil {
			return err
		}
		// A request that still waits to be sent again would set up the new reference, too.
		if _, err := tx.Exec(ctx, `UPDATE operations SET status='failed', last_error='replaced', completed_at=$4 WHERE target_id=$1 AND kind=$2 AND tenant_id=$3
			AND status='pending'`, m.ID, opMandateCreate, s.TenantID, e.now()); err != nil {
			return err
		}
		// A new reference: providers refuse one they know, and late answers about the old set-up
		// must not count for the new one.
		if _, err := tx.Exec(ctx, `UPDATE mandates SET provider_reference=$2, failure_code=NULL, failure_message=NULL WHERE id=$1 AND tenant_id=$3`,
			m.ID, ProviderReference(ids.New(ids.Mandate), caps.Payment), s.TenantID); err != nil {
			return err
		}
		b, _ := json.Marshal(pl)
		opID, err = e.setupOp(ctx, tx, m, caps, b)
		return err
	}); err != nil || opID == "" {
		return err
	}
	return e.sendMandateOp(ctx, s, opID)
}
