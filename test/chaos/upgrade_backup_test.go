package chaos

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/paymesh/paymesh/internal/backupcrypt"
	pmdb "github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/migrations"
)

// TST-OPS-006: Upgrade N-2 → N with data; all invariants hold.
//
// This is the first release, so no N-2 binary exists to produce data with. The test emulates
// the upgrade as follows (replace step 1 with the real N-2 release once there is one):
//
//  1. Generate a realistic dataset with the current binary through its API (seedDataset:
//     succeeded, declined, unknown-then-resolved and captured payments, a refund, webhook
//     deliveries, audit rows, encrypted secrets) in a source database at schema N.
//  2. Create a target database and apply only the migrations of release N-2 (every migration
//     except the last two; the forward-only migrations are the release boundaries).
//  3. Copy the projection of the source data onto the N-2 schema (columns that exist at N-2;
//     copyProjection) — data valid at that schema, including its constraints.
//  4. Check the current binary refuses to serve the N-2 schema in production mode (exit 3,
//     15 §15.5: `paymesh migrate up` is a separate step), then run `paymesh migrate up`.
//  5. Assert: no pending migrations, every N-2 table kept its row count, `paymesh verify
//     invariants` and `paymesh audit verify` pass, and the upgraded installation serves the
//     old data unchanged through the API (same keys: master key and pepper are unchanged),
//     accepts a refund on an old payment and creates new payments.
func TestUpgradeFromNMinus2(t *testing.T) {
	all, err := pmdb.LoadMigrations(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) < 3 {
		t.Skipf("only %d migrations: no N-2 schema to upgrade from", len(all))
	}
	old := all[:len(all)-2]

	src := newScratchDB(t)
	cs := newCluster(t, src, src.HostPort())
	cs.Init()
	p := cs.Serve("source", "all", strings.TrimPrefix(cs.baseURL, "http://"))
	n := 10
	if fullRun() {
		n = 60
	}
	seed := seedDataset(t, src, newAPI(p.URL(), cs.SecretKey), n)
	if _, err := p.Stop(35 * time.Second); err != nil {
		t.Fatalf("stop source: %v", err)
	}
	want := src.TableCounts()

	dst := newScratchDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	d, err := pmdb.Open(ctx, pmdb.Options{URL: dst.AppURL(""), MaxConns: 2, ApplicationName: "chaos-n-2"})
	if err != nil {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{}
	for _, m := range old {
		fsys[m.Version+".sql"] = &fstest.MapFile{Data: []byte(m.SQL)}
	}
	applied, err := d.Migrate(ctx, fsys, nil)
	d.Close()
	if err != nil || len(applied) != len(old) {
		t.Fatalf("migrate to N-2 (%s): applied %v: %v", old[len(old)-1].Version, applied, err)
	}
	copyProjection(t, src, dst)
	t.Logf("target at %s with the projected data of %d tables", old[len(old)-1].Version, len(want))
	// Tables created by the last two migrations do not exist at N-2, so the projection cannot
	// carry their rows (an N-2 installation has none); they are not compared.
	atN2 := dst.TableCounts()
	var newTables []string
	for tbl := range want {
		if _, ok := atN2[tbl]; !ok {
			newTables = append(newTables, tbl)
		}
	}

	c := newCluster(t, dst, dst.HostPort()).withKeys(cs)
	prod := newCluster(t, dst, dst.HostPort()).withKeys(cs)
	prod.extraEnv = []string{"PAYMESH_ENVIRONMENT_MODE=production", "PAYMESH_DATABASE_REQUIRE_RESTRICTED_ROLE=false"}
	refused := prod.Start("serve-before-migrate", "", "serve", "api")
	select {
	case <-refused.exited:
	case <-time.After(30 * time.Second):
		t.Fatal("production serve kept running on a schema with pending migrations")
	}
	if code := exitCode(refused.err); code != 3 || !strings.Contains(refused.Log(), "2 migration(s) pending") {
		t.Fatalf("serve on the N-2 schema: exit %d, want 3 with '2 migration(s) pending':\n%s", code, refused.Log())
	}
	if out, err := c.Run(time.Minute, "migrate", "status"); exitCode(err) != 3 {
		t.Fatalf("migrate status before the upgrade: %v\n%s", err, out)
	}

	out := c.MustRun(5*time.Minute, "migrate", "up")
	if !strings.Contains(out, "applied 2 migration(s)") {
		t.Fatalf("migrate up:\n%s", out)
	}
	c.MustRun(time.Minute, "migrate", "status")
	compareCounts(t, "after upgrade", want, dst.TableCounts(), newTables...)
	verifyInvariants(t, c)
	if out, err := c.Run(time.Minute, "audit", "verify"); err != nil {
		t.Fatalf("audit verify after upgrade: %v\n%s", err, out)
	}

	up := prod.Serve("upgraded", "all", "")
	checkSeeded(t, newAPI(up.URL(), cs.SecretKey), seed)
	verifyInvariants(t, c)
}

// TST-OPS-007: Backup restore into empty cluster; reconciliation of restored data vs source
// counts.
//
// A populated installation is stopped (so the source is quiescent and counts are exact) and
// backed up with `paymesh backup create` (pg_dump of the matching major version), which
// encrypts the archive under the installation's KEK (15 §15.6, paymesh-backup/2). The file is
// checked to hold no plaintext — a payment description inserted for the purpose, the archive
// magic and its table of contents — while decrypting it in process with the master key shows
// they are inside. `paymesh backup verify --scratch-database-url` runs the restore drill into an
// empty database; `paymesh backup restore` restores into another empty database. The restored
// database must match the source per table (row counts), per day for payments, attempts and
// refunds (counts and amounts), pass `paymesh verify invariants`, and serve the restored data
// through the API with the same master key, pepper and API key. Restoring into a non-empty
// database is refused; a modified backup is refused before the target is touched; an
// unencrypted paymesh-backup/1 archive (plain pg_dump) is still restorable, with a warning.
func TestBackupRestoreIntoEmptyDatabase(t *testing.T) {
	src := newScratchDB(t)
	bin := pgToolsDir(t, src)
	cs := newCluster(t, src, src.HostPort())
	pathEnv := "PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")
	cs.extraEnv = []string{pathEnv}
	cs.Init()
	p := cs.Serve("source", "all", strings.TrimPrefix(cs.baseURL, "http://"))
	n := 10
	if fullRun() {
		n = 60
	}
	api := newAPI(p.URL(), cs.SecretKey)
	// Plaintext business data the backup must not reveal (payments.description is not a vault
	// field). Created first, so the dataset waits for it to settle.
	marker := "backup-marker-" + newKey()
	if _, err := api.Do(http.MethodPost, "/v1/payments", map[string]any{
		"amount": 299_00, "currency": "INR", "order_id": "chaos_backup_" + newKey()[:8], "description": marker,
		"payment_method": map[string]any{"type": "upi", "upi": map[string]any{"flow": "collect", "vpa": "success@sandbox"}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	seed := seedDataset(t, src, api, n)
	if _, err := p.Stop(35 * time.Second); err != nil {
		t.Fatalf("stop source: %v", err)
	}

	want := src.TableCounts()
	dir := t.TempDir()
	dump := filepath.Join(dir, "paymesh.dump")
	out := cs.MustRun(5*time.Minute, "backup", "create", "--output", dump)
	if !strings.Contains(out, "backup written") || !strings.Contains(out, "encrypted:") {
		t.Fatalf("backup create:\n%s", out)
	}
	// Taking the backup is audited in the source after the dump; nothing else changed.
	if got := src.TableCounts(); got["audit_events"] != want["audit_events"]+1 ||
		src.Int(`SELECT count(*) FROM audit_events WHERE action = 'backup.created'`) != 1 {
		t.Fatalf("source changed during the backup beyond its backup.created audit row: %v vs %v", got, want)
	}
	checkEncryptedBackup(t, cs, bin, dump, map[string]bool{marker: true, "PGDMP": true, "CREATE TABLE": true, "payment_attempts": true})
	daily := func(d *scratchDB) []string {
		return d.Strings(`SELECT format('%s %s %s %s', t, d, n, amt) FROM (
			SELECT 'payments' t, created_at::date d, count(*) n, sum(amount) amt FROM payments GROUP BY 1, 2
			UNION ALL SELECT 'attempts', created_at::date, count(*), sum(amount) FROM payment_attempts GROUP BY 1, 2
			UNION ALL SELECT 'refunds', created_at::date, count(*), sum(amount) FROM refunds GROUP BY 1, 2) x ORDER BY 1`)
	}
	wantDaily := daily(src)

	scratch := newScratchDB(t)
	out = cs.MustRun(5*time.Minute, "backup", "verify", dump, "--scratch-database-url", scratch.AppURL(""))
	if !strings.Contains(out, "every chunk authenticated") || !strings.Contains(out, "restore drill passed") {
		t.Fatalf("backup verify:\n%s", out)
	}

	dst := newScratchDB(t)
	out = cs.MustRun(5*time.Minute, "backup", "restore", dump, "--database-url", dst.AppURL(""))
	if !strings.Contains(out, "restore complete") {
		t.Fatalf("backup restore:\n%s", out)
	}
	compareCounts(t, "restored vs source", want, dst.TableCounts())
	if got := daily(dst); strings.Join(got, "\n") != strings.Join(wantDaily, "\n") {
		t.Errorf("per-day counts and amounts differ:\nrestored %v\nsource   %v", got, wantDaily)
	}
	if got := dst.Int(`SELECT count(*) FROM payments WHERE description = $1`, marker); got != 1 {
		t.Errorf("restored database has %d payments with the marker description, want 1", got)
	}
	if out, err := cs.Run(5*time.Minute, "backup", "restore", dump, "--database-url", dst.AppURL("")); exitCode(err) != 2 {
		t.Errorf("restore into a non-empty database: exit %d, want 2\n%s", exitCode(err), out)
	}

	// A modified backup (manifest rewritten to match, as an attacker would) is refused before
	// the target database is touched.
	tampered := filepath.Join(dir, "tampered.dump")
	raw, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0x01
	writeBackupCopy(t, dump, tampered, raw, nil)
	untouched := newScratchDB(t)
	if out, err := cs.Run(5*time.Minute, "backup", "restore", tampered, "--database-url", untouched.AppURL("")); exitCode(err) != 1 ||
		!strings.Contains(out, "failed authentication") {
		t.Errorf("restore of a modified backup: exit %d, want 1 with 'failed authentication'\n%s", exitCode(err), out)
	}
	if n := untouched.Int(`SELECT count(*) FROM pg_tables WHERE schemaname = 'public'`); n != 0 {
		t.Errorf("a modified backup was partly restored: %d tables in the target", n)
	}

	// paymesh-backup/1 (an unencrypted pg_dump archive, written by earlier versions) is still
	// restorable, with a warning.
	legacy := filepath.Join(dir, "legacy.dump")
	plainDump(t, bin, src, legacy)
	legacyRaw, err := os.ReadFile(legacy)
	if err != nil {
		t.Fatal(err)
	}
	writeBackupCopy(t, dump, legacy, legacyRaw, map[string]any{"format": "paymesh-backup/1", "encryption": nil})
	legacyScratch := newScratchDB(t)
	// Restoring an unauthenticated archive, even into a scratch database, needs the flag.
	if out, err := cs.Run(5*time.Minute, "backup", "verify", legacy, "--scratch-database-url", legacyScratch.AppURL("")); err == nil || !strings.Contains(out, "--allow-unencrypted-legacy") {
		t.Fatalf("backup verify restored a paymesh-backup/1 archive without --allow-unencrypted-legacy: %v\n%s", err, out)
	}
	out = cs.MustRun(5*time.Minute, "backup", "verify", legacy, "--scratch-database-url", legacyScratch.AppURL(""), "--allow-unencrypted-legacy")
	if !strings.Contains(out, "UNENCRYPTED") || !strings.Contains(out, "restore drill passed") {
		t.Fatalf("backup verify of a paymesh-backup/1 archive:\n%s", out)
	}

	c := newCluster(t, dst, dst.HostPort()).withKeys(cs)
	verifyInvariants(t, c)
	restored := c.Serve("restored", "all", "")
	checkSeeded(t, newAPI(restored.URL(), cs.SecretKey), seed)
}

// TST-OPS-007 (key rotation, 15 §15.6 + 09 §9.1.4): a backup taken before the master key was
// changed with `paymesh keys rewrap` cannot be opened with the new key alone; the error names
// the KEK needed, and nothing is restored. With the previous key (--old-master-key-file) it
// restores; the restored data keys are still wrapped by the previous KEK until `keys rewrap`
// runs on the restored database.
func TestBackupRestoreAfterKEKRotation(t *testing.T) {
	src := newScratchDB(t)
	bin := pgToolsDir(t, src)
	pathEnv := "PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")
	cs := newCluster(t, src, src.HostPort())
	cs.extraEnv = []string{pathEnv}
	cs.Init()
	if src.Int(`SELECT count(*) FROM data_keys WHERE status <> 'destroyed'`) == 0 {
		t.Fatal("init stored no data keys: nothing to check the old key against")
	}
	dump := filepath.Join(t.TempDir(), "before-rotation.dump")
	cs.MustRun(5*time.Minute, "backup", "create", "--output", dump)

	oldKEK, oldFile := masterKeyFile(t, cs.master)
	rot := newCluster(t, src, src.HostPort()).withKeys(cs)
	rot.extraEnv = []string{pathEnv}
	newRaw := make([]byte, 32)
	_, _ = rand.Read(newRaw)
	rot.master = base64.StdEncoding.EncodeToString(newRaw)
	newKEK, err := vault.NewLocalKEK(newRaw)
	if err != nil {
		t.Fatal(err)
	}
	rot.MustRun(time.Minute, "keys", "rewrap", "--old-master-key-file", oldFile)

	scratch := newScratchDB(t)
	out, err := rot.Run(5*time.Minute, "backup", "verify", dump, "--scratch-database-url", scratch.AppURL(""))
	if exitCode(err) != 1 || !strings.Contains(out, oldKEK.ID()) || !strings.Contains(out, "--old-master-key-file") {
		t.Fatalf("verify with only the new key: exit %d, want 1 naming %s and --old-master-key-file\n%s", exitCode(err), oldKEK.ID(), out)
	}
	if n := scratch.Int(`SELECT count(*) FROM pg_tables WHERE schemaname = 'public'`); n != 0 {
		t.Fatalf("the scratch database was touched: %d tables", n)
	}

	dst := newScratchDB(t)
	out = rot.MustRun(5*time.Minute, "backup", "restore", dump, "--database-url", dst.AppURL(""), "--old-master-key-file", oldFile)
	if !strings.Contains(out, "restore complete") || !strings.Contains(out, "still wrapped by the previous KEK") {
		t.Fatalf("restore with --old-master-key-file:\n%s", out)
	}
	c := newCluster(t, dst, dst.HostPort()).withKeys(rot)
	c.extraEnv = []string{pathEnv}
	c.MustRun(time.Minute, "keys", "rewrap", "--old-master-key-file", oldFile)
	if n := dst.Int(`SELECT count(*) FROM data_keys WHERE status <> 'destroyed' AND kek_id <> $1`, newKEK.ID()); n != 0 {
		t.Fatalf("%d restored data keys not re-wrapped with the new KEK", n)
	}
	verifyInvariants(t, c)
}

// checkEncryptedBackup checks a paymesh-backup/2 file: mode 0600, no partial files left, a
// manifest describing it, and none of the needles in its bytes — while every needle is in the
// decrypted archive (in its bytes or in the SQL pg_restore makes of it), so the check is not
// vacuous.
func checkEncryptedBackup(t *testing.T, cs *cluster, bin, dump string, needles map[string]bool) {
	t.Helper()
	st, err := os.Stat(dump)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("backup file mode %o, want 600", st.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(dump), "*.partial*")); len(left) > 0 {
		t.Errorf("partial files left behind: %v", left)
	}
	file, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(file, []byte(backupcrypt.Magic)) {
		t.Fatalf("backup does not start with the paymesh-backup/2 magic: %q", file[:min(16, len(file))])
	}
	m := readManifest(t, dump)
	kek, _ := masterKeyFile(t, cs.master)
	sum := sha256.Sum256(file)
	if m["format"] != "paymesh-backup/2" || m["encryption"] != backupcrypt.Algorithm || m["kek_id"] != kek.ID() ||
		m["sha256"] != hex.EncodeToString(sum[:]) || m["size_bytes"] != float64(len(file)) {
		t.Errorf("manifest does not describe the encrypted file: %v", m)
	}

	h, err := backupcrypt.ReadHeader(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	key, err := h.Unlock(context.Background(), kek)
	if err != nil {
		t.Fatal(err)
	}
	r, err := key.NewReader(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(bin, "pg_restore"), "--format=custom", "--file=-")
	cmd.Stdin = bytes.NewReader(plain)
	script, err := cmd.Output()
	if err != nil {
		t.Fatalf("pg_restore of the decrypted archive: %v", err)
	}
	for needle := range needles {
		if !bytes.Contains(plain, []byte(needle)) && !bytes.Contains(script, []byte(needle)) {
			t.Errorf("%q is not in the decrypted backup: the plaintext check would be vacuous", needle)
		}
		if bytes.Contains(file, []byte(needle)) {
			t.Errorf("the backup file contains %q in plaintext", needle)
		}
	}
}

// masterKeyFile returns the KEK of a cluster's master key and writes the key to a 0400 file
// (the form --old-master-key-file takes).
func masterKeyFile(t *testing.T, masterB64 string) (*vault.LocalKEK, string) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(masterB64)
	if err != nil {
		t.Fatal(err)
	}
	k, err := vault.NewLocalKEK(raw)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(p, raw, 0o400); err != nil {
		t.Fatal(err)
	}
	return k, p
}

func readManifest(t *testing.T, dump string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(dump + ".manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// writeBackupCopy writes data to dst with a manifest copied from src's, its checksum and size
// set to match data and the given fields overridden (nil deletes).
func writeBackupCopy(t *testing.T, src, dst string, data []byte, set map[string]any) {
	t.Helper()
	m := readManifest(t, src)
	sum := sha256.Sum256(data)
	m["sha256"], m["size_bytes"] = hex.EncodeToString(sum[:]), len(data)
	for k, v := range set {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst+".manifest.json", b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// plainDump writes an unencrypted custom-format pg_dump archive of db, as paymesh-backup/1 did.
func plainDump(t *testing.T, bin string, db *scratchDB, out string) {
	t.Helper()
	u, err := url.Parse(db.AppURL(""))
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	u.User = url.User(u.User.Username())
	cmd := exec.Command(filepath.Join(bin, "pg_dump"), "--format=custom", "--no-owner", "--no-privileges",
		"--enable-row-security", "--file="+out, "--dbname="+u.String())
	cmd.Env = append(os.Environ(), "PGPASSWORD="+pw, "PGOPTIONS=-c app.bypass_rls=on")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pg_dump: %v\n%s", err, b)
	}
}
