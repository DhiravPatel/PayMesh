package config

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

// PAYMESH_SECRET_PEPPER_PREVIOUS is only accepted during a rotation: next to a current pepper,
// different from it and of full length.
func TestSecretPepperPrevious(t *testing.T) {
	b64 := func(b byte, n int) string { return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, n)) }
	load := func(current, previous string) (*Config, error) {
		e := valid()
		e["PAYMESH_ENVIRONMENT_MODE"] = "development"
		e["PAYMESH_SECRET_PEPPER"] = current
		e["PAYMESH_SECRET_PEPPER_PREVIOUS"] = previous
		return Load(Options{Getenv: envOf(e)})
	}
	for name, tc := range map[string]struct{ current, previous, want string }{
		"no current pepper": {"", b64(2, 32), "PAYMESH_SECRET_PEPPER_PREVIOUS needs PAYMESH_SECRET_PEPPER"},
		"same as current":   {b64(1, 32), " " + b64(1, 32) + "\n", "must differ from PAYMESH_SECRET_PEPPER"},
		"too short":         {b64(1, 32), b64(2, 31), "must be base64 of at least 32 bytes"},
		"not base64":        {b64(1, 32), "not-base64!", "must be base64 of at least 32 bytes"},
	} {
		if _, err := load(tc.current, tc.previous); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	c, err := load(b64(1, 32), b64(2, 32))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(c.SecretPepperPrevious, bytes.Repeat([]byte{2}, 32)) || c.Redacted()["SECRET_PEPPER_PREVIOUS"] != "[set]" {
		t.Fatalf("previous pepper not loaded or not redacted: %q", c.Redacted()["SECRET_PEPPER_PREVIOUS"])
	}
	if c, err := load(b64(1, 32), ""); err != nil || c.SecretPepperPrevious != nil {
		t.Fatalf("without a previous pepper: %v", err)
	}
}

// `paymesh doctor` loads a production configuration with an unverified remote database
// connection and reports it as a failed check instead of stopping at the configuration.
func TestReportDatabaseTLS(t *testing.T) {
	e := valid()
	e["PAYMESH_DATABASE_URL"] = "postgres://u:p@db.example.com/paymesh?sslmode=require"
	c, err := Load(Options{Getenv: envOf(e), ReportDatabaseTLS: true})
	if err != nil || c.DatabaseTLSProblem == "" || !c.DatabaseRequireVerifiedTLS {
		t.Fatalf("doctor load: %v", err)
	}
	if _, err := Load(Options{Getenv: envOf(e)}); err == nil {
		t.Fatal("serve accepted the same configuration")
	}
}
