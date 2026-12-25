package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/backupcrypt"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/vault"
)

// backupFixture is a directory with a master key file and helpers to write archives the way
// `paymesh backup create` (v2) and earlier versions (v1) did, without PostgreSQL.
type backupFixture struct {
	t       *testing.T
	dir     string
	keyFile string
	kek     *vault.LocalKEK
	cfg     *config.Config
}

func newBackupFixture(t *testing.T) *backupFixture {
	t.Helper()
	dir := t.TempDir()
	f := &backupFixture{t: t, dir: dir}
	f.keyFile, f.kek = writeKeyFile(t, dir, "master.key")
	f.cfg = &config.Config{KEKProvider: "file", MasterKeyFile: f.keyFile}
	return f
}

func writeKeyFile(t *testing.T, dir, name string) (string, *vault.LocalKEK) {
	t.Helper()
	raw, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, raw, 0o400); err != nil {
		t.Fatal(err)
	}
	k, err := vault.NewLocalKEK(raw)
	if err != nil {
		t.Fatal(err)
	}
	return p, k
}

// plainArchive is stand-in pg_dump output: the custom-format magic and enough data for several
// chunks, so pipes fill up.
func plainArchive(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	copy(b, pgDumpMagic)
	return b
}

func (f *backupFixture) writeManifest(path, format string, file []byte) {
	f.t.Helper()
	sum := sha256.Sum256(file)
	m := backupManifest{Format: format, CreatedAt: time.Now().UTC(), SchemaVersion: "0007", SHA256: hex.EncodeToString(sum[:]),
		SizeBytes: int64(len(file)), KEKID: f.kek.ID()}
	if format == backupFormat {
		m.Encryption = backupcrypt.Algorithm
	}
	if err := writeJSONFile(manifestPath(path), m); err != nil {
		f.t.Fatal(err)
	}
}

// encrypted writes an encrypted backup of plain under kek and its manifest.
func (f *backupFixture) encrypted(name string, kek vault.KEK, plain []byte) string {
	f.t.Helper()
	var out bytes.Buffer
	w, err := backupcrypt.NewWriter(context.Background(), &out, kek, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := w.Write(plain); err != nil {
		f.t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		f.t.Fatal(err)
	}
	p := filepath.Join(f.dir, name)
	if err := os.WriteFile(p, out.Bytes(), 0o600); err != nil {
		f.t.Fatal(err)
	}
	f.writeManifest(p, backupFormat, out.Bytes())
	return p
}

func exitMsg(err error) string {
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.msg
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

// The file header decides the format and the key; the manifest is only cross-checked.
func TestBackupOpenAndUnlock(t *testing.T) {
	f := newBackupFixture(t)
	ctx := context.Background()
	plain := plainArchive(300 << 10)
	path := f.encrypted("v2.dump", f.kek, plain)

	b, err := openBackup(path, false)
	if err != nil || !b.encrypted() || b.hdr.KEKID != f.kek.ID() {
		t.Fatalf("open: %v", err)
	}
	if _, err := b.unlock(ctx, f.cfg, ""); err != nil {
		t.Fatalf("unlock with the configured key: %v", err)
	}
	var got bytes.Buffer
	if err := b.scan(&got); err != nil || !bytes.Equal(got.Bytes(), plain) {
		t.Fatalf("scan: %v (%d bytes)", err, got.Len())
	}

	t.Run("KEK changed since the backup", func(t *testing.T) {
		newFile, newKEK := writeKeyFile(t, t.TempDir(), "new.key")
		cfg := &config.Config{KEKProvider: "file", MasterKeyFile: newFile}
		b, _ := openBackup(path, false)
		_, err := b.unlock(ctx, cfg, "")
		msg := exitMsg(err)
		if err == nil || !strings.Contains(msg, f.kek.ID()) || !strings.Contains(msg, newKEK.ID()) || !strings.Contains(msg, "--old-master-key-file") {
			t.Fatalf("unlock with only the new key: %v", err)
		}
		extra, err := b.unlock(ctx, cfg, f.keyFile)
		if err != nil || len(extra) != 1 || extra[0].ID() != f.kek.ID() {
			t.Fatalf("unlock with --old-master-key-file: %v", err)
		}
		if err := b.scan(io.Discard); err != nil {
			t.Fatal(err)
		}
		if _, err := b.unlock(ctx, cfg, filepath.Join(t.TempDir(), "missing.key")); err == nil {
			t.Fatal("missing old key file accepted")
		}
	})

	t.Run("manifest does not match the file", func(t *testing.T) {
		p := f.encrypted("mismatch.dump", f.kek, plain)
		f.writeManifest(p, backupFormat, []byte("another file"))
		b, _ := openBackup(p, false)
		if _, err := b.unlock(ctx, f.cfg, ""); err != nil {
			t.Fatal(err)
		}
		if err := b.scan(io.Discard); !strings.Contains(exitMsg(err), "corrupt or was modified") {
			t.Fatalf("scan: %v", err)
		}
	})

	t.Run("modified chunk with a matching manifest", func(t *testing.T) {
		p := f.encrypted("tampered.dump", f.kek, plain)
		raw, _ := os.ReadFile(p)
		raw[len(raw)/2] ^= 1
		_ = os.WriteFile(p, raw, 0o600)
		f.writeManifest(p, backupFormat, raw) // an attacker can rewrite the manifest too
		b, _ := openBackup(p, false)
		if _, err := b.unlock(ctx, f.cfg, ""); err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		err := b.scan(&got)
		if !strings.Contains(exitMsg(err), "failed authentication") {
			t.Fatalf("scan: %v", err)
		}
		if got.Len() >= len(raw)/2 {
			t.Fatalf("%d plaintext bytes released past the modified chunk", got.Len())
		}
	})

	t.Run("modified header", func(t *testing.T) {
		p := f.encrypted("header.dump", f.kek, plain)
		raw, _ := os.ReadFile(p)
		raw[20] ^= 1 // salt
		_ = os.WriteFile(p, raw, 0o600)
		b, err := openBackup(p, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.unlock(ctx, f.cfg, ""); !strings.Contains(exitMsg(err), "header failed authentication") {
			t.Fatalf("unlock: %v", err)
		}
	})
}

// paymesh-backup/1 archives (plain pg_dump files) stay readable, with a warning; an encrypted
// backup replaced by a plain file is refused.
func TestBackupLegacyFormat(t *testing.T) {
	f := newBackupFixture(t)
	plain := plainArchive(100 << 10)
	p := filepath.Join(f.dir, "v1.dump")
	if err := os.WriteFile(p, plain, 0o600); err != nil {
		t.Fatal(err)
	}
	f.writeManifest(p, backupFormatV1, plain)
	// A restore takes it only when the operator says so: nothing proves it is unmodified.
	if _, err := openBackup(p, false); !strings.Contains(exitMsg(err), "--allow-unencrypted-legacy") {
		t.Fatalf("v1 without the flag: %v", err)
	}
	// The restore drill of verify restores it too: the same flag is needed.
	scratch := []string{"--scratch-database-url", "postgres://localhost:1/paymesh_none", "--pg-restore", filepath.Join(f.dir, "no-pg-restore")}
	if err := backupVerify(context.Background(), append(scratch, p)); !strings.Contains(exitMsg(err), "--allow-unencrypted-legacy") {
		t.Fatalf("verify --scratch-database-url of v1 without the flag: %v", err)
	}
	if err := backupVerify(context.Background(), append(scratch, "--allow-unencrypted-legacy", p)); err == nil || strings.Contains(exitMsg(err), "UNENCRYPTED") {
		t.Fatalf("verify --scratch-database-url --allow-unencrypted-legacy of v1: %v", err)
	}
	b, err := openBackup(p, true)
	if err != nil || b.encrypted() {
		t.Fatalf("open v1: %v", err)
	}
	if _, err := b.unlock(context.Background(), f.cfg, ""); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := b.scan(&got); err != nil || !bytes.Equal(got.Bytes(), plain) {
		t.Fatalf("scan v1: %v", err)
	}
	plain[100] ^= 1
	_ = os.WriteFile(p, plain, 0o600)
	if err := b.scan(io.Discard); !strings.Contains(exitMsg(err), "corrupt or was modified") {
		t.Fatalf("modified v1 archive: %v", err)
	}

	f.writeManifest(p, backupFormat, plain)
	if _, err := openBackup(p, true); !strings.Contains(exitMsg(err), "UNENCRYPTED") {
		t.Fatalf("plain file with a v2 manifest: %v", err)
	}
	junk := filepath.Join(f.dir, "junk.dump")
	_ = os.WriteFile(junk, []byte("not a backup at all"), 0o600)
	f.writeManifest(junk, backupFormatV1, []byte("x"))
	if _, err := openBackup(junk, true); !strings.Contains(exitMsg(err), "not a PayMesh backup") {
		t.Fatalf("junk: %v", err)
	}
	if _, err := openBackup(filepath.Join(f.dir, "absent.dump"), true); err == nil {
		t.Fatal("missing manifest accepted")
	}
}

// fakePGRestore writes a shell script standing in for pg_restore: it stores its stdin in $OUT
// (or its first $HEAD bytes) and then marks completion, as pg_restore commits at the end.
func fakePGRestore(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in for pg_restore")
	}
	p := filepath.Join(t.TempDir(), "pg_restore")
	script := "#!/bin/sh\nif [ -n \"$HEAD\" ]; then head -c \"$HEAD\" > \"$OUT\"; else cat > \"$OUT\"; fi && touch \"$OUT.committed\"\n"
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// The decrypted archive is streamed into pg_restore's stdin; a consumer that stops early still
// has the rest authenticated; a chunk that fails authentication mid-restore kills pg_restore
// before it sees the end of its input (so it never commits).
func TestBackupPGRestoreStream(t *testing.T) {
	f := newBackupFixture(t)
	ctx := context.Background()
	bin := fakePGRestore(t)
	plain := plainArchive(1<<20 + 12345)
	open := func(name string) *backupFile {
		t.Helper()
		b, err := openBackup(f.encrypted(name, f.kek, plain), false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.unlock(ctx, f.cfg, ""); err != nil {
			t.Fatal(err)
		}
		return b
	}
	out := filepath.Join(t.TempDir(), "stdin")
	env := func(extra ...string) []string {
		return append(os.Environ(), append([]string{"OUT=" + out}, extra...)...)
	}

	b := open("stream.dump")
	if err := b.pgRestore(ctx, bin, env("HEAD="), "--single-transaction"); err != nil {
		t.Fatalf("pg_restore: %v", err)
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, plain) {
		t.Fatalf("pg_restore stdin: %d bytes, want the %d-byte archive", len(got), len(plain))
	}

	if err := b.pgRestore(ctx, bin, env("HEAD=10"), "--list"); err != nil {
		t.Fatalf("consumer reading only the start: %v", err)
	}

	_ = os.Remove(out + ".committed")
	b = open("changed.dump")
	raw, _ := os.ReadFile(b.path)
	raw[len(raw)-100] ^= 1 // changed after the checks: the final chunk no longer authenticates
	_ = os.WriteFile(b.path, raw, 0o600)
	err := b.pgRestore(ctx, bin, env("HEAD="), "--single-transaction")
	if !strings.Contains(exitMsg(err), "failed authentication during the restore") {
		t.Fatalf("pg_restore of a changed file: %v", err)
	}
	if _, err := os.Stat(out + ".committed"); err == nil {
		t.Fatal("pg_restore ran to completion although the input failed authentication")
	}
	if got, _ := os.ReadFile(out); len(got) > len(plain)/backupcrypt.DefaultChunkSize*backupcrypt.DefaultChunkSize {
		t.Fatalf("pg_restore received %d bytes, including the unauthenticated final chunk", len(got))
	}
}
