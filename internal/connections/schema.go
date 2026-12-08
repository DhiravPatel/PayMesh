package connections

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// coreSettings are connection settings owned by the core rather than the adapter: they are
// accepted on every connection whatever the adapter's settings_schema declares.
// wallets / bnpl_providers list the wallet and BNPL providers a connection offers
// (docs/dev/IMPLEMENTATION_NOTES.md §9, eligible_methods[].providers). The others belong to
// reconciliation (docs/guides/payouts.md).
var coreSettings = map[string]func(path string, v any) []issue{
	"wallets":        stringList,
	"bnpl_providers": stringList,

	"settlement_days":         wholeNumber(1, 364),
	"recon_fee_tolerance":     wholeNumber(0, 1_000_000_000),
	"recon_fee_tolerance_bps": wholeNumber(0, 10_000),
}

// reconSettings never reach the provider, so changing one keeps the connection check.
var reconSettings = []string{"settlement_days", "recon_fee_tolerance", "recon_fee_tolerance_bps"}

// providerSettings returns the settings without reconSettings, as JSON.
func providerSettings(settings map[string]any) string {
	m := make(map[string]any, len(settings))
	for k, v := range settings {
		if !slices.Contains(reconSettings, k) {
			m[k] = v
		}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func wholeNumber(low, high float64) func(string, any) []issue {
	return func(path string, v any) []issue {
		n, ok := number(v)
		if !ok || n != math.Trunc(n) {
			return []issue{{path, "invalid_type", path + " must be a whole number"}}
		}
		if n < low || n > high {
			return []issue{{path, "out_of_range", fmt.Sprintf("%s must be within %.0f..%.0f", path, low, high)}}
		}
		return nil
	}
}

func stringList(path string, v any) []issue {
	list, ok := v.([]any)
	if !ok {
		return []issue{{path, "invalid_type", path + " must be an array of strings"}}
	}
	for i, e := range list {
		if s, ok := e.(string); !ok || strings.TrimSpace(s) == "" || len(s) > 64 {
			return []issue{{fmt.Sprintf("%s[%d]", path, i), "invalid_value", path + " entries must be non-empty strings of at most 64 characters"}}
		}
	}
	return nil
}

// issue is one validation problem, rendered as {path, code, message}.
type issue struct {
	Path    string `json:"path,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// validateSettings checks connection settings against an adapter's settings_schema.
//
// Manifests use a small JSON Schema subset (05 §5.5): type, properties, required, enum,
// pattern, minimum, maximum, minLength, maxLength, items, additionalProperties, default and
// description. Those keywords are enforced; unknown keywords are ignored.
//
// Two deliberate leniencies keep the API usable with the adapter contract, which hands
// settings to adapters as strings (sdk.Connection.Settings is map[string]string):
//   - a property declared "type: string" (or with an all-string enum) also accepts a JSON
//     boolean or number whose string form is valid ("upi_collect": true ≡ "true");
//   - a property declared "type: object" also accepts a string holding a JSON object (the
//     form the registry passes to the adapter).
//
// Unlike plain JSON Schema, keys not declared in the schema are rejected unless the schema
// sets additionalProperties: true, mirroring the API's strict unknown-field rule (04 §4.1) and
// catching typos that would otherwise be silently ignored by the adapter. Core settings
// (coreSettings) are always accepted.
func validateSettings(schema map[string]any, settings map[string]any) []issue {
	var issues []issue
	props, _ := schema["properties"].(map[string]any)
	additional := false
	if b, ok := schema["additionalProperties"].(bool); ok {
		additional = b
	}
	keys := make([]string, 0, len(settings))
	for k := range settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := settings[k]
		path := "settings." + k
		if fn, ok := coreSettings[k]; ok {
			issues = append(issues, fn(path, v)...)
			continue
		}
		ps, declared := props[k].(map[string]any)
		if !declared {
			if !additional {
				issues = append(issues, issue{path, "unknown_setting", fmt.Sprintf("setting %q is not declared by the adapter", k)})
			}
			continue
		}
		issues = append(issues, checkValue(path, ps, v)...)
	}
	for _, r := range requiredList(schema) {
		if v, ok := settings[r]; !ok || v == nil || v == "" {
			issues = append(issues, issue{"settings." + r, "required", fmt.Sprintf("setting %q is required", r)})
		}
	}
	return issues
}

func requiredList(schema map[string]any) []string {
	var out []string
	switch rs := schema["required"].(type) {
	case []any:
		for _, r := range rs {
			if s, ok := r.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, rs...)
	}
	return out
}

// schemaType returns the declared type, inferring "string" from an all-string enum.
func schemaType(s map[string]any) string {
	if t, ok := s["type"].(string); ok {
		return t
	}
	if enum, ok := s["enum"].([]any); ok && len(enum) > 0 {
		for _, e := range enum {
			if _, isStr := e.(string); !isStr {
				return ""
			}
		}
		return "string"
	}
	return ""
}

func checkValue(path string, s map[string]any, v any) []issue {
	if v == nil {
		return []issue{{path, "invalid_value", path + " must not be null"}}
	}
	switch schemaType(s) {
	case "string":
		str, ok := scalarString(v)
		if !ok {
			return []issue{{path, "invalid_type", path + " must be a string"}}
		}
		return checkString(path, s, str)
	case "boolean":
		switch t := v.(type) {
		case bool:
		case string:
			if t != "true" && t != "false" {
				return []issue{{path, "invalid_type", path + " must be a boolean"}}
			}
		default:
			return []issue{{path, "invalid_type", path + " must be a boolean"}}
		}
	case "number", "integer":
		n, ok := number(v)
		if !ok || (schemaType(s) == "integer" && n != math.Trunc(n)) {
			return []issue{{path, "invalid_type", path + " must be a " + schemaType(s)}}
		}
		if lo, ok := number(s["minimum"]); ok && n < lo {
			return []issue{{path, "out_of_range", fmt.Sprintf("%s must be at least %v", path, lo)}}
		}
		if hi, ok := number(s["maximum"]); ok && n > hi {
			return []issue{{path, "out_of_range", fmt.Sprintf("%s must be at most %v", path, hi)}}
		}
	case "object":
		obj, ok := v.(map[string]any)
		if str, isStr := v.(string); isStr {
			if err := json.Unmarshal([]byte(str), &obj); err != nil || obj == nil {
				return []issue{{path, "invalid_type", path + " must be an object (or a string holding a JSON object)"}}
			}
			ok = true
		}
		if !ok {
			return []issue{{path, "invalid_type", path + " must be an object"}}
		}
		props, _ := s["properties"].(map[string]any)
		var out []issue
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			ps, declared := props[k].(map[string]any)
			if !declared {
				if b, isBool := s["additionalProperties"].(bool); props != nil && (!isBool || !b) {
					out = append(out, issue{path + "." + k, "unknown_setting", fmt.Sprintf("%q is not a known field of %s", k, path)})
				}
				continue
			}
			out = append(out, checkValue(path+"."+k, ps, obj[k])...)
		}
		for _, r := range requiredList(s) {
			if _, ok := obj[r]; !ok {
				out = append(out, issue{path + "." + r, "required", fmt.Sprintf("%s.%s is required", path, r)})
			}
		}
		return out
	case "array":
		list, ok := v.([]any)
		if !ok {
			return []issue{{path, "invalid_type", path + " must be an array"}}
		}
		if items, ok := s["items"].(map[string]any); ok {
			var out []issue
			for i, e := range list {
				out = append(out, checkValue(fmt.Sprintf("%s[%d]", path, i), items, e)...)
			}
			return out
		}
	}
	if enum, ok := s["enum"].([]any); ok && schemaType(s) != "string" {
		for _, e := range enum {
			if fmt.Sprint(e) == fmt.Sprint(v) {
				return nil
			}
		}
		return []issue{{path, "invalid_value", fmt.Sprintf("%s must be one of %v", path, enum)}}
	}
	return nil
}

func checkString(path string, s map[string]any, str string) []issue {
	if len(str) > 2048 {
		return []issue{{path, "too_long", path + " must be at most 2048 characters"}}
	}
	if enum, ok := s["enum"].([]any); ok {
		found := false
		for _, e := range enum {
			if fmt.Sprint(e) == str {
				found = true
				break
			}
		}
		if !found {
			return []issue{{path, "invalid_value", fmt.Sprintf("%s must be one of %v", path, enum)}}
		}
	}
	if p, ok := s["pattern"].(string); ok && str != "" {
		re, err := regexp.Compile(p)
		if err == nil && !re.MatchString(str) {
			return []issue{{path, "invalid_value", fmt.Sprintf("%s does not match the required pattern", path)}}
		}
	}
	if n, ok := number(s["minLength"]); ok && float64(len(str)) < n {
		return []issue{{path, "too_short", fmt.Sprintf("%s must be at least %v characters", path, n)}}
	}
	if n, ok := number(s["maxLength"]); ok && float64(len(str)) > n {
		return []issue{{path, "too_long", fmt.Sprintf("%s must be at most %v characters", path, n)}}
	}
	return nil
}

// scalarString renders a JSON scalar the way the registry hands it to adapters.
func scalarString(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case bool:
		return strconv.FormatBool(t), true
	case json.Number:
		return t.String(), true
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case int:
		return strconv.Itoa(t), true
	case int64:
		return strconv.FormatInt(t, 10), true
	}
	return "", false
}

func number(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case uint64:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(t, 64)
		return f, err == nil
	}
	return 0, false
}
