package audit

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/testdb"
)

// testKEK is an AES-GCM key-encryption key (the package cannot import internal/vault, which
// imports it).
type testKEK struct {
	id   string
	aead cipher.AEAD
}

func newTestKEK(id string) *testKEK {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	a, err := cipher.NewGCM(b)
	if err != nil {
		panic(err)
	}
	return &testKEK{id: id, aead: a}
}

func (k *testKEK) ID() string { return k.id }

func (k *testKEK) Wrap(_ context.Context, key []byte) ([]byte, error) {
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return k.aead.Seal(nonce, nonce, key, nil), nil
}

func (k *testKEK) Unwrap(_ context.Context, w []byte) ([]byte, error) {
	n := k.aead.NonceSize()
	if len(w) < n {
		return nil, errors.New("short")
	}
	return k.aead.Open(nil, w[:n], w[n:], nil)
}

// processKEK is this test binary's KEK: every Write signs, as in a PayMesh process.
var processKEK = newTestKEK("test:audit")

func TestMain(m *testing.M) {
	UseKEK(processKEK)
	os.Exit(m.Run())
}

func event(i int) Event {
	return Event{TenantID: "ten_audit_a", Environment: "test", ActorType: ActorUser, ActorID: "usr_1",
		Action: "api_key.created", ObjectType: "api_key", ObjectID: "key_" + string(rune('a'+i)), Details: map[string]any{"n": i}}
}

// writeWith writes an event with a given keyring (newKeyring(): a process without the KEK).
func writeWith(t *testing.T, d *db.DB, r *keyring, e Event) {
	t.Helper()
	if err := d.System(context.Background(), func(tx db.Tx) error {
		_, err := r.write(context.Background(), tx, e)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// forgeAndRechain is the reviewer's attack: as the table owner, rewrite row `from` (actor and
// details) and recompute prev_hash and hash of it and every later row, so every link and row
// hash verifies again. With strip the MACs of the rewritten rows are removed as well.
func forgeAndRechain(t *testing.T, d *db.DB, from int64, strip bool) {
	t.Helper()
	ctx := context.Background()
	type row struct {
		seq                                                int64
		id, tenant, env, at, aid, action, ot, oid, ip, rid string
		details                                            string
		prev                                               []byte
		created                                            time.Time
	}
	var rows []row
	if err := d.System(ctx, func(tx db.Tx) error {
		rs, err := tx.Query(ctx, `SELECT seq, id, coalesce(tenant_id,''), coalesce(environment,''), actor_type, coalesce(actor_id,''), action,
			coalesce(object_type,''), coalesce(object_id,''), coalesce(host(ip),''), coalesce(request_id,''), details::text, prev_hash, created_at
			FROM audit_events ORDER BY seq`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.seq, &r.id, &r.tenant, &r.env, &r.at, &r.aid, &r.action, &r.ot, &r.oid, &r.ip, &r.rid, &r.details, &r.prev, &r.created); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.System(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `ALTER TABLE audit_events DISABLE TRIGGER trg_audit_no_update`); err != nil {
			return err
		}
		var prev []byte
		for _, r := range rows {
			if r.seq < from {
				continue
			}
			if prev == nil {
				prev = r.prev
			}
			details, actor := r.details, r.aid
			if r.seq == from {
				details, actor = `{"n":2,"name":"forged"}`, "usr_innocent"
			}
			var v any
			if err := json.Unmarshal([]byte(details), &v); err != nil {
				return err
			}
			c, _ := json.Marshal(v)
			h := sha256.New()
			h.Write(prev)
			h.Write(canonical(r.id, r.tenant, r.env, r.at, actor, r.action, r.ot, r.oid, c, r.ip, r.rid, r.created))
			sum := h.Sum(nil)
			if _, err := tx.Exec(ctx, `UPDATE audit_events SET details = $2::jsonb, actor_id = $3, prev_hash = $4, hash = $5,
				mac = CASE WHEN $6 THEN NULL ELSE mac END WHERE seq = $1`, r.seq, details, actor, prev, sum, strip); err != nil {
				return err
			}
			prev = sum
		}
		_, err := tx.Exec(ctx, `ALTER TABLE audit_events ENABLE TRIGGER trg_audit_no_update`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func verifyWith(t *testing.T, d *db.DB, o VerifyOptions) VerifyResult {
	t.Helper()
	res, err := VerifyWith(context.Background(), d, o)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// TST-SEC-008b: deleting the newest rows leaves a shorter chain in which every link, hash and
// MAC still verifies, so Verify alone cannot see it. An anchor taken before (paymesh audit
// anchor, or the prefixes of the worker's hourly log line) and kept outside the database does.
func TestAuditTailDeletionDetectedByAnchor(t *testing.T) {
	ctx := context.Background()
	d, before := seedChain(t, 6)
	if before.MACChecked != 6 || before.HeadSeq != 6 {
		t.Fatalf("seeded chain not signed: %+v", before)
	}
	anchor, err := Head(ctx, d)
	if err != nil || anchor.Seq != 6 || len(anchor.Hash) != 64 || len(anchor.MAC) != 2*macLen || anchor.Hash != before.HeadHash {
		t.Fatalf("anchor %+v %v", anchor, err)
	}
	logged := Anchor{Seq: anchor.Seq, Hash: anchor.Hash[:16], MAC: anchor.MAC[:16]}
	for _, a := range []Anchor{anchor, logged} {
		if res := verifyWith(t, d, VerifyOptions{Anchor: &a}); !res.OK || res.Anchor == nil || !res.Anchor.OK {
			t.Fatalf("intact chain with anchor %+v: %+v", a, res)
		}
	}

	tamper(t, d, `DELETE FROM audit_events WHERE seq >= 5`)
	if res := verifyWith(t, d, VerifyOptions{}); !res.OK || res.Rows != 4 {
		t.Fatalf("without an anchor a truncated chain is a valid chain: %+v", res)
	}
	res := verifyWith(t, d, VerifyOptions{Anchor: &logged})
	if res.OK || res.BrokenAt != 6 || !strings.Contains(res.Reason, "beyond the head") || res.Anchor.OK {
		t.Fatalf("tail deletion not detected with the anchor: %+v", res)
	}
	// New events after the deletion link to row 4 and are signed: the anchored row is still
	// missing.
	if err := d.System(ctx, func(tx db.Tx) error { _, err := Write(ctx, tx, event(7)); return err }); err != nil {
		t.Fatal(err)
	}
	res = verifyWith(t, d, VerifyOptions{Anchor: &anchor})
	if res.OK || res.BrokenAt != 6 || !strings.Contains(res.Reason, "missing") {
		t.Fatalf("deleted anchored row not detected: %+v", res)
	}
}

// TST-SEC-008b: the reviewer's rewrite. Row 3's actor and details are forged and every later
// row re-hashed, so every prev_hash link and row hash verifies; the MACs cannot be recomputed
// without the audit key, and removing them leaves an unsigned tail. An anchor taken before
// the rewrite no longer matches either.
func TestAuditRewriteWithRehashDetected(t *testing.T) {
	ctx := context.Background()
	for _, strip := range []bool{false, true} {
		d, _ := seedChain(t, 6)
		anchor, err := Head(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		forgeAndRechain(t, d, 3, strip)
		res := verifyWith(t, d, VerifyOptions{})
		for _, p := range res.Problems {
			if strings.Contains(p.Reason, "prev_hash") || strings.Contains(p.Reason, "row hash") {
				t.Fatalf("strip=%v: the re-hashed chain should link and hash correctly: %+v", strip, res)
			}
		}
		want := "MAC mismatch"
		if strip {
			want = "no later signed row authenticates it"
		}
		if res.OK || res.BrokenAt != 3 || !strings.Contains(res.Reason, want) {
			t.Fatalf("strip=%v: rewrite not detected: %+v", strip, res)
		}
		if !strip && (len(res.Problems) != 4 || res.MACChecked != 2) {
			t.Fatalf("every re-hashed row (3..6) should fail its MAC: %+v", res)
		}
		res = verifyWith(t, d, VerifyOptions{Anchor: &anchor})
		if res.Anchor.OK || !strings.Contains(res.Anchor.Reason, "anchor mismatch") {
			t.Fatalf("strip=%v: anchor still matches a rewritten chain: %+v", strip, res.Anchor)
		}
	}
}

// seq comes from a sequence, so a rolled-back write leaves a hole in seq with an intact link
// (not a problem). A deletion breaks the link: that is a gap.
func TestAuditGapsNeedABrokenLink(t *testing.T) {
	ctx := context.Background()
	d, _ := seedChain(t, 6)
	rollback := errors.New("rollback")
	if err := d.System(ctx, func(tx db.Tx) error {
		if _, err := Write(ctx, tx, event(6)); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if err := d.System(ctx, func(tx db.Tx) error { _, err := Write(ctx, tx, event(7)); return err }); err != nil {
		t.Fatal(err)
	}
	res := verifyWith(t, d, VerifyOptions{})
	if !res.OK || len(res.Gaps) != 0 || res.HeadSeq != 8 || res.Rows != 7 {
		t.Fatalf("a rolled-back write is not tampering: %+v", res)
	}
	tamper(t, d, `DELETE FROM audit_events WHERE seq IN (3, 4)`)
	res = verifyWith(t, d, VerifyOptions{})
	if res.OK || len(res.Gaps) != 1 || res.Gaps[0] != (Gap{AfterSeq: 2, BeforeSeq: 5}) || res.BrokenAt != 5 {
		t.Fatalf("deleted rows not reported as a gap: %+v", res)
	}
	tamper(t, d, `DELETE FROM audit_events WHERE seq = 1`)
	if res = verifyWith(t, d, VerifyOptions{}); len(res.Gaps) != 2 || res.Gaps[0] != (Gap{AfterSeq: 0, BeforeSeq: 2}) {
		t.Fatalf("deleted first row not reported as a gap: %+v", res)
	}
}

// Rows written before audit MACs existed have none: they verify as legacy rows, never as a
// failure, and the first signed row authenticates them from then on. Unsigned rows after it
// (a process without the KEK) are accepted once a later signed row covers them.
func TestAuditLegacyRows(t *testing.T) {
	d := testdb.New(t)
	legacy := newKeyring()
	for i := 0; i < 3; i++ {
		writeWith(t, d, legacy, event(i))
	}
	if res := verifyWith(t, d, VerifyOptions{}); !res.OK || res.LegacyRows != 3 || res.MACChecked != 0 {
		t.Fatalf("legacy-only chain: %+v", res)
	}
	for i := 3; i < 5; i++ {
		writeWith(t, d, processKeys, event(i))
	}
	if res := verifyWith(t, d, VerifyOptions{}); !res.OK || res.LegacyRows != 3 || res.MACChecked != 2 {
		t.Fatalf("legacy rows then signed rows: %+v", res)
	}
	writeWith(t, d, legacy, event(5))
	if res := verifyWith(t, d, VerifyOptions{}); res.OK || res.BrokenAt != 6 || !strings.Contains(res.Reason, "no later signed row") {
		t.Fatalf("an unsigned newest row is unauthenticated: %+v", res)
	}
	writeWith(t, d, processKeys, event(6))
	if res := verifyWith(t, d, VerifyOptions{TenantID: "ten_audit_a"}); !res.OK || res.UnsignedRows != 1 || res.MACChecked != 3 ||
		res.Tenant == nil || *res.Tenant != res.Counts {
		t.Fatalf("unsigned row covered by a later signed row: %+v", res)
	}
	// A legacy row rewritten and re-hashed onward: the next signed row's MAC fails.
	forgeAndRechain(t, d, 2, false)
	if res := verifyWith(t, d, VerifyOptions{}); res.OK || res.BrokenAt != 4 || !strings.Contains(res.Reason, "MAC mismatch") {
		t.Fatalf("rewritten legacy row not detected: %+v", res)
	}
	// Stripping every MAC while the audit key exists is detected too.
	tamper(t, d, `UPDATE audit_events SET mac = NULL`)
	if res := verifyWith(t, d, VerifyOptions{}); res.OK || !strings.Contains(res.Reason, "no row is signed") {
		t.Fatalf("stripped MACs not detected: %+v", res)
	}
}

// Key loss (decided behaviour): without the wrapped audit key the rows signed with it cannot be
// authenticated, and a missing key is indistinguishable from an attack, so Verify fails (one
// problem per lost key version, the rows counted as mac_unchecked). Write does not stop: it
// creates the next key version, so new events stay signed. The key table refuses deletes.
func TestAuditKeyLoss(t *testing.T) {
	ctx := context.Background()
	d, _ := seedChain(t, 3)
	if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, `DELETE FROM audit_keys`); return err }); err == nil {
		t.Fatal("audit key deleted through the normal path")
	}
	if err := d.System(ctx, func(tx db.Tx) error {
		for _, q := range []string{`ALTER TABLE audit_keys DISABLE TRIGGER trg_audit_keys_no_delete`, `DELETE FROM audit_keys`,
			`ALTER TABLE audit_keys ENABLE TRIGGER trg_audit_keys_no_delete`} {
			if _, err := tx.Exec(ctx, q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	res := verifyWith(t, d, VerifyOptions{})
	if res.OK || res.BrokenAt != 1 || !strings.Contains(res.Reason, "audit key version 1, which is missing") ||
		res.MACUnchecked != 3 || len(res.Problems) != 1 {
		t.Fatalf("key loss: %+v", res)
	}
	if err := d.System(ctx, func(tx db.Tx) error { _, err := Write(ctx, tx, event(3)); return err }); err != nil {
		t.Fatalf("write after key loss: %v", err)
	}
	var versions []int32
	if err := d.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT version FROM audit_keys ORDER BY version`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v int32
			if err := rows.Scan(&v); err != nil {
				return err
			}
			versions = append(versions, v)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(versions) != 1 || versions[0] != 2 {
		t.Fatalf("after key loss Write should create version 2, have %v", versions)
	}
	res = verifyWith(t, d, VerifyOptions{})
	if res.OK || res.BrokenAt != 1 || res.MACChecked != 1 || res.MACUnchecked != 3 {
		t.Fatalf("after a new key: %+v", res)
	}
}

// A process whose KEK cannot unwrap the audit key fails closed: Verify reports the signed rows
// as unchecked (a failure) and Write refuses rather than writing an unsigned row.
func TestAuditKeyWrappedByAnotherKEK(t *testing.T) {
	ctx := context.Background()
	d, _ := seedChain(t, 2)
	other := newKeyring()
	other.use(newTestKEK("test:other"))
	res, err := other.verify(ctx, d, VerifyOptions{})
	if err != nil || res.OK || res.MACUnchecked != 2 || !strings.Contains(res.Reason, "not configured") {
		t.Fatalf("verify with the wrong KEK: %+v %v", res, err)
	}
	err = d.System(ctx, func(tx db.Tx) error { _, err := other.write(ctx, tx, event(2)); return err })
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("write with the wrong KEK: %v", err)
	}
}

// KEK rotation: RewrapKeys (called by vault.RewrapAll) re-wraps the audit key, after which the
// new KEK alone verifies and signs.
func TestAuditRewrapKeys(t *testing.T) {
	ctx := context.Background()
	d, _ := seedChain(t, 2)
	next := newTestKEK("test:next")
	var n int
	if err := d.System(ctx, func(tx db.Tx) error {
		var err error
		n, err = RewrapKeys(ctx, tx, func(ctx context.Context, kekID string, w []byte) ([]byte, error) {
			if kekID != processKEK.ID() {
				return nil, errors.New("unknown KEK " + kekID)
			}
			return processKEK.Unwrap(ctx, w)
		}, next)
		return err
	}); err != nil || n != 1 {
		t.Fatalf("rewrap: %d %v", n, err)
	}
	only := newKeyring()
	only.use(next)
	writeWith(t, d, only, event(2))
	if res, err := only.verify(ctx, d, VerifyOptions{}); err != nil || !res.OK || res.MACChecked != 3 {
		t.Fatalf("verify with the new KEK only: %+v %v", res, err)
	}
}

func TestAnchorValidate(t *testing.T) {
	h := strings.Repeat("ab", 32)
	for _, tc := range []struct {
		a  Anchor
		ok bool
	}{
		{Anchor{Seq: 1, Hash: h}, true},
		{Anchor{Seq: 1, Hash: h[:16], MAC: h[:17]}, true},
		{Anchor{Seq: 0, Hash: h}, false},
		{Anchor{Seq: 1, Hash: h[:15]}, false},
		{Anchor{Seq: 1, Hash: h + "00"}, false},
		{Anchor{Seq: 1, Hash: "zz" + h[2:]}, false},
		{Anchor{Seq: 1, Hash: h, MAC: "short"}, false},
	} {
		if err := tc.a.Validate(); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc.a, err)
		}
	}
}

// The worker's hourly job logs the head at INFO: the off-database copy of the anchor.
func TestAuditAnchorJob(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	if err := logAnchor(ctx, d, log); err != nil || buf.Len() != 0 {
		t.Fatalf("empty log: %v %q", err, buf.String())
	}
	writeWith(t, d, processKeys, event(0))
	a, err := Head(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if err := logAnchor(ctx, d, log); err != nil {
		t.Fatal(err)
	}
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if line["msg"] != "audit anchor" || line["level"] != "INFO" || line["seq"] != float64(a.Seq) ||
		line["hash_prefix"] != a.Hash[:16] || line["mac_prefix"] != a.MAC[:16] {
		t.Fatalf("anchor log line %v (head %+v)", line, a)
	}
	r := jobs.NewRunner(d, 1, log)
	Register(r, d, log)
	if k := r.Kinds(); len(k) != 1 || k[0] != JobAnchor {
		t.Fatalf("kinds %v", k)
	}
}

// A-4: an API key lists its own environment's events and the tenant-level ones of no
// environment; the unfiltered list (dashboard sessions) has every environment.
func TestListEnvironment(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	for _, e := range []Event{
		{TenantID: "ten_env", Environment: "test", Action: "api_key.created", ObjectID: "t1"},
		{TenantID: "ten_env", Environment: "live", Action: "refund.created", ObjectID: "l1"},
		{TenantID: "ten_env", Action: "user.invited", ObjectID: "n1"},
		{TenantID: "ten_other", Environment: "test", Action: "api_key.created", ObjectID: "o1"},
	} {
		writeWith(t, d, processKeys, e)
	}
	ids := func(f Filter) string {
		t.Helper()
		recs, _, err := List(ctx, d, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range recs {
			out = append(out, r.ObjectID)
		}
		return strings.Join(out, ",")
	}
	for f, want := range map[Filter]string{
		{TenantID: "ten_env"}:                      "n1,l1,t1",
		{TenantID: "ten_env", Environment: "test"}: "n1,t1",
		{TenantID: "ten_env", Environment: "live"}: "n1,l1",
	} {
		if got := ids(f); got != want {
			t.Errorf("%+v: %s, want %s", f, got, want)
		}
	}
	// A cursor is a position only among the tenant's own events: another tenant's id gives none.
	other, _, err := List(ctx, d, Filter{TenantID: "ten_other"})
	if err != nil || len(other) != 1 {
		t.Fatalf("other tenant: %v %v", other, err)
	}
	if got := ids(Filter{TenantID: "ten_env", StartingAfter: other[0].ID}); got != "" {
		t.Errorf("cursor of another tenant: %q, want nothing", got)
	}
}
