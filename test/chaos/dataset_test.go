package chaos

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// seeded is what seedDataset created, for checks after an upgrade or a restore.
type seeded struct {
	Payments map[string]payment // id -> state after settling
	Refunded string             // a succeeded payment with a partial refund
}

// seedDataset creates a realistic dataset through the API of a running installation: a
// webhook endpoint with deliveries, payments that succeed, decline, time out after accept
// (unknown → resolved by inquiry) and use manual capture (then captured), a partial refund,
// and the events, operations, observations, idempotency records, audit rows and sandbox state
// all of that writes. It waits until everything has settled.
func seedDataset(t *testing.T, db *scratchDB, a *apiClient, n int) seeded {
	t.Helper()
	recv := newReceiver(t, 0)
	var ep struct {
		Secret string `json:"secret"`
	}
	if _, err := a.Do(http.MethodPost, "/v1/admin/webhook_endpoints",
		map[string]any{"url": recv.srv.URL + "/hooks", "events": []string{"payment.*", "refund.*"}}, &ep); err != nil {
		t.Fatal(err)
	}
	recv.secret.Store(ep.Secret)
	if _, err := a.Do(http.MethodPost, "/v1/customers", map[string]any{"email": "buyer@example.com", "name": "Chaos Buyer"}, nil); err != nil {
		t.Fatal(err)
	}
	var manual []string
	for i := 0; i < n; i++ {
		base := int64(300_00 + i*100)
		capture := ""
		var amount int64
		switch i % 5 {
		case 0, 1:
			amount = base // success after the collect is approved
		case 2:
			amount = base + 1 // declined
		case 3:
			amount = base + 6 // timeout after accept → unknown → inquiry → succeeded
		case 4:
			amount, capture = base+18, "manual" // authorized, captured below
		}
		p, _, err := a.CreatePayment(amount, "", capture)
		if err != nil {
			t.Fatal(err)
		}
		if capture == "manual" {
			manual = append(manual, p.ID)
		}
	}
	eventually(t, 90*time.Second, 500*time.Millisecond, "seed payments settled", func() (bool, string) {
		open := db.Int(`SELECT count(*) FROM payments WHERE status IN ('created','requires_customer_action','processing')`)
		return open == 0, fmt.Sprintf("%d payments not settled", open)
	})
	for _, id := range manual {
		if _, err := a.Do(http.MethodPost, "/v1/payments/"+id+"/capture", map[string]any{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	ids := db.Strings(`SELECT id FROM payments WHERE status = 'succeeded' AND capture_method = 'automatic' ORDER BY created_at LIMIT 1`)
	if len(ids) == 0 {
		t.Fatal("no succeeded payment to refund")
	}
	var s seeded
	s.Refunded = ids[0]
	if _, err := a.Do(http.MethodPost, "/v1/refunds", map[string]any{"payment_id": s.Refunded, "amount": 50_00}, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, 90*time.Second, 500*time.Millisecond, "seed settled", func() (bool, string) {
		open := db.Int(`SELECT count(*) FROM payments WHERE status IN ('created','requires_customer_action','processing','authorized')`)
		refunds := db.Int(`SELECT count(*) FROM refunds WHERE status NOT IN ('succeeded','failed','cancelled')`)
		ops := db.Int(`SELECT count(*) FROM operations WHERE status IN ('pending','sent')`)
		undelivered := db.Int(`SELECT count(*) FROM outbox_events WHERE dispatched_at IS NULL`) +
			db.Int(`SELECT count(*) FROM webhook_deliveries WHERE status <> 'succeeded'`)
		return open+refunds+ops+undelivered == 0, fmt.Sprintf("%d open payments, %d open refunds, %d open operations, %d undelivered", open, refunds, ops, undelivered)
	})
	s.Payments = map[string]payment{}
	for _, id := range db.Strings(`SELECT id FROM payments`) {
		var p payment
		if _, err := a.Do(http.MethodGet, "/v1/payments/"+id, nil, &p); err != nil {
			t.Fatal(err)
		}
		s.Payments[id] = p
	}
	if got := db.Int(`SELECT count(DISTINCT status) FROM payments`); got < 2 {
		t.Fatalf("dataset has payments in %d states only", got)
	}
	return s
}

// checkSeeded reads every seeded payment through the API of the upgraded / restored
// installation and compares it with the state before, then writes to it (a refund) and
// creates a new payment, proving the installation is fully operational on the old data.
func checkSeeded(t *testing.T, a *apiClient, s seeded) {
	t.Helper()
	for id, want := range s.Payments {
		var got payment
		if _, err := a.Do(http.MethodGet, "/v1/payments/"+id, nil, &got); err != nil {
			t.Fatalf("seeded payment %s: %v", id, err)
		}
		if got != want {
			t.Errorf("payment %s: %+v, was %+v", id, got, want)
		}
	}
	if _, err := a.Do(http.MethodPost, "/v1/refunds", map[string]any{"payment_id": s.Refunded, "amount": 10_00}, nil); err != nil {
		t.Errorf("refund on a seeded payment: %v", err)
	}
	if _, _, err := a.CreatePayment(123_00, "", ""); err != nil {
		t.Errorf("new payment: %v", err)
	}
}

// copyProjection copies every row of every table that exists in dst from src, keeping only
// the columns dst has (the projection of the data onto an older schema). Triggers and foreign
// keys are disabled during the load (session_replication_role = replica, superuser) so the
// table order does not matter; sequences are moved past the copied ids afterwards.
func copyProjection(t *testing.T, src, dst *scratchDB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	sc, err := pgx.Connect(ctx, src.admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close(ctx)
	dc, err := pgx.Connect(ctx, dst.admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer dc.Close(ctx)
	if _, err := dc.Exec(ctx, `SET session_replication_role = replica`); err != nil {
		t.Fatalf("session_replication_role (the admin DSN must be a superuser): %v", err)
	}
	tables := dst.Strings(`SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r','p') AND NOT c.relispartition AND c.relname <> 'schema_migrations' ORDER BY 1`)
	cols := func(d *scratchDB, tbl string) map[string]bool {
		out := map[string]bool{}
		for _, c := range d.Strings(`SELECT column_name::text FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = $1 AND is_generated = 'NEVER'`, tbl) {
			out[c] = true
		}
		return out
	}
	for _, tbl := range tables {
		have := cols(src, tbl)
		var list []string
		for _, c := range dst.Strings(`SELECT column_name::text FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = $1 AND is_generated = 'NEVER' ORDER BY ordinal_position`, tbl) {
			if have[c] {
				list = append(list, pgx.Identifier{c}.Sanitize())
			}
		}
		if len(list) == 0 {
			t.Fatalf("table %s: no common columns", tbl)
		}
		colList := strings.Join(list, ", ")
		name := pgx.Identifier{tbl}.Sanitize()
		pr, pw := io.Pipe()
		errc := make(chan error, 1)
		go func() {
			_, err := sc.PgConn().CopyTo(ctx, pw, fmt.Sprintf(`COPY (SELECT %s FROM %s) TO STDOUT`, colList, name))
			_ = pw.CloseWithError(err)
			errc <- err
		}()
		if _, err := dc.PgConn().CopyFrom(ctx, pr, fmt.Sprintf(`COPY %s (%s) FROM STDIN`, name, colList)); err != nil {
			t.Fatalf("copy %s: %v", tbl, err)
		}
		if err := <-errc; err != nil {
			t.Fatalf("copy %s out: %v", tbl, err)
		}
	}
	rows, err := dc.Query(ctx, `SELECT c.table_name::text, c.column_name::text, pg_get_serial_sequence(quote_ident(c.table_name), c.column_name)
		FROM information_schema.columns c WHERE c.table_schema = 'public'
		AND (c.column_default LIKE 'nextval(%' OR c.is_identity = 'YES')`)
	if err != nil {
		t.Fatal(err)
	}
	type seq struct{ tbl, col, seq string }
	var seqs []seq
	for rows.Next() {
		var s seq
		var name *string
		if err := rows.Scan(&s.tbl, &s.col, &name); err != nil {
			t.Fatal(err)
		}
		if name != nil {
			s.seq = *name
			seqs = append(seqs, s)
		}
	}
	rows.Close()
	for _, s := range seqs {
		q := fmt.Sprintf(`SELECT setval($1, coalesce((SELECT max(%s) FROM %s), 0) + 1, false)`,
			pgx.Identifier{s.col}.Sanitize(), pgx.Identifier{s.tbl}.Sanitize())
		if _, err := dc.Exec(ctx, q, s.seq); err != nil {
			t.Fatalf("setval %s: %v", s.seq, err)
		}
	}
}

// compareCounts fails on any table whose row count differs.
func compareCounts(t *testing.T, what string, want, got map[string]int64, skip ...string) {
	t.Helper()
	ignore := map[string]bool{}
	for _, s := range skip {
		ignore[s] = true
	}
	total := int64(0)
	for tbl, n := range want {
		if ignore[tbl] {
			continue
		}
		total += n
		g, ok := got[tbl]
		if !ok {
			t.Errorf("%s: table %s missing", what, tbl)
			continue
		}
		if g != n {
			t.Errorf("%s: table %s has %d rows, source %d", what, tbl, g, n)
		}
	}
	for tbl := range got {
		if _, ok := want[tbl]; !ok && !ignore[tbl] {
			t.Errorf("%s: unexpected table %s", what, tbl)
		}
	}
	t.Logf("%s: %d tables, %d rows compared", what, len(want)-len(ignore), total)
}

// pgToolsDir finds PostgreSQL client tools whose major version is at least the server's
// (pg_dump refuses newer servers). PAYMESH_TEST_PG_BINDIR overrides the search.
func pgToolsDir(t *testing.T, db *scratchDB) string {
	t.Helper()
	server := db.Int(`SELECT current_setting('server_version_num')::int`) / 10000
	var dirs []string
	if d := os.Getenv("PAYMESH_TEST_PG_BINDIR"); d != "" {
		dirs = append(dirs, d)
	}
	dirs = append(dirs, filepath.SplitList(os.Getenv("PATH"))...)
	for _, root := range []string{"/opt/homebrew/opt", "/usr/local/opt"} {
		dirs = append(dirs, fmt.Sprintf("%s/postgresql@%d/bin", root, server))
	}
	dirs = append(dirs, fmt.Sprintf("/usr/lib/postgresql/%d/bin", server))
	re := regexp.MustCompile(`\(PostgreSQL\) (\d+)`)
	for _, d := range dirs {
		bin := filepath.Join(d, "pg_dump")
		out, err := exec.Command(bin, "--version").Output()
		if err != nil {
			continue
		}
		m := re.FindSubmatch(out)
		if m == nil {
			continue
		}
		if v, _ := strconv.ParseInt(string(m[1]), 10, 64); v >= server {
			if _, err := os.Stat(filepath.Join(d, "pg_restore")); err == nil {
				return d
			}
		}
	}
	t.Skipf("no pg_dump/pg_restore >= %d found (set PAYMESH_TEST_PG_BINDIR)", server)
	return ""
}
