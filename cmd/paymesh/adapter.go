package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/paymesh/paymesh/adapters/template"
)

// paymesh adapter new|test: adapter development (05 §5.7, §5.8,
// docs/guides/adapter-development.md).
func cmdAdapter(ctx context.Context, args []string) error {
	return subcommand(ctx, "adapter", args, map[string]func(context.Context, []string) error{
		"new":  cmdAdapterNew,
		"test": cmdAdapterTest,
	})
}

// ---- paymesh adapter new ----

// adapterCodeRe is the accepted adapter code: lowercase, starts with a letter, 2..31 chars.
var adapterCodeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,30}$`)

// reservedAdapterCodes cannot be scaffolded: they name the scaffold itself or SDK packages, or
// cannot be a Go package name.
var reservedAdapterCodes = []string{"template", "sdk", "testkit", "all", "main", "internal", "testdata"}

// validateAdapterCode checks a new adapter code.
func validateAdapterCode(code string) error {
	if !adapterCodeRe.MatchString(code) {
		return fmt.Errorf("adapter code %q must match %s (lowercase letters, digits and _, starting with a letter)", code, adapterCodeRe)
	}
	if slices.Contains(reservedAdapterCodes, code) {
		return fmt.Errorf("adapter code %q is reserved", code)
	}
	if pkg := packageName(code); token.IsKeyword(pkg) || pkg == "" {
		return fmt.Errorf("adapter code %q would give the Go package name %q, which is a keyword", code, pkg)
	}
	return nil
}

// validateDisplayName checks a display name; it is written into YAML, Go comments and Markdown.
func validateDisplayName(name string) error {
	if strings.TrimSpace(name) == "" || len(name) > 64 {
		return errors.New("display name must be 1..64 characters")
	}
	for _, r := range name {
		if unicode.IsControl(r) || r == '"' || r == '\\' || r == '`' {
			return fmt.Errorf("display name %q must not contain quotes, backslashes or control characters", name)
		}
	}
	return nil
}

// packageName is the Go package name for a code: the code without underscores.
func packageName(code string) string { return strings.ReplaceAll(code, "_", "") }

// camelName is the exported-identifier form of a code: "acme_pay" → "AcmePay".
func camelName(code string) string {
	var b strings.Builder
	for _, part := range strings.Split(code, "_") {
		if part != "" {
			b.WriteString(strings.ToUpper(part[:1]) + part[1:])
		}
	}
	return b.String()
}

// defaultDisplayName derives a display name from a code: "acme_pay" → "Acme Pay".
func defaultDisplayName(code string) string {
	var parts []string
	for _, part := range strings.Split(code, "_") {
		if part != "" {
			parts = append(parts, strings.ToUpper(part[:1])+part[1:])
		}
	}
	return strings.Join(parts, " ")
}

// scaffoldVars are the substitutions applied to the scaffold.
type scaffoldVars struct {
	Code    string // provider code, e.g. "acme_pay"
	Name    string // display name, e.g. "Acme Pay"
	PkgPath string // slash path of the new package directory, e.g. "adapters/acme_pay"
}

// scaffoldMarker is the comment prefix authors grep for; it is never rewritten.
const scaffoldMarker = "TEMPLATE:"

// rewriter returns the replacer that turns scaffold text into the new adapter's text. The
// scaffold is written so that every "template"/"Template" is the provider code, the package
// name or an identifier embedding it; the only other uppercase use is the TEMPLATE: marker.
// strings.Replacer works in one pass and tries the pairs in order at each position, so the
// specific forms are listed before the generic ones and nothing is rewritten twice.
func rewriter(v scaffoldVars) *strings.Replacer {
	code, pkg, camel := v.Code, packageName(v.Code), camelName(v.Code)
	return strings.NewReplacer(
		"Template Pay", v.Name,
		scaffoldMarker, scaffoldMarker, // kept: authors grep for it
		"TEMPLATE", strings.ToUpper(code), // environment variables (PAYMESH_TEMPLATE_KEY_ID)
		`"template"`, `"`+code+`"`, // the Code constant and quoted codes
		"code: template", "code: "+code, // manifest.yaml
		"--adapter template", "--adapter "+code,
		"package template", "package "+pkg,
		"adapters/template", v.PkgPath,
		"Template", camel,
		"template", pkg,
	)
}

// scaffoldSkip lists scaffold files that are not copied (the embedding glue).
var scaffoldSkip = map[string]bool{"embed.go": true}

// scaffold copies every scaffold file from src into dst, which must not exist, rewriting names
// and contents. It returns the created files (relative, slash-separated). On error, dst is
// removed again.
func scaffold(src fs.FS, dst string, v scaffoldVars) (files []string, err error) {
	if _, err := os.Stat(dst); err == nil {
		return nil, fmt.Errorf("%s already exists; refusing to overwrite it", dst)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dst, 0o750); err != nil { // fails if dst appeared meanwhile
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dst)
		}
	}()
	r := rewriter(v)
	err = fs.WalkDir(src, ".", func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || p == "." {
			return werr
		}
		if scaffoldSkip[p] {
			return nil
		}
		out := filepath.Join(dst, filepath.FromSlash(r.Replace(p)))
		if d.IsDir() {
			return os.Mkdir(out, 0o750)
		}
		b, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		// Source files are meant to be committed and read by the whole team.
		if err := os.WriteFile(out, []byte(r.Replace(string(b))), 0o644); err != nil { //nolint:gosec // G306: source code, not a secret
			return err
		}
		files = append(files, path.Clean(r.Replace(p)))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func cmdAdapterNew(_ context.Context, args []string) error {
	fs := newFlags("adapter new", `--code <code> [--name "Display Name"] [--dir adapters]`)
	code := fs.String("code", "", "adapter code: lowercase [a-z][a-z0-9_]{1,30}, stable forever (required)")
	name := fs.String("name", "", "display name (default: derived from the code)")
	dir := fs.String("dir", "adapters", "directory that holds the adapters; the adapter is created in <dir>/<code>")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *code == "" || fs.NArg() > 0 {
		fs.Usage()
		return errUsage
	}
	if err := validateAdapterCode(*code); err != nil {
		return &exitError{code: 2, msg: err.Error()}
	}
	if *name == "" {
		*name = defaultDisplayName(*code)
	}
	if err := validateDisplayName(*name); err != nil {
		return &exitError{code: 2, msg: err.Error()}
	}
	dst := filepath.Join(*dir, *code)
	files, err := scaffold(template.Files, dst, scaffoldVars{Code: *code, Name: *name, PkgPath: filepath.ToSlash(dst)})
	if err != nil {
		return err
	}
	stdout("Created adapter %q (%s) in %s:\n", *code, *name, dst)
	for _, f := range files {
		stdout("  %s\n", f)
	}
	stdout(`
Next steps (docs/guides/adapter-development.md, spec 05 §5.8):
  1. Fill %[1]s/RESEARCH.md from the provider's official docs (spec 11 §11.1).
  2. Replace every provider placeholder:   grep -rn '%[2]s' %[1]s
  3. Implement the Provider methods and keep the status/error mappings as data (mapping.go).
  4. Run the offline conformance suite:     paymesh adapter test --adapter %[3]s --suite offline
  5. With a provider test account:         paymesh adapter test --adapter %[3]s --suite full --env test --live-test-account
  6. When it is ready, register it in adapters/all:
       func init() { Register(func() sdk.Provider { return %[4]s.New() }) }
     and open a pull request with the conformance report (maturity stays experimental).
`, filepath.ToSlash(dst), scaffoldMarker, *code, packageName(*code))
	return nil
}

// ---- paymesh adapter test ----

// Environment variables passed to adapter tests (documented in adapters/template/live_test.go).
const (
	envLiveTest     = "PAYMESH_ADAPTER_LIVE_TEST"
	envAdapterEnv   = "PAYMESH_ADAPTER_ENV"
	envAdapterSuite = "PAYMESH_ADAPTER_SUITE"
)

// blackholeProxy is an address nothing listens on. In the offline suite every proxy-aware HTTP
// client in the test process (net/http's default transport, sdk.NewHTTPClient) is pointed at
// it, so an accidental call to a real provider fails fast; loopback (testkit's fake provider)
// is never proxied by Go.
const blackholeProxy = "http://127.0.0.1:9"

// adapterTestEnv builds the environment of the `go test` process.
func adapterTestEnv(base []string, suite, env string, live bool) []string {
	drop := []string{envLiveTest, envAdapterEnv, envAdapterSuite}
	if suite == "offline" {
		drop = append(drop, "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
			"http_proxy", "https_proxy", "all_proxy", "no_proxy", "GOPROXY", "GOFLAGS")
	}
	out := make([]string, 0, len(base)+8)
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(drop, k) {
			out = append(out, kv)
		}
	}
	out = append(out, envAdapterSuite+"="+suite)
	if suite == "offline" {
		out = append(out,
			"HTTP_PROXY="+blackholeProxy, "HTTPS_PROXY="+blackholeProxy, "NO_PROXY=",
			// Modules are resolved before the run (go list); the run itself never downloads.
			"GOPROXY=off", "GOFLAGS=-mod=readonly")
	}
	if live {
		out = append(out, envLiveTest+"=1", envAdapterEnv+"="+env)
	}
	return out
}

// testEvent is one `go test -json` event (cmd/test2json).
type testEvent struct {
	Time       time.Time `json:"Time"`
	Action     string    `json:"Action"`
	Package    string    `json:"Package"`
	Test       string    `json:"Test"`
	Elapsed    float64   `json:"Elapsed"`
	Output     string    `json:"Output"`
	ImportPath string    `json:"ImportPath"`
}

// testResult is one test or package outcome in the report.
type testResult struct {
	Package string  `json:"package"`
	Test    string  `json:"test,omitempty"`
	Result  string  `json:"result"` // pass | fail | skip
	Elapsed float64 `json:"elapsed_seconds"`
}

// conformanceReport is written by --report (conformance-report.json, 05 §5.7).
type conformanceReport struct {
	Adapter         string       `json:"adapter"`
	Suite           string       `json:"suite"`
	Environment     string       `json:"environment"`
	LiveTestAccount bool         `json:"live_test_account"`
	Passed          bool         `json:"passed"`
	GoVersion       string       `json:"go_version"`
	PaymeshVersion  string       `json:"paymesh_version"`
	StartedAt       time.Time    `json:"started_at"`
	FinishedAt      time.Time    `json:"finished_at"`
	Summary         testSummary  `json:"summary"`
	Packages        []testResult `json:"packages"`
	Tests           []testResult `json:"tests"`
}

type testSummary struct {
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
}

// collectTestOutput streams `go test -json` output to w as plain test output and records the
// results. Lines that are not JSON (go command errors) are passed through unchanged.
func collectTestOutput(r io.Reader, w io.Writer) (pkgs, tests []testResult, err error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		var ev testEvent
		if len(line) == 0 || line[0] != '{' || json.Unmarshal(line, &ev) != nil || ev.Action == "" {
			fmt.Fprintf(w, "%s\n", line)
			continue
		}
		switch ev.Action {
		case "output", "build-output":
			fmt.Fprint(w, ev.Output)
		case "pass", "fail", "skip":
			res := testResult{Package: ev.Package, Test: ev.Test, Result: ev.Action, Elapsed: ev.Elapsed}
			if ev.Test == "" {
				pkgs = append(pkgs, res)
			} else {
				tests = append(tests, res)
			}
		case "build-fail":
			pkgs = append(pkgs, testResult{Package: ev.ImportPath, Result: "fail"})
		}
	}
	return pkgs, tests, sc.Err()
}

func summarize(tests []testResult) testSummary {
	var s testSummary
	for _, t := range tests {
		switch t.Result {
		case "pass":
			s.Passed++
		case "fail":
			s.Failed++
		case "skip":
			s.Skipped++
		}
	}
	return s
}

func cmdAdapterTest(ctx context.Context, args []string) error {
	fs := newFlags("adapter test", "--adapter <code> [--suite offline|full] [--env test] [--live-test-account] [--dir adapters] [--report file]")
	code := fs.String("adapter", "", "adapter code (required); tests ./<dir>/<code>/...")
	suite := fs.String("suite", "offline", "offline: fixtures and fake provider only, no network; full: everything, including live tests with --live-test-account")
	env := fs.String("env", "test", "provider environment for live tests (only test is allowed)")
	live := fs.Bool("live-test-account", false, "run live tests against the provider's test account (sets "+envLiveTest+"=1; needs --suite full)")
	dir := fs.String("dir", "adapters", "directory that holds the adapters")
	report := fs.String("report", "", "write a JSON conformance report to this file")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *code == "" || fs.NArg() > 0 {
		fs.Usage()
		return errUsage
	}
	if !adapterCodeRe.MatchString(*code) {
		return &exitError{code: 2, msg: fmt.Sprintf("adapter code %q must match %s", *code, adapterCodeRe)}
	}
	switch {
	case *suite != "offline" && *suite != "full":
		return &exitError{code: 2, msg: fmt.Sprintf("--suite must be offline or full, not %q", *suite)}
	case *env != "test":
		return &exitError{code: 2, msg: "--env must be test: conformance tests never run against live provider accounts"}
	case *live && *suite != "full":
		return &exitError{code: 2, msg: "--live-test-account needs --suite full"}
	}

	goBin, err := exec.LookPath("go")
	if err != nil {
		return &exitError{code: 1, msg: "the Go toolchain (`go`) was not found on PATH. `paymesh adapter test` is a developer " +
			"tool: it runs `go test` on the adapter's source, so run it from a PayMesh source checkout with Go installed (https://go.dev/dl/)"}
	}
	pkgDir := filepath.Join(*dir, *code)
	if st, err := os.Stat(pkgDir); err != nil || !st.IsDir() {
		return &exitError{code: 1, msg: fmt.Sprintf("adapter source %s not found: run from the repository root or pass --dir", pkgDir)}
	}
	pattern := filepath.ToSlash(pkgDir) + "/..."
	if !filepath.IsAbs(pkgDir) {
		pattern = "./" + pattern
	}
	if *suite == "full" && !*live {
		stdout("note: live tests skip without --live-test-account\n")
	}

	started := time.Now().UTC()
	if *suite == "offline" {
		// Resolve (and if needed download) modules first: the test run itself has no network.
		prep := exec.CommandContext(ctx, goBin, "list", "-deps", "-test", pattern)
		prep.Stdout, prep.Stderr = io.Discard, os.Stderr
		if err := prep.Run(); err != nil {
			return &exitError{code: 1, msg: fmt.Sprintf("resolving %s: %v", pattern, err)}
		}
	}
	cmd := exec.CommandContext(ctx, goBin, "test", "-json", "-count=1", pattern)
	cmd.Env = adapterTestEnv(os.Environ(), *suite, *env, *live)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stdout("go test -json -count=1 %s (suite %s)\n", pattern, *suite)
	if err := cmd.Start(); err != nil {
		return err
	}
	pkgs, tests, readErr := collectTestOutput(out, os.Stdout)
	runErr := cmd.Wait()
	if readErr != nil {
		return readErr
	}
	var exitErr *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exitErr) {
		return runErr // killed, interrupted, ...
	}
	sum := summarize(tests)
	passed := runErr == nil && sum.Failed == 0 && !slices.ContainsFunc(pkgs, func(r testResult) bool { return r.Result == "fail" })

	if *report != "" {
		goVersion, _ := exec.CommandContext(ctx, goBin, "env", "GOVERSION").Output()
		rep := conformanceReport{
			Adapter: *code, Suite: *suite, Environment: *env, LiveTestAccount: *live, Passed: passed,
			GoVersion: strings.TrimSpace(string(goVersion)), PaymeshVersion: version,
			StartedAt: started, FinishedAt: time.Now().UTC(), Summary: sum,
			Packages: nonNil(pkgs), Tests: nonNil(tests),
		}
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*report, append(b, '\n'), 0o644); err != nil { //nolint:gosec // G306: a test report, not a secret
			return fmt.Errorf("write report: %w", err)
		}
		stdout("conformance report written to %s\n", *report)
	}
	stdout("adapter %s, suite %s: %d passed, %d failed, %d skipped\n", *code, *suite, sum.Passed, sum.Failed, sum.Skipped)
	if !passed {
		return &exitError{code: 1, msg: fmt.Sprintf("adapter %s failed the %s suite", *code, *suite)}
	}
	return nil
}

func nonNil(r []testResult) []testResult {
	if r == nil {
		return []testResult{}
	}
	return r
}
