package analytics

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/stamp"
)

// BreakerState is an open circuit breaker shown on the overview.
type BreakerState struct {
	ConnectionID string     `json:"connection_id"`
	Method       string     `json:"method"`
	Since        stamp.Time `json:"since"`
}

// Service serves analytics and maintains rollups.
type Service struct {
	DB  *db.DB
	Log *slog.Logger
	Now func() time.Time
	// Breakers overrides how open breakers are listed (for example from the live health
	// monitor). When nil, the persisted connection_health snapshot is used.
	Breakers func(ctx context.Context, tenantID, environment string) ([]BreakerState, error)
	// Lag is how old an ended attempt must be before the rollup folds it in (default 2 min).
	Lag time.Duration
	// BatchSize is the number of attempts folded per transaction (default 5000).
	BatchSize int
	// RollupBudget bounds one rollup job execution (default 50 s).
	RollupBudget time.Duration
}

// New returns an analytics service.
func New(d *db.DB, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{DB: d, Log: log, Lag: 2 * time.Minute, BatchSize: 5000, RollupBudget: 50 * time.Second}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Overview is the dashboard home (notes §6).
type Overview struct {
	Today                       Today          `json:"today"`
	ByMethod                    []MethodRate   `json:"by_method"`
	BreakersOpen                []BreakerState `json:"breakers_open"`
	UnknownOutcomes             int64          `json:"unknown_outcomes"`
	WebhookHealth               WebhookHealth  `json:"webhook_health"`
	ReconciliationDiscrepancies int64          `json:"reconciliation_discrepancies"`
}

// Today summarises payments created since local midnight in the tenant's time zone.
type Today struct {
	Payments        int64   `json:"payments"`
	AmountSucceeded int64   `json:"amount_succeeded"`
	Currency        string  `json:"currency"`
	SuccessRate     float64 `json:"success_rate"`
	Since           string  `json:"since"`
}

// MethodRate is today's conversion per method.
type MethodRate struct {
	Method      string  `json:"method"`
	SuccessRate float64 `json:"success_rate"`
	N           int64   `json:"n"`
}

// WebhookHealth counts outbound deliveries, and the endpoints PayMesh disabled automatically
// (07 §7.2.3: the owner is notified in the dashboard; see the home page).
type WebhookHealth struct {
	Pending           int64 `json:"pending"`
	Failed24h         int64 `json:"failed_24h"`
	DLQ               int64 `json:"dlq"`
	DisabledEndpoints int64 `json:"disabled_endpoints"`
}

// endedPayment is the conversion denominator (14 §14.3.1): payments that reached a provider
// and ended; requires_review blocks and validation failures never create attempts.
const endedPayment = `status IN ('succeeded','failed','expired','cancelled') AND attempt_count > 0`

// Overview computes the home overview.
func (s *Service) Overview(ctx context.Context, sc db.Scope) (*Overview, error) {
	out := &Overview{ByMethod: []MethodRate{}, BreakersOpen: []BreakerState{}}
	now := s.now()
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var tz, cur string
		if err := tx.QueryRow(ctx, `SELECT timezone, default_currency FROM tenants WHERE id=$1`, sc.TenantID).Scan(&tz, &cur); err != nil {
			return fmt.Errorf("analytics: tenant: %w", err)
		}
		loc, err := time.LoadLocation(tz)
		if err != nil {
			loc = time.UTC
		}
		l := now.In(loc)
		since := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc)
		out.Today.Currency, out.Today.Since = strings.TrimSpace(cur), since.Format(time.RFC3339)
		var succeeded, ended int64
		if err := tx.QueryRow(ctx, `SELECT count(*),
				coalesce(sum(amount_captured) FILTER (WHERE status = 'succeeded' AND currency = $5), 0),
				count(*) FILTER (WHERE status = 'succeeded'),
				count(*) FILTER (WHERE `+endedPayment+`)
			FROM payments WHERE tenant_id=$1 AND environment=$2 AND created_at >= $3 AND created_at < $4`,
			sc.TenantID, sc.Environment, since, now, cur).Scan(&out.Today.Payments, &out.Today.AmountSucceeded, &succeeded, &ended); err != nil {
			return err
		}
		out.Today.SuccessRate = rate(succeeded, ended)
		rows, err := tx.Query(ctx, `SELECT coalesce(method_type,''), count(*) FILTER (WHERE status = 'succeeded'), count(*) FILTER (WHERE `+endedPayment+`)
			FROM payments WHERE tenant_id=$1 AND environment=$2 AND created_at >= $3 AND created_at < $4
			GROUP BY 1 ORDER BY 3 DESC, 1`, sc.TenantID, sc.Environment, since, now)
		if err != nil {
			return err
		}
		for rows.Next() {
			var m MethodRate
			var ok int64
			if err := rows.Scan(&m.Method, &ok, &m.N); err != nil {
				rows.Close()
				return err
			}
			if m.Method == "" {
				continue
			}
			m.SuccessRate = rate(ok, m.N)
			out.ByMethod = append(out.ByMethod, m)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if s.Breakers == nil {
			// Replicas publish an open breaker every 10 s; an older row is left over from a process
			// that ended. An override is in its own column (internal/healthsync).
			rows, err := tx.Query(ctx, `SELECT connection_id, method, coalesce(opened_at, updated_at)
				FROM connection_health WHERE tenant_id=$1 AND environment=$2
					AND (override = 'forced_open' OR (override IS NULL AND breaker_state = 'open' AND updated_at > now() - interval '5 minutes'))
				ORDER BY 3, 1, 2`, sc.TenantID, sc.Environment)
			if err != nil {
				return err
			}
			for rows.Next() {
				var b BreakerState
				if err := rows.Scan(&b.ConnectionID, &b.Method, &b.Since); err != nil {
					rows.Close()
					return err
				}
				out.BreakersOpen = append(out.BreakersOpen, b)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM payments WHERE tenant_id=$1 AND environment=$2 AND outcome_uncertain`,
			sc.TenantID, sc.Environment).Scan(&out.UnknownOutcomes); err != nil {
			return err
		}
		// A failed delivery is tried again; a dead one is in the dead-letter queue until redelivered.
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status IN ('pending','failed')),
				count(*) FILTER (WHERE status IN ('failed','dead') AND coalesce(last_attempt_at, created_at) >= $3),
				count(*) FILTER (WHERE status = 'dead')
			FROM webhook_deliveries WHERE tenant_id=$1 AND environment=$2 AND status <> 'succeeded'`,
			sc.TenantID, sc.Environment, now.Add(-24*time.Hour)).Scan(&out.WebhookHealth.Pending, &out.WebhookHealth.Failed24h,
			&out.WebhookHealth.DLQ); err != nil {
			return err
		}
		// 'disabled' is only ever set by the automatic disable (pausing is 'paused').
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM webhook_endpoints WHERE tenant_id=$1 AND environment=$2 AND status = 'disabled'`,
			sc.TenantID, sc.Environment).Scan(&out.WebhookHealth.DisabledEndpoints); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM reconciliation_items WHERE tenant_id=$1 AND environment=$2 AND status='open'
			AND outcome <> 'matched'`, sc.TenantID, sc.Environment).Scan(&out.ReconciliationDiscrepancies)
	})
	if err != nil {
		return nil, err
	}
	if s.Breakers != nil {
		b, err := s.Breakers(ctx, sc.TenantID, sc.Environment)
		if err != nil {
			return nil, err
		}
		if b != nil {
			out.BreakersOpen = b
		}
	}
	return out, nil
}

func rate(k, n int64) float64 {
	if n <= 0 {
		return 0
	}
	return round4(float64(k) / float64(n))
}
