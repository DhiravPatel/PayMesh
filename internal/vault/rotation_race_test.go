package vault

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// waitForDEKLockWaiter polls until a transaction of this database waits for the tenant DEK lock
// (lockDEKShared / lockDEKExclusive) in the given mode, which proves it is blocked on the lock
// rather than merely slow.
func waitForDEKLockWaiter(t *testing.T, d *db.DB, mode string) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var n int
		if err := d.System(ctx, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM pg_locks
				WHERE locktype = 'advisory' AND NOT granted AND mode = $2 AND classid = $1::int4::oid AND objsubid = 2
				  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, dekLockClass, mode).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no transaction is waiting for the DEK lock in %s", mode)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 09 §9.1.4 (DEK rotation): the rotate-dek procedure (RotateDEK, ReencryptFields,
// DestroyRetired) must never destroy a data key that an in-flight write is using. A writer that
// encrypted under the outgoing version holds the tenant's DEK lock until it commits, so the
// rotation waits for it, the re-encryption then sees the committed value, and nothing is left
// under the destroyed key. A writer that arrives during a rotation waits for it and encrypts
// under the new version.
func TestDEKRotationWaitsForInFlightWriters(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()

	t.Run("rotation waits for a writer under the outgoing key", func(t *testing.T) {
		tenant := testdb.SeedTenant(t, d, "ten_dek_race")
		v := New(d, kek(t))
		s := db.Scope{TenantID: tenant, Environment: "test"}
		if err := d.Tenant(ctx, s, func(tx db.Tx) error { _, _, err := v.activeDEK(ctx, tx, tenant); return err }); err != nil {
			t.Fatal(err)
		}

		encrypted := make(chan int, 1)
		commitCh := make(chan struct{})
		commit := sync.OnceFunc(func() { close(commitCh) })
		defer commit() // a failing test must not leave the writer's transaction open
		writerDone := make(chan error, 1)
		go func() {
			writerDone <- d.Tenant(ctx, s, func(tx db.Tx) error {
				blob, err := v.EncryptField(ctx, tx, s, "customers", "cus_race", "email_enc", []byte("race@example.com"))
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO customers (id, tenant_id, environment, email_enc) VALUES ($1,$2,$3,$4)`,
					"cus_race", tenant, "test", blob); err != nil {
					return err
				}
				select { // a retried transaction must not block here
				case encrypted <- FieldDEKVersion(blob):
				default:
				}
				<-commitCh
				return nil
			})
		}()
		select {
		case ver := <-encrypted:
			if ver != 1 {
				t.Fatalf("writer encrypted under v%d, want v1", ver)
			}
		case err := <-writerDone:
			t.Fatalf("writer ended before encrypting: %v", err)
		case <-time.After(30 * time.Second):
			t.Fatal("writer did not encrypt")
		}

		type result struct {
			destroyed []int
			err       error
		}
		rotated := make(chan result, 1)
		go func() { // the keys rotate-dek procedure
			var r result
			if _, r.err = v.RotateDEK(ctx, tenant); r.err == nil {
				if _, r.err = v.ReencryptFields(ctx, tenant); r.err == nil {
					r.destroyed, r.err = v.DestroyRetired(ctx, tenant)
				}
			}
			rotated <- r
		}()
		waitForDEKLockWaiter(t, d, "ExclusiveLock")
		select {
		case r := <-rotated:
			t.Fatalf("rotation finished while a writer under the outgoing key was uncommitted (destroyed %v, err %v)", r.destroyed, r.err)
		default:
		}

		commit()
		if err := <-writerDone; err != nil {
			t.Fatalf("writer: %v", err)
		}
		var r result
		select {
		case r = <-rotated:
		case <-time.After(60 * time.Second):
			t.Fatal("rotation did not finish after the writer committed")
		}
		if r.err != nil {
			t.Fatalf("rotation: %v", r.err)
		}
		if !slices.Equal(r.destroyed, []int{1}) {
			t.Fatalf("destroyed %v, want [1]", r.destroyed)
		}

		var blob []byte
		var plain []byte
		if err := d.Tenant(ctx, s, func(tx db.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT email_enc FROM customers WHERE id = $1 AND tenant_id = $2`, "cus_race", tenant).Scan(&blob); err != nil {
				return err
			}
			var err error
			plain, err = v.DecryptField(ctx, tx, s, "customers", "cus_race", "email_enc", blob)
			return err
		}); err != nil {
			t.Fatalf("value written during the rotation is unreadable: %v", err)
		}
		if string(plain) != "race@example.com" || FieldDEKVersion(blob) != 2 {
			t.Fatalf("value %q under v%d, want race@example.com under v2", plain, FieldDEKVersion(blob))
		}
	})

	t.Run("a writer arriving during a rotation uses the new key", func(t *testing.T) {
		tenant := testdb.SeedTenant(t, d, "ten_dek_race_late")
		v := New(d, kek(t))
		s := db.Scope{TenantID: tenant, Environment: "test"}
		if err := d.Tenant(ctx, s, func(tx db.Tx) error { _, _, err := v.activeDEK(ctx, tx, tenant); return err }); err != nil {
			t.Fatal(err)
		}

		// A rotation in progress: the exclusive lock is held and v2 is active but uncommitted.
		locked := make(chan struct{})
		releaseCh := make(chan struct{})
		release := sync.OnceFunc(func() { close(releaseCh) })
		defer release() // a failing test must not leave the rotation's transaction open
		rotationDone := make(chan error, 1)
		go func() {
			once := false
			rotationDone <- d.System(ctx, func(tx db.Tx) error {
				if err := lockDEKExclusive(ctx, tx, tenant); err != nil {
					return err
				}
				key, err := GenerateKey()
				if err != nil {
					return err
				}
				w, err := v.primary.Wrap(ctx, key)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE data_keys SET status = 'retiring' WHERE tenant_id = $1 AND status = 'active'`, tenant); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO data_keys (tenant_id, version, wrapped_dek, kek_id, status) VALUES ($1, 2, $2, $3, 'active')`,
					tenant, w, v.primary.ID()); err != nil {
					return err
				}
				if !once {
					once = true
					close(locked)
				}
				<-releaseCh
				return nil
			})
		}()
		select {
		case <-locked:
		case err := <-rotationDone:
			t.Fatalf("rotation ended early: %v", err)
		case <-time.After(30 * time.Second):
			t.Fatal("rotation did not start")
		}

		wrote := make(chan int, 1)
		writerErr := make(chan error, 1)
		go func() {
			writerErr <- d.Tenant(ctx, s, func(tx db.Tx) error {
				blob, err := v.EncryptField(ctx, tx, s, "customers", "cus_late", "email_enc", []byte("late@example.com"))
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO customers (id, tenant_id, environment, email_enc) VALUES ($1,$2,$3,$4)`,
					"cus_late", tenant, "test", blob); err != nil {
					return err
				}
				select {
				case wrote <- FieldDEKVersion(blob):
				default:
				}
				return nil
			})
		}()
		waitForDEKLockWaiter(t, d, "ShareLock")
		release()
		if err := <-rotationDone; err != nil {
			t.Fatalf("rotation: %v", err)
		}
		if err := <-writerErr; err != nil {
			t.Fatalf("writer: %v", err)
		}
		if ver := <-wrote; ver != 2 {
			t.Fatalf("writer that waited for the rotation encrypted under v%d, want v2", ver)
		}
	})
}
