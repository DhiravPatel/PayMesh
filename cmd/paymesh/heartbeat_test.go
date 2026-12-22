package main

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/heartbeat"
	"github.com/paymesh/paymesh/internal/testdb"
)

// The worker pings the outside monitor only when one is configured.
func TestWorkerHeartbeatJob(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	home := t.TempDir()
	for i, url := range []string{"", "http://localhost:9/ping/x"} {
		env := map[string]string{"HOME": home, "PAYMESH_DATABASE_URL": d.Pool.Config().ConnString(), "PAYMESH_DATABASE_MAX_CONNS": "4",
			"PAYMESH_HEARTBEAT_URL": url}
		c, err := config.Load(config.Options{Getenv: func(k string) string { return env[k] }, Local: true, Defaults: sandboxDefaults})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := runInit(ctx, c, initOptions{tenantName: "Beat", country: "IN", currency: "INR", adminEmail: "admin@localhost"}); err != nil {
				t.Fatal(err)
			}
		}
		s, err := build(ctx, c, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		has := slices.Contains(s.worker().Kinds(), heartbeat.JobKind)
		s.lookup.Close()
		s.d.Close()
		if has != (url != "") {
			t.Errorf("heartbeat URL %q: job registered %v", url, has)
		}
	}
}
