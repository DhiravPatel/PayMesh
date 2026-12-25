package subscriptions

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// Job kinds.
const (
	JobSweep        = "subscriptions.sweep" // cron: subscriptions with something due
	JobBill         = "subscription.bill"
	JobRevoke       = "subscription.revoke_mandate"
	JobStuck        = "subscriptions.give_up" // cron: payments whose result nobody reports
	JobClosePayment = "subscription.close_payment"
)

const (
	sendLease   = 5 * time.Minute // after it, a debit that was being sent is looked at again
	mandateWait = time.Hour       // between looks at a mandate that takes no debits right now
	maxDebits   = 20              // per charge, with manual retries
)

// codeUncertain is the failure_code of a charge whose last debit has no known result.
const codeUncertain = "outcome_uncertain"

// finalCodes are failures that trying again does not change.
var finalCodes = map[string]bool{string(sdk.FailExpiredCard): true, string(sdk.FailAuthenticationRequired): true,
	string(sdk.FailUPIVPAInvalid): true, string(sdk.FailRiskRejectedByProvider): true, string(sdk.FailRiskBlocked): true,
	string(sdk.FailAmountLimitExceeded): true, string(sdk.FailCancelled): true}

// Register installs the billing jobs.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobSweep, time.Minute, func(ctx context.Context, _ *jobs.Job) error { return s.Sweep(ctx) })
	r.Every(jobs.Cron{Kind: JobSweep, Interval: 15 * time.Second})
	r.Handle(JobStuck, time.Minute, func(ctx context.Context, _ *jobs.Job) error { return s.GiveUp(ctx) })
	r.Every(jobs.Cron{Kind: JobStuck, Interval: time.Hour})
	r.Handle(JobClosePayment, 90*time.Second, func(ctx context.Context, j *jobs.Job) error {
		return scoped(j, "payment_id", func(sc db.Scope, id string) error {
			_, err := s.Engine.Cancel(ctx, sc, id, "abandoned")
			if ae, ok := apierr.As(err); ok && ae.Status() < http.StatusInternalServerError {
				return nil // it cannot be cancelled any more
			}
			return err
		})
	})
	r.Handle(JobBill, 90*time.Second, func(ctx context.Context, j *jobs.Job) error {
		return scoped(j, "subscription_id", func(sc db.Scope, id string) error { return s.Bill(ctx, sc, id) })
	})
	r.Handle(JobRevoke, 90*time.Second, func(ctx context.Context, j *jobs.Job) error {
		return scoped(j, "mandate_id", func(sc db.Scope, id string) error { return s.revoke(ctx, sc, id) })
	})
}

func scoped(j *jobs.Job, field string, fn func(sc db.Scope, id string) error) error {
	sc, ok := j.Scope()
	var m map[string]string
	if err := j.Decode(&m); err != nil || !ok || m[field] == "" {
		return &jobs.Permanent{Err: fmt.Errorf("%s job without tenant scope or %s", j.Kind, field)}
	}
	return fn(sc, m[field])
}

// Sweep queues a billing job for every subscription with something due. It looks at a claimed
// subscription again after sendLease, in case its job was lost.
func (s *Service) Sweep(ctx context.Context) error {
	if err := s.repairMRR(ctx); err != nil { // never in the way of billing
		s.Log.Error("subscriptions with a stale MRR could not be saved", "error", err)
	}
	for {
		n := 0
		err := s.DB.System(ctx, func(tx db.Tx) error {
			now := s.now()
			rows, err := tx.Query(ctx, `UPDATE subscriptions SET next_run_at = $2 WHERE id IN (SELECT id FROM subscriptions
				WHERE next_run_at <= $1 AND EXISTS (SELECT 1 FROM tenants t WHERE t.id = subscriptions.tenant_id AND t.status = 'active') ORDER BY next_run_at LIMIT 500 FOR UPDATE SKIP LOCKED) RETURNING id, tenant_id, environment`, now, now.Add(sendLease))
			if err != nil {
				return err
			}
			var specs []jobs.Spec
			for rows.Next() {
				var id string
				j := jobs.Spec{Kind: JobBill, MaxAttempts: 3}
				if err := rows.Scan(&id, &j.TenantID, &j.Environment); err != nil {
					rows.Close()
					return err
				}
				j.Payload, j.UniqueKey = map[string]string{"subscription_id": id}, JobBill+":"+id
				specs = append(specs, j)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, j := range specs {
				if err := jobs.Enqueue(ctx, tx, j); err != nil {
					return err
				}
			}
			n = len(specs)
			return nil
		})
		if err != nil || n < 500 {
			return err
		}
	}
}

// debit is a subscription_debits row to send.
type debit struct {
	orderID, mandateID string
	subID, chargeID    string
	planName           string
	amount             int64
	plan               []payments.PlanItem // the subscription's split plan
	find               bool                // only look for the payment: the subscription takes no new debits
}

// Bill does what is due for a subscription: retries, the next period, its end.
func (s *Service) Bill(ctx context.Context, sc db.Scope, id string) error {
	err := s.bill(ctx, sc, id, false)
	if errors.Is(err, db.ErrNotFound) {
		return nil
	}
	return err
}

// locked runs fn with the subscription and its mandate locked.
func (s *Service) locked(ctx context.Context, sc db.Scope, id string, fn func(tx db.Tx, x *sub, m *payments.Mandate) error) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		x, err := readSub(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		m, _, err := s.Engine.LockMandate(ctx, tx, sc, x.MandateID)
		if err != nil {
			return err
		}
		if x, err = lockSub(ctx, tx, sc, id); err != nil {
			return err
		}
		return fn(tx, x, m)
	})
}

func debitable(m *payments.Mandate, now time.Time) bool {
	return m.Status == sdk.MandateActive && m.RevokeRequestedAt == nil && (m.StartAt == nil || !now.Before(*m.StartAt))
}

// bill is Bill. With force, the next retry or period is billed now, whatever its date (test mode).
func (s *Service) bill(ctx context.Context, sc db.Scope, id string, force bool) error {
	var send []debit
	due := s.now()
	if force {
		due = due.Add(366 * day)
	}
	if err := s.closeCustomerPages(ctx, sc, id, "", due); err != nil {
		return err
	}
	err := s.locked(ctx, sc, id, func(tx db.Tx, x *sub, m *payments.Mandate) error {
		now := s.now()
		if !x.ended() {
			cu, err := s.Engine.Customers.Get(ctx, tx, sc, x.CustomerID)
			if err != nil && !errors.Is(err, customers.ErrNotFound) {
				return err
			}
			if cu == nil || cu.Anonymised {
				return s.end(ctx, tx, x, StatusCancelled, "customer_deleted")
			}
		}
		if x.PendingMandateID != "" && x.PendingUntil != nil && !now.Before(*x.PendingUntil) {
			// Not approved in time: the subscription stays on its mandate, or ends when that is gone.
			if err := s.dropPending(ctx, tx, x); err != nil {
				return err
			}
			if x.ended() {
				return nil
			}
		}
		switch x.Status {
		case StatusIncomplete:
			if !now.Before(x.CreatedAt.Add(approvalWindow)) {
				return s.end(ctx, tx, x, StatusCancelled, "not_approved")
			}
			return s.save(ctx, tx, x)
		case StatusPaused:
			if x.CancelAtPeriodEnd && x.NextBillingAt != nil && !now.Before(*x.NextBillingAt) {
				return s.end(ctx, tx, x, StatusCancelled, x.CancelReason)
			}
			return s.save(ctx, tx, x)
		}
		late := false
		if !force {
			var err error
			if late, err = s.dropOverdue(ctx, tx, x); err != nil {
				return err
			}
		}
		usable, waiting := debitable(m, now), false
		due, err := charges(ctx, tx, x, `next_attempt_at IS NOT NULL`)
		if err != nil {
			return err
		}
		for _, c := range due {
			if c.nextAttempt.After(now) && (!force || c.Status != ChargeRetrying) {
				continue
			}
			if c.Status == ChargeRetrying && x.Status == StatusUnpaid {
				continue // nothing is debited until the unpaid charge is settled
			}
			switch {
			case c.Status == ChargeProcessing: // sent or not: the last send did not finish
				t := now.Add(sendLease)
				if !usable {
					t = now.Add(mandateWait)
				}
				c.nextAttempt = &t
				if err := saveCharge(ctx, tx, sc, c); err != nil {
					return err
				}
				send = append(send, x.debit(c, !usable || x.ended()))
			case c.Status == ChargeRetrying && !usable:
				t := now.Add(mandateWait)
				c.nextAttempt = &t
				if err := saveCharge(ctx, tx, sc, c); err != nil {
					return err
				}
			case c.Status == ChargeRetrying:
				if paying, _, err := customerPayment(ctx, tx, sc, c.ID); err != nil {
					return err
				} else if paying != "" {
					t := now.Add(customerWait)
					c.nextAttempt = &t
					if err := saveCharge(ctx, tx, sc, c); err != nil {
						return err
					}
					waiting = true
					continue
				}
				if err := s.newDebit(ctx, tx, x, c); err != nil {
					return err
				}
				send = append(send, x.debit(c, false))
			}
		}
		if late {
			return s.settle(ctx, tx, x)
		}
		next := x.billing() && x.NextBillingAt != nil
		if next && ((force && len(send) == 0 && !waiting) || !now.Before(*x.NextBillingAt)) {
			switch {
			case x.CancelAtPeriodEnd && x.PendingAmount > 0 && usable:
				// A prorated plan change is owed: it is taken before the subscription ends (see settle).
				c, err := s.closingCharge(ctx, tx, x)
				if err != nil {
					return err
				}
				send = append(send, x.debit(c, false))
			case x.CancelAtPeriodEnd:
				return s.end(ctx, tx, x, StatusCancelled, x.CancelReason)
			case !usable:
				t := now.Add(mandateWait)
				x.hold = &t
			default:
				c, err := s.nextCharge(ctx, tx, x, now, force)
				if err != nil {
					return err
				}
				if c.Status != ChargePaid {
					send = append(send, x.debit(c, false))
				}
			}
		}
		return s.save(ctx, tx, x)
	})
	if err != nil {
		return err
	}
	for _, d := range send {
		err = errors.Join(err, s.send(ctx, sc, d))
	}
	return err
}

// dropOverdue gives up the retries of charges whose next period has begun (after an outage or a
// pause): the customer is never debited for two periods at once. They can still be paid or retried.
func (s *Service) dropOverdue(ctx context.Context, tx db.Tx, x *sub) (bool, error) {
	if x.ended() || x.NextBillingAt == nil || s.now().Before(*x.NextBillingAt) {
		return false, nil
	}
	list, err := charges(ctx, tx, x, `status = 'retrying'`)
	if err != nil {
		return false, err
	}
	for _, c := range list {
		c.Status, c.nextAttempt = ChargeUnpaid, nil
		if err := saveCharge(ctx, tx, x.scope(), c); err != nil {
			return false, err
		}
	}
	return len(list) > 0, nil
}

// GiveUp ends the wait for payments that PayMesh cannot find out about any more (the provider never
// answered for a week): their charge becomes unpaid with an uncertain outcome, for the merchant to settle.
func (s *Service) GiveUp(ctx context.Context) error {
	type stuck struct {
		sc                db.Scope
		charge, paymentID string
	}
	var list []stuck
	if err := s.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT c.tenant_id, c.environment, c.id, p.id FROM subscription_charges c
			LEFT JOIN checkout_sessions cs ON cs.subscription_charge_id = c.id AND cs.tenant_id = c.tenant_id AND c.status <> 'processing'
			JOIN payments p ON p.tenant_id = c.tenant_id AND p.id = CASE WHEN c.status = 'processing' THEN c.payment_id ELSE cs.payment_id END
			JOIN payment_attempts a ON a.id = p.current_attempt_id AND a.tenant_id = p.tenant_id
			WHERE c.status IN ('processing','retrying','unpaid') AND coalesce(c.failure_code,'') <> $1 AND a.manual_review
			AND p.outcome_uncertain AND p.status NOT IN ('succeeded','failed','cancelled','expired') LIMIT 500`, codeUncertain)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x stuck
			if err := rows.Scan(&x.sc.TenantID, &x.sc.Environment, &x.charge, &x.paymentID); err != nil {
				return err
			}
			list = append(list, x)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	for _, x := range list {
		if err := s.DB.Tenant(ctx, x.sc, func(tx db.Tx) error {
			c, err := readCharge(ctx, tx, x.sc, x.charge)
			if err != nil {
				return err
			}
			sub, err := lockSub(ctx, tx, x.sc, c.SubscriptionID)
			if err != nil {
				return err
			}
			if c, err = readCharge(ctx, tx, x.sc, x.charge); err != nil || c.Status == ChargePaid || c.Status == ChargeVoid || c.FailureCode == codeUncertain {
				return err
			}
			if c.Status == ChargeProcessing {
				if err := setDebit(ctx, tx, x.sc, orderID(c), "uncertain", x.paymentID); err != nil {
					return err
				}
			}
			c.PaymentID = x.paymentID
			return s.fail(ctx, tx, sub, c, codeUncertain, "the provider did not report the result of the payment", true)
		}); err != nil {
			return err
		}
	}
	return nil
}

// nextCharge creates the charge of the next period and its first debit. Periods that ended while
// nothing was billed (PayMesh was down, the bank paused the mandate) are left out: the customer
// is never debited for several periods at once.
func (s *Service) nextCharge(ctx context.Context, tx db.Tx, x *sub, now time.Time, force bool) (*Charge, error) {
	if !force {
		x.skip(now, false)
	}
	start := periodStart(*x.AnchorAt, x.Frequency, x.Timezone, x.NextPeriod)
	end := periodStart(*x.AnchorAt, x.Frequency, x.Timezone, x.NextPeriod+1)
	x.Cycles++
	x.NextPeriod++
	x.PeriodStart, x.PeriodEnd = &start, &end
	x.schedule()
	if err := x.loadCoupon(ctx, tx); err != nil {
		return nil, err
	}
	// The period is paid at the price after the discount: a prorated change credits no more than that.
	paidAt := x.Amount
	d := x.discount(x.Amount)
	lines, amount, carry := x.chargeLines(start, end)
	if d != nil {
		paidAt += d.Amount
		x.useCoupon()
	}
	x.PendingAmount, x.PendingLines, x.PeriodAmount, x.PeriodPlan, x.PeriodFrequency = carry, nil, &paidAt, x.PlanName, x.Frequency
	if carry < 0 {
		x.PendingLines = []Line{{Description: "Credit from an earlier payment", Amount: carry}}
	}
	c, err := scanCharge(tx.QueryRow(ctx, `INSERT INTO subscription_charges (id, tenant_id, environment, subscription_id, plan_id, cycle,
		period_start, period_end, amount, currency, status, lines) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'processing',$11) RETURNING `+chargeCols,
		ids.New(ids.SubscriptionCharge), x.TenantID, x.Environment, x.ID, x.PlanID, x.Cycles, start, end, amount, x.Currency, mustJSON(lines)))
	if err != nil {
		return nil, err
	}
	if amount == 0 { // a credit or a discount paid it
		now := stamp.At(s.now())
		c.Status, c.PaidAt = ChargePaid, &now
		if err := s.emitCharge(ctx, tx, x, c, "subscription_charge.paid"); err != nil {
			return nil, err
		}
		return c, s.settle(ctx, tx, x) // it can be the last
	}
	return c, s.newDebit(ctx, tx, x, c)
}

// closingCharge bills what a prorated plan change still owes when x is cancelled at the end of its
// period: the change was to be paid with the next payment, which never comes. x then has no next
// billing date and ends once the charge is settled.
func (s *Service) closingCharge(ctx context.Context, tx db.Tx, x *sub) (*Charge, error) {
	at := *x.NextBillingAt
	x.Cycles++
	lines, amount := x.PendingLines, x.PendingAmount
	x.PendingAmount, x.PendingLines, x.NextBillingAt = 0, nil, nil
	c, err := scanCharge(tx.QueryRow(ctx, `INSERT INTO subscription_charges (id, tenant_id, environment, subscription_id, plan_id, cycle,
		period_start, period_end, amount, currency, status, lines) VALUES ($1,$2,$3,$4,$5,$6,$7,$7,$8,$9,'processing',$10) RETURNING `+chargeCols,
		ids.New(ids.SubscriptionCharge), x.TenantID, x.Environment, x.ID, x.PlanID, x.Cycles, at, amount, x.Currency, mustJSON(lines)))
	if err != nil {
		return nil, err
	}
	return c, s.newDebit(ctx, tx, x, c)
}

// closing reports whether x was cancelled at the end of its period and only waits for its closing charge.
func (x *sub) closing() bool {
	return x.CancelAtPeriodEnd && x.NextBillingAt == nil && x.billing()
}

// newDebit writes the next debit of a charge; send sends it after the transaction.
func (s *Service) newDebit(ctx context.Context, tx db.Tx, x *sub, c *Charge) error {
	t := s.now().Add(sendLease)
	c.Status, c.nextAttempt = ChargeProcessing, &t
	c.Attempts++
	if _, err := tx.Exec(ctx, `INSERT INTO subscription_debits (tenant_id, environment, order_id, charge_id, attempt, status)
		VALUES ($1,$2,$3,$4,$5,'sending')`, x.TenantID, x.Environment, orderID(c), c.ID, c.Attempts); err != nil {
		return err
	}
	return saveCharge(ctx, tx, x.scope(), c)
}

// orderID is the order id of the charge's current debit.
func orderID(c *Charge) string { return fmt.Sprintf("%s-%d", c.ID, c.Attempts) }

func (x *sub) debit(c *Charge, find bool) debit {
	return debit{orderID: orderID(c), mandateID: x.MandateID, subID: x.ID, chargeID: c.ID, planName: x.PlanName, amount: c.Amount, plan: x.TransferPlan, find: find}
}

// send creates the payment of a debit, or finds the one an earlier send created: the order id is
// used once. The payment's state reaches the charge through onDebit.
func (s *Service) send(ctx context.Context, sc db.Scope, d debit) error {
	var sendErr error
	if !d.find {
		o, err := s.Engine.ExecuteMandate(ctx, sc, d.mandateID, payments.ExecuteParams{Amount: d.amount, OrderID: d.orderID, Description: shorten(d.planName),
			Metadata: map[string]string{"subscription_id": d.subID, "subscription_charge_id": d.chargeID}, OrderOnce: true,
			TransferPlan: d.plan, PlanChecked: true})
		if err == nil {
			return s.Engine.ReplayDebit(ctx, sc, o.ID)
		}
		sendErr = err
	}
	var paymentID string
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT payment_id FROM payment_order_ids WHERE tenant_id=$1 AND environment=$2 AND order_id=$3`,
			sc.TenantID, sc.Environment, d.orderID).Scan(&paymentID)
	})
	if err == nil {
		if !d.find {
			// The earlier send may have stopped after it created the payment.
			if _, rerr := s.Engine.ResumeCreate(ctx, sc, paymentID); rerr != nil {
				if ae, ok := apierr.As(rerr); !ok || ae.Status() >= http.StatusInternalServerError {
					return rerr
				}
			}
		}
		return s.Engine.ReplayDebit(ctx, sc, paymentID)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	// No payment was created, so no money moved.
	ae, ok := apierr.As(sendErr)
	if sendErr != nil && (!ok || ae.Status() >= 500 || ae.Status() == http.StatusTooManyRequests) {
		return sendErr // the billing job tries again
	}
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		x, err := lockSub(ctx, tx, sc, d.subID)
		if err != nil {
			return err
		}
		c, err := readCharge(ctx, tx, sc, d.chargeID)
		if err != nil || c.Status != ChargeProcessing || orderID(c) != d.orderID {
			return err
		}
		if !x.ended() && (sendErr == nil || ae.Code == "mandate_not_active") {
			t := s.now().Add(mandateWait) // the mandate changed in between: its own events decide
			c.nextAttempt = &t
			if err := saveCharge(ctx, tx, sc, c); err != nil {
				return err
			}
			return s.save(ctx, tx, x)
		}
		if err := setDebit(ctx, tx, sc, d.orderID, "failed", ""); err != nil {
			return err
		}
		if x.ended() {
			c.Status, c.nextAttempt = ChargeVoid, nil // never sent
			if err := saveCharge(ctx, tx, sc, c); err != nil {
				return err
			}
			return s.save(ctx, tx, x)
		}
		return s.fail(ctx, tx, x, c, ae.Code, ae.Message, false)
	})
}

func readCharge(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*Charge, error) {
	return scanCharge(tx.QueryRow(ctx, `SELECT `+chargeCols+` FROM subscription_charges WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
		id, sc.TenantID, sc.Environment))
}

func setDebit(ctx context.Context, tx db.Tx, sc db.Scope, orderID, status, paymentID string) error {
	_, err := tx.Exec(ctx, `UPDATE subscription_debits SET status=$4, payment_id=coalesce(NULLIF($5,''), payment_id)
		WHERE tenant_id=$1 AND environment=$2 AND order_id=$3`, sc.TenantID, sc.Environment, orderID, status, paymentID)
	return err
}

// onDebit is the payments.Engine DebitHook: it brings the charge in step with its payment. It is
// safe to call again with the same state.
func (s *Service) onDebit(ctx context.Context, tx db.Tx, p *payments.Payment) error {
	sc := p.Scope()
	var subID, chargeID string
	err := tx.QueryRow(ctx, `SELECT c.subscription_id, c.id FROM subscription_debits d JOIN subscription_charges c ON c.id = d.charge_id AND c.tenant_id = d.tenant_id
		WHERE d.tenant_id=$1 AND d.environment=$2 AND d.order_id=$3`, sc.TenantID, sc.Environment, p.OrderID).Scan(&subID, &chargeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // a debit the merchant started
	}
	if err != nil {
		return err
	}
	x, err := lockSub(ctx, tx, sc, subID)
	if err != nil {
		return err
	}
	if x.MandateID != p.MandateID {
		return nil
	}
	c, err := readCharge(ctx, tx, sc, chargeID)
	if err != nil {
		return err
	}
	status, code, msg := "sent", p.FailureCode, p.FailureMessage
	switch {
	case p.Status == sm.PaymentSucceeded:
		status = "succeeded"
	case p.Status.Terminal() && (p.ExpiredWithoutConfirmation || p.OutcomeUncertain):
		status, code, msg = "uncertain", codeUncertain, "the provider did not report the result of the debit"
	case p.Status.Terminal():
		status = "failed"
		if code == "" {
			code = string(p.Status)
		}
	}
	if err := setDebit(ctx, tx, sc, p.OrderID, status, p.ID); err != nil {
		return err
	}
	if status == "succeeded" {
		return s.paid(ctx, tx, x, c, p.ID)
	}
	if orderID(c) != p.OrderID || c.Status != ChargeProcessing {
		return nil // an older debit, or the charge is settled
	}
	c.PaymentID = p.ID
	if status == "sent" {
		c.nextAttempt = nil
		if err := saveCharge(ctx, tx, sc, c); err != nil {
			return err
		}
		return s.save(ctx, tx, x)
	}
	return s.fail(ctx, tx, x, c, code, msg, status == "uncertain")
}

// paid settles a charge with the money of a payment. A second payment for a paid charge can only
// come from a payment that was reported as failed first: the merchant is told to refund it.
func (s *Service) paid(ctx context.Context, tx db.Tx, x *sub, c *Charge, paymentID string) error {
	if c.Status == ChargePaid {
		if c.PaymentID == paymentID || c.DuplicatePaymentID == paymentID {
			return nil
		}
		s.Log.Warn("a second payment took money for a paid subscription charge", "charge_id", c.ID, "payment_id", c.PaymentID, "duplicate_payment_id", paymentID)
		c.DuplicatePaymentID = paymentID
		return s.emitCharge(ctx, tx, x, c, "subscription_charge.duplicate_payment")
	}
	now := stamp.At(s.now())
	c.Status, c.PaymentID, c.PaidAt, c.nextAttempt, c.FailureCode, c.FailureMessage = ChargePaid, paymentID, &now, nil, "", ""
	if err := s.emitCharge(ctx, tx, x, c, "subscription_charge.paid"); err != nil {
		return err
	}
	return s.settle(ctx, tx, x)
}

// fail records a failed debit and plans the next one. A debit with no known result is never
// repeated: it may still take the money.
func (s *Service) fail(ctx context.Context, tx db.Tx, x *sub, c *Charge, code, msg string, uncertain bool) error {
	now := s.now()
	c.Status, c.nextAttempt, c.FailureCode, c.FailureMessage = ChargeUnpaid, nil, code, msg
	if c.payToken == "" {
		c.payToken = ids.Random(payTokenLen)
	}
	delays := retryDelays(x.Frequency)
	stop := x.ended() || x.CancelAtPeriodEnd && x.CancelReason == reasonCustomer // they were told that nothing more is taken
	if !uncertain && !finalCodes[code] && !stop && c.Attempts <= len(delays) {
		t := now.Add(delays[c.Attempts-1])
		if x.BankCycles && closesCycle(t, x.Frequency) {
			if t = t.Add(-day); t.Before(now.Add(time.Hour)) {
				t = t.Add(2 * day)
			}
		}
		// A retry on or after the next billing date would compete with the next period's debit.
		if x.NextBillingAt == nil || !x.NextBillingAt.After(now) || t.Before(*x.NextBillingAt) {
			c.Status, c.nextAttempt = ChargeRetrying, &t
		}
	}
	if err := s.emitCharge(ctx, tx, x, c, "subscription_charge.failed"); err != nil {
		return err
	}
	if !x.ended() && !uncertain {
		if err := s.mailFailed(ctx, tx, x, c); err != nil {
			return err
		}
	}
	return s.settle(ctx, tx, x)
}

// settle derives the subscription's status from its charges.
func (s *Service) settle(ctx context.Context, tx db.Tx, x *sub) error {
	var open, unpaid, late int
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status IN ('processing','retrying')), count(*) FILTER (WHERE status = 'unpaid'),
		count(*) FILTER (WHERE status = 'retrying' OR (status = 'processing' AND attempts > 1))
		FROM subscription_charges WHERE subscription_id = $1 AND tenant_id = $2`, x.ID, x.TenantID).Scan(&open, &unpaid, &late); err != nil {
		return err
	}
	switch {
	case x.ended() || x.Status == StatusIncomplete:
		return s.save(ctx, tx, x)
	case x.TotalCycles != nil && x.Cycles >= *x.TotalCycles && open+unpaid == 0:
		return s.end(ctx, tx, x, StatusCompleted, "")
	case x.Status == StatusPaused:
		return s.save(ctx, tx, x)
	case unpaid > 0 && x.CancelAtPeriodEnd, x.closing() && open == 0:
		return s.end(ctx, tx, x, StatusCancelled, x.CancelReason)
	case unpaid > 0:
		return s.setStatus(ctx, tx, x, StatusUnpaid)
	}
	if x.Status == StatusUnpaid {
		x.skip(s.now(), true) // nothing was delivered while billing was stopped
	}
	if late > 0 {
		return s.setStatus(ctx, tx, x, StatusPastDue)
	}
	return s.setStatus(ctx, tx, x, StatusActive)
}

// resume leaves the paused state. Periods that started during a merchant's pause are not billed.
func (s *Service) resume(ctx context.Context, tx db.Tx, x *sub) error {
	if _, err := s.dropOverdue(ctx, tx, x); err != nil {
		return err
	}
	if x.PauseReason == "merchant" {
		x.skip(s.now(), true)
	}
	x.PauseReason = ""
	if err := s.setStatus(ctx, tx, x, StatusActive); err != nil {
		return err
	}
	return s.settle(ctx, tx, x)
}

// end cancels or completes a subscription: retries stop, and a mandate created for it is revoked.
// A debit already sent may still succeed; its charge is then paid.
func (s *Service) end(ctx context.Context, tx db.Tx, x *sub, status, reason string) error {
	if x.CouponID != "" && x.Cycles == 0 { // never billed: the coupon's use is given back
		if _, err := tx.Exec(ctx, `UPDATE coupons SET times_redeemed = times_redeemed - 1 WHERE id=$1 AND tenant_id=$2 AND times_redeemed > 0`,
			x.CouponID, x.TenantID); err != nil {
			return err
		}
	}
	open, err := charges(ctx, tx, x, `status = 'retrying'`)
	if err != nil {
		return err
	}
	for _, c := range open {
		c.Status, c.nextAttempt = ChargeVoid, nil
		if err := saveCharge(ctx, tx, x.scope(), c); err != nil {
			return err
		}
	}
	if open, err = charges(ctx, tx, x, `status IN ('void','unpaid')`); err != nil {
		return err
	}
	for _, c := range open { // the customer may be paying one on the provider's page
		id, uncertain, err := customerPayment(ctx, tx, x.scope(), c.ID)
		if err != nil {
			return err
		}
		if id != "" && !uncertain {
			if err := jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobClosePayment, TenantID: x.TenantID, Environment: x.Environment,
				Payload: map[string]string{"payment_id": id}, UniqueKey: JobClosePayment + ":" + id}); err != nil {
				return err
			}
		}
	}
	if x.PendingMandateID != "" { // the move to another mandate ends too
		if x.PendingOwns {
			if err := s.revokeLater(ctx, tx, x, x.PendingMandateID, time.Time{}); err != nil {
				return err
			}
		}
		x.PendingMandateID, x.PendingOwns, x.PendingUntil = "", false, nil
	}
	now := s.now()
	x.NextBillingAt, x.PauseReason = nil, ""
	if status == StatusCancelled {
		x.CancelledAt, x.CancelReason = &now, reason
	}
	if err := s.setStatus(ctx, tx, x, status); err != nil {
		return err
	}
	return s.queueRevoke(ctx, tx, x)
}

func (s *Service) queueRevoke(ctx context.Context, tx db.Tx, x *sub) error {
	if !x.OwnsMandate {
		return nil
	}
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobRevoke, TenantID: x.TenantID, Environment: x.Environment,
		Payload: map[string]string{"mandate_id": x.MandateID}, UniqueKey: JobRevoke + ":" + x.MandateID})
}

// revoke revokes the mandate of an ended subscription, or one a subscription moved away from. A
// mandate a live subscription uses again by then (moved back to it during the grace period) stays.
func (s *Service) revoke(ctx context.Context, sc db.Scope, mandateID string) error {
	var used bool
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM subscriptions WHERE tenant_id=$1 AND environment=$2
			AND status NOT IN ('cancelled','completed') AND (mandate_id=$3 OR pending_mandate_id=$3))`, sc.TenantID, sc.Environment, mandateID).Scan(&used)
	}); err != nil {
		return err
	}
	if used {
		return nil
	}
	_, err := s.Engine.RevokeMandate(ctx, sc, mandateID)
	ae, ok := apierr.As(err)
	switch {
	case !ok:
		return err
	case ae.Code == "state_transition_invalid" || ae.Code == "resource_missing":
		return nil // ended, or not approved yet: onMandate revokes it once the customer approves
	case ae.Code == "idempotency_request_in_progress" || ae.Status() >= 500:
		return err
	}
	s.Log.Error("the mandate of an ended subscription could not be revoked; no more debits are sent on it", "mandate_id", mandateID, "error", err)
	return nil
}

// onMandate is the payments.Engine MandateHook.
func (s *Service) onMandate(ctx context.Context, tx db.Tx, m *payments.Mandate) error {
	sc := m.Scope()
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM subscriptions WHERE pending_mandate_id=$1 AND tenant_id=$2 AND environment=$3`,
		m.ID, sc.TenantID, sc.Environment).Scan(&id)
	if err == nil {
		x, err := lockSub(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		return s.onPendingMandate(ctx, tx, x, m)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	err = tx.QueryRow(ctx, `SELECT id FROM subscriptions WHERE mandate_id=$1 AND tenant_id=$2 AND environment=$3
		ORDER BY (status NOT IN ('cancelled','completed')) DESC, created_at DESC LIMIT 1`, m.ID, sc.TenantID, sc.Environment).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	x, err := lockSub(ctx, tx, sc, id)
	if err != nil {
		return err
	}
	switch m.Status {
	case sdk.MandateRequiresCustomerAction:
		if x.Status == StatusIncomplete {
			return s.mailApproval(ctx, tx, x, m)
		}
	case sdk.MandateActive:
		switch {
		case x.ended():
			if m.RevokeRequestedAt != nil {
				return nil // withdrawn: the engine revokes it
			}
			return s.queueRevoke(ctx, tx, x) // approved after the subscription was cancelled
		case x.Status == StatusIncomplete:
			return s.activate(ctx, tx, x, m)
		case x.Status == StatusPaused && x.PauseReason == "mandate":
			return s.resume(ctx, tx, x)
		}
	case sdk.MandatePaused:
		if x.billing() {
			x.PauseReason = "mandate"
			return s.setStatus(ctx, tx, x, StatusPaused)
		}
	case sdk.MandateRevoked, sdk.MandateExpired, sdk.MandateFailed:
		if x.MandateID != m.ID {
			return nil // a mandate the subscription moved away from
		}
		if !x.ended() && x.PendingMandateID != "" {
			// The customer often ends the old mandate once they approved the new one, or before:
			// the subscription waits for the new one (onPendingMandate).
			if x.billing() {
				x.PauseReason = "mandate"
				return s.setStatus(ctx, tx, x, StatusPaused)
			}
			return nil
		}
		if !x.ended() {
			return s.end(ctx, tx, x, StatusCancelled, "mandate_"+string(m.Status))
		}
	}
	return nil
}

// activate starts the billing schedule. The first debit follows within seconds when it is due.
func (s *Service) activate(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate) error {
	x.start(s.now(), m.StartAt)
	if err := s.setStatus(ctx, tx, x, StatusActive); err != nil {
		return err
	}
	next, err := x.nextPayment(ctx, tx)
	if err != nil {
		return err
	}
	return s.mail(ctx, tx, x, notify.Subscription{Amount: x.Amount, Next: next, StartsAt: x.NextBillingAt, ManageURL: s.manageURL(x.ID)})
}

// maxEmailsPerHour bounds the customer e-mails of one tenant.
const maxEmailsPerHour = 500

func (s *Service) mailApproval(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate) error {
	url := s.Engine.MandatePage(m)
	if url == "" {
		return nil
	}
	return s.mail(ctx, tx, x, notify.Subscription{Amount: x.Amount, Limit: m.MaxAmount, URL: url})
}

func (s *Service) mailFailed(ctx context.Context, tx db.Tx, x *sub, c *Charge) error {
	return s.mail(ctx, tx, x, notify.Subscription{Amount: c.Amount, Failed: true, RetryAt: c.NextAttemptAt.Std(), URL: s.show(x, c).PayURL, ManageURL: s.manageURL(x.ID)})
}

// mail tells the customer about the subscription (notify_customer, live mode only).
func (s *Service) mail(ctx context.Context, tx db.Tx, x *sub, in notify.Subscription) error {
	if !x.Notify {
		return nil
	}
	if err := s.message(ctx, tx, x, in); err != nil {
		return err
	}
	if x.Environment != "live" || !s.Mail.Enabled() {
		return nil
	}
	now := s.now()
	var recent int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM subscriptions WHERE tenant_id=$1 AND environment=$2 AND emailed_at > $3`,
		x.TenantID, x.Environment, now.Add(-time.Hour)).Scan(&recent); err != nil {
		return err
	}
	if recent >= maxEmailsPerHour {
		s.Log.Warn("subscription e-mail not sent: hourly limit reached", "subscription_id", x.ID)
		return nil
	}
	cu, err := s.Engine.Customers.Get(ctx, tx, x.scope(), x.CustomerID)
	if err != nil || cu.Email == "" {
		return err
	}
	t, err := s.Engine.Tenants.Get(ctx, x.TenantID)
	if err != nil {
		return err
	}
	in.To, in.Tenant, in.Plan, in.Currency, in.Frequency, in.Timezone = cu.Email, t.Name, x.PlanName, x.Currency, x.Frequency, x.Timezone
	if err := s.Mail.Subscription(ctx, tx, in); err != nil {
		if errors.Is(err, notify.ErrRecipient) {
			return nil
		}
		return err
	}
	x.EmailedAt = &now
	return s.save(ctx, tx, x)
}
