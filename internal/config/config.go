// Package config loads PayMesh configuration from environment variables and an optional
// paymesh.yaml (spec 15 §15.3, docs/reference/configuration.md). Environment overrides file.
// Startup fails closed on invalid configuration.
package config

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the effective configuration.
type Config struct {
	Mode            string // api | worker | all
	EnvironmentMode string // development | production
	HTTPAddr        string
	PublicBaseURL   *url.URL
	DataDir         string
	LogLevel        string
	Telemetry       bool
	LicenseFile     string

	DatabaseURL      string
	DatabaseMaxConns int32
	// DatabaseTLSProblem is non-empty when the connection to a remote PostgreSQL does not verify
	// the server certificate (sslmode below verify-ca).
	DatabaseTLSProblem string
	// DatabaseRequireVerifiedTLS refuses to start with such a connection (ASVS V9.2.1/V9.2.3).
	// Default true in production, false in development; turn it off only for a private network
	// the operator trusts (PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS=false).
	DatabaseRequireVerifiedTLS bool
	// DatabaseRequireRestrictedRole refuses to serve with a database role that is a superuser or
	// has BYPASSRLS: tenant isolation and the append-only audit tables would not bind it
	// (PAYMESH_DATABASE_REQUIRE_RESTRICTED_ROLE; default true in production).
	DatabaseRequireRestrictedRole bool
	// ClamAVAddr is the clamd daemon that scans uploads (PAYMESH_CLAMAV_ADDR): host:port or
	// unix:/path/to/socket. Empty: uploads are not scanned.
	ClamAVAddr string
	// PluginsFile lists the out-of-process adapter plugins (PAYMESH_PLUGINS_FILE,
	// docs/guides/plugins.md). Empty: no plugins.
	PluginsFile string
	// PluginDir is where the private directory of launched plugins' sockets is made
	// (PAYMESH_PLUGIN_DIR; default the system's temporary directory).
	PluginDir string

	KEKProvider     string
	MasterKeyFile   string
	MasterKey       []byte // env provider (decoded)
	VaultAddr       string
	VaultTransitKey string
	VaultToken      string
	SecretPepper    []byte
	// SecretPepperPrevious is the pepper being rotated away from (PAYMESH_SECRET_PEPPER_PREVIOUS):
	// values it keyed (API key verifiers, password hashes, page tokens, blocklist hashes) are
	// still accepted and rewritten under SecretPepper when used.
	SecretPepperPrevious []byte

	SessionSecureCookie bool
	// WebAuthnRPID is the relying-party id of security keys (PAYMESH_WEBAUTHN_RP_ID; default the
	// host of PAYMESH_PUBLIC_BASE_URL). Empty when that host is an IP address, which browsers do
	// not accept as an RP id: security keys are then unavailable.
	WebAuthnRPID string

	// Email delivery (notifications, password reset, invitations). EmailTransport is "off",
	// "smtp" or "file" (development only: one .eml file per message in EmailFileDir).
	EmailTransport string
	EmailFrom      string
	EmailFileDir   string
	SMTPAddr       string // host:port
	SMTPUsername   string
	SMTPPassword   string
	// SMTPTLS is "starttls" (required STARTTLS), "implicit" (TLS from the first byte, port 465)
	// or "none" (loopback relays only).
	SMTPTLS string
	// SessionIdleTimeout ends a dashboard session unused for this long; SessionMaxAge ends any
	// session this long after sign-in (ASVS V3.3.2).
	SessionIdleTimeout time.Duration
	SessionMaxAge      time.Duration
	// PasswordBreachCheck is "off" or "hibp": new dashboard passwords are looked up in the Have I
	// Been Pwned range API (k-anonymity) and refused when found (ASVS V2.1.7).
	PasswordBreachCheck string

	RedisURL    string
	RabbitMQURL string

	WorkerConcurrency           int
	WebhookMaxAttempts          int
	WebhookAllowPrivateNetworks bool

	IdempotencyRetention    time.Duration
	InboundPayloadRetention time.Duration

	SandboxEnabled bool

	// RateLimitStore is where API and sign-in rate-limit buckets live: "memory" (per process) or
	// "postgres" (shared by every API replica).
	RateLimitStore string
	// RateLimitWrite and RateLimitRead are the per-tenant, per-environment API limits (04 §4.1.5,
	// "self-hosted operators configure limits"): sustained requests per second and burst.
	RateLimitWrite, RateLimitRead RateLimit

	TrustedProxies []netip.Prefix
	OTLPEndpoint   string
	// MetricsToken, when set, is the bearer token /metrics requires (scrapers send
	// "Authorization: Bearer <token>").
	MetricsToken string

	// HeartbeatURL is pinged by the worker while it works (PAYMESH_HEARTBEAT_URL), so a
	// monitoring service outside PayMesh alerts when the pings stop. It usually holds a secret
	// token and is never logged. HeartbeatFailURL, when set, is pinged instead while a check
	// fails (PAYMESH_HEARTBEAT_FAIL_URL); without it the worker just stays silent.
	HeartbeatURL     string
	HeartbeatFailURL string
	// HeartbeatInterval is how often it pings (PAYMESH_HEARTBEAT_INTERVAL, 30s to 1h, default 1m).
	HeartbeatInterval time.Duration
	// HeartbeatMaxLag is how old the oldest waiting outbox event or due job may be before the
	// worker counts as stuck (PAYMESH_HEARTBEAT_MAX_LAG, 1m to 1h, default 5m).
	HeartbeatMaxLag time.Duration

	// Source records where each key was read from (env, file, default) for `paymesh doctor`.
	Source map[string]string
}

// Development reports development mode.
func (c *Config) Development() bool { return c.EnvironmentMode == "development" }

// BaseURL returns the public base URL without trailing slash.
func (c *Config) BaseURL() string { return strings.TrimRight(c.PublicBaseURL.String(), "/") }

// RunsAPI / RunsWorker report the process roles.
func (c *Config) RunsAPI() bool    { return c.Mode == "api" || c.Mode == "all" }
func (c *Config) RunsWorker() bool { return c.Mode == "worker" || c.Mode == "all" }

// Options control loading.
type Options struct {
	// File is the YAML path. Empty: PAYMESH_CONFIG_FILE, then ./paymesh.yaml and
	// /etc/paymesh/paymesh.yaml if present.
	File string
	// Getenv overrides os.Getenv (tests).
	Getenv func(string) string
	// RequireDatabaseOnly relaxes validation for commands that only need the database
	// (migrate, doctor partial checks).
	RequireDatabaseOnly bool
	// ReportDatabaseTLS keeps DatabaseTLSProblem for the caller to report instead of refusing to
	// load when verified TLS is required (doctor, which then still runs its other checks).
	ReportDatabaseTLS bool
	// Defaults are values by name without the PAYMESH_ prefix, used when neither the
	// environment nor the file sets them.
	Defaults map[string]string
	// Local fills in what a sandbox on a developer's machine needs when it is not set: the public
	// base URL http://localhost:<port of PAYMESH_HTTP_ADDR>, and the master key file and data
	// directory under ~/.paymesh (the same wherever the command is started).
	Local bool
}

type loader struct {
	env    func(string) string
	file   map[string]string
	preset map[string]string
	source map[string]string
	errs   []string
}

// RateLimit is a token bucket in whole requests: RPS sustained per second, Burst capacity.
type RateLimit struct{ RPS, Burst int }

func (l *loader) get(name, def string) string {
	if v := l.env("PAYMESH_" + name); v != "" {
		l.source[name] = "env"
		return v
	}
	if v, ok := l.file[strings.ToLower(name)]; ok && v != "" {
		l.source[name] = "file"
		return v
	}
	l.source[name] = "default"
	if v := l.preset[name]; v != "" {
		return v
	}
	return def
}

func (l *loader) fail(format string, a ...any) { l.errs = append(l.errs, fmt.Sprintf(format, a...)) }

func (l *loader) boolean(name string, def bool) bool {
	v := l.get(name, strconv.FormatBool(def))
	b, err := strconv.ParseBool(v)
	if err != nil {
		l.fail("PAYMESH_%s: must be true or false, got %q", name, v)
	}
	return b
}

func (l *loader) integer(name string, def, lo, hi int) int {
	v := l.get(name, strconv.Itoa(def))
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		l.fail("PAYMESH_%s: must be an integer in [%d, %d], got %q", name, lo, hi, v)
		return def
	}
	return n
}

func (l *loader) duration(name string, def time.Duration) time.Duration {
	v := l.get(name, def.String())
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		l.fail("PAYMESH_%s: invalid duration %q", name, v)
		return def
	}
	return d
}

// Load reads and validates configuration.
func Load(o Options) (*Config, error) {
	getenv := o.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	l := &loader{env: getenv, file: map[string]string{}, source: map[string]string{}, preset: map[string]string{}}
	maps.Copy(l.preset, o.Defaults)
	path := o.File
	if path == "" {
		path = getenv("PAYMESH_CONFIG_FILE")
	}
	explicit := path != ""
	if path == "" {
		for _, p := range []string{"paymesh.yaml", "/etc/paymesh/paymesh.yaml"} {
			if _, err := os.Stat(p); err == nil {
				path = p
				break
			}
		}
	}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			if explicit || !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("config file %s: %w", path, err)
			}
		} else {
			var raw map[string]any
			if err := yaml.Unmarshal(b, &raw); err != nil {
				return nil, fmt.Errorf("config file %s: %w", path, err)
			}
			for k, v := range raw {
				key := strings.ToLower(strings.TrimPrefix(strings.ToUpper(k), "PAYMESH_"))
				switch t := v.(type) {
				case []any:
					parts := make([]string, len(t))
					for i, p := range t {
						parts[i] = fmt.Sprint(p)
					}
					l.file[key] = strings.Join(parts, ",")
				case nil:
				default:
					l.file[key] = fmt.Sprint(t)
				}
			}
		}
	}

	if o.Local {
		if home := getenv("HOME"); filepath.IsAbs(home) {
			l.preset["DATA_DIR"] = filepath.Join(home, ".paymesh")
			l.preset["MASTER_KEY_FILE"] = filepath.Join(home, ".paymesh", "master.key")
		}
		// A sandbox on a developer's machine listens on loopback only unless told otherwise: it
		// runs without PAYMESH_SECRET_PEPPER, which only a server nobody else reaches may do.
		l.preset["HTTP_ADDR"] = "127.0.0.1:8080"
		if _, port, err := net.SplitHostPort(l.get("HTTP_ADDR", ":8080")); err == nil {
			l.preset["PUBLIC_BASE_URL"] = "http://localhost:" + port
		}
	}

	c := &Config{Source: l.source}
	c.EnvironmentMode = l.get("ENVIRONMENT_MODE", "production")
	if c.EnvironmentMode != "development" && c.EnvironmentMode != "production" {
		l.fail("PAYMESH_ENVIRONMENT_MODE: must be development or production, got %q", c.EnvironmentMode)
	}
	c.Mode = l.get("MODE", "all")
	switch c.Mode {
	case "api", "worker", "all":
	default:
		l.fail("PAYMESH_MODE: must be api, worker or all, got %q", c.Mode)
	}
	c.HTTPAddr = l.get("HTTP_ADDR", ":8080")
	c.DataDir = l.get("DATA_DIR", "/var/lib/paymesh")
	c.LogLevel = strings.ToLower(l.get("LOG_LEVEL", "info"))
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		l.fail("PAYMESH_LOG_LEVEL: must be debug, info, warn or error")
	}
	tel := strings.ToLower(l.get("TELEMETRY", "off"))
	c.Telemetry = tel == "on" || tel == "true"
	if !c.Telemetry && tel != "off" && tel != "false" {
		l.fail("PAYMESH_TELEMETRY: must be on or off")
	}
	c.LicenseFile = l.get("LICENSE_FILE", "")

	c.DatabaseURL = l.get("DATABASE_URL", "")
	if c.DatabaseURL == "" {
		l.fail("PAYMESH_DATABASE_URL is required (for example postgres://user:password@localhost:5432/paymesh)")
	}
	c.DatabaseMaxConns = int32(l.integer("DATABASE_MAX_CONNS", 20, 4, 1000))
	c.DatabaseTLSProblem = databaseTLSProblem(c.DatabaseURL, getenv)
	c.DatabaseRequireVerifiedTLS = l.boolean("DATABASE_REQUIRE_VERIFIED_TLS", c.EnvironmentMode == "production")
	c.DatabaseRequireRestrictedRole = l.boolean("DATABASE_REQUIRE_RESTRICTED_ROLE", c.EnvironmentMode == "production")
	c.ClamAVAddr = strings.TrimSpace(l.get("CLAMAV_ADDR", ""))
	c.PluginsFile = strings.TrimSpace(l.get("PLUGINS_FILE", ""))
	c.PluginDir = strings.TrimSpace(l.get("PLUGIN_DIR", ""))
	for name, p := range map[string]string{"PAYMESH_PLUGINS_FILE": c.PluginsFile, "PAYMESH_PLUGIN_DIR": c.PluginDir} {
		if p != "" && !filepath.IsAbs(p) {
			l.fail("%s must be an absolute path, got %q", name, p)
		}
	}
	if a := c.ClamAVAddr; a != "" {
		if path, ok := strings.CutPrefix(a, "unix:"); ok {
			if !strings.HasPrefix(path, "/") {
				l.fail("PAYMESH_CLAMAV_ADDR: unix: needs an absolute socket path, got %q", a)
			}
		} else if host, port, err := net.SplitHostPort(a); err != nil || host == "" || port == "" {
			l.fail("PAYMESH_CLAMAV_ADDR: must be host:port or unix:/path/to/socket, got %q", a)
		}
	}

	if !o.RequireDatabaseOnly {
		base := l.get("PUBLIC_BASE_URL", "")
		if base == "" {
			l.fail("PAYMESH_PUBLIC_BASE_URL is required")
		} else if u, err := url.Parse(base); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			l.fail("PAYMESH_PUBLIC_BASE_URL: must be an absolute http(s) URL, got %q", base)
		} else {
			if u.Scheme == "http" && c.EnvironmentMode == "production" && !isLocalHost(u.Hostname()) {
				l.fail("PAYMESH_PUBLIC_BASE_URL: https is required in production (http only for localhost)")
			}
			if u.RawQuery != "" || u.Fragment != "" {
				l.fail("PAYMESH_PUBLIC_BASE_URL: must not contain a query or fragment")
			}
			c.PublicBaseURL = u
		}

		c.KEKProvider = l.get("KEK_PROVIDER", "file")
		switch c.KEKProvider {
		case "file":
			c.MasterKeyFile = l.get("MASTER_KEY_FILE", "")
			if c.MasterKeyFile == "" {
				l.fail("PAYMESH_MASTER_KEY_FILE is required for PAYMESH_KEK_PROVIDER=file")
			}
		case "env":
			raw := l.get("MASTER_KEY", "")
			k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
			if err != nil || len(k) != 32 {
				l.fail("PAYMESH_MASTER_KEY: must be base64 of exactly 32 bytes")
			}
			c.MasterKey = k
		case "vault_transit":
			c.VaultAddr = l.get("VAULT_ADDR", "")
			c.VaultTransitKey = l.get("VAULT_TRANSIT_KEY", "")
			c.VaultToken = l.get("VAULT_TOKEN", "")
			if c.VaultAddr == "" || c.VaultTransitKey == "" {
				l.fail("PAYMESH_VAULT_ADDR and PAYMESH_VAULT_TRANSIT_KEY are required for vault_transit")
			}
			if c.VaultToken == "" {
				l.fail("PAYMESH_VAULT_TOKEN is required for vault_transit")
			}
			if p := vaultAddrProblem(c.VaultAddr, c.EnvironmentMode == "production"); p != "" && c.VaultAddr != "" {
				l.fail("%s", p)
			}
		case "aws_kms", "gcp_kms", "azure_kv", "pkcs11":
			l.fail("PAYMESH_KEK_PROVIDER=%s requires the Enterprise edition build", c.KEKProvider)
		default:
			l.fail("PAYMESH_KEK_PROVIDER: unknown provider %q", c.KEKProvider)
		}

		pep := l.get("SECRET_PEPPER", "")
		if pep != "" {
			b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pep))
			if err != nil || len(b) < 32 {
				l.fail("PAYMESH_SECRET_PEPPER: must be base64 of at least 32 random bytes")
			} else if PublishedPepper(b) && c.EnvironmentMode == "production" {
				// The sandbox quick start uses the published value on purpose; production never may.
				l.fail("PAYMESH_SECRET_PEPPER: this is an example value published in the PayMesh repository, so anyone " +
					"can compute API key verifiers with it: generate your own (openssl rand -base64 32)")
			}
			c.SecretPepper = b
		} else if c.EnvironmentMode == "production" {
			l.fail("PAYMESH_SECRET_PEPPER is required in production (openssl rand -base64 32); on a development machine set PAYMESH_ENVIRONMENT_MODE=development instead")
		}
		if prev := l.get("SECRET_PEPPER_PREVIOUS", ""); prev != "" {
			b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(prev))
			switch {
			case err != nil || len(b) < 32:
				l.fail("PAYMESH_SECRET_PEPPER_PREVIOUS: must be base64 of at least 32 bytes")
			case len(c.SecretPepper) == 0:
				l.fail("PAYMESH_SECRET_PEPPER_PREVIOUS needs PAYMESH_SECRET_PEPPER (the new pepper)")
			case bytes.Equal(b, c.SecretPepper):
				l.fail("PAYMESH_SECRET_PEPPER_PREVIOUS: must differ from PAYMESH_SECRET_PEPPER")
			default:
				c.SecretPepperPrevious = b
			}
		}

		secureDefault := c.PublicBaseURL != nil && c.PublicBaseURL.Scheme == "https"
		c.SessionSecureCookie = l.boolean("SESSION_SECURE_COOKIE", secureDefault)
		// Sessions are refreshed at most once a minute, so shorter idle timeouts are not exact.
		c.SessionIdleTimeout = l.duration("SESSION_IDLE_TIMEOUT", 30*time.Minute)
		c.SessionMaxAge = l.duration("SESSION_MAX_AGE", 12*time.Hour)
		if c.SessionIdleTimeout < 5*time.Minute {
			l.fail("PAYMESH_SESSION_IDLE_TIMEOUT: minimum is 5m")
		}
		if c.SessionMaxAge < 15*time.Minute || c.SessionMaxAge > 720*time.Hour {
			l.fail("PAYMESH_SESSION_MAX_AGE: must be between 15m and 720h")
		}
		if c.SessionIdleTimeout > c.SessionMaxAge {
			l.fail("PAYMESH_SESSION_IDLE_TIMEOUT: must not exceed PAYMESH_SESSION_MAX_AGE")
		}
		c.WebAuthnRPID = strings.ToLower(strings.TrimSpace(l.get("WEBAUTHN_RP_ID", "")))
		if c.PublicBaseURL != nil {
			host := strings.ToLower(c.PublicBaseURL.Hostname())
			switch {
			case c.WebAuthnRPID == "":
				if _, err := netip.ParseAddr(host); err != nil {
					c.WebAuthnRPID = host
				}
			case host != c.WebAuthnRPID && !strings.HasSuffix(host, "."+c.WebAuthnRPID):
				// WebAuthn: the RP id is the origin's host or a registrable suffix of it.
				l.fail("PAYMESH_WEBAUTHN_RP_ID: must be the host of PAYMESH_PUBLIC_BASE_URL (%s) or a parent domain of it", host)
			}
		}
		if _, err := netip.ParseAddr(c.WebAuthnRPID); err == nil {
			l.fail("PAYMESH_WEBAUTHN_RP_ID: must be a domain name, not an IP address")
		}
		l.email(c)
		c.PasswordBreachCheck = strings.ToLower(l.get("PASSWORD_BREACH_CHECK", "off"))
		if c.PasswordBreachCheck != "off" && c.PasswordBreachCheck != "hibp" {
			l.fail("PAYMESH_PASSWORD_BREACH_CHECK: must be off or hibp, got %q", c.PasswordBreachCheck)
		}

		c.RedisURL = l.get("REDIS_URL", "")
		c.RabbitMQURL = l.get("RABBITMQ_URL", "")
		c.WorkerConcurrency = l.integer("WORKER_CONCURRENCY", 32, 1, 4096)
		c.WebhookMaxAttempts = l.integer("WEBHOOK_MAX_ATTEMPTS", 9, 1, 50)
		c.WebhookAllowPrivateNetworks = l.boolean("WEBHOOK_ALLOW_PRIVATE_NETWORKS", false)
		c.IdempotencyRetention = l.duration("IDEMPOTENCY_RETENTION", 720*time.Hour)
		if c.IdempotencyRetention < 168*time.Hour {
			l.fail("PAYMESH_IDEMPOTENCY_RETENTION: minimum is 168h")
		}
		c.InboundPayloadRetention = l.duration("INBOUND_PAYLOAD_RETENTION", 720*time.Hour)
		c.SandboxEnabled = l.boolean("SANDBOX_ENABLED", c.EnvironmentMode == "development")
		c.RateLimitStore = strings.ToLower(l.get("RATE_LIMIT_STORE", "memory"))
		if c.RateLimitStore != "memory" && c.RateLimitStore != "postgres" {
			l.fail("PAYMESH_RATE_LIMIT_STORE: must be memory or postgres, got %q", c.RateLimitStore)
		}
		c.RateLimitWrite = RateLimit{RPS: l.integer("RATE_LIMIT_WRITE_RPS", 100, 1, 100000),
			Burst: l.integer("RATE_LIMIT_WRITE_BURST", 200, 1, 1000000)}
		c.RateLimitRead = RateLimit{RPS: l.integer("RATE_LIMIT_READ_RPS", 200, 1, 100000),
			Burst: l.integer("RATE_LIMIT_READ_BURST", 400, 1, 1000000)}
		for _, s := range strings.Split(l.get("TRUSTED_PROXIES", ""), ",") {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			p, err := netip.ParsePrefix(s)
			if err != nil {
				a, aerr := netip.ParseAddr(s)
				if aerr != nil {
					l.fail("PAYMESH_TRUSTED_PROXIES: invalid CIDR %q", s)
					continue
				}
				p = netip.PrefixFrom(a, a.BitLen())
			}
			c.TrustedProxies = append(c.TrustedProxies, p.Masked())
		}
		c.OTLPEndpoint = l.get("OTEL_EXPORTER_OTLP_ENDPOINT", "")
		c.MetricsToken = strings.TrimSpace(l.get("METRICS_TOKEN", ""))
		if c.MetricsToken != "" && len(c.MetricsToken) < 16 {
			l.fail("PAYMESH_METRICS_TOKEN: use at least 16 random characters (openssl rand -hex 32)")
		}
		l.heartbeat(c)
	}
	if !o.RequireDatabaseOnly && !o.ReportDatabaseTLS && c.DatabaseRequireVerifiedTLS && c.DatabaseTLSProblem != "" {
		l.fail("PAYMESH_DATABASE_URL: %s. Set PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS=false only for a private network you trust", c.DatabaseTLSProblem)
	}
	if len(l.errs) > 0 {
		return nil, &Error{Problems: l.errs}
	}
	return c, nil
}

// heartbeat reads the outside-monitoring settings. A plain-http URL is accepted only in development
// or on this host: the URL carries the monitor's token.
func (l *loader) heartbeat(c *Config) {
	check := func(name, v string) string {
		v = strings.TrimSpace(v)
		if v == "" {
			return ""
		}
		u, err := url.Parse(v)
		switch {
		case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
			l.fail("PAYMESH_%s: give an http(s) URL such as https://hc-ping.com/<uuid>", name)
		case u.Scheme == "http" && c.EnvironmentMode == "production" && !isLocalHost(u.Hostname()):
			l.fail("PAYMESH_%s: use https: the URL carries your monitor's token", name)
		case u.User != nil:
			l.fail("PAYMESH_%s: put no user name or password in the URL", name)
		}
		return v
	}
	c.HeartbeatURL = check("HEARTBEAT_URL", l.get("HEARTBEAT_URL", ""))
	c.HeartbeatFailURL = check("HEARTBEAT_FAIL_URL", l.get("HEARTBEAT_FAIL_URL", ""))
	if c.HeartbeatFailURL != "" && c.HeartbeatURL == "" {
		l.fail("PAYMESH_HEARTBEAT_FAIL_URL: set PAYMESH_HEARTBEAT_URL too")
	}
	c.HeartbeatInterval = l.duration("HEARTBEAT_INTERVAL", time.Minute)
	if c.HeartbeatInterval < 30*time.Second || c.HeartbeatInterval > time.Hour {
		l.fail("PAYMESH_HEARTBEAT_INTERVAL: between 30s and 1h")
	}
	c.HeartbeatMaxLag = l.duration("HEARTBEAT_MAX_LAG", 5*time.Minute)
	if c.HeartbeatMaxLag < time.Minute || c.HeartbeatMaxLag > time.Hour {
		l.fail("PAYMESH_HEARTBEAT_MAX_LAG: between 1m and 1h")
	}
}

// email reads the e-mail delivery settings. The file transport (messages written to disk,
// reset links included) is for development only.
func (l *loader) email(c *Config) {
	def := "off"
	if c.Development() {
		def = "file"
	}
	c.EmailTransport = strings.ToLower(l.get("EMAIL_TRANSPORT", def))
	fromDef := ""
	if c.EmailTransport == "file" {
		fromDef = "PayMesh <no-reply@localhost>"
	}
	c.EmailFrom = strings.TrimSpace(l.get("EMAIL_FROM", fromDef))
	switch c.EmailTransport {
	case "off":
		return
	case "file":
		if !c.Development() {
			l.fail("PAYMESH_EMAIL_TRANSPORT=file is for development only (messages, reset links included, are written to disk)")
		}
		c.EmailFileDir = l.get("EMAIL_FILE_DIR", filepath.Join(c.DataDir, "mail"))
	case "smtp":
		c.SMTPAddr = strings.TrimSpace(l.get("SMTP_ADDR", ""))
		c.SMTPUsername = l.get("SMTP_USERNAME", "")
		c.SMTPPassword = l.get("SMTP_PASSWORD", "")
		c.SMTPTLS = strings.ToLower(l.get("SMTP_TLS", "starttls"))
		host, port, err := net.SplitHostPort(c.SMTPAddr)
		if err != nil || host == "" || port == "" {
			l.fail("PAYMESH_SMTP_ADDR: must be host:port, got %q", c.SMTPAddr)
		}
		switch c.SMTPTLS {
		case "starttls", "implicit":
		case "none":
			if err == nil && !isLocalHost(host) {
				l.fail("PAYMESH_SMTP_TLS=none is accepted only for a relay on localhost: credentials and reset links would cross the network in clear")
			}
		default:
			l.fail("PAYMESH_SMTP_TLS: must be starttls, implicit or none, got %q", c.SMTPTLS)
		}
		if (c.SMTPUsername == "") != (c.SMTPPassword == "") {
			l.fail("PAYMESH_SMTP_USERNAME and PAYMESH_SMTP_PASSWORD: set both or neither")
		}
	default:
		l.fail("PAYMESH_EMAIL_TRANSPORT: must be off, smtp or file, got %q", c.EmailTransport)
		return
	}
	if c.EmailFrom == "" {
		l.fail("PAYMESH_EMAIL_FROM is required when PAYMESH_EMAIL_TRANSPORT is %s (for example PayMesh <no-reply@example.com>)", c.EmailTransport)
	} else if a, err := mail.ParseAddress(c.EmailFrom); err != nil || strings.ContainsAny(c.EmailFrom, "\r\n") {
		l.fail("PAYMESH_EMAIL_FROM: not a valid address: %q", c.EmailFrom)
	} else {
		c.EmailFrom = a.String()
	}
}

// EmailEnabled reports whether e-mail can be delivered.
func (c *Config) EmailEnabled() bool { return c.EmailTransport == "smtp" || c.EmailTransport == "file" }

// Error lists every configuration problem.
type Error struct{ Problems []string }

func (e *Error) Error() string {
	return "invalid configuration:\n  - " + strings.Join(e.Problems, "\n  - ")
}

// LocalOnly reports whether nobody else can reach the server: the public base URL names this
// machine (localhost or a loopback address) and PAYMESH_HTTP_ADDR listens on a loopback address
// only (127.0.0.1, ::1 or localhost; ":8080" listens on every interface).
func (c *Config) LocalOnly() bool {
	if c.PublicBaseURL == nil || !isLocalHost(c.PublicBaseURL.Hostname()) {
		return false
	}
	host, _, err := net.SplitHostPort(c.HTTPAddr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.IsLoopback()
}

func isLocalHost(h string) bool {
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.IsLoopback()
}

// Redacted returns a printable view of the configuration (doctor) without secrets.
func (c *Config) Redacted() map[string]string {
	red := func(set bool) string {
		if set {
			return "[set]"
		}
		return "[not set]"
	}
	dbURL := "[not set]"
	if u, err := url.Parse(c.DatabaseURL); err == nil && c.DatabaseURL != "" {
		if u.User != nil {
			u.User = url.UserPassword(u.User.Username(), "REDACTED")
		}
		dbURL = u.String()
	}
	base := ""
	if c.PublicBaseURL != nil {
		base = c.BaseURL()
	}
	return map[string]string{
		"MODE": c.Mode, "ENVIRONMENT_MODE": c.EnvironmentMode, "HTTP_ADDR": c.HTTPAddr,
		"PUBLIC_BASE_URL": base, "DATA_DIR": c.DataDir, "LOG_LEVEL": c.LogLevel,
		"DATABASE_URL": dbURL, "DATABASE_MAX_CONNS": strconv.Itoa(int(c.DatabaseMaxConns)),
		"KEK_PROVIDER": c.KEKProvider, "MASTER_KEY_FILE": c.MasterKeyFile, "MASTER_KEY": red(len(c.MasterKey) > 0),
		"VAULT_ADDR": c.VaultAddr, "VAULT_TRANSIT_KEY": c.VaultTransitKey, "VAULT_TOKEN": red(c.VaultToken != ""),
		"SECRET_PEPPER": red(len(c.SecretPepper) > 0), "SECRET_PEPPER_PREVIOUS": red(len(c.SecretPepperPrevious) > 0),
		"SESSION_SECURE_COOKIE":            strconv.FormatBool(c.SessionSecureCookie),
		"DATABASE_REQUIRE_VERIFIED_TLS":    strconv.FormatBool(c.DatabaseRequireVerifiedTLS),
		"DATABASE_REQUIRE_RESTRICTED_ROLE": strconv.FormatBool(c.DatabaseRequireRestrictedRole),
		"CLAMAV_ADDR":                      c.ClamAVAddr,
		"WEBAUTHN_RP_ID":                   c.WebAuthnRPID,
		"EMAIL_TRANSPORT":                  c.EmailTransport, "EMAIL_FROM": c.EmailFrom, "EMAIL_FILE_DIR": c.EmailFileDir,
		"SMTP_ADDR": c.SMTPAddr, "SMTP_USERNAME": c.SMTPUsername, "SMTP_PASSWORD": red(c.SMTPPassword != ""), "SMTP_TLS": c.SMTPTLS,
		"SESSION_IDLE_TIMEOUT": c.SessionIdleTimeout.String(), "SESSION_MAX_AGE": c.SessionMaxAge.String(),
		"PASSWORD_BREACH_CHECK": c.PasswordBreachCheck, "REDIS_URL": red(c.RedisURL != ""), "RABBITMQ_URL": red(c.RabbitMQURL != ""),
		"WORKER_CONCURRENCY": strconv.Itoa(c.WorkerConcurrency), "WEBHOOK_MAX_ATTEMPTS": strconv.Itoa(c.WebhookMaxAttempts),
		"WEBHOOK_ALLOW_PRIVATE_NETWORKS": strconv.FormatBool(c.WebhookAllowPrivateNetworks),
		"IDEMPOTENCY_RETENTION":          c.IdempotencyRetention.String(), "INBOUND_PAYLOAD_RETENTION": c.InboundPayloadRetention.String(),
		"SANDBOX_ENABLED": strconv.FormatBool(c.SandboxEnabled), "OTEL_EXPORTER_OTLP_ENDPOINT": c.OTLPEndpoint,
		"METRICS_TOKEN":        red(c.MetricsToken != ""),
		"HEARTBEAT_URL":        red(c.HeartbeatURL != ""),
		"HEARTBEAT_FAIL_URL":   red(c.HeartbeatFailURL != ""),
		"HEARTBEAT_INTERVAL":   c.HeartbeatInterval.String(),
		"HEARTBEAT_MAX_LAG":    c.HeartbeatMaxLag.String(),
		"RATE_LIMIT_STORE":     c.RateLimitStore,
		"RATE_LIMIT_WRITE_RPS": strconv.Itoa(c.RateLimitWrite.RPS), "RATE_LIMIT_WRITE_BURST": strconv.Itoa(c.RateLimitWrite.Burst),
		"RATE_LIMIT_READ_RPS": strconv.Itoa(c.RateLimitRead.RPS), "RATE_LIMIT_READ_BURST": strconv.Itoa(c.RateLimitRead.Burst),
		"LICENSE_FILE": c.LicenseFile, "TELEMETRY": map[bool]string{true: "on", false: "off"}[c.Telemetry],
	}
}
