package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/backupcrypt"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/migrations"
)

// Backups (15 §15.6): logical PostgreSQL dumps, encrypted at rest, plus a manifest. The master
// key and the secret pepper are never part of a backup; they are backed up separately, and a
// restore needs both. "A backup is not considered valid until a restore of it has been
// verified": `backup verify --scratch-database-url` performs that restore drill.
//
// paymesh-backup/2, the only format written: the pg_dump custom archive is streamed through
// internal/backupcrypt (per-backup file key wrapped by the KEK, chunked AES-256-GCM); no
// plaintext reaches the disk on create, verify or restore. There is no unencrypted mode.
// paymesh-backup/1 archives (a plain pg_dump file, written by earlier versions) are still read,
// with a warning, so existing backups stay restorable.

const (
	backupFormat   = "paymesh-backup/2"
	backupFormatV1 = "paymesh-backup/1" // unencrypted; read only
	pgDumpMagic    = "PGDMP"            // first bytes of a pg_dump custom archive
)

// backupManifest is written next to the dump as <dump>.manifest.json. It is informational: the
// file's own header decides the format and the KEK, and the cryptographic checks decide whether
// the file is intact.
type backupManifest struct {
	Format         string    `json:"format"`
	Encryption     string    `json:"encryption,omitempty"`
	PayMeshVersion string    `json:"paymesh_version"`
	Edition        string    `json:"edition"`
	CreatedAt      time.Time `json:"created_at"`
	Database       string    `json:"database"`
	SchemaVersion  string    `json:"schema_version"`
	Migrations     []string  `json:"migrations"`
	SHA256         string    `json:"sha256"`     // of the file as stored (encrypted)
	SizeBytes      int64     `json:"size_bytes"` // of the file as stored (encrypted)
	KEKID          string    `json:"kek_id"`
	PGDumpVersion  string    `json:"pg_dump_version"`
}

func manifestPath(dump string) string { return dump + ".manifest.json" }

func cmdBackup(ctx context.Context, args []string) error {
	return subcommand(ctx, "backup", args, map[string]func(context.Context, []string) error{
		"create":  backupCreate,
		"verify":  backupVerify,
		"restore": backupRestore,
	})
}

// pgEnv splits a database URL into a password-free URL and the environment carrying the
// password, so it never shows in the process list.
func pgEnv(raw string) (string, []string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return "", nil, errors.New("database URL must be a postgres:// URL")
	}
	env := os.Environ()
	// Tables use FORCE ROW LEVEL SECURITY. pg_dump/pg_restore run with row security on and the
	// same documented bypass the application's system work uses (0001_init: app.bypass_rls),
	// so every tenant's rows are included.
	opts := "-c app.bypass_rls=on"
	if cur := os.Getenv("PGOPTIONS"); cur != "" {
		opts = cur + " " + opts
	}
	env = append(env, "PGOPTIONS="+opts)
	if u.User != nil {
		if pw, ok := u.User.Password(); ok {
			env = append(env, "PGPASSWORD="+pw)
			u.User = url.User(u.User.Username())
		}
	}
	return u.String(), env, nil
}

func dbName(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(u.Path, "/")
}

func tool(name, override string) (string, error) {
	if override != "" {
		name = override
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s not found on PATH (install the PostgreSQL client tools matching your server version, or pass --%s)", name, strings.ReplaceAll(filepath.Base(name), "_", "-"))
	}
	return p, nil
}

func backupCreate(ctx context.Context, args []string) error {
	fs := newFlags("backup create", "[--output file.dump] [-config file]")
	file := fs.String("config", "", "config file")
	output := fs.String("output", "", "backup file (default paymesh-<UTC timestamp>.dump in the current directory); always encrypted under the configured KEK")
	pgDump := fs.String("pg-dump", "", "path to pg_dump (default: from PATH)")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	c, err := loadConfig(*file, false)
	if err != nil {
		return err
	}
	bin, err := tool("pg_dump", *pgDump)
	if err != nil {
		return err
	}
	d, err := openDB(ctx, c, "paymesh-backup")
	if err != nil {
		return err
	}
	defer d.Close()
	applied, pending, err := d.MigrationStatus(ctx, migrations.FS)
	if err != nil {
		return err
	}
	if len(pending) > 0 {
		stdout("warning: %d migration(s) pending; the backup records the current schema version\n", len(pending))
	}
	k, err := buildKEK(c)
	if err != nil {
		return err
	}
	out := *output
	if out == "" {
		out = "paymesh-" + time.Now().UTC().Format("20060102T150405Z") + ".dump"
	}
	for _, p := range []string{out, manifestPath(out)} {
		if _, err := os.Stat(p); err == nil {
			return fmt.Errorf("%s already exists", p)
		}
	}
	dsn, env, err := pgEnv(c.DatabaseURL)
	if err != nil {
		return err
	}
	m := backupManifest{Format: backupFormat, Encryption: backupcrypt.Algorithm, PayMeshVersion: version, Edition: editionName,
		Database: dbName(c.DatabaseURL), KEKID: k.ID(), PGDumpVersion: toolVersion(ctx, bin)}
	for _, a := range applied {
		m.Migrations = append(m.Migrations, a.Version)
	}
	if n := len(m.Migrations); n > 0 {
		m.SchemaVersion = m.Migrations[n-1]
	}
	if err := writeEncryptedDump(ctx, bin, dsn, env, k, out, &m); err != nil {
		return err
	}
	stdout("backup written: %s (%d bytes, sha256 %s, schema %s)\n", out, m.SizeBytes, m.SHA256, m.SchemaVersion)
	stdout("manifest:       %s\n", manifestPath(out))
	stdout("encrypted:      %s %s, per-backup key wrapped by KEK %s\n", backupFormat, backupcrypt.Algorithm, k.ID())
	stdout("Restoring it needs that master key (%s) and PAYMESH_SECRET_PEPPER, which are NOT in the backup: keep both in a separate secret store, and keep a retired master key for as long as backups encrypted under it are retained.\n", k.ID())
	stdout("Run 'paymesh backup verify %s --scratch-database-url <empty database>': a backup is valid only once a restore has been verified.\n", out)
	return audited(ctx, d, "backup.created", map[string]any{"file": filepath.Base(out), "sha256": m.SHA256,
		"schema_version": m.SchemaVersion, "format": backupFormat, "kek_id": k.ID()})
}

// writeEncryptedDump streams pg_dump through the backup encryption into a temporary file next
// to out, writes the manifest, and renames both into place (manifest first, so the dump never
// appears without it). Nothing unencrypted is written; on any failure the partial files are
// removed.
func writeEncryptedDump(ctx context.Context, bin, dsn string, env []string, k vault.KEK, out string, m *backupManifest) (err error) {
	f, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+".*.partial") // mode 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	tmpManifest := tmp + ".manifest.json"
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			_ = os.Remove(tmpManifest)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	h := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(f, h)}
	ew, err := backupcrypt.NewWriter(ctx, cw, k, 0)
	if err != nil {
		return fmt.Errorf("backup encryption: %w", err)
	}
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// pg_dump writes the custom-format archive to its stdout, which is read straight into the
	// encrypting writer: there is no plaintext file.
	// --no-unlogged-table-data: unlogged tables (rate_limit_buckets) hold only transient
	// counters that PostgreSQL itself drops after a crash; the restore gets the empty table.
	//nolint:gosec // G204: operator-run CLI; bin is pg_dump resolved by LookPath, arguments are passed without a shell
	cmd := exec.CommandContext(dctx, bin, "--format=custom", "--no-owner", "--no-privileges", "--enable-row-security",
		"--no-unlogged-table-data", "--dbname="+dsn)
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("pg_dump: %w", err)
	}
	_, copyErr := io.Copy(ew, pipe)
	if copyErr != nil {
		cancel() // stop pg_dump: its output can no longer be stored
	}
	if err := cmd.Wait(); err != nil && copyErr == nil {
		return fmt.Errorf("pg_dump: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if copyErr != nil {
		return fmt.Errorf("writing the backup: %w", copyErr)
	}
	if err := ew.Close(); err != nil {
		return fmt.Errorf("writing the backup: %w", err)
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	m.CreatedAt = time.Now().UTC()
	m.SHA256, m.SizeBytes = hex.EncodeToString(h.Sum(nil)), cw.n
	if err := writeJSONFile(tmpManifest, m); err != nil {
		return err
	}
	if err := os.Rename(tmpManifest, manifestPath(out)); err != nil {
		return err
	}
	if err := os.Rename(tmp, out); err != nil {
		_ = os.Remove(manifestPath(out))
		return err
	}
	return nil
}

// oldKeyUsage documents --old-master-key-file of restore and verify.
const oldKeyUsage = "master key file that was active when the backup was taken, if the KEK has changed since ('paymesh keys rewrap'); it opens the backup and the restored data keys"

func backupVerify(ctx context.Context, args []string) error {
	fs := newFlags("backup verify", "<file.dump> [--scratch-database-url URL] [--old-master-key-file file] [--allow-unencrypted-legacy] [-config file]")
	file := fs.String("config", "", "config file")
	scratch := fs.String("scratch-database-url", "", "empty database to restore into (restore drill: invariants, audit chain, key check)")
	pgRestore := fs.String("pg-restore", "", "path to pg_restore (default: from PATH)")
	oldKey := fs.String("old-master-key-file", "", oldKeyUsage)
	legacy := fs.Bool("allow-unencrypted-legacy", false, "restore an unencrypted paymesh-backup/1 archive of an earlier version into the scratch database (nothing proves it is unmodified)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errUsage
	}
	// Checking a legacy archive only reads it. Restoring one, even into a scratch database, runs
	// whatever an unauthenticated file says against a database server: only when the operator says so.
	b, err := openBackup(fs.Arg(0), *scratch == "" || *legacy)
	if err != nil {
		return err
	}
	bin, err := tool("pg_restore", *pgRestore)
	if err != nil {
		return err
	}
	var c *config.Config
	var extra []vault.KEK
	if b.encrypted() || *scratch != "" {
		if c, err = loadConfig(*file, false); err != nil {
			return err
		}
		if extra, err = b.unlock(ctx, c, *oldKey); err != nil {
			return err
		}
	}
	// One pass over the whole file: every chunk authenticated, checksum compared, and the
	// plaintext fed to `pg_restore --list` (the archive's table of contents must be readable).
	list := exec.CommandContext(ctx, bin, "--list", "--format=custom")
	var stderr bytes.Buffer
	list.Stdout, list.Stderr = io.Discard, &stderr
	stdin, err := list.StdinPipe()
	if err != nil {
		return err
	}
	if err := list.Start(); err != nil {
		return fmt.Errorf("pg_restore: %w", err)
	}
	scanErr := b.scan(stdin)
	_ = stdin.Close()
	listErr := list.Wait()
	if scanErr != nil {
		return scanErr
	}
	if b.encrypted() {
		stdout("  ok    every chunk authenticated with the key wrapped by %s\n", b.hdr.KEKID)
	}
	stdout("  ok    checksum and size match the manifest (schema %s, created %s)\n", b.m.SchemaVersion, b.m.CreatedAt.Format(time.RFC3339))
	if listErr != nil {
		return &exitError{code: 1, msg: fmt.Sprintf("the archive is unreadable: %v: %s", listErr, strings.TrimSpace(stderr.String()))}
	}
	stdout("  ok    archive table of contents readable\n")
	if *scratch == "" {
		stdout("restorability NOT verified: pass --scratch-database-url with an empty database to run the restore drill\n")
		return nil
	}
	return restoreAndCheck(ctx, c, bin, b, *scratch, true, extra)
}

func backupRestore(ctx context.Context, args []string) error {
	fs := newFlags("backup restore", "<file.dump> --database-url URL [--old-master-key-file file] [--allow-unencrypted-legacy] [-config file]")
	file := fs.String("config", "", "config file")
	target := fs.String("database-url", "", "EMPTY database to restore into (required; the configured database is never overwritten implicitly)")
	pgRestore := fs.String("pg-restore", "", "path to pg_restore (default: from PATH)")
	oldKey := fs.String("old-master-key-file", "", oldKeyUsage)
	legacy := fs.Bool("allow-unencrypted-legacy", false, "restore an unencrypted paymesh-backup/1 archive of an earlier version (nothing proves it is unmodified)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 || *target == "" {
		fs.Usage()
		return errUsage
	}
	b, err := openBackup(fs.Arg(0), *legacy)
	if err != nil {
		return err
	}
	bin, err := tool("pg_restore", *pgRestore)
	if err != nil {
		return err
	}
	c, err := loadConfig(*file, false)
	if err != nil {
		return err
	}
	extra, err := b.unlock(ctx, c, *oldKey)
	if err != nil {
		return err
	}
	// The whole file is authenticated before the target database is touched.
	if err := b.scan(io.Discard); err != nil {
		return err
	}
	if b.encrypted() {
		stdout("  ok    every chunk authenticated with the key wrapped by %s\n", b.hdr.KEKID)
	}
	if err := restoreAndCheck(ctx, c, bin, b, *target, false, extra); err != nil {
		return err
	}
	stdout("restore complete. Point PAYMESH_DATABASE_URL at the restored database, start PayMesh with the same master key and pepper, and run 'paymesh doctor'.\n")
	return nil
}

// backupFile is an archive opened for reading: a paymesh-backup/2 encrypted stream (hdr set) or
// a legacy paymesh-backup/1 plain pg_dump archive.
type backupFile struct {
	path string
	m    *backupManifest
	hdr  *backupcrypt.Header
	key  *backupcrypt.Key // set by unlock
}

func (b *backupFile) encrypted() bool { return b.hdr != nil }

// openBackup reads the manifest and the archive header. The format is decided by the file, not
// by the manifest. A plain paymesh-backup/1 archive is opened only with allowPlain: nothing
// authenticates it (its manifest checksum can be rewritten by whoever can write the file), so
// a restore takes one only when the operator says so.
func openBackup(path string, allowPlain bool) (*backupFile, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("backup file: %w", err)
	}
	raw, err := os.ReadFile(manifestPath(path))
	if err != nil {
		return nil, fmt.Errorf("manifest: %w (it is written next to the backup file; keep the two together)", err)
	}
	var m backupManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	hdr, err := backupcrypt.ReadHeader(f)
	switch {
	case err == nil:
		if m.Format != backupFormat {
			stderrf("note: the manifest says %q, but the file is an encrypted %s archive; the file header is used\n", m.Format, backupFormat)
		}
		if m.KEKID != "" && m.KEKID != hdr.KEKID {
			stderrf("note: the manifest names KEK %s, the file header %s; the file header is used\n", m.KEKID, hdr.KEKID)
		}
		return &backupFile{path: path, m: &m, hdr: hdr}, nil
	case errors.Is(err, backupcrypt.ErrNotEncrypted):
		head := make([]byte, len(pgDumpMagic))
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		if _, err := io.ReadFull(f, head); err != nil || string(head) != pgDumpMagic {
			return nil, &exitError{code: 1, msg: fmt.Sprintf("%s is not a PayMesh backup (neither an encrypted %s archive nor a %s pg_dump archive)", path, backupFormat, backupFormatV1)}
		}
		if m.Format != backupFormatV1 {
			// An encrypted backup never turns into a plain archive: the file was replaced.
			return nil, &exitError{code: 1, msg: fmt.Sprintf("%s is an UNENCRYPTED pg_dump archive, but its manifest says %q: refusing it (was the file replaced?)", path, m.Format)}
		}
		if !allowPlain {
			return nil, &exitError{code: 1, msg: fmt.Sprintf("%s is an UNENCRYPTED %s backup from an earlier PayMesh version: nothing proves it is unmodified. Check where it came from; to restore it anyway, pass --allow-unencrypted-legacy", path, backupFormatV1)}
		}
		stderrf("warning: %s is an UNENCRYPTED %s backup from an earlier PayMesh version. It is read for compatibility, but nothing protects its confidentiality or proves it is unmodified beyond the manifest checksum. Restore-test it, then replace it with a new encrypted backup ('paymesh backup create') and delete it.\n", path, backupFormatV1)
		return &backupFile{path: path, m: &m}, nil
	default:
		return nil, &exitError{code: 1, msg: fmt.Sprintf("%s: %v", path, err)}
	}
}

// backupKEKs returns the configured KEK and, with --old-master-key-file, the previous one.
func backupKEKs(c *config.Config, oldKeyFile string) (vault.KEK, []vault.KEK, error) {
	k, err := buildKEK(c)
	if err != nil {
		return nil, nil, err
	}
	if oldKeyFile == "" {
		return k, nil, nil
	}
	raw, err := vault.LoadKeyFile(oldKeyFile)
	if err != nil {
		return nil, nil, fmt.Errorf("--old-master-key-file: %w", err)
	}
	old, err := vault.NewLocalKEK(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("--old-master-key-file: %w", err)
	}
	audit.UseKEK(k, old) // the restored audit key may still be wrapped by the previous KEK
	return k, []vault.KEK{old}, nil
}

// unlock opens an encrypted backup with the KEK its header names: the configured one, or the
// one given with --old-master-key-file. It returns the extra KEKs for the restored data keys.
// Nothing of the target database is touched here.
func (b *backupFile) unlock(ctx context.Context, c *config.Config, oldKeyFile string) ([]vault.KEK, error) {
	k, extra, err := backupKEKs(c, oldKeyFile)
	if err != nil {
		return nil, err
	}
	if !b.encrypted() {
		return extra, nil
	}
	want := b.hdr.KEKID
	var use vault.KEK
	for _, cand := range append([]vault.KEK{k}, extra...) {
		if cand.ID() == want {
			use = cand
			break
		}
	}
	if use == nil {
		msg := fmt.Sprintf("the backup is encrypted under KEK %s, but the configured KEK is %s", want, k.ID())
		for _, x := range extra {
			msg += fmt.Sprintf(" and --old-master-key-file is %s", x.ID())
		}
		if strings.HasPrefix(want, "vault_transit:") {
			msg += fmt.Sprintf(". Configure PAYMESH_KEK_PROVIDER=vault_transit with PAYMESH_VAULT_TRANSIT_KEY=%s to open it", strings.TrimPrefix(want, "vault_transit:"))
		} else {
			msg += ". Pass the master key that was active when the backup was taken with --old-master-key-file <file> (the key file whose KEK id is " + want + ")"
		}
		return nil, &exitError{code: 1, msg: msg}
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	key, err := b.hdr.Unlock(cctx, use)
	if err != nil {
		return nil, &exitError{code: 1, msg: fmt.Sprintf("cannot open the backup with KEK %s: %v", want, err)}
	}
	b.key = key
	return extra, nil
}

// scan reads the whole file once: it authenticates every chunk of an encrypted backup and
// compares the file's sha256 and size with the manifest. The plaintext goes to sink for as long
// as sink accepts it (pg_restore --list stops after the table of contents); the rest of the file
// is still read and checked.
func (b *backupFile) scan(sink io.Writer) error {
	f, err := os.Open(b.path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	cr := &countingReader{r: f}
	src := io.TeeReader(cr, h)
	if b.encrypted() {
		r, err := b.key.NewReader(src)
		if err != nil {
			return &exitError{code: 1, msg: fmt.Sprintf("backup %s failed authentication: %v", b.path, err)}
		}
		src = r
	}
	readErr, writeErr := pump(sink, src)
	if writeErr != nil && readErr == nil {
		_, readErr = io.Copy(io.Discard, src)
	}
	if readErr != nil {
		if b.encrypted() {
			return &exitError{code: 1, msg: fmt.Sprintf("backup %s failed authentication: %v", b.path, readErr)}
		}
		return readErr
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if cr.n != b.m.SizeBytes || sum != b.m.SHA256 {
		return &exitError{code: 1, msg: fmt.Sprintf("backup is corrupt or was modified: sha256 %s (%d bytes), manifest says %s (%d bytes)", sum, cr.n, b.m.SHA256, b.m.SizeBytes)}
	}
	return nil
}

// pgRestore runs pg_restore on the archive. An encrypted backup is decrypted into its stdin
// (pg_restore cannot run parallel jobs from a pipe, so none are used): if a chunk fails
// authentication, pg_restore is killed before it sees the end of its input, so the single
// transaction it restores in is never committed.
func (b *backupFile) pgRestore(ctx context.Context, bin string, env []string, args ...string) error {
	var stderr bytes.Buffer
	if !b.encrypted() {
		//nolint:gosec // G204: operator-run CLI; bin is pg_restore resolved by LookPath, arguments are passed without a shell
		cmd := exec.CommandContext(ctx, bin, append(args, b.path)...)
		cmd.Env, cmd.Stderr = env, &stderr
		if err := cmd.Run(); err != nil {
			return &exitError{code: 1, msg: fmt.Sprintf("pg_restore failed: %v: %s", err, strings.TrimSpace(stderr.String()))}
		}
		return nil
	}
	f, err := os.Open(b.path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	r, err := b.key.NewReader(f)
	if err != nil {
		return &exitError{code: 1, msg: fmt.Sprintf("backup %s failed authentication: %v (it changed after it was checked)", b.path, err)}
	}
	//nolint:gosec // G204: operator-run CLI; bin is pg_restore resolved by LookPath, arguments are passed without a shell
	cmd := exec.CommandContext(ctx, bin, append(args, "--format=custom")...)
	cmd.Env, cmd.Stderr = env, &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("pg_restore: %w", err)
	}
	readErr, writeErr := pump(stdin, r)
	if readErr != nil {
		_ = cmd.Process.Kill() // before closing stdin: pg_restore must not see a clean end of input
	}
	_ = stdin.Close()
	waitErr := cmd.Wait()
	switch {
	case readErr != nil:
		return &exitError{code: 1, msg: fmt.Sprintf("backup %s failed authentication during the restore: %v; pg_restore was stopped before committing (it changed after it was checked)", b.path, readErr)}
	case waitErr != nil:
		return &exitError{code: 1, msg: fmt.Sprintf("pg_restore failed: %v: %s", waitErr, strings.TrimSpace(stderr.String()))}
	case writeErr != nil:
		// pg_restore finished without reading to the end: the rest must still authenticate.
		if _, err := io.Copy(io.Discard, r); err != nil {
			return &exitError{code: 1, msg: fmt.Sprintf("backup %s failed authentication after pg_restore finished: %v; do not use the restored database, drop it", b.path, err)}
		}
	}
	return nil
}

// pump copies src to dst, telling a failed read (the source is bad) from a failed write (the
// consumer stopped reading).
func pump(dst io.Writer, src io.Reader) (readErr, writeErr error) {
	buf := make([]byte, 64<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return nil, werr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		if err != nil {
			return err, nil
		}
	}
}

// restoreAndCheck restores into an empty database and checks the result: schema version,
// domain invariants, audit hash chain and that the configured KEK (plus extra, the previous
// KEK given with --old-master-key-file) opens the stored data keys.
func restoreAndCheck(ctx context.Context, c *config.Config, bin string, b *backupFile, target string, drill bool, extra []vault.KEK) error {
	tc := *c
	tc.DatabaseURL = target
	d, err := openDB(ctx, &tc, "paymesh-restore")
	if err != nil {
		return fmt.Errorf("target database: %w", err)
	}
	defer d.Close()
	var tables int
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog','information_schema')`).Scan(&tables)
	}); err != nil {
		return err
	}
	if tables > 0 {
		return &exitError{code: 2, msg: fmt.Sprintf("the target database is not empty (%d tables); restore only into an empty database", tables)}
	}
	dsn, env, err := pgEnv(target)
	if err != nil {
		return err
	}
	if err := b.pgRestore(ctx, bin, env, "--no-owner", "--no-privileges", "--enable-row-security", "--exit-on-error", "--single-transaction", "--dbname="+dsn); err != nil {
		return err
	}
	stdout("  ok    restored into %s\n", dbName(target))
	failed := 0
	check := func(name string, err error) {
		if err != nil {
			failed++
			stdout("  FAIL  %s: %v\n", name, err)
			return
		}
		stdout("  ok    %s\n", name)
	}
	applied, _, err := d.MigrationStatus(ctx, migrations.FS)
	if err == nil && (len(applied) == 0 || applied[len(applied)-1].Version != b.m.SchemaVersion) {
		got := ""
		if len(applied) > 0 {
			got = applied[len(applied)-1].Version
		}
		err = fmt.Errorf("schema %s, manifest says %s", got, b.m.SchemaVersion)
	}
	check("schema version matches the manifest", err)
	n, err := checkInvariants(ctx, d)
	if err == nil && n > 0 {
		err = fmt.Errorf("%d invariant(s) violated", n)
	}
	check("domain invariants", err)
	res, err := audit.Verify(ctx, d)
	if err == nil && !res.OK {
		err = fmt.Errorf("broken at seq %d: %s", res.BrokenAt, res.Reason)
	}
	check("audit hash chain", err)
	k, err := buildKEK(&tc)
	var oldWrapped int
	if err == nil {
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = vault.Probe(pctx, k)
		cancel()
		if err != nil {
			err = fmt.Errorf("key-encryption key unusable: %w", err)
		}
	}
	if err == nil {
		err = vault.New(d, k, extra...).CheckDecryptable(ctx)
	}
	if err == nil {
		err = d.System(ctx, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM data_keys WHERE status <> 'destroyed' AND kek_id <> $1)
				+ (SELECT count(*) FROM lookup_keys WHERE status <> 'destroyed' AND kek_id <> $1)
				+ (SELECT count(*) FROM audit_keys WHERE kek_id <> $1)`, k.ID()).Scan(&oldWrapped)
		})
	}
	keyCheck := "the configured master key opens the restored data keys"
	if len(extra) > 0 {
		keyCheck = "the configured master key and --old-master-key-file open the restored data keys"
	}
	check(keyCheck, err)
	if err == nil && oldWrapped > 0 {
		stdout("  note  %d data/lookup/audit key(s) in the restored database are still wrapped by the previous KEK: before running PayMesh on it with only the current master key (%s), run 'paymesh keys rewrap --old-master-key-file <file>' with PAYMESH_DATABASE_URL set to the restored database\n", oldWrapped, k.ID())
	}
	if failed > 0 {
		return &exitError{code: 1, msg: fmt.Sprintf("%d check(s) failed after restore", failed)}
	}
	if drill {
		stdout("restore drill passed: this backup is verified. Drop the scratch database when done.\n")
	}
	return nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func stderrf(format string, a ...any) { fmt.Fprintf(os.Stderr, format, a...) }

func writeJSONFile(p string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, append(b, '\n'), 0o600)
}

func toolVersion(ctx context.Context, bin string) string {
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func audited(ctx context.Context, d *db.DB, action string, details map[string]any) error {
	return d.System(ctx, func(tx db.Tx) error {
		_, err := audit.Write(ctx, tx, audit.Event{ActorType: audit.ActorSystem, ActorID: "paymesh-cli", Action: action, Details: details})
		return err
	})
}
