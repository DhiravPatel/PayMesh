package docscheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/paymesh/paymesh/internal/apierr"
)

// TestErrorCodes: every API error code the code emits with a literal (apierr.New, apierr.Param,
// and New/Param inside package apierr) is in apierr.Catalogue (otherwise it is served as a 500
// internal error under its own code), in the ErrorCode enum of api/openapi.yaml, and has a page
// docs/reference/errors/<code>.md. Every code of that enum is in the catalogue.
func TestErrorCodes(t *testing.T) {
	root := repoRoot(t)
	emitted, err := emittedErrorCodes(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(emitted) < 20 {
		t.Fatalf("found only %d emitted error codes: the scan is broken", len(emitted))
	}
	b, err := os.ReadFile(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas struct {
				ErrorCode struct {
					Enum []string `yaml:"enum"`
				} `yaml:"ErrorCode"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(b, &spec); err != nil {
		t.Fatalf("api/openapi.yaml: %v", err)
	}
	enum := spec.Components.Schemas.ErrorCode.Enum
	var problems []string
	for _, code := range slices.Sorted(maps.Keys(emitted)) {
		at := emitted[code]
		if _, ok := apierr.Catalogue[code]; !ok {
			problems = append(problems, at+": "+code+" is not in internal/apierr.Catalogue (it would be served as a 500 internal error)")
		}
		if !slices.Contains(enum, code) {
			problems = append(problems, at+": "+code+" is not in the ErrorCode enum of api/openapi.yaml")
		}
		if _, err := os.Stat(filepath.Join(root, "docs", "reference", "errors", code+".md")); err != nil {
			problems = append(problems, at+": "+code+" has no page docs/reference/errors/"+code+".md")
		}
	}
	for _, code := range enum {
		if _, ok := apierr.Catalogue[code]; !ok {
			problems = append(problems, "api/openapi.yaml ErrorCode: "+code+" is not in internal/apierr.Catalogue")
		}
	}
	report(t, "error codes out of step with the catalogue, OpenAPI or the error pages", problems)
}

// neverReturned are catalogue codes no code path returns, with the reason they are kept.
var neverReturned = map[string]string{
	"currency_amount_precision": "reserved by spec 04 §4.12; its page and the contract say it is not returned",
}

// TestEveryErrorCodeCanBeReturned: each code of apierr.Catalogue is used by name somewhere in
// the server, so no documented code is a dead promise. Adapters are left out: their errors are
// provider errors that the core translates.
func TestEveryErrorCodeCanBeReturned(t *testing.T) {
	root := repoRoot(t)
	used := map[string]bool{}
	for _, dir := range []string{"internal", "cmd", "ee"} {
		base := filepath.Join(root, dir)
		if _, err := os.Stat(base); err != nil {
			continue
		}
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if _, ok := n.(*ast.KeyValueExpr); ok && f.Name.Name == "apierr" {
					return false // the catalogue itself
				}
				if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
					if s, err := strconv.Unquote(l.Value); err == nil {
						used[s] = true
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var problems []string
	for _, code := range slices.Sorted(maps.Keys(apierr.Catalogue)) {
		if _, kept := neverReturned[code]; kept == used[code] {
			if kept {
				problems = append(problems, code+" is returned now: drop it from neverReturned and update its page")
			} else {
				problems = append(problems, code+" is in the catalogue but nothing returns it")
			}
		}
	}
	report(t, "error codes that no code path returns", problems)
}

// emittedErrorCodes returns each error code passed as a string literal to apierr.New or
// apierr.Param (or New/Param inside package apierr) in non-test Go code, with its first position.
func emittedErrorCodes(root string) (map[string]string, error) {
	out := map[string]string{}
	fset := token.NewFileSet()
	for _, dir := range []string{"internal", "cmd", "ee", "adapters"} {
		base := filepath.Join(root, dir)
		if _, err := os.Stat(base); err != nil {
			continue // ee/ is absent in the Community build
		}
		err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				return err
			}
			inApierr := f.Name.Name == "apierr"
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				var name string
				switch fn := call.Fun.(type) {
				case *ast.SelectorExpr:
					if x, ok := fn.X.(*ast.Ident); ok && x.Name == "apierr" {
						name = fn.Sel.Name
					}
				case *ast.Ident:
					if inApierr {
						name = fn.Name
					}
				}
				if name != "New" && name != "Param" {
					return true
				}
				code := stringLit(call.Args[0])
				if code == "" {
					return true
				}
				if _, seen := out[code]; !seen {
					pos := fset.Position(call.Pos())
					rel, _ := filepath.Rel(root, pos.Filename)
					out[code] = filepath.ToSlash(rel) + ":" + strconv.Itoa(pos.Line)
				}
				return true
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
