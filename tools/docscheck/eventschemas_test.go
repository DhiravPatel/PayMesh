package docscheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/paymesh/paymesh/internal/webhooks"
)

// TestEventSchemasMatchContract: the $defs of every api/events/<version>/<type>.json are the
// schemas of api/openapi.yaml. PAYMESH_UPDATE_GOLDEN=1 rewrites them.
func TestEventSchemasMatchContract(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]yaml.Node `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root, "api", "events", "*", "*.*.json"))
	if err != nil || len(files) != len(webhooks.EventTypes) {
		t.Fatalf("%d event schemas for %d event types (%v)", len(files), len(webhooks.EventTypes), err)
	}
	var problems []string
	for _, f := range files {
		old, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var doc yaml.Node // JSON is YAML, and a node keeps the order of the keys
		if err := yaml.Unmarshal(old, &doc); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		top := doc.Content[0]
		defs := &yaml.Node{Kind: yaml.MappingNode}
		at := -1
		for i := 0; i < len(top.Content); i += 2 {
			if top.Content[i].Value == "$defs" {
				at = i + 1
			}
		}
		if at < 0 {
			t.Fatalf("%s has no $defs", f)
		}
		top.Content[at] = defs
		for todo := eventRefs(top); len(todo) > 0; {
			slices.Sort(todo)
			var next []string
			for _, name := range slices.Compact(todo) {
				if slices.ContainsFunc(defs.Content, func(n *yaml.Node) bool { return n.Tag == "!name" && n.Value == name }) {
					continue
				}
				s, ok := spec.Components.Schemas[name]
				if !ok {
					t.Fatalf("%s refers to %s, which api/openapi.yaml does not define", f, name)
				}
				defs.Content = append(defs.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!name", Value: name}, &s)
				next = append(next, eventRefs(&s)...)
			}
			todo = next
		}
		sortPairs(defs)
		var buf bytes.Buffer
		if err := json.Indent(&buf, nodeJSON(t, top), "", "  "); err != nil {
			t.Fatal(err)
		}
		buf.WriteByte('\n')
		if bytes.Equal(buf.Bytes(), old) {
			continue
		}
		if os.Getenv("PAYMESH_UPDATE_GOLDEN") == "1" {
			if err := os.WriteFile(f, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		rel, _ := filepath.Rel(root, f)
		problems = append(problems, rel+" differs: run PAYMESH_UPDATE_GOLDEN=1 go test ./tools/docscheck -run TestEventSchemasMatchContract")
	}
	report(t, "event schemas that differ from api/openapi.yaml", problems)
}

func eventRefs(n *yaml.Node) []string {
	var out []string
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "$ref" && n.Content[i+1].Kind == yaml.ScalarNode {
				v := n.Content[i+1].Value
				out = append(out, v[strings.LastIndex(v, "/")+1:])
			}
		}
	}
	for _, c := range n.Content {
		out = append(out, eventRefs(c)...)
	}
	return out
}

func sortPairs(m *yaml.Node) {
	pairs := slices.Collect(slices.Chunk(m.Content, 2))
	slices.SortFunc(pairs, func(a, b []*yaml.Node) int { return strings.Compare(a[0].Value, b[0].Value) })
	m.Content = slices.Concat(pairs...)
}

func nodeJSON(t *testing.T, n *yaml.Node) []byte {
	t.Helper()
	plain := func(v any) []byte {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			t.Fatal(err)
		}
		return bytes.TrimSpace(b.Bytes())
	}
	var parts [][]byte
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			val := nodeJSON(t, v)
			if k.Value == "$ref" && v.Kind == yaml.ScalarNode {
				val = plain("#/$defs/" + v.Value[strings.LastIndex(v.Value, "/")+1:])
			}
			parts = append(parts, fmt.Appendf(nil, "%s:%s", plain(k.Value), val))
		}
		return fmt.Appendf(nil, "{%s}", bytes.Join(parts, []byte(",")))
	case yaml.SequenceNode:
		for _, c := range n.Content {
			parts = append(parts, nodeJSON(t, c))
		}
		return fmt.Appendf(nil, "[%s]", bytes.Join(parts, []byte(",")))
	}
	var v any
	if err := n.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return plain(v)
}

// TestEventTypesAreEmitted: every type of the catalogue appears as a string in the server's code
// outside the catalogue itself, so a documented event is at least sent somewhere.
func TestEventTypesAreEmitted(t *testing.T) {
	root := repoRoot(t)
	used := map[string]bool{}
	if err := walkGo(root, func(path string, f *ast.File) {
		if strings.HasSuffix(path, "internal/webhooks/events.go") {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
				used[strings.Trim(l.Value, "`\"")] = true
			}
			return true
		})
	}); err != nil {
		t.Fatal(err)
	}
	var problems []string
	for _, e := range webhooks.EventTypes {
		if !used[e] {
			problems = append(problems, e)
		}
	}
	report(t, "event types nothing emits", problems)
}

// walkGo parses every non-test Go file of the server.
func walkGo(root string, fn func(path string, f *ast.File)) error {
	fset := token.NewFileSet()
	for _, dir := range []string{"internal", "cmd", "ee", "adapters"} {
		base := filepath.Join(root, dir)
		if _, err := os.Stat(base); err != nil {
			continue // ee/ is absent in the Community build
		}
		if err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err == nil {
				fn(filepath.ToSlash(p), f)
			}
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}
