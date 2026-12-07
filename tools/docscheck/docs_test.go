package docscheck

import (
	"fmt"
	"html"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"unicode"
)

// The checked documents. Markdown: everything under docs/ except the specification, the top-level
// README, CONTRIBUTING and SECURITY files, deploy/**/*.md, the SDK READMEs and test/**/*.md. HTML:
// the dashboard Help page and the source of the PDF setup guide (environment variables, CLI
// commands and event types only; their links are checked by the web tests).
var (
	markdownFiles = []string{"README.md", "CONTRIBUTING.md", "SECURITY.md", "sdks/README.md"}
	markdownTrees = []string{"docs", "deploy", "test"}
	markdownGlobs = []string{"sdks/*/README.md"}
	markdownSkip  = []string{"docs/PayMesh_Specification.md"}
	htmlPages     = []string{"web/dashboard/help.html", "web/dashboard/guide/guide.html"}

	// Directories never walked: dependencies, virtual environments and build output.
	skipDirs = []string{".git", "node_modules", ".venv", ".pytest_cache", "dist", "bin"}
)

// doc is one checked document.
type doc struct {
	rel   string   // slash-separated path relative to the repository root
	lines []string // the raw text, one entry per line
	html  bool

	// Markdown only: lines outside fenced code blocks with inline code blanked out (link
	// targets), and line numbers inside fenced code blocks.
	prose  []string
	fenced map[int]bool

	// code holds the text written as code: fenced code block lines and inline code spans
	// (Markdown), or the contents of <code> elements (HTML).
	code []fragment
}

// fragment is a piece of text and the 1-based line it starts on.
type fragment struct {
	line int
	text string
}

func (d *doc) at(line int) string { return fmt.Sprintf("%s:%d", d.rel, line) }

// repoRoot is the directory holding go.mod (tests run in the package directory).
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test directory")
		}
		dir = parent
	}
}

var (
	docsOnce sync.Once
	docsList []*doc
	docsErr  error
)

// loadDocs reads and scans every checked document once per test binary.
func loadDocs(t *testing.T) []*doc {
	t.Helper()
	root := repoRoot(t)
	docsOnce.Do(func() { docsList, docsErr = readDocs(root) })
	if docsErr != nil {
		t.Fatal(docsErr)
	}
	if len(docsList) < 50 {
		t.Fatalf("found only %d documents; the document list in docs_test.go is out of date", len(docsList))
	}
	return docsList
}

func readDocs(root string) ([]*doc, error) {
	set := map[string]bool{}
	for _, f := range markdownFiles {
		set[f] = true
	}
	for _, g := range markdownGlobs {
		m, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(g)))
		if err != nil {
			return nil, err
		}
		for _, p := range m {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return nil, err
			}
			set[filepath.ToSlash(rel)] = true
		}
	}
	for _, tree := range markdownTrees {
		err := walkFiles(root, tree, func(rel string) {
			if strings.HasSuffix(rel, ".md") {
				set[rel] = true
			}
		})
		if err != nil {
			return nil, err
		}
	}
	for _, s := range markdownSkip {
		delete(set, s)
	}
	rels := make([]string, 0, len(set))
	for r := range set {
		rels = append(rels, r)
	}
	sort.Strings(rels)

	var out []*doc
	for _, rel := range append(rels, htmlPages...) {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		d := &doc{rel: rel, lines: strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")}
		if strings.HasSuffix(rel, ".html") {
			d.html = true
			scanHTML(d, string(b))
		} else {
			scanMarkdown(d)
		}
		out = append(out, d)
	}
	return out, nil
}

// walkFiles calls fn with the slash-separated, root-relative path of every regular file under
// root/dir, skipping skipDirs.
func walkFiles(root, dir string, fn func(rel string)) error {
	return filepath.WalkDir(filepath.Join(root, filepath.FromSlash(dir)), func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if slices.Contains(skipDirs, e.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		fn(filepath.ToSlash(rel))
		return nil
	})
}

// fenceOpen matches the opening line of a fenced code block (indented fences inside list items
// included).
var fenceOpen = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})")

// scanMarkdown fills prose, fenced and code. It follows the CommonMark rules the documents rely
// on: fenced code blocks and single-line inline code spans. Indented code blocks are treated as
// prose (in these documents an indented line is list continuation).
func scanMarkdown(d *doc) {
	d.fenced = map[int]bool{}
	d.prose = make([]string, len(d.lines))
	fence := ""
	for i, line := range d.lines {
		n := i + 1
		if fence != "" {
			if t := strings.TrimSpace(line); len(t) >= len(fence) && strings.Trim(t, fence[:1]) == "" {
				fence = ""
				continue
			}
			d.fenced[n] = true
			d.code = append(d.code, fragment{n, line})
			continue
		}
		if m := fenceOpen.FindStringSubmatch(line); m != nil {
			fence = m[1]
			continue
		}
		masked, spans := inlineCode(line)
		d.prose[i] = masked
		for _, s := range spans {
			d.code = append(d.code, fragment{n, s})
		}
	}
}

// inlineCode returns the line with every inline code span (backticks included) replaced by
// 'x' characters, and the spans' contents.
func inlineCode(line string) (string, []string) {
	b := []byte(line)
	var spans []string
	for i := 0; i < len(b); {
		if b[i] != '`' {
			i++
			continue
		}
		j := i
		for j < len(b) && b[j] == '`' {
			j++
		}
		run := j - i
		end := -1
		for k := j; k < len(b); {
			if b[k] != '`' {
				k++
				continue
			}
			m := k
			for m < len(b) && b[m] == '`' {
				m++
			}
			if m-k == run {
				end = k
				break
			}
			k = m
		}
		if end < 0 {
			i = j // an unmatched backtick run is literal text
			continue
		}
		spans = append(spans, line[j:end])
		for x := i; x < end+run; x++ {
			b[x] = 'x'
		}
		i = end + run
	}
	return string(b), spans
}

var (
	htmlCode = regexp.MustCompile(`(?s)<code[^>]*>(.*?)</code>`)
	htmlTag  = regexp.MustCompile(`<[^>]*>`)
)

// scanHTML collects the text of every <code> element (tags removed, entities decoded).
func scanHTML(d *doc, src string) {
	for _, m := range htmlCode.FindAllStringSubmatchIndex(src, -1) {
		line := 1 + strings.Count(src[:m[2]], "\n")
		text := html.UnescapeString(htmlTag.ReplaceAllString(src[m[2]:m[3]], ""))
		for i, l := range strings.Split(text, "\n") {
			d.code = append(d.code, fragment{line + i, l})
		}
	}
}

var (
	atxHeading    = regexp.MustCompile(`^ {0,3}#{1,6}(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$`)
	setextLine    = regexp.MustCompile(`^ {0,3}(?:=+|-+)[ \t]*$`)
	htmlAnchor    = regexp.MustCompile(`<a\s+(?:[^>]*\s)?(?:name|id)="([^"]+)"`)
	headingLink   = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	notSetextText = regexp.MustCompile(`^\s*(?:$|[#>|*+-]|\d+[.)]\s)`)
)

// anchors returns the heading anchors of a Markdown document as GitHub generates them, plus
// explicit <a name/id> anchors.
func anchors(d *doc) map[string]bool {
	out := map[string]bool{}
	seen := map[string]int{}
	add := func(text string) {
		s := slug(text)
		if n := seen[s]; n > 0 {
			out[fmt.Sprintf("%s-%d", s, n)] = true
		} else {
			out[s] = true
		}
		seen[s]++
	}
	for i, line := range d.lines {
		if d.fenced[i+1] || d.prose[i] == "" && line != "" {
			continue // inside or on the boundary of a fenced code block
		}
		for _, m := range htmlAnchor.FindAllStringSubmatch(line, -1) {
			out[m[1]] = true
		}
		if m := atxHeading.FindStringSubmatch(line); m != nil {
			add(m[1])
			continue
		}
		// Setext heading: a text line underlined with === or ---. (For a multi-line paragraph
		// GitHub uses all of it; the documents only underline single lines.)
		if i+1 < len(d.lines) && !d.fenced[i+2] && setextLine.MatchString(d.lines[i+1]) && !notSetextText.MatchString(line) {
			add(line)
		}
	}
	return out
}

// slug is GitHub's heading anchor: the rendered text in lower case, without punctuation and
// symbols other than '-' and '_', each space replaced by '-'.
func slug(heading string) string {
	s := headingLink.ReplaceAllString(heading, "$1")
	s = htmlTag.ReplaceAllString(s, "")
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_', unicode.IsLetter(r), unicode.IsNumber(r), unicode.In(r, unicode.Mn, unicode.Mc):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// report fails the test with every problem, sorted, one per line.
func report(t *testing.T, what string, problems []string) {
	t.Helper()
	if len(problems) == 0 {
		return
	}
	sort.Strings(problems)
	problems = slices.Compact(problems)
	t.Errorf("%d %s:\n  %s", len(problems), what, strings.Join(problems, "\n  "))
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Key hierarchy and rotation":                                "key-hierarchy-and-rotation",
		"Lifecycle: draft, validate, simulate, activate, roll back": "lifecycle-draft-validate-simulate-activate-roll-back",
		"`payment.requires_action` and 3-D Secure":                  "paymentrequires_action-and-3-d-secure",
		"Docker Compose (see [deploy](../deploy/README.md))":        "docker-compose-see-deploy",
		"A & B":        "a--b",
		"Über §15.3":   "über-153",
		"1. First run": "1-first-run",
	} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScanMarkdown(t *testing.T) {
	d := &doc{rel: "x.md", lines: strings.Split(strings.Join([]string{
		"# Title", // 1
		"Run `paymesh doctor` and [see](a.md#b).", // 2
		"```sh",              // 3
		"paymesh migrate up", // 4
		"```",                // 5
		"Setext heading",     // 6
		"--------------",     // 7
		"``a ` b`` then `c`", // 8
		"Title",              // 9
	}, "\n"), "\n")}
	scanMarkdown(d)
	want := []fragment{{2, "paymesh doctor"}, {4, "paymesh migrate up"}, {8, "a ` b"}, {8, "c"}}
	if !slices.Equal(d.code, want) {
		t.Errorf("code = %+v, want %+v", d.code, want)
	}
	if got := d.prose[1]; got != "Run xxxxxxxxxxxxxxxx and [see](a.md#b)." {
		t.Errorf("prose = %q", got)
	}
	if !d.fenced[4] || d.fenced[3] || d.fenced[5] {
		t.Errorf("fenced = %v", d.fenced)
	}
	a := anchors(d)
	for _, w := range []string{"title", "setext-heading"} {
		if !a[w] {
			t.Errorf("anchor %q missing from %v", w, a)
		}
	}
}
