package retention

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
)

// Most payments name no customer: the buyer's e-mail, phone, address and UPI ID are then stored
// with the payment only. After the customers of an environment, the pass removes that data from
// payments that are as old and as final as customerNeeded asks of a customer's payments, and the
// contact a payment link was e-mailed to. Amounts, statuses and provider references stay.

type guestPayment struct {
	payments.GuestPayment
	needed bool
}

// guests continues the guest payments of one environment. It returns false when the budget is
// spent.
func (c *CustomerRetention) guests(ctx context.Context, sc db.Scope, p *customerPass, deadline time.Time, save func(context.Context) error) (bool, error) {
	if c.Eraser.Payments == nil {
		return true, nil
	}
	failures := 0
	for {
		page, days, err := c.guestPage(ctx, sc, p)
		if err != nil {
			return false, err
		}
		if len(page) == 0 {
			return true, nil
		}
		var due []payments.GuestPayment
		for _, g := range page {
			if !g.needed {
				due = append(due, g.GuestPayment)
			}
		}
		n, err := c.eraseGuests(ctx, sc, days, due)
		if err != nil {
			// One damaged payment must not keep the others of its page.
			for _, g := range due {
				if err := ctx.Err(); err != nil {
					return false, err // the page is repeated
				}
				one, err := c.eraseGuests(ctx, sc, days, []payments.GuestPayment{g})
				n += one
				if err == nil {
					failures = 0
					continue
				}
				c.Log.Error("customer retention: erasing a payment's personal data failed", "tenant_id", sc.TenantID,
					"environment", sc.Environment, "payment_id", g.ID, "error", err)
				p.Failed++
				p.PaymentAt, p.PaymentID = g.CreatedAt, g.ID
				if failures++; failures >= maxErasureFailures {
					p.Payments += n
					return false, errors.Join(fmt.Errorf("customer retention: %d erasures in a row failed: %w", failures, err),
						save(context.WithoutCancel(ctx)))
				}
			}
		}
		p.Payments += n
		last := page[len(page)-1]
		p.PaymentAt, p.PaymentID = last.CreatedAt, last.ID
		if err := save(ctx); err != nil {
			return false, err
		}
		if time.Now().After(deadline) {
			return false, nil
		}
	}
}

func (c *CustomerRetention) eraseGuests(ctx context.Context, sc db.Scope, days int, due []payments.GuestPayment) (int, error) {
	return c.Eraser.Payments.EraseGuestPayments(ctx, sc, due, func(tx db.Tx, erased int) error {
		_, err := audit.Write(ctx, tx, audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: audit.ActorSystem,
			ActorID: JobCustomers, Action: "payments.personal_data_erased", ObjectType: "payment", ObjectID: due[0].ID,
			Details: map[string]any{"reason": "retention", "customer_retention_days": days, "payments": erased,
				"created_from": due[0].CreatedAt, "created_to": due[len(due)-1].CreatedAt}})
		return err
	})
}

// guestPage returns the next payments without a customer after p that are older than the
// cutoff, oldest first, and the retention period.
func (c *CustomerRetention) guestPage(ctx context.Context, sc db.Scope, p *customerPass) (out []guestPayment, days int, err error) {
	err = c.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		out = nil
		var before time.Time
		var err error
		if before, days, err = cutoff(ctx, tx, sc.TenantID); err != nil || days == 0 {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT p.id, p.created_at, coalesce(p.checkout_session_id,''), `+paymentNeeded+` FROM payments p
			WHERE p.tenant_id=$1 AND p.environment=$2 AND p.customer_id IS NULL AND p.guest_erased_at IS NULL
			AND p.created_at < $3 AND (p.created_at, p.id) > ($4, $5)
			ORDER BY p.created_at, p.id LIMIT $6`, sc.TenantID, sc.Environment, before, p.PaymentAt, p.PaymentID, c.pageSize())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var g guestPayment
			if err := rows.Scan(&g.ID, &g.CreatedAt, &g.SessionID, &g.needed); err != nil {
				return err
			}
			out = append(out, g)
		}
		return rows.Err()
	})
	return out, days, err
}

// linkContacts removes the encrypted contact from payment links older than the cutoff. Nothing
// needs it once the link was sent; the masked copy stays.
func (c *CustomerRetention) linkContacts(ctx context.Context, sc db.Scope) error {
	for {
		var n int64
		if err := c.DB.Tenant(ctx, sc, func(tx db.Tx) error {
			before, days, err := cutoff(ctx, tx, sc.TenantID)
			if n = 0; err != nil || days == 0 {
				return err
			}
			tag, err := tx.Exec(ctx, `UPDATE payment_links SET customer_notify_enc=NULL WHERE tenant_id=$1 AND environment=$2 AND id IN (
				SELECT id FROM payment_links WHERE tenant_id=$1 AND environment=$2 AND created_at < $3 AND customer_notify_enc IS NOT NULL LIMIT 1000)`,
				sc.TenantID, sc.Environment, before)
			n = tag.RowsAffected()
			return err
		}); err != nil || n < 1000 {
			return err
		}
	}
}
