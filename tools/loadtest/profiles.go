package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// profile is one row of 12 §12.6, scaled to -duration.
type profile struct {
	// rate is the factor on -rate at the given share (0..1) of the run.
	rate func(at float64) float64
	// change runs when the run reaches the given share.
	changeAt []float64
	change   func(ctx context.Context, l *load, i int) error
	p99      string // latency_p99 of the simulated provider; empty: as -provider-latency
	storm    bool
	checks   func(l *load, r *report) []check
}

func flat(float64) float64 { return 1 }

var profiles = map[string]profile{
	"steady": {rate: flat, checks: steadyChecks},
	"burst": {rate: func(at float64) float64 {
		if at >= 0.4 && at < 0.5 {
			return 10
		}
		return 1
	}, checks: func(l *load, r *report) []check {
		return []check{l.errorRate(r, 0.001), l.drained(), l.noDouble()}
	}},
	// The primary connection answers 503 for the middle third.
	"outage": {rate: flat, changeAt: []float64{1. / 3, 2. / 3}, change: func(ctx context.Context, l *load, i int) error {
		return l.setErrorRate(ctx, float64(1-i))
	}, checks: func(l *load, r *report) []check {
		failed := l.failedInOutage.Load()
		total := max(l.sentInOutage.Load(), 1)
		share := float64(failed) / float64(total)
		return []check{l.errorRate(r, 0.001), l.noDouble(),
			{Name: "payments lost during the outage", OK: share < 0.01, Got: fmt.Sprintf("%d of %d", failed, total), Want: "< 1%"}}
	}},
	"slow": {rate: flat, p99: "9s", checks: func(l *load, r *report) []check {
		grow := r.Server["go_goroutines_max"] - r.Server["go_goroutines_warm"]
		return []check{l.errorRate(r, 0.001), l.noDouble(),
			{Name: "goroutine growth after warm-up", OK: grow < 200+l.o.rate*20, Got: fmt.Sprintf("%.0f", grow), Want: fmt.Sprintf("< %.0f (requests that can be waiting)", 200+l.o.rate*20)}}
	}},
	"storm": {rate: flat, storm: true, checks: func(l *load, r *report) []check {
		h := r.Operation["inbound webhook"]
		ok := r.Server[`paymesh_inbound_webhooks_total{outcome="ok"}`]
		dup := r.Server[`paymesh_inbound_webhooks_total{outcome="duplicate"}`]
		return []check{l.errorRate(r, 0.001), l.noDouble(),
			{Name: "webhook acknowledgement p99", OK: h.P99 < 2000, Got: fmt.Sprintf("%.0f ms", h.P99), Want: "< 2000 ms"},
			{Name: "extra copies recognised as duplicates", OK: dup >= 3.96*float64(l.stormed.Load()), Got: fmt.Sprintf("%.0f duplicates, %.0f new", dup, ok), Want: fmt.Sprintf(">= 99%% of %d", 4*l.stormed.Load())}}
	}},
}

func steadyChecks(l *load, r *report) []check {
	c := r.Operation["create payment"]
	lat := float64(l.o.latency.Milliseconds())
	d := r.Operation["event delivery"]
	return []check{l.errorRate(r, 0.0005),
		{Name: "PayMesh-added create latency p95", OK: c.P95-lat < 50, Got: fmt.Sprintf("%.1f ms", c.P95-lat), Want: "< 50 ms"},
		{Name: "PayMesh-added create latency p99", OK: c.P99-lat < 150, Got: fmt.Sprintf("%.1f ms", c.P99-lat), Want: "< 150 ms"},
		{Name: "events delivered, p99", OK: d.Count > 0 && d.P99 < 60000, Got: fmt.Sprintf("%.0f ms (%d events)", d.P99, d.Count), Want: "< 60000 ms"},
		l.drained(), l.noDouble()}
}

// payment is a created payment as the tester needs it.
type payment struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Amount   int64  `json:"amount"`
	Attempts []struct {
		ID                string `json:"id"`
		Status            string `json:"status"`
		ConnectionID      string `json:"connection_id"`
		ProviderPaymentID string `json:"provider_payment_id"`
		ProviderReference string `json:"provider_reference"`
	} `json:"attempts"`
	key string
}

type load struct {
	o  options
	p  profile
	c  *client
	rx *http.Server

	primary map[string]string // secret key -> connection

	policy    map[string]string // routing policy by tenant key
	endpoints map[string]string // secret key -> webhook endpoint
	secret    string            // webhook secret of the sandbox connections

	mu       sync.Mutex
	recent   []payment // ring of created payments
	next     int
	refund   map[string]bool
	inflight chan struct{}
	dropped  atomic.Int64

	outage                                    atomic.Bool
	sentInOutage, failedInOutage, stormed     atomic.Int64
	drainedIn                                 time.Duration
	double, verified                          int
	before                                    map[string]float64
	goroutinesWarm, goroutines, backlog, pool float64
}

func newLoad(ctx context.Context, o options, p profile) (*load, error) {
	l := &load{o: o, p: p, c: newClient(o.base, o.inflight), primary: map[string]string{}, policy: map[string]string{}, endpoints: map[string]string{}, secret: "load_" + token(),
		refund: map[string]bool{}, inflight: make(chan struct{}, o.inflight)}
	// Receives what PayMesh delivers to merchants. Payment events carry their time.
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	l.rx = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e struct {
			CreatedAt time.Time `json:"created_at"`
		}
		if json.NewDecoder(r.Body).Decode(&e) == nil && !e.CreatedAt.IsZero() {
			l.c.rec.add("event delivery", "200", time.Since(e.CreatedAt))
		}
	})}
	go func() { _ = l.rx.Serve(ln) }()
	for _, key := range o.tenants {
		if err := l.fixtures(ctx, key, "http://"+ln.Addr().String()+"/hooks"); err != nil {
			l.close()
			return nil, err
		}
	}
	return l, nil
}

// close removes the webhook endpoints: PayMesh would retry deliveries to the gone receiver for days.
func (l *load) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for key, id := range l.endpoints {
		_, _ = l.c.call(ctx, "", key, http.MethodDelete, "/v1/admin/webhook_endpoints/"+id, nil, nil)
	}
	_ = l.rx.Close()
}

func (l *load) sandboxProfile(errorRate float64) map[string]any {
	p99 := l.p.p99
	if p99 == "" {
		p99 = l.o.latency.String()
	}
	return map[string]any{"emulate": "razorpay-like", "idempotency": "strong", "status_by_reference": true, "webhook_delay": "1s..3s",
		"error_rate_5xx": errorRate, "latency_p50": l.o.latency.String(), "latency_p99": p99}
}

func (l *load) fixtures(ctx context.Context, key, hooks string) error {
	stamp := strconv.FormatInt(time.Now().UnixMilli(), 36)
	var conns []string
	for _, n := range []string{"primary", "secondary"} {
		var c struct {
			ID string `json:"id"`
		}
		if _, err := l.c.call(ctx, "", key, http.MethodPost, "/v1/admin/connections", map[string]any{"provider": "sandbox", "environment": "test",
			"display_name": "load " + n + " " + stamp, "credentials": map[string]string{"webhook_secret": l.secret}, "enabled_methods": []string{"upi"},
			"currencies": []string{"INR"}, "settings": map[string]any{"sandbox_profile": l.sandboxProfile(0)}}, &c); err != nil {
			return err
		}
		conns = append(conns, c.ID)
	}
	l.primary[key] = conns[0]
	var pol struct {
		ID string `json:"id"`
	}
	if _, err := l.c.call(ctx, "", key, http.MethodPost, "/v1/admin/routing_policies", map[string]any{"name": "load-" + stamp,
		"defaults": map[string]any{"max_attempts": 3, "failover": map[string]any{"enabled": true,
			"on_codes": []string{"provider_unavailable", "provider_rate_limited", "upi_bank_unavailable"}}},
		"rules": []any{map[string]any{"id": "upi", "when": map[string]any{"all": []any{map[string]any{"field": "payment_method.type", "op": "eq", "value": "upi"}}},
			"strategy": map[string]any{"type": "priority", "connections": conns}}},
		"fallback": map[string]any{"type": "priority", "connections": "all_eligible"}}, &pol); err != nil {
		return err
	}
	if _, err := l.c.call(ctx, "", key, http.MethodPost, "/v1/admin/routing_policies/"+pol.ID+"/activate", map[string]any{}, nil); err != nil {
		return err
	}
	l.policy[key] = pol.ID
	var ep struct {
		ID string `json:"id"`
	}
	if _, err := l.c.call(ctx, "", key, http.MethodPost, "/v1/admin/webhook_endpoints", map[string]any{"url": hooks, "events": []string{"*"}}, &ep); err != nil {
		return err
	}
	l.endpoints[key] = ep.ID
	return nil
}

func (l *load) setErrorRate(ctx context.Context, rate float64) error {
	for key, id := range l.primary {
		if _, err := l.c.call(ctx, "", key, http.MethodPatch, "/v1/admin/connections/"+id, map[string]any{
			"settings": map[string]any{"sandbox_profile": l.sandboxProfile(rate)}}, nil); err != nil {
			return err
		}
	}
	l.outage.Store(rate > 0)
	return nil
}

// run sends the load, waits for the backlog to drain and verifies a sample of the payments.
func (l *load) run(ctx context.Context) (*report, error) {
	var err error
	if l.before, err = l.c.scrape(ctx, l.o.metrics); err != nil {
		return nil, err
	}
	start := time.Now()
	sampled := make(chan struct{})
	sctx, stopSampling := context.WithCancel(ctx)
	go func() { defer close(sampled); l.sample(sctx, start) }()
	var wg sync.WaitGroup
	due, changed := 0.0, 0
	last := start
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for now := start; now.Sub(start) < l.o.duration; now = time.Now() {
		at := float64(now.Sub(start)) / float64(l.o.duration)
		if changed < len(l.p.changeAt) && at >= l.p.changeAt[changed] {
			if err := l.p.change(ctx, l, changed); err != nil {
				stopSampling()
				return nil, err
			}
			changed++
		}
		due += now.Sub(last).Seconds() * l.o.rate * l.p.rate(at)
		last = now
		for ; due >= 1; due-- {
			select {
			case l.inflight <- struct{}{}:
			default:
				l.dropped.Add(1)
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-l.inflight }()
				l.request(ctx)
			}()
		}
		select {
		case <-ctx.Done():
			stopSampling()
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
	wg.Wait()
	stopSampling()
	<-sampled
	l.drain(ctx)
	if err := l.verify(ctx); err != nil {
		return nil, err
	}
	after, err := l.c.scrape(ctx, l.o.metrics)
	if err != nil {
		return nil, err
	}
	r := &report{Profile: l.o.profile, Started: start, Duration: l.o.duration.String(), Rate: l.o.rate, Hardware: l.o.hardware, Dataset: l.o.dataset,
		Notes: l.o.notes, Operation: l.c.rec.stats(), Dropped: l.dropped.Load(), Server: map[string]float64{
			"go_goroutines_warm": l.goroutinesWarm, "go_goroutines_max": l.goroutines, "paymesh_jobs_pending_max": l.backlog, "paymesh_db_pool_in_use_max": l.pool,
			"cpu_seconds": after["process_cpu_seconds_total"] - l.before["process_cpu_seconds_total"], "heap_bytes_end": after["go_memstats_heap_alloc_bytes"],
			"paymesh_failovers_total": after["paymesh_failovers_total"] - l.before["paymesh_failovers_total"]}}
	for _, o := range []string{"ok", "duplicate"} {
		sum := 0.0
		for series, v := range after {
			if strings.HasPrefix(series, "paymesh_inbound_webhooks_total{") && strings.Contains(series, `outcome="`+o+`"`) {
				sum += v - l.before[series]
			}
		}
		r.Server[`paymesh_inbound_webhooks_total{outcome="`+o+`"}`] = sum
	}
	r.Checks = l.p.checks(l, r)
	if l.dropped.Load() > 0 {
		r.Checks = append(r.Checks, check{Name: "offered load was sent", Got: fmt.Sprintf("%d requests not sent", l.dropped.Load()), Want: "0"})
	}
	return r, nil
}

// request is one request of the mix: 70% create, 20% get, 10% refund.
func (l *load) request(ctx context.Context) {
	key := l.o.tenants[rand.IntN(len(l.o.tenants))] //nolint:gosec // G404: load mix
	if l.p.storm {
		l.storm(ctx, key)
		return
	}
	switch n := rand.IntN(10); { //nolint:gosec // G404: load mix
	case n < 7:
		_, _ = l.create(ctx, key, 250000)
	case n < 9:
		if p, ok := l.pick(0, false); ok {
			_, _ = l.c.call(ctx, "get payment", p.key, http.MethodGet, "/v1/payments/"+p.ID, nil, nil)
		}
	default:
		// The simulated customer approves within about 3 s.
		if p, ok := l.pick(8*time.Second, true); ok {
			_, _ = l.c.call(ctx, "create refund", p.key, http.MethodPost, "/v1/refunds", map[string]any{"payment_id": p.ID, "amount": 100, "reason": "requested_by_customer"}, nil)
		}
	}
}

func (l *load) create(ctx context.Context, key string, amount int64) (payment, error) {
	outage := l.outage.Load()
	var p payment
	_, err := l.c.call(ctx, "create payment", key, http.MethodPost, "/v1/payments", map[string]any{"amount": amount, "currency": "INR", "order_id": "load_" + token(),
		"routing":        map[string]string{"policy_id": l.policy[key]}, // not the default policy, which an earlier run may have set up
		"customer":       map[string]string{"email": "load@example.com", "phone": "+919999999999"},
		"payment_method": map[string]any{"type": "upi", "upi": map[string]string{"flow": "collect", "vpa": "success@sandbox"}}}, &p)
	if outage {
		l.sentInOutage.Add(1)
		if err != nil || p.Status == "failed" {
			l.failedInOutage.Add(1)
		}
	}
	if err != nil {
		return p, err
	}
	p.key = key
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.recent) < 20000 {
		l.recent = append(l.recent, p)
	} else {
		l.recent[l.next%len(l.recent)] = p
	}
	l.next++
	return p, nil
}

// pick returns a random created payment. For refunds it must be older than minAge and is used once.
func (l *load) pick(minAge time.Duration, once bool) (payment, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(l.recent)
	if len(l.recent) < 20000 {
		n -= int(minAge.Seconds() * l.o.rate * l.p.rate(0)) // created in the last minAge
	}
	if n <= 0 {
		return payment{}, false
	}
	for range 10 {
		p := l.recent[rand.IntN(n)] //nolint:gosec // G404: load mix
		if !once {
			return p, true
		}
		if !l.refund[p.ID] && p.Status != "failed" {
			l.refund[p.ID] = true
			return p, true
		}
	}
	return payment{}, false
}

// storm creates a payment whose webhook the sandbox never sends (magic amount ..13) and then
// delivers that webhook five times at once.
func (l *load) storm(ctx context.Context, key string) {
	p, err := l.create(ctx, key, 250013)
	if err != nil {
		return
	}
	if _, err := l.c.call(ctx, "get payment", key, http.MethodGet, "/v1/payments/"+p.ID+"?expand[]=attempts", nil, &p); err != nil || len(p.Attempts) == 0 {
		return
	}
	a := p.Attempts[len(p.Attempts)-1]
	if a.ProviderPaymentID == "" {
		return
	}
	body, _ := json.Marshal(map[string]any{"id": "sbxevt_" + token(), "type": "payment.succeeded", "created": time.Now().Unix(), "data": map[string]any{
		"object": "payment", "id": a.ProviderPaymentID, "provider_payment_id": a.ProviderPaymentID, "reference": a.ProviderReference, "attempt_id": a.ID,
		"amount": p.Amount, "currency": "INR", "status": "succeeded", "amount_captured": p.Amount, "sequence": 2, "observed_at": time.Now().UTC()}})
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	l.stormed.Add(1)
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.c.base+"/hooks/sandbox/"+a.ConnectionID, bytes.NewReader(body))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("PayMesh-Timestamp", ts)
			req.Header.Set("PayMesh-Sandbox-Signature", sign(l.secret, ts, body))
			_, _ = l.c.do("inbound webhook", req, nil)
		}()
	}
	wg.Wait()
}

// sample watches the server during the run.
func (l *load) sample(ctx context.Context, start time.Time) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m, err := l.c.scrape(ctx, l.o.metrics)
		if err != nil {
			continue
		}
		g := m["go_goroutines"]
		if time.Since(start) < l.o.duration/4 {
			l.goroutinesWarm = max(l.goroutinesWarm, g)
		}
		l.goroutines, l.backlog, l.pool = max(l.goroutines, g), max(l.backlog, m["paymesh_jobs_pending"]), max(l.pool, m["paymesh_db_pool_in_use"])
	}
}

const drainLimit = 5 * time.Minute

// drain waits until due jobs and undispatched events are gone.
func (l *load) drain(ctx context.Context) {
	start := time.Now()
	for time.Since(start) < drainLimit && ctx.Err() == nil {
		m, err := l.c.scrape(ctx, l.o.metrics)
		if err == nil && m["paymesh_jobs_pending"] < 50 && m["paymesh_outbox_lag_seconds"] < 5 {
			break
		}
		time.Sleep(time.Second)
	}
	l.drainedIn = time.Since(start)
	time.Sleep(5 * time.Second) // webhooks of the last payments
}

// verify re-reads up to 2000 payments: at most one attempt of each may have succeeded.
func (l *load) verify(ctx context.Context) error {
	l.mu.Lock()
	ps := append([]payment(nil), l.recent...)
	l.mu.Unlock()
	rand.Shuffle(len(ps), func(i, j int) { ps[i], ps[j] = ps[j], ps[i] }) //nolint:gosec // G404: a sample
	for _, p := range ps[:min(len(ps), 2000)] {
		if _, err := l.c.call(ctx, "", p.key, http.MethodGet, "/v1/payments/"+p.ID+"?expand[]=attempts", nil, &p); err != nil {
			return err
		}
		n := 0
		for _, a := range p.Attempts {
			if a.Status == "succeeded" {
				n++
			}
		}
		if n > 1 {
			l.double++
		}
		l.verified++
		time.Sleep(6 * time.Millisecond) // stay under the default read limit
	}
	return nil
}

func (l *load) errorRate(r *report, limit float64) check {
	bad, all := 0, 0
	for op, s := range r.Operation {
		if op == "event delivery" {
			continue
		}
		for code, n := range s.Codes {
			all += n
			if code == "error" || code[0] == '5' {
				bad += n
			}
		}
	}
	share := float64(bad) / float64(max(all, 1))
	return check{Name: "5xx and connection errors", OK: share < limit, Got: fmt.Sprintf("%d of %d (%.3f%%)", bad, all, 100*share), Want: fmt.Sprintf("< %g%%", 100*limit)}
}

func (l *load) drained() check {
	return check{Name: "backlog gone after the run", OK: l.drainedIn < drainLimit, Got: l.drainedIn.Round(time.Second).String(), Want: "< " + drainLimit.String()}
}

func (l *load) noDouble() check {
	return check{Name: "payments captured twice", OK: l.double == 0 && l.verified > 0, Got: fmt.Sprintf("%d of %d checked", l.double, l.verified), Want: "0"}
}
