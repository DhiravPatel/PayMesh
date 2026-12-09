package payments

import (
	"context"
	"errors"
	"fmt"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/failover"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/tracing"
)

// maxHops bounds failover attempts sent within one request.
const maxHops = 8

// send dispatches an initialized attempt and follows failovers. The provider call is never
// abandoned because the API client went away (the context is detached, bounded by
// deadlines).
func (e *Engine) send(ctx context.Context, s db.Scope, attemptID string) error {
	ctx = context.WithoutCancel(ctx)
	for hops := 0; attemptID != "" && hops < maxHops; hops++ {
		next, err := e.sendOnce(ctx, s, attemptID)
		if err != nil {
			return err
		}
		attemptID = next
	}
	return nil
}

// dispatchJob is the payload of the attempt.dispatch job (failovers decided off the request path).
type dispatchJob struct {
	AttemptID string `json:"attempt_id"`
}

// mandateRef reads the mandate an execution debits.
func mandateRef(ctx context.Context, tx db.Tx, s db.Scope, id string) (sdk.MandateRef, error) {
	var r sdk.MandateRef
	var method string
	err := tx.QueryRow(ctx, `SELECT id, provider_reference, coalesce(provider_mandate_id,''), coalesce(provider_customer_id,''), method_type
		FROM mandates WHERE id=$1 AND tenant_id=$2`, id, s.TenantID).
		Scan(&r.MandateID, &r.ProviderReference, &r.ProviderMandateID, &r.ProviderCustomerID, &method)
	r.Method = sdk.MethodType(method)
	return r, err
}

type prepared struct {
	method   sdk.MethodType
	conn     *registry.Conn
	op       *Operation
	create   *sdk.CreatePaymentRequest
	execute  *sdk.ExecuteMandateRequest
	deadline time.Duration
}

var errMandateStopped = errors.New("the mandate is not active any more")

// prepare marks the operation sent and builds the provider request from stored state.
func (e *Engine) prepare(ctx context.Context, tx db.Tx, t *tenant.Tenant, p *Payment, a *Attempt, op *Operation) (*prepared, error) {
	conn, err := e.Registry.Get(ctx, p.Scope(), a.ConnectionID)
	if err != nil {
		return nil, fmt.Errorf("connection %s: %w", a.ConnectionID, err)
	}
	if conn.Adapter == nil {
		return nil, fmt.Errorf("adapter %q is not available", conn.AdapterCode)
	}
	d, err := e.details(ctx, tx, p)
	if err != nil {
		return nil, err
	}
	pr := &prepared{conn: conn, op: op, deadline: e.CreateDeadline, method: a.MethodType}
	if m := conn.Adapter.Manifest; m != nil {
		pr.deadline = m.Deadline("create_payment", pr.deadline)
	}
	now := e.now()
	if p.MandateRole == "execution" {
		// A review can take a day, and the customer or merchant may have stopped the mandate meanwhile.
		var usable bool
		if err := tx.QueryRow(ctx, `SELECT status='active' AND revoke_requested_at IS NULL FROM mandates WHERE id=$1 AND tenant_id=$2 FOR SHARE`,
			p.MandateID, p.TenantID).Scan(&usable); err != nil {
			return nil, err
		}
		if !usable {
			return nil, errMandateStopped
		}
		ref, err := mandateRef(ctx, tx, p.Scope(), p.MandateID)
		if err != nil {
			return nil, err
		}
		pr.execute = &sdk.ExecuteMandateRequest{OperationID: op.ID, AttemptID: a.ID, ProviderReference: a.ProviderReference,
			IdempotencyKey: op.IdempotencyKey, Mandate: ref, Amount: sdk.Money{Amount: p.Amount, Currency: p.Currency},
			DebitAt: now, Deadline: now.Add(pr.deadline), Description: p.Description}
		cu, err := e.Customers.Get(ctx, tx, p.Scope(), p.CustomerID)
		if err != nil {
			return nil, err
		}
		pr.execute.Customer = &sdk.Customer{ID: cu.ID, Name: cu.Name, Email: cu.Email, Phone: cu.Phone}
		if !d.DebitAt.IsZero() && d.DebitAt.After(now) {
			pr.execute.DebitAt = d.DebitAt
		}
		return pr, nil
	}
	method := *p.Method
	if method.UPI != nil {
		u := *method.UPI
		u.VPA = d.VPA
		method.UPI = &u
	}
	req := &sdk.CreatePaymentRequest{OperationID: op.ID, AttemptID: a.ID, ProviderReference: a.ProviderReference,
		IdempotencyKey: op.IdempotencyKey, Amount: sdk.Money{Amount: p.Amount, Currency: p.Currency}, Method: method,
		CaptureMethod: p.CaptureMethod, Customer: d.Customer, Description: p.Description,
		ReturnURL: e.BaseURL + "/checkout/return/" + a.ID + "/done", NotifyURL: e.Registry.NotifyURL(conn), ExpiresAt: p.ExpiresAt,
		BrowserInfo: d.BrowserInfo, Deadline: now.Add(pr.deadline), Scenario: p.Metadata["paymesh_sandbox_scenario"],
		RequestThreeDS: a.ThreeDSRequested, SetupFutureUsage: p.SetupFutureUsage, StatementDescriptor: p.StatementDescriptor,
		BillingAddress: (*sdk.Address)(d.Billing), ShippingAddress: (*sdk.Address)(d.Shipping)}
	if req.Customer == nil && p.SetupFutureUsage != "" {
		req.Customer = &sdk.Customer{} // gets its id below: providers file saved methods under it
	}
	if req.Customer != nil && p.CustomerID != "" {
		cu := *req.Customer
		cu.ID = p.CustomerID
		req.Customer = &cu
	}
	if p.TokenID != "" {
		tok, err := e.Customers.ResolveToken(ctx, tx, p.Scope(), p.TokenID)
		if err != nil {
			return nil, fmt.Errorf("saved method: %w", err)
		}
		if tok.Portable || tok.ConnectionID == conn.ID {
			req.SavedMethodToken, req.OffSession = tok.Token, d.OffSession
		}
		if tok.ConnectionID == conn.ID {
			req.ProviderCustomerID = tok.ProviderCustomerID
		}
	} else if p.SetupFutureUsage != "" && p.CustomerID != "" {
		if req.ProviderCustomerID, err = e.Customers.ProviderCustomer(ctx, tx, p.Scope(), p.CustomerID, conn.ID); err != nil {
			return nil, err
		}
	}
	if d.Mandate != nil && p.MandateRole == "setup" {
		req.MandateSetup = &sdk.MandateSetup{MandateID: p.MandateID, AmountRule: d.Mandate.AmountRule,
			MaxAmount: sdk.Money{Amount: d.Mandate.MaxAmount, Currency: p.Currency}, Frequency: d.Mandate.Frequency,
			StartAt: d.Mandate.StartAt, EndAt: d.Mandate.EndAt}
	}
	if len(t.Settings.MetadataForwardKeys) > 0 {
		req.Metadata = map[string]string{}
		for _, k := range t.Settings.MetadataForwardKeys {
			if v, ok := p.Metadata[k]; ok {
				req.Metadata[k] = v
			}
		}
	}
	pr.create = req
	return pr, nil
}

// call performs the provider call.
func (e *Engine) call(ctx context.Context, pr *prepared) (obs sdk.PaymentObservation, _ time.Duration, err error) {
	op, attemptID := "create_payment", ""
	if pr.execute != nil {
		op, attemptID = "execute_mandate", pr.execute.AttemptID
	} else if pr.create != nil {
		attemptID = pr.create.AttemptID
	}
	ctx, call := startAdapterCall(ctx, pr.conn, op, tracing.String(tracing.AttrAttemptID, attemptID))
	defer func() {
		if span := call.span; span != nil {
			span.SetAttr(tracing.String(tracing.AttrAttemptState, string(obs.State)))
			if obs.Failure != nil {
				span.SetAttr(tracing.String(tracing.AttrFailureCode, string(obs.Failure.Code)))
			}
		}
		call.end(err)
	}()
	cctx, cancel := context.WithTimeout(ctx, pr.deadline)
	defer cancel()
	sc := e.Registry.SDKConn(pr.conn)
	start := time.Now()
	if pr.execute != nil {
		mp, ok := sdk.Optional[sdk.MandateProvider](pr.conn.Adapter.Provider)
		if !ok {
			return obs, 0, &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo}
		}
		obs, err = mp.ExecuteMandate(cctx, sc, *pr.execute)
	} else {
		obs, err = pr.conn.Adapter.Provider.CreatePayment(cctx, sc, *pr.create)
	}
	if obs.Source == "" {
		obs.Source = sdk.SourceSyncResponse
	}
	return obs, time.Since(start), err
}

// sendOnce sends one attempt; it returns the next attempt to send after a failover.
//
// Before a second or later attempt is sent, the provider pages of the declined ones are closed, so
// that the customer cannot pay both. An attempt whose payment was paid or ended meanwhile is not
// sent at all.
func (e *Engine) sendOnce(ctx context.Context, s db.Scope, attemptID string) (string, error) {
	return e.sendAttempt(ctx, s, attemptID, false)
}

func (e *Engine) sendAttempt(ctx context.Context, s db.Scope, attemptID string, closed bool) (string, error) {
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		return "", err
	}
	var pr *prepared
	var prepFailed bool
	var nextAfterFailure, closeFirst string
	err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		a, err := loadAttempt(ctx, tx, s, attemptID)
		if err != nil {
			return err
		}
		p, err := loadPayment(ctx, tx, s, a.PaymentID, true)
		if err != nil {
			return err
		}
		if a, err = loadAttempt(ctx, tx, s, attemptID); err != nil { // re-read under the payment lock
			return err
		}
		if a.Status != sdk.AttemptInitialized {
			return nil // already sent, or recovered as unknown
		}
		op, err := latestOp(ctx, tx, s, a.ID, opPaymentCreate, opMandateExecute)
		if err != nil || op == nil || op.Status != opPending {
			return err
		}
		if a.Sequence > 1 && !closed && !settledPayment(p) {
			closeFirst = p.ID
			return nil
		}
		if settledPayment(p) {
			e.Log.Info("attempt not sent: its payment is settled", "payment_id", p.ID, "attempt_id", a.ID, "status", p.Status)
			if err := finishOp(ctx, tx, op, opFailed, sdk.ReachNo, "payment already settled", nil, e.now()); err != nil {
				return err
			}
			atts, err := loadAttempts(ctx, tx, s, p.ID)
			if err != nil {
				return err
			}
			_, err = e.apply(ctx, tx, t, p, atts, find(atts, a.ID), applyInput{Source: sdk.SourceSyncResponse,
				Res: failover.Result{State: sdk.AttemptFailed, Reach: sdk.ReachNo,
					Failure: sdk.NewFailure(sdk.FailCancelled, "", "not sent: the payment was already settled")}})
			return err
		}
		prep, err := e.prepare(ctx, tx, t, p, a, op)
		if err != nil {
			// Cannot build the request (adapter gone, token gone): the attempt fails before
			// sending (A2) and the failover procedure decides.
			e.Log.Error("attempt cannot be prepared", "attempt_id", a.ID, "error", err)
			res := failover.Result{State: sdk.AttemptFailed, Reach: sdk.ReachNo,
				Failure: sdk.NewFailure(sdk.FailProviderConfiguration, "", "the provider connection is not usable")}
			if errors.Is(err, errMandateStopped) {
				res.Failure = sdk.NewFailure(sdk.FailCancelled, "", err.Error())
			}
			if ferr := finishOp(ctx, tx, op, opFailed, sdk.ReachNo, err.Error(), nil, e.now()); ferr != nil {
				return ferr
			}
			atts, lerr := loadAttempts(ctx, tx, s, p.ID)
			if lerr != nil {
				return lerr
			}
			out, aerr := e.apply(ctx, tx, t, p, atts, find(atts, a.ID), applyInput{Res: res, Source: sdk.SourceSyncResponse})
			if aerr != nil {
				return aerr
			}
			prepFailed, nextAfterFailure = true, out.NewAttempt
			return nil
		}
		now := e.now()
		if err := markSent(ctx, tx, op, now); err != nil {
			return err
		}
		a.Status, a.RequestSentAt, a.ReachedProvider = sdk.AttemptRequestSent, &now, sdk.ReachMaybe
		scheduleCheck(a, now, true) // recovery net if we crash during the call
		// Never ask about a request still in flight: the first check is after its deadline.
		if first := now.Add(prep.deadline + 5*time.Second); a.NextStatusCheckAt != nil && a.NextStatusCheckAt.Before(first) {
			a.NextStatusCheckAt = &first
		}
		if err := saveAttempt(ctx, tx, a); err != nil {
			return err
		}
		pr = prep
		return nil
	})
	if err != nil {
		return "", err
	}
	if closeFirst != "" {
		if err := e.CloseDeclined(ctx, s, closeFirst); err != nil {
			e.Log.Warn("earlier attempts not closed at the provider", "payment_id", closeFirst, "error", err)
		}
		return e.sendAttempt(ctx, s, attemptID, true)
	}
	if prepFailed { // the failover procedure already ran
		return nextAfterFailure, nil
	}
	if pr == nil {
		return "", nil
	}
	retries := 0
	for {
		obs, latency, callErr := e.call(ctx, pr)
		res := failover.Classify(obs, callErr)
		if retries > 0 { // the loop only resends after an uncertain send
			res = failover.AfterUncertainSend(res)
		}
		var out applyOutcome
		err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
			a, err := loadAttempt(ctx, tx, s, attemptID)
			if err != nil {
				return err
			}
			p, err := loadPayment(ctx, tx, s, a.PaymentID, true)
			if err != nil {
				return err
			}
			atts, err := loadAttempts(ctx, tx, s, p.ID)
			if err != nil {
				return err
			}
			op, err := loadOp(ctx, tx, s, pr.op.ID)
			if err != nil {
				return err
			}
			if out, err = e.apply(ctx, tx, t, p, atts, find(atts, attemptID), applyInput{Obs: obs, Res: res,
				Source: sdk.SourceSyncResponse, SameOpRetries: retries, Latency: latency}); err != nil {
				return err
			}
			if out.RetryAfter > 0 {
				return finishOp(ctx, tx, op, opSent, sdk.ReachMaybe, errString(callErr), opResult{ErrorClass: errClass(callErr)}, e.now())
			}
			status := opSucceeded
			switch res.State {
			case sdk.AttemptUnknown:
				status = opUnknown
			case sdk.AttemptFailed:
				status = opFailed
			}
			reach := res.Reach
			if callErr == nil {
				reach = sdk.ReachYes
			}
			fc := ""
			if res.Failure != nil {
				fc = string(res.Failure.Code)
			}
			return finishOp(ctx, tx, op, status, reach, errString(callErr), opResult{State: string(res.State), FailureCode: fc,
				ProviderPaymentID: obs.ProviderPaymentID, ErrorClass: errClass(callErr), LatencyMS: latency.Milliseconds()}, e.now())
		})
		if err != nil {
			return "", err
		}
		a := &Attempt{ConnectionID: pr.conn.ID, MethodType: pr.method}
		if res.Err != nil || res.State == sdk.AttemptFailed || res.State == sdk.AttemptSucceeded || res.State == sdk.AttemptAuthorized {
			e.recordHealth(a, res, latency)
		}
		e.noteCredentials(ctx, s, pr.conn, callErr)
		if out.RetryAfter > 0 {
			retries++
			select {
			case <-time.After(out.RetryAfter):
			case <-ctx.Done():
				return "", ctx.Err()
			}
			err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
				op, err := loadOp(ctx, tx, s, pr.op.ID)
				if err != nil {
					return err
				}
				return markSent(ctx, tx, op, e.now())
			})
			if err != nil {
				return "", err
			}
			continue
		}
		return out.NewAttempt, nil
	}
}

// noteCredentials passes on what a provider call said about the connection's credentials. Calls
// that change nothing (the normal case) cost no query. It is outside the payment's transaction:
// a failure here must not touch the payment.
func (e *Engine) noteCredentials(ctx context.Context, s db.Scope, c *registry.Conn, callErr error) {
	refused := callErr != nil && sdk.AsAdapterError(callErr).Class == sdk.ErrAuthentication
	if e.Credentials == nil || (refused && c.CredentialsStatus == "invalid") || (!refused && (callErr != nil || c.CredentialsStatus != "invalid")) {
		return
	}
	if err := e.Credentials(context.WithoutCancel(ctx), s, c.ID, !refused); err != nil {
		e.Log.Warn("recording the credentials status failed", "connection_id", c.ID, "error", err)
	}
}

func find(atts []*Attempt, id string) *Attempt {
	for _, a := range atts {
		if a.ID == id {
			return a
		}
	}
	return nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func errClass(err error) string {
	if err == nil {
		return ""
	}
	return sdk.AsAdapterError(err).Class.String()
}

// SendAttempt dispatches an initialized attempt (job handler for failovers decided by the
// worker).
func (e *Engine) SendAttempt(ctx context.Context, s db.Scope, attemptID string) error {
	err := e.send(ctx, s, attemptID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}
