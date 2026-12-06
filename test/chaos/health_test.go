package chaos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TST-OPS-002: /health/live 200 while DB down; /health/ready 503.
//
// The database sits behind the fault proxy. With every connection cut and new ones refused,
// liveness of the api and worker processes stays 200 (it never touches dependencies) while
// readiness is 503 on both; the processes keep running, and readiness returns to 200 once the
// database is reachable again.
func TestDatabaseDownHealth(t *testing.T) {
	db := newScratchDB(t)
	px, err := NewProxy(db.HostPort())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = px.Close() })
	c := newCluster(t, db, px.Addr())
	c.Init()
	api := c.Serve("api", "api", "")
	worker := c.Serve("worker", "worker", "")

	for _, p := range []*proc{api, worker} {
		if got := p.Status("/health/live"); got != http.StatusOK {
			t.Fatalf("%s live before outage: %d", p.Name, got)
		}
	}
	px.Cut()
	for _, p := range []*proc{api, worker} {
		eventually(t, 15*time.Second, 200*time.Millisecond, p.Name+" ready 503 while the database is down", func() (bool, string) {
			got := p.Status("/health/ready")
			return got == http.StatusServiceUnavailable, fmt.Sprintf("ready=%d", got)
		})
	}
	// Liveness stays 200 throughout the outage (sampled for a few seconds) and nobody exits.
	for i := 0; i < 10; i++ {
		for _, p := range []*proc{api, worker} {
			if got := p.Status("/health/live"); got != http.StatusOK {
				t.Fatalf("%s live while the database is down: %d (want 200)", p.Name, got)
			}
			if got := p.Status("/health/ready"); got != http.StatusServiceUnavailable {
				t.Fatalf("%s ready while the database is down: %d (want 503)", p.Name, got)
			}
			if !p.Running() {
				t.Fatalf("%s exited during the database outage: %v", p.Name, p.err)
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	px.Restore()
	for _, p := range []*proc{api, worker} {
		eventually(t, 30*time.Second, 200*time.Millisecond, p.Name+" ready again after the outage", func() (bool, string) {
			got := p.Status("/health/ready")
			return got == http.StatusOK, fmt.Sprintf("ready=%d", got)
		})
	}
	// The API serves requests again (the pool reconnected).
	a := newAPI(api.URL(), c.SecretKey)
	eventually(t, 30*time.Second, 300*time.Millisecond, "payment creation after the outage", func() (bool, string) {
		_, code, err := a.CreatePayment(100_00, "", "")
		return err == nil, fmt.Sprintf("status %d: %v", code, err)
	})
}

// TST-OPS-003: Rolling restart of API replicas during load: no 5xx beyond in-flight
// (graceful shutdown 30 s).
//
// Two api replicas sit behind a minimal load balancer that, like nginx's
// proxy_next_upstream error / an ingress removing a terminating pod, moves a request to the
// other replica only when the connection could not be established (nothing was sent).
// Clients keep creating and reading payments while each replica in turn receives SIGTERM,
// exits, and is started again on the same port. Expected: no 5xx and no transport errors at
// the clients (in-flight requests complete), each replica exits 0 well within the 30 s grace.
func TestRollingRestartAPI(t *testing.T) {
	db := newScratchDB(t)
	c := newCluster(t, db, db.HostPort())
	c.Init()
	worker := c.Serve("worker", "worker", "")
	_ = worker
	replicas := []*proc{c.Serve("api-a", "api", ""), c.Serve("api-b", "api", "")}
	var mu sync.RWMutex
	backends := func() []string {
		mu.RLock()
		defer mu.RUnlock()
		return []string{replicas[0].Addr, replicas[1].Addr}
	}
	lb := newBalancer(backends)
	lbSrv := &http.Server{Handler: lb, ReadHeaderTimeout: 5 * time.Second}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = lbSrv.Serve(ln) }()
	t.Cleanup(func() { _ = lbSrv.Close() })
	a := newAPI("http://"+ln.Addr().String(), c.SecretKey)

	// Seed one payment for the reads, then slow the simulated provider down so that payment
	// creations (one provider call each) are in flight whenever a replica receives SIGTERM.
	seed, _, err := a.CreatePayment(100_00, "", "")
	if err != nil {
		t.Fatal(err)
	}
	a.SetSandboxProfile(t, c.ConnectionID, map[string]any{"latency_p50": "1500ms", "latency_p99": "1500ms"})
	// Each replica reads the profile through its connection cache: wait until both apply the
	// latency, so that a creation really is in flight for 1.5 s when SIGTERM arrives.
	const slow = 1200 * time.Millisecond
	for _, r := range replicas {
		direct := newAPI(r.URL(), c.SecretKey)
		eventually(t, time.Minute, 200*time.Millisecond, r.Name+" applies the slow provider profile", func() (bool, string) {
			start := time.Now()
			_, code, err := direct.CreatePayment(100_00, "", "")
			took := time.Since(start)
			return err == nil && took >= slow, fmt.Sprintf("creation took %s (status %d, %v)", took.Round(time.Millisecond), code, err)
		})
	}

	var stop atomic.Bool
	var total, fivexx, transport atomic.Int64
	var errMu sync.Mutex
	var errs []string
	record := func(code int, err error) {
		total.Add(1)
		switch {
		case code >= 500:
			fivexx.Add(1)
		case code == 0 && err != nil:
			transport.Add(1)
		default:
			return
		}
		errMu.Lock()
		if len(errs) < 20 {
			errs = append(errs, fmt.Sprintf("%d %v", code, err))
		}
		errMu.Unlock()
	}
	workers := 8
	if fullRun() {
		workers = 24
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for n := 0; !stop.Load(); n++ {
				if (i+n)%3 == 0 {
					_, code, err := a.CreatePayment(int64(100_00+n%50*100), "", "")
					record(code, err)
				} else {
					code, err := a.Do(http.MethodGet, "/v1/payments/"+seed.ID, nil, nil)
					record(code, err)
				}
			}
		}(i)
	}

	rounds := 1
	if fullRun() {
		rounds = 3
	}
	for r := 0; r < rounds; r++ {
		for i := range replicas {
			time.Sleep(time.Second) // load on both replicas
			old := replicas[i]
			// A creation sent straight to this replica (not through the balancer, which could
			// route it elsewhere) is waiting on the 1.5 s provider call when SIGTERM arrives;
			// draining must let it finish with a response.
			type result struct {
				code int
				err  error
				at   time.Time
			}
			inFlight := make(chan result, 1)
			sent := time.Now()
			go func() {
				_, code, err := newAPI(old.URL(), c.SecretKey).CreatePayment(100_00, "", "")
				inFlight <- result{code, err, time.Now()}
			}()
			time.Sleep(300 * time.Millisecond) // accepted and waiting on the provider
			took, err := old.Stop(35 * time.Second)
			if code := exitCode(err); code != 0 {
				t.Fatalf("%s: exit after SIGTERM: %v (code %d)", old.Name, err, code)
			}
			got := <-inFlight
			switch {
			case got.err != nil || got.code >= 300:
				t.Errorf("%s: the request in flight at SIGTERM was not drained: status %d, %v", old.Name, got.code, got.err)
			case got.at.Sub(sent) < slow:
				t.Fatalf("%s: the in-flight request finished in %s, so it was not waiting on the provider", old.Name, got.at.Sub(sent).Round(time.Millisecond))
			}
			// A response at all proves the replica answered before closing the connection.
			if took > 30*time.Second {
				t.Fatalf("%s took %s to stop (graceful shutdown budget 30 s)", old.Name, took)
			}
			if !strings.Contains(old.Log(), `"msg":"stopped"`) {
				t.Fatalf("%s did not log a clean stop", old.Name)
			}
			t.Logf("%s stopped gracefully in %s", old.Name, took.Round(time.Millisecond))
			nw := c.Serve(fmt.Sprintf("%s-r%d", old.Name, r+1), "api", old.Addr)
			mu.Lock()
			replicas[i] = nw
			mu.Unlock()
		}
	}
	time.Sleep(time.Second)
	stop.Store(true)
	wg.Wait()
	t.Logf("requests: %d, 5xx: %d, transport errors: %d, retried on refused connections: %d",
		total.Load(), fivexx.Load(), transport.Load(), lb.retried.Load())
	if fivexx.Load() > 0 || transport.Load() > 0 {
		t.Fatalf("rolling restart produced %d 5xx and %d transport errors out of %d requests: %v",
			fivexx.Load(), transport.Load(), total.Load(), errs)
	}
	if total.Load() < 30 {
		t.Fatalf("too little load to be meaningful: %d requests", total.Load())
	}
}

// balancer round-robins requests over backends and retries the next backend only when the
// connection was refused (the request never reached a server).
type balancer struct {
	backends func() []string
	next     atomic.Uint64
	retried  atomic.Int64
	proxy    *httputil.ReverseProxy
}

type backendKey struct{}

func newBalancer(backends func() []string) *balancer {
	b := &balancer{backends: backends}
	tr := &http.Transport{MaxIdleConnsPerHost: 64, IdleConnTimeout: 30 * time.Second}
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		list := b.backends()
		start, _ := ctx.Value(backendKey{}).(int)
		var last error
		d := net.Dialer{Timeout: 2 * time.Second}
		for i := 0; i < len(list); i++ {
			addr := list[(start+i)%len(list)]
			conn, err := d.DialContext(ctx, network, addr)
			if err == nil {
				if i > 0 {
					b.retried.Add(1)
				}
				return conn, nil
			}
			last = err
			if !errors.Is(err, syscall.ECONNREFUSED) {
				break
			}
		}
		return nil, last
	}
	// One logical upstream host: the dialer picks the replica, so idle connections are
	// shared, and a replica that is shutting down closes its idle ones (the transport retries
	// a replayable request — GET, or POST with Idempotency-Key — on a fresh connection).
	target, _ := url.Parse("http://paymesh-upstream")
	b.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host
		},
		Transport: tr,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "balancer: "+err.Error())
		},
	}
	return b
}

func (b *balancer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := int(b.next.Add(1) % 1024)
	b.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), backendKey{}, n)))
}

// TestConcurrentCreatesBeyondPoolSize: an api replica must stay responsive when more payment
// creations are in flight than it has database connections (12 §12.6 slow provider:
// "bounded in-flight"; 15.3 PAYMESH_DATABASE_MAX_CONNS sizes the pool, not the request
// concurrency). Regression test: found by TST-OPS-004 with a larger burst, when sendOnce held a
// pooled transaction while prepare called Registry.Get, which needed a second connection from
// the same pool, so with as many concurrent sends as connections all of them waited for each
// other. Connection and tenant cache misses now use a separate lookup pool (openLookupDB).
func TestConcurrentCreatesBeyondPoolSize(t *testing.T) {
	db := newScratchDB(t)
	c := newCluster(t, db, db.HostPort())
	c.extraEnv = []string{"PAYMESH_DATABASE_MAX_CONNS=4"}
	c.Init()
	api := c.Serve("api", "api", "")
	a := newAPI(api.URL(), c.SecretKey)
	a.hc.Timeout = 30 * time.Second
	var wg sync.WaitGroup
	var fails atomic.Int64
	for j := 0; j < 12; j++ {
		wg.Add(1)
		go func(j int) {
			defer wg.Done()
			if _, _, err := a.CreatePayment(int64(100_00+j*100), "", ""); err != nil {
				fails.Add(1)
				t.Log(err)
			}
		}(j)
	}
	wg.Wait()
	if fails.Load() > 0 {
		t.Fatalf("%d of 12 concurrent creations failed with a 4-connection pool", fails.Load())
	}
}
