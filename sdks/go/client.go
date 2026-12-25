package paymesh

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mrand "math/rand"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultMaxRetries   = 2
	defaultReadTimeout  = 10 * time.Second
	defaultWriteTimeout = 30 * time.Second
	defaultBackoffBase  = 500 * time.Millisecond
	defaultBackoffMax   = 8 * time.Second
	maxRetryAfter       = 60 * time.Second
)

// Client is a PayMesh API client. It is safe for concurrent use.
type Client struct {
	Payments           *PaymentsService
	Checkout           *CheckoutService
	Refunds            *RefundsService
	Customers          *CustomersService
	CustomerPortal     *CustomerPortalService
	PaymentLinks       *PaymentLinksService
	PaymentPages       *PaymentPagesService
	PaymentPageOrders  *PaymentPageOrdersService
	Batches            *BatchesService
	QRCodes            *QRCodesService
	VirtualAccounts    *VirtualAccountsService
	TransferRecipients *TransferRecipientsService
	Transfers          *TransfersService
	Mandates           *MandatesService
	Plans              *PlansService
	Coupons            *CouponsService
	Subscriptions      *SubscriptionsService
	Invoices           *InvoicesService
	Disputes           *DisputesService
	Events             *EventsService
	Admin              *AdminService

	apiKey string
	cfg    clientConfig
	// cfgErr is a construction error (a refused base URL); every call returns it.
	cfgErr error

	// sleep and jitter are replaceable in tests.
	sleep  func(ctx context.Context, d time.Duration) error
	jitter func() float64
}

// NewClient creates a client authenticating with a secret (sk_...) or restricted
// (rk_...) key. A base URL with plain http:// for a remote host is refused unless
// WithInsecureHTTP is given: every call of such a client returns the error, and Err reports it
// right away.
func NewClient(apiKey string, opts ...ClientOption) *Client {
	c := &Client{
		apiKey: apiKey,
		cfg: clientConfig{
			baseURL:      DefaultBaseURL,
			httpClient:   &http.Client{},
			apiVersion:   DefaultAPIVersion,
			maxRetries:   defaultMaxRetries,
			readTimeout:  defaultReadTimeout,
			writeTimeout: defaultWriteTimeout,
			backoffBase:  defaultBackoffBase,
			backoffMax:   defaultBackoffMax,
		},
		sleep:  sleepCtx,
		jitter: mrand.Float64,
	}
	for _, o := range opts {
		if o != nil {
			o.applyClient(&c.cfg)
		}
	}
	c.cfgErr = checkBaseURL(c.cfg.baseURL, c.cfg.allowInsecureHTTP)
	c.Payments = &PaymentsService{c}
	c.Checkout = &CheckoutService{Sessions: &CheckoutSessionsService{c}}
	c.Refunds = &RefundsService{c}
	c.Customers = &CustomersService{c}
	c.CustomerPortal = &CustomerPortalService{Sessions: &CustomerPortalSessionsService{c}}
	c.PaymentLinks = &PaymentLinksService{c}
	c.PaymentPages = &PaymentPagesService{c}
	c.PaymentPageOrders = &PaymentPageOrdersService{c}
	c.Batches = &BatchesService{c}
	c.QRCodes = &QRCodesService{c}
	c.VirtualAccounts = &VirtualAccountsService{c}
	c.TransferRecipients = &TransferRecipientsService{c}
	c.Transfers = &TransfersService{c}
	c.Mandates = &MandatesService{c}
	c.Plans = &PlansService{c}
	c.Coupons = &CouponsService{c}
	c.Subscriptions = &SubscriptionsService{c}
	c.Invoices = &InvoicesService{c}
	c.Disputes = &DisputesService{c}
	c.Events = &EventsService{c}
	c.Admin = newAdminService(c)
	return c
}

// Err reports a configuration error found by NewClient, such as a refused base URL.
func (c *Client) Err() error { return c.cfgErr }

// Params is embedded in every request-body params struct. Extra holds additional
// top-level fields not (yet) modelled by the SDK; they are merged into the JSON body.
type Params struct {
	Extra map[string]any `json:"-"`
}

func (p Params) extraParams() map[string]any { return p.Extra }

type extraParamser interface{ extraParams() map[string]any }

// call performs one logical API call, including retries.
func (c *Client) call(ctx context.Context, method, path string, query url.Values, body any, out any, opts []RequestOption) error {
	if c.cfgErr != nil {
		return c.cfgErr
	}
	if strings.Contains(path, badSegment) {
		return errBadSegment
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rc := requestConfig{}
	for _, o := range opts {
		if o != nil {
			o.applyRequest(&rc)
		}
	}

	mutating := method != http.MethodGet && method != http.MethodHead
	payload, err := encodeBody(method, body)
	if err != nil {
		return err
	}

	idemKey := rc.idempotencyKey
	if mutating && idemKey == "" {
		idemKey = newUUID()
	}

	maxRetries := c.cfg.maxRetries
	if rc.maxRetries != nil {
		maxRetries = *rc.maxRetries
	}
	timeout := c.cfg.readTimeout
	if mutating {
		timeout = c.cfg.writeTimeout
	}
	if rc.timeout > 0 {
		timeout = rc.timeout
	}

	u := c.cfg.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	for attempt := 0; ; attempt++ {
		status, header, respBody, err := c.attempt(ctx, method, u, payload, idemKey, timeout, &rc)
		canRetry := attempt < maxRetries
		if err != nil {
			if ctx.Err() != nil || !canRetry {
				return &ConnectionError{Err: err, Timeout: isTimeout(ctx, err), Attempts: attempt + 1}
			}
			if serr := c.sleep(ctx, c.backoff(attempt)); serr != nil {
				return &ConnectionError{Err: serr, Attempts: attempt + 1}
			}
			continue
		}
		if status >= 200 && status < 300 {
			if out == nil || len(bytes.TrimSpace(respBody)) == 0 {
				return nil
			}
			if err := json.Unmarshal(respBody, out); err != nil {
				return fmt.Errorf("paymesh: decoding %s %s response: %w", method, path, err)
			}
			return nil
		}
		apiErr := newAPIError(status, header, respBody)
		if canRetry && shouldRetryStatus(status, apiErr.Code) {
			d, ok := retryAfter(header)
			if !ok {
				d = c.backoff(attempt)
			}
			if serr := c.sleep(ctx, d); serr != nil {
				return apiErr
			}
			continue
		}
		return apiErr
	}
}

func (c *Client) attempt(ctx context.Context, method, u string, payload []byte, idemKey string, timeout time.Duration, rc *requestConfig) (int, http.Header, []byte, error) {
	actx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		actx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var bodyReader io.Reader
	if payload != nil {
		bodyReader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(actx, method, u, bodyReader)
	if err != nil {
		return 0, nil, nil, err
	}
	h := req.Header
	for k, vs := range c.cfg.headers {
		h[k] = append([]string(nil), vs...)
	}
	for k, vs := range rc.headers {
		h[k] = append([]string(nil), vs...)
	}
	h.Set("Authorization", "Bearer "+c.apiKey)
	h.Set("User-Agent", userAgent)
	h.Set("PayMesh-Client", clientHeader)
	h.Set("Accept", "application/json")
	apiVersion := c.cfg.apiVersion
	if rc.apiVersion != "" {
		apiVersion = rc.apiVersion
	}
	if apiVersion != "" {
		h.Set("PayMesh-Version", apiVersion)
	}
	tenant := c.cfg.tenant
	if rc.tenant != "" {
		tenant = rc.tenant
	}
	if tenant != "" {
		h.Set("PayMesh-Tenant", tenant)
	}
	if idemKey != "" {
		h.Set("Idempotency-Key", idemKey)
	}
	if payload != nil {
		h.Set("Content-Type", "application/json")
	}

	resp, err := c.cfg.httpClient.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, nil, err
	}
	return resp.StatusCode, resp.Header, b, nil
}

func encodeBody(method string, body any) ([]byte, error) {
	if body == nil || isNilPtr(body) {
		if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch {
			return []byte("{}"), nil
		}
		return nil, nil
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("paymesh: encoding request body: %w", err)
	}
	if ep, ok := body.(extraParamser); ok && len(ep.extraParams()) > 0 {
		m := map[string]any{}
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, fmt.Errorf("paymesh: merging extra params: %w", err)
		}
		for k, v := range ep.extraParams() {
			m[k] = v
		}
		if b, err = json.Marshal(m); err != nil {
			return nil, fmt.Errorf("paymesh: encoding request body: %w", err)
		}
	}
	return b, nil
}

func (c *Client) backoff(retry int) time.Duration {
	ceil := float64(c.cfg.backoffBase) * math.Pow(2, float64(retry))
	if max := float64(c.cfg.backoffMax); max > 0 && ceil > max {
		ceil = max
	}
	return time.Duration(c.jitter() * ceil)
}

// retryAfter parses Retry-After (delta-seconds or HTTP-date). Values outside
// [0, 60s] are ignored.
func retryAfter(h http.Header) (time.Duration, bool) {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	var d time.Duration
	if secs, err := strconv.ParseFloat(v, 64); err == nil {
		d = time.Duration(secs * float64(time.Second))
	} else if t, err := http.ParseTime(v); err == nil {
		d = time.Until(t)
		if d < 0 {
			d = 0
		}
	} else {
		return 0, false
	}
	if d < 0 || d > maxRetryAfter {
		return 0, false
	}
	return d, true
}

func isTimeout(parent context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) && parent.Err() == nil {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// newUUID returns a random RFC 4122 version 4 UUID.
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand never fails on supported platforms; fall back to time-based entropy.
		binaryTime := uint64(time.Now().UnixNano())
		for i := 0; i < 8; i++ {
			b[i] = byte(binaryTime >> (8 * i))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var s [36]byte
	hex.Encode(s[0:8], b[0:4])
	s[8] = '-'
	hex.Encode(s[9:13], b[4:6])
	s[13] = '-'
	hex.Encode(s[14:18], b[6:8])
	s[18] = '-'
	hex.Encode(s[19:23], b[8:10])
	s[23] = '-'
	hex.Encode(s[24:], b[10:])
	return string(s[:])
}

// badSegment marks a path built from an empty, "." or ".." ID. url.PathEscape never emits a
// NUL byte, so call can spot it and fail before sending anything.
const badSegment = "\x00"

// errBadSegment is returned for an ID that would change the path ("", "." or "..").
var errBadSegment = errors.New(`paymesh: an ID in the path must not be empty, "." or ".."`)

func pathf(format string, ids ...string) string {
	args := make([]any, len(ids))
	for i, id := range ids {
		if id == "" || id == "." || id == ".." {
			args[i] = badSegment
			continue
		}
		args[i] = url.PathEscape(id) // escapes "/" as %2F
	}
	return fmt.Sprintf(format, args...)
}

// checkBaseURL refuses plain http:// for a host other than the local machine, so a secret key
// is never sent in the clear by mistake. WithInsecureHTTP turns the check off.
func checkBaseURL(raw string, allowInsecure bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("paymesh: invalid base URL %q", raw)
	}
	if u.Scheme == "https" || allowInsecure {
		return nil
	}
	switch h := u.Hostname(); h {
	case "localhost", "127.0.0.1", "::1":
		return nil
	default:
		return fmt.Errorf("paymesh: base URL %q uses plain http for a remote host; use https (or WithInsecureHTTP)", raw)
	}
}

// doObj performs a call decoding into a new T; it returns nil on error.
func doObj[T any](ctx context.Context, c *Client, method, path string, query url.Values, body any, opts []RequestOption) (*T, error) {
	out := new(T)
	if err := c.call(ctx, method, path, query, body, out, opts); err != nil {
		return nil, err
	}
	return out, nil
}
