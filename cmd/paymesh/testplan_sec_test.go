package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// TestSEC005Helper runs `paymesh <args>` in a child process (the test binary re-executed),
// so the exit code and stderr of the real entry point can be observed.
func TestSEC005Helper(t *testing.T) {
	if os.Getenv("PAYMESH_SEC005_HELPER") != "1" {
		t.Skip("helper process only")
	}
	os.Exit(run(strings.Fields(os.Getenv("PAYMESH_SEC005_ARGS"))))
}

// runPaymesh runs the CLI in a child process with exactly the given PAYMESH_* environment.
func runPaymesh(t *testing.T, args string, env map[string]string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSEC005Helper$")
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PAYMESH_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "PAYMESH_SEC005_HELPER=1", "PAYMESH_SEC005_ARGS="+args)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("paymesh %s did not exit (it started without a usable master key?): %s", args, stderr.String())
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), stderr.String()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, stderr.String()
}

// TST-SEC-005: a missing (or unusable) master key at startup makes the process exit non-zero
// with a clear message naming the problem; it never starts serving.
func TestMissingMasterKeyExitsNonZero(t *testing.T) {
	base := map[string]string{
		"PAYMESH_ENVIRONMENT_MODE": "development",
		"PAYMESH_DATABASE_URL":     "postgres://paymesh@127.0.0.1:1/paymesh?sslmode=disable",
		"PAYMESH_HTTP_ADDR":        "127.0.0.1:0",
		"PAYMESH_PUBLIC_BASE_URL":  "http://localhost:8080",
	}
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			if v == "" {
				delete(m, k)
				continue
			}
			m[k] = v
		}
		return m
	}

	// Configuration-level: no key configured at all (checked before anything connects).
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"file provider without a key file": {with(map[string]string{"PAYMESH_KEK_PROVIDER": "file"}), "PAYMESH_MASTER_KEY_FILE is required"},
		"default provider without a key":   {with(nil), "PAYMESH_MASTER_KEY_FILE is required"},
		"env provider without a key":       {with(map[string]string{"PAYMESH_KEK_PROVIDER": "env"}), "PAYMESH_MASTER_KEY: must be base64 of exactly 32 bytes"},
	} {
		for _, mode := range []string{"serve api", "serve worker"} {
			code, out := runPaymesh(t, mode, tc.env)
			if code == 0 || !strings.Contains(out, tc.want) || !strings.Contains(out, "invalid configuration") {
				t.Fatalf("%s (%s): exit %d, output %q", name, mode, code, out)
			}
		}
	}

	// Key file configured but missing or unsafe: fails when the vault opens, against a real
	// (migrated) database, before the server listens.
	d := testdb.New(t)
	dbURL := d.Pool.Config().ConnString()
	dir := t.TempDir()
	loose := filepath.Join(dir, "loose.key")
	k, _ := vault.GenerateKey()
	if err := os.WriteFile(loose, k, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o644); err != nil { // umask-proof
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		file string
		want []string
	}{
		"key file missing":        {filepath.Join(dir, "missing.key"), []string{"master key", "missing.key", "no such file"}},
		"key file world-readable": {loose, []string{"master key", "chmod 0400"}},
	} {
		code, out := runPaymesh(t, "serve api", with(map[string]string{"PAYMESH_DATABASE_URL": dbURL, "PAYMESH_KEK_PROVIDER": "file",
			"PAYMESH_MASTER_KEY_FILE": tc.file}))
		if code == 0 {
			t.Fatalf("%s: exit 0: %s", name, out)
		}
		for _, w := range tc.want {
			if !strings.Contains(out, w) {
				t.Fatalf("%s: output lacks %q: %s", name, w, out)
			}
		}
		if strings.Contains(out, "starting PayMesh") {
			t.Fatalf("%s: server started: %s", name, out)
		}
	}
}
