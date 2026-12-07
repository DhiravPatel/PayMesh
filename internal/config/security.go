package config

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// publishedPeppers are the example PAYMESH_SECRET_PEPPER values published in this repository.
// Anyone can compute API key verifiers and lookup hashes with them, so production refuses them
// and `paymesh doctor` warns about them in development. TestPublishedPeppersAreDenied keeps the
// list in step with the examples in deploy/, docs/, scripts/ and the README.
var publishedPeppers = []string{
	"ZGV2LW9ubHktcGVwcGVyLWRvLW5vdC11c2UtaW4tcHJvZA==", // deploy/compose/.env.example (sandbox quick start)
	"Y2ktb25seS1wZXBwZXItbm90LWZvci1wcm9kdWN0aW9uIQ==", // deploy/helm/paymesh/ci/test-values.yaml
}

// PublishedPepper reports whether pepper is one of the example values published in this
// repository (compared after base64 decoding, so padding or line-break variants match too).
func PublishedPepper(pepper []byte) bool {
	for _, p := range publishedPeppers {
		if b, err := base64.StdEncoding.DecodeString(p); err == nil && bytes.Equal(b, pepper) {
			return true
		}
	}
	return false
}

// vaultAddrProblem checks PAYMESH_VAULT_ADDR. The Transit client sends the Vault token on every
// call and each data key in clear on wrap (09 §9.1), so production needs https; plain http is
// accepted only for a loopback listener (a Vault Agent on the same host or pod).
func vaultAddrProblem(addr string, production bool) string {
	u, err := url.Parse(addr)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Sprintf("PAYMESH_VAULT_ADDR: must be an absolute http(s) URL, got %q", addr)
	}
	if u.Scheme == "http" && production && !isLocalHost(u.Hostname()) {
		return "PAYMESH_VAULT_ADDR: https is required in production (http only for a loopback Vault Agent listener): " +
			"the Vault token and every data key would cross the network unencrypted"
	}
	return ""
}

// VaultAddrPlainHTTP reports whether the Vault Transit address is plain http to a host other
// than loopback (accepted in development only; `paymesh doctor` warns about it).
func (c *Config) VaultAddrPlainHTTP() bool {
	return c.KEKProvider == "vault_transit" && vaultAddrProblem(c.VaultAddr, true) != ""
}

// databaseTLSProblem explains why the connection to PostgreSQL does not authenticate the server
// (C-10): a host other than loopback or a Unix socket with an sslmode below verify-ca. Without
// certificate verification an attacker on the network path can impersonate the database and
// read every credential and query. Empty when there is nothing to report. getenv supplies the
// libpq defaults pgx honours (PGHOST, PGSSLMODE, PGSSLROOTCERT).
func databaseTLSProblem(dsn string, getenv func(string) string) string {
	hosts, mode, rootcert := dsnTLSSettings(dsn)
	if getenv != nil {
		if len(hosts) == 0 {
			hosts = splitHosts(getenv("PGHOST"))
		}
		if mode == "" {
			mode = getenv("PGSSLMODE")
		}
		if rootcert == "" {
			rootcert = getenv("PGSSLROOTCERT")
		}
	}
	switch {
	case rootcert == "system":
		mode = "verify-full" // pgx verifies against the system roots whatever sslmode says
	case mode == "":
		mode = "prefer" // the libpq and pgx default
	case rootcert != "" && mode == "require":
		mode = "verify-ca" // pgx and libpq verify the chain when a root certificate is given
	}
	var remote []string
	for _, h := range hosts {
		if !strings.HasPrefix(h, "/") && !isLocalHost(h) {
			remote = append(remote, h)
		}
	}
	if len(remote) == 0 || mode == "verify-full" || mode == "verify-ca" {
		return ""
	}
	what := "does not require TLS"
	if mode == "require" {
		what = "uses TLS without verifying the server certificate"
	}
	return fmt.Sprintf("the database connection to %s %s (sslmode=%s): use sslmode=verify-full with sslrootcert set to the CA "+
		"that signed the PostgreSQL server certificate", strings.Join(remote, ","), what, mode)
}

// dsnTLSSettings reads the host list, sslmode and sslrootcert of a URL or keyword/value
// connection string.
func dsnTLSSettings(dsn string) (hosts []string, sslmode, sslrootcert string) {
	dsn = strings.TrimSpace(dsn)
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return nil, "", ""
		}
		q := u.Query()
		h := u.Host
		if q.Get("host") != "" {
			h = q.Get("host")
		}
		return splitHosts(h), q.Get("sslmode"), q.Get("sslrootcert")
	}
	kv := keywordValues(dsn)
	return splitHosts(kv["host"]), kv["sslmode"], kv["sslrootcert"]
}

// splitHosts splits a libpq host list ("db1:5432,db2" or "/run/postgresql") and drops ports.
func splitHosts(s string) []string {
	var out []string
	for _, h := range strings.Split(s, ",") {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		if !strings.HasPrefix(h, "/") {
			if host, _, err := net.SplitHostPort(h); err == nil {
				h = host
			}
			h = strings.Trim(h, "[]")
		}
		out = append(out, h)
	}
	return out
}

// keywordValues parses a libpq keyword/value string: key=value pairs separated by white space,
// values optionally in single quotes with backslash escapes.
func keywordValues(s string) map[string]string {
	out := map[string]string{}
	for i := 0; i < len(s); {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n') {
			i++
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq < 0 {
			break
		}
		key := strings.TrimSpace(s[i : i+eq])
		i += eq + 1
		for i < len(s) && s[i] == ' ' {
			i++
		}
		var v strings.Builder
		if i < len(s) && s[i] == '\'' {
			for i++; i < len(s) && s[i] != '\''; i++ {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				v.WriteByte(s[i])
			}
			i++ // closing quote
		} else {
			for ; i < len(s) && s[i] != ' ' && s[i] != '\t' && s[i] != '\n'; i++ {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				v.WriteByte(s[i])
			}
		}
		out[key] = v.String()
	}
	return out
}
