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
var ErrQRPaymentState = errors.New("payments: a payment the customer started is recorded once it succeeded or is authorized")

// RecordQRPayment records a payment made with a UPI QR code on connection conn, once per provider
// payment (qr_code_payments), and returns it with created true for a new one. A payment recorded
// before gets the observation through the usual path, so a later change (a capture, a refund made at
// the provider) still applies.
func (e *Engine) RecordQRPayment(ctx context.Context, conn *registry.Conn, p QRPaymentParams) (*Object, bool, error) {
	return e.recordReceived(ctx, conn, received{ledger: "qr_code_payments", column: "qr_code_id", objectID: p.QRCodeID,
		reference: p.Reference, customerID: p.CustomerID, description: p.Description, amount: p.Payment.Amount,
		method: sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "qr"}}, obs: p.Payment.Payment, source: p.Source,
		within: p.Within, strategy: "qr_code", note: "the customer paid with UPI QR code " + p.QRCodeID,
		set: func(pay *Payment) { pay.QRCodeID = p.QRCodeID }})
}

// VAPaymentParams describes a credit to a virtual account: a bank transfer or UPI payment the customer
// sent from their bank. It is recorded from what the provider reports.
type VAPaymentParams struct {
	VirtualAccountID string
	Reference        string // the account's reference, if any: the start of the payment's order_id
	CustomerID       string
	Description      string
	Payment          sdk.VAPayment
	Source           sdk.ObservationSource
	// Within runs in the transaction that records a new payment: the account counts it there.
	Within func(ctx context.Context, tx db.Tx, p *Object) error
}

// RecordVAPayment records a credit to a virtual account once per provider payment
// (virtual_account_payments), like RecordQRPayment. A UPI credit is a UPI payment, any other a bank
// transfer; the transfer's mode and the payer's account (last 4 digits, IFSC) are its method details.
func (e *Engine) RecordVAPayment(ctx context.Context, conn *registry.Conn, p VAPaymentParams) (*Object, bool, error) {
	obs := p.Payment.Payment
	switch p.Payment.Mode = strings.ToUpper(p.Payment.Mode); p.Payment.Mode {
	case sdk.TransferNEFT, sdk.TransferRTGS, sdk.TransferIMPS, sdk.TransferUPI:
	default:
		// The API's mode is one of these: another value a provider sends (a transfer within its bank,
		// say) leaves it out rather than break clients that read it.
		p.Payment.Mode = ""
	}
	method := sdk.PaymentMethod{Type: sdk.MethodBankTransfer, BankTransfer: &sdk.BankTransferMethod{Kind: "virtual_account"}}
	if p.Payment.Mode != sdk.TransferUPI {
		// A bank transfer's details; a UPI credit is a UPI payment and has the payer's masked UPI ID.
		obs.MethodDetails.TransferMode = p.Payment.Mode
		obs.MethodDetails.PayerAccountLast4, obs.MethodDetails.PayerIFSC = p.Payment.PayerAccountLast4, p.Payment.PayerIFSC
	} else {
		method = sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}}
		if obs.MethodDetails.PayerVPAMasked == "" {
			obs.MethodDetails.PayerVPAMasked = p.Payment.PayerVPAMasked
		}
	}
	return e.recordReceived(ctx, conn, received{ledger: "virtual_account_payments", column: "virtual_account_id",
		objectID: p.VirtualAccountID, reference: p.Reference, customerID: p.CustomerID, description: p.Description,
		amount: p.Payment.Amount, method: method, obs: obs, source: p.Source, within: p.Within, strategy: "virtual_account",
		note: "the customer paid into virtual account " + p.VirtualAccountID,
		set:  func(pay *Payment) { pay.VirtualAccountID = p.VirtualAccountID }})
}

// received is a payment the customer started at the provider, with where to keep it once.
type received struct {
	ledger, column, objectID           string // table of the ledger and its column naming the object (fixed names)
	reference, customerID, description string
	amount                             sdk.Money
	method                             sdk.PaymentMethod
	obs                                sdk.PaymentObservation
	source                             sdk.ObservationSource
	within                             func(ctx context.Context, tx db.Tx, p *Object) error
	strategy, note                     string
	set                                func(*Payment)
}

// recordReceived records a payment the customer started, once per provider payment: a row of the
// ledger, the payment (processing), a routing record, an attempt already sent whose reference is the
// provider's payment id, then the provider's success through the usual apply, in one transaction.
func (e *Engine) recordReceived(ctx context.Context, conn *registry.Conn, r received) (*Object, bool, error) {
	obs := r.obs
	if obs.ProviderPaymentID == "" {
		return nil, false, fmt.Errorf("payments: received payment without the provider's payment id")
	}
	if obs.State != sdk.AttemptSucceeded && obs.State != sdk.AttemptAuthorized {
		return nil, false, ErrQRPaymentState
	}
	amount, currency := r.amount.Amount, strings.ToUpper(r.amount.Currency)
	if amount <= 0 || len(currency) != 3 {
		return nil, false, fmt.Errorf("payments: received payment %s without an amount", obs.ProviderPaymentID)
	}
	if r.source == "" {
		r.source = sdk.SourceWebhook
	}
	obs.Source = r.source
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
		// r.ledger and r.column are constants of this package, never input.
		tag, err := tx.Exec(ctx, `INSERT INTO `+r.ledger+` (connection_id, provider_payment_id, tenant_id, environment, `+r.column+`, payment_id)
			VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, conn.ID, obs.ProviderPaymentID, s.TenantID, s.Environment, r.objectID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return tx.QueryRow(ctx, `SELECT payment_id FROM `+r.ledger+` WHERE connection_id = $1 AND provider_payment_id = $2`,
				conn.ID, obs.ProviderPaymentID).Scan(&id)
		}
		created = true
		method := r.method
		pay := &Payment{ID: id, TenantID: s.TenantID, Environment: s.Environment, OrderID: receivedOrderID(r, obs.ProviderPaymentID),
			Amount: amount, Currency: currency, Status: sm.PaymentProcessing, CaptureMethod: sdk.CaptureAutomatic,
			Method: &method, Description: r.description, CustomerID: r.customerID, Metadata: map[string]string{}, ExpiresAt: now, CreatedAt: now}
		r.set(pay)
		if err := insertPayment(ctx, tx, pay); err != nil {
			return err
		}
		rec := DecisionRecord{ID: ids.New(ids.RoutingDecision), Object: "routing_decision", PaymentID: id,
			Decision: routing.Decision{Strategy: r.strategy, Candidates: []routing.CandidateOut{}, Excluded: []routing.Exclusion{},
				ForcedByRequest: true, MaxAttempts: 1, Notes: []string{r.note}},
			Selected: conn.ID, EvaluatedAt: stamp.At(now), Livemode: s.Environment == "live"}
		if err := storeDecision(ctx, tx, pay, rec, DecisionInputs{}); err != nil {
			return err
		}
		a := &Attempt{ID: ids.New(ids.Attempt), PaymentID: id, TenantID: s.TenantID, Environment: s.Environment, Sequence: 1,
			ConnectionID: conn.ID, AdapterCode: conn.AdapterCode, RoutingDecisionID: rec.ID, Amount: amount, Currency: currency,
			MethodType: method.Type, Flow: method.Flow(), CreatedAt: now}
		if conn.Adapter != nil {
			a.AdapterVersion = conn.Adapter.Info.Version
		}
		// The provider's payment id: payments of one code or account must not share a reference
		// (matchAttempts), and the unique reference per connection refuses a second record.
		a.ProviderReference = obs.ProviderPaymentID
		// Sent, as far as the state machine knows: the customer's app or bank sent it.
		if err := db.Later(ctx, tx, `INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code,
			adapter_version, routing_decision_id, provider_reference, provider_payment_id, amount, currency, method_type, flow, status,
			reached_provider, created_at)
			VALUES ($1,$2,$3,$4,1,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,'request_sent','yes',$15)`,
			a.ID, id, s.TenantID, s.Environment, conn.ID, a.AdapterCode, a.AdapterVersion, rec.ID, a.ProviderReference,
			obs.ProviderPaymentID, amount, currency, string(a.MethodType), a.Flow, now); err != nil {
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
		if _, err := e.apply(ctx, tx, t, fresh, atts, find(atts, a.ID), applyInput{Obs: obs, Res: failover.Classify(obs, nil), Source: r.source}); err != nil {
			return err
		}
		if r.within != nil {
			done, err := loadPayment(ctx, tx, s, id, false)
			if err != nil {
				return err
			}
			o := e.Render(done, "", nil, nil)
			return r.within(ctx, tx, &o)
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

// receivedOrderID is the order_id of a payment the customer started: the code's or account's reference
// (or id) and the provider's payment id, at most 64 characters.
func receivedOrderID(r received, providerPaymentID string) string {
	head := r.reference
	if head == "" {
		head = r.objectID
	}
	tail := "/" + providerPaymentID
	if len(tail) > 64 {
		return tail[len(tail)-64:]
	}
	if len(head)+len(tail) > 64 {
		// Whole characters only: a reference may hold any script, and Postgres refuses a split one.
		head = strings.ToValidUTF8(head[:64-len(tail)], "")
	}
	return head + tail
}
