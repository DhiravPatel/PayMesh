package vaccounts

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
)

// JobCheck is the minute job that confirms accounts after lost answers, closes expired accounts, sees
// accounts the provider closed, and lists their credits, so that a missed webhook is made up for.
const JobCheck = "virtual_accounts.check"

const (
	checkBatch  = 100
	checkBudget = 40 * time.Second
	checkLease  = 5 * time.Minute // a claimed account is looked at again after this if its job died
)

// ErrUnmatched: a provider event about an account PayMesh does not know.
var ErrUnmatched = errors.New("vaccounts: no such virtual account")

// Register installs the job.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobCheck, time.Minute, func(ctx context.Context, _ *jobs.Job) error { return s.Check(ctx) })
	r.Every(jobs.Cron{Kind: JobCheck, Interval: time.Minute})
}

// Check looks at the accounts that are due, within a time budget.
func (s *Service) Check(ctx context.Context) error {
	deadline := time.Now().Add(checkBudget)
	for time.Now().Before(deadline) {
		var due []*account
		err := s.DB.System(ctx, func(tx db.Tx) error {
			rows, err := tx.Query(ctx, `UPDATE virtual_accounts v SET check_at = $2 FROM provider_connections c
				WHERE v.id IN (SELECT id FROM virtual_accounts WHERE check_at <= $1 ORDER BY check_at LIMIT $3 FOR UPDATE SKIP LOCKED)
				AND c.id = v.connection_id RETURNING `+accountCols, s.now(), s.now().Add(checkLease), checkBatch)
			if err != nil {
				return err
			}
			due, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*account, error) { return scanAccount(row) })
			return err
		})
		if err != nil {
			return err
		}
		for _, a := range due {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := s.check(ctx, a); err != nil {
				s.log().Warn("virtual account check failed", "virtual_account_id", a.ID, "status", a.Status, "error", err)
			}
		}
		if len(due) < checkBatch {
			return nil
		}
	}
	return nil
}

// check moves one account on: it is claimed (check_at is in the future), so nobody else does.
func (s *Service) check(ctx context.Context, a *account) error {
	conn, err := s.Registry.Get(ctx, a.scope(), a.ConnectionID)
	if err != nil {
		return s.later(ctx, a, time.Hour)
	}
	va, caps, err := s.accounter(ctx, conn)
	if err != nil {
		return s.later(ctx, a, time.Hour)
	}
	now := s.now()
	switch a.Status {
	case StatusCreating:
		call, cancel := context.WithTimeout(ctx, createTimeout)
		defer cancel()
		if err := s.ask(call, conn, va, a, true); err != nil {
			if now.Sub(a.CreatedAt) >= giveUpAfter {
				// The lookup keeps failing: the account was never shown (no number yet), so it fails
				// rather than stay creating, polled for ever.
				return errors.Join(err, s.fail(ctx, a, "the provider did not confirm the account"))
			}
			return errors.Join(err, s.later(ctx, a, recoverAfter))
		}
		return nil
	case StatusActive:
		if a.ExpiresAt != nil && !now.Before(*a.ExpiresAt) {
			if err := s.closeAt(ctx, a, sdk.VAClosedExpired, nil); err != nil {
				return errors.Join(err, s.later(ctx, a, 10*time.Minute))
			}
			return nil // closing schedules the last listing
		}
		more, err := s.sync(ctx, conn, va, a)
		if err != nil {
			return errors.Join(err, s.later(ctx, a, busyEvery))
		}
		// A provider may close an idle account without an event: read its state.
		call, cancel := context.WithTimeout(ctx, createTimeout)
		cur, err := va.FindVA(call, s.Registry.SDKConn(conn), sdk.VARef{VirtualAccountID: a.ID, ProviderVAID: a.ProviderVAID, CreatedAt: a.CreatedAt})
		cancel()
		if err == nil && cur != nil && cur.ProviderVAID == a.ProviderVAID && cur.State == sdk.VAClosed {
			reason := providerReason(a, cur.CloseReason, caps, now)
			return s.DB.Tenant(ctx, a.scope(), func(tx db.Tx) error { return s.closed(ctx, tx, a, reason, nil) })
		}
		next := now.Add(quietEvery)
		if more {
			next = now.Add(time.Minute)
		} else if now.Sub(a.CreatedAt) < 24*time.Hour || a.LastPaidAt != nil && now.Sub(*a.LastPaidAt) < 24*time.Hour {
			next = now.Add(busyEvery)
		}
		if a.ExpiresAt != nil && a.ExpiresAt.Before(next) {
			next = *a.ExpiresAt
		}
		return s.schedule(ctx, a, &next)
	case StatusClosed:
		// Once more after it closed: a credit made in its last moments may be reported late.
		more, err := s.sync(ctx, conn, va, a)
		if err != nil {
			return errors.Join(err, s.later(ctx, a, busyEvery))
		}
		if more {
			next := now.Add(time.Minute)
			return s.schedule(ctx, a, &next)
		}
		return s.schedule(ctx, a, nil)
	}
	return s.schedule(ctx, a, nil)
}

func (s *Service) later(ctx context.Context, a *account, d time.Duration) error {
	at := s.now().Add(d)
	return s.schedule(ctx, a, &at)
}

func (s *Service) schedule(ctx context.Context, a *account, at *time.Time) error {
	return s.DB.Tenant(ctx, a.scope(), func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE virtual_accounts SET check_at = $4 WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			a.ID, a.TenantID, a.Environment, at)
		return err
	})
}

// ask gets the account opened at the provider and records the answer. find: an earlier request may
// have opened it already, so it is looked up first; after maxCreateTries lost answers it fails.
func (s *Service) ask(ctx context.Context, conn *registry.Conn, va sdk.VirtualAccounter, a *account, find bool) error {
	sc := s.Registry.SDKConn(conn)
	var obs *sdk.VAObservation
	if find {
		var err error
		if obs, err = va.FindVA(ctx, sc, sdk.VARef{VirtualAccountID: a.ID, CreatedAt: a.CreatedAt}); err != nil {
			return err
		}
		if obs == nil {
			if a.CreateTries >= maxCreateTries {
				return s.fail(ctx, a, "the provider did not confirm the account")
			}
			if err := s.DB.Tenant(ctx, a.scope(), func(tx db.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE virtual_accounts SET create_tries = create_tries + 1 WHERE id = $1 AND tenant_id = $2 AND status = 'creating'`,
					a.ID, a.TenantID)
				return err
			}); err != nil {
				return err
			}
		}
	}
	if obs == nil {
		req := sdk.CreateVARequest{VirtualAccountID: a.ID, Receivers: a.Receivers, Name: a.Name, Description: a.Description,
			NotifyURL: s.Registry.NotifyURL(conn)}
		if a.ExpiresAt != nil {
			req.ExpiresAt = *a.ExpiresAt
		}
		o, err := va.CreateVA(ctx, sc, req)
		if err != nil {
			ae := sdk.AsAdapterError(err)
			if ae.Definitive() && (ae.Class == sdk.ErrBadRequest || ae.Class == sdk.ErrAuthentication || ae.Class == sdk.ErrUnsupported) {
				msg := "the provider refused the account"
				if ae.ProviderCode != "" {
					msg += " (" + ae.ProviderCode + ")"
				}
				return s.fail(ctx, a, msg)
			}
			return err
		}
		obs = &o
	}
	return s.activate(ctx, a, obs)
}

// fail records an account the provider will not open.
func (s *Service) fail(ctx context.Context, a *account, msg string) error {
	return s.DB.Tenant(ctx, a.scope(), func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE virtual_accounts SET status = 'failed', failure_message = $3, check_at = NULL, version = version + 1
			WHERE id = $1 AND tenant_id = $2 AND status = 'creating'`, a.ID, a.TenantID, msg)
		return err
	})
}

// activate records the provider's account and sends virtual_account.created. Every receiver asked for
// must be in the answer.
func (s *Service) activate(ctx context.Context, a *account, obs *sdk.VAObservation) error {
	if obs.ProviderVAID == "" {
		return fmt.Errorf("vaccounts: the provider's answer has no account id")
	}
	var bank sdk.VABankAccount
	for _, r := range a.Receivers {
		switch {
		case r == sdk.VAReceiverBankAccount && (obs.BankAccount == nil || obs.BankAccount.AccountNumber == "" || obs.BankAccount.IFSC == ""):
			return fmt.Errorf("vaccounts: the provider's answer has no bank account")
		case r == sdk.VAReceiverVPA && obs.VPA == "":
			return fmt.Errorf("vaccounts: the provider's answer has no UPI ID")
		}
	}
	if obs.BankAccount != nil {
		bank = *obs.BankAccount
	}
	return s.DB.Tenant(ctx, a.scope(), func(tx db.Tx) error {
		next := s.now().Add(busyEvery)
		if a.ExpiresAt != nil && a.ExpiresAt.Before(next) {
			next = *a.ExpiresAt
		}
		fresh, err := scanAccount(tx.QueryRow(ctx, `UPDATE virtual_accounts v SET status = 'active', provider_va_id = $3,
			account_number = NULLIF($4,''), ifsc = NULLIF($5,''), bank_name = NULLIF($6,''), beneficiary_name = NULLIF($7,''),
			vpa = NULLIF($8,''), check_at = $9, version = v.version + 1 FROM provider_connections c
			WHERE v.id = $1 AND v.tenant_id = $2 AND v.status = 'creating' AND c.id = v.connection_id RETURNING `+accountCols,
			a.ID, a.TenantID, obs.ProviderVAID, bank.AccountNumber, bank.IFSC, bank.BankName, bank.Name, obs.VPA, next))
		if errors.Is(err, db.ErrNotFound) {
			return nil // recorded already
		}
		if err != nil {
			return err
		}
		*a = *fresh
		if err := emit(ctx, tx, a, EvCreated); err != nil {
			return err
		}
		if obs.State == sdk.VAClosed {
			return s.closed(ctx, tx, a, obs.CloseReason, nil)
		}
		return nil
	})
}

func emit(ctx context.Context, tx db.Tx, a *account, typ string) error {
	_, err := outbox.Emit(ctx, tx, a.scope(), outbox.Event{Type: typ, ObjectType: "virtual_account", ObjectID: a.ID,
		Sequence: int64(a.Version), Object: a.render()})
	return err
}

// providerReason is why the provider closed an account PayMesh did not close. A provider that closes
// accounts left unused (VACaps.IdleClose) may say only "closed" (Razorpay): an account without a credit
// for that long closed idle, not on anyone's request.
func providerReason(a *account, reason string, caps *sdk.VACaps, now time.Time) string {
	if reason != "" && reason != sdk.VAClosedClosed || caps == nil || caps.IdleClose <= 0 {
		return reason
	}
	last := a.CreatedAt
	if a.LastPaidAt != nil && a.LastPaidAt.After(last) {
		last = *a.LastPaidAt
	}
	if now.Sub(last) >= caps.IdleClose {
		return sdk.VAClosedIdle
	}
	return reason
}

// closeAt closes an active account at the provider, then records it.
func (s *Service) closeAt(ctx context.Context, a *account, reason string, actor *audit.Event) error {
	conn, err := s.Registry.Get(ctx, a.scope(), a.ConnectionID)
	if err != nil {
		return err
	}
	va, _, err := s.accounter(ctx, conn)
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	obs, err := va.CloseVA(call, s.Registry.SDKConn(conn), sdk.VARef{VirtualAccountID: a.ID, ProviderVAID: a.ProviderVAID, CreatedAt: a.CreatedAt})
	if err != nil {
		if ae := sdk.AsAdapterError(err); ae.Definitive() {
			return apierr.New("provider_rejected", "the provider did not close the account; try again").Wrap(err)
		}
		return apierr.New("provider_unavailable", "the provider did not answer; try again").Wrap(err)
	}
	if obs.State == sdk.VAClosed && obs.CloseReason == sdk.VAClosedIdle {
		reason = sdk.VAClosedIdle
	}
	return s.DB.Tenant(ctx, a.scope(), func(tx db.Tx) error {
		return s.closed(ctx, tx, a, reason, actor)
	})
}

// closed records that an active account closed, sends virtual_account.closed and lists its credits
// once more after a while.
func (s *Service) closed(ctx context.Context, tx db.Tx, a *account, reason string, actor *audit.Event) error {
	switch reason {
	case sdk.VAClosedClosed, sdk.VAClosedExpired, sdk.VAClosedIdle:
	default:
		reason = sdk.VAClosedClosed
	}
	now := s.now()
	fresh, err := scanAccount(tx.QueryRow(ctx, `UPDATE virtual_accounts v SET status = 'closed', close_reason = $3, closed_at = $4,
		check_at = $5, version = v.version + 1 FROM provider_connections c
		WHERE v.id = $1 AND v.tenant_id = $2 AND v.status = 'active' AND c.id = v.connection_id RETURNING `+accountCols,
		a.ID, a.TenantID, reason, now, now.Add(lateWindow)))
	if errors.Is(err, db.ErrNotFound) {
		return nil // closed already
	}
	if err != nil {
		return err
	}
	*a = *fresh
	if actor != nil {
		e := *actor
		e.Action, e.ObjectType, e.ObjectID, e.Details = "virtual_account.close", "virtual_account", a.ID, map[string]any{"reason": reason}
		if _, err := audit.Write(ctx, tx, e); err != nil {
			return err
		}
	}
	return emit(ctx, tx, a, EvClosed)
}

// sync lists the account's credits at the provider since the last listing and records the new ones. It
// reports whether the provider has more to list.
func (s *Service) sync(ctx context.Context, conn *registry.Conn, va sdk.VirtualAccounter, a *account) (bool, error) {
	since := a.CreatedAt.Add(-listOverlap)
	if a.SyncedAt != nil {
		since = a.SyncedAt.Add(-listOverlap)
	}
	call, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	list, err := va.ListVAPayments(call, s.Registry.SDKConn(conn), sdk.VARef{VirtualAccountID: a.ID, ProviderVAID: a.ProviderVAID,
		CreatedAt: a.CreatedAt}, since, listLimit)
	if err != nil {
		return false, err
	}
	upTo := s.now()
	for _, p := range list {
		if err := s.record(ctx, conn, a, p, sdk.SourceStatusInquiry); err != nil && !errors.Is(err, payments.ErrQRPaymentState) {
			return false, err
		}
	}
	more := len(list) >= listLimit
	if more {
		// The next page starts at the last credit listed, not listOverlap before it: with listLimit
		// credits in that overlap it would list the same ones again and again.
		upTo = list[len(list)-1].Payment.ObservedAt.Add(listOverlap)
	}
	return more, s.DB.Tenant(ctx, a.scope(), func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE virtual_accounts SET synced_at = greatest(coalesce(synced_at, $3), $3) WHERE id = $1 AND tenant_id = $2`,
			a.ID, a.TenantID, upTo)
		return err
	})
}

// record records one credit of an account, once, and counts it on the account.
func (s *Service) record(ctx context.Context, conn *registry.Conn, a *account, p sdk.VAPayment, source sdk.ObservationSource) error {
	_, _, err := s.Payments.RecordVAPayment(ctx, conn, payments.VAPaymentParams{VirtualAccountID: a.ID, Reference: a.Reference,
		CustomerID: a.CustomerID, Description: a.Description, Payment: p, Source: source,
		Within: func(ctx context.Context, tx db.Tx, pay *payments.Object) error {
			fresh, err := scanAccount(tx.QueryRow(ctx, `UPDATE virtual_accounts v SET payments_count = v.payments_count + 1,
				amount_received = v.amount_received + $3, last_paid_at = $4, version = v.version + 1 FROM provider_connections c
				WHERE v.id = $1 AND v.tenant_id = $2 AND c.id = v.connection_id RETURNING `+accountCols, a.ID, a.TenantID, pay.Amount, s.now()))
			if err != nil {
				return err
			}
			*a = *fresh
			return nil
		}})
	return err
}

// Apply handles a provider event about an account (webhooks): a credit to it, or that it closed.
func (s *Service) Apply(ctx context.Context, conn *registry.Conn, o sdk.Observation) error {
	v := o.VirtualAccount
	if v == nil || v.ProviderVAID == "" && v.VirtualAccountID == "" {
		return fmt.Errorf("vaccounts: virtual account observation without the account")
	}
	sc := conn.Scope()
	var a *account
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		a, err = scanAccount(tx.QueryRow(ctx, `SELECT `+accountCols+accountFrom+` WHERE v.connection_id = $1 AND v.tenant_id = $2
			AND v.environment = $3 AND (v.provider_va_id = $4 OR v.id = $5) ORDER BY (v.provider_va_id = $4) DESC NULLS LAST LIMIT 1`,
			conn.ID, sc.TenantID, sc.Environment, v.ProviderVAID, v.VirtualAccountID))
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return ErrUnmatched
	}
	if err != nil {
		return err
	}
	if a.ProviderVAID != "" && v.ProviderVAID != "" && a.ProviderVAID != v.ProviderVAID {
		return ErrUnmatched // our id on another provider account: not ours to trust
	}
	if a.Status == StatusCreating && v.ProviderVAID != "" && (v.BankAccount != nil || v.VPA != "") {
		// The event came before the provider's answer was stored.
		if err := s.activate(ctx, a, v); err != nil {
			s.log().Warn("virtual account not completed from its event", "virtual_account_id", a.ID, "error", err)
		}
	}
	if v.Payment != nil {
		err := s.record(ctx, conn, a, *v.Payment, sdk.SourceWebhook)
		if errors.Is(err, payments.ErrQRPaymentState) {
			return nil
		}
		return err
	}
	if v.State == sdk.VAClosed && a.Status == StatusActive {
		reason := v.CloseReason
		if _, caps, err := s.accounter(ctx, conn); err == nil {
			reason = providerReason(a, reason, caps, s.now())
		}
		return s.DB.Tenant(ctx, sc, func(tx db.Tx) error { return s.closed(ctx, tx, a, reason, nil) })
	}
	return nil
}
