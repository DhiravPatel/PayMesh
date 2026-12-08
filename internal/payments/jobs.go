package payments

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
)

// Job kinds owned by the payment engine.
const (
	JobAttemptDispatch   = "attempt.dispatch"   // send an initialized attempt (failover, recovery)
	JobAttemptInquire    = "attempt.inquire"    // one status inquiry
	JobRefundSend        = "refund.send"        // send / resend a pending refund
	JobModificationSend  = "modification.send"  // resend a capture / void / cancel
	JobMandateSend       = "mandate.send"       // send / resend a mandate create / revoke
	JobAttemptsPoll      = "attempts.poll"      // cron: due attempt inquiries
	JobRefundsPoll       = "refunds.poll"       // cron: due refund inquiries
	JobMandatesPoll      = "mandates.poll"      // cron: due mandate inquiries and end dates
	JobOperationsRecover = "operations.recover" // cron: crash recovery
	JobPaymentsExpire    = "payments.expire"    // cron: expiry procedure
)

// Register installs the engine's job handlers and recurring jobs on a runner.
func (e *Engine) Register(r *jobs.Runner) {
	scoped := func(fn func(ctx context.Context, s db.Scope, j *jobs.Job) error) jobs.Handler {
		return func(ctx context.Context, j *jobs.Job) error {
			s, ok := j.Scope()
			if !ok {
				return &jobs.Permanent{Err: fmt.Errorf("%s job without tenant scope", j.Kind)}
			}
			err := fn(ctx, s, j)
			switch {
			case err == nil:
				return nil
			case errors.Is(err, ErrNotFound), errors.Is(err, ErrMandateNotFound), errors.Is(err, errNoInfo):
				return nil // the object is gone or the provider had nothing new: nothing to retry
			}
			if ae, ok := apierr.As(err); ok && ae.Status() < 500 {
				return &jobs.Permanent{Err: err}
			}
			return err
		}
	}
	field := func(j *jobs.Job, name string) (string, error) {
		var m map[string]string
		if err := j.Decode(&m); err != nil || m[name] == "" {
			return "", &jobs.Permanent{Err: fmt.Errorf("%s job: missing %s", j.Kind, name)}
		}
		return m[name], nil
	}
	r.Handle(JobAttemptDispatch, 90*time.Second, scoped(func(ctx context.Context, s db.Scope, j *jobs.Job) error {
		id, err := field(j, "attempt_id")
		if err != nil {
			return err
		}
		return e.SendAttempt(ctx, s, id)
	}))
	r.Handle(JobAttemptInquire, 60*time.Second, scoped(func(ctx context.Context, s db.Scope, j *jobs.Job) error {
		id, err := field(j, "attempt_id")
		if err != nil {
			return err
		}
		return e.Inquire(ctx, s, id, "")
	}))
	r.Handle(JobRefundSend, 90*time.Second, scoped(func(ctx context.Context, s db.Scope, j *jobs.Job) error {
		id, err := field(j, "refund_id")
		if err != nil {
			return err
		}
		return e.sendRefund(ctx, s, id)
	}))
	r.Handle(JobModificationSend, 90*time.Second, scoped(func(ctx context.Context, s db.Scope, j *jobs.Job) error {
		id, err := field(j, "operation_id")
		if err != nil {
			return err
		}
		return e.RetryModification(ctx, s, id)
	}))
	r.Handle(JobMandateSend, 90*time.Second, scoped(func(ctx context.Context, s db.Scope, j *jobs.Job) error {
		id, err := field(j, "operation_id")
		if err != nil {
			return err
		}
		return e.RetryMandateOp(ctx, s, id)
	}))
	r.Handle(customers.JobMethodRemove, 60*time.Second, scoped(func(ctx context.Context, s db.Scope, j *jobs.Job) error {
		id, err := field(j, "payment_method_id")
		if err != nil {
			return err
		}
		return e.removeMethod(ctx, s, id, j.Attempts >= j.MaxAttempts)
	}))
	sweep := func(fn func(ctx context.Context) error) jobs.Handler {
		return func(ctx context.Context, _ *jobs.Job) error { return fn(ctx) }
	}
	r.Handle(JobAttemptsPoll, 100*time.Second, sweep(e.PollAttempts))
	r.Handle(JobRefundsPoll, 100*time.Second, sweep(e.PollRefunds))
	r.Handle(JobMandatesPoll, 100*time.Second, sweep(e.PollMandates))
	r.Handle(JobOperationsRecover, 100*time.Second, sweep(e.RecoverOperations))
	r.Handle(JobPaymentsExpire, 100*time.Second, sweep(e.ExpireDue))
	r.Every(jobs.Cron{Kind: JobAttemptsPoll, Interval: 5 * time.Second})
	r.Every(jobs.Cron{Kind: JobRefundsPoll, Interval: 30 * time.Second})
	r.Every(jobs.Cron{Kind: JobMandatesPoll, Interval: 30 * time.Second})
	r.Every(jobs.Cron{Kind: JobOperationsRecover, Interval: 30 * time.Second})
	r.Every(jobs.Cron{Kind: JobPaymentsExpire, Interval: 30 * time.Second})
}
