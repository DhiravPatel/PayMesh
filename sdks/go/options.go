package paymesh

import (
	"net/http"
	"strings"
	"time"
)

// ClientOption configures a Client in NewClient.
type ClientOption interface {
	applyClient(*clientConfig)
}

// RequestOption configures a single API call (passed as the trailing variadic
// argument of every resource method).
type RequestOption interface {
	applyRequest(*requestConfig)
}

// Option is accepted both by NewClient (as a client-wide default) and by every
// API call (as a per-request override). WithAPIVersion, WithTenant, WithHeader and
// WithMaxRetries return an Option.
type Option interface {
	ClientOption
	RequestOption
}

type clientOptionFunc func(*clientConfig)

func (f clientOptionFunc) applyClient(c *clientConfig) { f(c) }

type requestOptionFunc func(*requestConfig)

func (f requestOptionFunc) applyRequest(r *requestConfig) { f(r) }

type sharedOption struct {
	c func(*clientConfig)
	r func(*requestConfig)
}

func (o sharedOption) applyClient(c *clientConfig)   { o.c(c) }
func (o sharedOption) applyRequest(r *requestConfig) { o.r(r) }

type clientConfig struct {
	baseURL      string
	httpClient   *http.Client
	apiVersion   string
	tenant       string
	headers      http.Header
	maxRetries   int
	readTimeout  time.Duration
	writeTimeout time.Duration
	backoffBase  time.Duration
	backoffMax   time.Duration
	// allowInsecureHTTP lets the base URL use plain http for a remote host.
	allowInsecureHTTP bool
}

type requestConfig struct {
	idempotencyKey string
	apiVersion     string
	tenant         string
	headers        http.Header
	maxRetries     *int
	timeout        time.Duration
}

// ---- client-only options ----

// WithBaseURL sets the PayMesh host, for example "http://localhost:8080" or
// "https://payments.example.com". A trailing "/" or "/v1" is stripped.
func WithBaseURL(u string) ClientOption {
	return clientOptionFunc(func(c *clientConfig) { c.baseURL = normalizeBaseURL(u) })
}

// WithInsecureHTTP lets the base URL use plain http:// for a host other than localhost,
// 127.0.0.1 or ::1. Without it such a client returns an error from every call. Only for a
// trusted network: the secret key travels in the clear.
func WithInsecureHTTP() ClientOption {
	return clientOptionFunc(func(c *clientConfig) { c.allowInsecureHTTP = true })
}

// WithHTTPClient sets the *http.Client used for requests. Per-request timeouts are
// applied through the request context, so the client's own Timeout may stay zero.
func WithHTTPClient(hc *http.Client) ClientOption {
	return clientOptionFunc(func(c *clientConfig) {
		if hc != nil {
			c.httpClient = hc
		}
	})
}

// WithReadTimeout sets the timeout for each GET attempt (default 10 s).
func WithReadTimeout(d time.Duration) ClientOption {
	return clientOptionFunc(func(c *clientConfig) { c.readTimeout = d })
}

// WithWriteTimeout sets the timeout for each POST/PUT/PATCH/DELETE attempt (default 30 s).
func WithWriteTimeout(d time.Duration) ClientOption {
	return clientOptionFunc(func(c *clientConfig) { c.writeTimeout = d })
}

// WithRetryBackoff sets the exponential backoff parameters (default base 500 ms,
// cap 8 s). The delay before retry n (0-based) is a uniformly random duration in
// [0, min(max, base*2^n)] ("full jitter"), unless the server sent Retry-After.
func WithRetryBackoff(base, max time.Duration) ClientOption {
	return clientOptionFunc(func(c *clientConfig) {
		c.backoffBase = base
		c.backoffMax = max
	})
}

// ---- request-only options ----

// WithIdempotencyKey sets the Idempotency-Key for a mutating call. Without it the
// SDK generates a UUID v4 per call. The same key is reused for SDK retries.
func WithIdempotencyKey(key string) RequestOption {
	return requestOptionFunc(func(r *requestConfig) { r.idempotencyKey = key })
}

// WithTimeout overrides the per-attempt timeout of one call.
func WithTimeout(d time.Duration) RequestOption {
	return requestOptionFunc(func(r *requestConfig) { r.timeout = d })
}

// ---- options valid for both the client and a request ----

// WithAPIVersion sets the PayMesh-Version header (default DefaultAPIVersion).
func WithAPIVersion(v string) Option {
	return sharedOption{
		c: func(c *clientConfig) { c.apiVersion = v },
		r: func(r *requestConfig) { r.apiVersion = v },
	}
}

// WithTenant sets the PayMesh-Tenant header (platform keys acting as a sub-tenant;
// requires scope platform:act_as).
func WithTenant(tenantID string) Option {
	return sharedOption{
		c: func(c *clientConfig) { c.tenant = tenantID },
		r: func(r *requestConfig) { r.tenant = tenantID },
	}
}

// WithHeader adds an extra header. Reserved headers (Authorization,
// Idempotency-Key, PayMesh-Version, PayMesh-Tenant) should be set through their
// dedicated options.
func WithHeader(key, value string) Option {
	add := func(h *http.Header) {
		if *h == nil {
			*h = http.Header{}
		}
		h.Add(key, value)
	}
	return sharedOption{
		c: func(c *clientConfig) { add(&c.headers) },
		r: func(r *requestConfig) { add(&r.headers) },
	}
}

// WithMaxRetries sets the maximum number of SDK retries (default 2; 0 disables).
func WithMaxRetries(n int) Option {
	if n < 0 {
		n = 0
	}
	return sharedOption{
		c: func(c *clientConfig) { c.maxRetries = n },
		r: func(r *requestConfig) { r.maxRetries = &n },
	}
}

func normalizeBaseURL(u string) string {
	u = strings.TrimRight(strings.TrimSpace(u), "/")
	u = strings.TrimSuffix(u, "/v1")
	return strings.TrimRight(u, "/")
}
