package webhooks

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

// Server-Sent Events design (GET /v1/events/stream, used by `paymesh listen`, 07 §7.3):
//
//   - Wake-ups come from PostgreSQL LISTEN on the channel outbox.Emit already notifies
//     ("paymesh_outbox", payload = tenant id). One listener connection per process is held
//     only while at least one stream is open, and fans wake-ups out to that tenant's streams.
//   - Each wake-up (and a 5 s fallback tick, because notifications are not durable) runs a
//     short read-only query; no transaction stays open between polls.
//   - Events become visible in commit order, which differs from created_at order (created_at
//     is the transaction's start time). Every poll therefore re-reads a 60 s look-back window
//     and skips ids already sent, so an event committed late by a slow transaction is still
//     streamed exactly once.
//   - Heartbeat comments every 15 s keep proxies from closing idle streams; clients resume
//     with Last-Event-ID.
const (
	streamLookback  = 60 * time.Second
	streamFallback  = 5 * time.Second
	streamHeartbeat = 15 * time.Second
	streamMaxAge    = 10 * time.Minute
	streamPage      = 200
	outboxChannel   = "paymesh_outbox"
	// streamSeedLimit bounds the ids a new stream marks as seen (a minute of events); a tenant
	// writing more than that per minute may see a few older events once on connect.
	streamSeedLimit = 20000
)

// Open streams per process: each one runs a query on every wake-up of its tenant, so one key
// opening hundreds would turn each outbox notification into hundreds of queries. The caps are per
// process; with N replicas a caller can hold up to N times as many.
var (
	streamsPerCaller = 5  // per API key or dashboard user
	streamsPerScope  = 20 // per tenant and environment
)

// hub multiplexes one LISTEN connection to the open streams.
type hub struct {
	s      *Service
	mu     sync.Mutex
	subs   map[*subscriber]struct{}
	cancel context.CancelFunc
	done   chan struct{}
	open   map[string]int // open streams by "scope|..." and "caller|..." key
}

type subscriber struct {
	tenant string
	wake   chan struct{}
}

func newHub(s *Service) *hub {
	return &hub{s: s, subs: map[*subscriber]struct{}{}, open: map[string]int{}}
}

// admit takes a stream place of the scope and of the caller (an empty caller is only counted in
// the scope). release gives both back; ok is false when either is full.
func (h *hub) admit(scope, caller string) (release func(), ok bool) {
	keys := []string{"scope|" + scope}
	limits := []int{streamsPerScope}
	if caller != "" {
		keys, limits = append(keys, "caller|"+caller), append(limits, streamsPerCaller)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, k := range keys {
		if h.open[k] >= limits[i] {
			return nil, false
		}
	}
	for _, k := range keys {
		h.open[k]++
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			for _, k := range keys {
				if h.open[k]--; h.open[k] <= 0 {
					delete(h.open, k)
				}
			}
		})
	}, true
}

// streamCaller identifies the credential of a stream for its cap.
func streamCaller(p *auth.Principal) string {
	switch {
	case p == nil:
		return ""
	case p.KeyID != "":
		return "key|" + p.KeyID
	case p.UserID != "":
		return "user|" + p.UserID
	}
	return ""
}

func (h *hub) subscribe(tenant string) *subscriber {
	sub := &subscriber{tenant: tenant, wake: make(chan struct{}, 1)}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.subs[sub] = struct{}{}
	if h.cancel == nil {
		ctx, cancel := context.WithCancel(context.Background())
		h.cancel, h.done = cancel, make(chan struct{})
		go h.listen(ctx, h.done)
	}
	return sub
}

func (h *hub) unsubscribe(sub *subscriber) {
	h.mu.Lock()
	delete(h.subs, sub)
	var cancel context.CancelFunc
	if len(h.subs) == 0 && h.cancel != nil {
		cancel = h.cancel
		h.cancel = nil
	}
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (h *hub) notify(tenant string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.tenant == tenant {
			select {
			case sub.wake <- struct{}{}:
			default:
			}
		}
	}
}

func (h *hub) listen(ctx context.Context, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		conn, err := h.s.db.Pool.Acquire(ctx)
		if err != nil {
			sleepCtx(ctx, 2*time.Second)
			continue
		}
		if _, err := conn.Exec(ctx, `LISTEN `+outboxChannel); err != nil {
			conn.Release()
			sleepCtx(ctx, 2*time.Second)
			continue
		}
		for ctx.Err() == nil {
			n, err := conn.Conn().WaitForNotification(ctx)
			if err != nil {
				break
			}
			h.notify(n.Payload)
		}
		// UNLISTEN before the connection returns to the pool; a broken connection is
		// destroyed instead.
		uctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if _, err := conn.Exec(uctx, `UNLISTEN `+outboxChannel); err != nil {
			_ = conn.Conn().Close(uctx)
		}
		cancel()
		conn.Release()
	}
}

// streamState tracks what a stream has sent.
type streamState struct {
	cursor time.Time            // newest created_at sent (or start)
	seen   map[string]time.Time // ids sent within the look-back window
}

func (st *streamState) prune() {
	floor := st.cursor.Add(-2 * streamLookback)
	for id, at := range st.seen {
		if at.Before(floor) {
			delete(st.seen, id)
		}
	}
}

// fetch returns unseen events of the scope from the look-back window, oldest first.
// p restricts the events to the types it may read (readableClause).
func (s *Service) fetchStream(ctx context.Context, sc db.Scope, p *auth.Principal, st *streamState, types []string) ([]*storedEvent, string, error) {
	var out []*storedEvent
	var version string
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		version = s.tenantAPIVersion(ctx, tx, sc.TenantID)
		after, afterID := st.cursor.Add(-streamLookback), ""
		for {
			args := []any{sc.TenantID, sc.Environment, testObjectType, after, afterID}
			q := `SELECT ` + eventColumns + ` FROM outbox_events WHERE tenant_id = $1 AND environment = $2 AND object_type <> $3
				AND (created_at, id) > ($4, $5)`
			q += typeClause(types, &args)
			q += readableClause(p, &args)
			args = append(args, streamPage)
			q += ` ORDER BY created_at, id LIMIT $` + itoa(len(args))
			rows, err := tx.Query(ctx, q, args...)
			if err != nil {
				return err
			}
			n := 0
			for rows.Next() {
				e, err := scanEvent(rows)
				if err != nil {
					rows.Close()
					return err
				}
				n++
				after, afterID = e.CreatedAt, e.ID
				if _, dup := st.seen[e.ID]; !dup {
					out = append(out, e)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if n < streamPage || len(out) >= 1000 {
				return nil
			}
		}
	})
	return out, version, err
}

// seed marks events already in the look-back window as seen so a new stream starts with new
// events only. With Last-Event-ID, events up to and including that one are treated as seen.
func (s *Service) seedStream(ctx context.Context, sc db.Scope, st *streamState, lastID string) error {
	return s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		upTo := ""
		if lastID != "" {
			var at time.Time
			err := tx.QueryRow(ctx, `SELECT created_at FROM outbox_events WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				lastID, sc.TenantID, sc.Environment).Scan(&at)
			if err == nil {
				st.cursor, upTo = at, lastID
			}
		}
		q := `SELECT id, created_at FROM outbox_events WHERE tenant_id = $1 AND environment = $2 AND created_at > $3`
		args := []any{sc.TenantID, sc.Environment, st.cursor.Add(-streamLookback)}
		if upTo != "" {
			q += ` AND (created_at, id) <= ($4, $5)`
			args = append(args, st.cursor, upTo)
		}
		rows, err := tx.Query(ctx, q+` LIMIT `+itoa(streamSeedLimit), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var at time.Time
			if err := rows.Scan(&id, &at); err != nil {
				return err
			}
			st.seen[id] = at
		}
		return rows.Err()
	})
}

// streamEvents serves GET /v1/events/stream?type=payment.*&type=refund.succeeded as
// text/event-stream. Each message: "id: evt_...", "event: <type>", "data: <event JSON>".
func (s *Service) streamEvents(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeEventsRead); err != nil {
		return err
	}
	f, err := parseEventFilter(r)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	release, ok := s.hub.admit(sc.TenantID+"|"+sc.Environment, streamCaller(httpx.Principal(r)))
	if !ok {
		e := apierr.New("rate_limited", "too many event streams are open for this key or account; close one and retry")
		e.RetryAfter = 5
		return e
	}
	defer release()
	ctx := r.Context()
	rc := http.NewResponseController(w)
	st := &streamState{cursor: s.now(), seen: map[string]time.Time{}}
	lastID := r.Header.Get("Last-Event-ID")
	if len(lastID) > 80 || (lastID != "" && !strings.HasPrefix(lastID, "evt_")) {
		lastID = ""
	}
	if err := s.seedStream(ctx, sc, st, lastID); err != nil {
		return err
	}
	sub := s.hub.subscribe(sc.TenantID)
	defer s.hub.unsubscribe(sub)

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	write := func(s string) error {
		// Long-lived: extend the server's write deadline for each write when supported.
		if err := rc.SetWriteDeadline(time.Now().Add(30 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		// text/event-stream of server-rendered JSON events (never HTML), sent to their owner.
		if _, err := fmt.Fprint(w, s); err != nil { //nolint:gosec // G705: not an HTML context
			return err
		}
		return rc.Flush()
	}
	if err := write("retry: 5000\n: connected\n\n"); err != nil {
		return nil // nothing more can be written; the client is gone or flushing is unsupported
	}
	fallback := time.NewTicker(streamFallback)
	defer fallback.Stop()
	heartbeat := time.NewTicker(streamHeartbeat)
	defer heartbeat.Stop()
	// The client connects again and shows its credential again: a revoked one stops working.
	end := time.NewTimer(streamMaxAge)
	defer end.Stop()
	for {
		evs, version, err := s.fetchStream(ctx, sc, httpx.Principal(r), st, f.types)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			httpx.Logger(ctx).Warn("event stream poll failed", "error", err)
		}
		for _, e := range evs {
			body, err := e.render(version).body()
			if err != nil {
				continue
			}
			if err := write("id: " + e.ID + "\nevent: " + e.Type + "\ndata: " + string(body) + "\n\n"); err != nil {
				return nil
			}
			st.seen[e.ID] = e.CreatedAt
			if e.CreatedAt.After(st.cursor) {
				st.cursor = e.CreatedAt
			}
		}
		if len(evs) > 0 {
			heartbeat.Reset(streamHeartbeat)
		}
		st.prune()
		select {
		case <-ctx.Done():
			return nil
		case <-s.stop:
			return nil // Close: let http.Server.Shutdown complete
		case <-end.C:
			return nil
		case <-sub.wake:
		case <-fallback.C:
		case <-heartbeat.C:
			if err := write(": ping\n\n"); err != nil {
				return nil
			}
		}
	}
}
