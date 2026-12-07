package webhooks

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Resolver resolves host names. *net.Resolver implements it; tests inject fakes (for example
// to simulate DNS rebinding between validation and delivery).
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// ErrBlockedAddress is returned when a destination resolves to an address outbound webhooks
// may not reach (REQ-WHO-003).
var ErrBlockedAddress = errors.New("destination address is not allowed")

// blockedAlways are cloud metadata endpoints. They stay blocked even when the operator allows
// private networks: no legitimate merchant endpoint lives there, and reaching them leaks
// instance credentials.
var blockedAlways = []netip.Prefix{
	netip.MustParsePrefix("169.254.169.254/32"), // AWS, GCP, Azure, DigitalOcean, OpenStack
	netip.MustParsePrefix("169.254.170.2/32"),   // AWS ECS task metadata
	netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud
	netip.MustParsePrefix("192.0.0.192/32"),     // Oracle Cloud
	netip.MustParsePrefix("fd00:ec2::254/128"),  // AWS IPv6 IMDS
}

// blockedPrivate are non-public ranges, rejected unless private networks are allowed.
var blockedPrivate = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network", includes unspecified
	netip.MustParsePrefix("10.0.0.0/8"),      // RFC 1918
	netip.MustParsePrefix("100.64.0.0/10"),   // CGNAT (RFC 6598)
	netip.MustParsePrefix("127.0.0.0/8"),     // loopback
	netip.MustParsePrefix("169.254.0.0/16"),  // link-local
	netip.MustParsePrefix("172.16.0.0/12"),   // RFC 1918
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("192.168.0.0/16"),  // RFC 1918
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("224.0.0.0/4"),     // multicast
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, includes broadcast
	netip.MustParsePrefix("::/128"),          // unspecified
	netip.MustParsePrefix("::1/128"),         // loopback
	netip.MustParsePrefix("100::/64"),        // discard-only
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64 (RFC 8215): a translator into a local network
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("fc00::/7"),        // unique local (ULA)
	netip.MustParsePrefix("fe80::/10"),       // link-local
	netip.MustParsePrefix("fec0::/10"),       // deprecated site-local
	netip.MustParsePrefix("ff00::/8"),        // multicast
}

// Prefixes that embed an IPv4 address: the embedded address is checked too, so
// 64:ff9b::a00:1 (NAT64 of 10.0.0.1) or 2002:7f00:1:: (6to4 of 127.0.0.1) cannot smuggle a
// private destination through a public-looking IPv6 literal.
var (
	nat64Prefix      = netip.MustParsePrefix("64:ff9b::/96")
	nat64LocalPrefix = netip.MustParsePrefix("64:ff9b:1::/48") // local-use NAT64 (RFC 8215), also blockedPrivate; /96 layout unwrapped
	sixToFour        = netip.MustParsePrefix("2002::/16")
	// IPv4-compatible addresses (::a.b.c.d, deprecated by RFC 4291 2.5.5.1) and Teredo
	// (2001::/32, whose client address is obfuscated) are not valid destinations of a merchant
	// endpoint and are refused outright rather than unwrapped.
	ipv4Compatible = netip.MustParsePrefix("::/96")
	teredo         = netip.MustParsePrefix("2001::/32")
)

// checkAddr reports whether addr may be dialled.
func checkAddr(addr netip.Addr, allowPrivate bool) error {
	if !addr.IsValid() {
		return ErrBlockedAddress
	}
	addr = addr.Unmap().WithZone("") // ::ffff:127.0.0.1 is 127.0.0.1
	for _, p := range blockedAlways {
		if p.Contains(addr) {
			return fmt.Errorf("%w: %s is a cloud metadata address", ErrBlockedAddress, addr)
		}
	}
	if addr.Is6() {
		if (ipv4Compatible.Contains(addr) && addr != netip.IPv6Unspecified() && addr != netip.IPv6Loopback()) || teredo.Contains(addr) {
			return fmt.Errorf("%w: %s embeds an IPv4 address in a deprecated form", ErrBlockedAddress, addr)
		}
		b := addr.As16()
		var embedded netip.Addr
		switch {
		case nat64Prefix.Contains(addr), nat64LocalPrefix.Contains(addr):
			embedded = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		case sixToFour.Contains(addr):
			embedded = netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})
		}
		if embedded.IsValid() {
			if err := checkAddr(embedded, allowPrivate); err != nil {
				return err
			}
		}
	}
	if allowPrivate {
		return nil
	}
	for _, p := range blockedPrivate {
		if p.Contains(addr) {
			return fmt.Errorf("%w: %s is in %s", ErrBlockedAddress, addr, p)
		}
	}
	return nil
}

// guard resolves and validates destinations and dials the validated address (DNS pinning).
type guard struct {
	resolver       Resolver
	allowPrivate   bool
	connectTimeout time.Duration
}

// resolve returns the addresses of host. Every address must be allowed: a name that resolves
// to one public and one private address is rejected as a whole, so the choice of address
// never decides whether a request reaches an internal service.
func (g guard) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
			// RFC 6761: never ask DNS; it is loopback by definition.
			addrs = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
		} else {
			res, err := g.resolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, fmt.Errorf("resolve %s: %w", host, err)
			}
			addrs = res
		}
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("resolve %s: no addresses", host)
	}
	for _, a := range addrs {
		if err := checkAddr(a, g.allowPrivate); err != nil {
			return nil, err
		}
	}
	return addrs, nil
}

// dialContext resolves, validates and connects to the validated IP itself. Resolution happens
// at dial time on every new connection, so a DNS answer that changes after the endpoint was
// validated (rebinding) is validated again, and the socket goes to exactly the checked address.
func (g guard) dialContext(d *net.Dialer) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, g.connectTimeout)
		defer cancel()
		addrs, err := g.resolve(ctx, host)
		if err != nil {
			return nil, err
		}
		var lastErr error
		for _, a := range addrs {
			c, err := d.DialContext(ctx, network, net.JoinHostPort(a.Unmap().String(), port))
			if err == nil {
				return c, nil
			}
			lastErr = err
		}
		return nil, lastErr
	}
}

// isLoopbackHost reports a host that is loopback by name or literal.
func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.Unmap().IsLoopback()
}

// maxURLLength bounds endpoint URLs.
const maxURLLength = 2048

// validateURL applies the static URL rules (REQ-WHO-003):
//   - live: https only;
//   - test: https, or http only to a loopback host when private networks are allowed
//     (local development with the operator's explicit opt-in);
//   - no user info (credentials in URLs leak into logs and the dashboard), no fragment.
//
// Address checks happen in checkResolvable (create/update) and again on every dial.
func validateURL(raw, environment string, allowPrivate bool) (*url.URL, error) {
	if raw == "" || len(raw) > maxURLLength {
		return nil, errors.New("url must be an absolute https URL of at most 2048 characters")
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" || u.Opaque != "" {
		return nil, errors.New("url must be an absolute https URL")
	}
	if u.User != nil {
		return nil, errors.New("url must not contain credentials")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return nil, errors.New("url must not contain a fragment")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if environment == "live" {
			return nil, errors.New("live endpoints must use https")
		}
		if !allowPrivate || !isLoopbackHost(u.Hostname()) {
			return nil, errors.New("url must use https (http is accepted only for localhost in test mode when private networks are allowed)")
		}
	default:
		return nil, errors.New("url must use https")
	}
	if u.Port() != "" {
		p := u.Port()
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("url has an invalid port")
		}
	}
	return u, nil
}

// checkResolvable resolves the URL's host and rejects blocked addresses (create/update time,
// so the merchant gets an immediate 422 instead of a dead endpoint).
func (g guard) checkResolvable(ctx context.Context, u *url.URL) error {
	ctx, cancel := context.WithTimeout(ctx, g.connectTimeout)
	defer cancel()
	_, err := g.resolve(ctx, u.Hostname())
	return err
}

// newHTTPClient builds the delivery client: pinned, validated dials; no proxy (an environment
// proxy would bypass address validation); no redirects; TLS 1.2+.
func newHTTPClient(g guard, total time.Duration) *http.Client {
	d := &net.Dialer{Timeout: g.connectTimeout, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:                  nil,
		DialContext:            g.dialContext(d),
		ForceAttemptHTTP2:      true,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  total,
		MaxResponseHeaderBytes: 64 << 10,
		MaxIdleConns:           256,
		MaxIdleConnsPerHost:    maxEndpointConcurrency,
		IdleConnTimeout:        90 * time.Second,
		ExpectContinueTimeout:  time.Second,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   total,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // 3xx is a failed delivery, never followed
		},
	}
}
