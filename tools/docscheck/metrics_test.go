package docscheck

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// declaredMetrics returns the labels of every metric of internal/metrics/names.go that non-test
// code registers, and the names that nothing registers. It reads the source, so it also covers metrics
// that only some modes or settings register.
func declaredMetrics(t *testing.T, root string) (labels map[string][]string, missing []string) {
	t.Helper()
	fset := token.NewFileSet()
	names, err := parser.ParseFile(fset, filepath.Join(root, "internal", "metrics", "names.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	consts := map[string]string{} // Go name → metric name
	ast.Inspect(names, func(n ast.Node) bool {
		if v, ok := n.(*ast.ValueSpec); ok && len(v.Values) == 1 {
			if s, ok := stringArg(v.Values[0]); ok && strings.HasPrefix(s, "paymesh_") {
				consts[v.Names[0].Name] = s
			}
		}
		return true
	})
	if len(consts) < 20 {
		t.Fatalf("only %d metric names found", len(consts))
	}
	// Arguments before the labels: name, help and, for some, buckets or a function.
	kinds := map[string]int{"NewCounter": 2, "NewCounterVec": 2, "NewGauge": 2, "NewGaugeVec": 2, "NewGaugeFunc": 3, "NewCounterFunc": 3, "NewGaugeSetFunc": 3,
		"NewHistogram": 3, "NewHistogramVec": 3}
	labels = map[string][]string{}
	for _, dir := range []string{"internal", "cmd", "ee"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				fn, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				before, ok := kinds[fn.Sel.Name]
				if !ok || len(call.Args) < before {
					return true
				}
				name := ""
				switch a := call.Args[0].(type) {
				case *ast.SelectorExpr:
					name = consts[a.Sel.Name]
				case *ast.Ident:
					name = consts[a.Name]
				case *ast.BasicLit:
					name, _ = stringArg(a)
				}
				if name == "" {
					return true
				}
				ls := []string{}
				for _, a := range call.Args[before:] {
					l, ok := stringArg(a)
					if !ok {
						t.Errorf("%s: labels of %s must be string literals", fset.Position(a.Pos()), name)
					}
					ls = append(ls, l)
				}
				if strings.HasPrefix(fn.Sel.Name, "NewHistogram") {
					ls = append(ls, "le")
				}
				labels[name] = ls
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range consts {
		if _, ok := labels[name]; !ok {
			missing = append(missing, name)
		}
	}
	return labels, missing
}

func stringArg(e ast.Expr) (string, bool) {
	l, ok := e.(*ast.BasicLit)
	if !ok || l.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(l.Value)
	return s, err == nil
}

var (
	metricRe   = regexp.MustCompile(`(paymesh_[a-z0-9_]+)(?:\{([^}]*)\})?`)
	matcherRe  = regexp.MustCompile(`([a-zA-Z_]\w*)\s*(?:=~|!~|!=|=)\s*"(?:[^"\\]|\\.)*"`)
	groupingRe = regexp.MustCompile(`\bby\s*\(([^)]*)\)\s*\(`)
)

// targetLabels are added by Prometheus to every series of a scrape target.
var targetLabels = []string{"instance", "job", "namespace", "pod", "service", "component"}

// checkPromQL returns the problems of one expression: unknown metrics, and labels in matchers or
// "by (...)" that a metric they apply to does not have.
func checkPromQL(expr string, labels map[string][]string) []string {
	var problems []string
	of := func(metric string) ([]string, bool) {
		if ls, ok := labels[metric]; ok {
			return ls, true
		}
		for _, suffix := range []string{"_bucket", "_sum", "_count"} {
			if base, ok := strings.CutSuffix(metric, suffix); ok && slices.Contains(labels[base], "le") {
				return labels[base], true
			}
		}
		return nil, false
	}
	check := func(metric, label string) {
		ls, ok := of(metric)
		if ok && label != "" && !slices.Contains(ls, label) && !slices.Contains(targetLabels, label) {
			problems = append(problems, metric+" has no label "+label)
		}
	}
	for _, m := range metricRe.FindAllStringSubmatch(expr, -1) {
		if _, ok := of(m[1]); !ok {
			problems = append(problems, m[1]+" is never registered")
		}
		for _, l := range matcherRe.FindAllStringSubmatch(m[2], -1) {
			check(m[1], l[1])
		}
	}
	for _, g := range groupingRe.FindAllStringSubmatchIndex(expr, -1) {
		end, depth := g[1], 1 // just behind the opening parenthesis of the aggregated expression
		for ; end < len(expr) && depth > 0; end++ {
			switch expr[end] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		for _, m := range metricRe.FindAllStringSubmatch(expr[g[1]:end], -1) {
			for _, l := range strings.Split(expr[g[2]:g[3]], ",") {
				check(m[1], strings.TrimSpace(l))
			}
		}
	}
	return problems
}

// TestMetricsAreRegistered: every name in internal/metrics/names.go is registered somewhere, and the
// alerts, the Grafana dashboard, the HPA rule and the queries of the reference use existing metrics
// with labels they have.
func TestMetricsAreRegistered(t *testing.T) {
	root := repoRoot(t)
	labels, missing := declaredMetrics(t, root)
	var problems []string
	for _, m := range missing {
		problems = append(problems, m+" (internal/metrics/names.go) is never registered")
	}
	exprs := 0
	check := func(where, expr string) {
		exprs++
		for _, p := range checkPromQL(expr, labels) {
			problems = append(problems, where+": "+p)
		}
	}
	read := func(rel string) []byte {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	var rules struct {
		Groups []struct {
			Rules []struct{ Alert, Expr string }
		}
	}
	if err := yaml.Unmarshal(read("deploy/helm/paymesh/files/alerts.yml"), &rules); err != nil {
		t.Fatal(err)
	}
	for _, g := range rules.Groups {
		for _, r := range g.Rules {
			check(r.Alert, r.Expr)
		}
	}

	type panel struct {
		Title   string
		Targets []struct{ Expr string }
		Panels  []json.RawMessage
	}
	var walk func(raw []json.RawMessage)
	walk = func(raw []json.RawMessage) {
		for _, b := range raw {
			var p panel
			if err := json.Unmarshal(b, &p); err != nil {
				t.Fatal(err)
			}
			for _, tg := range p.Targets {
				check("dashboard panel "+p.Title, tg.Expr)
			}
			walk(p.Panels)
		}
	}
	var dashboard struct{ Panels []json.RawMessage }
	if err := json.Unmarshal(read("deploy/compose/observability/grafana/dashboards/paymesh.json"), &dashboard); err != nil {
		t.Fatal(err)
	}
	walk(dashboard.Panels)

	hpa := regexp.MustCompile(`metricsQuery: '([^']+)'`).FindSubmatch(read("deploy/helm/paymesh/templates/hpa.yaml"))
	if hpa == nil {
		t.Fatal("no metricsQuery in hpa.yaml")
	}
	check("hpa.yaml", string(hpa[1]))

	reference := string(read("docs/reference/metrics.md"))
	for _, block := range strings.Split(reference, "```promql\n")[1:] {
		code, _, _ := strings.Cut(block, "```")
		check("docs/reference/metrics.md", code)
	}
	rows := regexp.MustCompile("(?m)^\\| `((?:paymesh|go|process)_[a-z0-9_]+)` \\| \\w+ \\| ([^|]*) \\|").FindAllStringSubmatch(reference, -1)
	documented := map[string]bool{}
	for _, r := range rows {
		documented[r[1]] = true
		var got []string
		for _, l := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(r[2], -1) {
			got = append(got, l[1])
		}
		want := slices.DeleteFunc(slices.Clone(labels[r[1]]), func(l string) bool { return l == "le" })
		if !slices.Equal(got, want) {
			problems = append(problems, "docs/reference/metrics.md: "+r[1]+" has labels "+strings.Join(want, ", "))
		}
	}
	for m := range labels {
		if !documented[m] {
			problems = append(problems, m+" is not in docs/reference/metrics.md")
		}
	}
	if exprs < 50 {
		t.Fatalf("only %d expressions found", exprs)
	}
	report(t, "metric problems", problems)
}

func TestCheckPromQL(t *testing.T) {
	labels := map[string][]string{"paymesh_a_total": {"kind"}, "paymesh_b_seconds": {"route", "le"}}
	for expr, want := range map[string]int{
		`sum by (kind, instance) (rate(paymesh_a_total{kind=~"x|y"}[5m])) > 1`:                 0,
		`histogram_quantile(0.9, sum by (le, route) (rate(paymesh_b_seconds_bucket[5m])))`:     0,
		`sum by (route) (rate(paymesh_b_seconds_count[5m])) / sum by (kind) (paymesh_a_total)`: 0,
		`paymesh_a_total{reason="x"}`:                   1,
		`sum by (provider) (rate(paymesh_a_total[5m]))`: 1,
		`max(paymesh_c)`:                                1,
		`paymesh_a_total_count`:                         1,
		`max by (kind) (max_over_time(paymesh_a_total{kind!="x", other!~"y"}[1m])) == 2 or up`: 1,
	} {
		if got := checkPromQL(expr, labels); len(got) != want {
			t.Errorf("%s: %v, want %d problems", expr, got, want)
		}
	}
}
