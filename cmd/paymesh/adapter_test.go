package main

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/paymesh/paymesh/adapters/template"
)

func TestValidateAdapterCode(t *testing.T) {
	for _, ok := range []string{"acmepay", "acme_pay", "a1", "pay2go", "x" + strings.Repeat("y", 30)} {
		if err := validateAdapterCode(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "a", "Acme", "1pay", "_pay", "acme-pay", "acme pay", "acmé",
		"x" + strings.Repeat("y", 31), "template", "sdk", "all", "main", "go", "func", "type", "ty_pe"} {
		if err := validateAdapterCode(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestNames(t *testing.T) {
	cases := []struct{ code, pkg, camel, name string }{
		{"acmepay", "acmepay", "Acmepay", "Acmepay"},
		{"acme_pay", "acmepay", "AcmePay", "Acme Pay"},
		{"pay_u_2", "payu2", "PayU2", "Pay U 2"},
	}
	for _, c := range cases {
		if packageName(c.code) != c.pkg || camelName(c.code) != c.camel || defaultDisplayName(c.code) != c.name {
			t.Errorf("%s → %q %q %q", c.code, packageName(c.code), camelName(c.code), defaultDisplayName(c.code))
		}
	}
	for _, bad := range []string{"", " ", `Acme "Pay"`, "Acme\nPay", `a\b`, strings.Repeat("x", 65)} {
		if validateDisplayName(bad) == nil {
			t.Errorf("display name %q accepted", bad)
		}
	}
}

func TestRewriter(t *testing.T) {
	r := rewriter(scaffoldVars{Code: "acme_pay", Name: "Acme Pay", PkgPath: "adapters/acme_pay"})
	cases := map[string]string{
		"package template":                         "package acmepay",
		"// Package template is the adapter":       "// Package acmepay is the adapter",
		`const Code = "template"`:                  `const Code = "acme_pay"`,
		"code: template":                           "code: acme_pay",
		`display_name: "Template Pay"`:             `display_name: "Acme Pay"`,
		"X-Template-Signature":                     "X-AcmePay-Signature",
		"sandbox.template.example":                 "sandbox.acmepay.example",
		"PAYMESH_TEMPLATE_KEY_ID":                  "PAYMESH_ACME_PAY_KEY_ID",
		"// TEMPLATE: fill this in":                "// TEMPLATE: fill this in",
		"go test ./adapters/template/...":          "go test ./adapters/acme_pay/...",
		"paymesh adapter test --adapter template":  "paymesh adapter test --adapter acme_pay",
		"templateRef, TemplateClient":              "acmepayRef, AcmePayClient",
		"nothing to change":                        "nothing to change",
		"TEMPLATE: Template Pay uses template ids": "TEMPLATE: Acme Pay uses acmepay ids",
	}
	for in, want := range cases {
		if got := r.Replace(in); got != want {
			t.Errorf("%q → %q, want %q", in, got, want)
		}
	}
}

// scaffoldWord matches what must not survive rewriting: any case of "template" except the
// TEMPLATE: marker.
var scaffoldWord = regexp.MustCompile(`(?i)template`)

func TestScaffoldRealTemplate(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "adapters", "acmedemo")
	files, err := scaffold(template.Files, dst, scaffoldVars{Code: "acmedemo", Name: "Acme Demo", PkgPath: "adapters/acmedemo"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"manifest.yaml": false, "RESEARCH.md": false, "fixtures/README.md": false,
		"adapter.go": false, "adapter_test.go": false, "fuzz_test.go": false, "live_test.go": false}
	for _, f := range files {
		if f == "embed.go" {
			t.Fatal("embed.go must not be copied")
		}
		if _, ok := want[f]; ok {
			want[f] = true
		}
	}
	for f, seen := range want {
		if !seen {
			t.Errorf("%s not scaffolded (got %v)", f, files)
		}
	}
	markers := 0
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dst, filepath.FromSlash(f)))
		if err != nil {
			t.Fatal(err)
		}
		markers += bytes.Count(b, []byte(scaffoldMarker))
		rest := strings.ReplaceAll(string(b), scaffoldMarker, "")
		if loc := scaffoldWord.FindStringIndex(rest); loc != nil {
			lo, hi := max(loc[0]-30, 0), min(loc[1]+30, len(rest))
			t.Errorf("%s still mentions the scaffold: %q", f, rest[lo:hi])
		}
		if strings.HasSuffix(f, ".go") && !bytes.HasPrefix(b, []byte("package acmedemo\n")) && !bytes.Contains(b, []byte("\npackage acmedemo\n")) {
			t.Errorf("%s: package clause not rewritten", f)
		}
	}
	if markers == 0 {
		t.Error("TEMPLATE: markers were lost")
	}
	adapter, _ := os.ReadFile(filepath.Join(dst, "adapter.go"))
	manifest, _ := os.ReadFile(filepath.Join(dst, "manifest.yaml"))
	if !bytes.Contains(adapter, []byte(`const Code = "acmedemo"`)) || !bytes.Contains(manifest, []byte("code: acmedemo\n")) ||
		!bytes.Contains(manifest, []byte(`display_name: "Acme Demo"`)) {
		t.Error("code or display name not rewritten")
	}

	// The target directory must not exist.
	if _, err := scaffold(template.Files, dst, scaffoldVars{Code: "acmedemo", Name: "x", PkgPath: "x"}); err == nil {
		t.Fatal("existing directory overwritten")
	}
}

func TestScaffoldCleansUpOnError(t *testing.T) {
	src := fstest.MapFS{
		"a.go":     {Data: []byte("package template\n")},
		"sub":      {Mode: fs.ModeDir},
		"sub/b.md": {Data: []byte("Template Pay")},
	}
	dst := filepath.Join(t.TempDir(), "x")
	files, err := scaffold(src, dst, scaffoldVars{Code: "acme", Name: "Acme", PkgPath: "adapters/acme"})
	if err != nil || len(files) != 2 {
		t.Fatalf("files = %v err = %v", files, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "sub", "b.md")); string(b) != "Acme" {
		t.Fatalf("b.md = %q", b)
	}
	// "template/" is rewritten to "acme/", which collides with the file "acme".
	bad := fstest.MapFS{"acme": {Data: []byte("x")}, "template/b.md": {Data: []byte("y")}}
	dst2 := filepath.Join(t.TempDir(), "y")
	if _, err := scaffold(bad, dst2, scaffoldVars{Code: "acme", Name: "Acme", PkgPath: "p"}); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := os.Stat(dst2); !os.IsNotExist(err) {
		t.Fatal("partial scaffold left behind")
	}
}

func TestAdapterTestEnv(t *testing.T) {
	base := []string{"PATH=/bin", "PAYMESH_ADAPTER_LIVE_TEST=1", "HTTPS_PROXY=http://corp:3128", "GOFLAGS=-race", "HOME=/h"}
	get := func(env []string, k string) (string, bool) {
		for _, kv := range env {
			if key, v, _ := strings.Cut(kv, "="); key == k {
				return v, true
			}
		}
		return "", false
	}
	off := adapterTestEnv(base, "offline", "test", false)
	if _, ok := get(off, envLiveTest); ok {
		t.Fatal("offline suite must not enable live tests")
	}
	if v, _ := get(off, "HTTPS_PROXY"); v != blackholeProxy {
		t.Fatalf("offline HTTPS_PROXY = %q", v)
	}
	if v, _ := get(off, "GOPROXY"); v != "off" {
		t.Fatalf("offline GOPROXY = %q", v)
	}
	if v, _ := get(off, envAdapterSuite); v != "offline" {
		t.Fatal("suite not exported")
	}
	if v, _ := get(off, "PATH"); v != "/bin" {
		t.Fatal("PATH lost")
	}
	full := adapterTestEnv(base, "full", "test", true)
	if v, _ := get(full, envLiveTest); v != "1" {
		t.Fatal("live flag not set")
	}
	if v, _ := get(full, envAdapterEnv); v != "test" {
		t.Fatal("env not set")
	}
	if v, _ := get(full, "HTTPS_PROXY"); v != "http://corp:3128" {
		t.Fatal("full suite must keep the user's proxy")
	}
	if _, ok := get(adapterTestEnv(base, "full", "test", false), envLiveTest); ok {
		t.Fatal("inherited live flag must be cleared without --live-test-account")
	}
}

func TestCollectTestOutput(t *testing.T) {
	in := strings.Join([]string{
		`{"Action":"start","Package":"p"}`,
		`{"Action":"run","Package":"p","Test":"TestA"}`,
		`{"Action":"output","Package":"p","Test":"TestA","Output":"=== RUN   TestA\n"}`,
		`{"Action":"pass","Package":"p","Test":"TestA","Elapsed":0.01}`,
		`{"Action":"fail","Package":"p","Test":"TestB","Elapsed":0.02}`,
		`{"Action":"skip","Package":"p","Test":"TestLive","Elapsed":0}`,
		`{"Action":"fail","Package":"p","Elapsed":0.5}`,
		`{"ImportPath":"q","Action":"build-output","Output":"q.go:1: syntax error\n"}`,
		`{"ImportPath":"q","Action":"build-fail"}`,
		`go: plain line`,
	}, "\n")
	var out bytes.Buffer
	pkgs, tests, err := collectTestOutput(strings.NewReader(in), &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(tests) != 3 || len(pkgs) != 2 || pkgs[1].Package != "q" || pkgs[1].Result != "fail" {
		t.Fatalf("pkgs = %+v tests = %+v", pkgs, tests)
	}
	if s := summarize(tests); s.Passed != 1 || s.Failed != 1 || s.Skipped != 1 {
		t.Fatalf("summary = %+v", s)
	}
	for _, want := range []string{"=== RUN   TestA\n", "syntax error", "go: plain line"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

// TestScaffoldVets scaffolds into a throwaway module that replaces github.com/paymesh/paymesh
// with this checkout, and runs `go vet` on the generated package.
func TestScaffoldVets(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the go toolchain")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not on PATH")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	sum, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		t.Skip("not in a source checkout")
	}
	mod := t.TempDir()
	gomod := "module example.test/scaffoldcheck\n\ngo 1.26.0\n\nrequire github.com/paymesh/paymesh v0.0.0\n\n" +
		"replace github.com/paymesh/paymesh => " + root + "\n"
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte(gomod), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.sum"), sum, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := scaffold(template.Files, filepath.Join(mod, "acme_vet"), scaffoldVars{Code: "acme_vet", Name: "Acme Vet", PkgPath: "acme_vet"}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(goBin, "vet", "./acme_vet/")
	cmd.Dir = mod
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "GOPROXY=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go vet on the scaffolded adapter: %v\n%s", err, out)
	}
}
