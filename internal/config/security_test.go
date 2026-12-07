package config

import (
	"encoding/base64"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// production returns valid production settings with the given overrides.
func production(over map[string]string) map[string]string {
	e := valid()
	e["PAYMESH_ENVIRONMENT_MODE"] = "production"
	for k, v := range over {
		e[k] = v
	}
	return e
}

// C-7: a pepper published in the repository's examples is refused in production (anyone could
// compute API key verifiers with it) but still works for the development quick start.
func TestProductionRefusesPublishedPepper(t *testing.T) {
	for _, p := range publishedPeppers {
		_, err := Load(Options{Getenv: envOf(production(map[string]string{"PAYMESH_SECRET_PEPPER": p}))})
		if err == nil || !strings.Contains(err.Error(), "PAYMESH_SECRET_PEPPER: this is an example value published") {
			t.Errorf("production accepted the published pepper %s: %v", p[:8], err)
		}
		dev := production(map[string]string{"PAYMESH_SECRET_PEPPER": p, "PAYMESH_ENVIRONMENT_MODE": "development"})
		c, err := Load(Options{Getenv: envOf(dev)})
		if err != nil {
			t.Fatalf("development must accept the quick-start pepper: %v", err)
		}
		if !PublishedPepper(c.SecretPepper) {
			t.Error("PublishedPepper does not recognise the decoded value")
		}
	}
	// White space around the value (common in env files) does not hide it.
	if _, err := Load(Options{Getenv: envOf(production(map[string]string{"PAYMESH_SECRET_PEPPER": " " + publishedPeppers[0] + "\n"}))}); err == nil {
		t.Error("production accepted the published pepper with surrounding white space")
	}
	if PublishedPepper(make([]byte, 32)) {
		t.Error("an unpublished pepper was reported as published")
	}
}

// C-7 / D-6: the Vault Transit token and every data key travel to PAYMESH_VAULT_ADDR, so
// production refuses plain http except for a loopback Vault Agent listener.
func TestVaultTransitAddressNeedsHTTPS(t *testing.T) {
	vault := func(mode, addr string) map[string]string {
		e := production(map[string]string{"PAYMESH_KEK_PROVIDER": "vault_transit", "PAYMESH_VAULT_ADDR": addr,
			"PAYMESH_VAULT_TRANSIT_KEY": "paymesh", "PAYMESH_VAULT_TOKEN": "hvs.example", "PAYMESH_ENVIRONMENT_MODE": mode})
		delete(e, "PAYMESH_MASTER_KEY_FILE")
		return e
	}
	cases := []struct {
		mode, addr string
		ok         bool
	}{
		{"production", "http://vault.example.com:8200", false},
		{"production", "http://10.0.0.5:8200", false},
		{"production", "vault.example.com:8200", false},
		{"production", "https://vault.example.com:8200", true},
		{"production", "http://127.0.0.1:8100", true},
		{"production", "http://localhost:8100", true},
		{"production", "http://[::1]:8100", true},
		{"development", "http://vault:8200", true},
		{"development", "ftp://vault:8200", false},
	}
	for _, tc := range cases {
		c, err := Load(Options{Getenv: envOf(vault(tc.mode, tc.addr))})
		if tc.ok != (err == nil) {
			t.Errorf("%s %s: err=%v, want ok=%v", tc.mode, tc.addr, err, tc.ok)
			continue
		}
		if err != nil && !strings.Contains(err.Error(), "PAYMESH_VAULT_ADDR") {
			t.Errorf("%s %s: error does not name the variable: %v", tc.mode, tc.addr, err)
		}
		if err == nil {
			plain := strings.HasPrefix(tc.addr, "http://") && !strings.Contains(tc.addr, "127.0.0.1") &&
				!strings.Contains(tc.addr, "localhost") && !strings.Contains(tc.addr, "[::1]")
			if c.VaultAddrPlainHTTP() != plain {
				t.Errorf("%s: VaultAddrPlainHTTP() = %v", tc.addr, c.VaultAddrPlainHTTP())
			}
		}
	}
}

// C-10: a remote database must authenticate the server (sslmode verify-full or verify-ca).
// This is reported, never refused.
func TestDatabaseTLSProblem(t *testing.T) {
	cases := []struct {
		dsn  string
		env  map[string]string
		want string // substring; empty means no problem
	}{
		{"postgres://u:p@db.example.com/paymesh?sslmode=require", nil, "db.example.com uses TLS without verifying"},
		{"postgres://u:p@db.example.com:5432/paymesh?sslmode=disable", nil, "does not require TLS (sslmode=disable)"},
		{"postgres://u:p@db.example.com/paymesh", nil, "sslmode=prefer"},
		{"postgres://u:p@db.example.com/paymesh?sslmode=verify-full", nil, ""},
		{"postgres://u:p@db.example.com/paymesh?sslmode=verify-ca", nil, ""},
		{"postgresql://u@postgres:5432/paymesh?sslmode=disable", nil, "postgres does not require TLS"},
		{"postgres://u@localhost/paymesh?sslmode=disable", nil, ""},
		{"postgres://u@127.0.0.1:5432/paymesh", nil, ""},
		{"postgres://u@[::1]:5432/paymesh", nil, ""},
		{"postgres:///paymesh?host=/var/run/postgresql", nil, ""},
		{"postgres://u@db1:5432,db2:5433/paymesh?sslmode=require", nil, "db1,db2"},
		{"postgres://u@db1:5432,db2:5433/paymesh?sslmode=verify-full", nil, ""},
		{"host=db.example.com user=u sslmode=require", nil, "sslmode=require"},
		{"host='/tmp' dbname=x sslmode=disable", nil, ""},
		{"host=db.example.com  sslmode='verify-full' password='a b\\'c'", nil, ""},
		{"postgres://u@db.example.com/paymesh", map[string]string{"PGSSLMODE": "verify-full"}, ""},
		{"dbname=paymesh", map[string]string{"PGHOST": "db.example.com"}, "db.example.com"},
		{"dbname=paymesh", nil, ""},
		// pgx verifies the chain when a root certificate is given, and sslrootcert=system implies verify-full.
		{"postgres://u@db.example.com/paymesh?sslmode=require&sslrootcert=/etc/paymesh/db-ca.pem", nil, ""},
		{"postgres://u@db.example.com/paymesh?sslrootcert=system", nil, ""},
		{"postgres://u@db.example.com/paymesh?sslmode=require", map[string]string{"PGSSLROOTCERT": "/ca.pem"}, ""},
		{"postgres://u@db.example.com/paymesh?sslmode=prefer&sslrootcert=/ca.pem", nil, "sslmode=prefer"},
	}
	for _, tc := range cases {
		got := databaseTLSProblem(tc.dsn, envOf(tc.env))
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.dsn, got, tc.want)
		}
		if strings.Contains(got, ":p@") {
			t.Errorf("%s: the problem text contains the password", tc.dsn)
		}
	}
	// Production refuses an unverified remote connection unless the operator opts out; the
	// problem is recorded either way (doctor reports it). Commands that only need the database
	// (migrate, doctor) still load.
	e := valid()
	e["PAYMESH_DATABASE_URL"] = "postgres://u:p@db.example.com/paymesh?sslmode=require"
	if _, err := Load(Options{Getenv: envOf(e)}); err == nil || !strings.Contains(err.Error(), "PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS=false") {
		t.Fatalf("production accepted an unverified database connection: %v", err)
	} else if strings.Contains(err.Error(), ":p@") {
		t.Fatal("the refusal shows the database password")
	}
	if c, err := Load(Options{Getenv: envOf(e), RequireDatabaseOnly: true}); err != nil || c.DatabaseTLSProblem == "" {
		t.Fatalf("database-only load: %v", err)
	}
	e["PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS"] = "false"
	c, err := Load(Options{Getenv: envOf(e)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.DatabaseTLSProblem, "verify-full") || c.DatabaseRequireVerifiedTLS {
		t.Fatalf("Load did not record the problem: %q", c.DatabaseTLSProblem)
	}
	// Development warns only.
	dev := valid()
	dev["PAYMESH_ENVIRONMENT_MODE"] = "development"
	dev["PAYMESH_DATABASE_URL"] = e["PAYMESH_DATABASE_URL"]
	if c, err := Load(Options{Getenv: envOf(dev)}); err != nil || c.DatabaseRequireVerifiedTLS || c.DatabaseTLSProblem == "" {
		t.Fatalf("development: %v", err)
	}
}

// C-6: /metrics can be protected with a bearer token from the configuration.
func TestMetricsToken(t *testing.T) {
	c, err := Load(Options{Getenv: envOf(valid())})
	if err != nil || c.MetricsToken != "" || c.Redacted()["METRICS_TOKEN"] != "[not set]" {
		t.Fatalf("default: %v %q", err, c.MetricsToken)
	}
	tok := "0123456789abcdef0123456789abcdef"
	c, err = Load(Options{Getenv: envOf(production(map[string]string{"PAYMESH_METRICS_TOKEN": " " + tok + "\n"}))})
	if err != nil {
		t.Fatal(err)
	}
	if c.MetricsToken != tok {
		t.Fatalf("token %q", c.MetricsToken)
	}
	for k, v := range c.Redacted() {
		if strings.Contains(v, tok) {
			t.Fatalf("Redacted()[%s] shows the metrics token", k)
		}
	}
	if _, err := Load(Options{Getenv: envOf(production(map[string]string{"PAYMESH_METRICS_TOKEN": "short"}))}); err == nil ||
		!strings.Contains(err.Error(), "PAYMESH_METRICS_TOKEN") {
		t.Fatalf("short token: %v", err)
	}
}

// Every pepper value written in the repository's examples (Compose, Helm, docs, scripts, the
// README) must be on the published-pepper deny list, so production can never run with one.
func TestPublishedPeppersAreDenied(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// PAYMESH_SECRET_PEPPER=..., secretPepper: ..., secret-pepper: ... followed by base64.
	re := regexp.MustCompile(`(?i)(?:secret[_-]?pepper)["']?\s*[:=]\s*["']?([A-Za-z0-9+/]{40,}={0,2})`)
	texts := map[string]bool{".md": true, ".yaml": true, ".yml": true, ".example": true, ".sh": true, ".service": true,
		".env": true, ".toml": true, ".html": true, ".txt": true, ".conf": true, "": true}
	found := 0
	for _, dir := range []string{"deploy", "docs", "scripts", "README.md", "Makefile", ".github", "web/dashboard/help.html", "web/dashboard/guide"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				if d.Name() == "node_modules" || d.Name() == "dist" {
					return filepath.SkipDir
				}
				return nil
			}
			if !texts[filepath.Ext(path)] {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, m := range re.FindAllSubmatch(b, -1) {
				v, err := base64.StdEncoding.DecodeString(string(m[1]))
				if err != nil || len(v) < 32 {
					continue // not a usable pepper; the loader rejects it anyway
				}
				found++
				if !PublishedPepper(v) {
					rel, _ := filepath.Rel(root, path)
					t.Errorf("%s publishes the pepper %s...: add it to publishedPeppers (internal/config/security.go)", rel, m[1][:8])
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found < len(publishedPeppers) {
		t.Fatalf("found %d example peppers, expected at least %d: the scan pattern is out of date", found, len(publishedPeppers))
	}
}
