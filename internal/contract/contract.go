// Package contract checks real HTTP exchanges against api/openapi.yaml. Tests pass every request
// they make and the response they got to Check, so a field, status code or query parameter that
// the code and the contract do not agree on fails the test that met it.
//
// What Check requires:
//
//   - the operation exists in the contract and lists the response status;
//   - a JSON response matches the schema of that status. Response objects are closed here although
//     clients must ignore unknown fields: a field the contract does not describe is an error;
//   - when the server accepted the request (2xx), its JSON body and query parameters are
//     described by the contract too.
//
// It is test support: nothing in the server imports it. It implements the JSON Schema keywords
// api/openapi.yaml uses and refuses others, so a new keyword is never silently ignored.
package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// TB is the part of testing.TB Check uses.
type TB interface {
	Helper()
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// Exchange is one HTTP request and its response.
type Exchange struct {
	Method string
	// Target is the request path with its query string.
	Target string
	// Request is the request body (nil when there was none).
	Request []byte
	Status  int
	// ContentType is the response's Content-Type.
	ContentType string
	Response    []byte
}

// Check reports every difference between x and the contract. Requests outside /v1 and /health are
// pages and are not checked.
func Check(t TB, x Exchange) {
	t.Helper()
	s, err := Load()
	if err != nil {
		t.Fatalf("contract: %v", err)
		return
	}
	for _, p := range s.Check(x) {
		t.Errorf("contract: %s %s -> %d: %s", x.Method, x.Target, x.Status, p)
	}
}

// Spec is the parsed contract.
type Spec struct {
	doc  map[string]any
	ops  []*Operation
	mu   sync.Mutex
	seen map[string]bool // operations with a checked 2xx response
	res  map[string]*regexp.Regexp
}

// Operation is one method and path of the contract.
type Operation struct {
	Method, Path string
	// Query parameters by name, with their schemas.
	Query map[string]map[string]any
	// RequestSchema is the JSON request body schema (nil when the operation takes none).
	RequestSchema map[string]any
	raw           map[string]any
	match         *regexp.Regexp
	params        int
}

// Key is "METHOD /path/{param}".
func (o *Operation) Key() string { return o.Method + " " + o.Path }

var load = sync.OnceValues(func() (*Spec, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return nil, fmt.Errorf("cannot locate the source tree")
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "api", "openapi.yaml"))
	if err != nil {
		return nil, err
	}
	return Parse(b)
})

// Load parses api/openapi.yaml of this source tree, once per process.
func Load() (*Spec, error) { return load() }

var pathParam = regexp.MustCompile(`\\\{[^/]+?\\\}`)

// Parse reads an OpenAPI document.
func Parse(b []byte) (*Spec, error) {
	s := &Spec{seen: map[string]bool{}, res: map[string]*regexp.Regexp{}}
	if err := yaml.Unmarshal(b, &s.doc); err != nil {
		return nil, err
	}
	for path, item := range object(s.doc["paths"]) {
		shared := list(object(item)["parameters"])
		for method, raw := range object(item) {
			switch method {
			case "get", "post", "put", "patch", "delete":
			default:
				continue
			}
			o := &Operation{Method: strings.ToUpper(method), Path: path, raw: object(raw), Query: map[string]map[string]any{},
				params: strings.Count(path, "{"),
				match:  regexp.MustCompile("^" + pathParam.ReplaceAllString(regexp.QuoteMeta(path), "[^/]+") + "$")}
			for _, p := range slices.Concat(shared, list(o.raw["parameters"])) {
				if d := s.deref(object(p)); d["in"] == "query" {
					o.Query[fmt.Sprint(d["name"])] = object(d["schema"])
				}
			}
			content := object(object(o.raw["requestBody"])["content"])
			o.RequestSchema = object(object(content["application/json"])["schema"])
			s.ops = append(s.ops, o)
		}
	}
	// The most specific template wins: /v1/events/stream before /v1/events/{id}.
	slices.SortFunc(s.ops, func(a, b *Operation) int {
		if a.params != b.params {
			return a.params - b.params
		}
		return strings.Compare(a.Key(), b.Key())
	})
	if len(s.ops) == 0 {
		return nil, fmt.Errorf("the contract has no operations")
	}
	return s, nil
}

// Operations lists the contract's operations.
func (s *Spec) Operations() []*Operation { return s.ops }

// Covered reports whether a 2xx response of the operation was checked in this process.
func (s *Spec) Covered(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen[key]
}

func (s *Spec) find(method, path string) (op *Operation, known bool) {
	for _, o := range s.ops {
		if o.match.MatchString(path) {
			known = true
			if o.Method == method {
				return o, true
			}
		}
	}
	return nil, known
}

// Check returns the differences between x and the contract.
func (s *Spec) Check(x Exchange) []string {
	u, err := url.Parse(x.Target)
	if err != nil {
		return []string{err.Error()}
	}
	if !strings.HasPrefix(u.Path, "/v1/") && !strings.HasPrefix(u.Path, "/health/") {
		return nil
	}
	op, _ := s.find(x.Method, u.Path)
	if op == nil {
		if x.Status == 404 || x.Status == 405 || x.Method == "OPTIONS" {
			return nil // not an operation, and the server agrees
		}
		return []string{"the contract has no such operation"}
	}
	var out []string
	if x.Status < 300 {
		out = append(out, s.checkRequest(op, u.Query(), x.Request)...)
	}
	resp := s.deref(object(object(op.raw["responses"])[fmt.Sprint(x.Status)]))
	if resp == nil {
		// Refusals every operation shares (415, 413, 405, 503 ...) are described once, in the
		// contract's introduction.
		if slices.Contains([]int{405, 413, 415, 500, 503}, x.Status) {
			resp = map[string]any{"content": map[string]any{"application/json": map[string]any{
				"schema": map[string]any{"$ref": "#/components/schemas/Error"}}}}
		} else {
			return append(out, "the contract does not list this status: "+abbreviate(x.Response))
		}
	}
	content := object(resp["content"])
	if len(content) == 0 {
		if len(bytes.TrimSpace(x.Response)) > 0 {
			out = append(out, "the contract describes no body, got "+abbreviate(x.Response))
		}
	} else if media, _, _ := strings.Cut(x.ContentType, ";"); strings.TrimSpace(media) == "application/json" && content["application/json"] != nil {
		v, err := decode(x.Response)
		if err != nil {
			return append(out, "the response is not JSON: "+err.Error())
		}
		c := checker{s: s, closed: true}
		c.value("response", object(object(content["application/json"])["schema"]), v)
		out = append(out, c.problems...)
	} else if content[strings.TrimSpace(media)] == nil {
		out = append(out, fmt.Sprintf("the contract describes %v, got Content-Type %q", slices.Sorted(maps.Keys(content)), x.ContentType))
	}
	if x.Status < 300 && len(out) == 0 {
		s.mu.Lock()
		s.seen[op.Key()] = true
		s.mu.Unlock()
	}
	return out
}

func (s *Spec) checkRequest(op *Operation, q url.Values, body []byte) []string {
	var out []string
	for name := range q {
		if op.Query[name] == nil {
			out = append(out, "accepted a query parameter the contract does not describe: "+name)
		}
	}
	if len(bytes.TrimSpace(body)) == 0 || !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		return out
	}
	v, err := decode(body)
	if err != nil {
		return out // the server would have refused it
	}
	if len(op.RequestSchema) == 0 {
		if m, _ := v.(map[string]any); len(m) > 0 {
			out = append(out, "accepted a request body the contract does not describe: "+abbreviate(body))
		}
		return out
	}
	c := checker{s: s, closed: true}
	c.value("request", op.RequestSchema, v)
	return append(out, c.problems...)
}

// Validate checks a decoded or raw JSON document against a component schema. Closed refuses
// fields the schema does not describe.
func (s *Spec) Validate(component string, doc []byte, closed bool) []string {
	v, err := decode(doc)
	if err != nil {
		return []string{err.Error()}
	}
	c := checker{s: s, closed: closed}
	c.value(component, map[string]any{"$ref": "#/components/schemas/" + component}, v)
	return c.problems
}

// Resolve follows a schema's $ref.
func (s *Spec) Resolve(schema map[string]any) map[string]any { return s.deref(schema) }

func (s *Spec) deref(m map[string]any) map[string]any {
	for range 16 {
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		var v any = s.doc
		for part := range strings.SplitSeq(strings.TrimPrefix(ref, "#/"), "/") {
			v = object(v)[part]
		}
		if m = object(v); m == nil {
			panic("contract: dangling reference " + ref)
		}
	}
	panic("contract: reference cycle")
}

func decode(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	err := d.Decode(&v)
	return v, err
}

type checker struct {
	s *Spec
	// closed refuses fields the schema does not describe. branch lifts that for the outermost
	// object only: a branch of allOf describes a part of its fields.
	closed   bool
	branch   bool
	problems []string
}

func (c *checker) add(at, format string, args ...any) {
	c.problems = append(c.problems, at+": "+fmt.Sprintf(format, args...))
}

// keywords this validator implements, or that do not constrain a value.
var keywords = map[string]bool{"$ref": true, "type": true, "properties": true, "required": true, "additionalProperties": true,
	"items": true, "enum": true, "const": true, "oneOf": true, "anyOf": true, "allOf": true, "pattern": true, "format": true,
	"minimum": true, "maximum": true, "minLength": true, "maxLength": true, "minItems": true, "maxItems": true, "uniqueItems": true,
	"minProperties": true, "maxProperties": true, "propertyNames": true,
	"title": true, "description": true, "default": true, "example": true, "examples": true, "deprecated": true, "readOnly": true,
	"writeOnly": true, "contentMediaType": true, "$comment": true,
	"$schema": true, "$id": true, "$defs": true}

func (c *checker) value(at string, schema map[string]any, v any) {
	schema = c.s.deref(schema)
	branch := c.branch
	c.branch = false
	for k := range schema {
		if !keywords[k] && !strings.HasPrefix(k, "x-") {
			c.add(at, "the contract uses the schema keyword %q, which internal/contract does not implement", k)
		}
	}
	for _, sub := range list(schema["allOf"]) {
		b := checker{s: c.s, closed: c.closed, branch: true}
		b.value(at, object(sub), v)
		c.problems = append(c.problems, b.problems...)
	}
	for _, k := range []string{"oneOf", "anyOf"} {
		subs := list(schema[k])
		if len(subs) == 0 {
			continue
		}
		var matched int
		var best []string
		for _, sub := range subs {
			b := checker{s: c.s, closed: c.closed}
			b.value(at, object(sub), v)
			if len(b.problems) == 0 {
				matched++
			} else if best == nil || len(b.problems) < len(best) {
				best = b.problems
			}
		}
		if matched == 0 {
			c.problems = append(c.problems, best...)
		} else if k == "oneOf" && matched > 1 {
			c.add(at, "matches %d branches of oneOf", matched)
		}
	}
	if types := typesOf(schema); len(types) > 0 && !slices.ContainsFunc(types, func(t string) bool { return isType(t, v) }) {
		c.add(at, "want %s, got %s", strings.Join(types, " or "), short(v))
		return
	}
	if e := list(schema["enum"]); len(e) > 0 && !slices.ContainsFunc(e, func(x any) bool { return scalar(x) == scalar(v) }) {
		c.add(at, "%s is not one of the documented values %v", short(v), e)
	}
	if k, ok := schema["const"]; ok && scalar(k) != scalar(v) {
		c.add(at, "want %v, got %s", k, short(v))
	}
	switch v := v.(type) {
	case string:
		c.text(at, schema, v)
	case json.Number:
		n, _ := new(big.Float).SetString(v.String())
		if lo, ok := number(schema["minimum"]); ok && n != nil && n.Cmp(lo) < 0 {
			c.add(at, "%s is below the minimum %v", v, schema["minimum"])
		}
		if hi, ok := number(schema["maximum"]); ok && n != nil && n.Cmp(hi) > 0 {
			c.add(at, "%s is above the maximum %v", v, schema["maximum"])
		}
	case []any:
		if n, ok := schema["minItems"].(int); ok && len(v) < n {
			c.add(at, "has %d items, the minimum is %d", len(v), n)
		}
		if n, ok := schema["maxItems"].(int); ok && len(v) > n {
			c.add(at, "has %d items, the maximum is %d", len(v), n)
		}
		if schema["uniqueItems"] == true {
			seen := map[string]bool{}
			for _, e := range v {
				b, _ := json.Marshal(e)
				if seen[string(b)] {
					c.add(at, "repeats %s", short(e))
				}
				seen[string(b)] = true
			}
		}
		if items := object(schema["items"]); items != nil {
			for i, e := range v {
				c.value(fmt.Sprintf("%s[%d]", at, i), items, e)
			}
		}
	case map[string]any:
		c.object(at, schema, v, branch)
	}
}

func (c *checker) object(at string, schema, v map[string]any, branch bool) {
	for _, r := range list(schema["required"]) {
		if _, ok := v[fmt.Sprint(r)]; !ok {
			c.add(at, "required field %v is missing", r)
		}
	}
	if n, ok := schema["minProperties"].(int); ok && len(v) < n {
		c.add(at, "has %d fields, the minimum is %d", len(v), n)
	}
	if n, ok := schema["maxProperties"].(int); ok && len(v) > n {
		c.add(at, "has %d fields, the maximum is %d", len(v), n)
	}
	props := c.s.properties(schema)
	composed := schema["oneOf"] != nil || schema["anyOf"] != nil // those branches checked the fields
	for _, name := range slices.Sorted(maps.Keys(v)) {
		where := at + "." + name
		if names := object(schema["propertyNames"]); names != nil {
			c.value(where+" (name)", names, name)
		}
		if p, ok := object(schema["properties"])[name]; ok {
			c.value(where, object(p), v[name])
			continue
		}
		if props[name] {
			continue // a branch of allOf checks it
		}
		switch extra := schema["additionalProperties"].(type) {
		case bool:
			if !extra {
				c.add(where, "the contract does not describe this field (value %s)", short(v[name]))
			}
		case map[string]any:
			c.value(where, extra, v[name])
		default:
			if c.closed && !branch && len(props) > 0 && !composed {
				c.add(where, "the contract does not describe this field (value %s)", short(v[name]))
			}
		}
	}
}

// properties lists the fields a schema and the branches of its allOf describe.
func (s *Spec) properties(schema map[string]any) map[string]bool {
	out := map[string]bool{}
	for name := range object(schema["properties"]) {
		out[name] = true
	}
	for _, sub := range list(schema["allOf"]) {
		maps.Copy(out, s.properties(s.deref(object(sub))))
	}
	return out
}

// timestamps are RFC 3339 UTC with milliseconds (spec 04 §4.1).
var timestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$`)

func (c *checker) text(at string, schema map[string]any, v string) {
	n := utf8.RuneCountInString(v)
	if lo, ok := schema["minLength"].(int); ok && n < lo {
		c.add(at, "%s is shorter than %d characters", short(v), lo)
	}
	if hi, ok := schema["maxLength"].(int); ok && n > hi {
		c.add(at, "%s is longer than %d characters", short(v), hi)
	}
	if p, ok := schema["pattern"].(string); ok && !c.s.pattern(p).MatchString(v) {
		c.add(at, "%s does not match %s", short(v), p)
	}
	ok := true
	switch format := schema["format"]; format {
	case nil:
	case "date-time":
		_, err := time.Parse(time.RFC3339Nano, v)
		ok = err == nil && timestamp.MatchString(v)
		if !strings.HasPrefix(at, "request") && ok { // what the server writes has one format
			ok = strings.HasSuffix(v, "Z") && len(v) == len("2026-12-01T00:00:00.000Z")
		}
	case "date":
		_, err := time.Parse(time.DateOnly, v)
		ok = err == nil
	case "uri":
		u, err := url.Parse(v)
		ok = err == nil && u.IsAbs()
	case "email":
		a, err := mail.ParseAddress(v)
		ok = (err == nil && a.Address == v) || (strings.Contains(v, "@") && strings.Contains(v, "*")) // masked
	case "ip":
		_, err := netip.ParseAddr(v)
		ok = err == nil
	default:
		c.add(at, "the contract uses the format %v, which internal/contract does not implement", format)
	}
	if !ok {
		c.add(at, "%s is not a valid %v", short(v), schema["format"])
	}
}

func (s *Spec) pattern(p string) *regexp.Regexp {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.res[p] == nil {
		s.res[p] = regexp.MustCompile(p)
	}
	return s.res[p]
}

func typesOf(schema map[string]any) []string {
	switch t := schema["type"].(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, len(t))
		for i := range t {
			out[i] = fmt.Sprint(t[i])
		}
		return out
	}
	return nil
}

func isType(t string, v any) bool {
	switch v := v.(type) {
	case nil:
		return t == "null"
	case bool:
		return t == "boolean"
	case string:
		return t == "string"
	case json.Number:
		return t == "number" || t == "integer" && !strings.ContainsAny(v.String(), ".eE")
	case []any:
		return t == "array"
	case map[string]any:
		return t == "object"
	}
	return false
}

func number(v any) (*big.Float, bool) {
	if v == nil {
		return nil, false
	}
	return new(big.Float).SetString(fmt.Sprint(v))
}

// scalar renders a YAML or JSON scalar for comparison (YAML reads a bare date as a time).
func scalar(v any) string {
	if t, ok := v.(time.Time); ok {
		return "string " + t.Format(time.DateOnly)
	}
	switch v.(type) {
	case string:
		return fmt.Sprintf("string %v", v)
	}
	return fmt.Sprintf("%v", v)
}

func short(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return abbreviate(b)
}

func abbreviate(b []byte) string {
	if b = bytes.TrimSpace(b); len(b) > 200 {
		return string(b[:200]) + "..."
	}
	return string(b)
}

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }
func list(v any) []any            { l, _ := v.([]any); return l }
