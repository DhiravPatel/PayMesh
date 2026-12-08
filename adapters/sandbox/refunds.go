package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

const (
	refundSettle   = 5 * time.Second
	refundAccepted = 10 * time.Second
	refundReversal = 60 * time.Second
)

// refundObs renders a refund object as a provider observation; fam (nil: none) is the emulated
// family whose status vocabulary ProviderStatusRaw uses.
func (o *object) refundObs(src sdk.ObservationSource, fam *family) sdk.RefundObservation {
	obs := sdk.RefundObservation{State: sdk.RefundState(o.State), ProviderRefundID: o.ID, ProviderStatusRaw: fam.raw(o.Kind, o.State, o.Data.Reversed),
		Amount: sdk.Money{Amount: o.Amount, Currency: o.Currency}, SpeedProcessed: o.Data.Speed, ARN: o.Data.ARN, UTR: o.Data.UTR,
		ObservedAt: o.UpdatedAt, Sequence: o.Data.Seq, Source: src}
	if o.Data.FailureCode != "" {
		obs.Failure = sdk.NewFailure(sdk.FailureCode(o.Data.FailureCode), "SBX_"+strings.ToUpper(o.Data.FailureCode), o.Data.FailureMessage)
	}
	if o.Scenario == "provider_auto" {
		obs.Origin = "provider_auto"
	}
	return obs
}

func (a *Adapter) resolveRefund(o *object, to string, f sdk.FailureCode, at time.Time) {
	switch sdk.RefundState(to) {
	case sdk.RefundSucceeded:
		o.State, o.Data.ARN = to, fmt.Sprintf("SBXARN%010d", uint64(frac(o.ID, "arn")*1e10))
		if o.Scenario == refundReversed && !o.Data.Reversed {
			o.schedule(at.Add(refundReversal), string(sdk.RefundFailed), sdk.FailProcessingError)
		}
	case sdk.RefundFailed:
		if o.State == string(sdk.RefundSucceeded) {
			o.Data.Reversed = true
		}
		o.State = to
		if f == "" {
			f = sdk.FailProcessingError
		}
		o.Data.FailureCode, o.Data.FailureMessage = string(f), "The refund was rejected by the bank."
	}
}

// CreateRefund implements sdk.Provider. Refund outcomes follow the refund amount (12.2.2):
// …01 fails, …06 times out after acceptance and later succeeds, …12 succeeds then reverses.
func (a *Adapter) CreateRefund(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.RefundObservation{}, err
	}
	prof := profileOf(conn)
	if err := sleepCtx(ctx, prof.latency(req.ProviderReference)); err != nil {
		return sdk.RefundObservation{}, err
	}
	sc := magic(req.Amount.Amount)
	var obs sdk.RefundObservation
	var after error
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		existing, err := lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "refund", req.ProviderReference)
		if err != nil {
			return err
		}
		if existing != nil && prof.Idempotency != "none" {
			if prof.Idempotency == "weak" {
				after = &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, ProviderHTTPStatus: 409,
					ProviderCode: "duplicate_reference", Err: errors.New("sandbox: refund reference already used")}
				return nil
			}
			if err := a.resolve(ctx, tx, existing, prof, now); err != nil {
				return err
			}
			obs = existing.refundObs(sdk.SourceSyncResponse, prof.family())
			return nil
		}
		pay, err := a.findPayment(ctx, tx, conn, req.Payment, Profile{StatusByReference: boolPtr(true)})
		if err != nil {
			return err
		}
		if pay == nil {
			after = notProcessed(404, "payment_not_found", 0, "sandbox: no such payment")
			return nil
		}
		if err := a.resolve(ctx, tx, pay, prof, now); err != nil {
			return err
		}
		if pay.State != string(sdk.AttemptSucceeded) {
			after = notProcessed(400, "payment_not_captured", 0, "sandbox: the payment is not captured")
			return nil
		}
		refunds, err := children(ctx, tx, pay, "refund")
		if err != nil {
			return err
		}
		var refunded int64
		for _, r := range refunds {
			if r.State != string(sdk.RefundFailed) {
				refunded += r.Amount
			}
		}
		if req.Amount.Amount <= 0 || refunded+req.Amount.Amount > pay.Data.Captured {
			after = notProcessed(400, "amount_exceeds_captured", 0, "sandbox: refund exceeds the captured amount")
			return nil
		}
		ref := req.ProviderReference
		if existing != nil { // idempotency none: a second refund for the same reference
			ref = fmt.Sprintf("%s~%d", ref, len(refunds)+1)
		}
		r := &object{ID: newID("sbx_rfd_"), TenantID: conn.TenantID, Environment: string(conn.Environment), ConnectionID: conn.ID,
			Kind: "refund", Reference: ref, ParentID: pay.ID, Amount: req.Amount.Amount, Currency: req.Amount.Currency,
			State: string(sdk.RefundProcessing), Scenario: sc, VisibleAt: now, CreatedAt: now, UpdatedAt: now}
		r.Data.Speed = "normal"
		if req.Speed == "instant" {
			r.Data.Speed = "instant"
		}
		switch sc {
		case refundFails:
			r.State, r.Data.FailureCode, r.Data.FailureMessage = string(sdk.RefundFailed), string(sdk.FailProcessingError), "The refund was rejected."
		case refundTimeoutSuccess:
			r.schedule(now.Add(refundAccepted), string(sdk.RefundSucceeded), "")
			after = timeoutAfterAccept()
		case refundReversed:
			a.resolveRefund(r, string(sdk.RefundSucceeded), "", now)
		default:
			if r.Data.Speed == "instant" {
				a.resolveRefund(r, string(sdk.RefundSucceeded), "", now)
			} else {
				r.schedule(now.Add(refundSettle), string(sdk.RefundSucceeded), "")
			}
		}
		if err := insertObject(ctx, tx, r); err != nil {
			return err
		}
		if err := a.emit(ctx, tx, r, prof, now); err != nil {
			return err
		}
		if err := updateObject(ctx, tx, r, now); err != nil {
			return err
		}
		obs = r.refundObs(sdk.SourceSyncResponse, prof.family())
		return nil
	})
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	if after != nil {
		return sdk.RefundObservation{}, after
	}
	return obs, nil
}

// GetRefund implements sdk.Provider.
func (a *Adapter) GetRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.RefundObservation{}, err
	}
	prof := profileOf(conn)
	var obs sdk.RefundObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		var o *object
		switch {
		case ref.ProviderRefundID != "":
			o, err = lockByID(ctx, tx, conn.TenantID, string(conn.Environment), ref.ProviderRefundID)
		case ref.ProviderReference != "" && prof.byReference():
			o, err = lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "refund", ref.ProviderReference)
		}
		if err != nil {
			return err
		}
		if o == nil || o.ConnectionID != conn.ID || o.Kind != "refund" {
			obs = sdk.RefundObservation{NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: now}
			return nil
		}
		if err := a.resolve(ctx, tx, o, prof, now); err != nil {
			return err
		}
		obs = o.refundObs(sdk.SourceStatusInquiry, prof.family())
		return nil
	})
	return obs, err
}

// ---------------- Mandates ----------------

func (o *object) mandateObs(src sdk.ObservationSource) sdk.MandateObservation {
	obs := sdk.MandateObservation{State: sdk.MandateState(o.State), ProviderMandateID: o.ID, ProviderStatusRaw: o.State,
		NextAction: o.Data.NextAction, ObservedAt: o.UpdatedAt, Source: src}
	if o.Data.FailureCode != "" {
		obs.Failure = sdk.NewFailure(sdk.FailureCode(o.Data.FailureCode), "", o.Data.FailureMessage)
	}
	return obs
}

// CreateMandate implements sdk.MandateProvider. The customer approves on the simulator page;
// VPA success@sandbox approves automatically, a maximum amount ending 01 fails.
func (a *Adapter) CreateMandate(ctx context.Context, conn sdk.Connection, req sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.MandateObservation{}, err
	}
	prof := profileOf(conn)
	var obs sdk.MandateObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		if o, err := lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "mandate", req.ProviderReference); err != nil {
			return err
		} else if o != nil {
			obs = o.mandateObs(sdk.SourceSyncResponse)
			return nil
		}
		o := &object{ID: newID("sbx_mdt_"), TenantID: conn.TenantID, Environment: string(conn.Environment), ConnectionID: conn.ID,
			Kind: "mandate", Reference: req.ProviderReference, Amount: req.MaxAmount.Amount, Currency: req.MaxAmount.Currency,
			State: string(sdk.MandateRequiresCustomerAction), Scenario: magic(req.MaxAmount.Amount), VisibleAt: now, CreatedAt: now, UpdatedAt: now}
		o.Data.Method, o.Data.Flow, o.Data.ReturnURL = string(req.Method.Type), req.Method.Flow(), req.ReturnURL
		o.Data.AmountRule, o.Data.Frequency = req.AmountRule, req.Frequency
		vpa := ""
		if req.Method.UPI != nil {
			vpa = strings.ToLower(req.Method.UPI.VPA)
			if vpa != "" {
				o.Data.VPAMasked = sdk.MaskVPA(vpa)
			}
		}
		o.Data.NextAction = &sdk.NextAction{Type: sdk.NextActionRedirect,
			Redirect: &sdk.RedirectAction{URL: a.pageURL("checkout", o.ID), Method: "GET"}}
		switch {
		case o.Scenario == "01" || vpa == "fail@sandbox":
			o.State, o.Data.NextAction = string(sdk.MandateFailed), nil
			o.Data.FailureCode, o.Data.FailureMessage = string(sdk.FailUPICustomerDeclined), "The customer declined the mandate."
		case vpa == "success@sandbox":
			o.schedule(now.Add(autoDelay), string(sdk.MandateActive), "")
		}
		if err := insertObject(ctx, tx, o); err != nil {
			return err
		}
		if o.State == string(sdk.MandateFailed) {
			if err := a.emit(ctx, tx, o, prof, now); err != nil {
				return err
			}
			if err := updateObject(ctx, tx, o, now); err != nil {
				return err
			}
		}
		obs = o.mandateObs(sdk.SourceSyncResponse)
		return nil
	})
	return obs, err
}

func (a *Adapter) findMandate(ctx context.Context, tx pgx.Tx, conn sdk.Connection, ref sdk.MandateRef) (*object, error) {
	var o *object
	var err error
	if ref.ProviderMandateID != "" {
		o, err = lockByID(ctx, tx, conn.TenantID, string(conn.Environment), ref.ProviderMandateID)
	} else {
		o, err = lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "mandate", ref.ProviderReference)
	}
	if err != nil || o == nil || o.ConnectionID != conn.ID || o.Kind != "mandate" {
		return nil, err
	}
	return o, nil
}

// GetMandate implements sdk.MandateProvider.
func (a *Adapter) GetMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.MandateObservation{}, err
	}
	prof := profileOf(conn)
	var obs sdk.MandateObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		o, err := a.findMandate(ctx, tx, conn, ref)
		if err != nil {
			return err
		}
		if o == nil {
			obs = sdk.MandateObservation{NotFound: true, Source: sdk.SourceStatusInquiry}
			return nil
		}
		if err := a.resolve(ctx, tx, o, prof, now); err != nil {
			return err
		}
		obs = o.mandateObs(sdk.SourceStatusInquiry)
		return nil
	})
	return obs, err
}

// RevokeMandate implements sdk.MandateProvider.
func (a *Adapter) RevokeMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.MandateObservation{}, err
	}
	prof := profileOf(conn)
	var obs sdk.MandateObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		o, err := a.findMandate(ctx, tx, conn, ref)
		if err != nil {
			return err
		}
		if o == nil {
			return notProcessed(404, "mandate_not_found", 0, "sandbox: no such mandate")
		}
		switch sdk.MandateState(o.State) {
		case sdk.MandateActive, sdk.MandatePaused:
			o.State, o.ResolveAt, o.ResolveTo = string(sdk.MandateRevoked), nil, ""
			if err := a.emit(ctx, tx, o, prof, now); err != nil {
				return err
			}
			if err := updateObject(ctx, tx, o, now); err != nil {
				return err
			}
		case sdk.MandateRevoked:
		default:
			return notProcessed(400, "mandate_not_active", 0, "sandbox: only active or paused mandates can be revoked")
		}
		obs = o.mandateObs(sdk.SourceSyncResponse)
		return nil
	})
	return obs, err
}

// ExecuteMandate implements sdk.MandateProvider: a debit that completes on its own (no
// customer step) after a short delay, with the payment magic values applied to the amount.
func (a *Adapter) ExecuteMandate(ctx context.Context, conn sdk.Connection, req sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.PaymentObservation{}, err
	}
	prof := profileOf(conn)
	var obs sdk.PaymentObservation
	var after error
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		if o, err := lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "payment", req.ProviderReference); err != nil {
			return err
		} else if o != nil {
			if err := a.resolve(ctx, tx, o, prof, now); err != nil {
				return err
			}
			obs = o.paymentObs(sdk.SourceSyncResponse, prof.family())
			return nil
		}
		m, err := a.findMandate(ctx, tx, conn, req.Mandate)
		if err != nil {
			return err
		}
		if m == nil {
			after = notProcessed(404, "mandate_not_found", 0, "sandbox: no such mandate")
			return nil
		}
		if m.State != string(sdk.MandateActive) {
			after = notProcessed(400, "mandate_not_active", 0, "sandbox: the mandate is not active")
			return nil
		}
		if req.Amount.Amount > m.Amount {
			after = notProcessed(400, "amount_exceeds_mandate", 0, "sandbox: amount exceeds the mandate maximum")
			return nil
		}
		sc := magic(req.Amount.Amount)
		if sc == "00" || sc == "16" {
			sc = "13x" // executions need no customer step; "17" is declined: the customer has to authenticate
		}
		method := sdk.PaymentMethod{Type: sdk.MethodType(m.Data.Method)}
		o := a.newPayment(conn, now, req.ProviderReference, req.Amount, method, sdk.CaptureAutomatic, "", time.Time{}, nil, false, "", sc)
		if sc == "20" { // a debit has no customer step: the bank failure arrives on its own
			o.State, o.Data.NextAction = string(sdk.AttemptProcessing), nil
		}
		if sc == "13x" {
			o.Scenario = "00"
			o.State, o.Data.NextAction = string(sdk.AttemptProcessing), nil
			at := now.Add(autoDelay)
			if req.DebitAt.After(at) {
				at = req.DebitAt
			}
			o.schedule(at, string(sdk.AttemptSucceeded), "")
		}
		o.ParentID, o.Data.AttemptID, o.Data.MandateID = m.ID, req.AttemptID, m.ID
		if err := insertObject(ctx, tx, o); err != nil {
			return err
		}
		if isFinal(o.State) {
			if err := a.emit(ctx, tx, o, prof, now); err != nil {
				return err
			}
			if err := updateObject(ctx, tx, o, now); err != nil {
				return err
			}
		}
		obs = o.paymentObs(sdk.SourceSyncResponse, prof.family())
		switch sc {
		case "06", "07", "15":
			after = timeoutAfterAccept()
		}
		return nil
	})
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if after != nil {
		return sdk.PaymentObservation{}, after
	}
	return obs, nil
}

// ---------------- Disputes ----------------

func (o *object) disputeObs(payment *object) sdk.DisputeObservation {
	obs := sdk.DisputeObservation{ProviderDisputeID: o.ID, Amount: sdk.Money{Amount: o.Amount, Currency: o.Currency},
		Reason: o.Data.Reason, NetworkReasonCode: "SBX-4853", Status: sdk.DisputeStatus(o.State), ObservedAt: o.UpdatedAt}
	if o.Data.EvidenceDue != nil {
		obs.EvidenceDueBy = *o.Data.EvidenceDue
	}
	if payment != nil {
		obs.Payment = sdk.PaymentRef{AttemptID: payment.Data.AttemptID, ProviderReference: baseReference(payment.Reference),
			ProviderPaymentID: payment.ID, Amount: sdk.Money{Amount: payment.Amount, Currency: payment.Currency}}
	}
	return obs
}

// GetDispute implements sdk.DisputeProvider.
func (a *Adapter) GetDispute(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.DisputeObservation{}, err
	}
	prof := profileOf(conn)
	var obs sdk.DisputeObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		o, err := lockByID(ctx, tx, conn.TenantID, string(conn.Environment), ref.ProviderDisputeID)
		if err != nil {
			return err
		}
		if o == nil || o.Kind != "dispute" || o.ConnectionID != conn.ID {
			return notProcessed(404, "dispute_not_found", 0, "sandbox: no such dispute")
		}
		if err := a.resolve(ctx, tx, o, prof, now); err != nil {
			return err
		}
		pay, err := lockByID(ctx, tx, o.TenantID, o.Environment, o.ParentID)
		if err != nil {
			return err
		}
		obs = o.disputeObs(pay)
		return nil
	})
	return obs, err
}

// SubmitEvidence implements sdk.DisputeProvider: the dispute goes under review and is won a
// simulated day later (amounts ending 13 are lost).
func (a *Adapter) SubmitEvidence(ctx context.Context, conn sdk.Connection, req sdk.EvidenceRequest) (sdk.DisputeObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.DisputeObservation{}, err
	}
	prof := profileOf(conn)
	var obs sdk.DisputeObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		o, err := lockByID(ctx, tx, conn.TenantID, string(conn.Environment), req.Ref.ProviderDisputeID)
		if err != nil {
			return err
		}
		if o == nil || o.Kind != "dispute" || o.ConnectionID != conn.ID {
			return notProcessed(404, "dispute_not_found", 0, "sandbox: no such dispute")
		}
		if o.State != string(sdk.DisputeNeedsResponse) && o.State != string(sdk.DisputeWarningNeedsResponse) {
			return notProcessed(400, "dispute_not_open", 0, "sandbox: evidence can only be submitted while a response is needed")
		}
		if len(req.Text) == 0 && len(req.Files) == 0 {
			return notProcessed(400, "evidence_required", 0, "sandbox: evidence is empty")
		}
		o.State, o.Data.Evidence = string(sdk.DisputeUnderReview), true
		outcome := string(sdk.DisputeWon)
		if magic(o.Amount) == "13" {
			outcome = string(sdk.DisputeLost)
		}
		o.schedule(now.Add(24*time.Hour), outcome, "")
		if err := a.emit(ctx, tx, o, prof, now); err != nil {
			return err
		}
		if err := updateObject(ctx, tx, o, now); err != nil {
			return err
		}
		pay, err := lockByID(ctx, tx, o.TenantID, o.Environment, o.ParentID)
		if err != nil {
			return err
		}
		obs = o.disputeObs(pay)
		return nil
	})
	return obs, err
}

// AcceptDispute implements sdk.DisputeAccepter.
func (a *Adapter) AcceptDispute(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.DisputeObservation{}, err
	}
	prof := profileOf(conn)
	var obs sdk.DisputeObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		o, err := lockByID(ctx, tx, conn.TenantID, string(conn.Environment), ref.ProviderDisputeID)
		if err != nil {
			return err
		}
		if o == nil || o.Kind != "dispute" || o.ConnectionID != conn.ID {
			return notProcessed(404, "dispute_not_found", 0, "sandbox: no such dispute")
		}
		if o.State != string(sdk.DisputeNeedsResponse) && o.State != string(sdk.DisputeWarningNeedsResponse) {
			return notProcessed(400, "dispute_not_open", 0, "sandbox: a dispute can only be accepted while a response is needed")
		}
		o.State = string(sdk.DisputeAccepted)
		if err := a.emit(ctx, tx, o, prof, now); err != nil {
			return err
		}
		if err := updateObject(ctx, tx, o, now); err != nil {
			return err
		}
		pay, err := lockByID(ctx, tx, o.TenantID, o.Environment, o.ParentID)
		if err != nil {
			return err
		}
		obs = o.disputeObs(pay)
		return nil
	})
	return obs, err
}

// ---------------- Reconciliation ----------------

// ListTransactions implements sdk.TransactionLister: captured payments and refunds whose last
// change falls in [From, To), oldest first, 200 per page.
func (a *Adapter) ListTransactions(ctx context.Context, conn sdk.Connection, q sdk.TxnQuery) (sdk.TxnPage, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.TxnPage{}, err
	}
	fam := profileOf(conn).family()
	var page sdk.TxnPage
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+objCols+` FROM sandbox_objects WHERE connection_id=$1 AND kind IN ('payment','refund')
			AND state IN ('succeeded','failed','authorized') AND updated_at >= $2 AND updated_at < $3 AND id > $4
			AND tenant_id=$5 AND environment=$6
			ORDER BY id LIMIT 201`, conn.ID, q.From, q.To, q.Cursor, conn.TenantID, string(conn.Environment))
		if err != nil {
			return err
		}
		defer rows.Close()
		last := ""
		for n := 0; rows.Next(); n++ {
			o, err := scanObject(rows)
			if err != nil {
				return err
			}
			if n == 200 {
				page.NextCursor = last
				break
			}
			last = o.ID
			rec := sdk.TxnRecord{SourceKey: o.ID, StatusRaw: fam.raw(o.Kind, o.State, o.Data.Reversed), State: o.State, OccurredAt: o.CreatedAt, SettledAt: o.UpdatedAt,
				Amount: sdk.Money{Amount: o.Amount, Currency: o.Currency}, BankReference: o.Data.UTR}
			if o.Kind == "payment" {
				if o.State != string(sdk.AttemptSucceeded) {
					continue
				}
				rec.Kind, rec.ProviderReference, rec.ProviderPaymentID = sdk.TxnPayment, baseReference(o.Reference), o.ID
				rec.Amount.Amount, rec.Fee, rec.Tax = o.Data.Captured, o.Data.Fee, o.Data.Tax
				rec.Net = rec.Amount.Amount - rec.Fee - rec.Tax
			} else {
				if o.State == string(sdk.AttemptAuthorized) {
					continue
				}
				rec.Kind, rec.ProviderReference, rec.ProviderRefundID, rec.ProviderPaymentID = sdk.TxnRefund, baseReference(o.Reference), o.ID, o.ParentID
				rec.Net = -o.Amount
			}
			page.Items = append(page.Items, rec)
		}
		return rows.Err()
	})
	return page, err
}

// baseReference strips the duplicate suffix the sandbox adds under idempotency "none".
func baseReference(ref string) string {
	if i := strings.LastIndexByte(ref, '~'); i > 0 {
		return ref[:i]
	}
	return ref
}
