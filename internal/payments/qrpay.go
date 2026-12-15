package payments

import (
	"context"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/failover"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// QRPaymentParams describes a payment a customer made with a UPI QR code. The customer started it at
// the provider, so PayMesh never sent it: it is recorded from what the provider reports.
type QRPaymentParams struct {
	QRCodeID    string
	Reference   string // the code's reference, if any: the start of the payment's order_id
	CustomerID  string
	Description string
	Payment     sdk.QRPayment
	Source      sdk.ObservationSource
	// Within runs in the transaction that records a new payment (not for one recorded before): the
	// code counts it there.
	Within func(ctx context.Context, tx db.Tx, p *Object) error
}

// ErrQRPaymentState: only payments that took the money (succeeded or authorized) are recorded.
var ErrQRPaymentState = errors.New("payments: a QR code payment is recorded once it succeeded or is authorized")

// RecordQRPayment records a payment made with a UPI QR code on connection conn, once per provider
// payment (qr_code_payments), and returns it with created true for a new one. A payment recorded
// before gets the observation through the usual path, so a later change (a capture, a refund made at
// the provider) still applies.
func (e *Engine) RecordQRPayment(ctx context.Context, conn *registry.Conn, p QRPaymentParams) (*Object, bool, error) {
	obs := p.Payment.Payment
	if obs.ProviderPaymentID == "" {
		return nil, false, fmt.Errorf("payments: QR code payment without the provider's payment id")
	}
	if obs.State != sdk.AttemptSucceeded && obs.State != sdk.AttemptAuthorized {
		return nil, false, ErrQRPaymentState
	}
	amount, currency := p.Payment.Amount.Amount, strings.ToUpper(p.Payment.Amount.Currency)
	if amount <= 0 || len(currency) != 3 {
		return nil, false, fmt.Errorf("payments: QR code payment %s without an amount", obs.ProviderPaymentID)
	}
	if p.Source == "" {
		p.Source = sdk.SourceWebhook
	}
	obs.Source = p.Source
	if obs.ObservedAt.IsZero() {
		obs.ObservedAt = e.now()
	}
	s := conn.Scope()
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		return nil, false, err
	}
	var id string
	created := false
	err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		now := e.now()
		id = ids.Payment + ids.ULIDAt(now)
		tag, err := tx.Exec(ctx, `INSERT INTO qr_code_payments (connection_id, provider_payment_id, tenant_id, environment, qr_code_id, payment_id)
			VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, conn.ID, obs.ProviderPaymentID, s.TenantID, s.Environment, p.QRCodeID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return tx.QueryRow(ctx, `SELECT payment_id FROM qr_code_payments WHERE connection_id = $1 AND provider_payment_id = $2`,
				conn.ID, obs.ProviderPaymentID).Scan(&id)
		}
		created = true
		pay := &Payment{ID: id, TenantID: s.TenantID, Environment: s.Environment, OrderID: qrOrderID(p, obs.ProviderPaymentID),
			Amount: amount, Currency: currency, Status: sm.PaymentProcessing, CaptureMethod: sdk.CaptureAutomatic,
			Method: &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "qr"}}, Description: p.Description, CustomerID: p.CustomerID,
			QRCodeID: p.QRCodeID, Metadata: map[string]string{}, ExpiresAt: now, CreatedAt: now}
		if err := insertPayment(ctx, tx, pay); err != nil {
			return err
		}
		rec := DecisionRecord{ID: ids.New(ids.RoutingDecision), Object: "routing_decision", PaymentID: id,
			Decision: routing.Decision{Strategy: "qr_code", Candidates: []routing.CandidateOut{}, Excluded: []routing.Exclusion{},
				ForcedByRequest: true, MaxAttempts: 1, Notes: []string{"the customer paid with UPI QR code " + p.QRCodeID}},
			Selected: conn.ID, EvaluatedAt: stamp.At(now), Livemode: s.Environment == "live"}
		if err := storeDecision(ctx, tx, pay, rec, DecisionInputs{}); err != nil {
			return err
		}
		a := &Attempt{ID: ids.New(ids.Attempt), PaymentID: id, TenantID: s.TenantID, Environment: s.Environment, Sequence: 1,
			ConnectionID: conn.ID, AdapterCode: conn.AdapterCode, RoutingDecisionID: rec.ID, Amount: amount, Currency: currency,
			MethodType: sdk.MethodUPI, Flow: "qr", CreatedAt: now}
		if conn.Adapter != nil {
			a.AdapterVersion = conn.Adapter.Info.Version
		}
		// The provider's payment id: payments of one code must not share a reference (matchAttempts).
		a.ProviderReference = obs.ProviderPaymentID
		// Sent, as far as the state machine knows: the customer's app sent it.
		if err := db.Later(ctx, tx, `INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code,
			adapter_version, routing_decision_id, provider_reference, provider_payment_id, amount, currency, method_type, flow, status,
			reached_provider, created_at)
			VALUES ($1,$2,$3,$4,1,$5,$6,$7,$8,$9,$10,$11,$12,'upi','qr','request_sent','yes',$13)`,
			a.ID, id, s.TenantID, s.Environment, conn.ID, a.AdapterCode, a.AdapterVersion, rec.ID, a.ProviderReference,
			obs.ProviderPaymentID, amount, currency, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE payments SET current_attempt_id = $2, selected_connection_id = $3, attempt_count = 1
			WHERE id = $1 AND tenant_id = $4`, id, a.ID, conn.ID, s.TenantID); err != nil {
			return err
		}
		if err := countAttempt(ctx, tx, s, conn.ID, currency, now, amount); err != nil {
			return err
		}
		fresh, err := loadPayment(ctx, tx, s, id, true)
		if err != nil {
			return err
		}
		if _, err := outbox.Emit(ctx, tx, s, outbox.Event{Type: sm.EvPaymentCreated, ObjectType: "payment", ObjectID: id,
			Sequence: int64(fresh.Version), Object: e.Render(fresh, "", nil, nil)}); err != nil {
			return err
		}
		atts, err := loadAttempts(ctx, tx, s, id)
		if err != nil {
			return err
		}
		if _, err := e.apply(ctx, tx, t, fresh, atts, find(atts, a.ID), applyInput{Obs: obs, Res: failover.Classify(obs, nil), Source: p.Source}); err != nil {
			return err
		}
		if p.Within != nil {
			done, err := loadPayment(ctx, tx, s, id, false)
			if err != nil {
				return err
			}
			o := e.Render(done, "", nil, nil)
			return p.Within(ctx, tx, &o)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if !created {
		// Recorded before: what is new about it goes the usual way.
		ref := &sdk.PaymentRef{ProviderPaymentID: obs.ProviderPaymentID}
		if err := e.ApplyObservation(ctx, conn, sdk.Observation{Kind: sdk.ObsPayment, Payment: &obs, PaymentRef: ref}); err != nil &&
			!errors.Is(err, ErrUnmatched) {
			return nil, false, err
		}
	}
	o, err := e.Get(ctx, s, id, Expand{})
	return o, created, err
}

// qrOrderID is the order_id of a QR code payment: the code's reference (or id) and the provider's
// payment id, at most 64 characters.
func qrOrderID(p QRPaymentParams, providerPaymentID string) string {
	head := p.Reference
	if head == "" {
		head = p.QRCodeID
	}
	tail := "/" + providerPaymentID
	if len(tail) > 64 {
		return tail[len(tail)-64:]
	}
	if len(head)+len(tail) > 64 {
		head = head[:64-len(tail)]
	}
	return head + tail
}
