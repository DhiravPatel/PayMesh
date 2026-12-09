// Package health implements per-(connection, method) health tracking and circuit breakers
// (spec 06 §6.7, 02 §2.3.5). Breaker state lives in memory per replica and is persisted as a
// shared snapshot; divergence between replicas is acceptable because the breaker is an
// optimisation, never a correctness mechanism.
package health

import (
	"math"
	"sort"
	"sync"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/routing"
)

// Config holds breaker parameters. Zero values take the spec defaults.
type Config struct {
	BucketWidth        time.Duration // 6 s
	Buckets            int           // 10 → 60 s window
	MinRequests        int           // 20
	FailureRatio       float64       // 0.5
	ConsecutiveConnect int           // 5
	OpenBase           time.Duration // 30 s
	OpenMax            time.Duration // 5 min
	HalfOpenShare      float64       // 0.05
	HalfOpenMin        int           // 1
	HalfOpenMax        int           // 10
	HalfOpenSuccesses  int           // 5
	DegradeFactor      float64       // 3
	DegradeWindows     int           // 2
	BaselineWindows    int           // 60 (1 hour of 60 s windows)
	SuccessHalfLife    time.Duration // 6 h
}

func (c Config) withDefaults() Config {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	defD := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	defF := func(v *float64, d float64) {
		if *v <= 0 {
			*v = d
		}
	}
	defD(&c.BucketWidth, 6*time.Second)
	def(&c.Buckets, 10)
	def(&c.MinRequests, 20)
	defF(&c.FailureRatio, 0.5)
	def(&c.ConsecutiveConnect, 5)
	defD(&c.OpenBase, 30*time.Second)
	defD(&c.OpenMax, 5*time.Minute)
	defF(&c.HalfOpenShare, 0.05)
	def(&c.HalfOpenMin, 1)
	def(&c.HalfOpenMax, 10)
	def(&c.HalfOpenSuccesses, 5)
	defF(&c.DegradeFactor, 3)
	def(&c.DegradeWindows, 2)
	def(&c.BaselineWindows, 60)
	defD(&c.SuccessHalfLife, 6*time.Hour)
	return c
}

// Window returns the rolling window length.
func (c Config) Window() time.Duration { return c.BucketWidth * time.Duration(c.Buckets) }

// OutcomeKind classifies an attempt outcome for health purposes.
type OutcomeKind int

const (
	// Success: the provider processed the request (including a definitive customer-facing
	// result such as authorized/succeeded).
	Success OutcomeKind = iota
	// ProviderFailure counts toward the breaker.
	ProviderFailure
	// CustomerFailure (declines, insufficient funds, ...) counts toward success rate but never
	// toward the breaker (TST-RTE-005).
	CustomerFailure
	// Abandoned (customer did not complete) counts toward neither.
	Abandoned
)

// Outcome is one observed provider interaction.
type Outcome struct {
	ConnectionID string
	Method       sdk.MethodType
	Kind         OutcomeKind
	ConnectError bool          // ErrConnect: drives the consecutive-connect trigger
	Latency      time.Duration // provider latency; 0 = unknown
	At           time.Time
}

// Classify maps an adapter error class / failure code to an outcome kind (06 §6.7: only
// provider-side failures count).
func Classify(err *sdk.AdapterError, code sdk.FailureCode) (OutcomeKind, bool) {
	if err != nil {
		switch err.Class {
		case sdk.ErrTimeout, sdk.ErrProviderUnavailable, sdk.ErrRateLimited, sdk.ErrProtocol:
			return ProviderFailure, false
		case sdk.ErrConnect:
			return ProviderFailure, true
		}
		// Auth/bad-request/unsupported are configuration problems, not provider health.
		return Abandoned, false
	}
	if code == "" {
		return Success, false
	}
	switch code.Category() {
	case sdk.CatProviderError:
		return ProviderFailure, false
	case sdk.CatCustomerAbandoned, sdk.CatExpired:
		return Abandoned, false
	case sdk.CatConfigurationError, sdk.CatNotFoundAtProvider, sdk.CatRiskRejected:
		return Abandoned, false // neither provider health nor customer success rate
	}
	return CustomerFailure, false
}

type bucket struct {
	start     time.Time
	total     int
	failures  int
	latencies []float64 // ms; capped reservoir
}

const maxLatencySamples = 512

type breaker struct {
	state          string
	since          time.Time
	openUntil      time.Time
	reopenCount    int
	consecConnect  int
	halfSuccesses  int
	halfWindow     time.Time
	halfConsidered int
	halfAdmitted   int
	override       string // "", forced_open, forced_closed
	degraded       bool
	overWindows    int
	windowStart    time.Time
	baseline       []float64 // per-window p95 history
	buckets        []bucket
	lastTraffic    time.Time
	lastLatency    time.Time // when the latency was last measured
	p95            float64   // for RoutingSnapshot, as of p95At
	p95At          time.Time
	// Decayed success-rate counters (06 §6.8).
	succ, fail  float64
	decayedAt   time.Time
	transitions []Transition
}

// Transition records a breaker state change.
type Transition struct {
	From string    `json:"from"`
	To   string    `json:"to"`
	At   time.Time `json:"at"`
	Why  string    `json:"reason"`
}

// Key identifies a breaker.
type Key struct {
	ConnectionID string
	Method       sdk.MethodType
}

// Monitor holds breakers for this replica. Safe for concurrent use.
type Monitor struct {
	cfg      Config
	now      func() time.Time
	mu       sync.Mutex
	breakers map[Key]*breaker
	onChange func(Key, Transition)
}

// New creates a monitor. now may be nil (time.Now).
func New(cfg Config, now func() time.Time) *Monitor {
	if now == nil {
		now = time.Now
	}
	return &Monitor{cfg: cfg.withDefaults(), now: now, breakers: map[Key]*breaker{}}
}

// OnChange registers a callback invoked (outside the lock) on state transitions — used for
// metrics, audit-free logs and the connection.health_changed event.
func (m *Monitor) OnChange(fn func(Key, Transition)) { m.onChange = fn }

func (m *Monitor) get(k Key, now time.Time) *breaker {
	b, ok := m.breakers[k]
	if !ok {
		b = &breaker{state: routing.HealthClosed, since: now, buckets: make([]bucket, m.cfg.Buckets),
			windowStart: now, decayedAt: now}
		m.breakers[k] = b
	}
	return b
}

func (m *Monitor) bucketFor(b *breaker, now time.Time) *bucket {
	w := m.cfg.BucketWidth
	start := now.Truncate(w)
	idx := int((start.UnixNano() / int64(w)) % int64(m.cfg.Buckets))
	bk := &b.buckets[idx]
	if !bk.start.Equal(start) {
		*bk = bucket{start: start}
	}
	return bk
}

func (m *Monitor) windowCounts(b *breaker, now time.Time) (total, failures int) {
	cutoff := now.Add(-m.cfg.Window())
	for i := range b.buckets {
		if bk := &b.buckets[i]; bk.start.After(cutoff) {
			total += bk.total
			failures += bk.failures
		}
	}
	return
}

func (m *Monitor) windowP95(b *breaker, now time.Time) float64 {
	cutoff := now.Add(-m.cfg.Window())
	var lat []float64
	for i := range b.buckets {
		if bk := &b.buckets[i]; bk.start.After(cutoff) {
			lat = append(lat, bk.latencies...)
		}
	}
	return percentile(lat, 0.95)
}

func (m *Monitor) transition(k Key, b *breaker, to, why string, now time.Time) *Transition {
	if b.state == to {
		return nil
	}
	t := Transition{From: b.state, To: to, At: now, Why: why}
	b.state, b.since = to, now
	b.transitions = append(b.transitions, t)
	if len(b.transitions) > 50 {
		b.transitions = b.transitions[len(b.transitions)-50:]
	}
	return &t
}

func (m *Monitor) open(k Key, b *breaker, why string, now time.Time) *Transition {
	d := m.cfg.OpenBase << min(b.reopenCount, 16)
	if d > m.cfg.OpenMax || d <= 0 {
		d = m.cfg.OpenMax
	}
	b.reopenCount++
	b.openUntil = now.Add(d)
	b.halfSuccesses = 0
	b.consecConnect = 0
	// Reset the window so the next evaluation is based on fresh traffic.
	for i := range b.buckets {
		b.buckets[i] = bucket{}
	}
	return m.transition(k, b, routing.HealthOpen, why, now)
}

// advance moves open → half-open when the open period elapses and rolls latency windows.
func (m *Monitor) advance(k Key, b *breaker, now time.Time) *Transition {
	var t *Transition
	if b.state == routing.HealthOpen && !now.Before(b.openUntil) {
		t = m.transition(k, b, routing.HealthHalfOpen, "open_period_elapsed", now)
		b.halfSuccesses, b.halfAdmitted, b.halfConsidered, b.halfWindow = 0, 0, 0, now
	}
	// Latency degrade: evaluate at every full window boundary.
	for now.Sub(b.windowStart) >= m.cfg.Window() {
		if p := m.windowP95(b, b.windowStart.Add(m.cfg.Window())); p > 0 {
			base := median(b.baseline)
			if len(b.baseline) >= 10 && base > 0 && p > m.cfg.DegradeFactor*base {
				b.overWindows++
			} else {
				b.overWindows = 0
			}
			b.baseline = append(b.baseline, p)
			if len(b.baseline) > m.cfg.BaselineWindows {
				b.baseline = b.baseline[len(b.baseline)-m.cfg.BaselineWindows:]
			}
		}
		wasDegraded := b.degraded
		b.degraded = b.overWindows >= m.cfg.DegradeWindows
		if b.degraded != wasDegraded && b.state == routing.HealthClosed {
			why := "latency_recovered"
			if b.degraded {
				why = "latency_p95_over_baseline"
			}
			b.transitions = append(b.transitions, Transition{From: map[bool]string{true: routing.HealthClosed, false: routing.HealthDegraded}[b.degraded],
				To: map[bool]string{true: routing.HealthDegraded, false: routing.HealthClosed}[b.degraded], At: now, Why: why})
		}
		b.windowStart = b.windowStart.Add(m.cfg.Window())
		if now.Sub(b.windowStart) > 10*m.cfg.Window() { // long idle: skip ahead
			b.windowStart = now.Truncate(m.cfg.BucketWidth).Add(-m.cfg.BucketWidth) // the current bucket belongs to it
		}
	}
	return t
}

func (m *Monitor) decay(b *breaker, now time.Time) {
	if dt := now.Sub(b.decayedAt); dt > 0 {
		f := math.Exp2(-float64(dt) / float64(m.cfg.SuccessHalfLife))
		b.succ *= f
		b.fail *= f
		b.decayedAt = now
	}
}

// Record feeds one outcome into the breaker.
func (m *Monitor) Record(o Outcome) {
	now := o.At
	if now.IsZero() {
		now = m.now()
	}
	k := Key{o.ConnectionID, o.Method}
	m.mu.Lock()
	b := m.get(k, now)
	var ts []*Transition
	ts = append(ts, m.advance(k, b, now))
	b.lastTraffic = now
	m.decay(b, now)
	switch o.Kind {
	case Success:
		b.succ++
	case CustomerFailure, ProviderFailure:
		b.fail++
	}
	if o.Kind != Abandoned {
		bk := m.bucketFor(b, now)
		bk.total++
		if o.Kind == ProviderFailure {
			bk.failures++
		}
		if o.Latency > 0 && len(bk.latencies) < maxLatencySamples {
			bk.latencies = append(bk.latencies, float64(o.Latency)/float64(time.Millisecond))
		}
		if o.Latency > 0 {
			b.lastLatency = now
		}
	}
	if o.Kind == ProviderFailure && o.ConnectError {
		b.consecConnect++
	} else if o.Kind != Abandoned {
		b.consecConnect = 0
	}
	switch b.state {
	case routing.HealthClosed:
		total, failures := m.windowCounts(b, now)
		if b.consecConnect >= m.cfg.ConsecutiveConnect {
			ts = append(ts, m.open(k, b, "consecutive_connect_errors", now))
		} else if total >= m.cfg.MinRequests && float64(failures)/float64(total) >= m.cfg.FailureRatio {
			ts = append(ts, m.open(k, b, "failure_ratio", now))
		} else if o.Kind != ProviderFailure && b.reopenCount > 0 && total >= m.cfg.MinRequests && failures == 0 {
			b.reopenCount = 0 // a clean full window resets the open-duration backoff
		}
	case routing.HealthHalfOpen:
		switch o.Kind {
		case ProviderFailure:
			ts = append(ts, m.open(k, b, "half_open_probe_failed", now))
		case Success, CustomerFailure:
			b.halfSuccesses++
			if b.halfSuccesses >= m.cfg.HalfOpenSuccesses {
				ts = append(ts, m.transition(k, b, routing.HealthClosed, "half_open_successes", now))
			}
		}
	}
	m.mu.Unlock()
	m.emit(k, ts...)
}

func (m *Monitor) emit(k Key, ts ...*Transition) {
	if m.onChange == nil {
		return
	}
	for _, t := range ts {
		if t != nil {
			m.onChange(k, *t)
		}
	}
}

// Admit decides whether a half-open breaker lets this request through: at most HalfOpenShare
// of eligible traffic, at least HalfOpenMin and at most HalfOpenMax per window. For other
// states it reports whether the connection may be used at all.
func (m *Monitor) Admit(connID string, method sdk.MethodType) bool {
	now := m.now()
	k := Key{connID, method}
	m.mu.Lock()
	b := m.get(k, now)
	t := m.advance(k, b, now)
	ok := true
	switch m.effective(b) {
	case routing.HealthOpen, routing.HealthForcedOpen:
		ok = false
	case routing.HealthHalfOpen:
		if now.Sub(b.halfWindow) >= m.cfg.Window() {
			b.halfWindow, b.halfAdmitted, b.halfConsidered = now, 0, 0
		}
		b.halfConsidered++
		limit := int(math.Ceil(m.cfg.HalfOpenShare * float64(b.halfConsidered)))
		limit = max(m.cfg.HalfOpenMin, min(limit, m.cfg.HalfOpenMax))
		if b.halfAdmitted < limit {
			b.halfAdmitted++
		} else {
			ok = false
		}
	}
	m.mu.Unlock()
	m.emit(k, t)
	return ok
}

func (m *Monitor) effective(b *breaker) string {
	switch b.override {
	case routing.HealthForcedOpen:
		return routing.HealthForcedOpen
	case routing.HealthForcedClosed:
		return routing.HealthForcedClosed
	}
	if b.state == routing.HealthClosed && b.degraded {
		return routing.HealthDegraded
	}
	return b.state
}

// Override forces a breaker open or closed ("" clears). Callers audit the change.
func (m *Monitor) Override(connID string, method sdk.MethodType, state string) {
	now := m.now()
	m.mu.Lock()
	b := m.get(Key{connID, method}, now)
	b.override = state
	b.transitions = append(b.transitions, Transition{From: b.state, To: m.effective(b), At: now, Why: "operator_override"})
	if state == routing.HealthForcedClosed {
		b.state, b.since, b.reopenCount, b.consecConnect = routing.HealthClosed, now, 0, 0
		for i := range b.buckets {
			b.buckets[i] = bucket{}
		}
	}
	m.mu.Unlock()
}

// State is the exported state of one breaker.
type State struct {
	ConnectionID     string         `json:"connection_id"`
	Method           sdk.MethodType `json:"method"`
	State            string         `json:"state"`
	Since            time.Time      `json:"since"`
	OpenUntil        *time.Time     `json:"open_until,omitempty"`
	Override         string         `json:"override,omitempty"`
	WindowRequests   int            `json:"window_requests"`
	WindowFailures   int            `json:"window_provider_failures"`
	LatencyP95Ms     float64        `json:"latency_p95_ms"`
	BaselineP95Ms    float64        `json:"baseline_p95_ms"`
	SuccessRate      *float64       `json:"success_rate,omitempty"`
	DecayedSuccesses float64        `json:"decayed_successes"`
	DecayedFailures  float64        `json:"decayed_failures"`
	LastTraffic      *time.Time     `json:"last_traffic_at,omitempty"`
	Transitions      []Transition   `json:"transitions,omitempty"`
}

func (m *Monitor) export(k Key, b *breaker, now time.Time) State {
	total, failures := m.windowCounts(b, now)
	s := State{ConnectionID: k.ConnectionID, Method: k.Method, State: m.effective(b), Since: b.since,
		Override: b.override, WindowRequests: total, WindowFailures: failures,
		LatencyP95Ms: m.windowP95(b, now), BaselineP95Ms: median(b.baseline),
		DecayedSuccesses: b.succ, DecayedFailures: b.fail,
		Transitions: append([]Transition(nil), b.transitions...)}
	if b.state == routing.HealthOpen {
		u := b.openUntil
		s.OpenUntil = &u
	}
	if !b.lastTraffic.IsZero() {
		lt := b.lastTraffic
		s.LastTraffic = &lt
	}
	if b.succ+b.fail > 0 {
		r := b.succ / (b.succ + b.fail)
		s.SuccessRate = &r
	}
	return s
}

// each brings every breaker up to date and passes it to fn, under the lock.
func (m *Monitor) each(fn func(k Key, b *breaker, now time.Time)) {
	now := m.now()
	m.mu.Lock()
	var ts []struct {
		k Key
		t *Transition
	}
	for k, b := range m.breakers {
		if t := m.advance(k, b, now); t != nil {
			ts = append(ts, struct {
				k Key
				t *Transition
			}{k, t})
		}
		m.decay(b, now)
		fn(k, b, now)
	}
	m.mu.Unlock()
	for _, x := range ts {
		m.emit(x.k, x.t)
	}
}

// States returns all breaker states, sorted.
func (m *Monitor) States() []State {
	var out []State
	m.each(func(k Key, b *breaker, now time.Time) { out = append(out, m.export(k, b, now)) })
	sort.Slice(out, func(i, j int) bool {
		if out[i].ConnectionID != out[j].ConnectionID {
			return out[i].ConnectionID < out[j].ConnectionID
		}
		return out[i].Method < out[j].Method
	})
	return out
}

// For returns the states of one connection.
func (m *Monitor) For(connID string) []State {
	var out []State
	for _, s := range m.States() {
		if s.ConnectionID == connID {
			out = append(out, s)
		}
	}
	return out
}

// probeDue reports that the next payment should try a connection that others are preferred to:
// without any traffic it could never prove that it has recovered. Half-open: nothing was admitted in
// this window (the minimum of 06 §6.7). Degraded: no latency was measured for a window.
func (m *Monitor) probeDue(b *breaker, now time.Time) bool {
	switch m.effective(b) {
	case routing.HealthHalfOpen:
		return b.halfAdmitted == 0 || now.Sub(b.halfWindow) >= m.cfg.Window()
	case routing.HealthDegraded:
		return now.Sub(b.lastLatency) >= m.cfg.Window()
	}
	return false
}

// RoutingSnapshot returns health and success stats in the routing package's shape. Every payment
// calls it, so the latency is only measured again for each new bucket.
func (m *Monitor) RoutingSnapshot() (map[string]map[sdk.MethodType]routing.HealthEntry, map[string]routing.SegmentStats) {
	health := map[string]map[sdk.MethodType]routing.HealthEntry{}
	stats := map[string]routing.SegmentStats{}
	m.each(func(k Key, b *breaker, now time.Time) {
		if at := now.Truncate(m.cfg.BucketWidth); !at.Equal(b.p95At) {
			b.p95, b.p95At = m.windowP95(b, now), at
		}
		if health[k.ConnectionID] == nil {
			health[k.ConnectionID] = map[sdk.MethodType]routing.HealthEntry{}
		}
		health[k.ConnectionID][k.Method] = routing.HealthEntry{State: m.effective(b), Since: b.since, Probe: m.probeDue(b, now)}
		stats[k.ConnectionID+"|"+string(k.Method)] = routing.SegmentStats{Successes: b.succ, Failures: b.fail, LatencyP95: b.p95}
	})
	return health, stats
}

// Merge applies a shared snapshot written by other replicas: overrides are always adopted;
// a remote open that is newer than the local state opens the local breaker for the remaining
// period so replicas converge.
func (m *Monitor) Merge(remote []State) {
	now := m.now()
	var ts []struct {
		k Key
		t *Transition
	}
	m.mu.Lock()
	for _, r := range remote {
		k := Key{r.ConnectionID, r.Method}
		b := m.get(k, now)
		if r.Override != b.override {
			b.override = r.Override
		}
		// A breaker that never changed state has no local decision newer than the remote open
		// (its since is only its creation time); one that has transitioned keeps a newer
		// local decision, such as a recovery after half-open probing.
		if r.State == routing.HealthOpen && b.state == routing.HealthClosed && (len(b.transitions) == 0 || r.Since.After(b.since)) &&
			r.OpenUntil != nil && r.OpenUntil.After(now) {
			b.openUntil = *r.OpenUntil
			b.reopenCount = max(b.reopenCount, 1)
			if t := m.transition(k, b, routing.HealthOpen, "shared_snapshot", now); t != nil {
				ts = append(ts, struct {
					k Key
					t *Transition
				}{k, t})
			}
		}
	}
	m.mu.Unlock()
	for _, x := range ts {
		m.emit(x.k, x.t)
	}
}

// Idle lists breakers with no traffic for at least d (candidates for synthetic probes).
func (m *Monitor) Idle(d time.Duration) []Key {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Key
	for k, b := range m.breakers {
		if b.lastTraffic.IsZero() || now.Sub(b.lastTraffic) >= d {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ConnectionID+string(out[i].Method) < out[j].ConnectionID+string(out[j].Method)
	})
	return out
}

// Forget removes breakers of a deleted connection.
func (m *Monitor) Forget(connID string) {
	m.mu.Lock()
	for k := range m.breakers {
		if k.ConnectionID == connID {
			delete(m.breakers, k)
		}
	}
	m.mu.Unlock()
}

func percentile(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	idx := int(math.Ceil(p*float64(len(s)))) - 1
	return s[max(0, min(idx, len(s)-1))]
}

func median(v []float64) float64 { return percentile(v, 0.5) }
