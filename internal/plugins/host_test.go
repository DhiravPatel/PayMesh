//go:build unix

package plugins

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	adapterplugin "github.com/paymesh/paymesh/adapters/plugin"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// The test binary doubles as the plugin: with TESTPLUGIN_MODE set it serves testProvider.
func TestMain(m *testing.M) {
	if os.Getenv("TESTPLUGIN_MODE") != "" {
		runTestPlugin()
		return
	}
	os.Exit(m.Run())
}

const pluginManifest = `code: testplug
display_name: Test Plug
version: 1.0.0
contract: "2.9"
maturity: experimental
egress_hosts:
  test: [example.com]
  live: []
credentials:
  - name: api_key
    label: API key
    secret: true
  - name: webhook_secret
    label: Webhook secret
    secret: true
    webhook: true
`

func runTestPlugin() {
	manifest := []byte(pluginManifest)
	if f := os.Getenv("TESTPLUGIN_MANIFEST_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			panic(err)
		}
		manifest = b
	}
	if f := os.Getenv("TESTPLUGIN_PIDFILE"); f != "" {
		_ = os.WriteFile(f, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	if d, err := time.ParseDuration(os.Getenv("TESTPLUGIN_EXIT_AFTER")); err == nil {
		go func() { time.Sleep(d); os.Exit(4) }()
	}
	code := "testplug"
	if c := os.Getenv("TESTPLUGIN_CODE"); c != "" {
		code = c
		manifest = []byte(strings.Replace(string(manifest), "code: testplug", "code: "+c, 1))
	}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if ca := os.Getenv("TESTPLUGIN_CA"); ca != "" {
		pool := x509.NewCertPool()
		b, _ := os.ReadFile(ca)
		pool.AppendCertsFromPEM(b)
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	if err := adapterplugin.ServeWith(testProvider{tr: tr, code: code}, adapterplugin.ServerOptions{Manifest: manifest, Transport: tr,
		Logger: slog.New(slog.NewTextHandler(os.Stderr, nil))}); err != nil {
		fmt.Fprintln(os.Stderr, "plugin:", err)
		os.Exit(1)
	}
}

// testProvider acts on the payment description: crash, env, creds, egress:<url>, rawegress:<url>,
// biglog, forkexit, forkhold, home.
type testProvider struct {
	tr   *http.Transport
	code string
}

func (p testProvider) Code() string {
	if p.code != "" {
		return p.code
	}
	return "testplug"
}
func (testProvider) Info() sdk.AdapterInfo {
	return sdk.MustParseManifest([]byte(pluginManifest)).Info()
}
func (testProvider) Capabilities(context.Context, sdk.Connection) (sdk.Capabilities, error) {
	return sdk.Capabilities{Payment: sdk.PaymentCaps{ManualCapture: true}}, nil
}
func (testProvider) ValidateCredentials(ctx context.Context, c sdk.Connection) error {
	if _, err := sdk.GetString(ctx, c.Credentials, "api_key"); err != nil {
		return &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, Err: err}
	}
	return nil
}
func (p testProvider) CreatePayment(ctx context.Context, c sdk.Connection, r sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	obs := sdk.PaymentObservation{State: sdk.AttemptSucceeded, ProviderPaymentID: "pay_" + r.OperationID}
	switch cmd, arg, _ := strings.Cut(r.Description, ":"); cmd {
	case "crash":
		fmt.Fprintln(os.Stderr, "crashing on purpose; card 4111111111111111")
		os.Exit(3)
	case "sleep":
		<-ctx.Done()
		return obs, ctx.Err()
	case "env":
		var names []string
		for _, kv := range os.Environ() {
			k, _, _ := strings.Cut(kv, "=")
			names = append(names, k)
		}
		sort.Strings(names)
		obs.ProviderStatusRaw = strings.Join(names, ",")
	case "creds":
		var names []string
		for _, n := range []string{"api_key", "webhook_secret", "other"} {
			if _, err := sdk.GetString(ctx, c.Credentials, n); err == nil {
				names = append(names, n)
			}
		}
		obs.ProviderStatusRaw = strings.Join(names, ",")
	case "egress":
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, arg, nil)
		resp, err := sdk.Do(ctx, c.HTTPClient, req)
		if err != nil {
			return obs, err
		}
		_ = resp.Body.Close()
		obs.ProviderStatusRaw = resp.Status
	case "biglog": // a line longer than any line buffer, then much more output
		_, _ = os.Stderr.WriteString(strings.Repeat("x", 200<<10) + "\n")
		for range 100 {
			_, _ = os.Stderr.WriteString(strings.Repeat("y", 10<<10) + "\n")
		}
		_, _ = os.Stderr.WriteString("after the long line\n")
	case "forkexit", "forkhold": // start a child, answer, then exit leaving the child behind
		child := exec.Command("/bin/sleep", "60")
		if cmd == "forkhold" { // a child that left the process group and holds the plugin's output
			child.Stdout, child.Stderr = os.Stdout, os.Stderr
			child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		}
		if err := child.Start(); err != nil {
			return obs, err
		}
		obs.ProviderStatusRaw = strconv.Itoa(child.Process.Pid)
		go func() { time.Sleep(300 * time.Millisecond); os.Exit(0) }()
	case "home": // where the plugin lives and what it sees there
		home := os.Getenv("HOME")
		var names []string
		if entries, err := os.ReadDir(home); err == nil {
			for _, e := range entries {
				names = append(names, e.Name())
			}
		}
		obs.ProviderStatusRaw = strings.Join([]string{home, os.Getenv("TMPDIR"), os.Getenv(adapterplugin.EnvSocket), strings.Join(names, ",")}, "|")
	case "rawegress": // past the plugin's own allowlist: only the proxy stands in the way
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, arg, nil)
		resp, err := (&http.Client{Transport: p.tr}).Do(req)
		if err != nil {
			obs.ProviderStatusRaw = "error: " + err.Error()
			return obs, nil
		}
		_ = resp.Body.Close()
		obs.ProviderStatusRaw = resp.Status
	}
	return obs, nil
}
func (testProvider) GetPayment(context.Context, sdk.Connection, sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return sdk.PaymentObservation{State: sdk.AttemptSucceeded}, nil
}
func (testProvider) CreateRefund(context.Context, sdk.Connection, sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	return sdk.RefundObservation{State: sdk.RefundSucceeded}, nil
}
func (testProvider) GetRefund(context.Context, sdk.Connection, sdk.RefundRef) (sdk.RefundObservation, error) {
	return sdk.RefundObservation{State: sdk.RefundSucceeded}, nil
}
func (testProvider) VerifyWebhook(context.Context, sdk.Connection, sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	return sdk.VerifiedWebhook{}, sdk.ErrInvalidSignature
}
func (testProvider) ParseWebhook(context.Context, sdk.Connection, sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	return nil, nil
}
func (testProvider) Capture(context.Context, sdk.Connection, sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	return sdk.PaymentObservation{State: sdk.AttemptSucceeded}, nil
}

// ---- helpers ----

type logBuf struct {
	mu  chan struct{}
	buf strings.Builder
}

func newLogBuf() *logBuf { return &logBuf{mu: make(chan struct{}, 1)} }

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu <- struct{}{}
	defer func() { <-l.mu }()
	return l.buf.Write(p)
}

func (l *logBuf) String() string {
	l.mu <- struct{}{}
	defer func() { <-l.mu }()
	return l.buf.String()
}

// shortDir is a temporary directory with a path short enough for Unix sockets on macOS.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "pmt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

func selfSHA(t *testing.T) string {
	t.Helper()
	sum, err := FileSHA256(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func launchedConfig(t *testing.T, extra string) *Config {
	t.Helper()
	yml := fmt.Sprintf(`plugins:
  - code: testplug
    command: [%q, "-test.run=^$"]
    sha256: %s
    env: {TESTPLUGIN_MODE: "1"}
%s`, os.Args[0], selfSHA(t), extra)
	c, err := ParseConfig([]byte(yml), "/", true)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func startHost(t *testing.T, cfg *Config, o Options) (*Host, *logBuf) {
	t.Helper()
	lb := newLogBuf()
	o.Log = slog.New(slog.NewTextHandler(lb, nil))
	if o.Dir == "" {
		o.Dir = shortDir(t)
	}
	h, err := Start(context.Background(), cfg, o)
	if err != nil {
		t.Fatalf("start: %v\n%s", err, lb)
	}
	t.Cleanup(h.Close)
	return h, lb
}

func conn() sdk.Connection {
	return sdk.Connection{ID: "conn_1", TenantID: "ten_1", Environment: sdk.EnvTest,
		Credentials: sdk.StaticCredentials{"api_key": "key-value-123", "webhook_secret": "whs-value-456", "other": "never-sent"}}
}

func pay(p sdk.Provider, desc string) (sdk.PaymentObservation, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return p.CreatePayment(ctx, conn(), sdk.CreatePaymentRequest{OperationID: "op_1", Description: desc})
}

func waitFor(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func status(h *Host) Status { return h.Status()[0] }

// ---- tests ----

func TestLaunchedPluginServesTheContract(t *testing.T) {
	t.Setenv("PAYMESH_DATABASE_URL", "postgres://secret@db/paymesh")
	h, logs := startHost(t, launchedConfig(t, ""), Options{})
	ps := h.Providers()
	if len(ps) != 1 || ps[0].Code() != "testplug" || ps[0].Info().Version != "1.0.0" {
		t.Fatalf("providers: %v", ps)
	}
	p := ps[0]
	if _, ok := sdk.Optional[sdk.Capturer](p); !ok {
		t.Fatal("the plugin implements Capturer")
	}
	if _, ok := sdk.Optional[sdk.Voider](p); ok {
		t.Fatal("the plugin does not implement Voider")
	}
	caps, err := p.Capabilities(context.Background(), conn())
	if err != nil || sdk.CheckInterfaces(p, caps) != nil {
		t.Fatalf("capabilities: %v %v", err, sdk.CheckInterfaces(p, caps))
	}
	obs, err := pay(p, "")
	if err != nil || obs.State != sdk.AttemptSucceeded || obs.ProviderPaymentID != "pay_op_1" {
		t.Fatalf("pay: %+v %v", obs, err)
	}
	// Only the manifest's credentials are sent.
	if obs, _ := pay(p, "creds"); obs.ProviderStatusRaw != "api_key,webhook_secret" {
		t.Fatalf("credentials sent: %q", obs.ProviderStatusRaw)
	}
	// Nothing of PayMesh's environment reaches the plugin.
	obs, _ = pay(p, "env")
	env := strings.Split(obs.ProviderStatusRaw, ",")
	for _, want := range []string{"PAYMESH_PLUGIN_SOCKET", "PAYMESH_PLUGIN_TOKEN", "HTTPS_PROXY", "TESTPLUGIN_MODE", "HOME"} {
		if !slices.Contains(env, want) {
			t.Fatalf("%s missing from the plugin's environment %v", want, env)
		}
	}
	if slices.Contains(env, "PAYMESH_DATABASE_URL") || len(env) > 16 {
		t.Fatalf("PayMesh's environment leaked into the plugin: %v", env)
	}
	if !errorsIs(p.VerifyWebhook(context.Background(), conn(), sdk.WebhookInput{})) {
		t.Fatal("webhook sentinel lost")
	}
	st := status(h)
	if st.State != StateUp || st.Kind != "launched" || st.FileSHA256 != selfSHA(t) || st.ManifestSHA256 != adapterplugin.ManifestHash(pluginManifest) ||
		!slices.Equal(st.Implements, []string{"Capturer"}) {
		t.Fatalf("status: %+v", st)
	}
	if strings.Contains(logs.String(), "key-value-123") || strings.Contains(logs.String(), "whs-value-456") {
		t.Fatal("a credential reached the logs")
	}
}

func errorsIs(_ sdk.VerifiedWebhook, err error) bool {
	return err != nil && strings.Contains(err.Error(), "signature")
}

// TestCrashDuringCall: a plugin that dies during a call leaves the outcome unknown; while it is
// down calls fail as not sent; it is restarted and serves again.
func TestCrashDuringCall(t *testing.T) {
	h, logs := startHost(t, launchedConfig(t, ""), Options{HealthInterval: 200 * time.Millisecond})
	p := h.Providers()[0]
	_, err := pay(p, "crash")
	ae := sdk.AsAdapterError(err)
	if ae == nil || ae.Class != sdk.ErrTimeout || ae.ReachedProvider != sdk.ReachMaybe {
		t.Fatalf("a crash during a call must be a timeout that may have reached the provider: %+v", ae)
	}
	waitFor(t, "the plugin to be down", 5*time.Second, func() bool { return status(h).State != StateUp })
	_, err = pay(p, "")
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrConnect || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("calls to a down plugin are not sent: %+v", ae)
	}
	waitFor(t, "the restart", 10*time.Second, func() bool { s := status(h); return s.State == StateUp && s.Restarts == 1 })
	if obs, err := pay(p, ""); err != nil || obs.State != sdk.AttemptSucceeded {
		t.Fatalf("after the restart: %v", err)
	}
	out := logs.String()
	if !strings.Contains(out, "crashing on purpose") || strings.Contains(out, "4111111111111111") {
		t.Fatalf("plugin output must be logged with card numbers masked:\n%s", out)
	}
}

// TestHungPluginIsRestarted: a plugin that stops answering health checks is killed and restarted.
func TestHungPluginIsRestarted(t *testing.T) {
	h, _ := startHost(t, launchedConfig(t, ""), Options{HealthInterval: 100 * time.Millisecond})
	m := h.plugins[0]
	m.mu.Lock()
	pid := m.proc.cmd.Process.Pid
	m.mu.Unlock()
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the hung plugin to be restarted", 20*time.Second, func() bool { s := status(h); return s.State == StateUp && s.Restarts == 1 })
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatal("the hung process must be gone")
	}
}

// TestChangedManifestIsNotTakenBack: after a restart the plugin must send the manifest PayMesh
// registered.
func TestChangedManifestIsNotTakenBack(t *testing.T) {
	dir := shortDir(t)
	mf := filepath.Join(dir, "manifest.yaml")
	if err := os.WriteFile(mf, []byte(pluginManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := launchedConfig(t, "")
	cfg.Plugins[0].Env["TESTPLUGIN_MANIFEST_FILE"] = mf
	h, _ := startHost(t, cfg, Options{HealthInterval: time.Hour})
	if err := os.WriteFile(mf, []byte(strings.Replace(pluginManifest, "1.0.0", "1.0.1", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _ = pay(h.Providers()[0], "crash")
	waitFor(t, "the refusal", 10*time.Second, func() bool { return strings.Contains(status(h).LastError, "another manifest") })
	if status(h).State == StateUp {
		t.Fatal("a plugin with another manifest must stay down")
	}
	if err := os.WriteFile(mf, []byte(pluginManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the plugin to come back", 15*time.Second, func() bool { return status(h).State == StateUp })
}

func TestStdinEOFStopsThePlugin(t *testing.T) {
	h, _ := startHost(t, launchedConfig(t, ""), Options{HealthInterval: time.Hour})
	m := h.plugins[0]
	m.mu.Lock()
	p := m.proc
	m.mu.Unlock()
	_ = p.stdin.Close() // what the operating system does when PayMesh dies
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the plugin must exit when its stdin closes")
	}
}

func TestEgressProxy(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "pong") }))
	defer srv.Close()
	dir := shortDir(t)
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := launchedConfig(t, "")
	cfg.Plugins[0].Env["TESTPLUGIN_CA"] = ca
	var dialed []string
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		if addr == "example.com:443" { // the manifest's host, served by the test server
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		}
		return nil, fmt.Errorf("test dialer: %s", addr)
	}
	h, logs := startHost(t, cfg, Options{dial: dial})
	p := h.Providers()[0]
	if obs, err := pay(p, "egress:https://example.com/ping"); err != nil || obs.ProviderStatusRaw != "200 OK" {
		t.Fatalf("a manifest host must be reachable through the proxy: %+v %v", obs, err)
	}
	obs, err := pay(p, "rawegress:https://evil.example.org/steal")
	if err != nil || !strings.Contains(obs.ProviderStatusRaw, "Forbidden") {
		t.Fatalf("the proxy must refuse other hosts: %+v %v", obs, err)
	}
	if slices.Contains(dialed, "evil.example.org:443") {
		t.Fatal("a refused host was dialled")
	}
	if !strings.Contains(logs.String(), "plugin egress refused") {
		t.Fatal("refusals are logged")
	}
	if _, err := pay(p, "egress:https://evil.example.org/"); sdk.AsAdapterError(err).ReachedProvider != sdk.ReachNo {
		t.Fatalf("the plugin's own client refuses hosts outside its manifest: %v", err)
	}
	// Without the plugin's password the proxy is closed.
	req, _ := http.NewRequest(http.MethodConnect, "http://"+h.proxy.ln.Addr().String(), nil)
	req.Host = "example.com:443"
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("proxy without password: %v %v", resp, err)
	}
	_ = resp.Body.Close()
}

func TestFileVerification(t *testing.T) {
	// A wrong pin stops a required plugin from starting.
	cfg := launchedConfig(t, "")
	cfg.Plugins[0].SHA256 = strings.Repeat("0", 64)
	if _, err := Start(context.Background(), cfg, Options{Dir: shortDir(t), Log: slog.New(slog.DiscardHandler)}); err == nil ||
		!strings.Contains(err.Error(), "not the pinned") {
		t.Fatalf("wrong pin: %v", err)
	}
	// Not required: PayMesh starts without it.
	f := false
	cfg.Plugins[0].Required = &f
	h, err := Start(context.Background(), cfg, Options{Dir: shortDir(t), Log: slog.New(slog.DiscardHandler)})
	if err != nil || len(h.Providers()) != 0 {
		t.Fatalf("optional plugin: %v", err)
	}
	h.Close()

	// Signatures.
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	dir := shortDir(t)
	sig := filepath.Join(dir, "plugin.sig")
	for _, tc := range []struct {
		key  ed25519.PrivateKey
		want bool
	}{{priv, true}, {otherPriv, false}} {
		if err := os.WriteFile(sig, []byte(Sign(tc.key, selfSHA(t))), 0o600); err != nil {
			t.Fatal(err)
		}
		yml := fmt.Sprintf(`trusted_keys: [%s]
require_signatures: true
plugins:
  - code: testplug
    command: [%q, "-test.run=^$"]
    signature: %s
    env: {TESTPLUGIN_MODE: "1"}
`, base64.StdEncoding.EncodeToString(pub), os.Args[0], sig)
		c, err := ParseConfig([]byte(yml), "/", true)
		if err != nil {
			t.Fatal(err)
		}
		h, err := Start(context.Background(), c, Options{Dir: shortDir(t), Log: slog.New(slog.DiscardHandler)})
		if (err == nil) != tc.want {
			t.Fatalf("signature by the %v key: %v", tc.want, err)
		}
		if h != nil {
			h.Close()
		}
	}
}

func TestPinnedManifest(t *testing.T) {
	cfg := launchedConfig(t, "    manifest_sha256: "+strings.Repeat("a", 64)+"\n")
	if _, err := Start(context.Background(), cfg, Options{Dir: shortDir(t), Log: slog.New(slog.DiscardHandler)}); err == nil ||
		!strings.Contains(err.Error(), "manifest has SHA-256") {
		t.Fatalf("manifest pin: %v", err)
	}
	cfg = launchedConfig(t, "    manifest_sha256: "+adapterplugin.ManifestHash(pluginManifest)+"\n")
	startHost(t, cfg, Options{})
}

// TestSidecar: a plugin PayMesh does not launch is health-checked, taken down when it stops
// answering and taken back when it answers again.
func TestSidecar(t *testing.T) {
	dir := shortDir(t)
	sock := filepath.Join(dir, "side.sock")
	token := "sidecar-token-0123456789"
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	handler, err := adapterplugin.Handler(testProvider{}, adapterplugin.ServerOptions{Manifest: []byte(pluginManifest), Token: token,
		Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	serve := func() *http.Server {
		ln, err := adapterplugin.ListenUnix(sock)
		if err != nil {
			t.Fatal(err)
		}
		s := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
		go func() { _ = s.Serve(ln) }()
		return s
	}
	srv := serve()
	cfg, err := ParseConfig([]byte("plugins:\n  - code: testplug\n    socket: side.sock\n    token_file: token\n"), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	h, _ := startHost(t, cfg, Options{HealthInterval: 50 * time.Millisecond})
	p := h.Providers()[0]
	if _, err := pay(p, ""); err != nil {
		t.Fatal(err)
	}
	_ = srv.Close()
	waitFor(t, "the sidecar to be down", 5*time.Second, func() bool { return status(h).State == StateDown })
	if _, err := pay(p, ""); sdk.AsAdapterError(err).ReachedProvider != sdk.ReachNo {
		t.Fatalf("down sidecar: %v", err)
	}
	srv = serve()
	defer srv.Close()
	waitFor(t, "the sidecar to be back", 5*time.Second, func() bool { return status(h).State == StateUp })
	if _, err := pay(p, ""); err != nil {
		t.Fatal(err)
	}
}

func TestConfigValidation(t *testing.T) {
	bad := map[string]string{
		"no kind":            "plugins:\n  - code: x1\n",
		"two kinds":          "plugins:\n  - code: x1\n    command: [a]\n    socket: /s\n    token_file: /t\n",
		"bad code":           "plugins:\n  - code: X\n    command: [a]\n    sha256: " + strings.Repeat("a", 64) + "\n",
		"duplicate":          "plugins:\n  - code: x1\n    command: [a]\n    sha256: " + strings.Repeat("a", 64) + "\n  - code: x1\n    command: [b]\n    sha256: " + strings.Repeat("a", 64) + "\n",
		"unpinned in prod":   "plugins:\n  - code: x1\n    command: [a]\n",
		"bad sha":            "plugins:\n  - code: x1\n    command: [a]\n    sha256: abc\n",
		"reserved env":       "plugins:\n  - code: x1\n    command: [a]\n    sha256: " + strings.Repeat("a", 64) + "\n    env: {PAYMESH_KEK: x}\n",
		"proxy env":          "plugins:\n  - code: x1\n    command: [a]\n    sha256: " + strings.Repeat("a", 64) + "\n    env: {https_proxy: x}\n",
		"egress value":       "plugins:\n  - code: x1\n    command: [a]\n    sha256: " + strings.Repeat("a", 64) + "\n    egress: open\n",
		"sidecar no token":   "plugins:\n  - code: x1\n    socket: /s\n",
		"tcp without tls":    "plugins:\n  - code: x1\n    address: h:1\n    token_file: /t\n",
		"sidecar with sha":   "plugins:\n  - code: x1\n    socket: /s\n    token_file: /t\n    sha256: " + strings.Repeat("a", 64) + "\n",
		"unknown key":        "plugins:\n  - code: x1\n    command: [a]\n    shaa256: x\n",
		"signature no keys":  "plugins:\n  - code: x1\n    command: [a]\n    signature: /s\n",
		"require no keys":    "require_signatures: true\nplugins: []\n",
		"bad trusted key":    "trusted_keys: [abc]\nplugins: []\n",
		"group without user": "plugins:\n  - code: x1\n    command: [a]\n    sha256: " + strings.Repeat("a", 64) + "\n    group: g\n",
	}
	for name, yml := range bad {
		if _, err := ParseConfig([]byte(yml), "/etc/paymesh", true); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c, err := ParseConfig([]byte("plugins:\n  - code: x1\n    command: [bin/x1, --flag]\n"), "/etc/paymesh", false)
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Plugins[0]; p.Command[0] != "/etc/paymesh/bin/x1" || p.Egress != "proxy" || !p.required() || p.StartTimeout != 10*time.Second {
		t.Fatalf("defaults: %+v", p)
	}
}
