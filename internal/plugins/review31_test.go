package plugins

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// connectThrough sends one CONNECT for target through the proxy as plugin code with token.
func connectThrough(t *testing.T, e *egressProxy, code, token, target string) int {
	t.Helper()
	c, err := net.DialTimeout("tcp", e.ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	auth := base64.StdEncoding.EncodeToString([]byte(code + ":" + token))
	if _, err := c.Write([]byte("CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\nProxy-Authorization: Basic " + auth + "\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// Defect: the egress proxy matched a CONNECT target against the manifest's wildcard hosts by
// suffix only. "[2606:2800:220:1::248%.acme.example]:443" ends in ".acme.example", so a plugin
// whose manifest allows "*.acme.example" was let through, and the dialler took the target for
// the IPv6 address 2606:2800:220:1::248 with a zone: a tunnel to any public IPv6 host, outside
// the manifest's allowlist.
func TestReview31EgressRefusesZonedTargets(t *testing.T) {
	var mu sync.Mutex
	var dialed []string
	dial := func(_ context.Context, _, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, addr)
		mu.Unlock()
		return nil, errors.New("test dialer: not connecting")
	}
	e, err := startEgressProxy(slog.New(slog.DiscardHandler), nil, dial)
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	const token = "0123456789abcdef0123456789abcdef"
	e.add("acme", token)
	e.setHosts("acme", []string{"*.acme.example", "api.acme.example"})

	if got := connectThrough(t, e, "acme", token, "api.acme.example:443"); got != http.StatusBadGateway {
		t.Fatalf("a manifest host is dialled (502 from the test dialer), got %d", got)
	}
	for _, target := range []string{"[2606:2800:220:1::248%.acme.example]:443", "[2606:2800:220:1::248%25.acme.example]:443"} {
		if got := connectThrough(t, e, "acme", token, target); got != http.StatusForbidden && got != http.StatusBadRequest {
			t.Errorf("%s: %d, want a refusal", target, got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != 1 || dialed[0] != "api.acme.example:443" {
		t.Fatalf("only the manifest host may be dialled: %v", dialed)
	}
}

// Defect: publicOnly judged NAT64 and 6to4 addresses as public IPv6 addresses, though a NAT64
// gateway connects to the IPv4 address they carry (64:ff9b::a9fe:a9fe is 169.254.169.254, the
// metadata service; 64:ff9b::7f00:1 is the gateway's loopback), and it let through 0.0.0.0/8
// ("this host" on Linux and macOS), 192.0.0.0/24 (Oracle Cloud's legacy metadata 192.0.0.192),
// 198.18.0.0/15 and 240.0.0.0/4. A manifest host resolving to one of them reached them.
func TestReview31EgressRefusesEmbeddedAndReservedAddresses(t *testing.T) {
	for addr, ok := range map[string]bool{
		"[64:ff9b::a9fe:a9fe]:443": false, "[64:ff9b::7f00:1]:443": false, "[64:ff9b::a00:1]:443": false,
		"[2002:a9fe:a9fe::1]:443": false, "[2002:7f00:1::]:443": false, "[::7f00:1]:443": false,
		"0.1.2.3:443": false, "192.0.0.192:443": false, "198.18.0.1:443": false, "255.255.255.255:443": false,
		"[fec0::1]:443": false,
		// Public addresses, also behind NAT64 and 6to4, stay reachable.
		"[64:ff9b::5db8:d822]:443": true, "[2002:5db8:d822::1]:443": true, "93.184.216.34:443": true,
		"[2606:2800:220:1::248]:443": true,
	} {
		if err := publicOnly("tcp", addr, nil); (err == nil) != ok {
			t.Errorf("%s: allowed=%v, want %v (%v)", addr, err == nil, ok, err)
		}
	}
}

// Review 31 (follow-up): disputes show an adapter's own wording, recognised by "<code>: ", and
// every plugin message starts with "plugin: ", so a plugin with the code plugin would have its
// messages shown to merchants.
func TestReview31PluginCodeIsReserved(t *testing.T) {
	if _, err := ParseConfig([]byte("plugins:\n  - code: plugin\n    command: [a]\n    sha256: "+strings.Repeat("a", 64)+"\n"), "/", true); err == nil ||
		!strings.Contains(err.Error(), "reserved") {
		t.Fatalf("code plugin accepted: %v", err)
	}
}
