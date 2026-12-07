// Package backlog exports the gauges that describe what is waiting in the database: due jobs,
// undispatched outbox events, dead webhook deliveries and attempts with an unknown outcome (15
// §15.1.2).
//
// Every process samples them, api and worker alike, because a backlog matters most while the workers
// are down. All replicas therefore report the same database: queries take max by (label), never
// a sum over instances. A timer takes the samples, so the number of scrapes does not load the
// database, and each statement has a short timeout. When a sample fails or grows old its gauge
// disappears instead of showing a value that may have been healthy, and
// paymesh_metric_sample_errors_total counts it.
package backlog

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/metrics"
)

const (
	defaultInterval = 15 * time.Second
	defaultTimeout  = 2 * time.Second
	// maxCount bounds how many rows a sample counts, so that a huge backlog is still reported (as
	// this many) rather than timing out.
	maxCount = "100000"
)

// Sampler samples the gauges. Set the fields, call Register, then Run.
type Sampler struct {
	DB *db.DB
	// Kinds are the job kinds and Providers the adapter codes that report 0 when nothing waits:
	// an autoscaler needs a value to scale down on.
	Kinds     []string
	Providers []string
	Interval  time.Duration     // default 15 s
	Timeout   time.Duration     // per statement, default 2 s
	Registry  *metrics.Registry // default metrics.Default
	Log       *slog.Logger

	now     func() time.Time
	errors  *metrics.CounterVec
	samples []*sample
}

// sample is one gauge and its latest values by label (under "" for a gauge without labels).
type sample struct {
	name, query string
	zero        []string // labels that are 0 when the query returns no row for them
	labelled    bool
	failing     bool

	mu     sync.Mutex
	at     time.Time // zero: no valid values
	values map[string]float64
}

// Register declares the gauges. They have no samples until Run has read the database.
func (s *Sampler) Register() {
	if s.Interval <= 0 {
		s.Interval = defaultInterval
	}
	if s.Timeout <= 0 {
		s.Timeout = defaultTimeout
	}
	if s.Registry == nil {
		s.Registry = metrics.Default
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	if s.now == nil {
		s.now = time.Now
	}
	s.errors = s.Registry.NewCounterVec(metrics.SampleErrorsTotal, "Database-backed gauges that could not be sampled, by metric.", "metric")

	// Jobs a worker could start now. Index: jobs (run_at) WHERE failed_at IS NULL.
	jobs := s.add(metrics.JobsPending, `SELECT kind, count(*)::float8 FROM (
			SELECT kind FROM jobs WHERE failed_at IS NULL AND run_at <= now() AND (claimed_until IS NULL OR claimed_until < now()) LIMIT `+maxCount+`) j
		GROUP BY kind`, true, s.Kinds)
	s.Registry.NewGaugeSetFunc(metrics.JobsPending, "Due jobs waiting for a worker, by kind.", s.emit(jobs), "kind")

	// next_status_check_at IS NOT NULL keeps the scan to attempts in flight: the only index,
	// (next_status_check_at) WHERE status IN (...), also holds every attempt of a payment that was
	// cancelled while waiting for the customer. It leaves out attempts whose 7 days of automatic
	// inquiries ended (manual_review).
	unknown := s.add(metrics.AttemptsUnknown, `SELECT adapter_code, count(*)::float8 FROM (
			SELECT adapter_code FROM payment_attempts WHERE status = 'unknown' AND next_status_check_at IS NOT NULL LIMIT `+maxCount+`) a
		GROUP BY adapter_code`, true, s.Providers)
	s.Registry.NewGaugeSetFunc(metrics.AttemptsUnknown, "Attempts whose outcome is unknown and being resolved, by provider.", s.emit(unknown), "provider")

	// Index: outbox_events (created_at) WHERE dispatched_at IS NULL.
	lag := s.add(metrics.OutboxLagSeconds, `SELECT '', coalesce(greatest(extract(epoch FROM now() - min(created_at)), 0), 0)::float8
		FROM outbox_events WHERE dispatched_at IS NULL`, false, nil)
	s.Registry.NewGaugeSetFunc(metrics.OutboxLagSeconds, "Age of the oldest undispatched outbox event in seconds.", s.emit(lag))

	// Index: webhook_deliveries_dead.
	dlq := s.add(metrics.WebhookDLQSize, `SELECT '', count(*)::float8 FROM (
		SELECT 1 FROM webhook_deliveries WHERE status = 'dead' LIMIT `+maxCount+`) d`, false, nil)
	s.Registry.NewGaugeSetFunc(metrics.WebhookDLQSize, "Webhook deliveries in the dead-letter queue.", s.emit(dlq))
}

func (s *Sampler) add(name, query string, labelled bool, zero []string) *sample {
	sm := &sample{name: name, query: query, labelled: labelled, zero: zero}
	s.samples = append(s.samples, sm)
	s.errors.With(name) // at 0: Prometheus sees no increase in a series that starts at 1
	return sm
}

// emit returns the scrape function of a gauge. Values that missed several rounds are not reported:
// the sampler has stopped or hangs.
func (s *Sampler) emit(sm *sample) func(func(float64, ...string)) {
	return func(emit func(float64, ...string)) {
		sm.mu.Lock()
		defer sm.mu.Unlock()
		if sm.at.IsZero() || s.now().Sub(sm.at) > 4*s.Interval {
			return
		}
		for label, v := range sm.values {
			if sm.labelled {
				emit(v, label)
			} else {
				emit(v)
			}
		}
	}
}

// Run samples until ctx ends.
func (s *Sampler) Run(ctx context.Context) {
	t := time.NewTicker(s.Interval)
	defer t.Stop()
	for {
		s.Once(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once takes every sample. They are independent: one slow table does not hide the others.
func (s *Sampler) Once(ctx context.Context) {
	for _, sm := range s.samples {
		values, err := s.read(ctx, sm)
		if ctx.Err() != nil {
			return // shutting down
		}
		sm.mu.Lock()
		if err != nil {
			sm.at, sm.values = time.Time{}, nil
		} else {
			sm.at, sm.values = s.now(), values
		}
		sm.mu.Unlock()
		if err != nil {
			s.errors.With(sm.name).Inc()
			if !sm.failing { // once per outage, not every 15 s
				s.Log.Warn("metric cannot be sampled and is not exported", "metric", sm.name, "error", err)
			}
		}
		sm.failing = err != nil
	}
}

func (s *Sampler) read(ctx context.Context, sm *sample) (map[string]float64, error) {
	// The server stops the statement; the context also covers waiting for a connection.
	ctx, cancel := context.WithTimeout(ctx, 2*s.Timeout)
	defer cancel()
	var values map[string]float64
	err := s.DB.System(ctx, func(tx db.Tx) error {
		values = make(map[string]float64, len(sm.zero)+1)
		for _, l := range sm.zero {
			values[l] = 0
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1::bigint::text, true)`, s.Timeout.Milliseconds()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, sm.query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var label string
			var v float64
			if err := rows.Scan(&label, &v); err != nil {
				return err
			}
			values[label] = v
		}
		return rows.Err()
	})
	return values, err
}
