package adaptersdk

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"
)

// ErrEgressDenied is returned when an adapter tries to reach a host outside its manifest's
// egress allowlist.
var ErrEgressDenied = errors.New("egress to host not allowed by adapter manifest")

// HTTPClientOptions configure the core-provided provider HTTP client (05 §5.4).
type HTTPClientOptions struct {
	// AllowedHosts is the egress allowlist (exact hostnames, or "*.example.com"). Empty means
	// deny all external hosts (the sandbox adapter needs none).
	AllowedHosts []string
	// ConnectTimeout defaults to 3 s.
	ConnectTimeout time.Duration
	// Transport overrides the base transport (tests); the allowlist still applies.
	Transport http.RoundTripper
	// UserAgent sent to providers.
	UserAgent string
}

// NewHTTPClient returns an http.Client that enforces the egress allowlist, TLS 1.2+, a
// connect timeout, and never follows redirects. Total deadlines come from the request context.
func NewHTTPClient(o HTTPClientOptions) *http.Client {
	if o.ConnectTimeout == 0 {
		o.ConnectTimeout = 3 * time.Second
	}
	base := o.Transport
	if base == nil {
		dialer := &net.Dialer{Timeout: o.ConnectTimeout, KeepAlive: 30 * time.Second}
		base = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           dialer.DialContext,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:   o.ConnectTimeout,
			MaxIdleConns:          256,
			MaxIdleConnsPerHost:   64,
			IdleConnTimeout:       90 * time.Second,
			ExpectContinueTimeout: time.Second,
			ForceAttemptHTTP2:     true,
		}
	}
	return &http.Client{
		Transport: &egressTransport{base: base, allowed: o.AllowedHosts, ua: o.UserAgent},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type egressTransport struct {
	base    http.RoundTripper
	allowed []string
	ua      string
}

func (t *egressTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !HostAllowed(r.URL.Hostname(), t.allowed) {
		return nil, fmt.Errorf("%w: %s", ErrEgressDenied, r.URL.Hostname())
	}
	if t.ua != "" && r.Header.Get("User-Agent") == "" {
		r = r.Clone(r.Context())
		r.Header.Set("User-Agent", t.ua)
	}
	return t.base.RoundTrip(r)
}

// HostAllowed matches host against an allowlist of exact names and "*.suffix" wildcards.
func HostAllowed(host string, allowed []string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, a := range allowed {
		a = strings.ToLower(a)
		if a == host {
			return true
		}
		if strings.HasPrefix(a, "*.") && strings.HasSuffix(host, a[1:]) {
			return true
		}
	}
	return false
}

// Do sends req with client and classifies transport failures into *AdapterError with the
// correct ReachedProvider (05 §5.3.2): failures before any request byte was written are
// ReachNo; failures after the write began are ReachMaybe. Non-2xx responses are returned
// as-is (the adapter maps them, typically via HTTPStatusError). The caller closes the body.
func Do(ctx context.Context, client *http.Client, req *http.Request) (*http.Response, error) {
	if client == nil {
		return nil, &AdapterError{Class: ErrConnect, ReachedProvider: ReachNo, Err: errors.New("no http client")}
	}
	var wrote atomic.Bool
	trace := &httptrace.ClientTrace{
		WroteHeaders: func() { wrote.Store(true) },
		WroteRequest: func(httptrace.WroteRequestInfo) { wrote.Store(true) },
	}
	req = req.WithContext(httptrace.WithClientTrace(ctx, trace))
	// The destination is the provider endpoint built by the adapter; the core's client enforces
	// the egress allowlist from the manifest (09 §9.5), which is the SSRF control here.
	resp, err := client.Do(req) //nolint:gosec // G704: see the egress allowlist above
	if err != nil {
		return nil, ClassifyTransportError(err, wrote.Load())
	}
	return resp, nil
}

// ClassifyTransportError maps a client error to an AdapterError. wrote reports whether any
// request bytes were written.
func ClassifyTransportError(err error, wrote bool) *AdapterError {
	if errors.Is(err, ErrEgressDenied) {
		return &AdapterError{Class: ErrConnect, ReachedProvider: ReachNo, Err: err}
	}
	if errors.Is(err, context.Canceled) {
		r := ReachNo
		if wrote {
			r = ReachMaybe
		}
		return &AdapterError{Class: ErrCanceled, ReachedProvider: r, Err: err}
	}
	if !wrote {
		return &AdapterError{Class: ErrConnect, ReachedProvider: ReachNo, Err: err}
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return &AdapterError{Class: ErrTimeout, ReachedProvider: ReachMaybe, Err: err}
	}
	// Connection reset after write, EOF, etc.
	return &AdapterError{Class: ErrTimeout, ReachedProvider: ReachMaybe, Err: err}
}

// ErrResponseTooLarge marks (errors.Is) a ReadBody error for a response longer than its limit,
// as opposed to a read that failed and may succeed next time.
var ErrResponseTooLarge = errors.New("provider response too large")

type tooLarge int64

func (e tooLarge) Error() string      { return fmt.Sprintf("provider response exceeds %d bytes", int64(e)) }
func (tooLarge) Is(target error) bool { return target == ErrResponseTooLarge }

// ReadBody reads at most limit bytes of a provider response. A truncated or failed read of a
// 2xx response is a protocol error with ReachMaybe.
func ReadBody(resp *http.Response, limit int64) ([]byte, error) {
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, &AdapterError{Class: ErrProtocol, ReachedProvider: ReachMaybe, ProviderHTTPStatus: resp.StatusCode, Err: err}
	}
	if int64(len(b)) > limit {
		return nil, &AdapterError{Class: ErrProtocol, ReachedProvider: ReachMaybe, ProviderHTTPStatus: resp.StatusCode,
			Err: tooLarge(limit)}
	}
	return b, nil
}

// ProtocolError wraps an unparseable 2xx response (ReachMaybe).
func ProtocolError(status int, err error) *AdapterError {
	return &AdapterError{Class: ErrProtocol, ReachedProvider: ReachMaybe, ProviderHTTPStatus: status, Err: err}
}
