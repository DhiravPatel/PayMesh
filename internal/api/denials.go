package api

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/metrics"
)

// securityMetrics count what an attack looks like from outside (ASVS V7.2, V8.1.4, V14.5.1).
type securityMetrics struct {
	failures, lockouts, denied, limited, methods *metrics.CounterVec
}

func newSecurityMetrics(r *metrics.Registry) securityMetrics {
	m := securityMetrics{
		failures: r.NewCounterVec(metrics.AuthFailuresTotal, "Failed authentications, by credential or flow and reason.", "kind", "reason"),
		lockouts: r.NewCounterVec(metrics.AccountLockoutsTotal, "Lockouts started by repeated failures, by the flow of the last one.", "kind"),
		denied:   r.NewCounterVec(metrics.AccessDeniedTotal, "Requests answered 403, by error code.", "code"),
		limited:  r.NewCounterVec(metrics.RateLimitedTotal, "Requests refused by a rate limit, by class of limit.", "class"),
		methods:  r.NewCounterVec(metrics.MethodNotAllowedTotal, "Requests answered 405, by HTTP method.", "method"),
	}
	// Prometheus sees no increase in a series that starts at 1: the rare ones alerts watch start at 0.
	m.failures.With("api_key", "ip_not_allowed")
	m.failures.With("login", auth.FailTOTPReused)
	m.failures.With("reauth", auth.FailTOTPReused)
	m.lockouts.With("login")
	m.lockouts.With("reauth")
	m.lockouts.With("invitation")
	m.denied.With("permission_denied")
	m.limited.With("login")
	return m
}

func (m securityMetrics) authFailure(kind, reason string) { m.failures.With(kind, reason).Inc() }

// Why a request was refused before it had a principal (access.denied details).
const (
	denyTenant      = "tenant_header"   // PayMesh-Tenant names a tenant the caller may not act on
	denyPublishable = "publishable_key" // a publishable key on a server route
	denyIP          = "ip_not_allowed"  // a valid key outside its IP allowlist
)

// noteCaller records who a credential belongs to. The copy keeps the caller's own tenant when
// PayMesh-Tenant then changes the principal's.
func noteCaller(r *http.Request, p *auth.Principal) {
	if st := stateOf(r.Context()); st != nil {
		c := *p
		st.caller = &c
	}
}

func noteDenial(r *http.Request, reason string) {
	if st := stateOf(r.Context()); st != nil {
		st.denial = reason
	}
}

// accessDenied counts a 403 and, when an authenticated user or API key lacked the permission,
// logs it with the actor and records it in the audit log (ASVS V7.2.2). The other 403 codes
// (reauthentication_required, csrf_token_invalid, the password and MFA gates,
// feature_not_licensed) are part of normal use and only counted. It must stay cheap: the response
// may not have been sent yet.
func (s *Server) accessDenied(log *slog.Logger, st *reqState, code string) {
	label := code
	if _, ok := apierr.Catalogue[code]; !ok {
		label = "other"
	}
	s.sec.denied.With(label).Inc()
	p := st.principal
	if p == nil {
		p = st.caller
	}
	if code != "permission_denied" || p == nil || p.Kind != auth.KindUser && p.Kind != auth.KindAPIKey {
		return
	}
	log.Warn("access denied", "actor_type", p.ActorType(), "actor_id", p.ActorID(), "tenant_id", p.TenantID,
		"environment", p.Environment, "route", st.route, "error_code", code, "reason", st.denial, "ip", st.ip.String())
	if s.denials == nil {
		return
	}
	e := audit.Event{TenantID: p.TenantID, Environment: p.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(), RequestID: st.id}
	if st.ip.IsValid() {
		e.IP = st.ip.String()
	}
	s.denials.record(denialKey{actor: e.ActorID, tenant: e.TenantID, environment: e.Environment, route: st.route, code: code}, st.denial, e, time.Now())
}

// Bounds of the access.denied audit events. The audit log is append-only and its chain is written
// one row at a time, so a client in a loop, or anyone holding a public publishable key, must not
// be able to fill it.
const (
	denialWindow      = time.Minute // between two events of one key, doubling while it keeps being refused
	denialMaxWindow   = time.Hour   // also how long a key is remembered, so a client that polls slowly is held back too
	denialsPerActor   = 10          // events per minute
	denialsPerMinute  = 60          // events per minute, all actors
	denialMaxKeys     = 5000
	denialFlushPeriod = 5 * time.Second
)

type denialKey struct{ actor, tenant, environment, route, code string }

// denial is one key's state: the refusals not written yet and when the last event was written.
type denial struct {
	key     denialKey
	event   audit.Event // of the first refusal not written yet
	reason  string
	since   time.Time // of that refusal
	count   int
	written time.Time // zero: no event yet
	window  time.Duration
}

// denialLog writes access.denied events in the background, per process: the first refusal of a
// key at once, the following ones aggregated with their count. When it holds too many keys it
// drops new ones (the log line and the metric remain).
type denialLog struct {
	db  *db.DB
	log *slog.Logger

	mu      sync.Mutex
	keys    map[denialKey]*denial
	dropped int
	minute  time.Time // start of the budget minute
	total   int       // events in it
	byActor map[string]int

	wake, stop, done chan struct{}
	stopOnce         sync.Once
}

func newDenialLog(d *db.DB, log *slog.Logger) *denialLog {
	l := &denialLog{db: d, log: log, keys: map[denialKey]*denial{}, byActor: map[string]int{},
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	go l.run()
	return l
}

// record notes one refusal. It only takes a mutex that is never held during I/O.
func (l *denialLog) record(k denialKey, reason string, e audit.Event, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	d := l.keys[k]
	if d == nil {
		if len(l.keys) >= denialMaxKeys {
			l.dropped++
			return
		}
		d = &denial{key: k, window: denialWindow}
		l.keys[k] = d
		select {
		case l.wake <- struct{}{}:
		default:
		}
	}
	if d.count == 0 {
		d.event, d.reason, d.since = e, reason, now
	}
	d.count++
}

// due takes the events to write now, oldest first, within the budgets, and forgets keys
// not refused for denialMaxWindow. With all (shutdown) the windows do not matter.
func (l *denialLog) due(now time.Time, all bool) []denial {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dropped > 0 {
		l.log.Warn("too many access denials: not all are in the audit log", "dropped", l.dropped)
		l.dropped = 0
	}
	if now.Sub(l.minute) >= time.Minute {
		l.minute, l.total, l.byActor = now, 0, map[string]int{}
	}
	var ready []*denial
	for k, d := range l.keys {
		passed := d.written.IsZero() || now.Sub(d.written) >= d.window
		switch {
		case d.count == 0 && now.Sub(d.written) >= denialMaxWindow:
			delete(l.keys, k)
		case d.count > 0 && (passed || all):
			ready = append(ready, d)
		}
	}
	slices.SortFunc(ready, func(a, b *denial) int { return a.since.Compare(b.since) })
	var out []denial
	for _, d := range ready {
		if l.total >= denialsPerMinute {
			break
		}
		if l.byActor[d.key.actor] >= denialsPerActor {
			continue
		}
		l.total++
		l.byActor[d.key.actor]++
		out = append(out, *d)
		if !d.written.IsZero() {
			d.window = min(2*d.window, denialMaxWindow)
		}
		d.count, d.written = 0, now
	}
	return out
}

func (l *denialLog) flush(ctx context.Context, all bool) {
	due := l.due(time.Now(), all)
	for i, d := range due {
		e := d.event
		e.Action = "access.denied"
		e.Details = map[string]any{"route": d.key.route, "code": d.key.code, "count": d.count}
		if d.reason != "" {
			e.Details["reason"] = d.reason
		}
		if d.count > 1 {
			e.Details["since"] = d.since.UTC().Format(time.RFC3339)
		}
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := l.db.System(wctx, func(tx db.Tx) error {
			_, err := audit.Write(wctx, tx, e)
			return err
		})
		cancel()
		if err != nil {
			l.log.Error("audit write failed", "action", e.Action, "actor_id", e.ActorID, "count", d.count, "error", err)
			l.restore(due[i:]) // the database is in trouble: do not wait for every other one
			return
		}
	}
}

// restore puts back events that could not be written: the next event of each key includes them.
func (l *denialLog) restore(events []denial) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, d := range events {
		if cur := l.keys[d.key]; cur != nil {
			cur.event, cur.reason, cur.since = d.event, d.reason, d.since
			cur.count += d.count
		}
	}
}

func (l *denialLog) run() {
	defer close(l.done)
	t := time.NewTicker(denialFlushPeriod)
	defer t.Stop()
	for {
		select {
		case <-l.wake:
		case <-t.C:
		case <-l.stop:
			l.flush(context.Background(), true)
			return
		}
		l.flush(context.Background(), false)
	}
}

// close writes what is pending (bounded by ctx and the budgets).
func (l *denialLog) close(ctx context.Context) {
	l.stopOnce.Do(func() { close(l.stop) })
	select {
	case <-l.done:
	case <-ctx.Done():
	}
}
