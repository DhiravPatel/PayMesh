package risk

import (
	"bytes"
	"context"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

func TestMaskEntry(t *testing.T) {
	for _, c := range []struct{ kind, in, want string }{
		{KindEmail, "fraud@example.com", "fr***@example.com"},
		{KindEmail, "a@example.com", "a***@example.com"},
		{KindPhone, "+919876543210", "*********3210"},
		{KindVPA, "mule@okbank", "mu****@okbank"},
		{KindIP, "10.0.0.0/8", "10.0.0.0/8"},
	} {
		if got := MaskEntry(c.kind, c.in); got != c.want {
			t.Errorf("MaskEntry(%s, %q) = %q, want %q", c.kind, c.in, got, c.want)
		}
	}
	a := ListValueHash([]byte("p"), "ten_a", "test", KindEmail, "x@example.com")
	for _, other := range [][]byte{
		ListValueHash([]byte("p"), "ten_b", "test", KindEmail, "x@example.com"),
		ListValueHash([]byte("p"), "ten_a", "live", KindEmail, "x@example.com"),
		ListValueHash([]byte("p"), "ten_a", "test", KindVPA, "x@example.com"),
		ListValueHash([]byte("q"), "ten_a", "test", KindEmail, "x@example.com"),
	} {
		if bytes.Equal(a, other) {
			t.Fatal("list value hashes must be bound to pepper, tenant, environment and kind")
		}
	}
}

// Emails, phones and VPAs on blocklists are matched by keyed hash; entries written in clear
// before value hashes keep matching until the backfill converts them, and an erasure blanks
// the display value but keeps the block.
func TestBlocklistHashMatchingBackfillAndErasure(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	sc := db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_risk_lists"), Environment: "test"}
	p := &PGFacts{DB: d, Pepper: []byte("lists-test-pepper-0123456789abcdef")}
	sys := func(sql string, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, sql, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := d.System(ctx, func(tx db.Tx) error { return tx.QueryRow(ctx, sql, args...).Scan(&n) }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	in := func(list, value string) bool {
		t.Helper()
		m, ok, err := p.InList(ctx, sc.TenantID, "test", list, "", value)
		if err != nil || !ok {
			t.Fatalf("InList(%s, %s): ok=%v err=%v", list, value, ok, err)
		}
		return m
	}
	// Entries as written before migration 0013: plaintext, no hash.
	for _, l := range []struct{ name, kind, value string }{
		{"emails", KindEmail, "fraud@example.com"}, {"phones", KindPhone, "+919999988888"}, {"vpas", KindVPA, "mule@okbank"},
		{"domains", KindEmailDomain, "ex_mple.com"}, {"domains", KindEmailDomain, "bad.com"}, {"bins", KindBIN, "411111"},
	} {
		sys(`INSERT INTO blocklists (id, tenant_id, environment, name, kind) VALUES ('bl_'||$3, $1, $2, $3, $4) ON CONFLICT DO NOTHING`,
			sc.TenantID, sc.Environment, l.name, l.kind)
		sys(`INSERT INTO blocklist_entries (list_id, tenant_id, environment, value) VALUES ('bl_'||$3, $1, $2, $4)`,
			sc.TenantID, sc.Environment, l.name, l.value)
	}
	if !in("emails", "Fraud@Example.com") || !in("phones", "+91 99999 88888") || !in("vpas", "MULE@okbank") {
		t.Fatal("plaintext entries must match until the backfill converts them")
	}

	n, err := BackfillListHashes(ctx, d, p.peppers())
	if err != nil || n != 3 {
		t.Fatalf("backfill: %d %v", n, err)
	}
	if c := count(`SELECT count(*) FROM blocklist_entries WHERE value IN ('fraud@example.com','+919999988888','mule@okbank')`); c != 0 {
		t.Fatalf("%d entries still in clear after the backfill", c)
	}
	if c := count(`SELECT count(*) FROM blocklist_entries WHERE value IN ('fr***@example.com','*********8888','mu****@okbank') AND octet_length(value_hash) = 32`); c != 3 {
		t.Fatalf("masked, hashed entries: %d", c)
	}
	if c := count(`SELECT count(*) FROM blocklist_entries WHERE value_hash IS NULL`); c != 3 {
		t.Fatalf("domains and BINs stay in clear (they need suffix and prefix matching): %d", c)
	}
	if !in("emails", "fraud@example.com") || !in("phones", "+919999988888") || !in("vpas", "mule@okbank") || in("emails", "fraud2@example.com") {
		t.Fatal("hashed entries must match their value and nothing else")
	}
	if n, err := BackfillListHashes(ctx, d, p.peppers()); err != nil || n != 0 {
		t.Fatalf("second backfill: %d %v", n, err)
	}
	// A plaintext duplicate of a hashed entry (e.g. restored from an old backup) is merged.
	sys(`INSERT INTO blocklist_entries (list_id, tenant_id, environment, value) VALUES ('bl_emails', $1, $2, 'fraud@example.com')`, sc.TenantID, sc.Environment)
	if n, err := BackfillListHashes(ctx, d, p.peppers()); err != nil || n != 1 || count(`SELECT count(*) FROM blocklist_entries WHERE list_id = 'bl_emails'`) != 1 {
		t.Fatalf("duplicate backfill: %d %v", n, err)
	}

	// Erasure blanks the display value of matching entries and keeps the block.
	var erased int64
	if err := d.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		var ids Identifiers
		ids.Add("FRAUD@example.com", "+919999988888", "")
		ids.Add("", "", "mule@okbank")
		ids.Add("", "", "not-a-vpa")
		erased, err = p.EraseListValues(ctx, tx, sc, ids)
		return err
	}); err != nil || erased != 3 {
		t.Fatalf("erase: %d %v", erased, err)
	}
	if c := count(`SELECT count(*) FROM blocklist_entries WHERE value_hash IS NOT NULL AND value = ''`); c != 3 {
		t.Fatalf("erased entries: %d", c)
	}
	if !in("emails", "fraud@example.com") || !in("phones", "+919999988888") || !in("vpas", "mule@okbank") {
		t.Fatal("erasure must keep the blocks")
	}

	// Suffix and prefix matches do not treat '%' or '_' in entries as wildcards.
	if in("domains", "exAmple.com") || in("domains", "a.exAmple.com") || !in("domains", "x@ex_mple.com") {
		t.Fatal("email_domain matching must be literal")
	}
	if !in("domains", "sub.bad.com") || !in("domains", "bad.com") || in("domains", "notbad.com") {
		t.Fatal("email_domain suffix matching")
	}
	if !in("bins", "4111119999") || in("bins", "41111") || in("bins", "5111119999") {
		t.Fatal("card_bin prefix matching")
	}
}
