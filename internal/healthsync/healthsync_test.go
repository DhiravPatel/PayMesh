package healthsync

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/testdb"
)

func stateOf(m *health.Monitor, conn string) string {
	for _, s := range m.For(conn) {
		if s.Method == sdk.MethodUPI {
			return s.State
		}
	}
	return ""
}

func TestReplicasConverge(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	ten := testdb.SeedTenant(t, d, "ten_hsync")
	conn := "conn_hsync0000000000000000001"
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies, settings, routing_order) VALUES ($1,$2,'test','sandbox','S','active','{"upi":["intent"]}','{INR}','{}',0)`, conn, ten)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := health.New(health.Config{}, nil)
	b := health.New(health.Config{}, nil)
	sa := &Syncer{DB: d, Monitor: a, Replica: "replica-a", Log: log}
	sb := &Syncer{DB: d, Monitor: b, Replica: "replica-b", Log: log}

	// Replica A sees consecutive connect errors and opens its breaker.
	for i := 0; i < 10; i++ {
		a.Record(health.Outcome{ConnectionID: conn, Method: sdk.MethodUPI, Kind: health.ProviderFailure, ConnectError: true, At: time.Now()})
	}
	if stateOf(a, conn) != routing.HealthOpen {
		t.Fatalf("replica A state = %q, want open", stateOf(a, conn))
	}
	// B has only successes; it publishes first and must not hide A's open breaker afterwards.
	b.Record(health.Outcome{ConnectionID: conn, Method: sdk.MethodUPI, Kind: health.Success, At: time.Now()})
	if err := sa.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if err := sb.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(b, conn); got != routing.HealthOpen {
		t.Fatalf("replica B state after merge = %q, want open", got)
	}
	var stored string
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT breaker_state FROM connection_health WHERE connection_id = $1 AND method = 'upi'`, conn).Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if stored != routing.HealthOpen {
		t.Fatalf("stored state = %q: a closed replica overwrote an open breaker", stored)
	}

	// An operator override written to the table reaches both replicas, and so does its removal.
	setOverride := func(v string) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE connection_health SET override = NULLIF($2,''), updated_at = now() WHERE connection_id = $1`, conn, v)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setOverride(routing.HealthForcedClosed)
	for _, s := range []*Syncer{sa, sb} {
		if err := s.Once(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for name, m := range map[string]*health.Monitor{"A": a, "B": b} {
		if got := stateOf(m, conn); got != routing.HealthForcedClosed {
			t.Fatalf("replica %s with override = %q, want forced_closed", name, got)
		}
	}
	var override *string
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT override FROM connection_health WHERE connection_id = $1`, conn).Scan(&override)
	}); err != nil {
		t.Fatal(err)
	}
	if override == nil || *override != routing.HealthForcedClosed {
		t.Fatal("a sync overwrote the operator override")
	}
	setOverride("")
	if err := sb.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(b, conn); got == routing.HealthForcedClosed {
		t.Fatal("override removal not adopted")
	}
}
