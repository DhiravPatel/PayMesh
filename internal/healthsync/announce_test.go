package healthsync

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/connections"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/testdb"
)

// Merchants hear about an outage once, whatever the number of replicas, and about its end from
// the replica that saw it (connection.health_changed, 07 §7.2.4).
func TestHealthChangesAreAnnouncedOnce(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	ten := testdb.SeedTenant(t, d, "ten_hann")
	conn := "conn_hann00000000000000000001"
	exec := func(q string, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, q, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
		enabled_methods, currencies, settings, routing_order) VALUES ($1,$2,'test','sandbox','S','active','{"upi":["intent"]}','{INR}','{}',0)`, conn, ten)
	var got []string
	replica := func(name string) *Syncer {
		return &Syncer{DB: d, Monitor: health.New(health.Config{}, nil), Replica: name, Log: slog.New(slog.DiscardHandler),
			Changed: func(_ context.Context, _ db.Tx, sc db.Scope, id string, c connections.HealthChange) error {
				if id != conn || sc != (db.Scope{TenantID: ten, Environment: "test"}) || c.Method != sdk.MethodUPI || c.Since.IsZero() {
					t.Errorf("announced %s %+v %+v", id, sc, c)
				}
				got = append(got, name+":"+c.PreviousState+">"+c.State)
				return nil
			}}
	}
	a, b := replica("a"), replica("b")
	want := func(step string, events ...string) {
		t.Helper()
		if strings.Join(got, " ") != strings.Join(events, " ") {
			t.Errorf("%s: announced %v, want %v", step, got, events)
		}
		got = nil
	}
	say := func(s *Syncer, state string) {
		t.Helper()
		st := health.State{ConnectionID: conn, Method: sdk.MethodUPI, State: state, Since: time.Now()}
		if err := d.System(ctx, func(tx db.Tx) error { return s.announce(ctx, tx, st, state) }); err != nil {
			t.Fatal(err)
		}
	}

	// The whole path: failing calls open the breaker and the next sync announces it, once.
	for range 10 {
		a.Monitor.Record(health.Outcome{ConnectionID: conn, Method: sdk.MethodUPI, Kind: health.ProviderFailure, ConnectError: true, At: time.Now()})
	}
	for range 2 {
		if err := a.Once(ctx); err != nil {
			t.Fatal(err)
		}
	}
	want("a opens", "a:closed>open")

	say(b, "open")
	say(b, "closed") // b never saw the outage
	say(b, "degraded")
	want("b disagrees")
	say(a, "half_open")
	want("a probes")
	say(a, "closed")
	say(b, "closed")
	want("a recovers", "a:open>closed")

	say(b, "degraded")
	say(a, "open") // anyone may report something worse
	say(b, "degraded")
	want("it gets worse", "b:closed>degraded", "a:degraded>open")

	// a is gone: b may close it after a minute of silence.
	exec(`UPDATE connection_health SET notified_at = now() - interval '2 minutes' WHERE connection_id = $1`, conn)
	say(b, "closed")
	want("a is gone", "b:open>closed")

	// An operator's override is the operator's own doing.
	for range 10 {
		b.Monitor.Record(health.Outcome{ConnectionID: conn, Method: sdk.MethodUPI, Kind: health.ProviderFailure, ConnectError: true, At: time.Now()})
	}
	exec(`UPDATE connection_health SET override = 'forced_closed', updated_at = now() WHERE connection_id = $1`, conn)
	if err := b.merge(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.publish(ctx); err != nil {
		t.Fatal(err)
	}
	want("override")
}
