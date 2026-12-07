// Package config loads PayMesh configuration from environment variables and an optional
// paymesh.yaml (spec 15 §15.3, docs/reference/configuration.md). Environment overrides file.
// Startup fails closed on invalid configuration.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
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
	// the server certificate (sslmode below verify-ca). It is a warning, never a refusal.
	DatabaseTLSProblem string

	KEKProvider     string
	MasterKeyFile   string
	MasterKey       []byte // env provider (decoded)
	VaultAddr       string
	VaultTransitKey string
	VaultToken      string
	SecretPepper    []byte

	SessionSecureCookie bool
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
}

type loader struct {
	env    func(string) string
	file   map[string]string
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
	l := &loader{env: getenv, file: map[string]string{}, source: map[string]string{}}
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
		l.fail("PAYMESH_DATABASE_URL is required")
	}
	c.DatabaseMaxConns = int32(l.integer("DATABASE_MAX_CONNS", 20, 2, 1000))
	c.DatabaseTLSProblem = databaseTLSProblem(c.DatabaseURL, getenv)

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
			l.fail("PAYMESH_SECRET_PEPPER is required in production (openssl rand -base64 32)")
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
	}
	if len(l.errs) > 0 {
		return nil, &Error{Problems: l.errs}
	}
	return c, nil
}

// Error lists every configuration problem.
type Error struct{ Problems []string }

func (e *Error) Error() string {
	return "invalid configuration:\n  - " + strings.Join(e.Problems, "\n  - ")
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
		"SECRET_PEPPER": red(len(c.SecretPepper) > 0), "SESSION_SECURE_COOKIE": strconv.FormatBool(c.SessionSecureCookie),
		"SESSION_IDLE_TIMEOUT": c.SessionIdleTimeout.String(), "SESSION_MAX_AGE": c.SessionMaxAge.String(),
		"PASSWORD_BREACH_CHECK": c.PasswordBreachCheck, "REDIS_URL": red(c.RedisURL != ""), "RABBITMQ_URL": red(c.RabbitMQURL != ""),
		"WORKER_CONCURRENCY": strconv.Itoa(c.WorkerConcurrency), "WEBHOOK_MAX_ATTEMPTS": strconv.Itoa(c.WebhookMaxAttempts),
		"WEBHOOK_ALLOW_PRIVATE_NETWORKS": strconv.FormatBool(c.WebhookAllowPrivateNetworks),
		"IDEMPOTENCY_RETENTION":          c.IdempotencyRetention.String(), "INBOUND_PAYLOAD_RETENTION": c.InboundPayloadRetention.String(),
		"SANDBOX_ENABLED": strconv.FormatBool(c.SandboxEnabled), "OTEL_EXPORTER_OTLP_ENDPOINT": c.OTLPEndpoint,
		"METRICS_TOKEN":        red(c.MetricsToken != ""),
		"RATE_LIMIT_STORE":     c.RateLimitStore,
		"RATE_LIMIT_WRITE_RPS": strconv.Itoa(c.RateLimitWrite.RPS), "RATE_LIMIT_WRITE_BURST": strconv.Itoa(c.RateLimitWrite.Burst),
		"RATE_LIMIT_READ_RPS": strconv.Itoa(c.RateLimitRead.RPS), "RATE_LIMIT_READ_BURST": strconv.Itoa(c.RateLimitRead.Burst),
		"LICENSE_FILE": c.LicenseFile, "TELEMETRY": map[bool]string{true: "on", false: "off"}[c.Telemetry],
	}
}
