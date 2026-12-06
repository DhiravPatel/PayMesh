package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/routing"
)

// JobRollup is the cron job that folds ended attempts into analytics_rollups.
const JobRollup = "analytics.rollup"

// cursorName is the analytics_cursor row of the attempt rollup. Its (last_event_created_at,
// last_event_id) pair is the (completed_at, id) of the last attempt folded in.
const cursorName = "rollup:attempts"

// Granularities written by the rollup. Minute rows serve short-range time series and are kept
// briefly (retention); hour rows serve summaries; day rows serve long ranges.
var granularities = []string{"minute", "hour", "day"}

// Register installs the rollup job (every minute).
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobRollup, 5*time.Minute, func(ctx context.Context, _ *jobs.Job) error {
		_, err := s.Rollup(ctx)
		return err
	})
	r.Every(jobs.Cron{Kind: JobRollup, Interval: time.Minute})
}

type rollupKey struct {
	tenant, env, gran string
	bucket            time.Time
	conn, method, cur string
}

type agg struct {
	total, succeeded, failed, declined, abandoned, providerErrors, failovers, unknown int64
	amountSucceeded, feesEstimated                                                    int64
	latencyCount, latencySum                                                          int64
	hist                                                                              []int64
}

// endedAttempt is one ended attempt read by the rollup.
type endedAttempt struct {
	id, tenant, env, conn, method, currency, status, category string
	failover, wasUnknown                                      bool
	amount, captured                                          int64
	latency                                                   *int64
	completed                                                 time.Time
	network, cardType, country                                string
}

// truncate returns the bucket start of t for a granularity (UTC).
func truncate(t time.Time, gran string) time.Time {
	t = t.UTC()
	switch gran {
	case "minute":
		return t.Truncate(time.Minute)
	case "hour":
		return t.Truncate(time.Hour)
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// fold adds one ended attempt to the aggregates of every granularity.
func fold(aggs map[rollupKey]*agg, a endedAttempt, fees map[string][]routing.FeeRule) {
	var fee int64
	feeOK := false
	if a.status == string(sdk.AttemptSucceeded) {
		amt := a.amount
		if a.captured > 0 {
			amt = a.captured
		}
		fee, feeOK = routing.EstimateFee(fees[a.conn], routing.Context{Amount: amt, Currency: a.currency,
			MethodType: sdk.MethodType(a.method), CardNetwork: a.network, CardType: a.cardType, CardCountry: a.country})
	}
	for _, g := range granularities {
		k := rollupKey{tenant: a.tenant, env: a.env, gran: g, bucket: truncate(a.completed, g), conn: a.conn, method: a.method, cur: a.currency}
		x := aggs[k]
		if x == nil {
			x = &agg{hist: make([]int64, HistBuckets)}
			aggs[k] = x
		}
		x.total++
		switch {
		case a.status == string(sdk.AttemptSucceeded):
			x.succeeded++
			if a.captured > 0 {
				x.amountSucceeded += a.captured
			} else {
				x.amountSucceeded += a.amount
			}
			if feeOK {
				x.feesEstimated += fee
			}
		case a.category == string(sdk.CatCustomerAbandoned):
			// Abandonment is excluded from the provider success rate denominator (14 §14.3.1).
			x.abandoned++
		default:
			x.failed++
			if a.category == string(sdk.CatDeclined) {
				x.declined++
			}
		}
		if a.category == string(sdk.CatProviderError) {
			x.providerErrors++
		}
		if a.failover {
			x.failovers++
		}
		if a.wasUnknown {
			x.unknown++
		}
		if a.latency != nil && *a.latency >= 0 {
			x.latencyCount++
			x.latencySum += *a.latency
			x.hist[LatencyBucket(*a.latency)]++
		}
	}
}

const upsertRollup = `INSERT INTO analytics_rollups (tenant_id, environment, granularity, bucket, kind, connection_id, method, currency,
		total, succeeded, failed, declined, abandoned, provider_errors, failovers, unknown, amount_succeeded, fees_estimated,
		latency_count, latency_sum_ms, latency_hist)
	VALUES ($1,$2,$3,$4,'attempt',$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
	ON CONFLICT (tenant_id, environment, granularity, bucket, kind, connection_id, method, currency) DO UPDATE SET
		total = analytics_rollups.total + EXCLUDED.total,
		succeeded = analytics_rollups.succeeded + EXCLUDED.succeeded,
		failed = analytics_rollups.failed + EXCLUDED.failed,
		declined = analytics_rollups.declined + EXCLUDED.declined,
		abandoned = analytics_rollups.abandoned + EXCLUDED.abandoned,
		provider_errors = analytics_rollups.provider_errors + EXCLUDED.provider_errors,
		failovers = analytics_rollups.failovers + EXCLUDED.failovers,
		unknown = analytics_rollups.unknown + EXCLUDED.unknown,
		amount_succeeded = analytics_rollups.amount_succeeded + EXCLUDED.amount_succeeded,
		fees_estimated = analytics_rollups.fees_estimated + EXCLUDED.fees_estimated,
		latency_count = analytics_rollups.latency_count + EXCLUDED.latency_count,
		latency_sum_ms = analytics_rollups.latency_sum_ms + EXCLUDED.latency_sum_ms,
		latency_hist = (SELECT array_agg(coalesce(x, 0) + coalesce(y, 0) ORDER BY i)
			FROM unnest(analytics_rollups.latency_hist, EXCLUDED.latency_hist) WITH ORDINALITY AS u(x, y, i))`

// Rollup folds attempts that ended since the cursor into analytics_rollups and returns how
// many were processed. Each batch updates the rollups and advances the cursor in one
// transaction, so every attempt is counted exactly once even across crashes.
//
// Attempts are read in (completed_at, id) order and only once they are older than Lag: an
// attempt's completed_at is assigned just before its transaction commits, so a short lag keeps
// a slow commit from landing behind the cursor. An attempt whose outcome changes after it
// ended (a late success after failure) is counted again in the bucket of its new completion.
func (s *Service) Rollup(ctx context.Context) (int, error) {
	total := 0
	deadline := time.Now().Add(s.RollupBudget)
	for {
		n, err := s.rollupBatch(ctx)
		total += n
		if err != nil || n < s.BatchSize || time.Now().After(deadline) {
			return total, err
		}
	}
}

func (s *Service) rollupBatch(ctx context.Context) (int, error) {
	n := 0
	err := s.DB.System(ctx, func(tx db.Tx) error {
		var curAt time.Time
		var curID string
		err := tx.QueryRow(ctx, `SELECT last_event_created_at, last_event_id FROM analytics_cursor WHERE name=$1 FOR UPDATE`, cursorName).
			Scan(&curAt, &curID)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := tx.Exec(ctx, `INSERT INTO analytics_cursor (name, last_event_created_at, last_event_id)
				VALUES ($1, 'epoch', '') ON CONFLICT DO NOTHING`, cursorName); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT last_event_created_at, last_event_id FROM analytics_cursor WHERE name=$1 FOR UPDATE`,
				cursorName).Scan(&curAt, &curID); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT a.id, a.tenant_id, a.environment, a.connection_id, coalesce(a.method_type,''), a.currency, a.status,
				coalesce(a.failure_category,''), a.failover_reason IS NOT NULL,
				EXISTS (SELECT 1 FROM attempt_observations o WHERE o.attempt_id = a.id AND o.state = 'unknown' AND o.applied),
				a.amount, a.amount_captured, a.latency_ms, a.completed_at,
				coalesce(a.method_details->>'card_network',''), coalesce(a.method_details->>'card_type',''),
				coalesce(a.method_details->>'card_issuer_country','')
			FROM payment_attempts a
			WHERE a.completed_at IS NOT NULL AND (a.completed_at, a.id) > ($1, $2) AND a.completed_at < $3
			ORDER BY a.completed_at, a.id LIMIT $4`, curAt, curID, s.now().Add(-s.Lag), s.BatchSize)
		if err != nil {
			return err
		}
		var batch []endedAttempt
		for rows.Next() {
			var a endedAttempt
			var lat *int32
			if err := rows.Scan(&a.id, &a.tenant, &a.env, &a.conn, &a.method, &a.currency, &a.status, &a.category, &a.failover,
				&a.wasUnknown, &a.amount, &a.captured, &lat, &a.completed, &a.network, &a.cardType, &a.country); err != nil {
				rows.Close()
				return err
			}
			a.currency = strings.TrimSpace(a.currency)
			if lat != nil {
				v := int64(*lat)
				a.latency = &v
			}
			batch = append(batch, a)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		fees, err := loadFees(ctx, tx, batch)
		if err != nil {
			return err
		}
		aggs := map[rollupKey]*agg{}
		for _, a := range batch {
			fold(aggs, a, fees)
		}
		b := &pgx.Batch{}
		for k, x := range aggs {
			b.Queue(upsertRollup, k.tenant, k.env, k.gran, k.bucket, k.conn, k.method, k.cur, x.total, x.succeeded, x.failed, x.declined,
				x.abandoned, x.providerErrors, x.failovers, x.unknown, x.amountSucceeded, x.feesEstimated, x.latencyCount, x.latencySum, x.hist)
		}
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return fmt.Errorf("analytics: upsert rollups: %w", err)
		}
		last := batch[len(batch)-1]
		if _, err := tx.Exec(ctx, `UPDATE analytics_cursor SET last_event_created_at=$2, last_event_id=$3 WHERE name=$1`,
			cursorName, last.completed, last.id); err != nil {
			return err
		}
		n = len(batch)
		return nil
	})
	return n, err
}

func loadFees(ctx context.Context, tx db.Tx, batch []endedAttempt) (map[string][]routing.FeeRule, error) {
	seen := map[string]bool{}
	var idList []string
	for _, a := range batch {
		if !seen[a.conn] {
			seen[a.conn] = true
			idList = append(idList, a.conn)
		}
	}
	rows, err := tx.Query(ctx, `SELECT id, fees FROM provider_connections WHERE id = ANY($1)`, idList)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]routing.FeeRule{}
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var rules []routing.FeeRule
		if json.Unmarshal(raw, &rules) == nil {
			out[id] = rules
		}
	}
	return out, rows.Err()
}
