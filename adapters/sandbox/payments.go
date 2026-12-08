package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Simulated provider states beyond the normalized attempt states.
const stateThrottled = "throttled" // 429 scenario: the reference was seen and rate limited

// Delays of the magic scenarios (12.2.2).
const (
	autoDelay       = 2 * time.Second  // webhook-centric scenarios resolve on their own
	delayedOutcome  = 30 * time.Second // 03 / 04
	acceptedOutcome = 5 * time.Second  // 06 / 07: the outcome exists by the first inquiry
	lateSuccess     = 5 * time.Minute  // 12
	visibleAfter    = 60 * time.Second // 15
	slowVPA         = 90 * time.Second // slow@sandbox
	authValidity    = 7 * 24 * time.Hour
)

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: ctx.Err()}
	case <-t.C:
		return nil
	}
}

// notProcessed is a provider answer documented as "not processed". The provider answered,
// so it was reached (05 §5.3.2), whatever the status class.
func notProcessed(status int, code string, retryAfter time.Duration, msg string) *sdk.AdapterError {
	ae := sdk.HTTPStatusError(status, code, retryAfter, errors.New(msg))
	ae.NotProcessed, ae.ReachedProvider = true, sdk.ReachYes
	return ae
}

// timeoutAfterAccept is the error of the 06/07/15 scenarios: the provider accepted the
// request but the response never arrived.
func timeoutAfterAccept() error {
	return &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe,
		Err: errors.New("sandbox: response lost after the provider accepted the request")}
}

// decline returns the failure code for a decline on the method.
func declineCode(method string, insufficient bool) sdk.FailureCode {
	switch {
	case insufficient && method == string(sdk.MethodWallet):
		return sdk.FailWalletInsufficientBalance
	case insufficient:
		return sdk.FailInsufficientFunds
	case method == string(sdk.MethodUPI):
		return sdk.FailUPICustomerDeclined
	}
	return sdk.FailCardDeclined
}

var failureMessages = map[sdk.FailureCode]string{
	sdk.FailCardDeclined: "The card was declined.", sdk.FailInsufficientFunds: "Insufficient funds.",
	sdk.FailUPICustomerDeclined: "The customer declined the UPI request.", sdk.FailUPIVPAInvalid: "The VPA is invalid.",
	sdk.FailUPIBankUnavailable: "The customer's bank is unavailable.", sdk.FailRiskRejectedByProvider: "Rejected by the provider's risk checks.",
	sdk.FailAuthenticationRequired: "Authentication (3-D Secure) is required.", sdk.FailProcessingError: "The provider could not process the payment.",
	sdk.FailUPITimeoutCustomer: "The customer did not approve in time.", sdk.FailExpired: "The payment expired.",
	sdk.FailWalletInsufficientBalance: "Insufficient wallet balance.", sdk.FailAuthenticationFailed: "Authentication failed.",
	sdk.FailCancelled: "The payment was cancelled.",
}

func (o *object) fail(code sdk.FailureCode) {
	o.State = string(sdk.AttemptFailed)
	o.Data.FailureCode, o.Data.FailureMessage = string(code), failureMessages[code]
	o.Data.NextAction = nil
}

// succeed captures (or authorizes, for manual capture) the full amount at sandbox time at.
func (o *object) succeed(at time.Time) {
	o.Data.FailureCode, o.Data.FailureMessage, o.Data.NextAction = "", "", nil
	if o.Data.CaptureMethod == string(sdk.CaptureManual) {
		o.State, o.Data.Authorized = string(sdk.AttemptAuthorized), o.Amount
		if o.Data.CaptureBefore == nil {
			cb := at.Add(authValidity)
			o.Data.CaptureBefore = &cb
		}
		return
	}
	o.State, o.Data.Captured = string(sdk.AttemptSucceeded), o.Amount
	o.Data.Fee = o.Amount * 2 / 100
	o.Data.Tax = o.Data.Fee * 18 / 100
	if o.Data.Method == string(sdk.MethodUPI) || o.Data.Method == string(sdk.MethodNetbanking) {
		o.Data.UTR = utrFor(o.ID)
	}
	if o.Data.Method == string(sdk.MethodCard) {
		o.Data.RRN = utrFor(o.ID)[:12]
	}
}

func utrFor(id string) string {
	n := uint64(frac(id, "utr") * 1e12)
	return fmt.Sprintf("SBX%012d", n)
}

func (o *object) schedule(at time.Time, to string, failure sdk.FailureCode) {
	o.ResolveAt, o.ResolveTo, o.Data.ResolveFailure = &at, to, string(failure)
}

// paymentObs renders a payment object as a provider observation; fam (nil: none) is the
// emulated family whose status vocabulary ProviderStatusRaw uses.
func (o *object) paymentObs(src sdk.ObservationSource, fam *family) sdk.PaymentObservation {
	obs := sdk.PaymentObservation{State: sdk.AttemptState(o.State), ProviderPaymentID: o.ID, ProviderStatusRaw: fam.raw(o.Kind, o.State, false),
		AmountAuthorized: o.Data.Authorized, AmountCaptured: o.Data.Captured, NextAction: o.Data.NextAction,
		ObservedAt: o.UpdatedAt, Sequence: o.Data.Seq, Source: src, UTR: o.Data.UTR, RRN: o.Data.RRN,
		DuplicateProviderPayments: o.Data.Duplicates}
	if o.Data.CaptureBefore != nil {
		obs.CaptureBefore = *o.Data.CaptureBefore
	}
	if o.Data.FailureCode != "" {
		obs.Failure = sdk.NewFailure(sdk.FailureCode(o.Data.FailureCode), "SBX_"+strings.ToUpper(o.Data.FailureCode), o.Data.FailureMessage)
	}
	if o.State == string(sdk.AttemptSucceeded) && o.Data.Fee > 0 {
		obs.ProviderFee = &sdk.Money{Amount: o.Data.Fee, Currency: o.Currency}
		obs.ProviderTax = &sdk.Money{Amount: o.Data.Tax, Currency: o.Currency}
	}
	obs.MethodDetails = sdk.MethodDetails{PayerVPAMasked: o.Data.VPAMasked, CardBrand: o.Data.CardBrand, CardLast4: o.Data.CardLast4,
		BankCode: o.Data.Bank, Wallet: o.Data.Wallet}
	if o.Data.Method == string(sdk.MethodCard) && o.Data.CardBrand != "" {
		obs.MethodDetails.CardNetwork, obs.MethodDetails.CardType, obs.MethodDetails.CardIssuerCountry = o.Data.CardBrand, "credit", "IN"
	}
	if o.Data.Method == string(sdk.MethodUPI) && o.Data.UTR != "" {
		obs.MethodDetails.UPIApp = "sandbox"
	}
	if o.Data.SaveToken && obs.State == sdk.AttemptSucceeded {
		obs.SavedMethodToken = &sdk.SavedToken{Token: "sbx_tok_" + o.ID, Kind: "provider_token",
			ProviderCustomerID: cmp.Or(o.Data.ProviderCustomer, "sbx_cus_"+strings.TrimPrefix(o.ID, "sbx_pay_")),
			Display:            sdk.TokenDisplay{Brand: o.Data.CardBrand, Last4: o.Data.CardLast4, IssuerCountry: "IN", Type: "credit"}}
	}
	return obs
}

func (a *Adapter) pageURL(kind, id string) string {
	return a.cfg.BaseURL + "/sandbox/" + kind + "/" + id
}

// nextAction is the customer step the simulated provider asks for.
func (a *Adapter) nextAction(o *object, m sdk.PaymentMethod, expires time.Time) *sdk.NextAction {
	if o.Data.ThreeDS {
		return &sdk.NextAction{Type: sdk.NextActionRedirect, Redirect: &sdk.RedirectAction{URL: a.pageURL("3ds", o.ID), Method: "GET"}}
	}
	if m.Type == sdk.MethodUPI {
		dec, _ := sdk.FormatDecimal(o.Amount, o.Currency)
		q := url.Values{"pa": {"merchant@sandbox"}, "pn": {"PayMesh Sandbox"}, "tr": {o.ID}, "am": {dec}, "cu": {o.Currency}}
		intent := "upi://pay?" + q.Encode()
		switch o.Data.Flow {
		case "qr":
			return &sdk.NextAction{Type: sdk.NextActionUPIQR, UPIQR: &sdk.UPIQRAction{QRPayload: intent, ExpiresAt: expires}}
		case "collect":
			return &sdk.NextAction{Type: sdk.NextActionUPICollectPending,
				UPICollectPending: &sdk.UPICollectAction{VPAMasked: o.Data.VPAMasked, ExpiresAt: expires}}
		}
		return &sdk.NextAction{Type: sdk.NextActionUPIIntent, UPIIntent: &sdk.UPIIntentAction{IntentURL: intent,
			AppSpecificURLs: map[string]string{"sandbox": a.pageURL("upi", o.ID)}}}
	}
	return &sdk.NextAction{Type: sdk.NextActionRedirect, Redirect: &sdk.RedirectAction{URL: a.pageURL("checkout", o.ID), Method: "GET"}}
}

// newPayment builds the simulated provider payment for a create (or mandate execution)
// request and decides its outcome from the scenario. threeDS is CreatePaymentRequest.RequestThreeDS.
func (a *Adapter) newPayment(conn sdk.Connection, now time.Time, ref string, amount sdk.Money, m sdk.PaymentMethod,
	capture sdk.CaptureMethod, returnURL string, expires time.Time, browser *sdk.BrowserInfo, threeDS bool, token, sc string) *object {
	o := &object{ID: newID("sbx_pay_"), TenantID: conn.TenantID, Environment: string(conn.Environment), ConnectionID: conn.ID,
		Kind: "payment", Reference: ref, Amount: amount.Amount, Currency: amount.Currency, Scenario: sc, VisibleAt: now,
		CreatedAt: now, UpdatedAt: now}
	o.Data.Method, o.Data.Flow, o.Data.CaptureMethod, o.Data.ReturnURL = string(m.Type), m.Flow(), string(capture), returnURL
	vpa := ""
	switch m.Type {
	case sdk.MethodUPI:
		if m.UPI != nil && m.UPI.VPA != "" {
			vpa = strings.ToLower(m.UPI.VPA)
			o.Data.VPAMasked = sdk.MaskVPA(vpa)
		}
	case sdk.MethodCard:
		o.Data.CardBrand, o.Data.CardLast4 = "visa", "4242"
	case sdk.MethodNetbanking:
		if m.Netbanking != nil {
			o.Data.Bank = m.Netbanking.BankCode
		}
	case sdk.MethodWallet:
		if m.Wallet != nil {
			o.Data.Wallet = m.Wallet.Provider
		}
	}
	if expires.IsZero() {
		expires = now.Add(30 * time.Minute)
	}
	act := func() {
		o.State = string(sdk.AttemptRequiresAction)
		o.Data.NextAction = a.nextAction(o, m, expires)
	}
	auto := func(d time.Duration, to string, f sdk.FailureCode) {
		o.State = string(sdk.AttemptProcessing)
		o.schedule(now.Add(d), to, f)
	}
	ok := string(sdk.AttemptSucceeded)
	failed := string(sdk.AttemptFailed)
	switch sc {
	case "IS":
		o.succeed(now)
	case "01":
		o.fail(declineCode(o.Data.Method, false))
	case "02":
		o.fail(declineCode(o.Data.Method, true))
	case "03":
		auto(delayedOutcome, ok, "")
	case "04":
		auto(delayedOutcome, failed, sdk.FailProcessingError)
	case "06":
		auto(acceptedOutcome, ok, "")
	case "07":
		auto(acceptedOutcome, failed, sdk.FailProcessingError)
	case "10", "11", "13", "14", "22":
		auto(autoDelay, ok, "")
	case "12":
		o.fail(sdk.FailUPITimeoutCustomer)
		o.schedule(now.Add(lateSuccess), ok, "")
	case "15":
		o.VisibleAt = now.Add(visibleAfter)
		auto(visibleAfter, ok, "")
	case "16":
		o.Data.ThreeDS = true
		act()
	case "17":
		// Soft decline unless the request carries 3DS data: browser_info (the client asked for
		// 3DS up front) or RequestThreeDS (the core's re-attempt, 06 §6.9.5).
		if browser == nil && !threeDS {
			o.fail(sdk.FailAuthenticationRequired)
		} else {
			o.Data.ThreeDS = true
			act()
		}
	case "18":
		o.succeed(now)
	case "19":
		o.Data.CaptureMethod = string(sdk.CaptureManual)
		o.succeed(now)
		o.schedule(*o.Data.CaptureBefore, string(sdk.AttemptExpired), sdk.FailExpired)
	case "20":
		// The customer is asked to pay, then the payer's bank turns out to be down: the
		// failure is definitive and comes after the customer was reached (06 §6.9.5).
		act()
		o.schedule(now.Add(autoDelay), failed, sdk.FailUPIBankUnavailable)
	case "21":
		o.fail(sdk.FailRiskRejectedByProvider)
	default: // "00" and every amount without a magic meaning: success after customer action
		switch {
		case token != "":
			o.succeed(now) // saved method: no customer step
		case vpa == VPAInvalid:
			o.fail(sdk.FailUPIVPAInvalid)
		case vpa == VPASuccess:
			auto(autoDelay, ok, "")
			o.Data.NextAction = a.nextAction(o, m, expires)
			o.State = string(sdk.AttemptRequiresAction)
		case vpa == VPAFail:
			auto(autoDelay, failed, sdk.FailUPICustomerDeclined)
			o.Data.NextAction = a.nextAction(o, m, expires)
			o.State = string(sdk.AttemptRequiresAction)
		case vpa == VPASlow:
			auto(slowVPA, ok, "")
			o.Data.NextAction = a.nextAction(o, m, expires)
			o.State = string(sdk.AttemptRequiresAction)
		default:
			act()
		}
	}
	if sc == "22" {
		o.Data.Duplicates = []string{newID("sbx_pay_")}
	}
	return o
}

// RemoveMethod implements sdk.MethodRemover. The simulated provider keeps no list of tokens, so
// every removal succeeds.
func (a *Adapter) RemoveMethod(_ context.Context, conn sdk.Connection, _ sdk.SavedMethodRef) error {
	return checkEnv(conn)
}

// CreatePayment implements sdk.Provider.
func (a *Adapter) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.PaymentObservation{}, err
	}
	prof := profileOf(conn)
	ref := req.ProviderReference
	if ref == "" {
		return sdk.PaymentObservation{}, notProcessed(400, "reference_required", 0, "provider reference required")
	}
	if err := sleepCtx(ctx, prof.latency(ref)); err != nil {
		return sdk.PaymentObservation{}, err
	}
	sc := scenarioFor(req.Scenario, req.Amount.Amount)
	switch {
	case sc == "05":
		return sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrConnect, ReachedProvider: sdk.ReachNo, NotProcessed: true,
			Err: errors.New("sandbox: connection refused before the request was written")}
	case sc == "08":
		return sdk.PaymentObservation{}, notProcessed(503, "service_unavailable", 0, "sandbox: provider unavailable (not processed)")
	case prof.ErrorRate5xx > 0 && frac(ref, "5xx") < prof.ErrorRate5xx:
		return sdk.PaymentObservation{}, notProcessed(503, "service_unavailable", 0, "sandbox profile: simulated 5xx (not processed)")
	}
	var obs sdk.PaymentObservation
	var after error
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		existing, err := lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "payment", ref)
		if err != nil {
			return err
		}
		if existing != nil && existing.State == stateThrottled {
			// The retry after a 429: the original request was not processed.
			if _, err := tx.Exec(ctx, `DELETE FROM sandbox_objects WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
				existing.ID, existing.TenantID, existing.Environment); err != nil {
				return err
			}
			existing, sc = nil, "00"
		}
		if existing != nil {
			existing.Data.Attempts++
			switch prof.Idempotency {
			case "strong": // the original result
				if err := a.resolve(ctx, tx, existing, prof, now); err != nil {
					return err
				}
				obs = existing.paymentObs(sdk.SourceSyncResponse, prof.family())
				return updateObject(ctx, tx, existing, now)
			case "weak": // duplicate reference rejected without the original result
				if err := updateObject(ctx, tx, existing, now); err != nil {
					return err
				}
				after = &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, ProviderHTTPStatus: 409,
					ProviderCode: "duplicate_reference", Err: errors.New("sandbox: reference already used")}
				return nil
			}
			// none: a second provider payment for the same reference (what the core must avoid).
			dup := a.newPayment(conn, now, ref, req.Amount, req.Method, req.CaptureMethod, req.ReturnURL, req.ExpiresAt,
				req.BrowserInfo, req.RequestThreeDS, req.SavedMethodToken, sc)
			dup.Reference = fmt.Sprintf("%s~%d", ref, existing.Data.Attempts+1)
			dup.Data.AttemptID = req.AttemptID
			if err := insertObject(ctx, tx, dup); err != nil {
				return err
			}
			existing.Data.Duplicates = append(existing.Data.Duplicates, dup.ID)
			if err := updateObject(ctx, tx, existing, now); err != nil {
				return err
			}
			conn.Log().Warn("sandbox: duplicate provider payment created (idempotency: none)", "reference", ref, "duplicate", dup.ID)
			obs = dup.paymentObs(sdk.SourceSyncResponse, prof.family())
			return nil
		}
		if sc == "09" {
			o := &object{ID: newID("sbx_pay_"), TenantID: conn.TenantID, Environment: string(conn.Environment), ConnectionID: conn.ID,
				Kind: "payment", Reference: ref, Amount: req.Amount.Amount, Currency: req.Amount.Currency, State: stateThrottled,
				Scenario: sc, VisibleAt: now.Add(100 * 365 * 24 * time.Hour), CreatedAt: now, UpdatedAt: now}
			if err := insertObject(ctx, tx, o); err != nil {
				return err
			}
			after = notProcessed(429, "rate_limited", 2*time.Second, "sandbox: rate limited")
			return nil
		}
		o := a.newPayment(conn, now, ref, req.Amount, req.Method, req.CaptureMethod, req.ReturnURL, req.ExpiresAt,
			req.BrowserInfo, req.RequestThreeDS, req.SavedMethodToken, sc)
		o.Data.AttemptID = req.AttemptID
		if prof.visibilityLag && o.VisibleAt.Before(now.Add(prof.VisibilityDelay)) {
			o.VisibleAt = now.Add(prof.VisibilityDelay) // the profile's eventual consistency
		}
		if req.OffSession && o.State == string(sdk.AttemptRequiresAction) {
			// Nobody is there to authenticate: the issuer's challenge becomes a decline.
			o.Data.ThreeDS, o.ResolveAt, o.ResolveTo = false, nil, ""
			o.fail(sdk.FailAuthenticationRequired)
		}
		o.Data.ProviderCustomer = req.ProviderCustomerID
		o.Data.SaveToken = (req.MandateSetup != nil || req.SetupFutureUsage != "") && req.Method.Type == sdk.MethodCard
		if req.MandateSetup != nil {
			o.Data.MandateID = req.MandateSetup.MandateID
		}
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

func isFinal(state string) bool {
	switch sdk.AttemptState(state) {
	case sdk.AttemptAuthorized, sdk.AttemptSucceeded, sdk.AttemptFailed, sdk.AttemptCancelled, sdk.AttemptExpired:
		return true
	}
	return false
}

// findPayment locates a payment by id or (when the profile allows) by reference.
func (a *Adapter) findPayment(ctx context.Context, tx pgx.Tx, conn sdk.Connection, ref sdk.PaymentRef, prof Profile) (*object, error) {
	var o *object
	var err error
	switch {
	case ref.ProviderPaymentID != "":
		o, err = lockByID(ctx, tx, conn.TenantID, string(conn.Environment), ref.ProviderPaymentID)
	case ref.ProviderReference != "" && prof.byReference():
		o, err = lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "payment", ref.ProviderReference)
	}
	if err != nil || o == nil {
		return nil, err
	}
	if o.ConnectionID != conn.ID || o.Kind != "payment" || o.State == stateThrottled {
		return nil, nil
	}
	return o, nil
}

// GetPayment implements sdk.Provider (status inquiry).
func (a *Adapter) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.PaymentObservation{}, err
	}
	prof := profileOf(conn)
	var obs sdk.PaymentObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		o, err := a.findPayment(ctx, tx, conn, ref, prof)
		if err != nil {
			return err
		}
		if o == nil || now.Before(o.VisibleAt) {
			obs = sdk.PaymentObservation{NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: now}
			return nil
		}
		if err := a.resolve(ctx, tx, o, prof, now); err != nil {
			return err
		}
		obs = o.paymentObs(sdk.SourceStatusInquiry, prof.family())
		return nil
	})
	return obs, err
}

// modify runs a capture / void / cancel on a locked payment.
func (a *Adapter) modify(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef, fn func(o *object, now time.Time) error) (sdk.PaymentObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.PaymentObservation{}, err
	}
	prof := profileOf(conn)
	var obs sdk.PaymentObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		o, err := a.findPayment(ctx, tx, conn, ref, Profile{StatusByReference: boolPtr(true)})
		if err != nil {
			return err
		}
		if o == nil {
			return notProcessed(404, "payment_not_found", 0, "sandbox: no such payment")
		}
		if err := a.resolve(ctx, tx, o, prof, now); err != nil {
			return err
		}
		before := o.State
		if err := fn(o, now); err != nil {
			return err
		}
		if o.State != before || o.Data.Captured > 0 {
			if err := a.emit(ctx, tx, o, prof, now); err != nil {
				return err
			}
		}
		if err := updateObject(ctx, tx, o, now); err != nil {
			return err
		}
		obs = o.paymentObs(sdk.SourceSyncResponse, prof.family())
		return nil
	})
	return obs, err
}

func boolPtr(b bool) *bool { return &b }

// duplicateCapture (scenario 22) creates the second provider payment the provider makes for
// the same reference when the first one succeeds. It is a real simulated payment (status
// inquiry by id, refunds and the transaction list see it) but sends no webhook of its own;
// the original reports it in duplicate_payment_ids.
func (a *Adapter) duplicateCapture(ctx context.Context, tx pgx.Tx, o *object, at time.Time) error {
	if o.Scenario != "22" || o.Data.ProviderDuplicate || len(o.Data.Duplicates) == 0 {
		return nil
	}
	id := o.Data.Duplicates[0]
	if existing, err := lockByID(ctx, tx, o.TenantID, o.Environment, id); err != nil || existing != nil {
		return err
	}
	d := &object{ID: id, TenantID: o.TenantID, Environment: o.Environment, ConnectionID: o.ConnectionID, Kind: "payment",
		Reference: o.Reference + "~dup", Amount: o.Amount, Currency: o.Currency, Scenario: o.Scenario, VisibleAt: at,
		CreatedAt: at, UpdatedAt: at}
	d.Data = objData{AttemptID: o.Data.AttemptID, Method: o.Data.Method, Flow: o.Data.Flow, CaptureMethod: o.Data.CaptureMethod,
		VPAMasked: o.Data.VPAMasked, CardBrand: o.Data.CardBrand, CardLast4: o.Data.CardLast4, Bank: o.Data.Bank,
		Wallet: o.Data.Wallet, ProviderDuplicate: true}
	d.succeed(at)
	return insertObject(ctx, tx, d)
}

// Capture implements sdk.Capturer.
func (a *Adapter) Capture(ctx context.Context, conn sdk.Connection, req sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	return a.modify(ctx, conn, req.Payment, func(o *object, now time.Time) error {
		if o.State == string(sdk.AttemptSucceeded) {
			return nil // already captured: idempotent
		}
		if o.State != string(sdk.AttemptAuthorized) {
			return notProcessed(400, "not_authorized", 0, "sandbox: payment is not authorized")
		}
		if o.Data.CaptureBefore != nil && now.After(*o.Data.CaptureBefore) {
			return notProcessed(400, "authorization_expired", 0, "sandbox: the authorization expired")
		}
		amt := req.Amount.Amount
		if amt <= 0 {
			amt = o.Data.Authorized - o.Data.Captured
		}
		if amt > o.Data.Authorized-o.Data.Captured {
			return notProcessed(400, "amount_exceeds_authorized", 0, "sandbox: capture exceeds the authorized amount")
		}
		o.Data.Captured += amt
		o.Data.Fee = o.Data.Captured * 2 / 100
		o.Data.Tax = o.Data.Fee * 18 / 100
		o.State, o.ResolveAt, o.ResolveTo = string(sdk.AttemptSucceeded), nil, ""
		return nil
	})
}

// Void implements sdk.Voider.
func (a *Adapter) Void(ctx context.Context, conn sdk.Connection, req sdk.VoidRequest) (sdk.PaymentObservation, error) {
	return a.modify(ctx, conn, req.Payment, func(o *object, _ time.Time) error {
		switch o.State {
		case string(sdk.AttemptCancelled):
			return nil
		case string(sdk.AttemptAuthorized):
			o.State, o.ResolveAt, o.ResolveTo = string(sdk.AttemptCancelled), nil, ""
			o.Data.FailureCode, o.Data.FailureMessage = string(sdk.FailCancelled), failureMessages[sdk.FailCancelled]
			return nil
		}
		return notProcessed(400, "not_authorized", 0, "sandbox: only authorized payments can be voided")
	})
}

// CancelPending implements sdk.Canceller: closes a payment still awaiting the customer.
// A payment that already completed is returned unchanged (the core then applies it).
func (a *Adapter) CancelPending(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return a.modify(ctx, conn, ref, func(o *object, _ time.Time) error {
		switch sdk.AttemptState(o.State) {
		case sdk.AttemptRequiresAction, sdk.AttemptProcessing:
			if o.Scenario == "12" {
				return nil
			}
			o.State, o.ResolveAt, o.ResolveTo, o.Data.NextAction = string(sdk.AttemptCancelled), nil, "", nil
			o.Data.FailureCode, o.Data.FailureMessage = string(sdk.FailCancelled), failureMessages[sdk.FailCancelled]
		}
		return nil
	})
}

// resolve applies scheduled transitions that are due at sandbox time now, emitting their
// webhooks. Chained schedules (late success, reversal) resolve in order.
func (a *Adapter) resolve(ctx context.Context, tx pgx.Tx, o *object, prof Profile, now time.Time) error {
	changed := false
	for i := 0; i < 4 && o.ResolveAt != nil && !now.Before(*o.ResolveAt); i++ {
		at, to, f := *o.ResolveAt, o.ResolveTo, sdk.FailureCode(o.Data.ResolveFailure)
		o.ResolveAt, o.ResolveTo, o.Data.ResolveFailure = nil, "", ""
		switch o.Kind {
		case "payment":
			switch sdk.AttemptState(to) {
			case sdk.AttemptSucceeded:
				o.succeed(at)
				if err := a.duplicateCapture(ctx, tx, o, at); err != nil {
					return err
				}
			case sdk.AttemptExpired:
				o.State, o.Data.FailureCode, o.Data.FailureMessage = to, string(sdk.FailExpired), failureMessages[sdk.FailExpired]
			default:
				if f == "" {
					f = sdk.FailProcessingError
				}
				o.fail(f)
			}
		case "refund":
			a.resolveRefund(o, to, f, at)
		case "mandate":
			o.State = to
			if to == string(sdk.MandateFailed) && f != "" {
				o.Data.FailureCode = string(f)
			}
			o.Data.NextAction = nil
		case "dispute":
			o.State = to
		}
		o.UpdatedAt = at
		if err := a.emit(ctx, tx, o, prof, at); err != nil {
			return err
		}
		changed = true
	}
	if changed {
		return updateObject(ctx, tx, o, now)
	}
	return nil
}
