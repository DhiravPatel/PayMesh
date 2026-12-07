package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/tenant"
)

// JobCustomers is the daily customer retention pass.
const JobCustomers = "retention.customers"

// customerSettingGrace is how long a change of customer_retention_days waits before it erases
// anyone: a mistyped period can be corrected, an erasure cannot be undone.
const customerSettingGrace = 24 * time.Hour

// maxErasureFailures is how many erasures in a row may fail before the pass stops and the job
// runner retries it later (the database or the KEK is down). Fewer are skipped until the next day.
const maxErasureFailures = 10

// CustomerRetention erases customers without activity for the tenant's customer_retention_days
// (ASVS V8.3.8). Tenants without the setting keep every customer. Suspended and closed tenants
// are included: their customers' data does not outlive the period either.
type CustomerRetention struct {
	DB     *db.DB
	Eraser *Eraser
	Log    *slog.Logger
	// PageSize is the number of customers looked at per query (default 200).
	PageSize int
	// Budget bounds one run of the job (default 5 min); the next run continues where it stopped.
	Budget time.Duration
}

// Register installs the daily pass and the completion of interrupted erasures.
func (c *CustomerRetention) Register(r *jobs.Runner) {
	// One erasure may start just before the budget is spent.
	r.Handle(JobCustomers, c.budget()+eraseTimeout+time.Minute, c.handle)
	r.Every(jobs.Cron{Kind: JobCustomers, Interval: 24 * time.Hour})
	r.Handle(JobEraseCopies, eraseTimeout, c.Eraser.handleEraseCopies)
}

func (c *CustomerRetention) budget() time.Duration {
	if c.Budget > 0 {
		return c.Budget
	}
	return 5 * time.Minute
}

func (c *CustomerRetention) pageSize() int {
	if c.PageSize > 0 {
		return c.PageSize
	}
	return 200
}

// customerPass is the position of a pass and its counts so far. It is the job's payload, saved
// after every page, so that a pass continues after a spent budget, a failure or a crash.
type customerPass struct {
	TenantID    string    `json:"tenant_id,omitempty"`
	Environment string    `json:"environment,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitzero"`
	CustomerID  string    `json:"after_customer_id,omitempty"`
	Tenants     int       `json:"tenants,omitempty"` // tenant environments finished
	Erased      int       `json:"erased,omitempty"`
	// Guests: the customers of the environment are done, its payments without one are next.
	Guests    bool      `json:"guests,omitempty"`
	PaymentAt time.Time `json:"payment_at,omitzero"`
	PaymentID string    `json:"after_payment_id,omitempty"`
	Payments  int       `json:"payments,omitempty"` // guest payments erased
	Failed    int       `json:"failed,omitempty"`
}

// at moves the pass to the start of an environment.
func (p *customerPass) at(tenantID, environment string) {
	p.TenantID, p.Environment, p.UpdatedAt, p.CustomerID = tenantID, environment, time.Time{}, ""
	p.Guests, p.PaymentAt, p.PaymentID = false, time.Time{}, ""
}

func (c *CustomerRetention) handle(ctx context.Context, j *jobs.Job) error {
	var p customerPass
	if err := j.Decode(&p); err != nil {
		p = customerPass{}
	}
	done, err := c.run(ctx, &p, func(ctx context.Context) error {
		return c.DB.System(ctx, func(tx db.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE jobs SET payload=$2 WHERE id=$1`, j.ID, p)
			return err
		})
	})
	if err != nil {
		return err
	}
	if !done {
		return &jobs.RetryAfter{After: time.Second, Reason: "budget spent; continuing"}
	}
	if p.Tenants > 0 {
		c.Log.Info("customer retention: pass finished", "tenant_environments", p.Tenants, "erased", p.Erased, "guest_payments", p.Payments, "failed", p.Failed)
	}
	return nil
}

// run continues the pass at p until it is complete (true) or the budget is spent (false).
// save stores p.
func (c *CustomerRetention) run(ctx context.Context, p *customerPass, save func(context.Context) error) (bool, error) {
	deadline := time.Now().Add(c.budget())
	scopes, err := c.scopes(ctx)
	if err != nil {
		return false, err
	}
	failures := 0
	for _, sc := range scopes {
		switch at := (db.Scope{TenantID: p.TenantID, Environment: p.Environment}); {
		case sc.TenantID < at.TenantID || (sc.TenantID == at.TenantID && sc.Environment < at.Environment):
			continue // finished earlier in this pass
		case sc != at:
			p.at(sc.TenantID, sc.Environment)
		}
		for !p.Guests {
			page, err := c.page(ctx, sc, p)
			if err != nil {
				return false, fmt.Errorf("customer retention of %s/%s: %w", sc.TenantID, sc.Environment, err)
			}
			if len(page) == 0 {
				p.Guests = true
				break
			}
			for i, cu := range page {
				// Not before the first customer of a page, so that every run makes progress.
				if i > 0 && time.Now().After(deadline) {
					break
				}
				if err := ctx.Err(); err != nil {
					return false, errors.Join(err, save(context.WithoutCancel(ctx)))
				}
				p.UpdatedAt, p.CustomerID = cu.updatedAt, cu.id
				if cu.needed {
					continue
				}
				erased, err := c.erase(ctx, sc, cu.id)
				if erased {
					p.Erased++
				}
				if err == nil {
					failures = 0
					continue
				}
				c.Log.Error("customer retention: erasure failed", "tenant_id", sc.TenantID, "environment", sc.Environment,
					"customer_id", cu.id, "anonymised", erased, "error", err)
				p.Failed++
				if failures++; failures >= maxErasureFailures {
					return false, errors.Join(fmt.Errorf("customer retention: %d erasures in a row failed: %w", failures, err),
						save(context.WithoutCancel(ctx)))
				}
			}
			if err := save(ctx); err != nil {
				return false, err
			}
			if time.Now().After(deadline) {
				return false, nil
			}
		}
		done, err := c.guests(ctx, sc, p, deadline, save)
		if err == nil && done {
			err = c.linkContacts(ctx, sc)
		}
		if err != nil {
			return false, fmt.Errorf("customer retention of %s/%s: %w", sc.TenantID, sc.Environment, err)
		}
		if !done {
			return false, nil
		}
		p.Tenants++
		// Past every customer, so that a retry does not count this environment again.
		p.at(sc.TenantID, sc.Environment+"~")
	}
	return true, nil
}

// scopes lists the environments of the tenants that set customer_retention_days, in the order
// a pass visits them. Go and PostgreSQL may order text differently, so the ids are compared as
// bytes (COLLATE "C").
func (c *CustomerRetention) scopes(ctx context.Context) ([]db.Scope, error) {
	var out []db.Scope
	err := c.DB.System(ctx, func(tx db.Tx) error {
		out = nil
		rows, err := tx.Query(ctx, `SELECT id, settings FROM tenants WHERE settings ? 'customer_retention_days' ORDER BY id COLLATE "C"`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var raw []byte
			if err := rows.Scan(&id, &raw); err != nil {
				return err
			}
			s, err := tenant.ParseSettings(raw)
			if err != nil {
				c.Log.Error("customer retention: tenant skipped, its settings are invalid", "tenant_id", id, "error", err)
				continue
			}
			if s.CustomerRetentionDays > 0 {
				out = append(out, db.Scope{TenantID: id, Environment: "live"}, db.Scope{TenantID: id, Environment: "test"})
			}
		}
		return rows.Err()
	})
	return out, err
}

// retentionDays returns the tenant's setting as it is now, or 0 when nobody may be erased: the
// setting is off, or it changed within customerSettingGrace.
func retentionDays(ctx context.Context, tx db.Tx, tenantID string) (int, error) {
	var raw []byte
	var changed bool
	if err := tx.QueryRow(ctx, `SELECT t.settings, EXISTS (SELECT 1 FROM audit_events a WHERE a.tenant_id=$1
			AND a.action='tenant.dangerous_setting_changed' AND a.details->>'setting'='customer_retention_days'
			AND a.created_at > now() - make_interval(secs => $2))
		FROM tenants t WHERE t.id=$1`, tenantID, customerSettingGrace.Seconds()).Scan(&raw, &changed); err != nil {
		return 0, err
	}
	s, err := tenant.ParseSettings(raw)
	if err != nil || changed {
		return 0, err
	}
	return s.CustomerRetentionDays, nil
}

// customerNeeded is true for a customer c that must be kept: there was activity at or after the
// cutoff $3, or something about it is still open. $1 and $2 are the tenant and environment.
//
// Every status list names the final states, so an unknown state keeps the customer. Payments
// count when they name the customer or use one of its saved methods. Abandoned payments end as
// expired with their last attempt left at requires_action, which is therefore final here;
// an attempt left at processing is not, because the provider may hold the customer's money.
const customerNeeded = `(
	c.created_at >= $3 OR c.updated_at >= $3
	OR EXISTS (SELECT 1 FROM mandates m WHERE m.tenant_id=$1 AND m.environment=$2 AND m.customer_id=c.id
		AND (m.status NOT IN ('revoked','expired','failed') OR m.created_at >= $3 OR m.updated_at >= $3))
	OR EXISTS (SELECT 1 FROM checkout_sessions s WHERE s.tenant_id=$1 AND s.environment=$2 AND s.customer_id=c.id
		AND (s.status NOT IN ('complete','expired','cancelled') OR s.created_at >= $3 OR s.updated_at >= $3))
	OR EXISTS (SELECT 1 FROM payment_method_tokens t WHERE t.tenant_id=$1 AND t.environment=$2 AND t.customer_id=c.id AND t.created_at >= $3)
	OR EXISTS (SELECT 1 FROM sticky_routes r WHERE r.tenant_id=$1 AND r.environment=$2 AND r.customer_id=c.id AND r.updated_at >= $3)
	OR EXISTS (SELECT 1 FROM (
			SELECT p.* FROM payments p WHERE p.tenant_id=$1 AND p.environment=$2 AND p.customer_id=c.id
			UNION ALL
			SELECT p.* FROM payment_method_tokens t JOIN payments p ON p.tenant_id=$1 AND p.environment=$2 AND p.token_id=t.id
			WHERE t.tenant_id=$1 AND t.environment=$2 AND t.customer_id=c.id
		) p WHERE ` + paymentNeeded + `)
)`

// paymentNeeded is the part of customerNeeded about one payment p.
const paymentNeeded = `(p.created_at >= $3 OR p.updated_at >= $3
		OR p.status NOT IN ('succeeded','failed','cancelled','expired') OR p.outcome_uncertain OR p.amount_refund_pending > 0
		OR EXISTS (SELECT 1 FROM payment_attempts a WHERE a.tenant_id=$1 AND a.payment_id=p.id AND (
			a.status NOT IN ('requires_action','authorized','succeeded','failed','cancelled','expired') OR a.updated_at >= $3
			-- Charged twice and not refunded: the customer is owed money.
			OR (a.duplicate_capture AND a.status='succeeded' AND NOT EXISTS (SELECT 1 FROM refunds r
				WHERE r.tenant_id=$1 AND r.payment_id=p.id AND r.attempt_id=a.id AND r.status='succeeded'))
			OR EXISTS (SELECT 1 FROM reconciliation_items i WHERE i.tenant_id=$1 AND i.environment=$2 AND i.status='open' AND i.paymesh_object_id=a.id)))
		OR EXISTS (SELECT 1 FROM refunds r WHERE r.tenant_id=$1 AND r.payment_id=p.id AND (
			r.status NOT IN ('succeeded','failed','cancelled') OR r.created_at >= $3 OR r.updated_at >= $3
			OR EXISTS (SELECT 1 FROM reconciliation_items i WHERE i.tenant_id=$1 AND i.environment=$2 AND i.status='open' AND i.paymesh_object_id=r.id)))
		OR EXISTS (SELECT 1 FROM disputes d WHERE d.tenant_id=$1 AND d.payment_id=p.id AND (
			d.status NOT IN ('won','lost','accepted','warning_closed') OR d.created_at >= $3 OR d.updated_at >= $3 OR d.closed_at >= $3))
		OR EXISTS (SELECT 1 FROM checkout_sessions s WHERE s.tenant_id=$1 AND s.id=p.checkout_session_id
			AND (s.status NOT IN ('complete','expired','cancelled') OR s.updated_at >= $3)))`

type retentionCustomer struct {
	id        string
	updatedAt time.Time
	needed    bool
}

// page returns the next customers after p that were not changed since the cutoff, oldest first.
func (c *CustomerRetention) page(ctx context.Context, sc db.Scope, p *customerPass) ([]retentionCustomer, error) {
	var out []retentionCustomer
	err := c.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		out = nil
		before, days, err := cutoff(ctx, tx, sc.TenantID)
		if err != nil || days == 0 {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT c.id, c.updated_at, `+customerNeeded+` FROM customers c
			WHERE c.tenant_id=$1 AND c.environment=$2 AND c.anonymised_at IS NULL AND c.updated_at < $3 AND (c.updated_at, c.id) > ($4, $5)
			ORDER BY c.updated_at, c.id LIMIT $6`, sc.TenantID, sc.Environment, before, p.UpdatedAt, p.CustomerID, c.pageSize())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r retentionCustomer
			if err := rows.Scan(&r.id, &r.updatedAt, &r.needed); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// cutoff returns the time before which a customer's last activity must lie, and the retention
// period in days (0: erase nobody). It uses the database clock, which also wrote the timestamps
// it is compared with.
func cutoff(ctx context.Context, tx db.Tx, tenantID string) (before time.Time, days int, err error) {
	if days, err = retentionDays(ctx, tx, tenantID); err != nil || days <= 0 {
		return time.Time{}, 0, err
	}
	err = tx.QueryRow(ctx, `SELECT now() - make_interval(days => $1)`, days).Scan(&before)
	return before, days, err
}

var errCustomerNeeded = errors.New("the customer is still needed")

// erase erases one customer unless it turns out to be needed after all. erased is also true
// when the customer was anonymised but removing the copies failed: JobEraseCopies completes it.
func (c *CustomerRetention) erase(ctx context.Context, sc db.Scope, id string) (erased bool, err error) {
	var days int
	cu, _, err := c.Eraser.Erase(ctx, sc, id, EraseParams{
		// Checked again with the customer row locked: payments, mandates and checkout sessions
		// lock it (FOR SHARE) when they attach the customer, so one created at the same time is
		// either seen here or refuses the anonymised customer.
		Check: func(ctx context.Context, tx db.Tx) error {
			var n int
			err := tx.QueryRow(ctx, `SELECT 1 FROM customers WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND anonymised_at IS NULL FOR UPDATE`,
				id, sc.TenantID, sc.Environment).Scan(&n)
			if errors.Is(db.NotFound(err), db.ErrNotFound) {
				return errCustomerNeeded // erased meanwhile
			}
			if err != nil {
				return err
			}
			// A payment can use a saved method without naming the customer: it locks the method
			// (customers.ResolveTokenForShare).
			if _, err := tx.Exec(ctx, `SELECT 1 FROM payment_method_tokens WHERE tenant_id=$1 AND environment=$2 AND customer_id=$3 ORDER BY id FOR UPDATE`,
				sc.TenantID, sc.Environment, id); err != nil {
				return err
			}
			var before time.Time
			if before, days, err = cutoff(ctx, tx, sc.TenantID); err != nil {
				return err
			}
			if days == 0 {
				return errCustomerNeeded // the setting changed meanwhile
			}
			needed := true
			if err := tx.QueryRow(ctx, `SELECT `+customerNeeded+` FROM customers c WHERE c.tenant_id=$1 AND c.environment=$2 AND c.id=$4`,
				sc.TenantID, sc.Environment, before, id).Scan(&needed); err != nil {
				return err
			}
			if needed {
				return errCustomerNeeded
			}
			return nil
		},
		Audit: func(ctx context.Context, tx db.Tx) error {
			_, err := audit.Write(ctx, tx, audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: audit.ActorSystem,
				ActorID: JobCustomers, Action: "customer.anonymised", ObjectType: "customer", ObjectID: id,
				Details: map[string]any{"reason": "retention", "customer_retention_days": days}})
			return err
		},
	})
	if errors.Is(err, errCustomerNeeded) {
		return false, nil
	}
	return cu != nil, err
}
