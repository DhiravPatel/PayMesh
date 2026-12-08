// Command loadtest runs the load profiles of spec 12 §12.6 against a PayMesh test environment
// and checks them against the objectives of 15 §15.2. It needs nothing but Go; test/load/k6 holds
// the same profiles for k6.
//
//	PAYMESH_SECRET_KEY=sk_test_... go run ./tools/loadtest -base http://localhost:8080 -profile steady -rate 50 -duration 10m
//
// Load is open loop: requests start on a schedule, whether or not earlier ones have finished, so
// a slow server shows as latency and not as less load. It creates connections, a routing
// policy, a webhook endpoint and payments that it does not delete: use a throwaway installation.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

type options struct {
	base, metrics, profile, out string
	hardware, dataset, notes    string
	rate                        float64
	duration                    time.Duration
	latency                     time.Duration
	inflight                    int
	tenants                     []string // secret keys
}

type check struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	Got  string `json:"got"`
	Want string `json:"want"`
}

type report struct {
	Profile   string             `json:"profile"`
	Started   time.Time          `json:"started"`
	Duration  string             `json:"duration"`
	Rate      float64            `json:"requests_per_second"`
	Hardware  string             `json:"hardware"`
	Dataset   string             `json:"dataset"`
	Notes     string             `json:"notes,omitempty"`
	Operation map[string]opStats `json:"operations"`
	Server    map[string]float64 `json:"server"`
	Checks    []check            `json:"checks"`
	Dropped   int64              `json:"requests_not_sent"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "loadtest:", err)
		os.Exit(1)
	}
}

func run() error {
	var o options
	flag.StringVar(&o.base, "base", "http://localhost:8080", "PayMesh base URL")
	flag.StringVar(&o.metrics, "metrics", "", "metrics URL (default <base>/metrics; PAYMESH_METRICS_TOKEN is sent when set)")
	flag.StringVar(&o.profile, "profile", "steady", "steady, burst, outage, slow or storm")
	flag.Float64Var(&o.rate, "rate", 50, "requests per second (storm: payments per second)")
	flag.DurationVar(&o.duration, "duration", 2*time.Minute, "length of the run")
	flag.DurationVar(&o.latency, "provider-latency", 300*time.Millisecond, "latency of the simulated provider (subtracted to get PayMesh-added latency)")
	flag.IntVar(&o.inflight, "max-inflight", 4000, "requests in flight before the tester stops sending more")
	flag.StringVar(&o.out, "out", "", "directory for the JSON report")
	flag.StringVar(&o.hardware, "hardware", fmt.Sprintf("%s/%s, %d CPUs, everything on one machine", runtime.GOOS, runtime.GOARCH, runtime.NumCPU()), "hardware, recorded in the report")
	flag.StringVar(&o.dataset, "dataset", "unspecified", "dataset, recorded in the report")
	flag.StringVar(&o.notes, "notes", "", "configuration notes, recorded in the report")
	flag.Parse()
	o.base = strings.TrimRight(o.base, "/")
	if o.metrics == "" {
		o.metrics = o.base + "/metrics"
	}
	o.tenants = strings.Split(os.Getenv("PAYMESH_SECRET_KEY"), ",")
	for _, k := range o.tenants {
		if !strings.HasPrefix(k, "sk_test_") {
			return errors.New("PAYMESH_SECRET_KEY must hold test secret keys (sk_test_...), separated by commas: never load-test live")
		}
	}
	p, ok := profiles[o.profile]
	if !ok {
		return fmt.Errorf("unknown profile %q", o.profile)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	l, err := newLoad(ctx, o, p)
	if err != nil {
		return err
	}
	defer l.close()
	rep, err := l.run(ctx)
	if err != nil {
		return err
	}
	rep.print(os.Stdout)
	if o.out != "" {
		if err := os.MkdirAll(o.out, 0o750); err != nil {
			return err
		}
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		name := filepath.Join(o.out, o.profile+"-"+rep.Started.UTC().Format("20060102T150405Z")+".json")
		if err := os.WriteFile(name, append(b, '\n'), 0o600); err != nil {
			return err
		}
	}
	for _, c := range rep.Checks {
		if !c.OK {
			return errors.New("the run missed an objective")
		}
	}
	return nil
}

func (r *report) print(w *os.File) {
	fmt.Fprintf(w, "%s: %g/s for %s, %s, %s\n", r.Profile, r.Rate, r.Duration, r.Hardware, r.Dataset)
	names := make([]string, 0, len(r.Operation))
	for n := range r.Operation {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		s := r.Operation[n]
		fmt.Fprintf(w, "  %-26s n=%-7d p50 %7.1f  p95 %7.1f  p99 %7.1f  max %7.0f ms  %v\n", n, s.Count, s.P50, s.P95, s.P99, s.Max, s.Codes)
	}
	names = names[:0]
	for n := range r.Server {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		fmt.Fprintf(w, "  server %-40s %.6g\n", n, r.Server[n])
	}
	if r.Dropped > 0 {
		fmt.Fprintf(w, "  %d requests were not sent: -max-inflight reached\n", r.Dropped)
	}
	for _, c := range r.Checks {
		mark := "ok  "
		if !c.OK {
			mark = "FAIL"
		}
		fmt.Fprintf(w, "  %s %s: %s (want %s)\n", mark, c.Name, c.Got, c.Want)
	}
}
