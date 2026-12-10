// Package plugins runs the out-of-process adapters of spec 05 §5.6 (docs/guides/plugins.md): it
// verifies, launches and supervises plugin programs (or connects to sidecars), shakes hands with
// them, health-checks them every 10 seconds, restarts them when they stop, and gives plugins it
// launched an egress proxy that lets them reach only their manifest's hosts.
package plugins

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the plugins file (PAYMESH_PLUGINS_FILE).
type Config struct {
	// TrustedKeys are the Ed25519 public keys (base64) whose signatures PayMesh accepts on plugin
	// files.
	TrustedKeys []string `yaml:"trusted_keys"`
	// RequireSignatures refuses a launched plugin whose file has no valid signature.
	RequireSignatures bool     `yaml:"require_signatures"`
	Plugins           []Plugin `yaml:"plugins"`

	keys []ed25519.PublicKey
}

// Plugin is one plugin. Exactly one of Command (PayMesh launches it), Socket (a sidecar on a
// Unix socket) and Address (a sidecar over mutual TLS) is set.
type Plugin struct {
	// Code must equal the code in the plugin's manifest.
	Code    string   `yaml:"code"`
	Command []string `yaml:"command"`
	// Verify is the file whose SHA-256 and signature are checked before every launch (default
	// the command's program). For an interpreted plugin name the script.
	Verify    string `yaml:"verify"`
	SHA256    string `yaml:"sha256"`
	Signature string `yaml:"signature"` // file holding the base64 Ed25519 signature
	// ManifestSHA256 pins the manifest the plugin sends in its handshake.
	ManifestSHA256 string            `yaml:"manifest_sha256"`
	Env            map[string]string `yaml:"env"`
	Dir            string            `yaml:"dir"`
	// User and Group run a launched plugin as another operating system user (PayMesh must run as
	// root to do so).
	User  string `yaml:"user"`
	Group string `yaml:"group"`
	// Egress is proxy (default: the plugin may reach only its manifest's hosts, through PayMesh's
	// egress proxy) or direct (no proxy: restrict its traffic at the network).
	Egress string `yaml:"egress"`

	Socket    string     `yaml:"socket"`
	Address   string     `yaml:"address"`
	TLS       *TLSConfig `yaml:"tls"`
	TokenFile string     `yaml:"token_file"`

	// Required (default true) stops PayMesh from starting when the plugin cannot be started.
	Required     *bool         `yaml:"required"`
	StartTimeout time.Duration `yaml:"start_timeout"`
}

// TLSConfig is PayMesh's client side of a sidecar's mutual TLS.
type TLSConfig struct {
	CA         string `yaml:"ca"`
	Cert       string `yaml:"cert"`
	Key        string `yaml:"key"`
	ServerName string `yaml:"server_name"`
}

func (p Plugin) required() bool { return p.Required == nil || *p.Required }

func (p Plugin) launched() bool { return len(p.Command) > 0 }

func (p Plugin) verifyFile() string {
	if p.Verify != "" {
		return p.Verify
	}
	if len(p.Command) > 0 {
		return p.Command[0]
	}
	return ""
}

var (
	codeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)
	hexRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	envRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// reservedEnv cannot be set through env: PayMesh sets them.
func reservedEnv(k string) bool {
	u := strings.ToUpper(k)
	return strings.HasPrefix(u, "PAYMESH_") || u == "HTTPS_PROXY" || u == "HTTP_PROXY" || u == "NO_PROXY" || u == "ALL_PROXY"
}

// LoadConfig reads and checks a plugins file. production requires every launched plugin to be
// pinned (sha256) or signed.
func LoadConfig(path string, production bool) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("plugins file: %w", err)
	}
	return ParseConfig(b, filepath.Dir(path), production)
}

// ParseConfig parses a plugins file; relative paths in it are taken from base.
func ParseConfig(b []byte, base string, production bool) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("plugins file: %w", err)
	}
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	for i, k := range c.TrustedKeys {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(k))
		if err != nil || len(raw) != ed25519.PublicKeySize {
			bad("trusted_keys[%d] is not a base64 Ed25519 public key", i)
			continue
		}
		c.keys = append(c.keys, ed25519.PublicKey(raw))
	}
	if c.RequireSignatures && len(c.keys) == 0 {
		bad("require_signatures needs trusted_keys")
	}
	abs := func(p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(base, p)
	}
	seen := map[string]bool{}
	for i := range c.Plugins {
		p := &c.Plugins[i]
		at := fmt.Sprintf("plugins[%d]", i)
		if p.Code != "" {
			at = "plugin " + p.Code
		}
		if !codeRe.MatchString(p.Code) {
			bad("%s: code must match %s", at, codeRe)
		}
		if p.Code == "sandbox" { // the registry drops it when the sandbox is off; other built-in codes it refuses
			bad("%s: sandbox is the code of a built-in adapter", at)
		}
		if p.Code == "plugin" { // a plugin's messages start with "plugin: ", which would read as its own wording
			bad("%s: plugin is a reserved code", at)
		}
		if seen[p.Code] {
			bad("%s: listed twice", at)
		}
		seen[p.Code] = true
		kinds := 0
		for _, set := range []bool{len(p.Command) > 0, p.Socket != "", p.Address != ""} {
			if set {
				kinds++
			}
		}
		if kinds != 1 {
			bad("%s: set exactly one of command, socket and address", at)
			continue
		}
		p.Socket, p.Dir, p.Verify, p.Signature, p.TokenFile = abs(p.Socket), abs(p.Dir), abs(p.Verify), abs(p.Signature), abs(p.TokenFile)
		if len(p.Command) > 0 && strings.ContainsRune(p.Command[0], filepath.Separator) {
			p.Command[0] = abs(p.Command[0])
		}
		p.SHA256, p.ManifestSHA256 = strings.ToLower(p.SHA256), strings.ToLower(p.ManifestSHA256)
		if p.SHA256 != "" && !hexRe.MatchString(p.SHA256) {
			bad("%s: sha256 must be 64 hex digits", at)
		}
		if p.ManifestSHA256 != "" && !hexRe.MatchString(p.ManifestSHA256) {
			bad("%s: manifest_sha256 must be 64 hex digits", at)
		}
		if p.StartTimeout == 0 {
			p.StartTimeout = 10 * time.Second
		}
		if p.StartTimeout < time.Second || p.StartTimeout > 5*time.Minute {
			bad("%s: start_timeout must be between 1s and 5m", at)
		}
		if p.launched() {
			if p.Egress == "" {
				p.Egress = "proxy"
			}
			if p.Egress != "proxy" && p.Egress != "direct" {
				bad("%s: egress must be proxy or direct", at)
			}
			if p.Signature != "" && len(c.keys) == 0 {
				bad("%s: a signature needs trusted_keys", at)
			}
			if c.RequireSignatures && p.Signature == "" {
				bad("%s: require_signatures is set but the plugin has no signature", at)
			}
			if production && p.SHA256 == "" && p.Signature == "" {
				bad("%s: in production a launched plugin must be pinned with sha256 or signed (docs/guides/plugins.md#trust)", at)
			}
			if p.Group != "" && p.User == "" {
				bad("%s: group needs user", at)
			}
			for k := range p.Env {
				if !envRe.MatchString(k) || reservedEnv(k) {
					bad("%s: env %q cannot be set (PayMesh sets PAYMESH_* and the proxy variables)", at, k)
				}
			}
			if p.TokenFile != "" || p.TLS != nil {
				bad("%s: token_file and tls are for sidecars", at)
			}
			continue
		}
		// A sidecar: PayMesh neither launches nor verifies it.
		for name, set := range map[string]bool{"verify": p.Verify != "", "sha256": p.SHA256 != "", "signature": p.Signature != "",
			"env": len(p.Env) > 0, "dir": p.Dir != "", "user": p.User != "", "group": p.Group != "", "egress": p.Egress != ""} {
			if set {
				bad("%s: %s applies to launched plugins only", at, name)
			}
		}
		if p.TokenFile == "" {
			bad("%s: a sidecar needs token_file", at)
		}
		if p.Address != "" {
			if p.TLS == nil || p.TLS.CA == "" || p.TLS.Cert == "" || p.TLS.Key == "" {
				bad("%s: address needs tls with ca, cert and key (mutual TLS)", at)
			} else {
				p.TLS.CA, p.TLS.Cert, p.TLS.Key = abs(p.TLS.CA), abs(p.TLS.Cert), abs(p.TLS.Key)
			}
		} else if p.TLS != nil {
			bad("%s: tls applies to address only", at)
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return &c, nil
}

// Codes lists the configured codes.
func (c *Config) Codes() []string {
	out := make([]string, 0, len(c.Plugins))
	for _, p := range c.Plugins {
		out = append(out, p.Code)
	}
	slices.Sort(out)
	return out
}

// SignatureMessage is what a plugin file's signature signs: a fixed prefix and the file's hex
// SHA-256 (`paymesh plugin sign` makes one).
func SignatureMessage(sha256Hex string) []byte {
	return []byte("paymesh-plugin-v1\n" + sha256Hex)
}
