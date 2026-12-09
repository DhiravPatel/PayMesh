package plugins

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// egressProxy is the HTTPS proxy of launched plugins (05 §5.6 "the core's egress proxy"). It
// answers CONNECT only, to a host of the plugin's manifest on port 443 (or a test host of
// ExtraEgress on any port), and knows each plugin by the user and password in its proxy URL.
// Plain-HTTP proxying is refused: providers are reached over TLS.
type egressProxy struct {
	ln    net.Listener
	srv   *http.Server
	log   *slog.Logger
	extra []string
	dial  func(ctx context.Context, network, addr string) (net.Conn, error)

	mu      sync.Mutex
	clients map[string]*egressClient // by code
}

type egressClient struct {
	token string
	hosts []string
	open  int
}

// tunnelLifetime is the longest a tunnel stays open.
const tunnelLifetime = 10 * time.Minute

// maxTunnels bounds the open tunnels of one plugin.
const maxTunnels = 256

func startEgressProxy(log *slog.Logger, extra []string, dial func(ctx context.Context, network, addr string) (net.Conn, error)) (*egressProxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: publicOnly}).DialContext
	}
	e := &egressProxy{ln: ln, log: log, extra: extra, dial: dial, clients: map[string]*egressClient{}}
	e.srv = &http.Server{Handler: e, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = e.srv.Serve(ln) }()
	return e, nil
}

// add gives a plugin (a new process of it) a proxy password and returns its proxy URL. The hosts
// it may reach are set by setHosts after the handshake; until then it may reach none.
func (e *egressProxy) add(code, token string) string {
	e.mu.Lock()
	if c := e.clients[code]; c != nil {
		c.token = token
	} else {
		e.clients[code] = &egressClient{token: token}
	}
	e.mu.Unlock()
	return "http://" + code + ":" + token + "@" + e.ln.Addr().String()
}

// setHosts sets the hosts a plugin may reach: those of its manifest.
func (e *egressProxy) setHosts(code string, hosts []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c := e.clients[code]; c != nil {
		c.hosts = hosts
	}
}

func (e *egressProxy) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = e.srv.Shutdown(ctx)
}

// authenticate finds the plugin a request comes from, and the hosts it may reach now (setHosts
// may run while the plugin already uses the proxy).
func (e *egressProxy) authenticate(r *http.Request) (string, *egressClient, []string) {
	v, ok := strings.CutPrefix(r.Header.Get("Proxy-Authorization"), "Basic ")
	if !ok {
		return "", nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return "", nil, nil
	}
	user, pass, _ := strings.Cut(string(raw), ":")
	e.mu.Lock()
	defer e.mu.Unlock()
	c := e.clients[user]
	if c == nil || subtle.ConstantTimeCompare([]byte(pass), []byte(c.token)) != 1 {
		return "", nil, nil
	}
	return user, c, c.hosts
}

func (e *egressProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	code, c, hosts := e.authenticate(r)
	if c == nil {
		w.Header().Set("Proxy-Authenticate", `Basic realm="paymesh-plugins"`)
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	if r.Method != http.MethodConnect {
		egressDenied.With(code).Inc()
		http.Error(w, "only HTTPS (CONNECT) is proxied", http.StatusMethodNotAllowed)
		return
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		http.Error(w, "bad CONNECT target", http.StatusBadRequest)
		return
	}
	allowed := (port == "443" && sdk.HostAllowed(host, hosts)) || sdk.HostAllowed(host, e.extra)
	if !allowed {
		egressDenied.With(code).Inc()
		e.log.Warn("plugin egress refused: host not in its manifest", "plugin", code, "host", host, "port", port)
		http.Error(w, "host not allowed for this plugin", http.StatusForbidden)
		return
	}
	e.mu.Lock()
	if c.open >= maxTunnels {
		e.mu.Unlock()
		http.Error(w, "too many open connections", http.StatusServiceUnavailable)
		return
	}
	c.open++
	e.mu.Unlock()
	defer func() { e.mu.Lock(); c.open--; e.mu.Unlock() }()

	upstream, err := e.dial(r.Context(), "tcp", net.JoinHostPort(host, port))
	if err != nil {
		http.Error(w, "upstream unreachable", http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
		return
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	// A provider call is short: no tunnel outlives tunnelLifetime.
	deadline := time.Now().Add(tunnelLifetime)
	_ = conn.SetDeadline(deadline)
	_ = upstream.SetDeadline(deadline)
	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(upstream, buf); closeWrite(upstream); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, upstream); closeWrite(conn); done <- struct{}{} }()
	<-done
	<-done
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

// publicOnly refuses connections to addresses no payment provider has: loopback, private,
// link-local (cloud metadata services), unspecified and multicast. A manifest host that resolves
// to one would otherwise let a plugin reach PayMesh's own network. It runs on the resolved address,
// so DNS cannot get around it.
func publicOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() ||
		ip.IsMulticast() || ip.IsInterfaceLocalMulticast() || cgnat.Contains(ip) {
		return fmt.Errorf("%s is not a public address", ip)
	}
	return nil
}

// cgnat is the shared address space of RFC 6598, private in practice.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")
