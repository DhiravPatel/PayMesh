package risk

import (
	"bytes"
	"context"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/pepper"
	"github.com/paymesh/paymesh/internal/testdb"
)

var (
	oldPepper = []byte("risk-old-pepper-0123456789abcdefghij")
	newPepper = []byte("risk-new-pepper-0123456789abcdefghij")
)

// Velocity counters keep counting across a pepper rotation: events recorded under the previous
// pepper are included while it is configured, new ones use the current pepper, and once it is
// removed only they count.
func TestVelocityAcrossPepperRotation(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenant := testdb.SeedTenant(t, d, "ten_risk_rotate")
	sc := db.Scope{TenantID: tenant, Environment: "test"}
	record := func(p *PGFacts) {
		t.Helper()
		in := input(1000, "")
		in.TenantID, in.Environment, in.Email = tenant, sdk.EnvTest, "buyer@example.com"
		if err := d.Tenant(ctx, sc, func(tx db.Tx) error { return p.RecordAttempt(ctx, tx, in) }); err != nil {
			t.Fatal(err)
		}
	}
	f, err := ParseVelocityField("velocity.attempts.email.24h")
	if err != nil {
		t.Fatal(err)
	}
	if f.Window != MaxVelocityWindow() || MaxVelocityWindow() != 24*time.Hour {
		t.Fatalf("longest velocity window %s", MaxVelocityWindow())
	}
	count := func(p *PGFacts) int64 {
		t.Helper()
		n, err := p.Velocity(ctx, tenant, sdk.EnvTest, f, "buyer@example.com", "INR")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := &PGFacts{DB: d, Pepper: oldPepper}
	rotating := &PGFacts{DB: d, Pepper: newPepper, PreviousPepper: oldPepper}
	after := &PGFacts{DB: d, Pepper: newPepper}
	record(before)
	record(before)
	record(rotating)
	if b, r, a := count(before), count(rotating), count(after); b != 2 || r != 3 || a != 1 {
		t.Fatalf("attempts: old pepper %d, rotating %d, new pepper alone %d; want 2, 3, 1", b, r, a)
	}
	f, err = ParseVelocityField("velocity.amount.email.24h")
	if err != nil {
		t.Fatal(err)
	}
	if n := count(rotating); n != 3000 {
		t.Fatalf("amount over both peppers: %d", n)
	}
}

// A blocklist entry hashed under the previous pepper keeps matching during a rotation and is
// re-keyed when it matches, is added again or is erased; after the rotation it needs only the
// current pepper.
func TestBlocklistPepperRotation(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenant := testdb.SeedTenant(t, d, "ten_risk_lists_rotate")
	sc := db.Scope{TenantID: tenant, Environment: "test"}
	before := &PGFacts{DB: d, Pepper: oldPepper}
	rotating := &PGFacts{DB: d, Pepper: newPepper, PreviousPepper: oldPepper}
	after := &PGFacts{DB: d, Pepper: newPepper}
	write := func(fn func(tx db.Tx) error) {
		t.Helper()
		if err := d.Tenant(ctx, sc, fn); err != nil {
			t.Fatal(err)
		}
	}
	// add stores value as the admin API does: PrepareEntry, then an insert that conflicts on
	// the list and hash.
	add := func(p *PGFacts, list, kind, value string) {
		t.Helper()
		write(func(tx db.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO blocklists (id, tenant_id, environment, name, kind) VALUES ($1,$2,$3,$4,$5)
				ON CONFLICT DO NOTHING`, "bl_rot_"+list, tenant, "test", list, kind); err != nil {
				return err
			}
			norm, err := NormalizeEntry(kind, value)
			if err != nil {
				return err
			}
			h, display, err := p.PrepareEntry(ctx, tx, sc, kind, norm)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `INSERT INTO blocklist_entries (list_id, tenant_id, environment, value, value_hash, pepper_id)
				VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (list_id, value_hash) WHERE value_hash IS NOT NULL DO UPDATE SET value = EXCLUDED.value`,
				"bl_rot_"+list, tenant, "test", display, h, p.PepperID())
			return err
		})
	}
	type entry struct {
		hash     []byte
		pepperID string
		value    string
	}
	entries := func(list string) []entry {
		t.Helper()
		var out []entry
		write(func(tx db.Tx) error {
			rows, err := tx.Query(ctx, `SELECT value_hash, coalesce(pepper_id, ''), value FROM blocklist_entries WHERE list_id = $1 AND tenant_id = $2 ORDER BY id`, "bl_rot_"+list, tenant)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var e entry
				if err := rows.Scan(&e.hash, &e.pepperID, &e.value); err != nil {
					return err
				}
				out = append(out, e)
			}
			return rows.Err()
		})
		return out
	}
	in := func(p *PGFacts, list, value string) bool {
		t.Helper()
		m, ok, err := p.InList(ctx, tenant, sdk.EnvTest, list, "", value)
		if err != nil || !ok {
			t.Fatalf("InList(%s, %s): ok=%v err=%v", list, value, ok, err)
		}
		return m
	}

	// A match re-keys the entry, in every list of the scope and kind that holds the value.
	add(before, "emails", KindEmail, "fraud@example.com")
	add(before, "more_emails", KindEmail, "Fraud@Example.com")
	add(before, "emails", KindEmail, "other@example.com")
	if in(after, "emails", "fraud@example.com") {
		t.Fatal("matched without the pepper that hashed the entry")
	}
	if !in(rotating, "emails", "FRAUD@example.com") || in(rotating, "emails", "nobody@example.com") {
		t.Fatal("an entry hashed under the previous pepper must match during the rotation")
	}
	want := after.ListValueHash(tenant, "test", KindEmail, "fraud@example.com")
	for _, list := range []string{"emails", "more_emails"} {
		e := entries(list)[0]
		if !bytes.Equal(e.hash, want) || e.pepperID != pepper.ID(newPepper) {
			t.Fatalf("%s: entry not re-keyed: %+v", list, e)
		}
	}
	if e := entries("emails")[1]; e.pepperID != pepper.ID(oldPepper) {
		t.Fatalf("an entry that did not match was re-keyed: %+v", e)
	}
	if !in(after, "emails", "fraud@example.com") || !in(after, "more_emails", "fraud@example.com") {
		t.Fatal("re-keyed entry does not match under the current pepper alone")
	}

	// Adding the value again finds the old entry instead of adding a second one.
	add(before, "phones", KindPhone, "+919999988888")
	add(rotating, "phones", KindPhone, "+91 99999 88888")
	if e := entries("phones"); len(e) != 1 || e[0].pepperID != pepper.ID(newPepper) {
		t.Fatalf("re-added entry: %+v", e)
	}

	// Erasure reaches entries hashed under the previous pepper: the display value goes, the
	// block stays.
	add(before, "vpas", KindVPA, "mule@okbank")
	var ids Identifiers
	ids.Add("", "", "mule@okbank")
	var n int64
	write(func(tx db.Tx) error {
		var err error
		n, err = rotating.EraseListValues(ctx, tx, sc, ids)
		return err
	})
	if e := entries("vpas"); n != 1 || len(e) != 1 || e[0].value != "" || e[0].pepperID != pepper.ID(newPepper) || !in(after, "vpas", "mule@okbank") {
		t.Fatalf("erasure during a rotation: %d %+v", n, e)
	}

	counts, err := ListPepperCounts(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if cur, prev, other := counts.Split(rotating.peppers()); cur != 4 || prev != 1 || other != 0 || counts.Unknown != 0 {
		t.Fatalf("counts %+v: current %d, previous %d, other %d", counts, cur, prev, other)
	}
	write(func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE blocklist_entries SET pepper_id = NULL WHERE tenant_id = $1`, tenant)
		return err
	})
	if n, err := BackfillPepperIDs(ctx, d, pepper.ID(newPepper)); err != nil || n != 5 {
		t.Fatalf("fingerprint backfill: %d %v", n, err)
	}
	if n, err := BackfillPepperIDs(ctx, d, "other"); err != nil || n != 0 {
		t.Fatalf("second fingerprint backfill: %d %v", n, err)
	}
}

// The hourly conversion of plaintext entries hashes under the current pepper, records its
// fingerprint and treats an entry hashed under the previous pepper as the same value.
func TestListBackfillDuringPepperRotation(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenant := testdb.SeedTenant(t, d, "ten_risk_backfill_rotate")
	sys := func(sql string, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, sql, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	sys(`INSERT INTO blocklists (id, tenant_id, environment, name, kind) VALUES ('bl_rot_bf', $1, 'test', 'emails', 'email')`, tenant)
	prev := ListValueHash(oldPepper, tenant, "test", KindEmail, "old@example.com")
	sys(`INSERT INTO blocklist_entries (list_id, tenant_id, environment, value, value_hash, pepper_id) VALUES ('bl_rot_bf', $1, 'test', 'ol***@example.com', $2, $3)`,
		tenant, prev, pepper.ID(oldPepper))
	for _, v := range []string{"old@example.com", "new@example.com"} {
		sys(`INSERT INTO blocklist_entries (list_id, tenant_id, environment, value) VALUES ('bl_rot_bf', $1, 'test', $2)`, tenant, v)
	}
	set := pepper.Set{Current: newPepper, Previous: oldPepper}
	if n, err := BackfillListHashes(ctx, d, set); err != nil || n != 2 {
		t.Fatalf("backfill: %d %v", n, err)
	}
	var total, current int
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE pepper_id = $1 AND value = 'ne***@example.com') FROM blocklist_entries
			WHERE list_id = 'bl_rot_bf'`, pepper.ID(newPepper)).Scan(&total, &current)
	}); err != nil || total != 2 || current != 1 {
		t.Fatalf("entries %d, hashed under the current pepper %d (%v); want 2 and 1", total, current, err)
	}
}
