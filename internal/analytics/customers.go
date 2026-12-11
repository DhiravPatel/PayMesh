package analytics

import (
	"context"
	"strconv"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/stamp"
)

// TopCustomer is a customer by what they paid in the range. Names are not shown: they are
// encrypted; open the customer for them.
type TopCustomer struct {
	CustomerID    string     `json:"customer_id"`
	Reference     string     `json:"reference,omitempty"`
	Payments      int64      `json:"payments"`
	GrossVolume   int64      `json:"gross_volume"`
	LifetimeValue int64      `json:"lifetime_value"` // all their succeeded payments to date
	FirstPaidAt   stamp.Time `json:"first_paid_at"`
	LastPaidAt    stamp.Time `json:"last_paid_at"`
}

// CustomerAnalytics is GET /v1/admin/analytics/customers.
type CustomerAnalytics struct {
	Object   string     `json:"object"`
	Currency string     `json:"currency"`
	Timezone string     `json:"timezone"`
	From     stamp.Time `json:"from"`
	To       stamp.Time `json:"to"`
	// Paying customers had a succeeded payment in the range: new ones had their first then,
	// returning ones had paid before. Repeat customers paid more than once in the range.
	PayingCustomers    int64   `json:"paying_customers"`
	NewCustomers       int64   `json:"new_customers"`
	ReturningCustomers int64   `json:"returning_customers"`
	RepeatCustomers    int64   `json:"repeat_customers"`
	RepeatRate         float64 `json:"repeat_rate"` // repeat / paying
	// CustomersCreated counts the customer records created in the range.
	CustomersCreated int64 `json:"customers_created"`
	// Averages per paying customer, rounded down.
	RevenuePerCustomer   int64   `json:"revenue_per_customer"`
	PaymentsPerCustomer  float64 `json:"payments_per_customer"`
	AverageLifetimeValue int64   `json:"average_lifetime_value"`
	// Guest payments succeeded without a customer.
	GuestPayments  int64         `json:"guest_payments"`
	GuestVolume    int64         `json:"guest_volume"`
	CustomerVolume int64         `json:"customer_volume"`
	TopCustomers   []TopCustomer `json:"top_customers"`
	Label          string        `json:"label"`
}

// Customers computes who paid in [from, to) in a currency.
func (s *Service) Customers(ctx context.Context, sc db.Scope, p BusinessParams) (*CustomerAnalytics, error) {
	if err := checkRange(p.From, p.To); err != nil {
		return nil, err
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 10
	}
	out := &CustomerAnalytics{Object: "analytics_customers", From: stamp.At(p.From), To: stamp.At(p.To), TopCustomers: []TopCustomer{},
		Label: RecordsLabel}
	err := s.businessRead(ctx, sc, p.Currency, func(tx db.Tx, loc *time.Location, cur string) error {
		out.Currency, out.Timezone = cur, loc.String()
		// cur: what each customer paid in the range; life: all they paid to date, and when first.
		const cte = `WITH cur AS (
				SELECT customer_id, count(*) AS n, sum(amount_captured)::bigint AS amt, max(created_at) AS last_at FROM payments
				WHERE tenant_id=$1 AND environment=$2 AND currency=$3 AND created_at >= $4 AND created_at < $5
					AND status = 'succeeded' AND customer_id IS NOT NULL
				GROUP BY customer_id),
			life AS (
				SELECT p.customer_id, min(p.created_at) AS first_at, sum(p.amount_captured)::bigint AS amt FROM payments p
				WHERE p.tenant_id=$1 AND p.environment=$2 AND p.currency=$3 AND p.status = 'succeeded'
					AND p.customer_id IN (SELECT customer_id FROM cur)
				GROUP BY p.customer_id)`
		args := []any{sc.TenantID, sc.Environment, cur, p.From, p.To}
		var payments, lifetime int64
		if err := tx.QueryRow(ctx, cte+` SELECT count(*), count(*) FILTER (WHERE life.first_at >= $4), count(*) FILTER (WHERE cur.n > 1),
				coalesce(sum(cur.n), 0)::bigint, coalesce(sum(cur.amt), 0)::bigint, coalesce(sum(life.amt), 0)::bigint
			FROM cur JOIN life USING (customer_id)`, args...).Scan(&out.PayingCustomers, &out.NewCustomers, &out.RepeatCustomers,
			&payments, &out.CustomerVolume, &lifetime); err != nil {
			return err
		}
		out.ReturningCustomers = out.PayingCustomers - out.NewCustomers
		out.RepeatRate = rate(out.RepeatCustomers, out.PayingCustomers)
		if out.PayingCustomers > 0 {
			out.RevenuePerCustomer = out.CustomerVolume / out.PayingCustomers
			out.AverageLifetimeValue = lifetime / out.PayingCustomers
			out.PaymentsPerCustomer = round4(float64(payments) / float64(out.PayingCustomers))
		}
		if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(sum(amount_captured), 0)::bigint FROM payments
			WHERE tenant_id=$1 AND environment=$2 AND currency=$3 AND created_at >= $4 AND created_at < $5
				AND status = 'succeeded' AND customer_id IS NULL`, args...).Scan(&out.GuestPayments, &out.GuestVolume); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM customers WHERE tenant_id=$1 AND environment=$2 AND created_at >= $3 AND created_at < $4`,
			sc.TenantID, sc.Environment, p.From, p.To).Scan(&out.CustomersCreated); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, cte+` SELECT cur.customer_id, coalesce(c.reference, ''), cur.n, cur.amt, life.amt, life.first_at, cur.last_at
			FROM cur JOIN life USING (customer_id) LEFT JOIN customers c ON c.id = cur.customer_id
			ORDER BY cur.amt DESC, cur.customer_id LIMIT `+strconv.Itoa(limit), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t TopCustomer
			if err := rows.Scan(&t.CustomerID, &t.Reference, &t.Payments, &t.GrossVolume, &t.LifetimeValue, &t.FirstPaidAt, &t.LastPaidAt); err != nil {
				return err
			}
			out.TopCustomers = append(out.TopCustomers, t)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// FunnelStep is one step of a funnel; Rate is its count over the first step's.
type FunnelStep struct {
	Step  string  `json:"step"`
	Count int64   `json:"count"`
	Rate  float64 `json:"rate"`
}

// Funnel is GET /v1/admin/analytics/funnel: where payments are lost.
type Funnel struct {
	Object string     `json:"object"`
	From   stamp.Time `json:"from"`
	To     stamp.Time `json:"to"`
	// Checkout: sessions created → a payment was started → completed.
	Checkout []FunnelStep `json:"checkout"`
	// CheckoutClosed counts the sessions that expired or were cancelled without a payment.
	CheckoutClosed int64 `json:"checkout_closed"`
	// Payments: created → reached a provider → succeeded.
	Payments []FunnelStep `json:"payments"`
	// Drop-offs of the payments that reached a provider.
	Failed    int64 `json:"failed"`
	Abandoned int64 `json:"abandoned"` // expired or cancelled
	Pending   int64 `json:"pending"`   // not ended yet
	// RecoveredByRetry counts succeeded payments that needed more than one attempt (failover or
	// reattempt): money a single provider would have lost.
	RecoveredByRetry int64 `json:"recovered_by_retry"`
	// Payment links created in the range: paid in part or whole, completed.
	PaymentLinks []FunnelStep `json:"payment_links"`
	Label        string       `json:"label"`
}

func steps(names []string, counts []int64) []FunnelStep {
	out := make([]FunnelStep, len(names))
	for i, n := range names {
		out[i] = FunnelStep{Step: n, Count: counts[i], Rate: rate(counts[i], counts[0])}
		if i == 0 && counts[0] > 0 {
			out[i].Rate = 1
		}
	}
	return out
}

// Funnel computes the conversion funnels of [from, to). Counts, not amounts: every currency.
func (s *Service) Funnel(ctx context.Context, sc db.Scope, from, to time.Time) (*Funnel, error) {
	if err := checkRange(from, to); err != nil {
		return nil, err
	}
	out := &Funnel{Object: "analytics_funnel", From: stamp.At(from), To: stamp.At(to), Label: RecordsLabel}
	err := s.businessRead(ctx, sc, "", func(tx db.Tx, _ *time.Location, _ string) error {
		args := []any{sc.TenantID, sc.Environment, from, to}
		var created, started, completed int64
		if err := tx.QueryRow(ctx, `SELECT count(*),
				count(*) FILTER (WHERE cs.payment_id IS NOT NULL OR cs.status = 'complete' OR EXISTS (SELECT 1 FROM payments p
					WHERE p.tenant_id = cs.tenant_id AND p.environment = cs.environment AND p.checkout_session_id = cs.id)),
				count(*) FILTER (WHERE cs.status = 'complete'),
				count(*) FILTER (WHERE cs.status IN ('expired','cancelled') AND cs.payment_id IS NULL)
			FROM checkout_sessions cs WHERE cs.tenant_id=$1 AND cs.environment=$2 AND cs.created_at >= $3 AND cs.created_at < $4`,
			args...).Scan(&created, &started, &completed, &out.CheckoutClosed); err != nil {
			return err
		}
		out.Checkout = steps([]string{"created", "payment_started", "completed"}, []int64{created, started, completed})
		var payments, reached, succeeded int64
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE attempt_count > 0),
				count(*) FILTER (WHERE status = 'succeeded'),
				count(*) FILTER (WHERE status = 'failed' AND attempt_count > 0),
				count(*) FILTER (WHERE status IN ('expired','cancelled') AND attempt_count > 0),
				count(*) FILTER (WHERE status NOT IN ('succeeded','failed','expired','cancelled') AND attempt_count > 0),
				count(*) FILTER (WHERE status = 'succeeded' AND attempt_count > 1)
			FROM payments WHERE tenant_id=$1 AND environment=$2 AND created_at >= $3 AND created_at < $4`, args...).Scan(&payments, &reached,
			&succeeded, &out.Failed, &out.Abandoned, &out.Pending, &out.RecoveredByRetry); err != nil {
			return err
		}
		out.Payments = steps([]string{"created", "reached_provider", "succeeded"}, []int64{payments, reached, succeeded})
		var links, paid, done int64
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE amount_paid > 0 OR uses > 0 OR status = 'completed'), count(*) FILTER (WHERE status = 'completed')
			FROM payment_links WHERE tenant_id=$1 AND environment=$2 AND created_at >= $3 AND created_at < $4`, args...).Scan(&links, &paid, &done); err != nil {
			return err
		}
		out.PaymentLinks = steps([]string{"created", "paid", "completed"}, []int64{links, paid, done})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
