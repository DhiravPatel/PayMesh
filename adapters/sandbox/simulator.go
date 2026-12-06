package sandbox

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// ErrNotFound is returned by the simulator for unknown objects.
var ErrNotFound = errors.New("sandbox object not found")

// ErrAction is returned for an action the object's state does not allow.
var ErrAction = errors.New("action not allowed in the object's state")

// SimObject is what the simulator pages show (no secrets, no personal data beyond the
// masked VPA).
type SimObject struct {
	ID           string          `json:"id"`
	Kind         string          `json:"kind"`
	TenantID     string          `json:"-"`
	Environment  string          `json:"-"`
	ConnectionID string          `json:"connection_id"`
	State        string          `json:"state"`
	Scenario     string          `json:"scenario"`
	Amount       int64           `json:"amount"`
	Currency     string          `json:"currency"`
	Method       string          `json:"method,omitempty"`
	Flow         string          `json:"flow,omitempty"`
	VPAMasked    string          `json:"vpa_masked,omitempty"`
	ThreeDS      bool            `json:"three_ds,omitempty"`
	CaptureBy    *time.Time      `json:"capture_before,omitempty"`
	NextAction   *sdk.NextAction `json:"next_action,omitempty"`
	ReturnURL    string          `json:"-"`
	Actions      []string        `json:"actions"`
	CreatedAt    time.Time       `json:"created_at"`
}

func actionsFor(o *object) []string {
	switch o.Kind {
	case "payment":
		switch sdk.AttemptState(o.State) {
		case sdk.AttemptRequiresAction, sdk.AttemptProcessing:
			return []string{"approve", "decline", "abandon"}
		case sdk.AttemptSucceeded:
			return []string{"dispute", "provider_refund"}
		}
	case "mandate":
		switch sdk.MandateState(o.State) {
		case sdk.MandateRequiresCustomerAction:
			return []string{"approve", "decline", "abandon"}
		case sdk.MandateActive:
			return []string{"pause", "revoke"}
		case sdk.MandatePaused:
			return []string{"resume", "revoke"}
		}
	}
	return []string{}
}

// SimObject returns a simulated object for the simulator pages (test environment only).
func (a *Adapter) SimObject(ctx context.Context, id string) (*SimObject, error) {
	var out *SimObject
	err := a.tx(ctx, "", "", func(tx pgx.Tx) error {
		o, err := scanObject(tx.QueryRow(ctx, `SELECT `+objCols+` FROM sandbox_objects WHERE id=$1`, id))
		if err != nil {
			return err
		}
		if o == nil || o.Environment != "test" || o.State == stateThrottled {
			return ErrNotFound
		}
		out = &SimObject{ID: o.ID, Kind: o.Kind, TenantID: o.TenantID, Environment: o.Environment, ConnectionID: o.ConnectionID,
			State: o.State, Scenario: o.Scenario, Amount: o.Amount, Currency: o.Currency, Method: o.Data.Method, Flow: o.Data.Flow,
			VPAMasked: o.Data.VPAMasked, ThreeDS: o.Data.ThreeDS, CaptureBy: o.Data.CaptureBefore, NextAction: o.Data.NextAction,
			ReturnURL: o.Data.ReturnURL, Actions: actionsFor(o), CreatedAt: o.CreatedAt}
		return nil
	})
	return out, err
}

// SimAct performs a customer or provider action from the simulator pages and returns where
// to send the browser next ("" to stay on the page).
//
//	payment requires_action|processing: approve, decline, abandon
//	payment succeeded: dispute (opens a chargeback), provider_refund (refund made at the provider)
//	mandate requires_customer_action: approve, decline, abandon; active/paused: pause, resume, revoke
func (a *Adapter) SimAct(ctx context.Context, id, action string) (string, error) {
	var redirect string
	var conn sdk.Connection
	var haveConn bool
	var tenant, env, connID string
	if err := a.tx(ctx, "", "", func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT tenant_id, environment, connection_id FROM sandbox_objects WHERE id=$1`, id).Scan(&tenant, &env, &connID)
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", err
	}
	if env != "test" {
		return "", ErrNotFound
	}
	if a.cfg.Conn != nil {
		if c, err := a.cfg.Conn(ctx, connID); err == nil {
			conn, haveConn = c, true
		}
	}
	prof := defaultProfile()
	if haveConn {
		prof = profileOf(conn)
	}
	err := a.tx(ctx, tenant, env, func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, tenant)
		if err != nil {
			return err
		}
		o, err := lockByID(ctx, tx, tenant, env, id)
		if err != nil {
			return err
		}
		if o == nil {
			return ErrNotFound
		}
		if err := a.resolve(ctx, tx, o, prof, now); err != nil {
			return err
		}
		allowed := false
		for _, x := range actionsFor(o) {
			if x == action {
				allowed = true
			}
		}
		if !allowed {
			return ErrAction
		}
		redirect = o.Data.ReturnURL
		changed := true
		switch o.Kind + ":" + action {
		case "payment:approve":
			o.ResolveAt, o.ResolveTo = nil, ""
			o.succeed(now)
			if err := a.duplicateCapture(ctx, tx, o, now); err != nil {
				return err
			}
		case "payment:decline":
			o.ResolveAt, o.ResolveTo = nil, ""
			code := declineCode(o.Data.Method, false)
			if o.Data.ThreeDS {
				code = sdk.FailAuthenticationFailed
			}
			o.fail(code)
		case "payment:abandon", "mandate:abandon":
			changed = false // the customer left; the provider reports nothing until expiry
		case "payment:dispute":
			return a.openDispute(ctx, tx, o, prof, now)
		case "payment:provider_refund":
			return a.providerRefund(ctx, tx, o, prof, now)
		case "mandate:approve":
			o.State, o.ResolveAt, o.ResolveTo, o.Data.NextAction = string(sdk.MandateActive), nil, "", nil
		case "mandate:decline":
			o.State, o.ResolveAt, o.ResolveTo, o.Data.NextAction = string(sdk.MandateFailed), nil, "", nil
			o.Data.FailureCode, o.Data.FailureMessage = string(sdk.FailUPICustomerDeclined), "The customer declined the mandate."
		case "mandate:pause":
			o.State = string(sdk.MandatePaused)
		case "mandate:resume":
			o.State = string(sdk.MandateActive)
		case "mandate:revoke":
			o.State = string(sdk.MandateRevoked)
		default:
			return ErrAction
		}
		if changed {
			if err := a.emit(ctx, tx, o, prof, now); err != nil {
				return err
			}
		}
		return updateObject(ctx, tx, o, now)
	})
	if err != nil {
		return "", err
	}
	// Deliver at once so the developer sees the effect without waiting for the next tick.
	if derr := a.deliverDue(ctx); derr != nil && haveConn {
		conn.Log().Warn("sandbox: webhook delivery failed", "error", derr)
	}
	return redirect, nil
}

func (a *Adapter) openDispute(ctx context.Context, tx pgx.Tx, pay *object, prof Profile, now time.Time) error {
	due := now.Add(7 * 24 * time.Hour)
	d := &object{ID: newID("sbx_dsp_"), TenantID: pay.TenantID, Environment: pay.Environment, ConnectionID: pay.ConnectionID,
		Kind: "dispute", Reference: newID("dsp_"), ParentID: pay.ID, Amount: pay.Data.Captured, Currency: pay.Currency,
		State: string(sdk.DisputeNeedsResponse), Scenario: "00", VisibleAt: now, CreatedAt: now, UpdatedAt: now}
	d.Data.Reason, d.Data.EvidenceDue = "fraudulent", &due
	if err := insertObject(ctx, tx, d); err != nil {
		return err
	}
	if err := a.emit(ctx, tx, d, prof, now); err != nil {
		return err
	}
	return updateObject(ctx, tx, d, now)
}

func (a *Adapter) providerRefund(ctx context.Context, tx pgx.Tx, pay *object, prof Profile, now time.Time) error {
	refunds, err := children(ctx, tx, pay, "refund")
	if err != nil {
		return err
	}
	left := pay.Data.Captured
	for _, r := range refunds {
		if r.State != string(sdk.RefundFailed) {
			left -= r.Amount
		}
	}
	if left <= 0 {
		return ErrAction
	}
	r := &object{ID: newID("sbx_rfd_"), TenantID: pay.TenantID, Environment: pay.Environment, ConnectionID: pay.ConnectionID,
		Kind: "refund", Reference: newID("auto_"), ParentID: pay.ID, Amount: left, Currency: pay.Currency,
		State: string(sdk.RefundProcessing), Scenario: "provider_auto", VisibleAt: now, CreatedAt: now, UpdatedAt: now}
	r.Data.Speed = "normal"
	r.schedule(now.Add(refundSettle), string(sdk.RefundSucceeded), "")
	if err := insertObject(ctx, tx, r); err != nil {
		return err
	}
	if err := a.emit(ctx, tx, r, prof, now); err != nil {
		return err
	}
	return updateObject(ctx, tx, r, now)
}

// Tick applies due scheduled transitions (on each tenant's sandbox clock) and delivers due
// simulated webhooks. The worker calls it every few seconds.
func (a *Adapter) Tick(ctx context.Context) error {
	type due struct{ id, tenant, env, conn string }
	var list []due
	err := a.tx(ctx, "", "", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT o.id, o.tenant_id, o.environment, o.connection_id FROM sandbox_objects o
			LEFT JOIN sandbox_clocks c ON c.tenant_id = o.tenant_id
			WHERE o.resolve_at IS NOT NULL AND o.resolve_at <= $1::timestamptz + make_interval(secs => coalesce(c.offset_seconds, 0))
			ORDER BY o.resolve_at LIMIT 500`, a.realNow())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d due
			if err := rows.Scan(&d.id, &d.tenant, &d.env, &d.conn); err != nil {
				return err
			}
			list = append(list, d)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	for _, d := range list {
		prof := defaultProfile()
		if a.cfg.Conn != nil {
			if c, err := a.cfg.Conn(ctx, d.conn); err == nil {
				prof = profileOf(c)
			}
		}
		err := a.tx(ctx, d.tenant, d.env, func(tx pgx.Tx) error {
			now, err := a.now(ctx, tx, d.tenant)
			if err != nil {
				return err
			}
			o, err := lockByID(ctx, tx, d.tenant, d.env, d.id)
			if err != nil || o == nil {
				return err
			}
			return a.resolve(ctx, tx, o, prof, now)
		})
		if err != nil {
			return err
		}
	}
	return a.deliverDue(ctx)
}
