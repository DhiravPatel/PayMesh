package qrcodes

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

// JobCheck is the minute job that confirms codes after lost answers, closes expired codes and lists
// the payments of codes, so that a missed webhook is made up for.
const JobCheck = "qr_codes.check"

const (
	checkBatch  = 100
	checkBudget = 40 * time.Second
	checkLease  = 5 * time.Minute // a claimed code is looked at again after this if its job died
)

// ErrUnmatched: a provider event about a code PayMesh does not know.
var ErrUnmatched = errors.New("qrcodes: no such QR code")

// Register installs the job.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobCheck, time.Minute, func(ctx context.Context, _ *jobs.Job) error { return s.Check(ctx) })
	r.Every(jobs.Cron{Kind: JobCheck, Interval: time.Minute})
}

// Check looks at the codes that are due, within a time budget.
func (s *Service) Check(ctx context.Context) error {
	deadline := time.Now().Add(checkBudget)
	for time.Now().Before(deadline) {
		var due []*code
		err := s.DB.System(ctx, func(tx db.Tx) error {
			rows, err := tx.Query(ctx, `UPDATE qr_codes q SET check_at = $2 FROM provider_connections c
				WHERE q.id IN (SELECT id FROM qr_codes WHERE check_at <= $1 ORDER BY check_at LIMIT $3 FOR UPDATE SKIP LOCKED)
				AND c.id = q.connection_id RETURNING `+codeCols, s.now(), s.now().Add(checkLease), checkBatch)
			if err != nil {
				return err
			}
			due, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*code, error) { return scanCode(row) })
			return err
		})
		if err != nil {
			return err
		}
		for _, c := range due {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := s.check(ctx, c); err != nil {
				s.log().Warn("qr code check failed", "qr_code_id", c.ID, "status", c.Status, "error", err)
			}
		}
		if len(due) < checkBatch {
			return nil
		}
	}
	return nil
}

// check moves one code on: it is claimed (check_at is in the future), so nobody else does.
func (s *Service) check(ctx context.Context, c *code) error {
	conn, err := s.Registry.Get(ctx, c.scope(), c.ConnectionID)
	if err != nil {
		return s.later(ctx, c, time.Hour)
	}
	qc, _, err := s.coder(ctx, conn)
	if err != nil {
		return s.later(ctx, c, time.Hour)
	}
	now := s.now()
	switch c.Status {
	case StatusCreating:
		call, cancel := context.WithTimeout(ctx, createTimeout)
		defer cancel()
		if err := s.ask(call, conn, qc, c, true); err != nil {
			if now.Sub(c.CreatedAt) >= giveUpAfter {
				// The lookup keeps failing: the code was never shown (it has no image yet), so it fails
				// rather than stay creating, polled for ever.
				return errors.Join(err, s.fail(ctx, c, "the provider did not confirm the code"))
			}
			return errors.Join(err, s.later(ctx, c, recoverAfter))
		}
		return nil
	case StatusActive:
		if c.ExpiresAt != nil && !now.Before(*c.ExpiresAt) {
			if err := s.closeAt(ctx, c, sdk.QRClosedExpired, nil); err != nil {
				return errors.Join(err, s.later(ctx, c, 10*time.Minute))
			}
			return nil // closing schedules the last listing
		}
		more, err := s.sync(ctx, conn, qc, c)
		if err != nil {
			return errors.Join(err, s.later(ctx, c, busyEvery))
		}
		next := now.Add(quietEvery)
		if more {
			next = now.Add(time.Minute)
		} else if now.Sub(c.CreatedAt) < 24*time.Hour || c.LastPaidAt != nil && now.Sub(*c.LastPaidAt) < 24*time.Hour {
			next = now.Add(busyEvery)
		}
		if c.ExpiresAt != nil && c.ExpiresAt.Before(next) {
			next = *c.ExpiresAt
		}
		return s.schedule(ctx, c, &next)
	case StatusClosed:
		// Once more after it closed: a payment made in its last moments may be reported late.
		more, err := s.sync(ctx, conn, qc, c)
		if err != nil {
			return errors.Join(err, s.later(ctx, c, busyEvery))
		}
		if more {
			next := now.Add(time.Minute)
			return s.schedule(ctx, c, &next)
		}
		return s.schedule(ctx, c, nil)
	}
	return s.schedule(ctx, c, nil)
}

func (s *Service) later(ctx context.Context, c *code, d time.Duration) error {
	at := s.now().Add(d)
	return s.schedule(ctx, c, &at)
}

func (s *Service) schedule(ctx context.Context, c *code, at *time.Time) error {
	return s.DB.Tenant(ctx, c.scope(), func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE qr_codes SET check_at = $4 WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			c.ID, c.TenantID, c.Environment, at)
		return err
	})
}

// ask gets the code made at the provider and records the answer. find: an earlier request may have
// made it already, so it is looked up first; after maxCreateTries lost answers the code fails.
func (s *Service) ask(ctx context.Context, conn *registry.Conn, qc sdk.QRCoder, c *code, find bool) error {
	sc := s.Registry.SDKConn(conn)
	var obs *sdk.QRCodeObservation
	if find {
		var err error
		if obs, err = qc.FindQR(ctx, sc, sdk.QRRef{QRCodeID: c.ID, CreatedAt: c.CreatedAt}); err != nil {
			return err
		}
		if obs == nil {
			if c.CreateTries >= maxCreateTries {
				return s.fail(ctx, c, "the provider did not confirm the code")
			}
			if err := s.DB.Tenant(ctx, c.scope(), func(tx db.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE qr_codes SET create_tries = create_tries + 1 WHERE id = $1 AND tenant_id = $2 AND status = 'creating'`,
					c.ID, c.TenantID)
				return err
			}); err != nil {
				return err
			}
		}
	}
	if obs == nil {
		req := sdk.CreateQRRequest{QRCodeID: c.ID, Usage: c.Usage, Currency: c.Currency, Name: c.Name, Description: c.Description,
			NotifyURL: s.Registry.NotifyURL(conn)}
		if c.Amount != nil {
			req.Amount = &sdk.Money{Amount: *c.Amount, Currency: c.Currency}
		}
		if c.ExpiresAt != nil && c.Usage == sdk.QRSingleUse {
			req.ExpiresAt = *c.ExpiresAt
		}
		o, err := qc.CreateQR(ctx, sc, req)
		if err != nil {
			ae := sdk.AsAdapterError(err)
			if ae.Definitive() && (ae.Class == sdk.ErrBadRequest || ae.Class == sdk.ErrAuthentication || ae.Class == sdk.ErrUnsupported) {
				msg := "the provider refused the code"
				if ae.ProviderCode != "" {
					msg += " (" + ae.ProviderCode + ")"
				}
				return s.fail(ctx, c, msg)
			}
			return err
		}
		obs = &o
	}
	return s.activate(ctx, c, obs)
}

// fail records a code the provider will not make.
func (s *Service) fail(ctx context.Context, c *code, msg string) error {
	return s.DB.Tenant(ctx, c.scope(), func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE qr_codes SET status = 'failed', failure_message = $3, check_at = NULL, version = version + 1
			WHERE id = $1 AND tenant_id = $2 AND status = 'creating'`, c.ID, c.TenantID, msg)
		return err
	})
}

// activate records the provider's code and sends qr_code.created.
func (s *Service) activate(ctx context.Context, c *code, obs *sdk.QRCodeObservation) error {
	if obs.ProviderQRID == "" || obs.ImageURL == "" && obs.Payload == "" {
		return fmt.Errorf("qrcodes: the provider's answer has no code")
	}
	return s.DB.Tenant(ctx, c.scope(), func(tx db.Tx) error {
		next := s.now().Add(busyEvery)
		if c.ExpiresAt != nil && c.ExpiresAt.Before(next) {
			next = *c.ExpiresAt
		}
		fresh, err := scanCode(tx.QueryRow(ctx, `UPDATE qr_codes q SET status = 'active', provider_qr_id = $3, image_url = NULLIF($4,''),
			payload = NULLIF($5,''), check_at = $6, version = q.version + 1 FROM provider_connections c
			WHERE q.id = $1 AND q.tenant_id = $2 AND q.status = 'creating' AND c.id = q.connection_id RETURNING `+codeCols,
			c.ID, c.TenantID, obs.ProviderQRID, obs.ImageURL, obs.Payload, next))
		if errors.Is(err, db.ErrNotFound) {
			return nil // recorded already
		}
		if err != nil {
			return err
		}
		*c = *fresh
		if err := emit(ctx, tx, c, EvCreated); err != nil {
			return err
		}
		if obs.State == sdk.QRClosed {
			return s.closed(ctx, tx, c, obs.CloseReason, nil)
		}
		return nil
	})
}

func emit(ctx context.Context, tx db.Tx, c *code, typ string) error {
	_, err := outbox.Emit(ctx, tx, c.scope(), outbox.Event{Type: typ, ObjectType: "qr_code", ObjectID: c.ID, Sequence: int64(c.Version),
		Object: c.render()})
	return err
}

// closeAt closes an active code at the provider, then records it.
func (s *Service) closeAt(ctx context.Context, c *code, reason string, actor *audit.Event) error {
	conn, err := s.Registry.Get(ctx, c.scope(), c.ConnectionID)
	if err != nil {
		return err
	}
	qc, _, err := s.coder(ctx, conn)
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	obs, err := qc.CloseQR(call, s.Registry.SDKConn(conn), sdk.QRRef{QRCodeID: c.ID, ProviderQRID: c.ProviderQRID, CreatedAt: c.CreatedAt})
	if err != nil {
		if ae := sdk.AsAdapterError(err); ae.Definitive() {
			return apierr.New("provider_rejected", "the provider did not close the code; try again").Wrap(err)
		}
		return apierr.New("provider_unavailable", "the provider did not answer; try again").Wrap(err)
	}
	if obs.State == sdk.QRClosed && obs.CloseReason == sdk.QRClosedPaid {
		reason = sdk.QRClosedPaid
	}
	return s.DB.Tenant(ctx, c.scope(), func(tx db.Tx) error {
		return s.closed(ctx, tx, c, reason, actor)
	})
}

// closed records that an active code closed, sends qr_code.closed and lists its payments once more
// after a while.
func (s *Service) closed(ctx context.Context, tx db.Tx, c *code, reason string, actor *audit.Event) error {
	switch reason {
	case sdk.QRClosedPaid, sdk.QRClosedClosed, sdk.QRClosedExpired:
	default:
		reason = sdk.QRClosedClosed
	}
	now := s.now()
	fresh, err := scanCode(tx.QueryRow(ctx, `UPDATE qr_codes q SET status = 'closed', close_reason = $3, closed_at = $4, check_at = $5,
		version = q.version + 1 FROM provider_connections c
		WHERE q.id = $1 AND q.tenant_id = $2 AND q.status = 'active' AND c.id = q.connection_id RETURNING `+codeCols,
		c.ID, c.TenantID, reason, now, now.Add(lateWindow)))
	if errors.Is(err, db.ErrNotFound) {
		return nil // closed already
	}
	if err != nil {
		return err
	}
	*c = *fresh
	if actor != nil {
		e := *actor
		e.Action, e.ObjectType, e.ObjectID, e.Details = "qr_code.close", "qr_code", c.ID, map[string]any{"reason": reason}
		if _, err := audit.Write(ctx, tx, e); err != nil {
			return err
		}
	}
	return emit(ctx, tx, c, EvClosed)
}

// sync lists the code's payments at the provider since the last listing and records the new ones. It
// reports whether the provider has more to list.
func (s *Service) sync(ctx context.Context, conn *registry.Conn, qc sdk.QRCoder, c *code) (bool, error) {
	since := c.CreatedAt.Add(-listOverlap)
	if c.SyncedAt != nil {
		since = c.SyncedAt.Add(-listOverlap)
	}
	call, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	list, err := qc.ListQRPayments(call, s.Registry.SDKConn(conn), sdk.QRRef{QRCodeID: c.ID, ProviderQRID: c.ProviderQRID,
		CreatedAt: c.CreatedAt}, since, listLimit)
	if err != nil {
		return false, err
	}
	upTo := s.now()
	for _, p := range list {
		if err := s.record(ctx, conn, c, p, sdk.SourceStatusInquiry); err != nil && !errors.Is(err, payments.ErrQRPaymentState) {
			return false, err
		}
	}
	more := len(list) >= listLimit
	if more {
		// The next page starts at the last payment listed, not listOverlap before it: with listLimit
		// payments in that overlap it would list the same ones again and again.
		upTo = list[len(list)-1].Payment.ObservedAt.Add(listOverlap)
	}
	return more, s.DB.Tenant(ctx, c.scope(), func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE qr_codes SET synced_at = greatest(coalesce(synced_at, $3), $3) WHERE id = $1 AND tenant_id = $2`,
			c.ID, c.TenantID, upTo)
		return err
	})
}

// record records one payment of a code, once, and counts it on the code: a single-use code closes
// with it.
func (s *Service) record(ctx context.Context, conn *registry.Conn, c *code, p sdk.QRPayment, source sdk.ObservationSource) error {
	_, _, err := s.Payments.RecordQRPayment(ctx, conn, payments.QRPaymentParams{QRCodeID: c.ID, Reference: c.Reference,
		CustomerID: c.CustomerID, Description: c.Description, Payment: p, Source: source,
		Within: func(ctx context.Context, tx db.Tx, pay *payments.Object) error {
			now := s.now()
			fresh, err := scanCode(tx.QueryRow(ctx, `UPDATE qr_codes q SET payments_count = q.payments_count + 1,
				amount_received = q.amount_received + $3, last_paid_at = $4, version = q.version + 1 FROM provider_connections c
				WHERE q.id = $1 AND q.tenant_id = $2 AND c.id = q.connection_id RETURNING `+codeCols, c.ID, c.TenantID, pay.Amount, now))
			if err != nil {
				return err
			}
			*c = *fresh
			if c.Usage == sdk.QRSingleUse && c.Status == StatusActive {
				return s.closed(ctx, tx, c, sdk.QRClosedPaid, nil)
			}
			return nil
		}})
	return err
}

// Apply handles a provider event about a code (webhooks): a payment made with it, or that it closed.
func (s *Service) Apply(ctx context.Context, conn *registry.Conn, o sdk.Observation) error {
	q := o.QRCode
	if q == nil || q.ProviderQRID == "" && q.QRCodeID == "" {
		return fmt.Errorf("qrcodes: QR code observation without the code")
	}
	sc := conn.Scope()
	var c *code
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		c, err = scanCode(tx.QueryRow(ctx, `SELECT `+codeCols+codeFrom+` WHERE q.connection_id = $1 AND q.tenant_id = $2 AND q.environment = $3
			AND (q.provider_qr_id = $4 OR q.id = $5) ORDER BY (q.provider_qr_id = $4) DESC NULLS LAST LIMIT 1`,
			conn.ID, sc.TenantID, sc.Environment, q.ProviderQRID, q.QRCodeID))
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return ErrUnmatched
	}
	if err != nil {
		return err
	}
	if c.ProviderQRID != "" && q.ProviderQRID != "" && c.ProviderQRID != q.ProviderQRID {
		return ErrUnmatched // our id on another provider code: not ours to trust
	}
	if c.Status == StatusCreating && q.ProviderQRID != "" {
		// The event came before the provider's answer was stored. Without an image there is nothing to
		// show yet: the job completes the code; the payment is recorded now.
		if q.ImageURL != "" || q.Payload != "" {
			if err := s.activate(ctx, c, q); err != nil {
				return err
			}
		}
	}
	if q.Payment != nil {
		err := s.record(ctx, conn, c, *q.Payment, sdk.SourceWebhook)
		if errors.Is(err, payments.ErrQRPaymentState) {
			return nil
		}
		return err
	}
	if q.State == sdk.QRClosed && c.Status == StatusActive {
		return s.DB.Tenant(ctx, sc, func(tx db.Tx) error { return s.closed(ctx, tx, c, q.CloseReason, nil) })
	}
	return nil
}
