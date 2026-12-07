package audit

import (
	"context"
	"crypto/sha256"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// tamper runs statements as a DBA bypassing the append-only trigger.
func tamper(t *testing.T, d *db.DB, stmts ...string) {
	t.Helper()
	ctx := context.Background()
	if err := d.System(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `ALTER TABLE audit_events DISABLE TRIGGER trg_audit_no_update`); err != nil {
			return err
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `ALTER TABLE audit_events ENABLE TRIGGER trg_audit_no_update`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func seedChain(t *testing.T, n int) (*db.DB, VerifyResult) {
	t.Helper()
	d := testdb.New(t)
	ctx := context.Background()
	for i := 0; i < n; i++ {
		tenant := "ten_audit_a"
		if i%2 == 1 {
			tenant = "ten_audit_b"
		}
		if err := d.System(ctx, func(tx db.Tx) error {
			_, err := Write(ctx, tx, Event{TenantID: tenant, Environment: "test", ActorType: ActorUser, ActorID: "usr_1",
				Action: "api_key.created", ObjectType: "api_key", ObjectID: "key_" + string(rune('a'+i)), IP: "203.0.113.9",
				Details: map[string]any{"n": i, "name": "k"}})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := Verify(ctx, d)
	if err != nil || !res.OK || res.Rows != int64(n) || res.HeadHash == "" {
		t.Fatalf("intact chain: %+v %v", res, err)
	}
	return d, res
}

// TST-SEC-008: audit hash chain verification detects a modified row — whichever column is
// changed, a deleted row, and a modified row whose own hash was recomputed (the next row's
// prev_hash breaks).
func TestAuditChainDetectsModifiedRow(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		stmts  []string
		broken int64
		reason string
	}{
		{"details", []string{`UPDATE audit_events SET details = '{"n": 99, "name": "k"}' WHERE seq = 3`}, 3, "row modified"},
		{"action", []string{`UPDATE audit_events SET action = 'api_key.revoked' WHERE seq = 2`}, 2, "row modified"},
		{"tenant", []string{`UPDATE audit_events SET tenant_id = 'ten_audit_b' WHERE seq = 1`}, 1, "row modified"},
		{"actor", []string{`UPDATE audit_events SET actor_id = 'usr_attacker' WHERE seq = 4`}, 4, "row modified"},
		{"object", []string{`UPDATE audit_events SET object_id = 'key_zzz' WHERE seq = 5`}, 5, "row modified"},
		{"ip", []string{`UPDATE audit_events SET ip = '198.51.100.1' WHERE seq = 3`}, 3, "row modified"},
		{"timestamp", []string{`UPDATE audit_events SET created_at = created_at - interval '1 day' WHERE seq = 2`}, 2, "row modified"},
		{"last row", []string{`UPDATE audit_events SET details = '{}' WHERE seq = 6`}, 6, "row modified"},
		{"deleted row", []string{`DELETE FROM audit_events WHERE seq = 3`}, 4, "prev_hash"},
		{"stored hash", []string{`UPDATE audit_events SET hash = sha256('x') WHERE seq = 2`}, 2, "row modified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := seedChain(t, 6)
			tamper(t, d, tc.stmts...)
			res, err := Verify(ctx, d)
			if err != nil {
				t.Fatal(err)
			}
			if res.OK || res.BrokenAt != tc.broken || !strings.Contains(res.Reason, tc.reason) {
				t.Fatalf("tamper not detected as expected: %+v (want broken at %d, %q)", res, tc.broken, tc.reason)
			}
		})
	}

	t.Run("modified row with recomputed hash", func(t *testing.T) {
		d, _ := seedChain(t, 6)
		// The attacker edits row 3 and recomputes its hash from row 2's: row 3's hash verifies,
		// but not its MAC (the attacker has no audit key), and row 4's prev_hash no longer
		// matches.
		var (
			id, tenant, env, at, aid, action, ot, oid, ip, rid string
			prev                                               []byte
			created                                            time.Time
		)
		if err := d.System(ctx, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT id, coalesce(tenant_id,''), coalesce(environment,''), actor_type, coalesce(actor_id,''), action,
				coalesce(object_type,''), coalesce(object_id,''), coalesce(host(ip),''), coalesce(request_id,''), prev_hash, created_at
				FROM audit_events WHERE seq = 3`).Scan(&id, &tenant, &env, &at, &aid, &action, &ot, &oid, &ip, &rid, &prev, &created)
		}); err != nil {
			t.Fatal(err)
		}
		forged := []byte(`{"n":2,"name":"forged"}`)
		h := sha256.New()
		h.Write(prev)
		h.Write(canonical(id, tenant, env, at, aid, action, ot, oid, forged, ip, rid, created))
		if err := d.System(ctx, func(tx db.Tx) error {
			if _, err := tx.Exec(ctx, `ALTER TABLE audit_events DISABLE TRIGGER trg_audit_no_update`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE audit_events SET details = $1, hash = $2 WHERE seq = 3`, string(forged), h.Sum(nil)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `ALTER TABLE audit_events ENABLE TRIGGER trg_audit_no_update`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		res, err := Verify(ctx, d)
		if err != nil || res.OK || res.BrokenAt != 3 || !strings.Contains(res.Reason, "MAC mismatch") ||
			len(res.Problems) < 2 || res.Problems[1].Seq != 4 || !strings.Contains(res.Problems[1].Reason, "prev_hash") {
			t.Fatalf("recomputed hash not detected: %+v %v", res, err)
		}
	})

	// The append-only trigger refuses changes made through the normal path.
	d, _ := seedChain(t, 2)
	for _, q := range []string{`UPDATE audit_events SET action = 'x' WHERE seq = 1`, `DELETE FROM audit_events WHERE seq = 1`, `TRUNCATE audit_events`} {
		if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, q); return err }); err == nil {
			t.Fatalf("%s accepted", q)
		}
	}
}
