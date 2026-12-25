package connections

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/routing"
)

// config is the routing-relevant configuration of a connection, validated as a whole against
// the adapter's capabilities (create and PATCH).
type config struct {
	EnabledMethods map[sdk.MethodType][]string
	Currencies     []string
	Limits         map[sdk.MethodType]routing.AmountLimit
	Fees           []routing.FeeRule
	Settings       map[string]any
	Maintenance    []routing.Window
}

// parseEnabledMethods accepts the documented array form (["upi","card"]: every flow the
// adapter declares) and the object form ({"upi":["intent","qr"]}) that pins flows.
func parseEnabledMethods(raw json.RawMessage) (map[sdk.MethodType][]string, []issue) {
	raw = bytes.TrimSpace(raw)
	out := map[sdk.MethodType][]string{}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '[' {
		var list []string
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, []issue{{"enabled_methods", "invalid_type", "enabled_methods must be an array of method types or an object of method → flows"}}
		}
		for _, m := range list {
			if _, dup := out[sdk.MethodType(m)]; dup {
				return nil, []issue{{"enabled_methods", "duplicate", fmt.Sprintf("method %q listed twice", m)}}
			}
			out[sdk.MethodType(m)] = []string{}
		}
		return out, nil
	}
	var obj map[string][]string
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, []issue{{"enabled_methods", "invalid_type", "enabled_methods must be an array of method types or an object of method → flows"}}
	}
	for m, flows := range obj {
		if flows == nil {
			flows = []string{}
		}
		out[sdk.MethodType(m)] = flows
	}
	return out, nil
}

// defaultMethods enables every declared method with all its flows.
func defaultMethods(caps sdk.Capabilities) map[sdk.MethodType][]string {
	out := map[sdk.MethodType][]string{}
	for _, m := range caps.Methods {
		out[m.Type] = []string{}
	}
	return out
}

var currencyRe = regexp.MustCompile(`^[A-Z]{3}$`)

// checkConfig validates a configuration against the adapter capabilities and manifest. It
// normalises currencies to upper case in place.
func checkConfig(a *registry.Adapter, caps sdk.Capabilities, c *config) []issue {
	var issues []issue
	add := func(path, code, format string, args ...any) {
		issues = append(issues, issue{path, code, fmt.Sprintf(format, args...)})
	}
	if a.Manifest != nil && a.Manifest.SettingsSchema != nil {
		issues = append(issues, validateSettings(a.Manifest.SettingsSchema, c.Settings)...)
	} else {
		for k, v := range c.Settings {
			if fn, ok := coreSettings[k]; ok {
				issues = append(issues, fn("settings."+k, v)...)
			}
		}
	}
	if len(c.EnabledMethods) == 0 {
		add("enabled_methods", "required", "at least one payment method must be enabled")
	}
	methods := make([]string, 0, len(c.EnabledMethods))
	for m := range c.EnabledMethods {
		methods = append(methods, string(m))
	}
	sort.Strings(methods)
	for _, ms := range methods {
		m := sdk.MethodType(ms)
		path := "enabled_methods." + ms
		if !m.Valid() {
			add(path, "unknown_method", "unknown payment method type %q", ms)
			continue
		}
		mc, ok := caps.SupportsMethod(m, "")
		if !ok {
			add(path, "method_not_supported", "the %s adapter does not support %s", a.Info.Code, ms)
			continue
		}
		seen := map[string]bool{}
		for _, f := range c.EnabledMethods[m] {
			if seen[f] {
				add(path, "duplicate", "flow %q listed twice", f)
			}
			seen[f] = true
			if len(mc.Flows) > 0 && !slices.Contains(mc.Flows, f) {
				add(path, "flow_not_supported", "the %s adapter does not support the %s flow %q (supported: %s)", a.Info.Code, ms, f,
					strings.Join(mc.Flows, ", "))
			}
		}
	}
	if len(c.Currencies) == 0 {
		add("currencies", "required", "at least one currency is required")
	}
	seenCur := map[string]bool{}
	for i := range c.Currencies {
		cur := strings.ToUpper(strings.TrimSpace(c.Currencies[i]))
		c.Currencies[i] = cur
		path := fmt.Sprintf("currencies[%d]", i)
		switch {
		case !currencyRe.MatchString(cur) || !sdk.ValidCurrency(cur):
			add(path, "currency_invalid", "%q is not a supported ISO 4217 currency", c.Currencies[i])
		case seenCur[cur]:
			add(path, "duplicate", "currency %s listed twice", cur)
		case !caps.SupportsCurrency(cur):
			add(path, "currency_not_supported", "the %s adapter does not support %s", a.Info.Code, cur)
		}
		seenCur[cur] = true
	}
	for m, l := range c.Limits {
		path := "limits." + string(m)
		if !m.Valid() {
			add(path, "unknown_method", "unknown payment method type %q", m)
			continue
		}
		if _, ok := c.EnabledMethods[m]; !ok {
			add(path, "method_not_enabled", "limits are set for %s, which is not enabled", m)
		}
		if l.MinAmount < 0 || l.MaxAmount < 0 {
			add(path, "invalid_amount", "limits must be non-negative minor-unit amounts")
		}
		if l.MaxAmount > 0 && l.MinAmount > l.MaxAmount {
			add(path, "invalid_range", "min_amount is above max_amount")
		}
	}
	for i, f := range c.Fees {
		path := fmt.Sprintf("fees[%d]", i)
		if f.Method != "" && !f.Method.Valid() {
			add(path+".method", "unknown_method", "unknown payment method type %q", f.Method)
		}
		if f.PercentBPS < 0 || f.PercentBPS > 10000 || f.TaxBPS < 0 || f.TaxBPS > 10000 {
			add(path, "out_of_range", "percent_bps and tax_bps must be within 0..10000")
		}
		if f.Fixed < 0 || f.MinAmount < 0 || f.MaxAmount < 0 {
			add(path, "invalid_amount", "fee amounts must be non-negative minor units")
		}
		c.Fees[i].Currency = strings.ToUpper(f.Currency)
		if f.Currency != "" && !sdk.ValidCurrency(c.Fees[i].Currency) {
			add(path+".currency", "currency_invalid", "%q is not a supported currency", f.Currency)
		}
	}
	if len(c.Fees) > 200 {
		add("fees", "too_many", "at most 200 fee rules")
	}
	for i, w := range c.Maintenance {
		if w.Start.IsZero() || w.End.IsZero() || !w.End.After(w.Start.Time) {
			add(fmt.Sprintf("maintenance[%d]", i), "invalid_range", "maintenance windows need start before end")
		}
	}
	if len(c.Maintenance) > 50 {
		add("maintenance", "too_many", "at most 50 maintenance windows")
	}
	return issues
}

// checkCredentialFields validates credential names and values against the manifest. full
// requires every non-optional field (create), except a webhook secret the provider issues only
// once it has the webhook URL; otherwise only the given fields are checked (rotation of a subset).
func checkCredentialFields(a *registry.Adapter, env sdk.Environment, creds map[string]string, full bool) []issue {
	var issues []issue
	add := func(path, code, format string, args ...any) {
		issues = append(issues, issue{path, code, fmt.Sprintf(format, args...)})
	}
	names := make([]string, 0, len(creds))
	for k := range creds {
		names = append(names, k)
	}
	sort.Strings(names)
	var declared map[string]sdk.CredentialField
	if a.Manifest != nil {
		declared = map[string]sdk.CredentialField{}
		for _, f := range a.Manifest.Credentials {
			declared[f.Name] = f
		}
	}
	for _, k := range names {
		v := creds[k]
		path := "credentials." + k
		if declared != nil {
			if _, ok := declared[k]; !ok {
				add(path, "unknown_credential", "the %s adapter has no credential %q", a.Info.Code, k)
				continue
			}
		} else if !credentialNameRe.MatchString(k) {
			add(path, "invalid_name", "invalid credential name %q", k)
			continue
		}
		switch {
		case v == "":
			add(path, "required", "%s must not be empty", k)
		case len(v) > 8192:
			add(path, "too_long", "%s is longer than 8192 bytes", k)
		case !utf8.ValidString(v):
			add(path, "invalid_value", "%s must be valid UTF-8 text", k)
		default:
			if problem := declared[k].CheckFormat(env, v); problem != "" {
				label := declared[k].Label
				if label == "" {
					label = k
				}
				add(path, "invalid_format", "%s %s", label, problem)
			}
		}
	}
	if full {
		if declared != nil {
			for _, f := range a.Manifest.Credentials {
				if _, ok := creds[f.Name]; !ok && !f.Optional && !f.AfterWebhook {
					add("credentials."+f.Name, "required", "credential %s (%s) is required", f.Name, f.Label)
				}
			}
		} else if len(creds) == 0 {
			add("credentials", "required", "credentials are required")
		}
	}
	return issues
}

var credentialNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// fingerprintOf computes credential_fingerprint from the manifest's fingerprint field.
func fingerprintOf(a *registry.Adapter, creds map[string]string) (string, bool) {
	if a.Manifest == nil {
		return "", false
	}
	for _, f := range a.Manifest.Credentials {
		if f.Fingerprint {
			if v, ok := creds[f.Name]; ok {
				return registry.Fingerprint(v), true
			}
			return "", false
		}
	}
	return "", false
}

// credentialCheck is the outcome of the adapter's ValidateCredentials.
type credentialCheck struct {
	Status string // valid | invalid | unknown
	Issues []issue
}

// checkCredentials runs the adapter's ValidateCredentials under its deadline (05 §5.4,
// default 10 s). Adapter error text is never rendered: it may echo provider responses, and
// the conformance suite only guarantees it holds no secret (CNF-CRD-03), not that it is fit
// for display.
func checkCredentials(ctx context.Context, a *registry.Adapter, conn sdk.Connection) credentialCheck {
	d := 10 * time.Second
	if a.Manifest != nil {
		d = a.Manifest.Deadline("validate_credentials", d)
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	start := time.Now()
	err := a.Provider.ValidateCredentials(ctx, conn)
	registry.ObserveCall(a.Info.Code, "validate_credentials", start, err)
	if err == nil {
		return credentialCheck{Status: "valid"}
	}
	ae := sdk.AsAdapterError(err)
	code := ""
	if ae.ProviderCode != "" {
		code = " (provider code " + ae.ProviderCode + ")"
	}
	switch ae.Class {
	case sdk.ErrAuthentication:
		return credentialCheck{Status: "invalid", Issues: []issue{{Code: "authentication_failed",
			Message: "the provider rejected the credentials" + code}}}
	case sdk.ErrBadRequest:
		return credentialCheck{Status: "invalid", Issues: []issue{{Code: "configuration_rejected",
			Message: "the provider (or adapter) rejected the connection configuration" + code}}}
	case sdk.ErrUnsupported:
		return credentialCheck{Status: "unknown", Issues: []issue{{Code: "validation_unsupported",
			Message: "the adapter cannot check these credentials without a payment"}}}
	}
	return credentialCheck{Status: "unknown", Issues: []issue{{Code: "provider_unreachable",
		Message: "the credentials could not be checked: provider call failed (" + ae.Class.String() + ")"}}}
}

// capabilitiesFor derives capabilities for a (possibly not yet stored) configuration and
// cross-checks the adapter's optional interfaces (REQ-ADP-002).
func capabilitiesFor(ctx context.Context, a *registry.Adapter, conn sdk.Connection) (sdk.Capabilities, error) {
	caps, err := a.Provider.Capabilities(ctx, conn)
	if err != nil {
		return caps, err
	}
	return caps, sdk.CheckInterfaces(a.Provider, caps)
}

// settingsChecker is implemented by adapters that check setting values beyond their settings
// schema (Cashfree's hosted_checkout_url must be on a Cashfree host). It returns a message per
// invalid setting.
type settingsChecker interface {
	CheckSettings(conn sdk.Connection) map[string]string
}

// checkAdapterSettings runs the adapter's own settings check, if it has one.
func checkAdapterSettings(a *registry.Adapter, conn sdk.Connection) []issue {
	ch, ok := a.Provider.(settingsChecker)
	if !ok {
		return nil
	}
	bad := ch.CheckSettings(conn)
	var issues []issue
	for _, k := range slices.Sorted(maps.Keys(bad)) {
		issues = append(issues, issue{"settings." + k, "invalid_value", bad[k]})
	}
	return issues
}

// sensitiveSettingName: a setting whose value is not written to the audit log, should an adapter
// ever declare one (credentials live in the vault, never in settings).
func sensitiveSettingName(k string) bool {
	k = strings.ToLower(k)
	for _, w := range []string{"secret", "password", "token", "credential", "private", "api_key"} {
		if strings.Contains(k, w) {
			return true
		}
	}
	return false
}

// settingsDiff returns the settings that differ between old and new, with their old and new
// values (null for absent) for the audit log; a sensitive one is listed without values.
func settingsDiff(old, next map[string]any) map[string]any {
	out := map[string]any{}
	keys := map[string]bool{}
	for k := range old {
		keys[k] = true
	}
	for k := range next {
		keys[k] = true
	}
	for k := range keys {
		ov, oOK := old[k]
		nv, nOK := next[k]
		if oOK == nOK && string(mustJSON(ov)) == string(mustJSON(nv)) {
			continue
		}
		if sensitiveSettingName(k) {
			out[k] = map[string]any{"changed": true}
			continue
		}
		out[k] = map[string]any{"old": ov, "new": nv}
	}
	return out
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
