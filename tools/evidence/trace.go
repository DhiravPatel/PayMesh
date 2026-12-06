package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// SpecTest is one row of a test-plan table in the specification (12 §12.5, 06 §6.12, 07 §7.4,
// 08 §8.12): `| TST-PAY-001 | setup | action | expected |`.
type SpecTest struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Line        int    `json:"spec_line"`
}

// Ref is a place in the repository that names a spec test ID.
type Ref struct {
	File string `json:"file"`
	Line int    `json:"line"`
	// Test is the Go test the reference belongs to ("TestX" or "TestX/sub"); empty for
	// non-Go references (scenario files, Playwright specs, scripts).
	Test string `json:"test,omitempty"`
	// Gap is set when the reference is followed by t.Skip("GAP: ...") in the same test.
	Gap string `json:"gap,omitempty"`
}

// Coverage is the traceability status of one spec test ID.
type Coverage struct {
	SpecTest
	Refs []Ref `json:"refs"`
	// Status: covered (a reference exists and no executed result says otherwise), pass, fail,
	// skip, gap, missing.
	Status string `json:"status"`
}

var (
	specRowRe = regexp.MustCompile(`^\|\s*(TST-[A-Z]+-[0-9]+)\s*\|(.*)$`)
	idRe      = regexp.MustCompile(`TST-[A-Z]+-[0-9]+`)
	funcRe    = regexp.MustCompile(`^func (Test\w+|Fuzz\w+|Benchmark\w+)\(`)
	runRe     = regexp.MustCompile(`\.Run\("([^"]+)"`)
	gapRe     = regexp.MustCompile(`Skip(?:f)?\("GAP:\s*([^"]*)"`)
)

// ParseSpec reads the test-plan table rows from the specification.
func ParseSpec(r io.Reader) ([]SpecTest, error) {
	var out []SpecTest
	seen := map[string]bool{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	n := 0
	for sc.Scan() {
		n++
		m := specRowRe.FindStringSubmatch(sc.Text())
		if m == nil || seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		var cells []string
		for _, c := range strings.Split(m[2], "|") {
			if c = strings.TrimSpace(c); c != "" {
				cells = append(cells, c)
			}
		}
		out = append(out, SpecTest{ID: m[1], Description: strings.Join(cells, " — "), Line: n})
	}
	return out, sc.Err()
}

// scanRoots are the directories searched for references, relative to the repository root.
var scanRoots = []string{"internal", "cmd", "adapters", "ee", "test", "web", "scripts", "sdks", "tools"}

// skipDirs are never descended into.
var skipDirs = map[string]bool{"node_modules": true, "dist": true, ".git": true, "vendor": true, "testdata": false}

// isTestSource reports whether a file can hold test references.
func isTestSource(path string) bool {
	base := filepath.Base(path)
	switch {
	case strings.HasSuffix(base, "_test.go"):
		return true
	case strings.HasSuffix(base, ".spec.ts"), strings.HasSuffix(base, ".test.ts"):
		return true
	case strings.HasSuffix(base, ".yaml") || strings.HasSuffix(base, ".yml"):
		return strings.Contains(filepath.ToSlash(path), "test/")
	case strings.HasSuffix(base, ".sh"):
		return true
	}
	return false
}

// ScanRefs walks the repository for spec test IDs in test sources.
func ScanRefs(root string) (map[string][]Ref, error) {
	refs := map[string][]Ref{}
	for _, dir := range scanRoots {
		start := filepath.Join(root, dir)
		if _, err := os.Stat(start); err != nil {
			continue
		}
		err := filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if skipDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			// The evidence tool's own tests use fake IDs.
			if !isTestSource(path) || strings.HasPrefix(filepath.ToSlash(path), filepath.ToSlash(filepath.Join(root, "tools", "evidence"))) {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			for id, rs := range scanFile(filepath.ToSlash(rel), f, strings.HasSuffix(path, ".go")) {
				refs[id] = append(refs[id], rs...)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return refs, nil
}

// scanFile finds ID references in one file. For Go files it attaches each reference to its test:
// IDs in the comment block directly above `func TestX` belong to TestX; a reference inside a
// function belongs to it, and to the subtest when it is on a t.Run line. A t.Skip("GAP: ...")
// after a reference, before the next reference and before the function ends, marks it as a gap.
func scanFile(rel string, r io.Reader, goFile bool) map[string][]Ref {
	type entry struct {
		id  string
		ref Ref
	}
	var (
		all   []entry
		cur   string  // enclosing test function ("" in helpers and outside functions)
		in    bool    // inside a top-level function
		above []entry // IDs in the comment block above the next function
		open  []int   // entries that a following GAP skip applies to
	)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		ids := idRe.FindAllString(line, -1)
		if !goFile {
			for _, id := range ids {
				all = append(all, entry{id, Ref{File: rel, Line: n}})
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "func "):
			cur, in = "", true
			if m := funcRe.FindStringSubmatch(line); m != nil {
				cur = m[1]
			}
			open = open[:0]
			for _, e := range above {
				e.ref.Test = cur
				all = append(all, e)
				open = append(open, len(all)-1)
			}
			above = above[:0]
			if strings.HasSuffix(trimmed, "}") {
				cur, in = "", false // one-line function
			}
			continue
		case line == "}":
			cur, in, open = "", false, open[:0]
			continue
		}
		if g := gapRe.FindStringSubmatch(line); g != nil && cur != "" {
			for _, i := range open {
				all[i].ref.Gap = strings.TrimSpace(g[1])
			}
			open = open[:0]
		}
		if !in {
			if strings.HasPrefix(trimmed, "//") {
				for _, id := range ids {
					above = append(above, entry{id, Ref{File: rel, Line: n}})
				}
			} else {
				above = above[:0] // the comment block did not precede a function
			}
			continue
		}
		if len(ids) == 0 {
			continue
		}
		test := cur
		if m := runRe.FindStringSubmatch(line); m != nil {
			test = cur + "/" + strings.ReplaceAll(m[1], " ", "_")
		}
		open = open[:0]
		for _, id := range ids {
			all = append(all, entry{id, Ref{File: rel, Line: n, Test: test}})
			open = append(open, len(all)-1)
		}
	}
	out := map[string][]Ref{}
	for _, e := range all {
		out[e.id] = append(out[e.id], e.ref)
	}
	return out
}

// GoTestResult is the outcome of a test from `go test -json`.
type GoTestResult struct {
	Package string
	Test    string
	Action  string // pass | fail | skip
}

// LoadGoTestJSON reads `go test -json` output files and returns the last action per test,
// keyed by test name ("TestX" or "TestX/sub").
func LoadGoTestJSON(paths []string) (map[string]string, error) {
	res := map[string]string{}
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(f)
		for {
			var ev struct{ Action, Test, Package string }
			if err := dec.Decode(&ev); err != nil {
				if err == io.EOF {
					break
				}
				// go test -json interleaves non-JSON build output on failure; stop at it.
				break
			}
			if ev.Test == "" {
				continue
			}
			switch ev.Action {
			case "pass", "fail", "skip":
				// A failure anywhere wins over a pass from another run of the same name.
				if prev := res[ev.Test]; prev == "fail" {
					continue
				}
				res[ev.Test] = ev.Action
			}
		}
		_ = f.Close() // read-only
	}
	return res, nil
}

// Trace merges spec rows, references and (optional) executed results.
func Trace(spec []SpecTest, refs map[string][]Ref, results map[string]string) []Coverage {
	out := make([]Coverage, 0, len(spec))
	for _, st := range spec {
		c := Coverage{SpecTest: st, Refs: refs[st.ID]}
		sort.Slice(c.Refs, func(i, j int) bool {
			if c.Refs[i].File != c.Refs[j].File {
				return c.Refs[i].File < c.Refs[j].File
			}
			return c.Refs[i].Line < c.Refs[j].Line
		})
		c.Status = status(c.Refs, results)
		out = append(out, c)
	}
	return out
}

func status(refs []Ref, results map[string]string) string {
	if len(refs) == 0 {
		return "missing"
	}
	executed, passed, gaps := false, false, 0
	for _, r := range refs {
		if r.Gap != "" {
			gaps++
			continue
		}
		if r.Test == "" || results == nil {
			continue
		}
		a, ok := results[r.Test]
		if !ok && strings.Contains(r.Test, "/") {
			a, ok = results[r.Test[:strings.Index(r.Test, "/")]]
		}
		if !ok {
			continue
		}
		executed = true
		switch a {
		case "fail":
			return "fail"
		case "pass":
			passed = true
		}
	}
	switch {
	case gaps == len(refs):
		return "gap"
	case passed:
		return "pass"
	case executed:
		return "skip"
	default:
		return "covered"
	}
}

// WriteTraceMarkdown renders the matrix.
func WriteTraceMarkdown(w io.Writer, cov []Coverage) error {
	counts := map[string]int{}
	for _, c := range cov {
		counts[c.Status]++
	}
	bw := bufio.NewWriter(w)
	fmt.Fprintf(bw, "# Test-plan traceability\n\n")
	fmt.Fprintf(bw, "Spec test IDs: %d. ", len(cov))
	keys := []string{"pass", "covered", "skip", "gap", "fail", "missing"}
	var parts []string
	for _, k := range keys {
		if counts[k] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", k, counts[k]))
		}
	}
	fmt.Fprintf(bw, "%s.\n\n", strings.Join(parts, ", "))
	fmt.Fprintf(bw, "Status: `pass` executed and passed in this run; `covered` labelled test exists but was not executed by this run; `skip` executed but skipped (for example no database); `gap` the test is skipped with a recorded GAP; `fail`; `missing` no labelled test.\n\n")
	fmt.Fprintf(bw, "| ID | Status | Test(s) | Spec |\n|---|---|---|---|\n")
	for _, c := range cov {
		var where []string
		for _, r := range c.Refs {
			s := fmt.Sprintf("`%s:%d`", r.File, r.Line)
			if r.Test != "" {
				s += " " + r.Test
			}
			if r.Gap != "" {
				s += " (GAP: " + r.Gap + ")"
			}
			where = append(where, s)
		}
		desc := c.Description
		if len(desc) > 140 {
			desc = desc[:137] + "..."
		}
		desc = strings.ReplaceAll(desc, "|", "\\|")
		fmt.Fprintf(bw, "| %s | %s | %s | %s |\n", c.ID, c.Status, strings.Join(where, "<br>"), desc)
	}
	return bw.Flush()
}
