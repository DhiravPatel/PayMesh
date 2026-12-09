//go:build unix

package plugins

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// TestLongOutputLineDoesNotBlockThePlugin: a line longer than the reader's buffer must not stop
// PayMesh from reading the plugin's output, or the plugin blocks on its next write once the pipe
// is full and every call that logs hangs.
func TestLongOutputLineDoesNotBlockThePlugin(t *testing.T) {
	h, logs := startHost(t, launchedConfig(t, ""), Options{HealthInterval: time.Hour})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := h.Providers()[0].CreatePayment(ctx, conn(), sdk.CreatePaymentRequest{OperationID: "op_1", Description: "biglog"}); err != nil {
		t.Fatalf("a plugin that writes a long line must keep answering: %v", err)
	}
	waitFor(t, "the output after the long line", 5*time.Second, func() bool { return strings.Contains(logs.String(), "after the long line") })
	if strings.Contains(logs.String(), strings.Repeat("x", 5000)) {
		t.Fatal("a long line must be logged shortened")
	}
}

// TestPluginChildrenDoNotOutliveIt: processes a plugin started go with it when it ends.
func TestPluginChildrenDoNotOutliveIt(t *testing.T) {
	h, _ := startHost(t, launchedConfig(t, ""), Options{HealthInterval: time.Hour})
	obs, err := pay(h.Providers()[0], "forkexit")
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(obs.ProviderStatusRaw)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	waitFor(t, "the restart", 10*time.Second, func() bool { s := status(h); return s.State == StateUp && s.Restarts == 1 })
	waitFor(t, "the plugin's child to be gone", 5*time.Second, func() bool { return !alive(pid) })
}

// TestExitIsSeenWhenAChildHoldsTheOutput: a plugin that ends while a process it started (outside its
// process group) still holds its stdout is seen down at once, restarted, and does not stop Close.
func TestExitIsSeenWhenAChildHoldsTheOutput(t *testing.T) {
	h, _ := startHost(t, launchedConfig(t, ""), Options{HealthInterval: time.Hour})
	obs, err := pay(h.Providers()[0], "forkhold")
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(obs.ProviderStatusRaw)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	waitFor(t, "the restart", 10*time.Second, func() bool { s := status(h); return s.State == StateUp && s.Restarts == 1 })
	closed := make(chan struct{})
	go func() { h.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(15 * time.Second):
		t.Fatal("Close must not wait for a process that left the plugin's process group")
	}
}

// TestFailedHandshakeStopsTheProcess: a required plugin refused after its handshake (here: another
// manifest than the pinned one) is not left running.
func TestFailedHandshakeStopsTheProcess(t *testing.T) {
	dir := shortDir(t)
	pidFile := filepath.Join(dir, "pid")
	cfg := launchedConfig(t, "    manifest_sha256: "+strings.Repeat("a", 64)+"\n")
	cfg.Plugins[0].Env["TESTPLUGIN_PIDFILE"] = pidFile
	if _, err := Start(context.Background(), cfg, Options{Dir: dir, Log: slog.New(slog.DiscardHandler)}); err == nil {
		t.Fatal("a manifest other than the pinned one must stop Start")
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(string(b))
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if alive(pid) {
		t.Fatalf("the refused plugin (pid %d) is still running", pid)
	}
}

// TestPluginsHaveTheirOwnDirectory: each launched plugin gets a directory of its own for its socket,
// HOME and TMPDIR. In a shared one, a plugin (even one run as another user) could replace another
// plugin's socket and receive its calls with their credentials. The plugins run as the current user
// through `user`, which exercises the same path as a real other user.
func TestPluginsHaveTheirOwnDirectory(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	yml := fmt.Sprintf(`plugins:
  - code: testplug
    command: [%[1]q, "-test.run=^$"]
    sha256: %[2]s
    user: %[3]s
    env: {TESTPLUGIN_MODE: "1"}
  - code: testplugb
    command: [%[1]q, "-test.run=^$"]
    sha256: %[2]s
    user: %[3]s
    env: {TESTPLUGIN_MODE: "1", TESTPLUGIN_CODE: testplugb}
`, os.Args[0], selfSHA(t), me.Username)
	cfg, err := ParseConfig([]byte(yml), "/", true)
	if err != nil {
		t.Fatal(err)
	}
	h, _ := startHost(t, cfg, Options{HealthInterval: time.Hour})
	where := map[string][]string{}
	for _, p := range h.Providers() {
		obs, err := pay(p, "home")
		if err != nil {
			t.Fatal(err)
		}
		where[p.Code()] = strings.Split(obs.ProviderStatusRaw, "|")
	}
	a, b := where["testplug"], where["testplugb"]
	if len(a) != 4 || len(b) != 4 {
		t.Fatalf("home: %v %v", a, b)
	}
	for _, w := range [][]string{a, b} {
		if w[0] != w[1] || filepath.Dir(w[2]) != w[0] {
			t.Fatalf("HOME, TMPDIR and the socket must share the plugin's directory: %v", w)
		}
		st, err := os.Stat(w[0])
		if err != nil || st.Mode().Perm() != 0o700 {
			t.Fatalf("a plugin's directory must be private: %v %v", st, err)
		}
	}
	if a[0] == b[0] {
		t.Fatalf("two plugins share a directory: %v %v", a, b)
	}
}

// TestEgressHostsAreReadUnderTheLock: the hosts a plugin may reach are set while its process may
// already be using the proxy (go test -race).
func TestEgressHostsAreReadUnderTheLock(t *testing.T) {
	e, err := startEgressProxy(slog.New(slog.DiscardHandler), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	proxyURL := e.add("testplug", "pw-0123456789")
	auth := strings.TrimPrefix(strings.Split(proxyURL, "@")[0], "http://")
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 200 {
			e.setHosts("testplug", []string{fmt.Sprintf("h%d.example", i)})
		}
	}()
	go func() {
		defer wg.Done()
		for range 200 {
			r := httptest.NewRequest(http.MethodConnect, "http://refused.example:443", nil)
			r.Host = "refused.example:443"
			r.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(auth)))
			w := httptest.NewRecorder()
			e.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Errorf("CONNECT to a host outside the manifest: %d", w.Code)
				return
			}
		}
	}()
	wg.Wait()
}

// TestCrashLoopBacksOff: a plugin that dies soon after every start is restarted after 1 s, 2 s,
// 4 s …, not every second for ever: the wait grows until the plugin stays up a while.
func TestCrashLoopBacksOff(t *testing.T) {
	cfg := launchedConfig(t, "")
	cfg.Plugins[0].Env["TESTPLUGIN_EXIT_AFTER"] = "500ms"
	h, _ := startHost(t, cfg, Options{HealthInterval: time.Hour})
	time.Sleep(7 * time.Second)
	if n := status(h).Restarts; n < 1 || n > 2 {
		t.Fatalf("%d restarts in 7 s: the waits must be 1 s, 2 s, 4 s …", n)
	}
}

// TestConfigRefusesTheSandboxCode: the registry drops an adapter coded sandbox when the sandbox is
// disabled, so such a plugin would run unused.
func TestConfigRefusesTheSandboxCode(t *testing.T) {
	if _, err := ParseConfig([]byte("plugins:\n  - code: sandbox\n    command: [a]\n    sha256: "+strings.Repeat("a", 64)+"\n"), "/", true); err == nil {
		t.Fatal("a plugin coded sandbox was accepted")
	}
}
