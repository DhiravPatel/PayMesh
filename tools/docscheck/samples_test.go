package docscheck

import (
	"encoding/json"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	curlBody      = regexp.MustCompile(`(?s)curl [^\n]*?(/v1/[^\s]+)(.*?)-d '(\{.*?\})'(?:\n|$)`)
	clockOrderID  = `'$(date +%s)'`
	registrySteps = regexp.MustCompile(`npm install @paymesh/|pip install paymesh\b|go get github\.com/paymesh/paymesh-go|composer require paymesh/paymesh-php(?:\s|$)`)
)

// TestRunnableSamples keeps the copy-and-paste samples working when they are run twice: a fixed
// order_id fails the second time with 409 order_id_duplicate. It also checks that each curl body
// is valid JSON, and that no text installs an SDK from a registry the project does not publish to.
// Once the packages are published, drop that last check together with the notes in sdks/README.md.
func TestRunnableSamples(t *testing.T) {
	root := repoRoot(t)
	files := []string{"README.md", "docs/quickstart.md", "web/dashboard/help.html", "web/dashboard/guide/guide.html", "sdks/README.md"}
	for _, pattern := range []string{"docs/guides/*.md", "sdks/*/README.md"} {
		m, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pattern)))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range m {
			rel, _ := filepath.Rel(root, f)
			files = append(files, filepath.ToSlash(rel))
		}
	}
	creates := 0
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		if strings.HasSuffix(f, ".html") {
			text = html.UnescapeString(htmlTag.ReplaceAllString(text, "\n"))
		}
		if s := registrySteps.FindString(text); s != "" {
			t.Errorf("%s: %q installs from a public registry, but the SDKs are not published", f, s)
		}
		for _, m := range curlBody.FindAllStringSubmatch(text, -1) {
			path, body := m[1], m[3]
			var v map[string]any
			if err := json.Unmarshal([]byte(strings.ReplaceAll(body, clockOrderID, "0")), &v); err != nil {
				t.Errorf("%s: the body of the curl to %s is not valid JSON: %v", f, path, err)
				continue
			}
			if !strings.HasSuffix(path, "/v1/payments") {
				continue
			}
			creates++
			if !strings.Contains(body, clockOrderID) {
				t.Errorf("%s: the curl to %s has a fixed order_id, so it fails when run twice; use \"order_%s\"", f, path, clockOrderID)
			}
		}
	}
	if creates < 6 {
		t.Errorf("found %d payment samples, expected at least 6: did the pattern stop matching?", creates)
	}
}
