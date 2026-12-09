//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/plugins"
	"github.com/paymesh/paymesh/internal/testdb"
)

// TestPluginEndToEnd runs a payment through an adapter that is not in the binary: the Python
// example plugin (standard library only), launched and supervised by PayMesh, talking to its mock
// provider. The merchant creates a connection for it, takes a payment, the provider's signed
// webhook settles it, and the merchant refunds part of it, all through the public API.
func TestPluginEndToEnd(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	example, err := filepath.Abs("../../adapters/plugin/examples/demopay")
	if err != nil {
		t.Fatal(err)
	}
	const apiKey, webhookSecret = "demo-api-key-0123456789", "demo-webhook-secret-9876543210"

	// The provider.
	prov := exec.Command(python, "-I", filepath.Join(example, "demopay_provider.py"), "--port", "0", "--api-key", apiKey, "--webhook-secret", webhookSecret)
	out, err := prov.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	prov.Stderr = io.Discard
	if err := prov.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = prov.Process.Kill(); _ = prov.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	providerURL, ok := strings.CutPrefix(strings.TrimSpace(line), "listening ")
	if err != nil || !ok {
		t.Fatalf("mock provider: %q %v", line, err)
	}
	go func() { _, _ = io.Copy(io.Discard, out) }()

	// PayMesh, reachable on a real port for the provider's webhooks.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	dir, err := os.MkdirTemp("/tmp", "pme2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	script := filepath.Join(example, "demopay_plugin.py")
	sum, err := plugins.FileSHA256(script)
	if err != nil {
		t.Fatal(err)
	}
	pluginsFile := filepath.Join(dir, "plugins.yaml")
	if err := os.WriteFile(pluginsFile, fmt.Appendf(nil, `plugins:
  - code: demopay
    command: [%q, "-I", %q]
    verify: %q
    sha256: %s
    egress: direct
`, python, script, script, sum), 0o600); err != nil {
		t.Fatal(err)
	}

	d := testdb.New(t)
	ctx := context.Background()
	env := map[string]string{"HOME": t.TempDir(), "PAYMESH_DATABASE_URL": d.Pool.Config().ConnString(), "PAYMESH_DATABASE_MAX_CONNS": "6",
		"PAYMESH_PUBLIC_BASE_URL": base, "PAYMESH_PLUGINS_FILE": pluginsFile, "PAYMESH_PLUGIN_DIR": dir}
	c, err := config.Load(config.Options{Getenv: func(k string) string { return env[k] }, Local: true, Defaults: sandboxDefaults})
	if err != nil {
		t.Fatal(err)
	}
	if err := runInit(ctx, c, initOptions{tenantName: "Plugin", country: "IN", currency: "INR", adminEmail: "admin@localhost"}); err != nil {
		t.Fatal(err)
	}
	logs := &syncWriter{w: &bytes.Buffer{}}
	s, err := build(ctx, c, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.plugins.Close(); s.lookup.Close(); s.d.Close() })
	srv, err := s.apiServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close(ctx) })
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() { _ = hs.Close() })
	runCtx, stop := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	go func() { defer close(workerDone); _ = s.worker().Run(runCtx) }()
	t.Cleanup(func() { stop(); <-workerDone })

	var sc db.Scope
	sc.Environment = "test"
	if err := d.System(ctx, func(tx db.Tx) error { return tx.QueryRow(ctx, `SELECT id FROM tenants LIMIT 1`).Scan(&sc.TenantID) }); err != nil {
		t.Fatal(err)
	}
	var key *auth.APIKey
	if err := d.Tenant(ctx, sc, func(tx db.Tx) (err error) {
		key, err = newKeys(d, peppers(c, s.kek), s.log).Create(ctx, tx, auth.NewKeySpec{TenantID: sc.TenantID, Environment: "test", Kind: "secret", Name: "plugin"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a := &contractClient{t: t, h: contract.Handler(t, srv.Handler()), key: key.Secret}
	str := func(m map[string]any, k string) string { v, _ := m[k].(string); return v }

	// The adapter is listed like a built-in one, with its plugin state.
	var listed map[string]any
	for _, x := range a.call(200, "GET", "/v1/admin/adapters", "")["data"].([]any) {
		if x := x.(map[string]any); x["code"] == "demopay" {
			listed = x
		}
	}
	if p, _ := listed["plugin"].(map[string]any); p["state"] != "up" || p["kind"] != "launched" || listed["version"] != "0.1.0" {
		t.Fatalf("adapter list: %v", listed)
	}

	// Wrong credentials are refused by the provider, through the plugin.
	bad := a.call(422, "POST", "/v1/admin/connections", `{"provider":"demopay","display_name":"Bad","credentials":{"api_key":"wrong-key-000000","webhook_secret":"x"},"settings":{"base_url":"`+providerURL+`"}}`)
	if bad["error"] == nil {
		t.Fatalf("wrong credentials: %v", bad)
	}
	conn := a.call(201, "POST", "/v1/admin/connections", `{"provider":"demopay","display_name":"DemoPay","allow_experimental":true,
		"credentials":{"api_key":"`+apiKey+`","webhook_secret":"`+webhookSecret+`"},"settings":{"base_url":"`+providerURL+`"}}`)
	connID := str(conn, "id")
	if conn["status"] != "active" || conn["credentials_status"] != "valid" {
		t.Fatalf("connection: %v", conn)
	}

	// A payment goes to the plugin and comes back with the provider's page.
	pay := a.call(201, "POST", "/v1/payments", `{"amount":49900,"currency":"INR","order_id":"plug-1","payment_method":"card","return_url":"https://shop.example/done","routing":{"connection_id":"`+connID+`"}}`)
	payID := str(pay, "id")
	na, _ := pay["next_action"].(map[string]any)
	if pay["status"] != "requires_customer_action" || !strings.Contains(fmt.Sprint(na), providerURL+"/checkout/") {
		t.Fatalf("payment: %v", pay)
	}
	var order string
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT provider_order_id FROM payment_attempts WHERE payment_id = $1`, payID).Scan(&order)
	}); err != nil {
		t.Fatal(err)
	}

	// The customer pays; the provider signs a webhook to PayMesh, which the plugin verifies and parses.
	sim := providerCall(t, providerURL, apiKey, "/v1/orders/"+order+"/simulate", `{"outcome":"paid"}`)
	if sim["webhook_status"] != float64(200) {
		t.Fatalf("webhook delivery: %v\n%s", sim, logs.String())
	}
	waitStatus := func(path, want string) map[string]any {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			got := a.call(200, "GET", path, "")
			if got["status"] == want {
				return got
			}
			if time.Now().After(end) {
				t.Fatalf("%s stayed %v, want %s\n%s", path, got["status"], want, logs.String())
			}
		}
	}
	waitStatus("/v1/payments/"+payID, "succeeded")

	// A forged webhook is refused by the plugin's signature check.
	req, _ := http.NewRequest(http.MethodPost, base+"/hooks/demopay/"+connID, strings.NewReader(`{"id":"evt_x","type":"order.paid","data":{"order":{"id":"`+order+`"}}}`))
	req.Header.Set("DemoPay-Signature", fmt.Sprintf("t=%d,v1=%064d", time.Now().Unix(), 0))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 400 {
		t.Fatalf("forged webhook answered %d", resp.StatusCode)
	}

	// A partial refund through the plugin.
	ref := a.call(201, "POST", "/v1/payments/"+payID+"/refunds", `{"amount":10000,"reason":"requested_by_customer"}`)
	waitStatus("/v1/refunds/"+str(ref, "id"), "succeeded")

	// The plugin never saw more than it needed, and nothing secret reached the logs.
	for _, secret := range []string{apiKey, webhookSecret} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("a credential reached PayMesh's logs")
		}
	}
	if !strings.Contains(logs.String(), "plugin started") {
		t.Fatalf("plugin start not logged:\n%s", logs.String())
	}
}

func providerCall(t *testing.T, base, key, path, body string) map[string]any {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode >= 300 {
		t.Fatalf("%s: %d %v", path, resp.StatusCode, out)
	}
	return out
}

// syncWriter serialises writes from the many goroutines that log.
type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func (s *syncWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.String()
}
