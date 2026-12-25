package docscheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/paymesh/paymesh/internal/webhooks"
)

// ---------------------------------------------------------------------------------------------
// (a) Relative links

var (
	inlineLink = regexp.MustCompile(`\]\(\s*(<[^>]*>|[^()\s]+)(?:\s+(?:"[^"]*"|'[^']*'))?\s*\)`)
	refLink    = regexp.MustCompile(`^ {0,3}\[[^\]]+\]:\s*(<[^>]*>|\S+)`)
	urlScheme  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
)

// TestMarkdownLinks: every relative link in the Markdown documents points to an existing file or
// directory, and a #fragment on a link to a Markdown file names one of its headings.
func TestMarkdownLinks(t *testing.T) {
	root := repoRoot(t)
	docs := loadDocs(t)
	byPath := map[string]*doc{}
	for _, d := range docs {
		byPath[d.rel] = d
	}
	anchorCache := map[string]map[string]bool{}
	anchorsOf := func(rel string) (map[string]bool, error) {
		if a, ok := anchorCache[rel]; ok {
			return a, nil
		}
		d := byPath[rel]
		if d == nil { // a Markdown file outside the checked set
			b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				return nil, err
			}
			d = &doc{rel: rel, lines: strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")}
			scanMarkdown(d)
		}
		anchorCache[rel] = anchors(d)
		return anchorCache[rel], nil
	}

	_, err := os.Stat(filepath.Join(root, "ee"))
	eeDeleted := os.IsNotExist(err)

	var problems []string
	links := 0
	for _, d := range docs {
		if d.html {
			continue
		}
		for i, line := range d.prose {
			var targets []string
			for _, m := range inlineLink.FindAllStringSubmatch(line, -1) {
				targets = append(targets, m[1])
			}
			if m := refLink.FindStringSubmatch(line); m != nil {
				targets = append(targets, m[1])
			}
			for _, raw := range targets {
				target := strings.TrimSuffix(strings.TrimPrefix(raw, "<"), ">")
				if urlScheme.MatchString(target) || strings.HasPrefix(target, "//") {
					continue // absolute URL
				}
				links++
				p, frag, _ := strings.Cut(target, "#")
				p, _, _ = strings.Cut(p, "?")
				if u, err := url.PathUnescape(p); err == nil {
					p = u
				}
				rel := d.rel
				switch {
				case p == "":
				case strings.HasPrefix(p, "/"):
					rel = path.Clean(strings.TrimPrefix(p, "/"))
				default:
					rel = path.Join(path.Dir(d.rel), p)
				}
				if rel == ".." || strings.HasPrefix(rel, "../") {
					problems = append(problems, d.at(i+1)+": link "+raw+" leaves the repository")
					continue
				}
				st, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
				if err != nil {
					if eeDeleted && (rel == "ee" || strings.HasPrefix(rel, "ee/")) {
						continue // CI's Community build check deletes ee/ before running the tests (REQ-ED-001)
					}
					problems = append(problems, d.at(i+1)+": link "+raw+": "+rel+" does not exist")
					continue
				}
				if frag == "" || st.IsDir() || !strings.HasSuffix(rel, ".md") {
					continue
				}
				a, err := anchorsOf(rel)
				if err != nil {
					problems = append(problems, d.at(i+1)+": link "+raw+": "+err.Error())
					continue
				}
				if !a[frag] {
					problems = append(problems, d.at(i+1)+": link "+raw+": "+rel+" has no heading with anchor #"+frag)
				}
			}
		}
	}
	if links < 100 {
		t.Fatalf("found only %d relative links; the link pattern no longer matches the documents", links)
	}
	t.Logf("checked %d relative links", links)
	report(t, "broken relative links in the documentation", problems)
}

// ---------------------------------------------------------------------------------------------
// (b) Environment variables
//
// Source of truth: a PAYMESH_* variable "exists" when code reads it:
//
//   - Go (every .go file of the repository, tests and the sdks/go module included): a string
//     literal that is exactly the variable name (os.Getenv("PAYMESH_X"), const envX =
//     "PAYMESH_X", t.Setenv(...)), or a key read by the internal/config loader
//     (l.get("HTTP_ADDR", ...) reads PAYMESH_HTTP_ADDR);
//   - deployment files and scripts (deploy/** except Markdown, Makefile, scripts/**, the k6 load
//     scripts under test/load): an expansion ($PAYMESH_X, ${PAYMESH_X...}, $(PAYMESH_X),
//     {$PAYMESH_X} in the Caddyfile, __ENV.PAYMESH_X in k6). An assignment alone does not count.
//
// In the other direction, every variable the internal/config loader reads must be documented in
// docs/reference/configuration.md.

var (
	envName       = regexp.MustCompile(`\bPAYMESH_[A-Z0-9_]*[A-Z0-9]\b`)
	envNameExact  = regexp.MustCompile(`^PAYMESH_[A-Z0-9_]*[A-Z0-9]$`)
	envExpansion  = regexp.MustCompile(`(?:\$\{?|\$\(|__ENV\.)(PAYMESH_[A-Z0-9_]*[A-Z0-9])\b`)
	configKeyName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*[A-Z0-9]$`)

	// The loader methods of internal/config (loader.get, .boolean, .integer, .duration).
	configLoaderMethods = []string{"get", "boolean", "integer", "duration"}

	// Variables the documents may name although no code reads them. Keep this short: each entry
	// needs a reason, and an entry that is no longer needed fails the test.
	envAllowed = map[string]string{}
)

const configDoc = "docs/reference/configuration.md"

func TestEnvironmentVariables(t *testing.T) {
	root := repoRoot(t)
	docs := loadDocs(t)
	read, err := envReadByCode(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := envReadByConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg) < 20 {
		t.Fatalf("found only %d variables read by internal/config; the loader pattern in this test is out of date", len(cfg))
	}
	for v := range cfg {
		read[v] = true
	}

	var problems []string
	mentioned := map[string]bool{}
	var configText string
	for _, d := range docs {
		if d.rel == configDoc {
			configText = strings.Join(d.lines, "\n")
		}
		for i, line := range d.lines {
			for _, v := range envName.FindAllString(line, -1) {
				mentioned[v] = true
				if !read[v] && envAllowed[v] == "" {
					problems = append(problems, d.at(i+1)+": "+v+" is not read by the code (no Go literal, config key, or expansion in deploy/, scripts/, Makefile, test/load)")
				}
			}
		}
	}
	if configText == "" {
		t.Fatalf("%s not found among the checked documents", configDoc)
	}
	documented := map[string]bool{}
	for _, v := range envName.FindAllString(configText, -1) {
		documented[v] = true
	}
	for v := range cfg {
		if !documented[v] {
			problems = append(problems, "internal/config reads "+v+" but "+configDoc+" does not document it")
		}
	}
	t.Logf("checked %d variable names against %d read by code, %d of them by internal/config", len(mentioned), len(read), len(cfg))
	for v, why := range envAllowed {
		if read[v] || !mentioned[v] {
			problems = append(problems, "tools/docscheck: envAllowed entry "+v+" ("+why+") is no longer needed; remove it")
		}
	}
	report(t, "environment variable mismatches between documentation and code", problems)
}

// envReadByCode returns the PAYMESH_* names read by Go code (exact string literals) and expanded
// in deployment files and scripts.
func envReadByCode(root string) (map[string]bool, error) {
	read := map[string]bool{}
	self := filepath.ToSlash(filepath.Join("tools", "docscheck"))
	var files []string
	if err := walkFiles(root, ".", func(rel string) { files = append(files, rel) }); err != nil {
		return nil, err
	}
	for _, rel := range files {
		isGo := strings.HasSuffix(rel, ".go")
		isScript := !strings.HasSuffix(rel, ".md") && (strings.HasPrefix(rel, "deploy/") || strings.HasPrefix(rel, "scripts/") ||
			rel == "Makefile" || strings.HasPrefix(rel, "test/load/") && strings.HasSuffix(rel, ".js"))
		if (!isGo && !isScript) || strings.HasPrefix(rel, "web/") || strings.HasPrefix(rel, self+"/") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		if isScript {
			for _, m := range envExpansion.FindAllStringSubmatch(string(src), -1) {
				read[m[1]] = true
			}
			continue
		}
		var s scanner.Scanner
		fset := token.NewFileSet()
		s.Init(fset.AddFile(rel, -1, len(src)), src, nil, 0)
		for {
			_, tok, lit := s.Scan()
			if tok == token.EOF {
				break
			}
			if tok != token.STRING {
				continue
			}
			if v, err := strconv.Unquote(lit); err == nil && envNameExact.MatchString(v) {
				read[v] = true
			}
		}
	}
	return read, nil
}

// envReadByConfig returns the variables read by internal/config: loader calls with a literal key
// (prefixed with PAYMESH_) and literal PAYMESH_* names passed to any function (PAYMESH_CONFIG_FILE).
func envReadByConfig(root string) (map[string]bool, error) {
	out := map[string]bool{}
	fset := token.NewFileSet()
	pkgDir := filepath.Join(root, "internal", "config")
	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(pkgDir, e.Name()), nil, 0)
		if err != nil {
			return nil, err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			v, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && slices.Contains(configLoaderMethods, sel.Sel.Name) && configKeyName.MatchString(v) {
				out["PAYMESH_"+v] = true
			} else if envNameExact.MatchString(v) {
				out[v] = true
			}
			return true
		})
	}
	return out, nil
}

// ---------------------------------------------------------------------------------------------
// (c) CLI commands
//
// Source of truth: the dispatcher's own tables in cmd/paymesh, read from the source: the
// command{...} entries returned by commands() (top-level commands) and the verb map literal
// passed to every subcommand(ctx, "<group>", args, map[...]{...}) call. A dispatch site that
// cannot be read this way fails the test instead of being skipped.

var (
	cliWord = regexp.MustCompile(`^[a-z][a-z0-9-]*(?:\|[a-z][a-z0-9-]*)*$`)
	// A "paymesh" token after one of these is an argument (user, database, namespace, compose
	// service), not the binary: `sudo -u paymesh sh`, `docker compose logs paymesh`. (In
	// `docker compose exec paymesh paymesh doctor` the service name is skipped because the next
	// word is the binary.)
	cliNotBinaryAfter = []string{"-u", "-g", "-o", "-U", "-d", "-n", "--user", "--group", "--owner", "--username", "--dbname",
		"--namespace", "logs", "up", "restart", "stop", "start", "pull", "ps", "rm", "kill", "top", "useradd", "groupadd"}
	// A shell comment in a code line: "#" at the start or after white space.
	shellComment = regexp.MustCompile(`(?:^|\s)#.*$`)
)

// Top-level words the dispatcher accepts before its command table (run in cmd/paymesh/main.go).
var cliBuiltins = []string{"help"}

func TestCLICommands(t *testing.T) {
	root := repoRoot(t)
	top, groups, err := cliCommands(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(top) < 10 || len(groups) < 5 {
		t.Fatalf("read %d commands and %d subcommand tables from cmd/paymesh; the dispatch pattern changed", len(top), len(groups))
	}
	for _, b := range cliBuiltins {
		top[b] = true
	}
	var problems []string
	uses := 0
	for _, d := range loadDocs(t) {
		for _, f := range d.code {
			for _, words := range cliInvocations(f.text) {
				uses++
				cmd := words[0]
				if !top[cmd] {
					problems = append(problems, d.at(f.line)+": `paymesh "+cmd+"`: no such command")
					continue
				}
				// Walk down the subcommand tables: "sandbox" -> "sandbox clock" -> show|advance.
				group := cmd
				for _, w := range words[1:] {
					verbs, ok := groups[group]
					if !ok || !cliWord.MatchString(w) {
						break
					}
					for _, v := range strings.Split(w, "|") {
						if !verbs[v] {
							problems = append(problems, d.at(f.line)+": `paymesh "+group+" "+v+"`: no such subcommand (have "+keys(verbs)+")")
						}
					}
					if strings.Contains(w, "|") {
						break
					}
					group += " " + w
				}
			}
		}
	}
	if uses < 50 {
		t.Fatalf("found only %d paymesh invocations in the documents; the invocation pattern no longer matches", uses)
	}
	t.Logf("checked %d paymesh invocations against %d commands and %d subcommand tables", uses, len(top), len(groups))
	report(t, "CLI commands in the documentation that cmd/paymesh does not have", problems)
}

// cliInvocations returns the words after each `paymesh` binary token in a line of code (shell
// comments removed): the command and up to two following words.
func cliInvocations(line string) [][]string {
	fields := strings.Fields(shellComment.ReplaceAllString(line, ""))
	words := make([]string, len(fields))
	for i, f := range fields {
		words[i] = strings.Trim(f, "\"'`$();,")
	}
	var out [][]string
	for i, w := range words {
		if w != "paymesh" && !strings.HasSuffix(w, "/paymesh") {
			continue
		}
		if i > 0 && slices.Contains(cliNotBinaryAfter, words[i-1]) {
			continue
		}
		if i+1 >= len(words) || words[i+1] == "paymesh" || !cliWord.MatchString(words[i+1]) || strings.Contains(words[i+1], "|") {
			continue
		}
		end := min(i+4, len(words))
		out = append(out, words[i+1:end])
	}
	return out
}

// cliCommands reads the command tables of cmd/paymesh: top-level command names and, per group
// ("routing", "sandbox clock"), its verbs. Both edition files are read, so a verb of either
// edition counts.
func cliCommands(root string) (map[string]bool, map[string]map[string]bool, error) {
	dir := filepath.Join(root, "cmd", "paymesh")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	top := map[string]bool{}
	groups := map[string]map[string]bool{}
	var bad []string
	fset := token.NewFileSet()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, 0)
		if err != nil {
			return nil, nil, err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Name.Name == "commands" && n.Recv == nil {
					for _, name := range commandNames(n) {
						top[name] = true
					}
				}
			case *ast.CallExpr:
				id, ok := n.Fun.(*ast.Ident)
				if !ok || id.Name != "subcommand" {
					return true
				}
				group, verbs := subcommandTable(n)
				if group == "" || len(verbs) == 0 {
					bad = append(bad, fset.Position(n.Pos()).String())
					return true
				}
				if groups[group] == nil {
					groups[group] = map[string]bool{}
				}
				for _, v := range verbs {
					groups[group][v] = true
				}
			}
			return true
		})
	}
	if len(bad) > 0 {
		return nil, nil, fmt.Errorf("cannot read the verb table of subcommand() at %s: want subcommand(ctx, \"<group>\", args, map[...]{\"<verb>\": ...}) with literal names",
			strings.Join(bad, ", "))
	}
	for g := range groups {
		if first, _, _ := strings.Cut(g, " "); !top[first] {
			return nil, nil, fmt.Errorf("subcommand group %q has no top-level command in commands()", g)
		}
	}
	return top, groups, nil
}

// commandNames returns the first field of every command{...} literal in commands().
func commandNames(fn *ast.FuncDecl) []string {
	var names []string
	ast.Inspect(fn, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if at, ok := cl.Type.(*ast.ArrayType); ok {
			if id, ok := at.Elt.(*ast.Ident); ok && id.Name == "command" {
				for _, el := range cl.Elts {
					if c, ok := el.(*ast.CompositeLit); ok && len(c.Elts) > 0 {
						if v := stringLit(c.Elts[0]); v != "" {
							names = append(names, v)
						}
					}
				}
				return false
			}
		}
		return true
	})
	return names
}

// subcommandTable reads subcommand(ctx, "<group>", args, map[string]...{"verb": fn, ...}).
func subcommandTable(call *ast.CallExpr) (string, []string) {
	if len(call.Args) != 4 {
		return "", nil
	}
	group := stringLit(call.Args[1])
	cl, ok := call.Args[3].(*ast.CompositeLit)
	if !ok {
		return group, nil
	}
	var verbs []string
	for _, el := range cl.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			return group, nil
		}
		v := stringLit(kv.Key)
		if v == "" {
			return group, nil
		}
		verbs = append(verbs, v)
	}
	return group, verbs
}

func stringLit(e ast.Expr) string {
	if kv, ok := e.(*ast.KeyValueExpr); ok {
		e = kv.Value
	}
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	v, err := strconv.Unquote(lit.Value)
	if err != nil {
		return ""
	}
	return v
}

func keys(m map[string]bool) string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// ---------------------------------------------------------------------------------------------
// (d) Event types
//
// Source of truth: internal/webhooks.EventTypes, the catalogue webhook subscriptions are
// validated against. A word <object>.<name> whose <object> is an event family of the catalogue
// (payment, refund, ...) is an event reference unless <name> is a field of that object in
// api/openapi.yaml (payment.status, payment.failure_code, capabilities refund.instant), or it is
// part of a longer dotted path, file name or identifier.

// Words that look like event types but are not PayMesh events. Each needs a reason; an entry that
// is no longer used fails the test.
var eventAllowed = map[string]string{
	"refund.processed":           "a Razorpay webhook event name, in the razorpay-like provider emulation table of docs/guides/sandbox.md",
	"refund.provider_status_raw": "a scenario assertion path (internal/scenario), documented in docs/guides/sandbox.md",
	"payment_method.remove":      "the job kind that removes a detached saved method at the provider (internal/customers JobMethodRemove)",
	"payment_method.flow":        "a routing rule attribute (internal/routing), documented in docs/guides/routing-rules.md",
	"customer.pii_read":          "an audit log action (a read of a customer's personal data), not a webhook event",
	"payment_page_order.restock": "an audit log action (items of an order put back into stock), not a webhook event",
	"customer.data_exported":     "an audit log action (an export of a customer's data), not a webhook event",
}

func TestEventTypes(t *testing.T) {
	root := repoRoot(t)
	catalogue := map[string]bool{}
	families := map[string]bool{}
	for _, e := range webhooks.EventTypes {
		catalogue[e] = true
		f, _, _ := strings.Cut(e, ".")
		families[f] = true
	}
	fields, err := objectFields(root, families)
	if err != nil {
		t.Fatal(err)
	}
	fam := keys(families)
	word := regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-])((?:` + strings.ReplaceAll(fam, ", ", "|") + `)\.[a-z][a-z0-9_]*)`)

	var problems []string
	refs := 0
	used := map[string]bool{}
	for _, d := range loadDocs(t) {
		for i, line := range d.lines {
			for _, m := range word.FindAllStringSubmatchIndex(line, -1) {
				name := line[m[2]:m[3]]
				if rest := line[m[3]:]; rest != "" && (strings.ContainsAny(rest[:1], "(/-") ||
					rest[0] == '.' && len(rest) > 1 && (rest[1] >= 'a' && rest[1] <= 'z' || rest[1] >= 'A' && rest[1] <= 'Z')) {
					continue // a call, path, file name or longer dotted name
				}
				obj, field, _ := strings.Cut(name, ".")
				switch {
				case catalogue[name]:
					refs++
				case fields[obj][field]:
				case eventAllowed[name] != "":
					used[name] = true
				default:
					problems = append(problems, d.at(i+1)+": "+name+" is not an event type (internal/webhooks.EventTypes) nor a field of the "+obj+" object (api/openapi.yaml)")
				}
			}
		}
	}
	if refs < 50 {
		t.Fatalf("found only %d event references in the documents; the event pattern no longer matches", refs)
	}
	t.Logf("checked %d event references against %d catalogue types", refs, len(catalogue))
	for name, why := range eventAllowed {
		if catalogue[name] || !used[name] {
			problems = append(problems, "tools/docscheck: eventAllowed entry "+name+" ("+why+") is no longer needed; remove it")
		}
	}
	report(t, "event types in the documentation that are not in the event catalogue", problems)
}

// openAPISchema is the part of an OpenAPI schema object this test reads.
type openAPISchema struct {
	Ref        string                    `yaml:"$ref"`
	Properties map[string]*openAPISchema `yaml:"properties"`
	Items      *openAPISchema            `yaml:"items"`
	AllOf      []*openAPISchema          `yaml:"allOf"`
	OneOf      []*openAPISchema          `yaml:"oneOf"`
	AnyOf      []*openAPISchema          `yaml:"anyOf"`
}

// objectFields returns, per event family, the field names of that object in api/openapi.yaml:
// the properties of the schema named after it (payment -> Payment, checkout_session ->
// CheckoutSession) and of every property named after it in any schema (capabilities.refund).
func objectFields(root string, families map[string]bool) (map[string]map[string]bool, error) {
	b, err := os.ReadFile(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		return nil, err
	}
	var spec struct {
		Components struct {
			Schemas map[string]*openAPISchema `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(b, &spec); err != nil {
		return nil, err
	}
	schemas := spec.Components.Schemas
	out := map[string]map[string]bool{}
	var addProps func(family string, s *openAPISchema, depth int)
	addProps = func(family string, s *openAPISchema, depth int) {
		if s == nil || depth > 8 {
			return
		}
		if s.Ref != "" {
			addProps(family, schemas[path.Base(s.Ref)], depth+1)
			return
		}
		if out[family] == nil {
			out[family] = map[string]bool{}
		}
		for p := range s.Properties {
			out[family][p] = true
		}
		for _, sub := range slices.Concat(s.AllOf, s.OneOf, s.AnyOf) {
			addProps(family, sub, depth+1)
		}
	}
	var walk func(s *openAPISchema, depth int)
	walk = func(s *openAPISchema, depth int) {
		if s == nil || depth > 32 {
			return
		}
		for name, p := range s.Properties {
			if families[name] {
				addProps(name, p, 0)
			}
			walk(p, depth+1)
		}
		walk(s.Items, depth+1)
		for _, sub := range slices.Concat(s.AllOf, s.OneOf, s.AnyOf) {
			walk(sub, depth+1)
		}
	}
	for f := range families {
		var camel strings.Builder
		for _, part := range strings.Split(f, "_") {
			camel.WriteString(strings.ToUpper(part[:1]) + part[1:])
		}
		addProps(f, schemas[camel.String()], 0)
	}
	for _, s := range schemas {
		walk(s, 0)
	}
	if len(out["payment"]) < 10 {
		return nil, errors.New("api/openapi.yaml: no Payment schema properties found; every payment.<field> would look like an event")
	}
	return out, nil
}

func TestCLIInvocations(t *testing.T) {
	for line, want := range map[string]string{
		"paymesh routing validate rtp_123":                             "routing validate rtp_123",
		"docker compose exec paymesh paymesh doctor":                   "doctor",
		"kubectl -n paymesh exec deploy/paymesh-api -- paymesh doctor": "doctor",
		"sudo -u paymesh sh -c 'set -a; exec paymesh migrate up'":      "migrate up",
		"/usr/local/bin/paymesh serve api":                             "serve api",
		"docker compose up -d     # then paymesh starts":               "",
		"helm install paymesh deploy/helm/paymesh -f values.yaml":      "",
		"paymesh sandbox clock show|advance":                           "sandbox clock show|advance",
		"paymesh <command> -h":                                         "",
	} {
		var got []string
		for _, words := range cliInvocations(line) {
			got = append(got, strings.Join(words, " "))
		}
		if strings.Join(got, "; ") != want {
			t.Errorf("cliInvocations(%q) = %q, want %q", line, got, want)
		}
	}
}

// TestEventCatalogueContract: the published event contract lists exactly the catalogue's types:
// every api/events/<version>/index.json (each with its schema file), the EventType enum and the
// webhooks section of api/openapi.yaml.
func TestEventCatalogueContract(t *testing.T) {
	root := repoRoot(t)
	want := slices.Sorted(slices.Values(webhooks.EventTypes))
	var problems []string
	compare := func(where string, got []string) {
		got = slices.Sorted(slices.Values(got))
		for _, e := range want {
			if !slices.Contains(got, e) {
				problems = append(problems, where+": missing "+e)
			}
		}
		for _, e := range got {
			if !slices.Contains(want, e) {
				problems = append(problems, where+": "+e+" is not in internal/webhooks.EventTypes")
			}
		}
	}

	indexes, err := filepath.Glob(filepath.Join(root, "api", "events", "*", "index.json"))
	if err != nil || len(indexes) == 0 {
		t.Fatalf("no api/events/*/index.json found (%v)", err)
	}
	for _, idx := range indexes {
		rel, _ := filepath.Rel(root, idx)
		rel = filepath.ToSlash(rel)
		b, err := os.ReadFile(idx)
		if err != nil {
			t.Fatal(err)
		}
		var index struct {
			Events []struct{ Type, Schema string } `json:"events"`
		}
		if err := json.Unmarshal(b, &index); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		var types []string
		for _, e := range index.Events {
			types = append(types, e.Type)
			if _, err := os.Stat(filepath.Join(filepath.Dir(idx), e.Schema)); err != nil {
				problems = append(problems, rel+": schema "+e.Schema+" of "+e.Type+" does not exist")
			}
		}
		compare(rel, types)
	}

	b, err := os.ReadFile(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Webhooks   map[string]any `yaml:"webhooks"`
		Components struct {
			Schemas struct {
				EventType struct {
					Enum []string `yaml:"enum"`
				} `yaml:"EventType"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(b, &spec); err != nil {
		t.Fatalf("api/openapi.yaml: %v", err)
	}
	compare("api/openapi.yaml components.schemas.EventType.enum", spec.Components.Schemas.EventType.Enum)
	var hooks []string
	for k := range spec.Webhooks {
		hooks = append(hooks, k)
	}
	compare("api/openapi.yaml webhooks", hooks)
	report(t, "differences between the event catalogue and the published event contract", problems)
}
