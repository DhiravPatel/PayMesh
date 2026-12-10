package adapterplugin

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

const testManifest = `code: fullfake
display_name: Full Fake
version: 1.2.3
contract: "2.9"
maturity: experimental
egress_hosts:
  test: [api.fullfake.example]
  live: []
credentials:
  - name: key_id
    label: Key ID
    secret: false
  - name: key_secret
    label: Key secret
    secret: true
  - name: webhook_secret
    label: Webhook secret
    secret: true
    webhook: true
`

// fullFake implements every interface of the contract. Each method records what it received and
// answers with a value filled from the request's seed, or with the error set for it.
type fullFake struct {
	mu    sync.Mutex
	got   map[string]any
	sent  map[string]any
	conns map[string]sdk.Connection
	creds map[string]map[string]string
	err   map[string]error
	panic map[string]bool
	r     *rand.Rand
}

func newFullFake() *fullFake {
	return &fullFake{got: map[string]any{}, sent: map[string]any{}, conns: map[string]sdk.Connection{}, creds: map[string]map[string]string{},
		err: map[string]error{}, panic: map[string]bool{}, r: rand.New(rand.NewPCG(7, 9))}
}

// answer records a call and returns a filled T (or the configured error).
func answer[T any](ctx context.Context, f *fullFake, name string, conn sdk.Connection, req any) (T, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got[name], f.conns[name] = req, conn
	seen := map[string]string{}
	for _, n := range []string{"key_id", "key_secret", "webhook_secret", "undeclared"} {
		if v, err := sdk.GetString(ctx, conn.Credentials, n); err == nil {
			seen[n] = v
		}
	}
	f.creds[name] = seen
	if f.panic[name] {
		panic("boom")
	}
	var out T
	if err := f.err[name]; err != nil {
		return out, err
	}
	v := reflect.ValueOf(&out).Elem()
	fill(v, f.r, 0)
	sanitizeSources(v) // random observation sources are not ones a plugin may claim (review31)
	f.sent[name] = out
	return out, nil
}

func (f *fullFake) last(name string) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.got[name]
}

func (f *fullFake) Code() string          { return "fullfake" }
func (f *fullFake) Info() sdk.AdapterInfo { return sdk.MustParseManifest([]byte(testManifest)).Info() }
func (f *fullFake) Capabilities(ctx context.Context, c sdk.Connection) (sdk.Capabilities, error) {
	return answer[sdk.Capabilities](ctx, f, "Capabilities", c, nil)
}
func (f *fullFake) ValidateCredentials(ctx context.Context, c sdk.Connection) error {
	_, err := answer[Empty](ctx, f, "ValidateCredentials", c, nil)
	return err
}
func (f *fullFake) CreatePayment(ctx context.Context, c sdk.Connection, r sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	return answer[sdk.PaymentObservation](ctx, f, "CreatePayment", c, r)
}
func (f *fullFake) GetPayment(ctx context.Context, c sdk.Connection, r sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return answer[sdk.PaymentObservation](ctx, f, "GetPayment", c, r)
}
func (f *fullFake) CreateRefund(ctx context.Context, c sdk.Connection, r sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	return answer[sdk.RefundObservation](ctx, f, "CreateRefund", c, r)
}
func (f *fullFake) GetRefund(ctx context.Context, c sdk.Connection, r sdk.RefundRef) (sdk.RefundObservation, error) {
	return answer[sdk.RefundObservation](ctx, f, "GetRefund", c, r)
}
func (f *fullFake) VerifyWebhook(ctx context.Context, c sdk.Connection, r sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	return answer[sdk.VerifiedWebhook](ctx, f, "VerifyWebhook", c, r)
}
func (f *fullFake) ParseWebhook(ctx context.Context, c sdk.Connection, r sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	return answer[[]sdk.Observation](ctx, f, "ParseWebhook", c, r)
}
func (f *fullFake) Capture(ctx context.Context, c sdk.Connection, r sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	return answer[sdk.PaymentObservation](ctx, f, "Capture", c, r)
}
func (f *fullFake) Void(ctx context.Context, c sdk.Connection, r sdk.VoidRequest) (sdk.PaymentObservation, error) {
	return answer[sdk.PaymentObservation](ctx, f, "Void", c, r)
}
func (f *fullFake) CancelPending(ctx context.Context, c sdk.Connection, r sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return answer[sdk.PaymentObservation](ctx, f, "CancelPending", c, r)
}
func (f *fullFake) CreateMandate(ctx context.Context, c sdk.Connection, r sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	return answer[sdk.MandateObservation](ctx, f, "CreateMandate", c, r)
}
func (f *fullFake) GetMandate(ctx context.Context, c sdk.Connection, r sdk.MandateRef) (sdk.MandateObservation, error) {
	return answer[sdk.MandateObservation](ctx, f, "GetMandate", c, r)
}
func (f *fullFake) ExecuteMandate(ctx context.Context, c sdk.Connection, r sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	return answer[sdk.PaymentObservation](ctx, f, "ExecuteMandate", c, r)
}
func (f *fullFake) RevokeMandate(ctx context.Context, c sdk.Connection, r sdk.MandateRef) (sdk.MandateObservation, error) {
	return answer[sdk.MandateObservation](ctx, f, "RevokeMandate", c, r)
}
func (f *fullFake) ListSettlements(ctx context.Context, c sdk.Connection, r sdk.SettlementQuery) (sdk.SettlementPage, error) {
	return answer[sdk.SettlementPage](ctx, f, "ListSettlements", c, r)
}
func (f *fullFake) ListSettlementItems(ctx context.Context, c sdk.Connection, id, cursor string) (sdk.SettlementItemPage, error) {
	return answer[sdk.SettlementItemPage](ctx, f, "ListSettlementItems", c, SettlementItemsRequest{SettlementID: id, Cursor: cursor})
}
func (f *fullFake) ListTransactions(ctx context.Context, c sdk.Connection, r sdk.TxnQuery) (sdk.TxnPage, error) {
	return answer[sdk.TxnPage](ctx, f, "ListTransactions", c, r)
}
func (f *fullFake) GetDispute(ctx context.Context, c sdk.Connection, r sdk.DisputeRef) (sdk.DisputeObservation, error) {
	return answer[sdk.DisputeObservation](ctx, f, "GetDispute", c, r)
}
func (f *fullFake) SubmitEvidence(ctx context.Context, c sdk.Connection, r sdk.EvidenceRequest) (sdk.DisputeObservation, error) {
	return answer[sdk.DisputeObservation](ctx, f, "SubmitEvidence", c, r)
}
func (f *fullFake) AcceptDispute(ctx context.Context, c sdk.Connection, r sdk.DisputeRef) (sdk.DisputeObservation, error) {
	return answer[sdk.DisputeObservation](ctx, f, "AcceptDispute", c, r)
}
func (f *fullFake) ListDisputes(ctx context.Context, c sdk.Connection, r sdk.DisputeQuery) (sdk.DisputePage, error) {
	return answer[sdk.DisputePage](ctx, f, "ListDisputes", c, r)
}
func (f *fullFake) DefenseReasons(ctx context.Context, c sdk.Connection, r sdk.DisputeRef) ([]sdk.DefenseReason, error) {
	a, err := answer[DefenseReasonsResponse](ctx, f, "DefenseReasons", c, r)
	return a.Reasons, err
}
func (f *fullFake) FetchReport(ctx context.Context, c sdk.Connection, name string, limit int64) ([]byte, error) {
	a, err := answer[FetchReportResponse](ctx, f, "FetchReport", c, FetchReportRequest{Name: name, Max: limit})
	return a.Data, err
}
func (f *fullFake) RemoveMethod(ctx context.Context, c sdk.Connection, r sdk.SavedMethodRef) error {
	_, err := answer[Empty](ctx, f, "RemoveMethod", c, r)
	return err
}
func (f *fullFake) Probe(ctx context.Context, c sdk.Connection) error {
	_, err := answer[Empty](ctx, f, "Probe", c, nil)
	return err
}

const testToken = "0123456789abcdef0123456789abcdef"

// serveUnix serves p on a fresh Unix socket and returns a dialled client.
func serveUnix(t *testing.T, p sdk.Provider) *Client {
	t.Helper()
	h, err := Handler(p, ServerOptions{Manifest: []byte(testManifest), Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "pm-plug-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	ln, err := ListenUnix(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	if st, err := os.Stat(sock); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("socket must be private: %v %v", st.Mode(), err)
	}
	c, err := Dial(context.Background(), Endpoint{Socket: sock, Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func testConn() sdk.Connection {
	return sdk.Connection{ID: "conn_1", TenantID: "ten_1", Environment: sdk.EnvTest, Settings: map[string]string{"mode": "x"},
		NotifyURL: "https://pay.example/hooks/fullfake/conn_1", Clock: fixedClock{time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)},
		Credentials: sdk.StaticCredentials{"key_id": "kid", "key_secret": "ks", "webhook_secret": "whs", "undeclared": "never-sent"}}
}

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

// TestBridgeIsTransparent calls every contract method through the plugin and checks that the
// adapter received exactly the request and the core exactly the answer.
func TestBridgeIsTransparent(t *testing.T) {
	f := newFullFake()
	c := serveUnix(t, f)
	if c.Code() != "fullfake" || c.Info().Version != "1.2.3" || len(c.ImplementsList()) != len(sdk.OptionalInterfaces) {
		t.Fatalf("handshake: %s %+v %v", c.Code(), c.Info(), c.ImplementsList())
	}
	r := rand.New(rand.NewPCG(3, 4))
	ctx := context.Background()
	conn := testConn()
	type step struct {
		name string
		req  any
		call func(req any) (any, error)
	}
	newReq := func(v any) any {
		p := reflect.New(reflect.TypeOf(v))
		fill(p.Elem(), r, 0)
		return p.Elem().Interface()
	}
	steps := []step{
		{"Capabilities", nil, func(any) (any, error) { return c.Capabilities(ctx, conn) }},
		{"CreatePayment", newReq(sdk.CreatePaymentRequest{}), func(q any) (any, error) { return c.CreatePayment(ctx, conn, q.(sdk.CreatePaymentRequest)) }},
		{"GetPayment", newReq(sdk.PaymentRef{}), func(q any) (any, error) { return c.GetPayment(ctx, conn, q.(sdk.PaymentRef)) }},
		{"CreateRefund", newReq(sdk.CreateRefundRequest{}), func(q any) (any, error) { return c.CreateRefund(ctx, conn, q.(sdk.CreateRefundRequest)) }},
		{"GetRefund", newReq(sdk.RefundRef{}), func(q any) (any, error) { return c.GetRefund(ctx, conn, q.(sdk.RefundRef)) }},
		{"VerifyWebhook", newReq(sdk.WebhookInput{}), func(q any) (any, error) { return c.VerifyWebhook(ctx, conn, q.(sdk.WebhookInput)) }},
		{"ParseWebhook", newReq(sdk.VerifiedWebhook{}), func(q any) (any, error) { return c.ParseWebhook(ctx, conn, q.(sdk.VerifiedWebhook)) }},
		{"Capture", newReq(sdk.CaptureRequest{}), func(q any) (any, error) { return c.Capture(ctx, conn, q.(sdk.CaptureRequest)) }},
		{"Void", newReq(sdk.VoidRequest{}), func(q any) (any, error) { return c.Void(ctx, conn, q.(sdk.VoidRequest)) }},
		{"CancelPending", newReq(sdk.PaymentRef{}), func(q any) (any, error) { return c.CancelPending(ctx, conn, q.(sdk.PaymentRef)) }},
		{"CreateMandate", newReq(sdk.CreateMandateRequest{}), func(q any) (any, error) { return c.CreateMandate(ctx, conn, q.(sdk.CreateMandateRequest)) }},
		{"GetMandate", newReq(sdk.MandateRef{}), func(q any) (any, error) { return c.GetMandate(ctx, conn, q.(sdk.MandateRef)) }},
		{"ExecuteMandate", newReq(sdk.ExecuteMandateRequest{}), func(q any) (any, error) { return c.ExecuteMandate(ctx, conn, q.(sdk.ExecuteMandateRequest)) }},
		{"RevokeMandate", newReq(sdk.MandateRef{}), func(q any) (any, error) { return c.RevokeMandate(ctx, conn, q.(sdk.MandateRef)) }},
		{"ListSettlements", newReq(sdk.SettlementQuery{}), func(q any) (any, error) { return c.ListSettlements(ctx, conn, q.(sdk.SettlementQuery)) }},
		{"ListSettlementItems", SettlementItemsRequest{SettlementID: "setl_1", Cursor: "cur"}, func(q any) (any, error) {
			return c.ListSettlementItems(ctx, conn, "setl_1", "cur")
		}},
		{"ListTransactions", newReq(sdk.TxnQuery{}), func(q any) (any, error) { return c.ListTransactions(ctx, conn, q.(sdk.TxnQuery)) }},
		{"GetDispute", newReq(sdk.DisputeRef{}), func(q any) (any, error) { return c.GetDispute(ctx, conn, q.(sdk.DisputeRef)) }},
		{"SubmitEvidence", newReq(sdk.EvidenceRequest{}), func(q any) (any, error) { return c.SubmitEvidence(ctx, conn, q.(sdk.EvidenceRequest)) }},
		{"AcceptDispute", newReq(sdk.DisputeRef{}), func(q any) (any, error) { return c.AcceptDispute(ctx, conn, q.(sdk.DisputeRef)) }},
		{"ListDisputes", newReq(sdk.DisputeQuery{}), func(q any) (any, error) { return c.ListDisputes(ctx, conn, q.(sdk.DisputeQuery)) }},
		{"DefenseReasons", newReq(sdk.DisputeRef{}), func(q any) (any, error) {
			r, err := c.DefenseReasons(ctx, conn, q.(sdk.DisputeRef))
			return DefenseReasonsResponse{Reasons: r}, err
		}},
		{"FetchReport", FetchReportRequest{Name: "report.csv", Max: 1 << 20}, func(q any) (any, error) {
			d, err := c.FetchReport(ctx, conn, "report.csv", 1<<20)
			return FetchReportResponse{Data: d}, err
		}},
		{"RemoveMethod", newReq(sdk.SavedMethodRef{}), func(q any) (any, error) { return nil, c.RemoveMethod(ctx, conn, q.(sdk.SavedMethodRef)) }},
		{"Probe", nil, func(any) (any, error) { return nil, c.Probe(ctx, conn) }},
		{"ValidateCredentials", nil, func(any) (any, error) { return nil, c.ValidateCredentials(ctx, conn) }},
	}
	for _, s := range steps {
		got, err := s.call(s.req)
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if s.req != nil && !reflect.DeepEqual(f.last(s.name), s.req) {
			t.Fatalf("%s: the adapter received\n%+v\nnot\n%+v", s.name, f.last(s.name), s.req)
		}
		if got != nil {
			f.mu.Lock()
			want := f.sent[s.name]
			f.mu.Unlock()
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: the core received\n%+v\nnot\n%+v", s.name, got, want)
			}
		}
		pc := f.conns[s.name]
		if pc.ID != conn.ID || pc.TenantID != conn.TenantID || pc.Environment != conn.Environment || pc.NotifyURL != conn.NotifyURL ||
			!reflect.DeepEqual(pc.Settings, conn.Settings) || pc.HTTPClient == nil {
			t.Fatalf("%s: connection not rebuilt: %+v", s.name, pc)
		}
		if d := pc.Now().Sub(conn.Now()); d < 0 || d > 5*time.Second {
			t.Fatalf("%s: the plugin's clock must start from PayMesh's: %s vs %s", s.name, pc.Now(), conn.Now())
		}
		if want := map[string]string{"key_id": "kid", "key_secret": "ks", "webhook_secret": "whs"}; !reflect.DeepEqual(f.creds[s.name], want) {
			t.Fatalf("%s: credentials %v: only those of the manifest are sent", s.name, f.creds[s.name])
		}
	}
}

func TestBridgeErrors(t *testing.T) {
	f := newFullFake()
	c := serveUnix(t, f)
	ctx := context.Background()
	conn := testConn()
	ae := &sdk.AdapterError{Class: sdk.ErrRateLimited, ReachedProvider: sdk.ReachYes, RetryableSameOp: true, RetryAfter: 1500 * time.Millisecond,
		ProviderHTTPStatus: 429, ProviderCode: "TOO_MANY", NotProcessed: true, Err: errors.New("slow down")}
	f.err["CreatePayment"] = ae
	_, err := c.CreatePayment(ctx, conn, sdk.CreatePaymentRequest{})
	got := sdk.AsAdapterError(err)
	if got.Class != ae.Class || got.ReachedProvider != ae.ReachedProvider || !got.RetryableSameOp || got.RetryAfter != ae.RetryAfter ||
		got.ProviderHTTPStatus != 429 || got.ProviderCode != "TOO_MANY" || !got.NotProcessed || !strings.Contains(err.Error(), "slow down") {
		t.Fatalf("adapter error changed: %+v", got)
	}

	f.err["VerifyWebhook"] = fmt.Errorf("bad sig: %w", sdk.ErrInvalidSignature)
	if _, err := c.VerifyWebhook(ctx, conn, sdk.WebhookInput{}); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("webhook sentinel lost: %v", err)
	}
	f.err["VerifyWebhook"] = &sdk.AdapterError{Class: sdk.ErrProtocol, ReachedProvider: sdk.ReachNo, Err: sdk.ErrReplayWindow}
	if _, err := c.VerifyWebhook(ctx, conn, sdk.WebhookInput{}); !errors.Is(err, sdk.ErrReplayWindow) {
		t.Fatalf("webhook sentinel lost: %v", err)
	}
	f.err["GetPayment"] = context.DeadlineExceeded
	if _, err := c.GetPayment(ctx, conn, sdk.PaymentRef{}); sdk.AsAdapterError(err).Class != sdk.ErrTimeout ||
		sdk.AsAdapterError(err).ReachedProvider != sdk.ReachMaybe {
		t.Fatalf("a plain timeout must stay a timeout: %+v", sdk.AsAdapterError(err))
	}

	// A panic in the adapter may have reached the provider.
	f.panic["CreateRefund"] = true
	if _, err := c.CreateRefund(ctx, conn, sdk.CreateRefundRequest{}); sdk.AsAdapterError(err).ReachedProvider != sdk.ReachMaybe {
		t.Fatalf("panic: %v", err)
	}
}

func TestBridgeMinimalAdapter(t *testing.T) {
	c := serveUnix(t, minimalOnly{newFullFake()})
	if len(c.ImplementsList()) != 0 {
		t.Fatalf("implements %v", c.ImplementsList())
	}
	if _, ok := sdk.Optional[sdk.Capturer](c); ok {
		t.Fatal("sdk.Optional must follow the plugin's handshake")
	}
	if err := sdk.CheckInterfaces(c, sdk.Capabilities{}); err != nil {
		t.Fatal(err)
	}
	if err := sdk.CheckInterfaces(c, sdk.Capabilities{Payment: sdk.PaymentCaps{ManualCapture: true}}); err == nil {
		t.Fatal("declaring manual capture without Capturer must be refused")
	}
	_, err := c.Capture(context.Background(), testConn(), sdk.CaptureRequest{})
	if ae := sdk.AsAdapterError(err); ae.Class != sdk.ErrUnsupported || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("unsupported: %+v", ae)
	}
}

// minimalOnly hides the optional methods of fullFake.
type minimalOnly struct{ f *fullFake }

func (m minimalOnly) Code() string          { return "fullfake" }
func (m minimalOnly) Info() sdk.AdapterInfo { return m.f.Info() }
func (m minimalOnly) Capabilities(ctx context.Context, c sdk.Connection) (sdk.Capabilities, error) {
	return sdk.Capabilities{}, nil
}
func (m minimalOnly) ValidateCredentials(ctx context.Context, c sdk.Connection) error { return nil }
func (m minimalOnly) CreatePayment(ctx context.Context, c sdk.Connection, r sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	return m.f.CreatePayment(ctx, c, r)
}
func (m minimalOnly) GetPayment(ctx context.Context, c sdk.Connection, r sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return m.f.GetPayment(ctx, c, r)
}
func (m minimalOnly) CreateRefund(ctx context.Context, c sdk.Connection, r sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	return m.f.CreateRefund(ctx, c, r)
}
func (m minimalOnly) GetRefund(ctx context.Context, c sdk.Connection, r sdk.RefundRef) (sdk.RefundObservation, error) {
	return m.f.GetRefund(ctx, c, r)
}
func (m minimalOnly) VerifyWebhook(ctx context.Context, c sdk.Connection, r sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	return m.f.VerifyWebhook(ctx, c, r)
}
func (m minimalOnly) ParseWebhook(ctx context.Context, c sdk.Connection, r sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	return m.f.ParseWebhook(ctx, c, r)
}

func TestBridgeRefusesStrangers(t *testing.T) {
	c := serveUnix(t, newFullFake())
	bad := *c
	bad.ep.Token = "wrong-token-wrong-token"
	_, err := bad.CreatePayment(context.Background(), testConn(), sdk.CreatePaymentRequest{})
	if ae := sdk.AsAdapterError(err); ae.ReachedProvider != sdk.ReachNo || !ae.NotProcessed {
		t.Fatalf("a refused request was not processed: %+v", ae)
	}
	// The core's gate fails calls at once as not sent.
	c.Gate = func() error { return errors.New("plugin restarting") }
	_, err = c.CreatePayment(context.Background(), testConn(), sdk.CreatePaymentRequest{})
	if ae := sdk.AsAdapterError(err); ae.Class != sdk.ErrConnect || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("gate: %+v", ae)
	}
}

func TestHandlerChecksManifest(t *testing.T) {
	if _, err := Handler(newFullFake(), ServerOptions{Manifest: []byte(strings.Replace(testManifest, "fullfake", "otherfake", 1)), Token: testToken}); err == nil {
		t.Fatal("a manifest of another adapter must be refused")
	}
	if _, err := Handler(newFullFake(), ServerOptions{Manifest: []byte(testManifest), Token: "short"}); err == nil {
		t.Fatal("a short token must be refused")
	}
}
