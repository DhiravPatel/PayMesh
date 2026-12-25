package paymesh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

type recorded struct {
	Method string
	Path   string
	Query  string
	Header http.Header
	Body   string
}

type fakeServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []recorded
	// responses are served in order; the last one repeats.
	responses []fakeResponse
}

type fakeResponse struct {
	status int
	body   string
	header map[string]string
	hang   time.Duration
}

func newFake(t *testing.T, responses ...fakeResponse) *fakeServer {
	t.Helper()
	f := &fakeServer{responses: responses}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, recorded{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), string(b)})
		i := len(f.requests) - 1
		if i >= len(f.responses) {
			i = len(f.responses) - 1
		}
		resp := f.responses[i]
		f.mu.Unlock()
		if resp.hang > 0 {
			select {
			case <-time.After(resp.hang):
			case <-r.Context().Done():
				return
			}
		}
		for k, v := range resp.header {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.status)
		_, _ = io.WriteString(w, resp.body)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeServer) reqs() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recorded(nil), f.requests...)
}

// testClient returns a client whose sleeps are recorded instead of performed.
func testClient(url string, opts ...ClientOption) (*Client, *[]time.Duration) {
	c := NewClient("sk_test_123", append([]ClientOption{WithBaseURL(url)}, opts...)...)
	var sleeps []time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return ctx.Err()
	}
	c.jitter = func() float64 { return 1 }
	return c, &sleeps
}

const paymentJSON = `{"id":"pay_1","object":"payment","order_id":"order_12345","amount":250000,"currency":"INR",
"status":"requires_customer_action","outcome_uncertain":false,
"payment_method":{"type":"upi","upi":{"flow":"intent"}},
"next_action":{"type":"upi_intent","upi_intent":{"intent_url":"upi://pay?pa=x"}},
"checkout_url":"https://checkout.example/cs_1","created_at":"2026-11-29T07:00:00.000Z","updated_at":"2026-11-29T07:00:00.000Z",
"livemode":false,"metadata":{},"brand_new_field":{"x":1}}`

func errBody(typ, code string) string {
	return fmt.Sprintf(`{"error":{"type":%q,"code":%q,"message":"msg for %s","param":"amount","request_id":"req_body"}}`, typ, code, code)
}

func createParams() *PaymentCreateParams {
	return &PaymentCreateParams{
		Amount:   250000,
		Currency: "INR",
		OrderID:  "order_12345",
		PaymentMethod: &PaymentMethod{
			Type: MethodUPI,
			UPI:  &UPIOptions{Flow: UPIIntent},
		},
		ReturnURL: "https://merchant.example/payment-result",
	}
}

func TestCreatePaymentHeadersAndBody(t *testing.T) {
	f := newFake(t, fakeResponse{status: 201, body: paymentJSON})
	c, _ := testClient(f.URL + "/v1/")
	p, err := c.Payments.Create(context.Background(), createParams())
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != PaymentStatusRequiresCustomerAction || p.NextAction == nil || p.NextAction.UPIIntent.IntentURL != "upi://pay?pa=x" {
		t.Fatalf("unexpected payment %+v", p)
	}
	if p.CheckoutURL == "" || p.PaymentMethod.UPI.Flow != UPIIntent {
		t.Fatalf("missing fields %+v", p)
	}
	r := f.reqs()[0]
	if r.Method != "POST" || r.Path != "/v1/payments" {
		t.Fatalf("got %s %s", r.Method, r.Path)
	}
	checks := map[string]string{
		"Authorization":   "Bearer sk_test_123",
		"User-Agent":      "paymesh-go/0.1.0",
		"PayMesh-Client":  "go/0.1.0",
		"PayMesh-Version": "2026-12-01",
		"Content-Type":    "application/json",
	}
	for k, want := range checks {
		if got := r.Header.Get(k); got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
	if !uuidV4.MatchString(r.Header.Get("Idempotency-Key")) {
		t.Errorf("Idempotency-Key %q is not a UUID v4", r.Header.Get("Idempotency-Key"))
	}
	if r.Header.Get("PayMesh-Tenant") != "" {
		t.Errorf("unexpected tenant header")
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(r.Body), &body); err != nil {
		t.Fatal(err)
	}
	want := `{"amount":250000,"currency":"INR","order_id":"order_12345","payment_method":{"type":"upi","upi":{"flow":"intent"}},"return_url":"https://merchant.example/payment-result"}`
	if r.Body != want {
		t.Errorf("body\n got %s\nwant %s", r.Body, want)
	}
}

func TestDistinctKeysPerCall(t *testing.T) {
	f := newFake(t, fakeResponse{status: 201, body: paymentJSON})
	c, _ := testClient(f.URL)
	for i := 0; i < 2; i++ {
		if _, err := c.Payments.Create(context.Background(), createParams()); err != nil {
			t.Fatal(err)
		}
	}
	r := f.reqs()
	if r[0].Header.Get("Idempotency-Key") == r[1].Header.Get("Idempotency-Key") {
		t.Fatal("two logical calls shared an idempotency key")
	}
}

func TestRequestOptionsOverride(t *testing.T) {
	f := newFake(t, fakeResponse{status: 201, body: paymentJSON})
	c, _ := testClient(f.URL, WithTenant("ten_default"), WithHeader("X-Client", "a"))
	_, err := c.Payments.Create(context.Background(), createParams(),
		WithIdempotencyKey("order_12345-attempt-1"),
		WithAPIVersion("2027-01-01"),
		WithTenant("ten_sub"),
		WithHeader("X-Request-Id", "abc"))
	if err != nil {
		t.Fatal(err)
	}
	h := f.reqs()[0].Header
	for k, want := range map[string]string{
		"Idempotency-Key": "order_12345-attempt-1",
		"PayMesh-Version": "2027-01-01",
		"PayMesh-Tenant":  "ten_sub",
		"X-Request-Id":    "abc",
		"X-Client":        "a",
	} {
		if h.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, h.Get(k), want)
		}
	}
}

func TestClientLevelVersionAndTenant(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: paymentJSON})
	c, _ := testClient(f.URL, WithAPIVersion("2026-06-01"), WithTenant("ten_1"))
	if _, err := c.Payments.Retrieve(context.Background(), "pay_1", nil); err != nil {
		t.Fatal(err)
	}
	h := f.reqs()[0].Header
	if h.Get("PayMesh-Version") != "2026-06-01" || h.Get("PayMesh-Tenant") != "ten_1" {
		t.Fatalf("headers %v", h)
	}
}

func TestGetHasNoIdempotencyKeyAndExpand(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: paymentJSON})
	c, _ := testClient(f.URL)
	if _, err := c.Payments.Retrieve(context.Background(), "pay_1", &PaymentRetrieveParams{Expand: []string{"attempts", "refunds"}}); err != nil {
		t.Fatal(err)
	}
	r := f.reqs()[0]
	if r.Header.Get("Idempotency-Key") != "" {
		t.Error("GET must not send Idempotency-Key")
	}
	if r.Header.Get("Content-Type") != "" || r.Body != "" {
		t.Error("GET must not send a body")
	}
	if r.Query != "expand%5B%5D=attempts&expand%5B%5D=refunds" {
		t.Errorf("query %q", r.Query)
	}
}

func TestListQueryEncoding(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`})
	c, _ := testClient(f.URL)
	gte := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	_, err := c.Payments.List(context.Background(), &PaymentListParams{
		ListParams:       ListParams{Limit: 50},
		Status:           PaymentStatusSucceeded,
		Created:          &TimeRange{Gte: &gte},
		Amount:           &AmountRange{Gte: Int64(0)},
		OutcomeUncertain: Bool(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	q := f.reqs()[0].Query
	for _, want := range []string{
		"limit=50", "status=succeeded", "created%5Bgte%5D=2026-11-01T00%3A00%3A00.000Z",
		"amount%5Bgte%5D=0", "outcome_uncertain=false",
	} {
		if !strings.Contains(q, want) {
			t.Errorf("query %q missing %q", q, want)
		}
	}
}

func TestRetryReusesIdempotencyKey(t *testing.T) {
	f := newFake(t,
		fakeResponse{status: 503, body: errBody("api_error", "service_unavailable")},
		fakeResponse{status: 409, body: errBody("invalid_request_error", "idempotency_request_in_progress"), header: map[string]string{"Retry-After": "1"}},
		fakeResponse{status: 201, body: paymentJSON},
	)
	c, sleeps := testClient(f.URL)
	if _, err := c.Payments.Create(context.Background(), createParams()); err != nil {
		t.Fatal(err)
	}
	r := f.reqs()
	if len(r) != 3 {
		t.Fatalf("attempts = %d, want 3", len(r))
	}
	k := r[0].Header.Get("Idempotency-Key")
	for i, x := range r {
		if x.Header.Get("Idempotency-Key") != k {
			t.Fatalf("attempt %d used key %q, want %q", i, x.Header.Get("Idempotency-Key"), k)
		}
		if x.Body != r[0].Body {
			t.Fatalf("attempt %d body differs", i)
		}
	}
	// first: backoff 0.5s * 2^0 * jitter(1); second: Retry-After 1s
	if len(*sleeps) != 2 || (*sleeps)[0] != 500*time.Millisecond || (*sleeps)[1] != time.Second {
		t.Fatalf("sleeps = %v", *sleeps)
	}
}

func TestCallerKeyReusedOnRetry(t *testing.T) {
	f := newFake(t, fakeResponse{status: 500, body: errBody("api_error", "internal_error")}, fakeResponse{status: 201, body: paymentJSON})
	c, _ := testClient(f.URL)
	if _, err := c.Payments.Create(context.Background(), createParams(), WithIdempotencyKey("k1")); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.reqs() {
		if r.Header.Get("Idempotency-Key") != "k1" {
			t.Fatalf("key %q", r.Header.Get("Idempotency-Key"))
		}
	}
}

func TestRetryMatrix(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		attempts int
		kind     ErrorKind
	}{
		{"500 retried", 500, errBody("api_error", "internal_error"), 3, KindAPI},
		{"502 retried", 502, errBody("provider_error", "provider_unavailable"), 3, KindAPI},
		{"503 retried", 503, errBody("api_error", "service_unavailable"), 3, KindAPI},
		{"429 retried", 429, errBody("rate_limit_error", "rate_limited"), 3, KindRateLimit},
		{"409 in progress retried", 409, errBody("invalid_request_error", "idempotency_request_in_progress"), 3, KindIdempotency},
		{"409 state not retried", 409, errBody("invalid_request_error", "state_transition_invalid"), 1, KindInvalidRequest},
		{"400 not retried", 400, errBody("invalid_request_error", "amount_invalid"), 1, KindInvalidRequest},
		{"422 not retried", 422, errBody("invalid_request_error", "idempotency_key_reused"), 1, KindIdempotency},
		{"401 not retried", 401, errBody("authentication_error", "authentication_failed"), 1, KindAuthentication},
		{"403 not retried", 403, errBody("permission_error", "permission_denied"), 1, KindPermission},
		{"404 not retried", 404, errBody("invalid_request_error", "resource_missing"), 1, KindInvalidRequest},
		{"402 not retried", 402, errBody("payment_error", "risk_blocked"), 1, KindPayment},
		{"500 html", 500, "<html>oops</html>", 3, KindAPI},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t, fakeResponse{status: tc.status, body: tc.body})
			c, _ := testClient(f.URL)
			_, err := c.Payments.Create(context.Background(), createParams())
			if got := len(f.reqs()); got != tc.attempts {
				t.Fatalf("attempts = %d, want %d", got, tc.attempts)
			}
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("err %T %v", err, err)
			}
			if e.Kind != tc.kind || e.HTTPStatus != tc.status {
				t.Fatalf("kind %s status %d", e.Kind, e.HTTPStatus)
			}
			if !errors.Is(err, map[ErrorKind]error{
				KindAPI: ErrAPI, KindRateLimit: ErrRateLimit, KindIdempotency: ErrIdempotency,
				KindInvalidRequest: ErrInvalidRequest, KindAuthentication: ErrAuthentication,
				KindPermission: ErrPermission, KindPayment: ErrPayment,
			}[tc.kind]) {
				t.Fatal("errors.Is sentinel mismatch")
			}
		})
	}
}

func TestMaxRetriesOption(t *testing.T) {
	f := newFake(t, fakeResponse{status: 503, body: errBody("api_error", "service_unavailable")})
	c, _ := testClient(f.URL, WithMaxRetries(0))
	_, _ = c.Payments.Create(context.Background(), createParams())
	if len(f.reqs()) != 1 {
		t.Fatalf("attempts %d", len(f.reqs()))
	}
	_, _ = c.Payments.Create(context.Background(), createParams(), WithMaxRetries(1))
	if len(f.reqs()) != 3 {
		t.Fatalf("attempts %d", len(f.reqs()))
	}
}

func TestRetryAfterHandling(t *testing.T) {
	f := newFake(t,
		fakeResponse{status: 429, body: errBody("rate_limit_error", "rate_limited"), header: map[string]string{"Retry-After": "3"}},
		fakeResponse{status: 429, body: errBody("rate_limit_error", "rate_limited"), header: map[string]string{"Retry-After": "3600"}},
		fakeResponse{status: 200, body: paymentJSON},
	)
	c, sleeps := testClient(f.URL)
	if _, err := c.Payments.Retrieve(context.Background(), "pay_1", nil); err != nil {
		t.Fatal(err)
	}
	// 3s honoured; 3600s out of range -> backoff 0.5*2^1 = 1s
	if len(*sleeps) != 2 || (*sleeps)[0] != 3*time.Second || (*sleeps)[1] != time.Second {
		t.Fatalf("sleeps %v", *sleeps)
	}
}

func TestBackoffFullJitterCapped(t *testing.T) {
	c := NewClient("k")
	c.jitter = func() float64 { return 1 }
	if d := c.backoff(10); d != 8*time.Second {
		t.Fatalf("cap: %v", d)
	}
	c.jitter = func() float64 { return 0.25 }
	if d := c.backoff(1); d != 250*time.Millisecond {
		t.Fatalf("jitter: %v", d)
	}
}

func TestConnectionErrorRetriedWithSameKey(t *testing.T) {
	// A listener that accepts and immediately closes connections.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	conns := 0
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns++
			mu.Unlock()
			buf := make([]byte, 4096)
			_, _ = conn.Read(buf)
			conn.Close()
		}
	}()
	defer ln.Close()
	c, sleeps := testClient("http://" + ln.Addr().String())
	_, err = c.Payments.Create(context.Background(), createParams())
	var ce *ConnectionError
	if !errors.As(err, &ce) || !errors.Is(err, ErrConnection) {
		t.Fatalf("err %T %v", err, err)
	}
	if ce.Attempts != 3 || len(*sleeps) != 2 {
		t.Fatalf("attempts %d sleeps %v", ce.Attempts, *sleeps)
	}
	mu.Lock()
	defer mu.Unlock()
	if conns != 3 {
		t.Fatalf("server saw %d connections", conns)
	}
}

func TestConnectionRefused(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	c, sleeps := testClient("http://" + addr)
	_, err := c.Payments.Retrieve(context.Background(), "pay_1", nil)
	if !errors.Is(err, ErrConnection) || len(*sleeps) != 2 {
		t.Fatalf("err %v sleeps %v", err, *sleeps)
	}
}

func TestTimeoutIsConnectionErrorAndRetried(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: paymentJSON, hang: 2 * time.Second})
	c, _ := testClient(f.URL, WithReadTimeout(50*time.Millisecond), WithMaxRetries(1))
	start := time.Now()
	_, err := c.Payments.Retrieve(context.Background(), "pay_1", nil)
	var ce *ConnectionError
	if !errors.As(err, &ce) || !ce.Timeout {
		t.Fatalf("err %T %v", err, err)
	}
	if len(f.reqs()) != 2 {
		t.Fatalf("attempts %d", len(f.reqs()))
	}
	if time.Since(start) > time.Second {
		t.Fatal("timeout not applied")
	}
	// Per-request override wins over the client default.
	f2 := newFake(t, fakeResponse{status: 200, body: paymentJSON, hang: 100 * time.Millisecond})
	c2, _ := testClient(f2.URL, WithReadTimeout(20*time.Millisecond))
	if _, err := c2.Payments.Retrieve(context.Background(), "pay_1", nil, WithTimeout(2*time.Second)); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultTimeouts(t *testing.T) {
	c := NewClient("k")
	if c.cfg.readTimeout != 10*time.Second || c.cfg.writeTimeout != 30*time.Second || c.cfg.maxRetries != 2 {
		t.Fatalf("defaults %+v", c.cfg)
	}
	if c.cfg.baseURL != DefaultBaseURL {
		t.Fatal(c.cfg.baseURL)
	}
}

func TestErrorFields(t *testing.T) {
	body := `{"error":{"type":"invalid_request_error","code":"routing_no_eligible_provider","message":"no provider","param":"payment_method","retryable":false,"doc_url":"https://docs/x","provider":{"code":"x","connection_id":"conn_1","provider_code":"razorpay","raw_code":"BAD"},"details":{"exclusions":[{"connection_id":"conn_1"}]}}}`
	f := newFake(t, fakeResponse{status: 422, body: body, header: map[string]string{"PayMesh-Request-Id": "req_hdr"}})
	c, _ := testClient(f.URL)
	_, err := c.Payments.Create(context.Background(), createParams())
	var e *Error
	if !errors.As(err, &e) {
		t.Fatal(err)
	}
	if e.Code != "routing_no_eligible_provider" || e.Param != "payment_method" || e.RequestID != "req_hdr" ||
		e.Retryable || e.HTTPStatus != 422 || e.DocURL != "https://docs/x" || e.Provider.ProviderCode != "razorpay" ||
		e.Details["exclusions"] == nil || string(e.Raw) != body || e.Type != ErrorTypeInvalidRequest {
		t.Fatalf("fields %+v", e)
	}
	if !strings.Contains(e.Error(), "routing_no_eligible_provider") || !strings.Contains(e.Error(), "req_hdr") {
		t.Fatalf("message %q", e.Error())
	}
}

func TestErrorRequestIDFromBodyAndRetryableDerived(t *testing.T) {
	f := newFake(t, fakeResponse{status: 429, body: errBody("rate_limit_error", "rate_limited")})
	c, _ := testClient(f.URL, WithMaxRetries(0))
	_, err := c.Payments.Retrieve(context.Background(), "pay_1", nil)
	var e *Error
	if !errors.As(err, &e) || e.RequestID != "req_body" || !e.Retryable || e.Kind != KindRateLimit {
		t.Fatalf("%+v", e)
	}
}

func TestPaginationIterator(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		switch r.URL.Query().Get("starting_after") {
		case "":
			io.WriteString(w, `{"object":"list","data":[{"id":"pay_1"},{"id":"pay_2"}],"has_more":true,"next_cursor":"cur_a"}`)
		case "cur_a":
			// no next_cursor: SDK falls back to the last item ID
			io.WriteString(w, `{"object":"list","data":[{"id":"pay_3"}],"has_more":true,"next_cursor":null}`)
		case "pay_3":
			io.WriteString(w, `{"object":"list","data":[{"id":"pay_4"}],"has_more":false,"next_cursor":null}`)
		default:
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	c, _ := testClient(srv.URL)
	it := c.Payments.Iter(context.Background(), &PaymentListParams{ListParams: ListParams{Limit: 2}, Status: PaymentStatusSucceeded})
	var ids []string
	for it.Next() {
		ids = append(ids, it.Current().ID)
	}
	if it.Err() != nil {
		t.Fatal(it.Err())
	}
	if strings.Join(ids, ",") != "pay_1,pay_2,pay_3,pay_4" {
		t.Fatalf("ids %v", ids)
	}
	if len(queries) != 3 {
		t.Fatalf("queries %v", queries)
	}
	for _, q := range queries {
		if !strings.Contains(q, "limit=2") || !strings.Contains(q, "status=succeeded") {
			t.Fatalf("filters not kept: %q", q)
		}
	}
	page, err := c.Payments.List(context.Background(), nil)
	if err != nil || len(page.Data) != 2 || !page.HasMore || page.NextCursor != "cur_a" {
		t.Fatalf("page %+v err %v", page, err)
	}
}

func TestInvoicesIter(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Path+"?"+r.URL.RawQuery)
		if r.URL.Query().Get("starting_after") == "" {
			io.WriteString(w, `{"object":"list","data":[{"id":"inv_1","object":"invoice","kind":"credit_note","taxes":[{"name":"IGST","rate":"18","amount":76}]}],"has_more":true,"next_cursor":"inv_1"}`)
			return
		}
		io.WriteString(w, `{"object":"list","data":[{"id":"inv_2","object":"invoice","kind":"credit_note"}],"has_more":false,"next_cursor":null}`)
	}))
	defer srv.Close()
	c, _ := testClient(srv.URL)
	it := c.Invoices.Iter(context.Background(), &InvoiceListParams{InvoiceID: "inv_0", Kind: "credit_note", Expand: []string{"customer_pii"}})
	var got []Invoice
	for it.Next() {
		got = append(got, it.Current())
	}
	if it.Err() != nil || len(got) != 2 || got[0].Taxes[0].Amount != 76 || got[1].ID != "inv_2" {
		t.Fatalf("got %+v err %v", got, it.Err())
	}
	if len(queries) != 2 || !strings.HasPrefix(queries[1], "/v1/invoices?") {
		t.Fatalf("queries %v", queries)
	}
	for _, want := range []string{"invoice_id=inv_0", "kind=credit_note", "expand%5B%5D=customer_pii", "starting_after=inv_1"} {
		if !strings.Contains(queries[1], want) {
			t.Fatalf("%q lacks %s", queries[1], want)
		}
	}
}

func TestSubscriptionProration(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: `{"object":"plan_change_preview","plan_id":"plan_2","proration":[{"description":"Unused time on Gold","amount":-24145,"period_start":"2027-01-27T04:30:00.000Z","period_end":"2027-02-11T00:00:00.000Z"},{"description":"Remaining time on Platinum","amount":38710}],"proration_amount":14565,"next_payment_amount":94565,"currency":"INR"}`},
		fakeResponse{status: 200, body: `{"id":"sub_1","object":"subscription","pending_amount":14565,"pending_lines":[{"description":"Remaining time on Platinum","amount":38710}]}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[{"id":"sch_1","object":"subscription_charge","amount":0,"status":"paid","lines":[{"description":"Gold","amount":1000},{"description":"Credit carried to the next payment","amount":5000}]}],"has_more":false}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	p, err := c.Subscriptions.PreviewPlanChange(ctx, "sub_1", "plan_2")
	if err != nil || p.ProrationAmount != 14565 || p.NextPaymentAmount != 94565 || len(p.Proration) != 2 || p.Proration[0].Amount != -24145 || p.Proration[0].PeriodStart == nil || p.Proration[1].PeriodEnd != nil {
		t.Fatalf("%+v %v", p, err)
	}
	s, err := c.Subscriptions.Update(ctx, "sub_1", &SubscriptionUpdateParams{PlanID: "plan_2", Proration: ProrationNextPayment})
	if err != nil || s.PendingAmount != 14565 || s.PendingLines[0].Amount != 38710 {
		t.Fatalf("%+v %v", s, err)
	}
	page, err := c.Subscriptions.ListCharges(ctx, "sub_1", nil)
	if err != nil || page.Data[0].Amount != 0 || len(page.Data[0].Lines) != 2 {
		t.Fatalf("%+v %v", page, err)
	}
	r := f.reqs()
	if r[0].Method != "GET" || r[0].Path != "/v1/subscriptions/sub_1/plan_change_preview" || r[0].Query != "plan_id=plan_2" {
		t.Fatalf("%+v", r[0])
	}
	if r[1].Method != "PATCH" || r[1].Body != `{"plan_id":"plan_2","proration":"next_payment"}` {
		t.Fatalf("%+v", r[1])
	}
}

func TestSubscriptionMandateChange(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: `{"id":"sub_1","object":"subscription","mandate_id":"mdt_1","pending_mandate":{"id":"mdt_2","approve_by":"2027-01-07T00:00:00Z","checkout_url":"https://checkout.example/cs_2"}}`},
		fakeResponse{status: 200, body: `{"id":"sub_1","object":"subscription","mandate_id":"mdt_3"}`},
		fakeResponse{status: 200, body: `{"id":"sub_1","object":"subscription","mandate_id":"mdt_1"}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	s, err := c.Subscriptions.ChangeMandate(ctx, "sub_1", &SubscriptionMandateChangeParams{Method: &PaymentMethod{Type: MethodUPI}, MaxAmount: 50000, ReturnURL: "https://m.example/done"})
	if err != nil || s.PendingMandate == nil || s.PendingMandate.ID != "mdt_2" || s.PendingMandate.CheckoutURL != "https://checkout.example/cs_2" || s.PendingMandate.ApproveBy.Year() != 2027 {
		t.Fatalf("%+v %v", s, err)
	}
	if s, err = c.Subscriptions.ChangeMandate(ctx, "sub_1", &SubscriptionMandateChangeParams{MandateID: "mdt_3"}); err != nil || s.PendingMandate != nil || s.MandateID != "mdt_3" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err = c.Subscriptions.CancelMandateChange(ctx, "sub_1"); err != nil {
		t.Fatal(err)
	}
	r := f.reqs()
	for i, want := range []struct{ path, body string }{
		{"/v1/subscriptions/sub_1/mandate_change", `{"method":{"type":"upi"},"max_amount":50000,"return_url":"https://m.example/done"}`},
		{"/v1/subscriptions/sub_1/mandate_change", `{"mandate_id":"mdt_3"}`},
		{"/v1/subscriptions/sub_1/mandate_change/cancel", `{}`},
	} {
		if len(r) <= i || r[i].Method != "POST" || r[i].Path != want.path || r[i].Body != want.body || r[i].Header.Get("Idempotency-Key") == "" {
			t.Fatalf("request %d: %+v, want %+v", i, r, want)
		}
	}
}

func TestSubscriptionRefundCredit(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: `{"object":"subscription_credit_refund","subscription_id":"sub_1","amount":1000,"currency":"INR",
		"refunds":[{"id":"rfd_1","object":"refund","payment_id":"pay_1","amount":1000,"currency":"INR","status":"pending"}],"refundable_credit":500}`},
		fakeResponse{status: 200, body: `{"object":"subscription_credit_refund","subscription_id":"sub_1","amount":500,"currency":"INR","refunds":[],"refundable_credit":0}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	amount := int64(1000)
	r, err := c.Subscriptions.RefundCredit(ctx, "sub_1", &SubscriptionCreditRefundParams{Amount: &amount})
	if err != nil || r.Amount != 1000 || len(r.Refunds) != 1 || r.Refunds[0].ID != "rfd_1" || r.RefundableCredit != 500 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err = c.Subscriptions.RefundCredit(ctx, "sub_1", nil); err != nil {
		t.Fatal(err)
	}
	reqs := f.reqs()
	if len(reqs) != 2 || reqs[0].Path != "/v1/subscriptions/sub_1/refund_credit" || reqs[0].Body != `{"amount":1000}` || reqs[1].Body != `{}` ||
		reqs[0].Header.Get("Idempotency-Key") == "" {
		t.Fatalf("%+v", reqs)
	}
}

func TestPathSegmentsRejected(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: paymentJSON})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	for _, id := range []string{"", ".", ".."} {
		if _, err := c.Payments.Retrieve(ctx, id, nil); !errors.Is(err, errBadSegment) {
			t.Fatalf("%q: %v", id, err)
		}
		if _, err := c.Subscriptions.RetryCharge(ctx, "sub_1", id); !errors.Is(err, errBadSegment) {
			t.Fatalf("%q: %v", id, err)
		}
	}
	if len(f.reqs()) != 0 {
		t.Fatalf("sent %+v", f.reqs())
	}
	// "/" and dots inside an ID are escaped, not refused.
	if _, err := c.Payments.Retrieve(ctx, "../refunds", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Payments.Retrieve(ctx, "pay_1..", nil); err != nil {
		t.Fatal(err)
	}
	r := f.reqs()
	if len(r) != 2 || r[0].Path != "/v1/payments/../refunds" || r[1].Path != "/v1/payments/pay_1.." {
		t.Fatalf("%+v", r)
	}
}

func TestInsecureBaseURLRefused(t *testing.T) {
	for _, u := range []string{"http://payments.example.com", "http://10.0.0.5:8080/v1", "ftp://x", "payments.example.com"} {
		c := NewClient("sk_test_123", WithBaseURL(u))
		if c.Err() == nil {
			t.Fatalf("%s accepted", u)
		}
		if _, err := c.Payments.Retrieve(context.Background(), "pay_1", nil); err != c.Err() {
			t.Fatalf("%s: %v", u, err)
		}
	}
	for _, u := range []string{"", "http://localhost:8080", "http://127.0.0.1:9", "http://[::1]:8080", "https://payments.example.com"} {
		opts := []ClientOption{}
		if u != "" {
			opts = append(opts, WithBaseURL(u))
		}
		if err := NewClient("sk_test_123", opts...).Err(); err != nil {
			t.Fatalf("%q: %v", u, err)
		}
	}
	if err := NewClient("sk_test_123", WithBaseURL("http://payments.internal"), WithInsecureHTTP()).Err(); err != nil {
		t.Fatal(err)
	}
}

func TestCoupons(t *testing.T) {
	coupon := `{"id":"cpn_1","object":"coupon","code":"WELCOME10","name":"Welcome","percent_off":1000,"duration":"repeating","duration_periods":2,"times_redeemed":0,"active":true,"metadata":{},"livemode":false,"created_at":"2026-12-01T00:00:00Z"}`
	f := newFake(t, fakeResponse{status: 201, body: coupon},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + coupon + `],"has_more":true,"next_cursor":"cpn_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[{"id":"cpn_2","object":"coupon","name":"Big","amount_off":5000,"currency":"INR","duration":"forever","active":false}],"has_more":false}`},
		fakeResponse{status: 200, body: `{"id":"cpn_2","object":"coupon","active":false}`},
		fakeResponse{status: 201, body: `{"id":"sub_1","object":"subscription","coupon_id":"cpn_1","coupon_periods_left":2}`},
		fakeResponse{status: 200, body: `{"id":"sub_1","object":"subscription"}`},
		fakeResponse{status: 200, body: `{"id":"sub_1","object":"subscription","coupon_id":"cpn_2"}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	cp, err := c.Coupons.Create(ctx, &CouponCreateParams{Code: "welcome10", Name: "Welcome", PercentOff: 1000, Duration: CouponRepeating, DurationPeriods: 2})
	if err != nil || *cp.PercentOff != 1000 || cp.AmountOff != nil || *cp.DurationPeriods != 2 {
		t.Fatalf("%+v %v", cp, err)
	}
	all, err := c.Coupons.Iter(ctx, &CouponListParams{Active: Bool(true)}).All()
	if err != nil || len(all) != 2 || *all[1].AmountOff != 5000 || all[1].Currency != "INR" {
		t.Fatalf("%+v %v", all, err)
	}
	if _, err := c.Coupons.Update(ctx, "cpn_2", &CouponUpdateParams{Active: Bool(false)}); err != nil {
		t.Fatal(err)
	}
	s, err := c.Subscriptions.Create(ctx, &SubscriptionCreateParams{CustomerID: "cus_1", PlanID: "plan_1", MandateID: "mdt_1", Coupon: "WELCOME10"})
	if err != nil || s.CouponID != "cpn_1" || *s.CouponPeriodsLeft != 2 {
		t.Fatalf("%+v %v", s, err)
	}
	if s, err = c.Subscriptions.Update(ctx, "sub_1", &SubscriptionUpdateParams{RemoveCoupon: true}); err != nil || s.CouponID != "" || s.CouponPeriodsLeft != nil {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err = c.Subscriptions.Update(ctx, "sub_1", &SubscriptionUpdateParams{Coupon: "cpn_2", Metadata: map[string]string{"k": "v"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Subscriptions.Update(ctx, "sub_1", &SubscriptionUpdateParams{Coupon: "cpn_2", RemoveCoupon: true}); err == nil {
		t.Fatal("both Coupon and RemoveCoupon were sent")
	}
	r := f.reqs()
	for i, want := range []struct{ method, path, query, body string }{
		{"POST", "/v1/coupons", "", `{"code":"welcome10","name":"Welcome","percent_off":1000,"duration":"repeating","duration_periods":2}`},
		{"GET", "/v1/coupons", "active=true", ""},
		{"GET", "/v1/coupons", "active=true&starting_after=cpn_1", ""},
		{"PATCH", "/v1/coupons/cpn_2", "", `{"active":false}`},
		{"POST", "/v1/subscriptions", "", `{"customer_id":"cus_1","plan_id":"plan_1","mandate_id":"mdt_1","coupon":"WELCOME10"}`},
		{"PATCH", "/v1/subscriptions/sub_1", "", `{"coupon":null}`},
		{"PATCH", "/v1/subscriptions/sub_1", "", `{"metadata":{"k":"v"},"coupon":"cpn_2"}`},
	} {
		if len(r) <= i || r[i].Method != want.method || r[i].Path != want.path || r[i].Query != want.query || r[i].Body != want.body {
			t.Fatalf("request %d: %+v, want %+v", i, r, want)
		}
	}
	if len(r) != 7 {
		t.Fatalf("%d requests", len(r))
	}
}

func TestSubscriptionMetrics(t *testing.T) {
	metrics := `{"object":"subscription_metrics","currency":"INR","timezone":"Asia/Kolkata","interval":"week","from":"2026-11-30T18:30:00Z","to":"2026-12-07T18:30:00Z",
"current":{"mrr":250000,"arr":3000000,"subscriptions":3,"customers":2,"arpu":125000},
"periods":[{"start":"2026-11-30T18:30:00Z","end":"2026-12-07T18:30:00Z","mrr_start":0,"mrr_end":250000,"new":300000,"expansion":10000,"reactivation":5000,"contraction":-15000,"churn":-50000,"net_new":250000,
"subscriptions_start":0,"subscriptions_end":3,"new_subscriptions":4,"churned_subscriptions":1,"subscription_churn_rate":null,"revenue_churn_rate":null},
{"start":"2026-12-07T18:30:00Z","end":"2026-12-14T18:30:00Z","mrr_start":250000,"mrr_end":200000,"new":0,"expansion":0,"reactivation":0,"contraction":0,"churn":-50000,"net_new":-50000,
"subscriptions_start":3,"subscriptions_end":2,"new_subscriptions":0,"churned_subscriptions":1,"subscription_churn_rate":0.3333,"revenue_churn_rate":0.2}]}`
	movement := func(id, kind string, delta int64) string {
		return fmt.Sprintf(`{"id":%q,"object":"mrr_movement","subscription_id":"sub_1","customer_id":"cus_1","plan_id":"plan_1","currency":"INR","kind":%q,"mrr_delta":%d,"mrr_after":0,"subscriber_delta":-1,"status":"cancelled","occurred_at":"2026-12-08T10:00:00Z","livemode":false}`, id, kind, delta)
	}
	f := newFake(t, fakeResponse{status: 200, body: metrics},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + movement("mrrm_2", "churn", -50000) + `],"has_more":true,"next_cursor":"mrrm_2"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + movement("mrrm_1", "churn", -50000) + `],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	m, err := c.Admin.Analytics.SubscriptionMetrics(ctx, &SubscriptionMetricsParams{Interval: "week", Currency: "INR", From: &from, To: &to})
	if err != nil || m.Object != "subscription_metrics" || m.Timezone != "Asia/Kolkata" || m.Current.ARR != 3000000 || m.Current.ARPU != 125000 || len(m.Periods) != 2 {
		t.Fatalf("%+v %v", m, err)
	}
	p0, p1 := m.Periods[0], m.Periods[1]
	if p0.Contraction != -15000 || p0.Churn != -50000 || p0.NetNew != 250000 || p0.SubscriptionChurnRate != nil || p0.RevenueChurnRate != nil {
		t.Fatalf("%+v", p0)
	}
	if p1.SubscriptionChurnRate == nil || *p1.SubscriptionChurnRate != 0.3333 || *p1.RevenueChurnRate != 0.2 || p1.MRREnd != 200000 || !p1.Start.Equal(m.Periods[0].End) {
		t.Fatalf("%+v", p1)
	}
	all, err := c.Admin.Analytics.IterMRRMovements(ctx, &MRRMovementListParams{ListParams: ListParams{Limit: 1}, Kind: MRRMovementChurn, Currency: "INR", SubscriptionID: "sub_1"}).All()
	if err != nil || len(all) != 2 || all[0].ID != "mrrm_2" || all[0].Kind != MRRMovementChurn || all[0].MRRDelta != -50000 || all[0].SubscriberDelta != -1 || all[1].ID != "mrrm_1" {
		t.Fatalf("%+v %v", all, err)
	}
	page, err := c.Admin.Analytics.ListMRRMovements(ctx, &MRRMovementListParams{From: &from, To: &to})
	if err != nil || len(page.Data) != 0 || page.HasMore {
		t.Fatalf("%+v %v", page, err)
	}
	r := f.reqs()
	for i, want := range []struct{ path, query string }{
		{"/v1/admin/analytics/subscriptions", "currency=INR&from=2026-12-01T00%3A00%3A00.000Z&interval=week&to=2026-12-10T00%3A00%3A00.000Z"},
		{"/v1/admin/analytics/subscriptions/movements", "currency=INR&kind=churn&limit=1&subscription_id=sub_1"},
		{"/v1/admin/analytics/subscriptions/movements", "currency=INR&kind=churn&limit=1&starting_after=mrrm_2&subscription_id=sub_1"},
		{"/v1/admin/analytics/subscriptions/movements", "from=2026-12-01T00%3A00%3A00.000Z&to=2026-12-10T00%3A00%3A00.000Z"},
	} {
		if len(r) <= i || r[i].Method != "GET" || r[i].Path != want.path || r[i].Query != want.query || r[i].Body != "" {
			t.Fatalf("request %d: %+v, want %+v", i, r[i], want)
		}
	}
	if len(r) != 4 {
		t.Fatalf("%d requests", len(r))
	}
}

func TestBusinessAnalytics(t *testing.T) {
	kpis := `"payments":10,"succeeded":8,"failed":2,"success_rate":0.8,"gross_volume":800000,"average_order_value":100000,"refunds":1,"refunded_amount":50000,"refund_rate":0.0625,
"disputes":1,"disputed_amount":100000,"disputes_lost_amount":100000,"dispute_rate":0.125,"net_volume":650000,"fees_reported":16000,"estimated_fees":18000,"customers":5`
	revenue := `{"object":"analytics_revenue","currency":"INR","timezone":"Asia/Kolkata","interval":"week","from":"2026-11-30T18:30:00.000Z","to":"2026-12-07T18:30:00.000Z",
"current":{` + kpis + `},"previous":{` + kpis + `},
"change":{"gross_volume":null,"net_volume":0.25,"succeeded":null,"average_order_value":null,"customers":null,"success_rate":0.8,"refund_rate":0.0625,"dispute_rate":0.125},
"periods":[{"start":"2026-11-30T18:30:00.000Z","end":"2026-12-07T18:30:00.000Z","payments":10,"succeeded":8,"success_rate":0.8,"gross_volume":800000,"refunded_amount":50000,"disputes_lost_amount":100000,"net_volume":650000,"average_order_value":100000}],
"label":"PayMesh records"}`
	row := func(key, extra string) string {
		return fmt.Sprintf(`{"key":%q%s,"payments":4,"succeeded":3,"failed":1,"success_rate":0.75,"gross_volume":300000,"failed_amount":100000,"average_order_value":100000,"payment_share":0.4,"volume_share":0.5}`, key, extra)
	}
	breakdown := `{"object":"analytics_breakdown","dimension":"connection","currency":"INR","timezone":"Asia/Kolkata","from":"2026-11-10T00:00:00.000Z","to":"2026-12-10T00:00:00.000Z",
"rows":[` + row("conn_1", `,"label":"Razorpay live","provider":"razorpay"`) + `],"other":` + row("", "") + `,"label":"PayMesh records"}`
	customers := `{"object":"analytics_customers","currency":"INR","timezone":"Asia/Kolkata","from":"2026-11-10T00:00:00.000Z","to":"2026-12-10T00:00:00.000Z",
"paying_customers":3,"new_customers":2,"returning_customers":1,"repeat_customers":1,"repeat_rate":0.3333,"customers_created":4,"revenue_per_customer":150000,"payments_per_customer":1.5,
"average_lifetime_value":200000,"guest_payments":2,"guest_volume":40000,"customer_volume":450000,
"top_customers":[{"customer_id":"cus_1","reference":"USR-1","payments":2,"gross_volume":300000,"lifetime_value":400000,"first_paid_at":"2026-10-01T00:00:00.000Z","last_paid_at":"2026-12-09T00:00:00.000Z"},
{"customer_id":"cus_2","payments":1,"gross_volume":100000,"lifetime_value":100000,"first_paid_at":"2026-12-01T00:00:00.000Z","last_paid_at":"2026-12-01T00:00:00.000Z"}],"label":"PayMesh records"}`
	funnel := `{"object":"analytics_funnel","from":"2026-11-10T00:00:00.000Z","to":"2026-12-10T00:00:00.000Z",
"checkout":[{"step":"created","count":10,"rate":1},{"step":"payment_started","count":6,"rate":0.6},{"step":"completed","count":5,"rate":0.5}],"checkout_closed":3,
"payments":[{"step":"created","count":20,"rate":1},{"step":"reached_provider","count":18,"rate":0.9},{"step":"succeeded","count":15,"rate":0.75}],
"failed":2,"abandoned":1,"pending":0,"recovered_by_retry":2,
"payment_links":[{"step":"created","count":4,"rate":1},{"step":"paid","count":2,"rate":0.5},{"step":"completed","count":1,"rate":0.25}],"label":"PayMesh records"}`
	f := newFake(t, fakeResponse{status: 200, body: revenue},
		fakeResponse{status: 200, body: breakdown},
		fakeResponse{status: 200, body: `{"object":"analytics_breakdown","dimension":"method","currency":"INR","timezone":"Asia/Kolkata","from":"2026-11-10T00:00:00.000Z","to":"2026-12-10T00:00:00.000Z","rows":[` + row("upi", "") + `],"label":"x"}`},
		fakeResponse{status: 200, body: customers},
		fakeResponse{status: 200, body: funnel})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)

	rv, err := c.Admin.Analytics.Revenue(ctx, &AnalyticsRevenueParams{Interval: "week", Currency: "INR", From: &from, To: &to})
	if err != nil || rv.Object != "analytics_revenue" || rv.Current.NetVolume != 650000 || rv.Previous.EstimatedFees != 18000 || rv.Label != "PayMesh records" || len(rv.Periods) != 1 {
		t.Fatalf("%+v %v", rv, err)
	}
	if ch := rv.Change; ch.GrossVolume != nil || ch.NetVolume == nil || *ch.NetVolume != 0.25 || ch.Customers != nil || ch.SuccessRate != 0.8 {
		t.Fatalf("%+v", ch)
	}
	if p := rv.Periods[0]; p.DisputesLostAmount != 100000 || !p.End.Equal(rv.To) {
		t.Fatalf("%+v", p)
	}

	b, err := c.Admin.Analytics.Breakdown(ctx, &AnalyticsBreakdownParams{Dimension: BreakdownConnection, Currency: "INR", Limit: 1})
	if err != nil || b.Dimension != BreakdownConnection || len(b.Rows) != 1 || b.Rows[0].Label != "Razorpay live" || b.Rows[0].Provider != "razorpay" || b.Other == nil || b.Other.Key != "" || b.Other.PaymentShare != 0.4 {
		t.Fatalf("%+v %v", b, err)
	}
	m, err := c.Admin.Analytics.Breakdown(ctx, &AnalyticsBreakdownParams{Dimension: BreakdownMethod})
	if err != nil || m.Other != nil || m.Rows[0].Label != "" || m.Rows[0].Provider != "" {
		t.Fatalf("%+v %v", m, err)
	}

	cu, err := c.Admin.Analytics.Customers(ctx, &AnalyticsCustomersParams{Currency: "INR", Limit: 2, From: &from})
	if err != nil || cu.PayingCustomers != 3 || cu.PaymentsPerCustomer != 1.5 || len(cu.TopCustomers) != 2 || cu.TopCustomers[0].Reference != "USR-1" || cu.TopCustomers[1].Reference != "" || cu.TopCustomers[0].LifetimeValue != 400000 {
		t.Fatalf("%+v %v", cu, err)
	}

	fn, err := c.Admin.Analytics.Funnel(ctx, &AnalyticsFunnelParams{From: &from, To: &to})
	if err != nil || len(fn.Payments) != 3 || fn.Payments[2].Step != "succeeded" || fn.Payments[2].Rate != 0.75 || fn.RecoveredByRetry != 2 || fn.CheckoutClosed != 3 || len(fn.PaymentLinks) != 3 {
		t.Fatalf("%+v %v", fn, err)
	}

	r := f.reqs()
	for i, want := range []struct{ path, query string }{
		{"/v1/admin/analytics/revenue", "currency=INR&from=2026-12-01T00%3A00%3A00.000Z&interval=week&to=2026-12-08T00%3A00%3A00.000Z"},
		{"/v1/admin/analytics/breakdown", "currency=INR&dimension=connection&limit=1"},
		{"/v1/admin/analytics/breakdown", "dimension=method"},
		{"/v1/admin/analytics/customers", "currency=INR&from=2026-12-01T00%3A00%3A00.000Z&limit=2"},
		{"/v1/admin/analytics/funnel", "from=2026-12-01T00%3A00%3A00.000Z&to=2026-12-08T00%3A00%3A00.000Z"},
	} {
		if len(r) <= i || r[i].Method != "GET" || r[i].Path != want.path || r[i].Query != want.query || r[i].Body != "" {
			t.Fatalf("request %d: %+v, want %+v", i, r[i], want)
		}
	}
	if len(r) != 5 {
		t.Fatalf("%d requests", len(r))
	}
}

func TestPaymentLinkFeatures(t *testing.T) {
	link := `{"id":"plink_1","object":"payment_link","url":"https://pay.example/pay/x","amount":100000,"currency":"INR","status":"active","active":true,"max_uses":null,"uses":1,"use_count":1,"customer_notify":{"email":"a***@example.com"},"expires_at":"2027-01-10T00:00:00.000Z","emailed_at":null,"metadata":{},"livemode":true,"created_at":"2026-12-10T00:00:00.000Z","reference":"INV-42","accept_partial":true,"min_partial_amount":10000,"amount_paid":40000,"amount_due":60000,"reminder_days":[3,7],"remind_before_expiry":true,"next_reminder_at":"2026-12-13T00:00:00.000Z","reminders_sent":0}`
	f := newFake(t, fakeResponse{status: 201, body: link},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + link + `],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: link},
		fakeResponse{status: 200, body: link},
		fakeResponse{status: 200, body: link})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	exp := time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC)
	l, err := c.PaymentLinks.Create(ctx, &PaymentLinkCreateParams{Amount: 100000, Currency: "INR", ExpiresAt: &exp,
		CustomerNotify: map[string]string{"email": "a@example.com"}, Reference: "INV-42", AcceptPartial: true, MinPartialAmount: 10000,
		ReminderDays: []int{3, 7}, RemindBeforeExpiry: true})
	if err != nil || l.Reference != "INV-42" || !l.AcceptPartial || *l.MinPartialAmount != 10000 || l.AmountPaid != 40000 ||
		*l.AmountDue != 60000 || len(l.ReminderDays) != 2 || !l.RemindBeforeExpiry || l.NextReminderAt == nil || l.RemindersSent != 0 {
		t.Fatalf("%+v %v", l, err)
	}
	gte := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if _, err := c.PaymentLinks.List(ctx, &PaymentLinkListParams{Status: "active", Reference: "INV-42", AcceptPartial: Bool(true),
		Created: &TimeRange{Gte: &gte}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PaymentLinks.Update(ctx, "plink_1", &PaymentLinkUpdateParams{Description: String("Rent"), MaxUses: Int(5),
		Reference: String("INV-43"), ReminderDays: []int{5}, RemindBeforeExpiry: Bool(false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PaymentLinks.Update(ctx, "plink_1", &PaymentLinkUpdateParams{ClearExpiresAt: true, ClearMaxUses: true,
		ClearCustomerNotify: true, ClearReference: true, ClearMinPartialAmount: true, ClearReminderDays: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PaymentLinks.Update(ctx, "plink_1", &PaymentLinkUpdateParams{Reference: String("x"), ClearReference: true}); err == nil {
		t.Fatal("both Reference and ClearReference were sent")
	}
	if _, err := c.PaymentLinks.Activate(ctx, "plink_1"); err != nil {
		t.Fatal(err)
	}
	r := f.reqs()
	for i, want := range []struct{ method, path, query, body string }{
		{"POST", "/v1/payment_links", "", `{"amount":100000,"currency":"INR","expires_at":"2027-01-10T00:00:00Z","customer_notify":{"email":"a@example.com"},"reference":"INV-42","accept_partial":true,"min_partial_amount":10000,"reminder_days":[3,7],"remind_before_expiry":true}`},
		{"GET", "/v1/payment_links", "accept_partial=true&created%5Bgte%5D=2026-12-01T00%3A00%3A00.000Z&reference=INV-42&status=active", ""},
		{"PATCH", "/v1/payment_links/plink_1", "", `{"description":"Rent","max_uses":5,"reference":"INV-43","reminder_days":[5],"remind_before_expiry":false}`},
		{"PATCH", "/v1/payment_links/plink_1", "", `{"customer_notify":null,"expires_at":null,"max_uses":null,"min_partial_amount":null,"reference":null,"reminder_days":null}`},
		{"POST", "/v1/payment_links/plink_1/activate", "", `{}`},
	} {
		if len(r) <= i || r[i].Method != want.method || r[i].Path != want.path || r[i].Query != want.query || r[i].Body != want.body {
			t.Fatalf("request %d: %+v, want %+v", i, r, want)
		}
	}
	if len(r) != 5 {
		t.Fatalf("%d requests", len(r))
	}
}

func TestDisputeDefenseReasons(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: `{"id":"dsp_1","object":"dispute","status":"needs_response","evidence":{"file_ids":["file_1"],"evidence":{},"defense_reason":"SupplyDefenseMaterial","document_types":{"file_1":"GoodsOrServicesProvided"}},"answer":{"evidence":true,"accept":true,"file_types":[],"one_file_per_type":false,"file_required":true,"max_text":0,"max_file_bytes":2000000,"defense_reasons":true,"no_text":true,"content_types":["application/pdf","image/jpeg","image/tiff"]}}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[{"object":"defense_reason","code":"SupplyDefenseMaterial","satisfied":false,"documents":[{"code":"GoodsOrServicesProvided","requirement":"required","available":true},{"code":"DefenseMaterial","requirement":"one_or_more"},{"code":"Other","requirement":"optional"}]},{"object":"defense_reason","code":"WithdrawalOfTheDispute","satisfied":true,"documents":[]}],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: `{"id":"dsp_1","object":"dispute"}`},
		fakeResponse{status: 200, body: `{"id":"dsp_1","object":"dispute"}`},
		fakeResponse{status: 200, body: `{"id":"rr_1","object":"reconciliation_run","origin":"provider_report"}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	d, err := c.Disputes.Retrieve(ctx, "dsp_1")
	if err != nil || !d.Answer.DefenseReasons || !d.Answer.NoText || len(d.Answer.ContentTypes) != 3 ||
		d.Evidence.DefenseReason != "SupplyDefenseMaterial" || d.Evidence.DocumentTypes["file_1"] != "GoodsOrServicesProvided" {
		t.Fatalf("%+v %v", d, err)
	}
	page, err := c.Disputes.ListDefenseReasons(ctx, "dsp_1")
	if err != nil || len(page.Data) != 2 || page.Data[0].Code != "SupplyDefenseMaterial" || page.Data[0].Satisfied ||
		page.Data[0].Documents[0].Requirement != DocumentRequired || !page.Data[0].Documents[0].Available ||
		page.Data[0].Documents[1].Requirement != DocumentOneOrMore || page.Data[0].Documents[1].Available || !page.Data[1].Satisfied {
		t.Fatalf("%+v %v", page, err)
	}
	if _, err = c.Disputes.SubmitEvidence(ctx, "dsp_1", &DisputeEvidenceParams{FileIDs: []string{"file_1"}, DefenseReason: String("SupplyDefenseMaterial"), DocumentTypes: map[string]string{"file_1": "DefenseMaterial"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Disputes.SubmitEvidence(ctx, "dsp_1", &DisputeEvidenceParams{DefenseReason: String("")}); err != nil {
		t.Fatal(err)
	}
	run, err := c.Admin.Reconciliation.RetrieveRun(ctx, "rr_1")
	if err != nil || run.Origin != ReconciliationOriginProviderReport {
		t.Fatalf("%+v %v", run, err)
	}
	r := f.reqs()
	for i, want := range []struct{ method, path, body string }{
		{"GET", "/v1/disputes/dsp_1", ""},
		{"GET", "/v1/disputes/dsp_1/defense_reasons", ""},
		{"POST", "/v1/disputes/dsp_1/evidence", `{"file_ids":["file_1"],"defense_reason":"SupplyDefenseMaterial","document_types":{"file_1":"DefenseMaterial"}}`},
		{"POST", "/v1/disputes/dsp_1/evidence", `{"defense_reason":""}`},
		{"GET", "/v1/admin/reconciliation/runs/rr_1", ""},
	} {
		if r[i].Method != want.method || r[i].Path != want.path || r[i].Body != want.body {
			t.Fatalf("request %d: %+v, want %+v", i, r[i], want)
		}
	}
}

func TestIteratorStopsOnError(t *testing.T) {
	f := newFake(t, fakeResponse{status: 401, body: errBody("authentication_error", "authentication_failed")})
	c, _ := testClient(f.URL)
	it := c.Refunds.Iter(context.Background(), nil)
	if it.Next() {
		t.Fatal("expected no items")
	}
	if !errors.Is(it.Err(), ErrAuthentication) {
		t.Fatal(it.Err())
	}
}

func TestUnknownEnumAndShorthandMethod(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: `{"id":"pay_9","object":"payment","status":"teleported","payment_method":"upi","created_at":"2026-11-29T07:00:00.000Z","updated_at":"2026-11-29T07:00:00.000Z"}`})
	c, _ := testClient(f.URL)
	p, err := c.Payments.Retrieve(context.Background(), "pay_9", nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != PaymentStatus("teleported") || p.PaymentMethod.Type != MethodUPI {
		t.Fatalf("%+v", p)
	}
}

func TestRoutesAndBodies(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: `{"id":"x","object":"x","has_more":false}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	calls := []struct {
		fn     func() error
		method string
		path   string
		body   string
	}{
		{func() error {
			_, e := c.Payments.Capture(ctx, "pay_1", &PaymentCaptureParams{Amount: Int64(100)})
			return e
		}, "POST", "/v1/payments/pay_1/capture", `{"amount":100}`},
		{func() error { _, e := c.Payments.Sync(ctx, "pay_1"); return e }, "POST", "/v1/payments/pay_1/sync", `{}`},
		{func() error {
			_, e := c.Payments.Review(ctx, "pay_1", &PaymentReviewParams{Decision: ReviewApprove})
			return e
		}, "POST", "/v1/payments/pay_1/review", `{"decision":"approve"}`},
		{func() error { _, e := c.Payments.Timeline(ctx, "pay_1"); return e }, "GET", "/v1/payments/pay_1/timeline", ``},
		{func() error { _, e := c.Checkout.Sessions.Expire(ctx, "cs_1"); return e }, "POST", "/v1/checkout/sessions/cs_1/expire", `{}`},
		{func() error {
			_, e := c.Refunds.Create(ctx, &RefundCreateParams{PaymentID: "pay_1", Amount: Int64(50000), Params: Params{Extra: map[string]any{"future": true}}})
			return e
		}, "POST", "/v1/refunds", `{"amount":50000,"future":true,"payment_id":"pay_1"}`},
		{func() error { _, e := c.Customers.Update(ctx, "cus_1", &CustomerParams{Name: "A"}); return e }, "PATCH", "/v1/customers/cus_1", `{"name":"A"}`},
		{func() error { _, e := c.Customers.Delete(ctx, "cus_1"); return e }, "DELETE", "/v1/customers/cus_1", ``},
		{func() error { return c.Customers.DeletePaymentMethod(ctx, "cus_1", "pmt_1") }, "DELETE", "/v1/customers/cus_1/payment_methods/pmt_1", ``},
		{func() error { _, e := c.PaymentLinks.Deactivate(ctx, "pl_1"); return e }, "POST", "/v1/payment_links/pl_1/deactivate", `{}`},
		{func() error {
			_, e := c.Mandates.CreateExecution(ctx, "mdt_1", &MandateExecutionParams{Amount: 100, OrderID: "o1"})
			return e
		}, "POST", "/v1/mandates/mdt_1/executions", `{"amount":100,"order_id":"o1"}`},
		{func() error { _, e := c.Mandates.Revoke(ctx, "mdt_1"); return e }, "POST", "/v1/mandates/mdt_1/revoke", `{}`},
		{func() error {
			_, e := c.Subscriptions.Create(ctx, &SubscriptionCreateParams{CustomerID: "cus_1", PlanID: "plan_1", MandateID: "mdt_1"})
			return e
		}, "POST", "/v1/subscriptions", `{"customer_id":"cus_1","plan_id":"plan_1","mandate_id":"mdt_1"}`},
		{func() error { _, e := c.Subscriptions.Cancel(ctx, "sub_1", nil); return e }, "POST", "/v1/subscriptions/sub_1/cancel", `{}`},
		{func() error { _, e := c.Subscriptions.RetryCharge(ctx, "sub_1", "sch_1"); return e }, "POST", "/v1/subscriptions/sub_1/charges/sch_1/retry", `{}`},
		{func() error { _, e := c.Invoices.Create(ctx, "pay_1", nil); return e }, "POST", "/v1/payments/pay_1/invoice", `{}`},
		{func() error {
			_, e := c.Invoices.Create(ctx, "pay_1", &InvoiceCreateParams{Buyer: &InvoiceParty{Name: "Asha"}, PlaceOfSupply: "KA"})
			return e
		}, "POST", "/v1/payments/pay_1/invoice", `{"buyer":{"name":"Asha"},"place_of_supply":"KA"}`},
		{func() error { _, e := c.Invoices.Retrieve(ctx, "inv_1", nil); return e }, "GET", "/v1/invoices/inv_1", ``},
		{func() error {
			_, e := c.Invoices.CreateCreditNote(ctx, "inv_1", &CreditNoteCreateParams{Amount: 500, Reason: "Discount"})
			return e
		}, "POST", "/v1/invoices/inv_1/credit_notes", `{"amount":500,"reason":"Discount"}`},
		{func() error {
			_, e := c.Customers.Update(ctx, "cus_1", &CustomerParams{TaxID: "29ABCDE1234F1Z5", Address: &Address{State: "KA", Country: "IN"}})
			return e
		}, "PATCH", "/v1/customers/cus_1", `{"tax_id":"29ABCDE1234F1Z5","address":{"state":"KA","country":"IN"}}`},
		{func() error { _, e := c.Disputes.Accept(ctx, "dp_1"); return e }, "POST", "/v1/disputes/dp_1/accept", `{}`},
		{func() error { _, e := c.Disputes.RecordAccepted(ctx, "dp_1"); return e }, "POST", "/v1/disputes/dp_1/accept", `{"handled_externally":true}`},
		{func() error {
			_, e := c.Disputes.SubmitEvidence(ctx, "dp_1", &DisputeEvidenceParams{FileIDs: []string{"file_1"}, FileTypes: map[string]string{"file_1": "receipt"}, Explanation: "x"})
			return e
		}, "POST", "/v1/disputes/dp_1/evidence", `{"file_ids":["file_1"],"file_types":{"file_1":"receipt"},"explanation":"x"}`},
		{func() error { _, e := c.Events.Retrieve(ctx, "evt_1"); return e }, "GET", "/v1/events/evt_1", ``},
		{func() error {
			_, e := c.Admin.RoutingPolicies.Simulate(ctx, &RoutingSimulateParams{Payment: RoutingSimulatePayment{Amount: 1, Currency: "INR"}})
			return e
		}, "POST", "/v1/admin/routing/simulate", `{"payment":{"amount":1,"currency":"INR"}}`},
		{func() error {
			_, e := c.Admin.RoutingPolicies.Rollback(ctx, "rtp_1", &RoutingRollbackParams{Version: 3})
			return e
		}, "POST", "/v1/admin/routing_policies/rtp_1/rollback", `{"version":3}`},
		{func() error {
			_, e := c.Admin.Connections.OverrideHealth(ctx, "conn_1", &HealthOverrideParams{Method: "upi", State: "forced_open"})
			return e
		}, "POST", "/v1/admin/connections/conn_1/health/override", `{"method":"upi","state":"forced_open"}`},
		{func() error { return c.Admin.WebhookEndpoints.Delete(ctx, "we_1") }, "DELETE", "/v1/admin/webhook_endpoints/we_1", ``},
		{func() error { _, e := c.PaymentLinks.Send(ctx, "plink_1"); return e }, "POST", "/v1/payment_links/plink_1/send", `{}`},
		{func() error { _, e := c.Admin.Alerts.List(ctx, &AlertListParams{Status: "open"}); return e }, "GET", "/v1/admin/alerts", ``},
		{func() error {
			_, e := c.Admin.AlertChannels.Create(ctx, &AlertChannelCreateParams{Type: "email", Name: "Ops", Email: "ops@example.com"})
			return e
		}, "POST", "/v1/admin/alert_channels", `{"type":"email","name":"Ops","email":"ops@example.com"}`},
		{func() error {
			_, e := c.Admin.AlertChannels.Update(ctx, "alc_1", &AlertChannelUpdateParams{Status: "paused"})
			return e
		}, "PATCH", "/v1/admin/alert_channels/alc_1", `{"status":"paused"}`},
		{func() error { _, e := c.Admin.Connections.Verification(ctx, "conn_1"); return e }, "GET", "/v1/admin/connections/conn_1/verification", ``},
		{func() error {
			_, e := c.Admin.Connections.TestPayment(ctx, "conn_1", &ConnectionTestPaymentParams{Amount: 100, Currency: "INR"})
			return e
		}, "POST", "/v1/admin/connections/conn_1/test_payment", `{"amount":100,"currency":"INR"}`},
		{func() error { _, e := c.Admin.AlertChannels.Test(ctx, "alc_1"); return e }, "POST", "/v1/admin/alert_channels/alc_1/test", `{}`},
		{func() error {
			_, e := c.Admin.MessageEndpoints.Create(ctx, &MessageEndpointCreateParams{URL: "https://hooks.example.com/sms", Channel: "sms", Kinds: []string{MessageKindPaymentLink, MessageKindReceipt}})
			return e
		}, "POST", "/v1/admin/message_endpoints", `{"url":"https://hooks.example.com/sms","channel":"sms","kinds":["payment_link","receipt"]}`},
		{func() error { _, e := c.Admin.MessageEndpoints.List(ctx); return e }, "GET", "/v1/admin/message_endpoints", ``},
		{func() error {
			_, e := c.Admin.MessageEndpoints.Update(ctx, "mep_1", &MessageEndpointUpdateParams{Status: "paused"})
			return e
		}, "PATCH", "/v1/admin/message_endpoints/mep_1", `{"status":"paused"}`},
		{func() error { _, e := c.Admin.MessageEndpoints.Delete(ctx, "mep_1"); return e }, "DELETE", "/v1/admin/message_endpoints/mep_1", ``},
		{func() error {
			_, e := c.Admin.MessageEndpoints.Test(ctx, "mep_1", &MessageEndpointTestParams{To: "+919800000000"})
			return e
		}, "POST", "/v1/admin/message_endpoints/mep_1/test", `{"to":"+919800000000"}`},
		{func() error {
			_, e := c.Admin.CustomerMessages.List(ctx, &CustomerMessageListParams{Status: "failed", ObjectID: "plink_1"})
			return e
		}, "GET", "/v1/admin/customer_messages", ``},
		{func() error {
			_, e := c.Admin.Events.Redeliver(ctx, "evt_1", &EventRedeliverParams{EndpointID: "we_1"})
			return e
		}, "POST", "/v1/admin/events/evt_1/redeliver", `{"endpoint_id":"we_1"}`},
		{func() error { _, e := c.Admin.APIKeys.Roll(ctx, "key_1", nil); return e }, "POST", "/v1/admin/api_keys/key_1/roll", `{}`},
		{func() error {
			limit, name := int64(5000), "Support"
			_, e := c.Admin.APIKeys.Update(ctx, "key_1", &APIKeyUpdateParams{Name: &name, DailyRefundLimit: &limit, IPAllowlist: &[]string{}})
			return e
		}, "PATCH", "/v1/admin/api_keys/key_1", `{"name":"Support","daily_refund_limit":5000,"ip_allowlist":[]}`},
		{func() error {
			limit := int64(5000)
			_, e := c.Admin.APIKeys.Update(ctx, "key_1", &APIKeyUpdateParams{DailyRefundLimit: &limit, RemoveDailyRefundLimit: true})
			return e
		}, "PATCH", "/v1/admin/api_keys/key_1", `{"daily_refund_limit":null}`},
		{func() error {
			_, e := c.Admin.Reconciliation.ListItems(ctx, "rr_1", &ReconciliationItemListParams{Outcome: "amount_mismatch"})
			return e
		}, "GET", "/v1/admin/reconciliation/runs/rr_1/items", ``},
		{func() error {
			_, e := c.Admin.Reconciliation.CheckSettlementBank(ctx, "stl_1", &SettlementBankCheckParams{Status: "received"})
			return e
		}, "POST", "/v1/admin/settlements/stl_1/bank_check", `{"status":"received"}`},
		{func() error {
			_, e := c.Admin.Reconciliation.ListSettlementTransactions(ctx, "stl_1", nil)
			return e
		}, "GET", "/v1/admin/settlements/stl_1/transactions", ``},
		{func() error { _, e := c.Admin.Analytics.Overview(ctx); return e }, "GET", "/v1/admin/analytics/overview", ``},
		{func() error { _, e := c.Admin.Analytics.SubscriptionMetrics(ctx, nil); return e }, "GET", "/v1/admin/analytics/subscriptions", ``},
		{func() error { _, e := c.Admin.Analytics.ListMRRMovements(ctx, nil); return e }, "GET", "/v1/admin/analytics/subscriptions/movements", ``},
		{func() error { _, e := c.Admin.Analytics.Revenue(ctx, nil); return e }, "GET", "/v1/admin/analytics/revenue", ``},
		{func() error { _, e := c.Admin.Analytics.Breakdown(ctx, nil); return e }, "GET", "/v1/admin/analytics/breakdown", ``},
		{func() error { _, e := c.Admin.Analytics.Customers(ctx, nil); return e }, "GET", "/v1/admin/analytics/customers", ``},
		{func() error { _, e := c.Admin.Analytics.Funnel(ctx, nil); return e }, "GET", "/v1/admin/analytics/funnel", ``},
		{func() error { _, e := c.Payments.Retrieve(ctx, "pay/../x", nil); return e }, "GET", "/v1/payments/pay%2F..%2Fx", ``},
	}
	for i, tc := range calls {
		if err := tc.fn(); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		r := f.reqs()[i]
		path := r.Path
		if strings.Contains(tc.path, "%2F") {
			path = strings.ReplaceAll(tc.path, "%2F", "/") // server decodes
			if r.Path != path {
				t.Fatalf("call %d path %s", i, r.Path)
			}
		} else if r.Method != tc.method || r.Path != tc.path {
			t.Fatalf("call %d: got %s %s want %s %s", i, r.Method, r.Path, tc.method, tc.path)
		}
		if r.Body != tc.body {
			t.Fatalf("call %d body %q want %q", i, r.Body, tc.body)
		}
		mutating := tc.method != "GET"
		if mutating != (r.Header.Get("Idempotency-Key") != "") {
			t.Fatalf("call %d idempotency header presence wrong", i)
		}
	}
}

func TestBaseURLNormalisation(t *testing.T) {
	for in, want := range map[string]string{
		"http://h:8080":       "http://h:8080",
		"http://h:8080/":      "http://h:8080",
		"http://h:8080/v1":    "http://h:8080",
		"http://h:8080/v1/":   "http://h:8080",
		"https://x.com/pm/":   "https://x.com/pm",
		"https://x.com/pm/v1": "https://x.com/pm",
	} {
		if got := normalizeBaseURL(in); got != want {
			t.Errorf("%s -> %s want %s", in, got, want)
		}
	}
}

func TestUUID(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		u := newUUID()
		if !uuidV4.MatchString(u) || seen[u] {
			t.Fatalf("bad uuid %s", u)
		}
		seen[u] = true
	}
}

func TestContextCancelStopsRetries(t *testing.T) {
	f := newFake(t, fakeResponse{status: 503, body: errBody("api_error", "service_unavailable")})
	c := NewClient("k", WithBaseURL(f.URL), WithRetryBackoff(time.Hour, time.Hour))
	c.jitter = func() float64 { return 1 }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := c.Payments.Create(ctx, createParams())
	if !errors.Is(err, ErrAPI) || len(f.reqs()) != 1 {
		t.Fatalf("err %v attempts %d", err, len(f.reqs()))
	}
}

func TestPaymentLinkCustomerChoice(t *testing.T) {
	link := `{"id":"plink_2","object":"payment_link","url":"https://pay.example/pay/y","amount":50000,"currency":"INR","status":"active","active":true,"use_count":0,"livemode":false,"created_at":"2026-12-10T00:00:00.000Z","accept_partial":false,"amount_paid":0,"remind_before_expiry":false,"reminders_sent":0,"amount_type":"customer_choice","min_amount":10000,"max_amount":500000,"presets":[25000,50000,100000]}`
	f := newFake(t, fakeResponse{status: 201, body: link},
		fakeResponse{status: 200, body: link},
		fakeResponse{status: 200, body: link})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	l, err := c.PaymentLinks.Create(ctx, &PaymentLinkCreateParams{Amount: 50000, Currency: "INR", MaxUses: 100,
		AmountType: LinkAmountCustomerChoice, MinAmount: 10000, MaxAmount: 500000, Presets: []int64{100000, 25000, 50000}})
	if err != nil || l.AmountType != LinkAmountCustomerChoice || *l.MinAmount != 10000 || *l.MaxAmount != 500000 ||
		len(l.Presets) != 3 || l.Presets[0] != 25000 {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := c.PaymentLinks.Update(ctx, "plink_2", &PaymentLinkUpdateParams{MinAmount: Int64(20000), MaxAmount: Int64(400000),
		Presets: []int64{30000}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PaymentLinks.Update(ctx, "plink_2", &PaymentLinkUpdateParams{ClearMinAmount: true, ClearMaxAmount: true,
		ClearPresets: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PaymentLinks.Update(ctx, "plink_2", &PaymentLinkUpdateParams{Presets: []int64{1}, ClearPresets: true}); err == nil {
		t.Fatal("both Presets and ClearPresets were sent")
	}
	r := f.reqs()
	for i, want := range []struct{ method, path, body string }{
		{"POST", "/v1/payment_links", `{"amount":50000,"currency":"INR","max_uses":100,"amount_type":"customer_choice","min_amount":10000,"max_amount":500000,"presets":[100000,25000,50000]}`},
		{"PATCH", "/v1/payment_links/plink_2", `{"min_amount":20000,"max_amount":400000,"presets":[30000]}`},
		{"PATCH", "/v1/payment_links/plink_2", `{"max_amount":null,"min_amount":null,"presets":null}`},
	} {
		if len(r) <= i || r[i].Method != want.method || r[i].Path != want.path || r[i].Body != want.body {
			t.Fatalf("request %d: %+v, want %+v", i, r, want)
		}
	}
	if len(r) != 3 {
		t.Fatalf("%d requests", len(r))
	}
	var fixed PaymentLink
	if err := json.Unmarshal([]byte(`{"id":"plink_3","amount":100,"currency":"INR","amount_type":"fixed"}`), &fixed); err != nil ||
		fixed.AmountType != LinkAmountFixed || fixed.MinAmount != nil || fixed.Presets != nil {
		t.Fatalf("%+v %v", fixed, err)
	}
}

func TestCustomerPortalSessions(t *testing.T) {
	created := `{"id":"cps_1","object":"customer_portal_session","customer_id":"cus_1","url":"https://pay.example/portal/cps_1?token=tok","return_url":"https://shop.example/account","expires_at":"2026-12-10T01:00:00.000Z","revoked_at":null,"livemode":false,"created_at":"2026-12-10T00:00:00.000Z"}`
	expired := `{"id":"cps_1","object":"customer_portal_session","customer_id":"cus_1","return_url":"https://shop.example/account","expires_at":"2026-12-10T01:00:00.000Z","revoked_at":"2026-12-10T00:05:00.000Z","livemode":false,"created_at":"2026-12-10T00:00:00.000Z"}`
	f := newFake(t, fakeResponse{status: 201, body: created}, fakeResponse{status: 200, body: `{"id":"cps_2","object":"customer_portal_session","customer_id":"cus_1","expires_at":"2026-12-10T01:00:00.000Z","revoked_at":null,"livemode":false,"created_at":"2026-12-10T00:00:00.000Z"}`},
		fakeResponse{status: 200, body: expired})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	s, err := c.CustomerPortal.Sessions.Create(ctx, &CustomerPortalSessionCreateParams{Customer: "cus_1",
		ReturnURL: "https://shop.example/account", ExpiresIn: 86400})
	if err != nil || s.ID != "cps_1" || s.URL != "https://pay.example/portal/cps_1?token=tok" || s.RevokedAt != nil ||
		!s.ExpiresAt.Equal(time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := c.CustomerPortal.Sessions.Create(ctx, &CustomerPortalSessionCreateParams{Customer: "cus_1"}); err != nil {
		t.Fatal(err)
	}
	e, err := c.CustomerPortal.Sessions.Expire(ctx, "cps_1")
	if err != nil || e.URL != "" || e.RevokedAt == nil || !e.RevokedAt.Equal(time.Date(2026, 12, 10, 0, 5, 0, 0, time.UTC)) {
		t.Fatalf("%+v %v", e, err)
	}
	r := f.reqs()
	for i, want := range []struct{ method, path, body string }{
		{"POST", "/v1/customer_portal/sessions", `{"customer":"cus_1","return_url":"https://shop.example/account","expires_in":86400}`},
		{"POST", "/v1/customer_portal/sessions", `{"customer":"cus_1"}`},
		{"POST", "/v1/customer_portal/sessions/cps_1/expire", `{}`},
	} {
		if len(r) <= i || r[i].Method != want.method || r[i].Path != want.path || r[i].Body != want.body {
			t.Fatalf("request %d: %+v, want %+v", i, r, want)
		}
	}
	if r[0].Header.Get("Idempotency-Key") == "" || r[2].Header.Get("Idempotency-Key") == "" {
		t.Fatal("mutating calls need an Idempotency-Key")
	}
}

func TestCustomerDataExport(t *testing.T) {
	body := `{"id":"exp_1","object":"export","objects":["customer_data"],"format":"json","from":"1970-01-01T00:00:00.000Z","to":"2026-12-10T00:00:00.000Z","status":"queued","pii_included":true,"filters":{"customer_id":"cus_1"},"livemode":false,"created_at":"2026-12-10T00:00:00.000Z"}`
	f := newFake(t, fakeResponse{status: 201, body: body})
	c, _ := testClient(f.URL)
	e, err := c.Customers.ExportData(context.Background(), "cus_1")
	if err != nil || e.ID != "exp_1" || e.Status != ExportQueued || e.Format != ExportFormatJSON || len(e.Objects) != 1 ||
		e.Objects[0] != ExportCustomerData || !e.PIIIncluded || e.Filters == nil || e.Filters.CustomerID != "cus_1" {
		t.Fatalf("%+v %v", e, err)
	}
	r := f.reqs()
	if len(r) != 1 || r[0].Method != "POST" || r[0].Path != "/v1/customers/cus_1/data_export" || r[0].Body != `{}` ||
		r[0].Header.Get("Idempotency-Key") == "" {
		t.Fatalf("%+v", r)
	}
}

func TestPaymentMethodDetachedEvent(t *testing.T) {
	var pm PaymentMethodToken
	if err := json.Unmarshal([]byte(`{"id":"pmt_1","object":"payment_method","type":"card","customer_id":"cus_1","card":{"brand":"visa","last4":"4242"},"connection_id":"conn_1","provider_token_kind":"provider_token","portable":false,"status":"detached","livemode":true}`), &pm); err != nil {
		t.Fatal(err)
	}
	if pm.Status != PaymentMethodTokenDetached || pm.CustomerID != "cus_1" || !pm.Livemode || pm.Card.Last4 != "4242" {
		t.Fatalf("%+v", pm)
	}
}

func TestMessageEndpointsAndCustomerMessages(t *testing.T) {
	ep := `{"id":"mep_1","object":"message_endpoint","channel":"whatsapp","target":"hooks.example.com","kinds":["payment_link"],"status":"active","last_sent_at":null,"last_error":null,"last_error_at":null,"livemode":false,"created_at":"2026-12-01T00:00:00Z"`
	msg := func(id string) string {
		return `{"id":"` + id + `","object":"customer_message","endpoint_id":"mep_1","channel":"whatsapp","kind":"payment_link","object_type":"payment_link","object_id":"plink_1","to":"+91******0000","status":"failed","attempts":3,"last_error":"HTTP 500","livemode":false,"created_at":"2026-12-01T00:00:00Z","sent_at":null}`
	}
	f := newFake(t, fakeResponse{status: 201, body: ep + `,"secret":"whsec_abc"}`},
		fakeResponse{status: 200, body: `{"object":"message_endpoint_test","message_id":"msg_9","delivered":false,"error":"HTTP 500"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + msg("msg_2") + `],"has_more":true,"next_cursor":"msg_2"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + msg("msg_1") + `],"has_more":false,"next_cursor":"msg_1"}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	e, err := c.Admin.MessageEndpoints.Create(ctx, &MessageEndpointCreateParams{URL: "https://hooks.example.com/wa", Channel: "whatsapp", Kinds: []string{MessageKindPaymentLink}})
	if err != nil || e.Secret != "whsec_abc" || e.Channel != "whatsapp" || e.LastSentAt != nil || e.Kinds[0] != "payment_link" {
		t.Fatalf("%+v %v", e, err)
	}
	res, err := c.Admin.MessageEndpoints.Test(ctx, "mep_1", &MessageEndpointTestParams{To: "+919800000000"})
	if err != nil || res.Delivered || res.MessageID != "msg_9" || res.Error != "HTTP 500" {
		t.Fatalf("%+v %v", res, err)
	}
	all, err := c.Admin.CustomerMessages.Iter(ctx, &CustomerMessageListParams{Status: "failed"}).All()
	if err != nil || len(all) != 2 || all[0].ID != "msg_2" || all[1].LastError != "HTTP 500" || all[1].SentAt != nil || all[1].Attempts != 3 {
		t.Fatalf("%+v %v", all, err)
	}
	r := f.reqs()
	if r[2].Query != "status=failed" || !strings.Contains(r[3].Query, "starting_after=msg_2") || !strings.Contains(r[3].Query, "status=failed") {
		t.Fatalf("queries %q %q", r[2].Query, r[3].Query)
	}
}

// Phase 60: a customer's portal links are listed, and a link can let the customer change their details.
func TestCustomerPortalSessionsListAndDetails(t *testing.T) {
	page := `{"object":"list","data":[{"id":"cps_2","object":"customer_portal_session","customer_id":"cus_1","expires_at":"2026-12-10T01:00:00.000Z","revoked_at":null,"status":"open","allow_details_update":true,"last_used_at":"2026-12-10T00:10:00.000Z","livemode":false,"created_at":"2026-12-10T00:00:00.000Z"}],"has_more":false,"next_cursor":"cps_2"}`
	f := newFake(t, fakeResponse{status: 201, body: `{"id":"cps_2","object":"customer_portal_session","customer_id":"cus_1","expires_at":"2026-12-10T01:00:00.000Z","revoked_at":null,"allow_details_update":true,"livemode":false,"created_at":"2026-12-10T00:00:00.000Z"}`},
		fakeResponse{status: 200, body: page})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	if s, err := c.CustomerPortal.Sessions.Create(ctx, &CustomerPortalSessionCreateParams{Customer: "cus_1", AllowDetailsUpdate: true}); err != nil || !s.AllowDetailsUpdate {
		t.Fatalf("%+v %v", s, err)
	}
	l, err := c.CustomerPortal.Sessions.List(ctx, &CustomerPortalSessionListParams{Customer: "cus_1", Status: "open"})
	if err != nil || len(l.Data) != 1 || l.Data[0].Status != "open" || l.Data[0].LastUsedAt == nil {
		t.Fatalf("%+v %v", l, err)
	}
	r := f.reqs()
	if r[0].Body != `{"customer":"cus_1","allow_details_update":true}` || r[1].Method != "GET" || r[1].Path != "/v1/customer_portal/sessions" ||
		r[1].Query != "customer=cus_1&status=open" {
		t.Fatalf("%+v", r)
	}
}
