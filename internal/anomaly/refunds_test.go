package anomaly

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

func TestJudge(t *testing.T) {
	inr := func(hour, count int, amount float64) bucket { return bucket{hour, "INR", count, amount} }
	// every returns the same busy hour on n different days, one every step days.
	every := func(n, step, count int, amount float64) []bucket {
		var out []bucket
		for i := range n {
			out = append(out, inr(i*step*24+5, count, amount))
		}
		return out
	}
	for name, tc := range map[string]struct {
		last, history []bucket
		count, value  bool
	}{
		"new tenant, few refunds":            {last: []bucket{inr(0, 19, 1e9)}},
		"new tenant, many refunds":           {last: []bucket{inr(0, 20, 100)}, count: true},
		"counted across currencies":          {last: []bucket{inr(0, 12, 100), {0, "USD", 12, 100}}, count: true},
		"three times the usual hour":         {last: []bucket{inr(0, 60, 6000)}, history: every(28, 1, 20, 2000)},
		"more than three times":              {last: []bucket{inr(0, 61, 6100)}, history: every(28, 1, 20, 2000), count: true, value: true},
		"weekly refund run":                  {last: []bucket{inr(0, 500, 50000)}, history: every(4, 7, 500, 50000)},
		"two earlier bursts are not usual":   {last: []bucket{inr(0, 500, 50000)}, history: every(2, 7, 500, 50000), count: true, value: true},
		"few refunds worth 20 usual ones":    {last: []bucket{inr(0, 3, 2000)}, history: every(28, 1, 1, 100), value: true},
		"few refunds worth less":             {last: []bucket{inr(0, 3, 1999)}, history: every(28, 1, 1, 100)},
		"two large refunds":                  {last: []bucket{inr(0, 2, 1e9)}, history: every(28, 1, 1, 100)},
		"too little history for the value":   {last: []bucket{inr(0, 5, 1e9)}, history: every(9, 1, 1, 100)},
		"history in another currency counts": {last: []bucket{{0, "USD", 30, 1e9}}, history: every(28, 1, 20, 100)},
	} {
		b := judge(tc.last, tc.history)
		if got := b != nil && b.byCount; got != tc.count {
			t.Errorf("%s: by count %v, want %v (%+v)", name, got, tc.count, b)
		}
		if got := b != nil && len(b.byValue) > 0; got != tc.value {
			t.Errorf("%s: by value %v, want %v (%+v)", name, got, tc.value, b)
		}
	}
}

type discard struct{}

func (discard) Send(context.Context, string, string, []byte) error { return nil }

// A burst is recorded once an hour per tenant and environment and e-mailed to the active owners
// (live only); nothing is written for a tenant within its own normal.
func TestRefundBurst(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, q, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	scan := func(q string, dst []any, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { return tx.QueryRow(ctx, q, args...).Scan(dst...) }); err != nil {
			t.Fatal(err)
		}
	}
	exec(`ALTER TABLE refunds DROP CONSTRAINT refunds_attempt_id_fkey`) // refunds without payments are enough here
	attacked, busy := testdb.SeedTenant(t, d, "ten_attacked"), testdb.SeedTenant(t, d, "ten_busy")
	if err := d.System(ctx, func(tx db.Tx) error {
		for email, role := range map[string]string{"owner@example.com": auth.RoleOwner, "gone@example.com": auth.RoleOwner,
			"root@localhost": auth.RoleOwner, "admin@example.com": auth.RoleAdmin} {
			if _, err := auth.CreateUser(ctx, tx, email, "", "a-very-long-password", attacked, role); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE users SET status = 'disabled' WHERE email = 'gone@example.com'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	refunds := func(tenant, env, origin, by string, n int, at time.Time) {
		t.Helper()
		for range n {
			id := ids.New(ids.Refund)
			exec(`INSERT INTO refunds (id, tenant_id, environment, payment_id, attempt_id, connection_id, amount, currency, status, provider_reference, origin, created_by, created_at)
				VALUES ($1,$2,$3,'pay_1','att_1','conn_1',12500,'INR','pending',$1,$4,$5,$6)`, id, tenant, env, origin, by, at)
		}
	}
	for day := 1; day <= 5; day++ {
		refunds(busy, "live", "merchant", "key_b", 25, now.Add(-time.Duration(day)*24*time.Hour))
	}
	refunds(busy, "live", "merchant", "key_b", 30, now.Add(-10*time.Minute))
	refunds(attacked, "live", "provider_auto", "", 40, now.Add(-10*time.Minute))
	refunds(attacked, "live", "merchant", "key_stolen", 19, now.Add(-10*time.Minute))
	det := &Detector{DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now },
		Mail: &notify.Mailer{From: "PayMesh <no-reply@paymesh.test>", Transport: discard{}, Sealer: vault.New(d, kek), BaseURL: "https://pay.example.com"}}
	check := func(events, mails int) {
		t.Helper()
		if err := det.Check(ctx); err != nil {
			t.Fatal(err)
		}
		var e, m int
		scan(`SELECT (SELECT count(*) FROM audit_events WHERE action = $1), (SELECT count(*) FROM jobs WHERE kind = $2)`, []any{&e, &m}, ActionRefundBurst, notify.JobKind)
		if e != events || m != mails {
			t.Fatalf("%d events and %d e-mails, want %d and %d", e, m, events, mails)
		}
	}
	check(0, 0)

	before := burstsTotal.With("live").Value()
	refunds(attacked, "live", "merchant", "usr_1", 1, now.Add(-5*time.Minute))
	refunds(attacked, "test", "merchant", "key_test", 20, now.Add(-5*time.Minute))
	var owners int
	scan(`SELECT count(*) FROM users WHERE status = 'active' AND email IN ('owner@example.com','root@localhost')`, []any{&owners})
	check(2, owners)
	if n := burstsTotal.With("live").Value() - before; n != 1 {
		t.Fatalf("live bursts counted: %v", n)
	}
	var tenant, actor, details string
	scan(`SELECT tenant_id, actor_type, details::text FROM audit_events WHERE action = $1 AND environment = 'live'`, []any{&tenant, &actor, &details}, ActionRefundBurst)
	if tenant != attacked || actor != "system" || !strings.Contains(details, `"refunds": 20`) || !strings.Contains(details, `"top_actor": "key_stolen"`) ||
		!strings.Contains(details, `"INR": 250000`) {
		t.Fatalf("event of %s by %s: %s", tenant, actor, details)
	}
	check(2, owners) // the same hour

	// Still going on an hour later: reported again.
	now = now.Add(61 * time.Minute)
	refunds(attacked, "live", "merchant", "key_stolen", 25, now.Add(-time.Minute))
	check(3, 2*owners)
}
