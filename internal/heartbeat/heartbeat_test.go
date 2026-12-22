package heartbeat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/testdb"
)

type monitor struct {
	mu     sync.Mutex
	paths  []string
	bodies []Status
	status int
}

func (m *monitor) handler(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var st Status
	_ = json.NewDecoder(r.Body).Decode(&st)
	m.paths, m.bodies = append(m.paths, r.Method+" "+r.URL.Path), append(m.bodies, st)
	if m.status != 0 {
		w.WriteHeader(m.status)
	}
}

func (m *monitor) last() (string, Status) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.paths[len(m.paths)-1], m.bodies[len(m.bodies)-1]
}

func newPinger(t *testing.T, d *db.DB, base, fail string, log *bytes.Buffer) (*Pinger, *metrics.Registry) {
	t.Helper()
	reg := metrics.NewRegistry()
	return New(Config{DB: d, URL: base + "/ping/token-123", FailURL: fail, MaxLag: time.Minute, Replica: "r1", Version: "v1",
		Log: slog.New(slog.NewTextHandler(log, nil))}, reg), reg
}

func exec(t *testing.T, d *db.DB, q string, args ...any) {
	t.Helper()
	if err := d.System(context.Background(), func(tx db.Tx) error { _, err := tx.Exec(context.Background(), q, args...); return err }); err != nil {
		t.Fatal(err)
	}
}

// The monitor hears from PayMesh only while events and jobs keep moving.
func TestHeartbeat(t *testing.T) {
	d := testdb.New(t)
	ten := testdb.SeedTenant(t, d, "ten_hb")
	m := &monitor{}
	srv := httptest.NewServer(http.HandlerFunc(m.handler))
	defer srv.Close()
	var log bytes.Buffer
	p, reg := newPinger(t, d, srv.URL, "", &log)
	ctx := context.Background()

	if got := p.Beat(ctx); got != "ok" {
		t.Fatalf("healthy: %s (%s)", got, log.String())
	}
	path, st := m.last()
	if path != "POST /ping/token-123" || st.Status != "ok" || st.Replica != "r1" || st.Version != "v1" || len(st.Problems) != 0 {
		t.Fatalf("ping: %s %+v", path, st)
	}

	// A job nobody claimed for longer than the limit: the worker is stuck, so it stays silent.
	exec(t, d, `INSERT INTO jobs (kind, payload, run_at, max_attempts, tenant_id) VALUES ('test.stuck', '{}', now() - interval '10 minutes', 3, $1)`, ten)
	if got := p.Beat(ctx); got != "skipped" {
		t.Fatalf("stuck job without a fail URL: %s", got)
	}
	if len(m.paths) != 1 {
		t.Fatalf("pinged while stuck: %v", m.paths)
	}
	if !strings.Contains(log.String(), "due job has waited") {
		t.Fatalf("the problem is not logged: %s", log.String())
	}

	// With a fail URL the monitor is told why at once.
	p2, _ := newPinger(t, d, srv.URL, srv.URL+"/ping/token-123/fail", &log)
	if got := p2.Beat(ctx); got != "failing" {
		t.Fatalf("stuck job with a fail URL: %s", got)
	}
	if path, st := m.last(); path != "POST /ping/token-123/fail" || st.Status != "failing" || st.JobLagSeconds < 500 || len(st.Problems) != 1 {
		t.Fatalf("fail ping: %s %+v", path, st)
	}
	exec(t, d, `DELETE FROM jobs WHERE kind='test.stuck'`)

	// A monitor that refuses the ping is counted, and its URL (with the token) is never logged.
	m.status = http.StatusServiceUnavailable
	if got := p.Beat(ctx); got != "error" {
		t.Fatalf("refused ping: %s", got)
	}
	srv.Close()
	if got := p.Beat(ctx); got != "error" {
		t.Fatalf("unreachable monitor: %s", got)
	}
	if strings.Contains(log.String(), "token-123") {
		t.Fatalf("the monitor's URL was logged: %s", log.String())
	}
	var out bytes.Buffer
	_ = reg.WriteText(&out)
	for _, want := range []string{`paymesh_heartbeat_pings_total{result="ok"} 1`, `paymesh_heartbeat_pings_total{result="skipped"} 1`,
		`paymesh_heartbeat_pings_total{result="error"} 2`, "paymesh_heartbeat_last_ok_timestamp_seconds "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("metrics lack %q:\n%s", want, out.String())
		}
	}
}

func TestOffWithoutURL(t *testing.T) {
	if p := New(Config{}, metrics.NewRegistry()); p != nil {
		t.Fatal("a pinger without a URL")
	}
	var p *Pinger
	p.Register(nil) // no URL: nothing to register
}

func TestRedirectsStayOnTheHost(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("followed a redirect to another host") }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/x", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	p := New(Config{URL: srv.URL, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, metrics.NewRegistry())
	if err := p.send(context.Background(), srv.URL, Status{Status: "ok"}); err == nil {
		t.Fatal("a redirect to another host counted as accepted")
	}
}

// The real path: the cron schedules the ping, a worker claims it, the monitor hears from it.
func TestPingedByAWorker(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the next 30 s boundary")
	}
	d := testdb.New(t)
	got := make(chan Status, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var st Status
		_ = json.NewDecoder(r.Body).Decode(&st)
		got <- st
	}))
	defer srv.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	p := New(Config{DB: d, URL: srv.URL, Interval: 30 * time.Second, Replica: "r1", Log: log}, metrics.NewRegistry())
	r := jobs.NewRunner(d, 2, log)
	p.Register(r)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case st := <-got:
		if st.Status != "ok" || st.Replica != "r1" {
			t.Fatalf("ping: %+v", st)
		}
	case <-time.After(50 * time.Second):
		t.Fatal("no ping within one interval")
	}
}
