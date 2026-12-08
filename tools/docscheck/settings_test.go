package docscheck

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/paymesh/paymesh/internal/tenant"
)

// unusedSettings are accepted tenant settings that change nothing, with the reason.
var unusedSettings = map[string]string{
	"request_log_bodies": "request logs hold metadata only (IMPLEMENTATION_NOTES §10.8); true is refused",
}

// sqlKey matches settings->>'key' in a query.
var sqlKey = regexp.MustCompile(`settings->>?'([a-z_]+)'`)

// TestTenantSettings: every key of tenant.Settings is described by the TenantSettings schema of
// api/openapi.yaml, the other way round too, and something other than its validation reads it.
func TestTenantSettings(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas struct {
				TenantSettings struct {
					Properties map[string]any `yaml:"properties"`
				} `yaml:"TenantSettings"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	documented := spec.Components.Schemas.TenantSettings.Properties

	read := map[string]bool{} // field names and JSON keys
	if err := walkGo(root, func(path string, f *ast.File) {
		if strings.HasSuffix(path, "internal/api/tenants.go") {
			return // updates settings by key
		}
		inTenant := f.Name.Name == "tenant"
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && inTenant && (fn.Name.Name == "ParseSettings" || fn.Name.Name == "Check") {
				continue
			}
			ast.Inspect(d, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					read[n.Sel.Name] = true
				case *ast.BasicLit:
					if n.Kind == token.STRING && !inTenant {
						read[strings.Trim(n.Value, "`\"")] = true
						for _, m := range sqlKey.FindAllStringSubmatch(n.Value, -1) {
							read[m[1]] = true
						}
					}
				}
				return true
			})
		}
	}); err != nil {
		t.Fatal(err)
	}

	var problems []string
	typ := reflect.TypeFor[tenant.Settings]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if documented[key] == nil {
			problems = append(problems, key+" is not in the TenantSettings schema")
		}
		delete(documented, key)
		used := read[f.Name] || read[key]
		switch _, excepted := unusedSettings[key]; {
		case !used && !excepted:
			problems = append(problems, key+" is accepted but nothing reads it")
		case used && excepted:
			problems = append(problems, key+" is read now: remove it from unusedSettings")
		}
	}
	for key := range documented {
		problems = append(problems, key+" is documented but tenant.Settings has no such key")
	}
	report(t, "tenant settings that do not do what the contract says", problems)
}
