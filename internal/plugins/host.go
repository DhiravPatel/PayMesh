package plugins

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	adapterplugin "github.com/paymesh/paymesh/adapters/plugin"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/metrics"
)

var (
	pluginRestarts = metrics.Default.NewCounterVec(metrics.PluginRestartsTotal, "Restarts of out-of-process adapter plugins, by plugin.", "plugin")
	egressDenied   = metrics.Default.NewCounterVec(metrics.PluginEgressDeniedTotal,
		"Connections a plugin tried to open through the egress proxy to a host outside its manifest, by plugin.", "plugin")
)

// Options configure a Host.
type Options struct {
	Log *slog.Logger
	// Dir is where the sockets of launched plugins are made (a private directory is created in
	// it). Default: the system's temporary directory.
	Dir string
	// ExtraEgress adds hosts every plugin may reach through the proxy on any port (tests).
	ExtraEgress []string
	// HealthInterval is how often plugins are health-checked (default 10 s, 05 §5.6).
	HealthInterval time.Duration

	dial func(ctx context.Context, network, addr string) (net.Conn, error) // the egress proxy's (tests)
}

// Host runs the plugins of a Config.
type Host struct {
	cfg     *Config
	log     *slog.Logger
	dir     string
	proxy   *egressProxy
	every   time.Duration
	plugins []*managed

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// State of a plugin.
const (
	StateUp       = "up"
	StateDown     = "down"
	StateStarting = "starting"
)

// Status is what Host.Status reports about one plugin.
type Status struct {
	Code           string    `json:"code"`
	Kind           string    `json:"kind"` // launched | socket | address
	State          string    `json:"state"`
	Since          time.Time `json:"since"`
	Restarts       int       `json:"restarts"`
	LastError      string    `json:"last_error,omitempty"`
	Version        string    `json:"version,omitempty"`
	Contract       string    `json:"contract,omitempty"`
	ManifestSHA256 string    `json:"manifest_sha256,omitempty"`
	FileSHA256     string    `json:"file_sha256,omitempty"`
	Implements     []string  `json:"implements"`
}

type managed struct {
	h      *Host
	cfg    Plugin
	client *adapterplugin.Client

	token, socket string
	dir           string // a launched plugin's own directory: its socket, HOME and TMPDIR
	manifestHash  string
	implements    []string

	mu       sync.Mutex
	state    string
	since    time.Time
	lastErr  string
	restarts int
	fileSum  string
	proc     *process

	// Used by the supervising goroutine only: the wait before the next restart, and when the
	// plugin last came up.
	backoff time.Duration
	upAt    time.Time
}

// Start verifies, launches and shakes hands with every plugin. A required plugin that cannot be
// started fails Start; another is logged and left out.
func Start(ctx context.Context, cfg *Config, o Options) (*Host, error) {
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	base := o.Dir
	if base == "" {
		base = os.TempDir()
	}
	dir, err := os.MkdirTemp(base, "paymesh-plugins-")
	if err != nil {
		return nil, fmt.Errorf("plugins: %w", err)
	}
	// Each launched plugin gets a private directory in it. Plugins run as other users must be able
	// to pass through to theirs, but not to list or change it.
	mode := os.FileMode(0o700)
	for _, p := range cfg.Plugins {
		if p.launched() && p.User != "" {
			mode = 0o711
		}
	}
	if err := os.Chmod(dir, mode); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	h := &Host{cfg: cfg, log: log.With("component", "plugins"), dir: dir, every: o.HealthInterval}
	if h.every <= 0 {
		h.every = 10 * time.Second
	}
	for _, p := range cfg.Plugins {
		if p.launched() && p.Egress == "proxy" && h.proxy == nil {
			if h.proxy, err = startEgressProxy(h.log, o.ExtraEgress, o.dial); err != nil {
				h.Close()
				return nil, fmt.Errorf("plugins: egress proxy: %w", err)
			}
		}
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	h.cancel = cancel
	for _, p := range cfg.Plugins {
		m := &managed{h: h, cfg: p, state: StateStarting, since: time.Now()}
		if err := m.first(ctx); err != nil {
			m.stop() // a plugin refused after its handshake is running
			if p.required() {
				h.Close()
				return nil, fmt.Errorf("plugin %s: %w", p.Code, err)
			}
			h.log.Error("plugin not started; its connections are unavailable until PayMesh restarts", "plugin", p.Code, "error", err)
			continue
		}
		h.plugins = append(h.plugins, m)
	}
	for _, m := range h.plugins {
		h.wg.Add(1)
		go func() { defer h.wg.Done(); m.supervise(runCtx) }()
	}
	metrics.Default.NewGaugeSetFunc(metrics.PluginUp, "1 when an out-of-process adapter plugin answers, else 0, by plugin.",
		func(emit func(v float64, values ...string)) {
			for _, s := range h.Status() {
				v := 0.0
				if s.State == StateUp {
					v = 1
				}
				emit(v, s.Code)
			}
		}, "plugin")
	return h, nil
}

// Providers are the plugins as adapters, for the registry.
func (h *Host) Providers() []sdk.Provider {
	if h == nil {
		return nil
	}
	out := make([]sdk.Provider, 0, len(h.plugins))
	for _, m := range h.plugins {
		out = append(out, m.client)
	}
	return out
}

// Status reports every running plugin.
func (h *Host) Status() []Status {
	if h == nil {
		return nil
	}
	out := make([]Status, 0, len(h.plugins))
	for _, m := range h.plugins {
		m.mu.Lock()
		kind := "launched"
		switch {
		case m.cfg.Socket != "":
			kind = "socket"
		case m.cfg.Address != "":
			kind = "address"
		}
		man := m.client.Manifest()
		out = append(out, Status{Code: m.cfg.Code, Kind: kind, State: m.state, Since: m.since, Restarts: m.restarts, LastError: m.lastErr,
			Version: man.Version, Contract: man.Contract, ManifestSHA256: m.manifestHash, FileSHA256: m.fileSum,
			Implements: slices.Clone(m.implements)})
		m.mu.Unlock()
	}
	return out
}

// Close stops every launched plugin and the egress proxy.
func (h *Host) Close() {
	if h == nil {
		return
	}
	if h.cancel != nil {
		h.cancel()
	}
	h.wg.Wait()
	for _, m := range h.plugins {
		m.stop()
	}
	if h.proxy != nil {
		h.proxy.close()
	}
	_ = os.RemoveAll(h.dir)
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// first starts a plugin for the first time and records its manifest and interfaces, which every
// later restart must match: the registry has them already.
func (m *managed) first(ctx context.Context) error {
	if m.cfg.launched() {
		// Its own directory: a plugin that shared one with another (even one run as another user)
		// could replace that plugin's socket and receive its calls, credentials included.
		m.dir = filepath.Join(m.h.dir, m.cfg.Code)
		m.token, m.socket = randomToken(), filepath.Join(m.dir, "plugin.sock")
		if len(m.socket) > 100 {
			return fmt.Errorf("socket path %s is too long for a Unix socket: set a shorter PAYMESH_PLUGIN_DIR", m.socket)
		}
		if err := os.Mkdir(m.dir, 0o700); err != nil {
			return err
		}
	} else {
		b, err := os.ReadFile(m.cfg.TokenFile)
		if err != nil {
			return err
		}
		if m.token = strings.TrimSpace(string(b)); len(m.token) < 16 {
			return fmt.Errorf("%s must hold a token of at least 16 characters", m.cfg.TokenFile)
		}
	}
	c, err := m.connect(ctx)
	if err != nil {
		return err
	}
	if c.Code() != m.cfg.Code {
		return fmt.Errorf("the plugin's manifest says code %q", c.Code())
	}
	if pin := m.cfg.ManifestSHA256; pin != "" && c.ManifestSHA256() != pin {
		return fmt.Errorf("the plugin's manifest has SHA-256 %s, not the pinned %s", c.ManifestSHA256(), pin)
	}
	if !sdk.ContractCompatible(c.Info().ContractVersion) {
		return fmt.Errorf("the plugin targets contract %s; this PayMesh implements %s", c.Info().ContractVersion, sdk.ContractVersion)
	}
	m.client, m.manifestHash, m.implements = c, c.ManifestSHA256(), c.ImplementsList()
	m.client.Gate = m.gate
	if m.h.proxy != nil && m.cfg.Egress == "proxy" {
		m.h.proxy.setHosts(m.cfg.Code, egressHosts(c.Manifest()))
	}
	m.setState(StateUp, "")
	m.upAt = time.Now()
	m.h.log.Info("plugin started", "plugin", m.cfg.Code, "version", c.Info().Version, "contract", c.Info().ContractVersion,
		"manifest_sha256", m.manifestHash, "implements", m.implements)
	return nil
}

func egressHosts(man sdk.Manifest) []string {
	var hosts []string
	for _, hs := range man.EgressHosts {
		hosts = append(hosts, hs...)
	}
	return hosts
}

// connect launches the plugin when PayMesh runs it, waits for it to listen and shakes hands.
func (m *managed) connect(ctx context.Context) (*adapterplugin.Client, error) {
	ep := adapterplugin.Endpoint{Token: m.token}
	switch {
	case m.cfg.launched():
		sum, err := m.h.cfg.verify(m.cfg)
		if err != nil {
			return nil, err
		}
		m.mu.Lock()
		m.fileSum = sum
		m.mu.Unlock()
		proxyURL := ""
		if m.h.proxy != nil && m.cfg.Egress == "proxy" {
			proxyURL = m.h.proxy.add(m.cfg.Code, randomToken())
		}
		p, err := spawn(m.cfg, m.env(proxyURL), m.dir, m.output)
		if err != nil {
			return nil, err
		}
		m.mu.Lock()
		m.proc = p
		m.mu.Unlock()
		ep.Socket = m.socket
		if err := waitListening(ctx, m.socket, p, m.cfg.StartTimeout); err != nil {
			p.stop()
			return nil, err
		}
	case m.cfg.Socket != "":
		ep.Socket = m.cfg.Socket
	default:
		cfg, err := clientTLS(*m.cfg.TLS)
		if err != nil {
			return nil, err
		}
		ep.Address, ep.TLS = m.cfg.Address, cfg
	}
	hctx, cancel := context.WithTimeout(ctx, m.cfg.StartTimeout)
	defer cancel()
	c, err := adapterplugin.Dial(hctx, ep)
	if err != nil {
		m.stop()
		return nil, err
	}
	return c, nil
}

// env is the launched plugin's whole environment: none of PayMesh's own variables (its keys and
// database URL among them) reach it.
func (m *managed) env(proxyURL string) []string {
	env := []string{adapterplugin.EnvSocket + "=" + m.socket, adapterplugin.EnvToken + "=" + m.token, adapterplugin.EnvLaunched + "=1",
		"HOME=" + m.dir, "TMPDIR=" + m.dir}
	for _, k := range []string{"PATH", "LANG", "LC_ALL", "TZ", "SYSTEMROOT"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if proxyURL != "" {
		for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
			env = append(env, k+"="+proxyURL)
		}
		env = append(env, "NO_PROXY=", "no_proxy=")
	}
	for k, v := range m.cfg.Env {
		env = append(env, k+"="+v)
	}
	return env
}

// output logs what a launched plugin writes, one line at a time, with card numbers masked. It
// reads to the end whatever the plugin writes: a plugin whose pipe is not read blocks on its next
// write.
func (m *managed) output(stream string, r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := readLine(br, 64<<10)
		if len(line) > 0 || err == nil {
			text := sdk.RedactPANs(string(line))
			if len(text) > maxLogLine {
				text = text[:maxLogLine] + "…"
			}
			m.h.log.Info("plugin output", "plugin", m.cfg.Code, "stream", stream, "line", text)
		}
		if err != nil {
			return
		}
	}
}

// maxLogLine is the longest line of plugin output logged.
const maxLogLine = 4096

// readLine reads one line without its end of line. Of a line longer than limit only the first
// limit+1 bytes are kept (the rest is read and dropped), which the caller's shortening marks. err
// is io.EOF (or the read error) after the last line.
func readLine(br *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if room := limit + 1 - len(line); room > 0 {
			line = append(line, chunk[:min(len(chunk), room)]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimRight(line, "\r\n"), err
	}
}

func clientTLS(t TLSConfig) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(t.Cert, t.Key)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(t.CA)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("%s holds no PEM certificate", t.CA)
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, RootCAs: pool, ServerName: t.ServerName}, nil
}

// waitListening waits until the socket accepts connections, the process ends or the time is up.
func waitListening(ctx context.Context, socket string, p *process, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if canDial(socket) {
			return nil
		}
		select {
		case <-p.done:
			return fmt.Errorf("the plugin exited before listening: %w", p.err())
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the plugin did not listen on %s within %s", socket, timeout)
		}
	}
}

func (m *managed) gate() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == StateUp {
		return nil
	}
	msg := fmt.Sprintf("plugin %s is %s", m.cfg.Code, m.state)
	if m.lastErr != "" {
		msg += ": " + m.lastErr
	}
	return errors.New(msg)
}

func (m *managed) setState(state, lastErr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != state {
		m.since = time.Now()
	}
	m.state = state
	if lastErr != "" || state == StateUp {
		m.lastErr = lastErr
	}
}

func (m *managed) stop() {
	m.mu.Lock()
	p := m.proc
	m.proc = nil
	m.mu.Unlock()
	if p != nil {
		p.stop()
	}
}

func (m *managed) exited() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.proc == nil {
		return nil
	}
	return m.proc.done
}

// unhealthyAfter is how many failed health checks in a row take a plugin down.
const unhealthyAfter = 3

// supervise health-checks the plugin and restarts it when it stops or stops answering.
func (m *managed) supervise(ctx context.Context) {
	tick := time.NewTicker(m.h.every)
	defer tick.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.exited():
			m.mu.Lock()
			var err error
			if m.proc != nil {
				err = m.proc.err()
			}
			m.proc = nil
			m.mu.Unlock()
			m.setState(StateDown, fmt.Sprintf("the plugin process ended: %v", err))
			m.h.log.Error("plugin process ended; restarting it", "plugin", m.cfg.Code, "error", err)
			m.restart(ctx)
			failures = 0
		case <-tick.C:
			m.mu.Lock()
			state := m.state
			m.mu.Unlock()
			if state != StateUp {
				if !m.cfg.launched() { // a sidecar: try again until it answers
					m.restart(ctx)
				}
				continue
			}
			hctx, cancel := context.WithTimeout(ctx, min(5*time.Second, m.h.every))
			err := m.client.Health(hctx)
			cancel()
			if err == nil {
				failures = 0
				continue
			}
			if failures++; failures < unhealthyAfter {
				continue
			}
			failures = 0
			m.h.log.Error("plugin stopped answering health checks", "plugin", m.cfg.Code, "error", err)
			m.setState(StateDown, "no answer to health checks: "+err.Error())
			if m.cfg.launched() {
				m.stop() // its exit is not awaited here: restart below
				m.restart(ctx)
			}
		}
	}
}

// stableAfter is how long a plugin must stay up for its next restart to wait 1 s again.
const stableAfter = time.Minute

// restart brings the plugin back, waiting longer after each failure (1 s doubling to 1 min). The
// wait keeps growing over restarts until the plugin stays up stableAfter: a plugin that dies soon
// after every start is not restarted every second. A plugin whose manifest or interfaces changed
// is not taken back: PayMesh must restart to load it.
func (m *managed) restart(ctx context.Context) {
	if m.backoff == 0 || time.Since(m.upAt) >= stableAfter {
		m.backoff = time.Second
	}
	wait := m.backoff
	for ctx.Err() == nil {
		if m.cfg.launched() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		m.setState(StateStarting, "")
		c, err := m.connect(ctx)
		if err == nil {
			c.CloseIdleConnections()
			switch {
			case c.ManifestSHA256() != m.manifestHash:
				err = fmt.Errorf("the plugin now sends another manifest (SHA-256 %s, was %s): restart PayMesh to load it", c.ManifestSHA256(), m.manifestHash)
			case !slices.Equal(c.ImplementsList(), m.implements):
				err = fmt.Errorf("the plugin now implements %v, was %v: restart PayMesh to load it", c.ImplementsList(), m.implements)
			}
			if err != nil {
				m.stop()
			}
		}
		if err == nil {
			m.client.CloseIdleConnections() // pooled connections went to the old process
			m.mu.Lock()
			m.restarts++
			m.mu.Unlock()
			pluginRestarts.With(m.cfg.Code).Inc()
			m.setState(StateUp, "")
			m.upAt, m.backoff = time.Now(), min(wait*2, time.Minute)
			m.h.log.Info("plugin restarted", "plugin", m.cfg.Code)
			return
		}
		m.setState(StateDown, err.Error())
		if !m.cfg.launched() {
			m.h.log.Error("plugin restart failed", "plugin", m.cfg.Code, "error", err)
			return // a sidecar is tried again at the next health check
		}
		wait = min(wait*2, time.Minute)
		m.h.log.Error("plugin restart failed", "plugin", m.cfg.Code, "error", err, "next_try_in", wait.String())
	}
}
