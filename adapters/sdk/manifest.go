package adaptersdk

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Manifest is the adapter manifest (05 §5.5), shipped as manifest.yaml and embedded.
type Manifest struct {
	Code               string                   `yaml:"code" json:"code"`
	DisplayName        string                   `yaml:"display_name" json:"display_name"`
	Version            string                   `yaml:"version" json:"version"`
	Contract           string                   `yaml:"contract" json:"contract"`
	Maturity           Maturity                 `yaml:"maturity" json:"maturity"`
	ProviderAPIVersion string                   `yaml:"provider_api_version" json:"provider_api_version,omitempty"`
	DocsURL            string                   `yaml:"docs_url" json:"docs_url,omitempty"`
	DocsReviewedAt     string                   `yaml:"docs_reviewed_at" json:"docs_reviewed_at,omitempty"`
	Maintainer         string                   `yaml:"maintainer" json:"maintainer,omitempty"`
	SecurityContact    string                   `yaml:"security_contact" json:"security_contact,omitempty"`
	EgressHosts        map[Environment][]string `yaml:"egress_hosts" json:"egress_hosts"`
	Credentials        []CredentialField        `yaml:"credentials" json:"credentials"`
	SettingsSchema     map[string]any           `yaml:"settings_schema" json:"settings_schema,omitempty"`
	RateLimits         map[string]RateLimit     `yaml:"rate_limits" json:"rate_limits,omitempty"`
	Deadlines          map[string]Duration      `yaml:"deadlines" json:"deadlines,omitempty"`
	PIIFields          map[MethodType][]string  `yaml:"pii_fields" json:"pii_fields,omitempty"`
	// LiveAllowed is false for adapters that must never be used with live connections
	// (the sandbox, REQ-SBX-002).
	LiveAllowed *bool `yaml:"live_allowed" json:"live_allowed,omitempty"`
	// Setup lists what the merchant does in the provider's dashboard, in order, as plain sentences.
	// The events to choose for the webhook come from Capabilities.Webhooks.Events.
	Setup []string `yaml:"setup" json:"setup,omitempty"`
}

// CredentialField declares one credential the dashboard asks for.
type CredentialField struct {
	Name     string `yaml:"name" json:"name"`
	Label    string `yaml:"label" json:"label"`
	Secret   bool   `yaml:"secret" json:"secret"`
	Optional bool   `yaml:"optional" json:"optional,omitempty"`
	// Webhook marks the credential used to verify inbound webhooks (overlap kept on rotation).
	Webhook bool `yaml:"webhook" json:"webhook,omitempty"`
	// Fingerprint marks the public key ID used for credential_fingerprint.
	Fingerprint bool `yaml:"fingerprint" json:"fingerprint,omitempty"`
	// Help says where to find the value at the provider.
	Help string `yaml:"help" json:"help,omitempty"`
	// Prefixes are the documented beginnings of the value per environment. The core refuses another
	// beginning, so a live key cannot end up on a test connection or the other way round.
	Prefixes map[Environment][]string `yaml:"prefixes" json:"prefixes,omitempty"`
	// Pattern is a documented format (RE2), the same in every environment.
	Pattern string `yaml:"pattern" json:"pattern,omitempty"`
	// AfterWebhook marks a webhook credential that the provider issues only once it has the webhook
	// URL: a connection can be created without it. Until it is added, webhooks are refused.
	AfterWebhook bool `yaml:"after_webhook" json:"after_webhook,omitempty"`
}

// CheckFormat returns what is wrong with a value of this credential, or "". It never repeats the value.
func (c CredentialField) CheckFormat(env Environment, v string) string {
	if strings.TrimSpace(v) != v {
		return "begins or ends with a space or line break"
	}
	if ps := c.Prefixes[env]; len(ps) > 0 && !hasAnyPrefix(v, ps) {
		for other, qs := range c.Prefixes {
			if other != env && hasAnyPrefix(v, qs) {
				return fmt.Sprintf("is for the %s environment, but this is a %s connection", other, env)
			}
		}
		return "must begin with " + strings.Join(ps, " or ")
	}
	if c.Pattern != "" {
		if re, err := regexp.Compile(c.Pattern); err == nil && !re.MatchString(v) {
			return "does not have the provider's format"
		}
	}
	return ""
}

func hasAnyPrefix(v string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(v, p) {
			return true
		}
	}
	return false
}

// RateLimit is a token bucket declaration.
type RateLimit struct {
	RPS   float64 `yaml:"rps" json:"rps"`
	Burst int     `yaml:"burst" json:"burst"`
}

// Duration is a YAML/JSON duration string such as "10s".
type Duration time.Duration

// UnmarshalYAML parses a duration string.
func (d *Duration) UnmarshalYAML(v *yaml.Node) error {
	p, err := time.ParseDuration(v.Value)
	if err != nil {
		return err
	}
	*d = Duration(p)
	return nil
}

// MarshalJSON renders the duration string.
func (d Duration) MarshalJSON() ([]byte, error) {
	return []byte(`"` + time.Duration(d).String() + `"`), nil
}

var codeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)
var semverRe = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// ParseManifest parses and validates a manifest (CNF-REG-01).
func ParseManifest(b []byte) (Manifest, error) {
	var m Manifest
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("manifest: %w", err)
	}
	return m, m.Validate()
}

// MustParseManifest panics on an invalid manifest (for embedded manifests at init).
func MustParseManifest(b []byte) Manifest {
	m, err := ParseManifest(b)
	if err != nil {
		panic(err)
	}
	return m
}

// Validate checks the manifest is complete.
func (m Manifest) Validate() error {
	var errs []error
	if !codeRe.MatchString(m.Code) {
		errs = append(errs, fmt.Errorf("code %q must match %s", m.Code, codeRe))
	}
	if m.DisplayName == "" {
		errs = append(errs, errors.New("display_name required"))
	}
	if !semverRe.MatchString(m.Version) {
		errs = append(errs, fmt.Errorf("version %q is not semver", m.Version))
	}
	if !ContractCompatible(m.Contract) {
		errs = append(errs, fmt.Errorf("contract %q not supported (current %s)", m.Contract, ContractVersion))
	}
	if !m.Maturity.Valid() {
		errs = append(errs, fmt.Errorf("maturity %q invalid", m.Maturity))
	}
	if m.EgressHosts == nil {
		errs = append(errs, errors.New("egress_hosts required (use empty lists for none)"))
	}
	seen := map[string]bool{}
	for _, c := range m.Credentials {
		if c.Name == "" || seen[c.Name] {
			errs = append(errs, fmt.Errorf("credential name %q empty or duplicated", c.Name))
		}
		seen[c.Name] = true
		if _, err := regexp.Compile(c.Pattern); err != nil {
			errs = append(errs, fmt.Errorf("credential %s: pattern: %w", c.Name, err))
		}
		if c.AfterWebhook && !c.Webhook {
			errs = append(errs, fmt.Errorf("credential %s: after_webhook needs webhook", c.Name))
		}
	}
	for op, rl := range m.RateLimits {
		if rl.RPS <= 0 || rl.Burst <= 0 {
			errs = append(errs, fmt.Errorf("rate_limits.%s must have positive rps and burst", op))
		}
	}
	if m.DocsURL != "" {
		// The dashboard renders docs_url as a link: only a plain https URL.
		u, err := url.Parse(m.DocsURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Opaque != "" {
			errs = append(errs, fmt.Errorf("docs_url %q must be an https URL", m.DocsURL))
		}
	}
	if m.DocsReviewedAt != "" {
		if _, err := time.Parse("2006-01-02", m.DocsReviewedAt); err != nil {
			errs = append(errs, fmt.Errorf("docs_reviewed_at: %w", err))
		}
	}
	return errors.Join(errs...)
}

// IsLiveAllowed reports whether live connections may use this adapter.
func (m Manifest) IsLiveAllowed() bool { return m.LiveAllowed == nil || *m.LiveAllowed }

// Deadline returns the manifest deadline for an operation or def.
func (m Manifest) Deadline(op string, def time.Duration) time.Duration {
	if d, ok := m.Deadlines[op]; ok && d > 0 {
		return time.Duration(d)
	}
	return def
}

// Info builds AdapterInfo from the manifest.
func (m Manifest) Info() AdapterInfo {
	var reviewed time.Time
	if m.DocsReviewedAt != "" {
		reviewed, _ = time.Parse("2006-01-02", m.DocsReviewedAt)
	}
	return AdapterInfo{
		Code: m.Code, DisplayName: m.DisplayName, Version: m.Version, ContractVersion: m.Contract,
		ProviderAPIVersion: m.ProviderAPIVersion, DocsURL: m.DocsURL, DocsReviewedAt: reviewed,
		Maintainer: m.Maintainer, SecurityContact: m.SecurityContact, Maturity: m.Maturity,
	}
}

// WebhookCredential returns the name of the credential used for webhook verification.
func (m Manifest) WebhookCredential() string {
	for _, c := range m.Credentials {
		if c.Webhook {
			return c.Name
		}
	}
	return ""
}

// ManifestProvider is implemented by adapters that ship a manifest (all built-in adapters).
type ManifestProvider interface {
	Manifest() Manifest
}
