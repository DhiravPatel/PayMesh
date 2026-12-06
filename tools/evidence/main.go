// Command evidence assembles the release evidence bundle (spec 17 §17.2) and the test-plan
// traceability matrix.
//
//	go run ./tools/evidence                               # static evidence only (fast)
//	go run ./tools/evidence -run unit,oracle,scenario,conformance -strict
//	go run ./tools/evidence -run all -external ./release-inputs -strict
//	go run ./tools/evidence -results integration.json    # traceability from an earlier go test -json run
//
// Suites (-run, comma-separated, or "all"):
//
//	unit         go test -json ./... (integration tests run when PAYMESH_TEST_DATABASE_URL is set)
//	oracle       Appendix A failover oracle (TST-RTE-008)
//	scenario     sandbox scenario suite (test/scenarios)
//	conformance  `paymesh adapter test --suite offline --report` for every adapter
//	chaos        black-box operations tests in test/chaos (needs the database)
//	e2e          dashboard Playwright suite (npm run e2e:local in web/dashboard)
//	static       golangci-lint and govulncheck (when installed)
//
// Evidence that only exists outside this repository (pentest summary, load-test results with
// hardware, restore drills of production backups, release signatures, SBOMs and provenance from
// the release workflow) is read from -external: pentest/, load/, backup/, release/.
//
// The command exits 1 when a check fails (a suite it ran, traceability, licences, the
// capability matrix). With -strict it also exits 1 when any item is missing, not run or
// external evidence is absent (release).
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// SuiteResult is one executed suite.
type SuiteResult struct {
	Name     string   `json:"name"`
	Command  []string `json:"command"`
	ExitCode int      `json:"exit_code"`
	Seconds  float64  `json:"seconds"`
	Passed   int      `json:"passed"`
	Failed   int      `json:"failed"`
	Skipped  int      `json:"skipped"`
	Log      string   `json:"log"`
	JSON     string   `json:"json,omitempty"`
	Note     string   `json:"note,omitempty"`
}

// Item is one line of the 17.2 checklist.
type Item struct {
	Name   string   `json:"name"`
	Status string   `json:"status"` // ok | failed | missing | external | not_run
	Detail string   `json:"detail"`
	Files  []string `json:"files,omitempty"`
}

type bundle struct {
	root, out, external string
	suites              []SuiteResult
	items               []Item
	goJSON              []string
}

func main() {
	var (
		root     = flag.String("root", ".", "repository root")
		out      = flag.String("out", "dist/evidence", "output directory (replaced)")
		run      = flag.String("run", "", "suites to execute: unit,oracle,scenario,conformance,chaos,e2e,static or all")
		external = flag.String("external", "", "directory with externally produced evidence (pentest/, load/, backup/, release/)")
		strict   = flag.Bool("strict", false, "exit 1 unless every evidence item is ok")
		results  = flag.String("results", "", "comma-separated `go test -json` files from an earlier run, used for traceability")
	)
	flag.Parse()
	if err := mainErr(*root, *out, *run, *external, *results, *strict); err != nil {
		fmt.Fprintln(os.Stderr, "evidence:", err)
		os.Exit(1)
	}
}

// sourceItemName names the bundle item recording the source commit.
const sourceItemName = "Source commit"

func mainErr(root, out, run, external, results string, strict bool) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(out) {
		out = filepath.Join(root, out)
	}
	if err := os.RemoveAll(out); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(out, "tests"), 0o755); err != nil {
		return err
	}
	b := &bundle{root: root, out: out, external: external}
	for _, r := range strings.Split(results, ",") {
		if r = strings.TrimSpace(r); r != "" {
			abs, err := filepath.Abs(r)
			if err != nil {
				return err
			}
			b.goJSON = append(b.goJSON, abs)
		}
	}
	suites := parseSuites(run)
	ctx := context.Background()

	b.sourceItem()
	for _, s := range []string{"static", "unit", "oracle", "scenario", "conformance", "chaos", "e2e"} {
		if suites[s] {
			if err := b.runSuite(ctx, s); err != nil {
				return err
			}
		}
	}
	if err := b.traceability(); err != nil {
		return err
	}
	if err := b.licences(); err != nil {
		return err
	}
	if err := b.capabilities(ctx); err != nil {
		return err
	}
	b.suiteItems(suites)
	b.docItems()
	b.externalItems()
	if err := b.writeIndex(); err != nil {
		return err
	}
	bad, failed := 0, []string{}
	for _, it := range b.items {
		if it.Status != "ok" {
			bad++
		}
		// A failing check is an error even without -strict (nightly, local runs); the source
		// item is not a check: an uncommitted tree matters only for a release (-strict).
		if it.Status == "failed" && it.Name != sourceItemName {
			failed = append(failed, it.Name)
		}
	}
	fmt.Printf("evidence bundle: %s (%d items, %d not ok)\n", out, len(b.items), bad)
	if strict && bad > 0 {
		return fmt.Errorf("%d evidence items are not ok (see %s)", bad, filepath.Join(out, "README.md"))
	}
	if len(failed) > 0 {
		return fmt.Errorf("failing: %s (see %s)", strings.Join(failed, "; "), filepath.Join(out, "README.md"))
	}
	return nil
}

func parseSuites(s string) map[string]bool {
	m := map[string]bool{}
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "all" {
			for _, k := range []string{"unit", "oracle", "scenario", "conformance", "chaos", "e2e", "static"} {
				m[k] = true
			}
		} else if p != "" {
			m[p] = true
		}
	}
	return m
}

func (b *bundle) add(it Item) { b.items = append(b.items, it) }

func (b *bundle) rel(p string) string {
	r, err := filepath.Rel(b.out, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(r)
}

// ---- source commit

func (b *bundle) sourceItem() {
	commit := strings.TrimSpace(b.cmdOutput("git", "rev-parse", "HEAD"))
	dirty := strings.TrimSpace(b.cmdOutput("git", "status", "--porcelain"))
	it := Item{Name: sourceItemName, Status: "ok"}
	switch {
	case commit == "" || strings.Contains(commit, "fatal"):
		it.Status, it.Detail = "missing", "no git commit: the bundle must be produced from a committed tree"
	case dirty != "":
		it.Status, it.Detail = "failed", commit+" with uncommitted changes"
	default:
		it.Detail = commit
	}
	it.Detail += fmt.Sprintf("; %s %s/%s", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	b.add(it)
}

func (b *bundle) cmdOutput(name string, args ...string) string {
	cmd := exec.Command(name, args...)
	cmd.Dir = b.root
	o, err := cmd.CombinedOutput()
	if err != nil {
		return ""
	}
	return string(o)
}

// ---- suites

func (b *bundle) runSuite(ctx context.Context, name string) error {
	switch name {
	case "unit":
		note := "integration tests skipped: PAYMESH_TEST_DATABASE_URL not set"
		if os.Getenv("PAYMESH_TEST_DATABASE_URL") != "" {
			note = "integration tests ran against PAYMESH_TEST_DATABASE_URL"
		}
		b.goTest(ctx, "unit", note, "-count=1", "-timeout", "45m", "./...")
	case "oracle":
		b.goTest(ctx, "oracle", "", "-count=1", "-run", "^TestAppendixAOracle$", "./internal/failover/")
	case "scenario":
		b.goTest(ctx, "scenario", "", "-count=1", "-run", "^TestScenarios$|^TestMagicValueCoverage$", "./internal/scenario/")
	case "chaos":
		if _, err := os.Stat(filepath.Join(b.root, "test", "chaos")); err != nil {
			b.suites = append(b.suites, SuiteResult{Name: "chaos", ExitCode: -1, Note: "test/chaos not present"})
			return nil
		}
		b.goTest(ctx, "chaos", "", "-count=1", "-timeout", "30m", "./test/chaos/...")
	case "conformance":
		return b.conformance(ctx)
	case "e2e":
		dir := filepath.Join(b.root, "web", "dashboard")
		b.command(ctx, "e2e", dir, "", "npm", "run", "e2e:local")
	case "static":
		lint := firstExisting("golangci-lint", filepath.Join(os.Getenv("HOME"), "go", "bin", "golangci-lint"))
		if lint == "" {
			b.suites = append(b.suites, SuiteResult{Name: "golangci-lint", ExitCode: -1, Note: "golangci-lint not installed"})
		} else {
			b.command(ctx, "golangci-lint", b.root, "", lint, "run", "./...")
		}
		vuln := firstExisting("govulncheck", filepath.Join(os.Getenv("HOME"), "go", "bin", "govulncheck"))
		if vuln == "" {
			b.suites = append(b.suites, SuiteResult{Name: "govulncheck", ExitCode: -1, Note: "govulncheck not installed (go install golang.org/x/vuln/cmd/govulncheck@latest)"})
		} else {
			b.command(ctx, "govulncheck", b.root, "", vuln, "./...")
		}
	default:
		return fmt.Errorf("unknown suite %q", name)
	}
	return nil
}

func firstExisting(names ...string) string {
	for _, n := range names {
		if filepath.IsAbs(n) {
			if _, err := os.Stat(n); err == nil {
				return n
			}
			continue
		}
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

func (b *bundle) goTest(ctx context.Context, name, note string, args ...string) {
	jsonPath := filepath.Join(b.out, "tests", name+".json")
	full := append([]string{"test", "-json"}, args...)
	res := b.command(ctx, name, b.root, jsonPath, "go", full...)
	b.goJSON = append(b.goJSON, jsonPath)
	p, f, s := countGoJSON(jsonPath)
	res.Passed, res.Failed, res.Skipped, res.Note = p, f, s, note
	res.JSON = b.rel(jsonPath)
	b.suites[len(b.suites)-1] = *res
}

// command runs a suite command; stdout goes to stdoutPath when set, everything else to the log.
func (b *bundle) command(ctx context.Context, name, dir, stdoutPath string, bin string, args ...string) *SuiteResult {
	logPath := filepath.Join(b.out, "tests", name+".log")
	logf, _ := os.Create(logPath)
	defer logf.Close()
	var stdout io.Writer = logf
	if stdoutPath != "" {
		f, err := os.Create(stdoutPath)
		if err == nil {
			defer f.Close()
			stdout = f
		}
	}
	fmt.Printf("==> %s: %s %s\n", name, bin, strings.Join(args, " "))
	start := time.Now()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, stdout, logf
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		code = -1
		fmt.Fprintln(logf, err)
	}
	res := SuiteResult{Name: name, Command: append([]string{bin}, args...), ExitCode: code, Seconds: time.Since(start).Seconds(), Log: b.rel(logPath)}
	b.suites = append(b.suites, res)
	return &b.suites[len(b.suites)-1]
}

func countGoJSON(path string) (pass, fail, skip int) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	for {
		var ev struct{ Action, Test string }
		if dec.Decode(&ev) != nil {
			return
		}
		if ev.Test == "" {
			continue
		}
		switch ev.Action {
		case "pass":
			pass++
		case "fail":
			fail++
		case "skip":
			skip++
		}
	}
}

func (b *bundle) conformance(ctx context.Context) error {
	dir := filepath.Join(b.out, "conformance")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	bin := filepath.Join(b.out, "tests", "paymesh")
	if r := b.command(ctx, "build-paymesh", b.root, "", "go", "build", "-o", bin, "./cmd/paymesh"); r.ExitCode != 0 {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(b.root, "adapters"))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(b.root, "adapters", e.Name(), "manifest.yaml")); err != nil {
			continue // sdk, all, template helpers without a provider manifest
		}
		if e.Name() == "template" {
			continue
		}
		report := filepath.Join(dir, e.Name()+".json")
		b.command(ctx, "conformance-"+e.Name(), b.root, "", bin, "adapter", "test", "--adapter", e.Name(), "--suite", "offline", "--report", report)
	}
	_ = os.Remove(bin)
	return nil
}

// ---- generated reports

func (b *bundle) traceability() error {
	f, err := os.Open(filepath.Join(b.root, "docs", "PayMesh_Specification.md"))
	if err != nil {
		return err
	}
	spec, err := ParseSpec(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	refs, err := ScanRefs(b.root)
	if err != nil {
		return err
	}
	var results map[string]string
	if len(b.goJSON) > 0 {
		if results, err = LoadGoTestJSON(b.goJSON); err != nil {
			return err
		}
	}
	cov := Trace(spec, refs, results)
	if err := writeJSON(filepath.Join(b.out, "traceability.json"), cov); err != nil {
		return err
	}
	md := filepath.Join(b.out, "traceability.md")
	if err := writeWith(md, func(w io.Writer) error { return WriteTraceMarkdown(w, cov) }); err != nil {
		return err
	}
	counts := map[string]int{}
	for _, c := range cov {
		counts[c.Status]++
	}
	it := Item{Name: "Test-plan traceability", Files: []string{"traceability.md", "traceability.json"}}
	it.Detail = fmt.Sprintf("%d spec test IDs: pass %d, covered (not executed) %d, skipped %d, gap %d, fail %d, missing %d",
		len(cov), counts["pass"], counts["covered"], counts["skip"], counts["gap"], counts["fail"], counts["missing"])
	switch {
	case counts["fail"] > 0:
		it.Status = "failed"
	case counts["missing"] > 0 || counts["gap"] > 0 || counts["skip"] > 0 || results == nil:
		it.Status = "missing"
	default:
		it.Status = "ok"
	}
	b.add(it)
	// Subsets the bundle names separately.
	for _, sub := range []struct{ name, prefix string }{
		{"Tenant isolation report", "TST-TEN-"},
		{"Security test report", "TST-SEC-"},
	} {
		b.add(subsetItem(sub.name, sub.prefix, cov, results != nil))
	}
	return nil
}

func subsetItem(name, prefix string, cov []Coverage, executed bool) Item {
	it := Item{Name: name, Files: []string{"traceability.md"}}
	var bad []string
	n := 0
	for _, c := range cov {
		if !strings.HasPrefix(c.ID, prefix) {
			continue
		}
		n++
		if c.Status != "pass" {
			bad = append(bad, c.ID+"="+c.Status)
		}
	}
	switch {
	case !executed:
		it.Status, it.Detail = "not_run", fmt.Sprintf("%d %s* tests; run with -run unit and a database", n, prefix)
	case len(bad) == 0:
		it.Status, it.Detail = "ok", fmt.Sprintf("all %d %s* tests passed", n, prefix)
	default:
		it.Status, it.Detail = "failed", strings.Join(bad, ", ")
	}
	return it
}

func (b *bundle) licences() error {
	deps, err := GoDependencies(b.root, "./cmd/paymesh")
	if err != nil {
		return err
	}
	for _, app := range []string{"dashboard", "checkout"} {
		lock := filepath.Join(b.root, "web", app, "package-lock.json")
		if _, err := os.Stat(lock); err != nil {
			continue
		}
		d, err := NPMDependencies(lock, "web/"+app)
		if err != nil {
			return err
		}
		deps = append(deps, d...)
	}
	if err := writeJSON(filepath.Join(b.out, "licences.json"), deps); err != nil {
		return err
	}
	if err := writeWith(filepath.Join(b.out, "licences.md"), func(w io.Writer) error { return WriteLicenseMarkdown(w, deps) }); err != nil {
		return err
	}
	var denied, review []string
	for _, d := range deps {
		switch d.Verdict {
		case "denied":
			denied = append(denied, d.Name+" ("+d.License+")")
		case "review":
			review = append(review, d.Name+" ("+d.License+")")
		}
	}
	it := Item{Name: "Licence scan", Files: []string{"licences.md", "licences.json"}, Status: "ok",
		Detail: fmt.Sprintf("%d shipped components", len(deps))}
	if len(review) > 0 {
		it.Detail += "; needs review: " + strings.Join(review, ", ")
	}
	if len(denied) > 0 {
		it.Status, it.Detail = "failed", "denied licences: "+strings.Join(denied, ", ")
	}
	b.add(it)
	return nil
}

func (b *bundle) capabilities(ctx context.Context) error {
	rows, err := BuildCapabilityMatrix(ctx, filepath.Join(b.out, "conformance"))
	if err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(b.out, "capability-matrix.json"), rows); err != nil {
		return err
	}
	if err := writeWith(filepath.Join(b.out, "capability-matrix.md"), func(w io.Writer) error { return WriteCapabilityMarkdown(w, rows) }); err != nil {
		return err
	}
	it := Item{Name: "Provider capability matrix", Files: []string{"capability-matrix.md", "capability-matrix.json"}, Status: "ok"}
	var noReport []string
	for _, r := range rows {
		if r.Report == nil {
			noReport = append(noReport, r.Code)
		}
	}
	it.Detail = fmt.Sprintf("%d adapters", len(rows))
	if len(noReport) > 0 {
		it.Status = "missing"
		it.Detail += "; no conformance report for: " + strings.Join(noReport, ", ") + " (run with -run conformance)"
	}
	b.add(it)
	return nil
}

// suiteItems turns executed suites into checklist items.
func (b *bundle) suiteItems(ran map[string]bool) {
	find := func(prefix string) []SuiteResult {
		var out []SuiteResult
		for _, s := range b.suites {
			if s.Name == prefix || strings.HasPrefix(s.Name, prefix+"-") {
				out = append(out, s)
			}
		}
		return out
	}
	for _, s := range []struct{ key, name string }{
		{"unit", "Unit and integration test report"},
		{"oracle", "Appendix A oracle report"},
		{"scenario", "Scenario test report"},
		{"conformance", "Conformance reports"},
		{"chaos", "Operations and chaos test report (incl. TST-OPS-004..007)"},
		{"e2e", "E2E (Playwright) report"},
		{"static", "Static analysis"},
	} {
		it := Item{Name: s.name}
		rs := find(s.key)
		if s.key == "static" {
			rs = append(find("golangci-lint"), find("govulncheck")...)
		}
		if !ran[s.key] || len(rs) == 0 {
			it.Status, it.Detail = "not_run", "run with -run "+s.key
			b.add(it)
			continue
		}
		it.Status = "ok"
		var parts []string
		for _, r := range rs {
			if r.Log != "" {
				it.Files = append(it.Files, r.Log)
			}
			if r.JSON != "" {
				it.Files = append(it.Files, r.JSON)
			}
			st := fmt.Sprintf("%s exit %d", r.Name, r.ExitCode)
			if r.Passed+r.Failed+r.Skipped > 0 {
				st += fmt.Sprintf(" (%d passed, %d failed, %d skipped)", r.Passed, r.Failed, r.Skipped)
			}
			if r.Note != "" {
				st += " – " + r.Note
			}
			parts = append(parts, st)
			if r.ExitCode != 0 {
				it.Status = "failed"
				if r.ExitCode == -1 && r.Log == "" {
					it.Status = "missing"
				}
			}
		}
		if s.key == "unit" && os.Getenv("PAYMESH_TEST_DATABASE_URL") == "" && it.Status == "ok" {
			it.Status = "missing"
		}
		it.Detail = strings.Join(parts, "; ")
		b.add(it)
	}
	b.add(b.traceStatusItem("Migration test report", "TST-OPS-006"))
	b.add(b.traceStatusItem("Backup/restore evidence (drill)", "TST-OPS-007"))
}

func (b *bundle) traceStatusItem(name, id string) Item {
	it := Item{Name: name, Files: []string{"traceability.md"}}
	var cov []Coverage
	data, err := os.ReadFile(filepath.Join(b.out, "traceability.json"))
	if err == nil {
		_ = json.Unmarshal(data, &cov)
	}
	for _, c := range cov {
		if c.ID == id {
			it.Detail = id + " " + c.Status
			if c.Status == "pass" {
				it.Status = "ok"
			} else {
				it.Status = "not_run"
				if c.Status == "fail" {
					it.Status = "failed"
				}
			}
			return it
		}
	}
	it.Status, it.Detail = "missing", id+" not in the specification"
	return it
}

// docItems copies the documents the bundle must carry.
func (b *bundle) docItems() {
	for _, d := range []struct{ name, src string }{
		{"Known limitations", "docs/operations/known-limitations.md"},
		{"Rollback procedure", "docs/guides/upgrading.md"},
	} {
		it := Item{Name: d.name}
		if err := copyFile(filepath.Join(b.root, d.src), filepath.Join(b.out, "docs", filepath.Base(d.src))); err != nil {
			it.Status, it.Detail = "missing", d.src+" not found"
		} else {
			it.Status, it.Detail, it.Files = "ok", d.src, []string{"docs/" + filepath.Base(d.src)}
		}
		b.add(it)
	}
	// Runbook version: a digest over the runbook set, so a release names exactly what operators use.
	dir := filepath.Join(b.root, "docs", "operations", "runbooks")
	files, _ := filepath.Glob(filepath.Join(dir, "*.md"))
	sort.Strings(files)
	h := sha256.New()
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		fmt.Fprintf(h, "%s\x00%d\x00", filepath.Base(f), len(data))
		h.Write(data)
	}
	it := Item{Name: "Runbook version"}
	if len(files) == 0 {
		it.Status, it.Detail = "missing", "docs/operations/runbooks is empty"
	} else {
		it.Status = "ok"
		it.Detail = fmt.Sprintf("sha256:%s over %d runbooks in docs/operations/runbooks", hex.EncodeToString(h.Sum(nil))[:16], len(files))
	}
	b.add(it)
}

// externalItems records evidence produced outside this command.
func (b *bundle) externalItems() {
	for _, e := range []struct{ name, dir, how string }{
		{"SBOM, signatures and provenance", "release", "produced by .github/workflows/release.yml (CycloneDX SBOMs, cosign signatures, SLSA provenance); copy the release assets into <external>/release/"},
		{"Pentest summary", "pentest", "external penetration test summary with high/critical findings fixed (17.1 phase 12)"},
		{"Load-test results with hardware", "load", "k6 results for the 12 §12.6 profiles with hardware, configuration and dataset (test/load/k6)"},
		{"Production backup restore evidence", "backup", "weekly restore drill output (`paymesh backup verify --scratch-database-url`, 15 §15.6)"},
	} {
		it := Item{Name: e.name, Status: "external", Detail: e.how}
		if b.external != "" {
			src := filepath.Join(b.external, e.dir)
			if st, err := os.Stat(src); err == nil && st.IsDir() {
				n, err := copyTree(src, filepath.Join(b.out, "external", e.dir))
				if err == nil && n > 0 {
					it.Status = "ok"
					it.Detail = fmt.Sprintf("%d files from %s", n, src)
					it.Files = []string{"external/" + e.dir + "/"}
				}
			}
		}
		b.add(it)
	}
}

// ---- output

func (b *bundle) writeIndex() error {
	if err := writeJSON(filepath.Join(b.out, "suites.json"), b.suites); err != nil {
		return err
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# PayMesh release evidence bundle\n\nGenerated %s by `go run ./tools/evidence` (spec 17 §17.2).\n\n", time.Now().UTC().Format(time.RFC3339))
	fmt.Fprintf(&buf, "| Item | Status | Detail | Files |\n|---|---|---|---|\n")
	for _, it := range b.items {
		var files []string
		for _, f := range it.Files {
			files = append(files, "["+f+"]("+f+")")
		}
		fmt.Fprintf(&buf, "| %s | %s | %s | %s |\n", it.Name, it.Status, strings.ReplaceAll(it.Detail, "|", "/"), strings.Join(files, "<br>"))
	}
	fmt.Fprintf(&buf, "\nStatus: `ok` present and passing; `failed` present and failing; `missing` required but absent; `not_run` the suite was not selected; `external` produced outside this command (pass -external).\n")
	if err := os.WriteFile(filepath.Join(b.out, "README.md"), buf.Bytes(), 0o644); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(b.out, "evidence.json"), b.items); err != nil {
		return err
	}
	return b.writeChecksums()
}

// writeChecksums lists sha256 sums of every file in the bundle (SHA256SUMS format).
func (b *bundle) writeChecksums() error {
	var lines []string
	err := filepath.WalkDir(b.out, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Base(p) == "SHA256SUMS" {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		lines = append(lines, hex.EncodeToString(sum[:])+"  "+b.rel(p))
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(lines)
	return os.WriteFile(filepath.Join(b.out, "SHA256SUMS"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func writeWith(path string, fn func(io.Writer) error) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := fn(f); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

func copyTree(src, dst string) (int, error) {
	n := 0
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // never follow links out of the evidence directory
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		n++
		return copyFile(p, filepath.Join(dst, rel))
	})
	return n, err
}
