package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
)

// Reminders of a payment link: e-mails to its customer_notify.email on the days after creation that
// the merchant chose (reminder_days), and a day before it expires (remind_before_expiry), until it
// is paid. Live links only, like every customer e-mail of a link.
const (
	maxReminders     = 3
	maxReminderDay   = 60
	beforeExpiry     = 24 * time.Hour
	reminderBatch    = 100
	reminderPostpone = time.Hour // the tenant's hourly e-mail limit was reached
	// JobLinkReminders sends the reminders that are due (cron).
	JobLinkReminders = "checkout.link_reminders"
)

// checkReminders validates and sorts reminder_days. Reminders are e-mailed, so they need an
// address; a reminder before expiry needs an expiry.
func checkReminders(days []int, before bool, expiresAt *time.Time, n *NotifyInput) ([]int, error) {
	if len(days) > maxReminders {
		return nil, apierr.Invalid("reminder_days", "reminder_days may list at most %d days", maxReminders)
	}
	out := slices.Clone(days)
	slices.Sort(out)
	for i, d := range out {
		if d < 1 || d > maxReminderDay {
			return nil, apierr.Invalid("reminder_days", "each of reminder_days must be between 1 and %d", maxReminderDay)
		}
		if i > 0 && out[i-1] == d {
			return nil, apierr.Invalid("reminder_days", "reminder_days lists %d twice", d)
		}
	}
	if before && expiresAt == nil {
		return nil, apierr.Invalid("remind_before_expiry", "remind_before_expiry needs expires_at")
	}
	if (len(out) > 0 || before) && (n == nil || n.Email == "" && n.Phone == "") {
		param := "reminder_days"
		if len(out) == 0 {
			param = "remind_before_expiry"
		}
		return nil, apierr.Invalid(param, "reminders go to the customer: they need customer_notify.email or phone")
	}
	return out, nil
}

// nextReminder is when the next reminder of l is due after now, or nil: none is left, the link is
// not active, it has been paid (in full, when paid in parts), it has no address, or it is a test
// link. After the worker was away, the reminder it missed is sent once, late, and the schedule
// continues with the next one after now.
func (l *link) nextReminder(now time.Time) *time.Time {
	if !l.remindable(now) {
		return nil
	}
	var at []time.Time
	for _, d := range l.ReminderDays {
		at = append(at, l.CreatedAt.Add(time.Duration(d)*24*time.Hour))
	}
	if l.RemindBeforeExpiry && l.ExpiresAt != nil {
		at = append(at, l.ExpiresAt.Add(-beforeExpiry))
	}
	var next *time.Time
	for _, t := range at {
		if !t.After(now) || l.ExpiresAt != nil && !t.Before(*l.ExpiresAt) || !t.After(l.CreatedAt.Add(time.Hour)) {
			continue
		}
		if next == nil || t.Before(*next) {
			next = &t
		}
	}
	return next
}

// remindable reports whether l still gets reminders at now: a live, active link with an address
// that has not been paid (in full, when paid in parts).
func (l *link) remindable(now time.Time) bool {
	if l.Environment != "live" || l.NotifyMasked == nil || l.NotifyMasked.Email == "" && l.NotifyMasked.Phone == "" ||
		l.effectiveStatus(now) != LinkActive {
		return false
	}
	if l.AcceptPartial {
		return l.due() > 0
	}
	return l.Uses == 0
}

// scheduleReminder stores when l's next reminder is due.
func (s *Service) scheduleReminder(ctx context.Context, tx db.Tx, l *link) error {
	return s.setReminder(ctx, tx, l, l.nextReminder(s.now()))
}

func (s *Service) setReminder(ctx context.Context, tx db.Tx, l *link, at *time.Time) error {
	l.NextReminderAt = at
	_, err := tx.Exec(ctx, `UPDATE payment_links SET next_reminder_at = $4 WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
		l.ID, l.TenantID, l.Environment, at)
	return err
}

// SendReminders e-mails the reminders that are due (cron checkout.link_reminders).
func (s *Service) SendReminders(ctx context.Context) error {
	type due struct {
		sc db.Scope
		id string
	}
	var list []due
	err := s.db.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, tenant_id, environment FROM payment_links WHERE next_reminder_at <= $1
			ORDER BY next_reminder_at LIMIT $2`, s.now(), reminderBatch)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d due
			if err := rows.Scan(&d.id, &d.sc.TenantID, &d.sc.Environment); err != nil {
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
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.remind(ctx, d.sc, d.id); err != nil {
			s.log.Error("payment link reminder failed", "payment_link_id", d.id, "error", err)
			// Try it again in an hour, so that links that keep failing do not fill every batch.
			later := s.now().Add(reminderPostpone)
			if err := s.db.System(ctx, func(tx db.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE payment_links SET next_reminder_at = $2 WHERE id = $1 AND next_reminder_at IS NOT NULL`, d.id, later)
				return err
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// remind sends the due reminder of one link, unless it was e-mailed in the last hour (a merchant's
// send), and schedules the next one. When the tenant's hourly e-mail limit is reached it tries again
// an hour later.
func (s *Service) remind(ctx context.Context, sc db.Scope, id string) error {
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	return s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		l, err := scanLink(tx.QueryRow(ctx, `SELECT `+linkCols+` FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR NO KEY UPDATE`,
			id, sc.TenantID, sc.Environment))
		if err != nil {
			return err
		}
		now := s.now()
		if l.NextReminderAt == nil || l.NextReminderAt.After(now) {
			return nil // sent or rescheduled meanwhile
		}
		// next_reminder_at is rescheduled by every change of the link (scheduleReminder), so a due one
		// is sent while the link still takes reminders; it need not be one of the scheduled days: a
		// reminder postponed by the hourly limit is due an hour later.
		if !l.remindable(now) || !s.mail.Enabled() && !s.engine.Messages.Enabled() ||
			l.lastSent() != nil && now.Sub(*l.lastSent()) < linkEmailInterval {
			return s.scheduleReminder(ctx, tx, l) // not due any more, or skipped
		}
		n, err := s.linkNotify(ctx, tx, l)
		if err != nil || n.Email == "" && n.Phone == "" {
			if err == nil {
				err = s.setReminder(ctx, tx, l, nil)
			}
			return err
		}
		sent, err := s.notifyCustomer(ctx, tx, t.Name, l, &n, true)
		if err != nil {
			if ae, ok := apierr.As(err); ok && ae.Code == "rate_limited" {
				later := now.Add(reminderPostpone)
				return s.setReminder(ctx, tx, l, &later)
			}
			return err
		}
		if !sent {
			// Nothing went: no e-mail (none sent by this server, or none given) and no message (no
			// endpoint asks for reminders, the number is not international, or the hourly limit).
			// reminders_sent counts what reached the customer.
			return s.scheduleReminder(ctx, tx, l)
		}
		if _, err := tx.Exec(ctx, `UPDATE payment_links SET reminders_sent = reminders_sent + 1 WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			l.ID, sc.TenantID, sc.Environment); err != nil {
			return err
		}
		l.RemindersSent++
		return s.scheduleReminder(ctx, tx, l)
	})
}

// linkNotify decrypts the customer_notify of l.
func (s *Service) linkNotify(ctx context.Context, tx db.Tx, l *link) (NotifyInput, error) {
	var n NotifyInput
	var enc []byte
	if err := tx.QueryRow(ctx, `SELECT customer_notify_enc FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
		l.ID, l.TenantID, l.Environment).Scan(&enc); err != nil {
		return n, err
	}
	if len(enc) == 0 {
		return n, nil
	}
	raw, err := s.vault.DecryptField(ctx, tx, l.scope(), "payment_links", l.ID, "customer_notify_enc", enc)
	if err != nil {
		return n, err
	}
	return n, json.Unmarshal(raw, &n)
}

// expireLinks marks links past expires_at expired, each in its tenant's transaction with its
// payment_link.expired event.
func (s *Service) expireLinks(ctx context.Context, now time.Time) error {
	type due struct {
		sc db.Scope
		id string
	}
	var list []due
	err := s.db.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, tenant_id, environment FROM payment_links WHERE status = 'active' AND expires_at <= $1
			ORDER BY expires_at LIMIT 500`, now)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d due
			if err := rows.Scan(&d.id, &d.sc.TenantID, &d.sc.Environment); err != nil {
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
		err := s.db.Tenant(ctx, d.sc, func(tx db.Tx) error {
			l, err := scanLink(tx.QueryRow(ctx, `UPDATE payment_links SET status = 'expired', version = version + 1, next_reminder_at = NULL
				WHERE id = $1 AND tenant_id = $2 AND environment = $3 AND status = 'active' AND expires_at <= $4 RETURNING `+linkCols,
				d.id, d.sc.TenantID, d.sc.Environment, now))
			if errors.Is(err, db.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			return s.emitLink(ctx, tx, l, EvLinkExpired, nil)
		})
		if err != nil {
			s.log.Error("payment link expiry failed", "payment_link_id", d.id, "error", err)
		}
	}
	return nil
}
