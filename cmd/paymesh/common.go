package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/vault"
)

// loadConfig reads configuration and prints every problem (startup fails closed, 15.3).
func loadConfig(file string, dbOnly bool) (*config.Config, error) {
	return loadConfigWith(config.Options{File: file, RequireDatabaseOnly: dbOnly})
}

func loadConfigWith(o config.Options) (*config.Config, error) {
	c, err := config.Load(o)
	if err != nil {
		var ce *config.Error
		if errors.As(err, &ce) {
			var b strings.Builder
			b.WriteString("invalid configuration:")
			for _, p := range ce.Problems {
				b.WriteString("\n  - " + p)
			}
			return nil, &exitError{code: 78, msg: b.String()} // EX_CONFIG
		}
		return nil, err
	}
	return c, nil
}

// newLogger returns the structured JSON logger (15.1.1): "ts" instead of "time", UTC.
func newLogger(level string) *slog.Logger {
	var lv slog.Level
	switch level {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	h := slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: lv, ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && a.Key == slog.TimeKey {
			return slog.String("ts", a.Value.Time().UTC().Format(time.RFC3339Nano))
		}
		return a
	}})
	return slog.New(h).With("app", "paymesh", "version", version)
}

// openDB connects to PostgreSQL.
func openDB(ctx context.Context, c *config.Config, app string) (*db.DB, error) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	o := db.Options{URL: c.DatabaseURL, MaxConns: c.DatabaseMaxConns, ApplicationName: app}
	if c.Mode == "all" {
		o.BackgroundConns = max(c.DatabaseMaxConns/2, 1) // jobs must not starve the API of the same process
	}
	d, err := db.Open(cctx, o)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	return d, nil
}

// lookupPoolSize bounds the lookup pool (registry and tenant cache misses: one short read each).
const lookupPoolSize = 4

// openLookupDB opens the small pool for reads done while a transaction from the main pool is held.
func openLookupDB(ctx context.Context, c *config.Config, app string) (*db.DB, error) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	d, err := db.Open(cctx, db.Options{URL: c.DatabaseURL, MaxConns: lookupPoolSize, ApplicationName: app, StatementTimeout: 5 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("database (lookup pool): %w", err)
	}
	return d, nil
}

// buildKEK constructs the key-encryption key from configuration (09 §9.1) and hands it to the
// audit log, so the events this process writes are signed and their MACs can be checked
// (09 §9.4, internal/audit/key.go).
func buildKEK(c *config.Config) (vault.KEK, error) {
	k, err := configuredKEK(c)
	if err != nil {
		return nil, err
	}
	audit.UseKEK(k)
	return k, nil
}

// configuredKEK constructs the key-encryption key from configuration.
func configuredKEK(c *config.Config) (vault.KEK, error) {
	switch c.KEKProvider {
	case "file":
		raw, err := vault.LoadKeyFile(c.MasterKeyFile)
		if err != nil {
			return nil, fmt.Errorf("master key: %w", err)
		}
		return vault.NewLocalKEK(raw)
	case "env":
		return vault.NewLocalKEK(c.MasterKey)
	case "vault_transit":
		return &vault.TransitKEK{Addr: c.VaultAddr, Key: c.VaultTransitKey, Token: c.VaultToken,
			Client: &http.Client{Timeout: 10 * time.Second}}, nil
	}
	return nil, fmt.Errorf("unsupported KEK provider %q in this build", c.KEKProvider)
}

// openVault builds the vault and checks the KEK works (fail closed when the key is wrong).
func openVault(ctx context.Context, c *config.Config, d *db.DB) (*vault.Vault, vault.KEK, error) {
	k, err := buildKEK(c)
	if err != nil {
		return nil, nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := vault.Probe(pctx, k); err != nil {
		return nil, nil, fmt.Errorf("key-encryption key unusable: %w", err)
	}
	return vault.New(d, k), k, nil
}

// pepper returns the server pepper for API key verifiers and lookup hashes. Development without
// PAYMESH_SECRET_PEPPER derives a stable pepper from the KEK id so restarts keep keys valid;
// production requires the variable (config validation enforces it).
func pepper(c *config.Config, k vault.KEK) []byte {
	if len(c.SecretPepper) > 0 {
		return c.SecretPepper
	}
	return []byte("paymesh-development-pepper:" + k.ID())
}

func stdout(format string, a ...any) { fmt.Fprintf(os.Stdout, format, a...) }

// mfaPurpose binds a user's encrypted TOTP secret to that user.
func mfaPurpose(userID string) string { return "user_mfa:" + userID }

// mfaCrypto wires auth.Users' MFA encryption to the vault (users belong to no tenant).
func mfaCrypto(v *vault.Vault) (enc, dec func(ctx context.Context, tx db.Tx, userID string, b []byte) ([]byte, error)) {
	enc = func(ctx context.Context, _ db.Tx, userID string, secret []byte) ([]byte, error) {
		return v.SealGlobal(ctx, mfaPurpose(userID), secret)
	}
	dec = func(ctx context.Context, _ db.Tx, userID string, blob []byte) ([]byte, error) {
		return v.OpenGlobal(ctx, mfaPurpose(userID), blob)
	}
	return enc, dec
}
