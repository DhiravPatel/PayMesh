package docscheck

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestAlertRules: the two copies of the alert rules are identical, and every rule has a runbook that
// exists, uses only metrics docs/reference/metrics.md describes, and is listed there.
func TestAlertRules(t *testing.T) {
	root := repoRoot(t)
	read := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const file = "deploy/helm/paymesh/files/alerts.yml"
	raw, reference := read(file), read("docs/reference/metrics.md")
	var problems []string
	if raw != read("deploy/compose/observability/prometheus/alerts.yml") {
		problems = append(problems, file+" differs from deploy/compose/observability/prometheus/alerts.yml")
	}
	var rules struct {
		Groups []struct {
			Rules []struct {
				Alert, Expr string
				Annotations map[string]string
			}
		}
	}
	if err := yaml.Unmarshal([]byte(raw), &rules); err != nil {
		t.Fatal(err)
	}
	metric := regexp.MustCompile(`paymesh_[a-z0-9_]+`)
	n := 0
	for _, g := range rules.Groups {
		for _, r := range g.Rules {
			n++
			if !strings.Contains(reference, "`"+r.Alert+"`") {
				problems = append(problems, r.Alert+": not in docs/reference/metrics.md")
			}
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(r.Annotations["runbook"]))); err != nil || r.Annotations["runbook"] == "" {
				problems = append(problems, r.Alert+": no runbook "+r.Annotations["runbook"])
			}
			for _, m := range metric.FindAllString(r.Expr, -1) {
				if !strings.Contains(reference, "| `"+strings.TrimSuffix(m, "_bucket")+"` |") {
					problems = append(problems, r.Alert+": "+m+" is not described in docs/reference/metrics.md")
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no alert rules found")
	}
	report(t, "alert rules", problems)
}
