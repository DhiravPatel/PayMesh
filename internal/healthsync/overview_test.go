package healthsync

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/paymesh/paymesh/internal/analytics"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/testdb"
)

// The home page lists a breaker an operator forced open, and not one left over from an ended process.
func TestOverviewListsOpenBreakers(t *testing.T) {
	ctx, d := context.Background(), testdb.New(t)
	ten := testdb.SeedTenant(t, d, "ten_hsync_ov")
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `WITH c AS (INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
				SELECT id, $1, 'test', 'sandbox', 'S', 'active', '{"upi":[]}', '{INR}' FROM unnest('{conn_forced,conn_old}'::text[]) id RETURNING id)
			INSERT INTO connection_health (connection_id, tenant_id, environment, method, breaker_state, override, window_stats, updated_at)
			SELECT id, $1, 'test', 'upi', CASE id WHEN 'conn_forced' THEN 'forced_open' ELSE 'open' END, CASE id WHEN 'conn_forced' THEN 'forced_open' END, '{}',
				CASE id WHEN 'conn_forced' THEN now() ELSE now() - interval '1 day' END FROM c`, ten)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := &Syncer{DB: d, Monitor: health.New(health.Config{}, nil), Replica: "r", Log: log}
	for range 2 {
		if err := s.Once(ctx); err != nil {
			t.Fatal(err)
		}
	}
	o, err := analytics.New(d, log).Overview(ctx, db.Scope{TenantID: ten, Environment: "test"})
	if err != nil || len(o.BreakersOpen) != 1 || o.BreakersOpen[0].ConnectionID != "conn_forced" {
		t.Fatalf("%+v %v", o.BreakersOpen, err)
	}
}
