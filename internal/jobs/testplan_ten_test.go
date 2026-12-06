package jobs

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/testdb"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TST-TEN-005: a worker job whose tenant does not own the connection (or other object) named in
// its payload is rejected — never handed to the handler, dead-lettered — and alerted (error
// log with alert=true and paymesh_jobs_tenant_mismatch_total).
func TestJobTenantConnectionMismatchRejected(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenantA := testdb.SeedTenant(t, d, "ten_job_a")
	tenantB := testdb.SeedTenant(t, d, "ten_job_b")
	const connB = "conn_job_b"
	if err := d.Tenant(ctx, db.Scope{TenantID: tenantB, Environment: "test"}, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies) VALUES ($1,$2,'test','sandbox','B','active','{"upi":["intent"]}','{INR}')`, connB, tenantB)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var logs syncBuffer
	r := NewRunner(d, 2, slog.New(slog.NewJSONHandler(&logs, nil)))
	r.PollEvery = 20 * time.Millisecond
	var mu sync.Mutex
	ran := map[string]int{}
	r.Handle("conn.probe", 5*time.Second, func(_ context.Context, j *Job) error {
		mu.Lock()
		defer mu.Unlock()
		ran[j.UniqueKey]++
		return nil
	})
	counter := metrics.Default.NewCounterVec(metrics.JobsTenantMismatchTotal, "", "kind").With("conn.probe")
	before := counter.Value()

	payload := map[string]string{"connection_id": connB}
	if err := d.System(ctx, func(tx db.Tx) error {
		for _, s := range []Spec{
			{Kind: "conn.probe", TenantID: tenantA, Environment: "test", Payload: payload, UniqueKey: "wrong-tenant"},
			{Kind: "conn.probe", TenantID: tenantB, Environment: "live", Payload: payload, UniqueKey: "wrong-env"},
			{Kind: "conn.probe", TenantID: tenantB, Environment: "test", Payload: payload, UniqueKey: "owner"},
			{Kind: "conn.probe", TenantID: tenantA, Environment: "test", Payload: map[string]string{"connection_id": "conn_gone"}, UniqueKey: "missing"},
		} {
			if err := Enqueue(ctx, tx, s); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = r.Run(rctx); close(done) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var open int
		if err := d.System(ctx, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = 'conn.probe' AND failed_at IS NULL`).Scan(&open)
		}); err != nil {
			t.Fatal(err)
		}
		if open == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if ran["wrong-tenant"] != 0 || ran["wrong-env"] != 0 {
		t.Fatalf("mismatched jobs reached the handler: %v", ran)
	}
	if ran["owner"] != 1 || ran["missing"] != 1 {
		t.Fatalf("legitimate jobs did not run once: %v", ran)
	}
	rows, err := d.Pool.Query(ctx, `SELECT unique_key, failed_at IS NOT NULL, coalesce(last_error,'') FROM jobs WHERE kind = 'conn.probe'`)
	if err != nil {
		t.Fatal(err)
	}
	dead := map[string]string{}
	for rows.Next() {
		var k, e string
		var failed bool
		if err := rows.Scan(&k, &failed, &e); err != nil {
			t.Fatal(err)
		}
		if failed {
			dead[k] = e
		}
	}
	rows.Close()
	if len(dead) != 2 || !strings.Contains(dead["wrong-tenant"], "another tenant") || !strings.Contains(dead["wrong-env"], "another tenant") {
		t.Fatalf("dead-lettered jobs: %v", dead)
	}
	if got := counter.Value() - before; got != 2 {
		t.Fatalf("mismatch counter increased by %v, want 2", got)
	}
	out := logs.String()
	if strings.Count(out, `"alert":true`) != 2 || !strings.Contains(out, `"object_tenant_id":"`+tenantB+`"`) {
		t.Fatalf("alert log: %s", out)
	}
}
