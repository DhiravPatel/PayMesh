package api

import (
	"context"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/metrics"
)

// requestLogRow is one request_logs row: metadata only. Request and response bodies are never
// stored here (they may hold personal data); the access log carries no bodies either.
type requestLogRow struct {
	ID             string
	TenantID       string
	Environment    string
	Method         string
	Path           string
	Status         int
	DurationMS     float64
	APIKeyID       string
	UserID         string
	IP             netip.Addr
	IdempotencyKey string
	ErrorCode      string
	ObjectID       string
	CreatedAt      time.Time
}

// requestLogWriter writes request_logs rows asynchronously in batches. The queue is bounded:
// when the database falls behind rows are dropped (and counted) rather than slowing requests.
type requestLogWriter struct {
	db      *db.DB
	log     *slog.Logger
	dropped *metrics.Counter

	mu     sync.RWMutex
	closed bool
	ch     chan requestLogRow
	done   chan struct{}
}

const (
	requestLogBatch = 200
	requestLogFlush = 500 * time.Millisecond
)

func newRequestLogWriter(d *db.DB, queue int, log *slog.Logger, dropped *metrics.Counter) *requestLogWriter {
	if queue <= 0 {
		queue = 4096
	}
	w := &requestLogWriter{db: d, log: log, dropped: dropped, ch: make(chan requestLogRow, queue), done: make(chan struct{})}
	go w.run()
	return w
}

func (w *requestLogWriter) enqueue(r requestLogRow) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return
	}
	select {
	case w.ch <- r:
	default:
		w.dropped.Inc()
	}
}

func (w *requestLogWriter) run() {
	defer close(w.done)
	t := time.NewTicker(requestLogFlush)
	defer t.Stop()
	batch := make([]requestLogRow, 0, requestLogBatch)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := w.insert(batch); err != nil {
			w.log.Warn("request log write failed", "rows", len(batch), "error", err)
			for _, r := range batch { // one bad row must not take the others with it
				if len(batch) == 1 || w.insert([]requestLogRow{r}) != nil {
					w.dropped.Inc()
				}
			}
		}
		batch = batch[:0]
	}
	for {
		select {
		case r, ok := <-w.ch:
			if !ok {
				flush()
				return
			}
			batch = append(batch, r)
			if len(batch) >= requestLogBatch {
				flush()
			}
		case <-t.C:
			flush()
		}
	}
}

// insert writes a batch in one transaction. Rows span tenants, so the transaction uses the
// system path (RLS bypass for this transaction only); every row carries its own tenant_id and
// environment, which the API reads back through tenant-scoped transactions.
func (w *requestLogWriter) insert(rows []requestLogRow) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return w.db.System(ctx, func(tx db.Tx) error {
		b := &pgx.Batch{}
		for _, r := range rows {
			var ip any
			if r.IP.IsValid() {
				ip = r.IP
			}
			b.Queue(`INSERT INTO request_logs (id, tenant_id, environment, method, path, status, duration_ms, api_key_id, user_id, ip,
				idempotency_key, error_code, object_id, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),NULLIF($9,''),$10,NULLIF($11,''),NULLIF($12,''),NULLIF($13,''),$14)
				ON CONFLICT (id) DO NOTHING`,
				r.ID, r.TenantID, r.Environment, r.Method, plainText(r.Path), r.Status, r.DurationMS, r.APIKeyID, r.UserID, ip,
				plainText(r.IdempotencyKey), r.ErrorCode, plainText(r.ObjectID), r.CreatedAt)
		}
		return tx.SendBatch(ctx, b).Close()
	})
}

// plainText drops what PostgreSQL refuses in a text; a path can hold any bytes.
func plainText(s string) string { return strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "") }

// close stops accepting rows and flushes the queue (bounded by ctx).
func (w *requestLogWriter) close(ctx context.Context) {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.ch)
	}
	w.mu.Unlock()
	select {
	case <-w.done:
	case <-ctx.Done():
	}
}
