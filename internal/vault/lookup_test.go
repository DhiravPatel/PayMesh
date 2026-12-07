package vault

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// lookupFixture is a database with one tenant whose customers carry lookup hashes.
type lookupFixture struct {
	t      *testing.T
	d      *db.DB
	v      *Vault
	tenant string
}

func (f *lookupFixture) scope(env string) db.Scope {
	return db.Scope{TenantID: f.tenant, Environment: env}
}

// insertCustomer stores a customer with encrypted email/phone and the given hashes (nil: none).
func (f *lookupFixture) insertCustomer(env, id, email, phone string, emailHash, phoneHash []byte) {
	f.t.Helper()
	ctx := context.Background()
	s := f.scope(env)
	if err := f.d.Tenant(ctx, s, func(tx db.Tx) error {
		var ee, pe []byte
		var err error
		if email != "" {
			if ee, err = f.v.EncryptField(ctx, tx, s, "customers", id, "email_enc", []byte(email)); err != nil {
				return err
			}
		}
		if phone != "" {
			if pe, err = f.v.EncryptField(ctx, tx, s, "customers", id, "phone_enc", []byte(phone)); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO customers (id, tenant_id, environment, email_enc, phone_enc, email_hash, phone_hash)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, id, f.tenant, env, ee, pe, emailHash, phoneHash)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

// legacy computes the pre-lookup-key hash: HMAC keyed with DEK v1.
func (f *lookupFixture) legacy(purpose, value string) []byte {
	f.t.Helper()
	ctx := context.Background()
	var h []byte
	if err := f.d.Tenant(ctx, f.scope("test"), func(tx db.Tx) error {
		if _, _, err := f.v.activeDEK(ctx, tx, f.tenant); err != nil {
			return err
		}
		k, err := f.v.dek(ctx, tx, f.tenant, 1)
		h = lookupMAC(k, purpose, value)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return h
}

func (f *lookupFixture) hash(purpose, value string) []byte {
	f.t.Helper()
	ctx := context.Background()
	var h []byte
	if err := f.d.Tenant(ctx, f.scope("test"), func(tx db.Tx) error {
		var err error
		h, err = f.v.LookupHash(ctx, tx, f.tenant, purpose, value)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return h
}

// find searches like customers.List: hash IN LookupHashes, in a read-only transaction.
func (f *lookupFixture) find(v *Vault, env, col, purpose, value string) []string {
	f.t.Helper()
	ctx := context.Background()
	var ids []string
	if err := f.d.TenantRead(ctx, f.scope(env), func(tx db.Tx) error {
		hs, err := v.LookupHashes(ctx, tx, f.tenant, purpose, value)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM customers WHERE tenant_id = $1 AND environment = $2 AND `+col+` = ANY($3::bytea[]) ORDER BY id`,
			f.tenant, env, hs)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	}); err != nil {
		f.t.Fatal(err)
	}
	return ids
}

func (f *lookupFixture) count(q string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.d.System(context.Background(), func(tx db.Tx) error { return tx.QueryRow(context.Background(), q, args...).Scan(&n) }); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *lookupFixture) expect(v *Vault, env, col, purpose, value string, want ...string) {
	f.t.Helper()
	got := f.find(v, env, col, purpose, value)
	if len(got) != len(want) {
		f.t.Fatalf("search %s %s=%q: %v, want %v", env, col, value, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			f.t.Fatalf("search %s %s=%q: %v, want %v", env, col, value, got, want)
		}
	}
}

// TST-SEC-004 (lookup keys, upgrade path): lookup hashes use a per-tenant lookup key that no DEK
// rotation touches. Hashes written before lookup keys existed (HMAC keyed with DEK v1) stay
// searchable after the upgrade, are re-hashed by the rotate-dek procedure, and DEK v1 is then
// destroyed like every other retired DEK. An explicit re-index rotates the lookup key; KEK
// rotation re-wraps it.
func TestLookupKeyUpgradeRotationAndDEKv1Destruction(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	f := &lookupFixture{t: t, d: d, tenant: testdb.SeedTenant(t, d, "ten_lookup")}
	testdb.SeedTenant(t, d, "ten_lookup_other")
	k1 := kek(t)
	f.v = New(d, k1)
	lookupKeys := func(tenant string) int {
		return f.count(`SELECT count(*) FROM lookup_keys WHERE tenant_id = $1 AND status <> 'destroyed'`, tenant)
	}

	// An installation from before lookup keys: hashes keyed with DEK v1, no lookup key.
	f.insertCustomer("test", "cus_old", "old@example.com", "+919800000001", f.legacy("email", "old@example.com"), f.legacy("phone", "+919800000001"))
	f.insertCustomer("live", "cus_old_live", "old@example.com", "", f.legacy("email", "old@example.com"), nil)
	// A hash whose value is gone (inconsistent row): nothing to find, the re-index clears it.
	f.insertCustomer("test", "cus_orphan", "", "", f.legacy("email", "orphan@example.com"), nil)
	if n := lookupKeys(f.tenant); n != 0 {
		t.Fatalf("lookup keys before first use: %d", n)
	}
	// Legacy hashes are found; searching (read-only) creates no key.
	f.expect(f.v, "test", "email_hash", "email", "old@example.com", "cus_old")
	f.expect(f.v, "test", "phone_hash", "phone", "+919800000001", "cus_old")
	f.expect(f.v, "live", "email_hash", "email", "old@example.com", "cus_old_live")
	if n := lookupKeys(f.tenant); n != 0 {
		t.Fatalf("search created a lookup key: %d", n)
	}

	// New writes use the lookup key (created on first use).
	newHash := f.hash("email", "new@example.com")
	if len(newHash) != lookupHashLen || newHash[0] != lookupFormat || bytes.Equal(newHash[5:], f.legacy("email", "new@example.com")) {
		t.Fatalf("new hash format: %x", newHash)
	}
	f.insertCustomer("test", "cus_new", "new@example.com", "", newHash, nil)
	if !bytes.Equal(f.hash("email", "new@example.com"), newHash) {
		t.Fatal("lookup hash is not deterministic")
	}
	// The other tenant's key is its own.
	other := &lookupFixture{t: t, d: d, v: f.v, tenant: "ten_lookup_other"}
	otherHash := other.hash("email", "new@example.com")
	if bytes.Equal(otherHash, newHash) {
		t.Fatal("two tenants share a lookup key")
	}
	if lookupKeys(f.tenant) != 1 || lookupKeys("ten_lookup_other") != 1 {
		t.Fatalf("lookup keys: %d %d", lookupKeys(f.tenant), lookupKeys("ten_lookup_other"))
	}
	f.expect(f.v, "test", "email_hash", "email", "new@example.com", "cus_new")
	f.expect(f.v, "test", "email_hash", "email", "old@example.com", "cus_old")

	// A v1 field blob, kept to prove DEK v1 is gone afterwards.
	var v1Blob []byte
	if err := d.Tenant(ctx, f.scope("test"), func(tx db.Tx) error {
		var err error
		v1Blob, err = f.v.EncryptField(ctx, tx, f.scope("test"), "customers", "cus_x", "name_enc", []byte("x"))
		return err
	}); err != nil || FieldDEKVersion(v1Blob) != 1 {
		t.Fatalf("v1 blob: %v %d", err, FieldDEKVersion(v1Blob))
	}

	// The rotate-dek procedure. Legacy hashes pin DEK v1 until re-hashed: DestroyRetired alone
	// keeps it.
	if ver, err := f.v.RotateDEK(ctx, f.tenant); err != nil || ver != 2 {
		t.Fatalf("rotate: %d %v", ver, err)
	}
	if destroyed, err := f.v.DestroyRetired(ctx, f.tenant); err != nil || len(destroyed) != 0 {
		t.Fatalf("destroyed %v before re-encryption/re-hash: %v", destroyed, err)
	}
	n, err := f.v.ReencryptFields(ctx, f.tenant)
	if err != nil {
		t.Fatal(err)
	}
	// 4 field blobs (cus_old email+phone, cus_old_live email, cus_new email) + 4 legacy hashes.
	if n != 8 {
		t.Fatalf("re-encrypted/re-hashed %d values, want 8", n)
	}
	if legacy := f.count(`SELECT count(*) FROM customers WHERE octet_length(email_hash) = 32 OR octet_length(phone_hash) = 32`); legacy != 0 {
		t.Fatalf("%d legacy hashes left", legacy)
	}
	if f.count(`SELECT count(*) FROM customers WHERE id = 'cus_orphan' AND email_hash IS NULL`) != 1 {
		t.Fatal("hash without a value not cleared")
	}
	destroyed, err := f.v.DestroyRetired(ctx, f.tenant)
	if err != nil || len(destroyed) != 1 || destroyed[0] != 1 {
		t.Fatalf("destroyed %v %v, want [1]", destroyed, err)
	}
	if f.count(`SELECT count(*) FROM data_keys WHERE tenant_id = $1 AND version = 1 AND status = 'destroyed' AND length(wrapped_dek) = 0`, f.tenant) != 1 {
		t.Fatal("DEK v1 not destroyed")
	}
	f.v.Purge()
	if err := d.TenantRead(ctx, f.scope("test"), func(tx db.Tx) error {
		_, err := f.v.DecryptField(ctx, tx, f.scope("test"), "customers", "cus_x", "name_enc", v1Blob)
		if err == nil {
			t.Fatal("a v1 blob still decrypts after DEK v1 was destroyed")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Every search still works on a cold cache, and DEK rotation did not change the lookup key.
	f.expect(f.v, "test", "email_hash", "email", "old@example.com", "cus_old")
	f.expect(f.v, "test", "phone_hash", "phone", "+919800000001", "cus_old")
	f.expect(f.v, "live", "email_hash", "email", "old@example.com", "cus_old_live")
	f.expect(f.v, "test", "email_hash", "email", "new@example.com", "cus_new")
	f.expect(f.v, "test", "email_hash", "email", "nobody@example.com")
	if !bytes.Equal(f.hash("email", "new@example.com"), newHash) {
		t.Fatal("DEK rotation changed the lookup hash")
	}
	// A second DEK rotation re-hashes nothing.
	if _, err := f.v.RotateDEK(ctx, f.tenant); err != nil {
		t.Fatal(err)
	}
	if n, err := f.v.ReencryptFields(ctx, f.tenant); err != nil || n != 4 {
		t.Fatalf("second rotation rewrote %d values (%v), want the 4 field blobs only", n, err)
	}
	if destroyed, err := f.v.DestroyRetired(ctx, f.tenant); err != nil || len(destroyed) != 1 || destroyed[0] != 2 {
		t.Fatalf("second rotation destroyed %v %v", destroyed, err)
	}

	// Explicit re-index with a new lookup key: every hash changes, the old key is destroyed.
	if n, err := f.v.ReindexLookups(ctx, f.tenant, true); err != nil || n != 4 {
		t.Fatalf("re-index: %d %v, want 4 hashes", n, err)
	}
	if f.count(`SELECT count(*) FROM lookup_keys WHERE tenant_id = $1 AND version = 1 AND status = 'destroyed' AND length(wrapped_key) = 0`, f.tenant) != 1 ||
		f.count(`SELECT count(*) FROM lookup_keys WHERE tenant_id = $1 AND version = 2 AND status = 'active'`, f.tenant) != 1 {
		t.Fatal("lookup key not rotated")
	}
	if f.count(`SELECT count(*) FROM customers WHERE tenant_id = $1 AND ((email_hash IS NOT NULL AND `+lookupVersionSQL("email_hash")+` <> 2)
		OR (phone_hash IS NOT NULL AND `+lookupVersionSQL("phone_hash")+` <> 2))`, f.tenant) != 0 {
		t.Fatal("hashes left under the old lookup key")
	}
	rotated := f.hash("email", "new@example.com")
	if bytes.Equal(rotated, newHash) {
		t.Fatal("lookup key rotation kept the hash")
	}
	f.v.Purge()
	f.expect(f.v, "test", "email_hash", "email", "new@example.com", "cus_new")
	f.expect(f.v, "test", "phone_hash", "phone", "+919800000001", "cus_old")
	// The other tenant was not touched.
	if !bytes.Equal(other.hash("email", "new@example.com"), otherHash) {
		t.Fatal("other tenant's lookup key changed")
	}

	// KEK rotation re-wraps lookup keys with the data keys.
	k2 := kek(t)
	if n, err := New(d, k2, k1).RewrapAll(ctx); err != nil || n != 3 { // data key v3 + both tenants' lookup keys
		t.Fatalf("rewrap: %d %v", n, err)
	}
	only2 := New(d, k2)
	f.expect(only2, "test", "email_hash", "email", "new@example.com", "cus_new")
	f.expect(only2, "live", "email_hash", "email", "old@example.com", "cus_old_live")
}

// The re-index never resurrects a hash that a concurrent anonymisation cleared: its update is
// a compare-and-set on the hash it read.
func TestReindexLookupsKeepsConcurrentAnonymisation(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	f := &lookupFixture{t: t, d: d, tenant: testdb.SeedTenant(t, d, "ten_lookup_race")}
	f.v = New(d, kek(t))
	f.insertCustomer("test", "cus_race", "race@example.com", "", f.legacy("email", "race@example.com"), nil)

	// Anonymise in an open transaction, so the re-index reads the old hash and then waits on
	// the row lock.
	anon, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = anon.Rollback(ctx) }()
	if _, err := anon.Exec(ctx, `SELECT set_config('app.bypass_rls', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := anon.Exec(ctx, `UPDATE customers SET email_enc = NULL, email_hash = NULL, anonymised_at = now() WHERE id = 'cus_race'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.v.ReindexLookups(ctx, f.tenant, false)
		done <- err
	}()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var waiting int
		if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).
			Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("re-index finished without waiting for the anonymisation: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("re-index never waited on the anonymised row")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := anon.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f.count(`SELECT count(*) FROM customers WHERE id = 'cus_race' AND email_hash IS NULL AND email_enc IS NULL`) != 1 {
		t.Fatal("re-index resurrected the hash of an anonymised customer")
	}
}

// Re-encryption after a key rotation is no activity (updated_at stays, retention counts from
// it) and never brings back a value that was erased while it ran.
func TestReencryptKeepsUpdatedAtAndErasures(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	f := &lookupFixture{t: t, d: d, tenant: testdb.SeedTenant(t, d, "ten_reenc_race")}
	f.v = New(d, kek(t))
	f.insertCustomer("test", "cus_old", "old@example.com", "", nil, nil)
	f.insertCustomer("test", "cus_gone", "gone@example.com", "", nil, nil)
	sys := func(q string) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error {
			if err := db.KeepUpdatedAt(ctx, tx); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, q)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	sys(`UPDATE customers SET updated_at = now() - interval '2 years'`)
	if _, err := f.v.RotateDEK(ctx, f.tenant); err != nil {
		t.Fatal(err)
	}
	erase, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = erase.Rollback(ctx) }()
	if _, err := erase.Exec(ctx, `SELECT set_config('app.bypass_rls', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := erase.Exec(ctx, `UPDATE customers SET email_enc = NULL WHERE id = 'cus_gone'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.v.ReencryptFields(ctx, f.tenant)
		done <- err
	}()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var waiting int
		if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).
			Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("re-encryption never waited on the erased row")
		}
	}
	if err := erase.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f.count(`SELECT count(*) FROM customers WHERE id = 'cus_gone' AND email_enc IS NULL`) != 1 {
		t.Error("re-encryption brought back erased data")
	}
	if f.count(`SELECT count(*) FROM customers WHERE id = 'cus_old' AND email_enc IS NOT NULL AND updated_at < now() - interval '1 year'`) != 1 {
		t.Error("re-encryption counts as activity of the customer")
	}
}
