package subscriptions

import (
	"context"
	"errors"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// Monthly recurring revenue. A subscription counts from its first billed period (trials and
// approvals do not) while it is active or past due, at the price of its next payment after its
// coupon's discount, normalised to a month. Every change is a movement (subscription_mrr_movements),
// written by save in the same transaction as the change, one per transaction: MRR at any moment is the sum of the
// movements before it. Prorated differences are one-off and do not count.
const (
	MRRNew          = "new"
	MRRExpansion    = "expansion"
	MRRContraction  = "contraction"
	MRRChurn        = "churn" // cancelled, completed, unpaid or paused
	MRRReactivation = "reactivation"
)

// monthsPer gives each billing frequency as a fraction of a month: num/den.
var monthsPer = map[string][2]int64{"daily": {365, 12}, "weekly": {13, 3}, "monthly": {1, 1}, "quarterly": {1, 3}, "half_yearly": {1, 6}, "yearly": {1, 12}}

// monthly normalises price, paid once a frequency, to a month, rounding half up (migration 0040
// computes the same).
func monthly(price int64, frequency string) int64 {
	f, ok := monthsPer[frequency]
	if !ok || price <= 0 {
		return 0
	}
	return (price*f[0]*2 + f[1]) / (2 * f[1])
}

// counts reports whether x contributes to MRR.
func (x *sub) counts() bool {
	return (x.Status == StatusActive || x.Status == StatusPastDue) && x.Cycles > 0
}

// currentMRR is what x contributes to MRR now.
func (x *sub) currentMRR(ctx context.Context, tx db.Tx) (int64, error) {
	if !x.counts() {
		return 0, nil
	}
	if err := x.loadCoupon(ctx, tx); err != nil {
		return 0, err
	}
	price := x.Amount
	if d := x.discount(price); d != nil {
		price += d.Amount
	}
	return monthly(price, x.Frequency), nil
}

// trackMRR records the change of x's MRR since it was last saved, as one movement. One change can
// save x more than once (resume sets it active, then settle finds a charge that went unpaid): the
// movement this x wrote earlier in the transaction is replaced, so that the change shows as what it
// did in the end, or as nothing.
func (s *Service) trackMRR(ctx context.Context, tx db.Tx, x *sub) error {
	now, err := x.currentMRR(ctx, tx)
	if err != nil || now == x.MRR {
		return err
	}
	prev := x.MRR
	if x.mrrMove != "" {
		if _, err := tx.Exec(ctx, `DELETE FROM subscription_mrr_movements WHERE id = $1 AND tenant_id = $2`, x.mrrMove, x.TenantID); err != nil {
			return err
		}
		prev, x.mrrMove = x.mrrBase, ""
	}
	if now == prev {
		x.MRR = now
		return nil
	}
	kind, subscribers := MRRExpansion, 0
	switch {
	case prev == 0:
		kind, subscribers = MRRNew, 1
		var before bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM subscription_mrr_movements WHERE subscription_id = $1 AND tenant_id = $2)`,
			x.ID, x.TenantID).Scan(&before); err != nil {
			return err
		}
		if before {
			kind = MRRReactivation
		}
	case now == 0:
		kind, subscribers = MRRChurn, -1
	case now < prev:
		kind = MRRContraction
	}
	id := ids.New(ids.MRRMovement)
	if _, err := tx.Exec(ctx, `INSERT INTO subscription_mrr_movements (id, tenant_id, environment, subscription_id, customer_id, plan_id,
		currency, kind, mrr_delta, mrr_after, subscriber_delta, status, occurred_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		id, x.TenantID, x.Environment, x.ID, x.CustomerID, x.PlanID, x.Currency, kind, now-prev, now, subscribers,
		x.Status, s.now()); err != nil {
		return err
	}
	x.MRR, x.mrrMove, x.mrrBase = now, id, prev
	return nil
}

// repairMRR saves subscriptions that keep an MRR their status does not count: replicas of the
// version before migration 0040 still run during a rolling upgrade and save subscriptions without
// it. save writes their churn. (A price or first period they wrote is corrected by the next save.)
func (s *Service) repairMRR(ctx context.Context) error {
	var list []struct {
		sc db.Scope
		id string
	}
	if err := s.DB.System(ctx, func(tx db.Tx) error {
		// The predicate is the one of the partial index subscriptions_mrr_stale (migration 0040).
		rows, err := tx.Query(ctx, `SELECT tenant_id, environment, id FROM subscriptions WHERE mrr > 0 AND status NOT IN ('active','past_due')
			ORDER BY id LIMIT 100`) // ordered: the planner then reads the index, which is empty, not the table
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x struct {
				sc db.Scope
				id string
			}
			if err := rows.Scan(&x.sc.TenantID, &x.sc.Environment, &x.id); err != nil {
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
			sub, err := lockSub(ctx, tx, x.sc, x.id)
			if err != nil || sub.MRR == 0 || sub.counts() {
				return err
			}
			return s.save(ctx, tx, sub)
		}); err != nil && !errors.Is(err, db.ErrNotFound) {
			return err
		}
	}
	return nil
}
