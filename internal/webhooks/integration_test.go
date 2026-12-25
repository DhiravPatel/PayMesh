package webhooks

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

var errNoMatch = errors.New("no such object")

type harness struct {
	t   *testing.T
	ctx context.Context
	d   *db.DB
	v   *vault.Vault
	reg *registry.Registry
	s   *Service
	sc  db.Scope
	mux *http.ServeMux

	mu       sync.Mutex
	clock    time.Time
	applied  []sdk.Observation
	applyErr error
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	d := testdb.New(t)
	h := &harness{t: t, ctx: context.Background(), d: d, clock: time.Now().UTC()}
	h.sc = db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_whk"), Environment: "test"}
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	h.v = vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	sbx := all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: "http://localhost:8080"})
	h.reg, err = registry.New(d, h.v, append(all.Providers(), sbx), "http://localhost:8080", true, log)
	if err != nil {
		t.Fatal(err)
	}
	h.s = New(Config{DB: d, Vault: h.v, Registry: h.reg, AllowPrivate: true, Log: log, Now: h.now,
		Rand: func() float64 { return 0.5 },
		Apply: func(_ context.Context, _ *registry.Conn, o sdk.Observation) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.applyErr != nil {
				return h.applyErr
			}
			h.applied = append(h.applied, o)
			return nil
		},
		IsUnmatched: func(err error) bool { return errors.Is(err, errNoMatch) },
	})
	h.mux = http.NewServeMux()
	h.s.Routes(h.mux)
	h.s.HookRoutes(h.mux)
	return h
}

func (h *harness) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clock
}

func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	h.clock = h.clock.Add(d)
	h.mu.Unlock()
}

func secretKey(sc db.Scope) *auth.Principal {
	return &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", KeyID: "key_test", TenantID: sc.TenantID, Environment: sc.Environment}
}

// call performs an API request as p (nil = the tenant's secret key).
func (h *harness) call(method, path string, body any, p *auth.Principal) (int, map[string]any) {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	r := httptest.NewRequest(method, path, rd)
	if p == nil {
		p = secretKey(h.sc)
	}
	r = r.WithContext(httpx.WithPrincipal(r.Context(), p))
	w := httptest.NewRecorder()
	contract.Handler(h.t, h.mux).ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (h *harness) mustCall(method, path string, body any) map[string]any {
	h.t.Helper()
	code, out := h.call(method, path, body, nil)
	if code != 200 && code != 201 {
		h.t.Fatalf("%s %s: %d %v", method, path, code, out)
	}
	return out
}

func (h *harness) exec(q string, args ...any) {
	h.t.Helper()
	if err := h.d.System(h.ctx, func(tx db.Tx) error { _, err := tx.Exec(h.ctx, q, args...); return err }); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) count(q string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.d.System(h.ctx, func(tx db.Tx) error { return tx.QueryRow(h.ctx, q, args...).Scan(&n) }); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// ---------------------------------------------------------------- inbound

const connSecret = "whsec_sandbox_0123456789abcdef0123"

func (h *harness) addSandboxConn() string {
	h.t.Helper()
	id := ids.New(ids.Connection)
	err := h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies) VALUES ($1,$2,$3,'sandbox','Sandbox','active','{"upi":["intent"]}','{INR}')`,
			id, h.sc.TenantID, h.sc.Environment); err != nil {
			return err
		}
		return h.v.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.sc, OwnerType: "connection", OwnerID: id},
			map[string][]byte{"webhook_secret": []byte(connSecret)}, 0)
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

func sandboxBody(evID, object, status string) []byte {
	b, _ := json.Marshal(map[string]any{"id": evID, "type": object + "." + status, "created": time.Now().Unix(),
		"data": map[string]any{"object": object, "id": "sbxpay_1", "reference": "ref_1", "amount": 250000, "currency": "INR",
			"status": status, "observed_at": time.Now().UTC().Format(time.RFC3339Nano)}})
	return b
}

func signedHook(path string, body []byte, secret string) *http.Request {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	r.Header.Set(all.SandboxTimestampHeader, ts)
	r.Header.Set(all.SandboxSignatureHeader, all.SandboxSign([]byte(secret), ts, body))
	return r
}

func (h *harness) hook(r *http.Request) int {
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	return w.Code
}

func (h *harness) inboundRow(connID, key string) (id int64, status string, attempts int) {
	h.t.Helper()
	err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT id, status, attempts FROM inbound_webhooks WHERE connection_id = $1 AND dedupe_key = $2`,
			connID, key).Scan(&id, &status, &attempts)
	})
	if err != nil {
		h.t.Fatalf("inbound row %s: %v", key, err)
	}
	return
}

func TestInboundPipeline(t *testing.T) {
	h := newHarness(t)
	conn := h.addSandboxConn()
	path := "/hooks/sandbox/" + conn
	body := sandboxBody("sbxevt_1", "payment", "succeeded")

	// TST-WHK-002: the same webhook delivered 10× concurrently is stored once; every copy is acked.
	var wg sync.WaitGroup
	var non200 atomic.Int64
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code := h.hook(signedHook(path, body, connSecret)); code != 200 {
				non200.Add(1)
			}
		}()
	}
	wg.Wait()
	if non200.Load() != 0 {
		t.Fatalf("%d deliveries not acknowledged", non200.Load())
	}
	if n := h.count(`SELECT count(*) FROM inbound_webhooks WHERE connection_id = $1`, conn); n != 1 {
		t.Fatalf("stored %d rows, want 1", n)
	}
	if n := h.count(`SELECT count(*) FROM jobs WHERE kind = $1`, JobInboundProcess); n != 1 {
		t.Fatalf("%d processing jobs", n)
	}
	// Stored encrypted.
	if n := h.count(`SELECT count(*) FROM inbound_webhooks WHERE position('sbxevt_1'::bytea in payload_enc) > 0`); n != 0 {
		t.Fatal("payload stored in plaintext")
	}
	id, status, _ := h.inboundRow(conn, "sbxevt_1")
	if status != InboundReceived {
		t.Fatalf("status %s", status)
	}
	if err := h.s.ProcessInbound(h.ctx, h.sc, id); err != nil {
		t.Fatal(err)
	}
	if _, status, _ = h.inboundRow(conn, "sbxevt_1"); status != InboundProcessed {
		t.Fatalf("status after processing %s", status)
	}
	if len(h.applied) != 1 || h.applied[0].Payment == nil || h.applied[0].Payment.State != sdk.AttemptSucceeded {
		t.Fatalf("applied %+v", h.applied)
	}
	// Processing again is a no-op.
	if err := h.s.ProcessInbound(h.ctx, h.sc, id); err != nil || len(h.applied) != 1 {
		t.Fatalf("reprocess: %v, applied %d", err, len(h.applied))
	}

	// TST-WHK-001: a tampered body fails verification and stores nothing.
	r := signedHook(path, sandboxBody("sbxevt_2", "payment", "failed"), connSecret)
	tampered := sandboxBody("sbxevt_2", "payment", "succeeded")
	r.Body = io.NopCloser(bytes.NewReader(tampered))
	if code := h.hook(r); code != 401 {
		t.Fatalf("tampered: %d", code)
	}
	if code := h.hook(signedHook(path, sandboxBody("sbxevt_3", "payment", "failed"), "whsec_wrong")); code != 401 {
		t.Fatalf("wrong secret: %d", code)
	}
	if h.count(`SELECT count(*) FROM inbound_webhooks`) != 1 {
		t.Fatal("rejected webhook stored")
	}
	st, err := h.s.Stats(h.ctx)
	if err != nil || st.InboundInvalidSignatures["sandbox"] != 2 {
		t.Fatalf("stats %+v %v", st, err)
	}
	// TST-WHK-001: one flipped byte anywhere in a correctly signed body fails verification.
	// The same check runs per adapter in each adapter's TestWebhookTamper (testkit.CheckWebhookTamper).
	valid := sandboxBody("sbxevt_1b", "payment", "failed")
	for _, i := range []int{0, len(valid) / 2, len(valid) - 1} {
		r := signedHook(path, valid, connSecret)
		flipped := append([]byte(nil), valid...)
		flipped[i] ^= 0x01
		r.Body = io.NopCloser(bytes.NewReader(flipped))
		if code := h.hook(r); code != 401 {
			t.Fatalf("byte %d flipped: %d", i, code)
		}
	}
	if h.count(`SELECT count(*) FROM inbound_webhooks`) != 1 {
		t.Fatal("tampered webhook stored")
	}

	// Locate: unknown connection, provider mismatch (TST-WHK-009), malformed id → 404. The
	// payment-level half of TST-WHK-009 (another tenant's payment named in a webhook received on
	// this connection is not matched) is payments.TestWebhookConnectionMismatchRejected.
	for _, p := range []string{"/hooks/razorpay/" + conn, "/hooks/sandbox/" + ids.New(ids.Connection), "/hooks/sandbox/nope"} {
		if code := h.hook(signedHook(p, body, connSecret)); code != 404 {
			t.Errorf("%s: %d", p, code)
		}
	}
	// TST-WHK-010: 1 MiB + 1 byte → 413, no processing (nothing stored, no job). The body is
	// correctly signed, so only the size rule rejects it.
	storedBefore := h.count(`SELECT count(*) FROM inbound_webhooks`)
	jobsBefore := h.count(`SELECT count(*) FROM jobs WHERE kind = $1`, JobInboundProcess)
	big := append(sandboxBody("sbxevt_big", "payment", "succeeded"), ' ')
	big = append(big, bytes.Repeat([]byte(" "), 1<<20+1-len(big))...)
	if code := h.hook(signedHook(path, big, connSecret)); code != 413 {
		t.Fatalf("oversized: %d", code)
	}
	if h.count(`SELECT count(*) FROM inbound_webhooks`) != storedBefore ||
		h.count(`SELECT count(*) FROM jobs WHERE kind = $1`, JobInboundProcess) != jobsBefore {
		t.Fatal("oversized webhook stored or queued")
	}

	// Rotation: the previous secret verifies during its overlap.
	rotate := func(overlap time.Duration) {
		err := h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
			return h.v.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.sc, OwnerType: "connection", OwnerID: conn},
				map[string][]byte{"webhook_secret": []byte("whsec_rotated_" + overlap.String())}, overlap)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	rotate(time.Hour)
	if code := h.hook(signedHook(path, sandboxBody("sbxevt_4", "payment", "failed"), connSecret)); code != 200 {
		t.Fatalf("previous secret during overlap: %d", code)
	}
	if code := h.hook(signedHook(path, sandboxBody("sbxevt_5", "payment", "failed"), "whsec_rotated_1h0m0s")); code != 200 {
		t.Fatalf("new secret: %d", code)
	}
	rotate(0)
	if code := h.hook(signedHook(path, sandboxBody("sbxevt_6", "payment", "failed"), "whsec_rotated_1h0m0s")); code != 401 {
		t.Fatalf("destroyed previous secret accepted: %d", code)
	}

	// Connection disabled 8 days ago → 404; 1 day ago → still accepted.
	h.exec(`UPDATE provider_connections SET status = 'disabled', disabled_at = now() - interval '8 days' WHERE id = $1`, conn)
	h.reg.Invalidate(h.ctx, conn)
	if code := h.hook(signedHook(path, sandboxBody("sbxevt_7", "payment", "failed"), "whsec_rotated_0s")); code != 404 {
		t.Fatalf("long-disabled connection: %d", code)
	}
	h.exec(`UPDATE provider_connections SET disabled_at = now() - interval '1 day' WHERE id = $1`, conn)
	h.reg.Invalidate(h.ctx, conn)
	if code := h.hook(signedHook(path, sandboxBody("sbxevt_8", "payment", "failed"), "whsec_rotated_0s")); code != 200 {
		t.Fatalf("recently disabled connection: %d", code)
	}
}

func TestInboundProcessingOutcomes(t *testing.T) {
	h := newHarness(t)
	conn := h.addSandboxConn()
	deliver := func(body []byte, secret string) error {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		hd := http.Header{}
		hd.Set(all.SandboxTimestampHeader, ts)
		hd.Set(all.SandboxSignatureHeader, all.SandboxSign([]byte(secret), ts, body))
		return h.s.SandboxDeliver(h.ctx, conn, sdk.WebhookInput{RawBody: body, Headers: hd})
	}
	// Forged sandbox webhook → ErrInvalidSignature; duplicates → nil.
	if err := deliver(sandboxBody("e_forged", "payment", "succeeded"), "forged"); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("forged: %v", err)
	}

	// Verifies but cannot be parsed ("created" is not a number): retried at most 5 times, then failed.
	bad := []byte(`{"id":"e_bad","type":"payment.succeeded","created":"yesterday","data":{}}`)
	if err := deliver(bad, connSecret); err != nil {
		t.Fatal(err)
	}
	if err := deliver(bad, connSecret); err != nil {
		t.Fatalf("duplicate: %v", err)
	}
	id, _, _ := h.inboundRow(conn, "e_bad")
	for i := 1; i <= maxParseAttempts; i++ {
		err := h.s.ProcessInbound(h.ctx, h.sc, id)
		var ra *jobs.RetryAfter
		if i < maxParseAttempts && !errors.As(err, &ra) {
			t.Fatalf("attempt %d: %v, want RetryAfter", i, err)
		}
		if i == maxParseAttempts && err != nil {
			t.Fatalf("final attempt: %v", err)
		}
	}
	if _, status, attempts := h.inboundRow(conn, "e_bad"); status != InboundFailed || attempts != maxParseAttempts {
		t.Fatalf("parse failure: %s after %d", status, attempts)
	}

	// Unknown event type → ignored.
	if err := deliver(sandboxBody("e_ign", "settlement", "reported"), connSecret); err != nil {
		t.Fatal(err)
	}
	id, _, _ = h.inboundRow(conn, "e_ign")
	if err := h.s.ProcessInbound(h.ctx, h.sc, id); err != nil {
		t.Fatal(err)
	}
	if _, status, _ := h.inboundRow(conn, "e_ign"); status != InboundIgnored {
		t.Fatalf("ignored: %s", status)
	}

	// Unmatched: bounded retries then 'unmatched'.
	h.applyErr = fmt.Errorf("payments: %w", errNoMatch)
	if err := deliver(sandboxBody("e_unm", "payment", "succeeded"), connSecret); err != nil {
		t.Fatal(err)
	}
	id, _, _ = h.inboundRow(conn, "e_unm")
	for i := 1; i <= len(unmatchedBackoff); i++ {
		err := h.s.ProcessInbound(h.ctx, h.sc, id)
		var ra *jobs.RetryAfter
		if i < len(unmatchedBackoff) && !errors.As(err, &ra) {
			t.Fatalf("unmatched attempt %d: %v", i, err)
		}
	}
	if _, status, _ := h.inboundRow(conn, "e_unm"); status != InboundUnmatched {
		t.Fatalf("unmatched: %s", status)
	}

	// Apply asking to retry later is not counted.
	h.applyErr = &jobs.RetryAfter{After: time.Second, Reason: "locked"}
	if err := deliver(sandboxBody("e_ra", "payment", "succeeded"), connSecret); err != nil {
		t.Fatal(err)
	}
	id, _, _ = h.inboundRow(conn, "e_ra")
	var ra *jobs.RetryAfter
	if err := h.s.ProcessInbound(h.ctx, h.sc, id); !errors.As(err, &ra) {
		t.Fatalf("retry after: %v", err)
	}
	if _, status, attempts := h.inboundRow(conn, "e_ra"); status != InboundReceived || attempts != 0 {
		t.Fatalf("after RetryAfter: %s %d", status, attempts)
	}

	st, err := h.s.Stats(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.InboundFailed != 1 || st.InboundUnmatched != 1 || st.InboundPending != 1 || st.InboundOldestPendingAge < 0 {
		t.Fatalf("stats %+v", st)
	}

	// The worker path: the job runner drives the same handler.
	h.applyErr = nil
	runner := jobs.NewRunner(h.d, 4, slog.New(slog.DiscardHandler))
	runner.PollEvery = 50 * time.Millisecond
	h.s.Register(runner)
	h.exec(`UPDATE jobs SET run_at = now() WHERE kind = $1`, JobInboundProcess)
	ctx, cancel := context.WithCancel(h.ctx)
	done := make(chan struct{})
	go func() { _ = runner.Run(ctx); close(done) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, status, _ := h.inboundRow(conn, "e_ra"); status == InboundProcessed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runner did not process the webhook")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
}

// ---------------------------------------------------------------- outbound

type receiver struct {
	mu       sync.Mutex
	reqs     []*http.Request
	bodies   [][]byte
	failN    int // respond 500 to the first failN requests
	status   int
	inflight atomic.Int64
	maxSeen  atomic.Int64
	block    chan struct{}
}

func (rc *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := rc.inflight.Add(1)
	defer rc.inflight.Add(-1)
	for {
		m := rc.maxSeen.Load()
		if n <= m || rc.maxSeen.CompareAndSwap(m, n) {
			break
		}
	}
	if rc.block != nil {
		<-rc.block
	}
	b, _ := io.ReadAll(r.Body)
	rc.mu.Lock()
	rc.reqs = append(rc.reqs, r)
	rc.bodies = append(rc.bodies, b)
	fail := len(rc.reqs) <= rc.failN
	status := rc.status
	rc.mu.Unlock()
	if fail {
		w.WriteHeader(500)
		_, _ = io.WriteString(w, `{"error":"boom","password":"hunter2"}`)
		return
	}
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	_, _ = io.WriteString(w, "ok")
}

func (rc *receiver) n() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return len(rc.reqs)
}

func (h *harness) emit(typ, objectID string, seq int64) string {
	h.t.Helper()
	var out []string
	err := h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		var err error
		out, err = outbox.Emit(h.ctx, tx, h.sc, outbox.Event{Type: typ, ObjectType: strings.Split(typ, ".")[0], ObjectID: objectID,
			Sequence: seq, Object: map[string]any{"id": objectID, "object": "payment", "status": "succeeded", "amount": 250000},
			Previous: map[string]any{"status": "processing"}})
		return err
	})
	if err != nil || len(out) != 1 {
		h.t.Fatalf("emit: %v %v", out, err)
	}
	return out[0]
}

func (h *harness) createEndpoint(url string, events ...string) (id, secret string) {
	h.t.Helper()
	out := h.mustCall("POST", "/v1/admin/webhook_endpoints", map[string]any{"url": url, "events": events, "description": "test"})
	if out["object"] != "webhook_endpoint" || out["status"] != "active" || !strings.HasPrefix(out["secret"].(string), "whsec_") {
		h.t.Fatalf("create: %v", out)
	}
	return out["id"].(string), out["secret"].(string)
}

func (h *harness) dispatchAndDeliver() int {
	h.t.Helper()
	if _, err := h.s.DispatchOnce(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	n, err := h.s.DeliverDue(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *harness) delivery(endpointID, eventID string) (status string, attempts int) {
	h.t.Helper()
	err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT status, attempt_count FROM webhook_deliveries WHERE endpoint_id = $1 AND event_id = $2`,
			endpointID, eventID).Scan(&status, &attempts)
	})
	if err != nil {
		h.t.Fatalf("delivery: %v", err)
	}
	return
}

func TestOutboundDeliveryAndRetries(t *testing.T) {
	h := newHarness(t)
	rc := &receiver{failN: 8} // TST-WHK-005: 500 eight times, then 200
	srv := httptest.NewServer(rc)
	defer srv.Close()
	epID, secret := h.createEndpoint(srv.URL+"/hooks", "payment.*")
	other := &receiver{}
	srv2 := httptest.NewServer(other)
	defer srv2.Close()
	h.createEndpoint(srv2.URL, "refund.*")

	evID := h.emit("payment.succeeded", "pay_A", 1)
	for i := 1; i <= 9; i++ {
		if n := h.dispatchAndDeliver(); n != 1 {
			t.Fatalf("round %d: attempted %d", i, n)
		}
		if n := h.dispatchAndDeliver(); n != 0 {
			t.Fatalf("round %d: retried before its time", i)
		}
		if i < 9 {
			h.advance(retrySchedule[i] - time.Second)
			if n := h.dispatchAndDeliver(); n != 0 {
				t.Fatalf("round %d: retried before its time", i)
			}
			h.advance(2 * time.Second)
		}
	}
	if status, attempts := h.delivery(epID, evID); status != DeliverySucceeded || attempts != 9 {
		t.Fatalf("after 9 attempts: %s %d", status, attempts)
	}
	if rc.n() != 9 || other.n() != 0 {
		t.Fatalf("receiver got %d, unsubscribed endpoint got %d", rc.n(), other.n())
	}
	// Every attempt: same event id, valid signature, spec headers, envelope.
	for i, r := range rc.reqs {
		if r.Header.Get(HeaderEventID) != evID || r.Header.Get("User-Agent") != UserAgent || r.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("attempt %d headers %v", i, r.Header)
		}
		ts := r.Header.Get(HeaderTimestamp)
		tsn, _ := strconv.ParseInt(ts, 10, 64)
		if err := Verify(r.Header.Get(HeaderSignature), ts, rc.bodies[i], []byte(secret), SignatureTolerance, time.Unix(tsn, 0)); err != nil {
			t.Fatalf("attempt %d signature: %v", i, err)
		}
	}
	var env map[string]any
	_ = json.Unmarshal(rc.bodies[8], &env)
	data := env["data"].(map[string]any)
	if env["id"] != evID || env["type"] != "payment.succeeded" || env["object"] != "event" || env["livemode"] != false ||
		data["object"].(map[string]any)["id"] != "pay_A" || data["previous_attributes"] == nil {
		t.Fatalf("envelope %s", rc.bodies[8])
	}
	// Attempts recorded with redacted excerpts.
	if n := h.count(`SELECT count(*) FROM webhook_delivery_attempts`); n != 9 {
		t.Fatalf("%d attempt rows", n)
	}
	if n := h.count(`SELECT count(*) FROM webhook_delivery_attempts WHERE response_excerpt LIKE '%hunter2%'`); n != 0 {
		t.Fatal("excerpt not redacted")
	}

	// A delivery failing 9 times is dead-lettered.
	rc.mu.Lock()
	rc.reqs, rc.bodies, rc.failN = nil, nil, 1000
	rc.mu.Unlock()
	ev2 := h.emit("payment.failed", "pay_B", 1)
	for i := 0; i < 9; i++ {
		h.dispatchAndDeliver()
		if i < 8 {
			h.advance(retrySchedule[i+1] + time.Second)
		}
	}
	if status, attempts := h.delivery(epID, ev2); status != DeliveryDead || attempts != 9 {
		t.Fatalf("exhausted: %s %d", status, attempts)
	}
	if rc.n() != 9 {
		t.Fatalf("dead delivery attempted %d times", rc.n())
	}
	if st, _ := h.s.Stats(h.ctx); st.DeadLetter != 1 {
		t.Fatalf("DLQ %d", st.DeadLetter)
	}
	hl, err := h.s.Health(h.ctx, h.sc)
	if err != nil || hl.DLQ != 1 {
		t.Fatalf("health %+v %v", hl, err)
	}

	// Manual redelivery (audited) of the dead event succeeds and keeps the event id.
	rc.mu.Lock()
	rc.failN = 0
	rc.reqs, rc.bodies = nil, nil
	rc.mu.Unlock()
	out := h.mustCall("POST", "/v1/admin/events/"+ev2+"/redeliver", map[string]any{"endpoint_id": epID})
	if out["status"] != DeliverySucceeded || out["event_id"] != ev2 || out["event_type"] != "payment.failed" {
		t.Fatalf("redeliver: %v", out)
	}
	if rc.n() != 1 || rc.reqs[0].Header.Get(HeaderEventID) != ev2 {
		t.Fatal("redelivery not sent")
	}
	if n := h.count(`SELECT count(*) FROM webhook_delivery_attempts WHERE manual`); n != 1 {
		t.Fatalf("manual attempts %d", n)
	}
	if n := h.count(`SELECT count(*) FROM audit_events WHERE action = 'event.redelivered'`); n != 1 {
		t.Fatal("redelivery not audited")
	}

	// Deliveries API with attempts expanded, filtered and paginated.
	list := h.mustCall("GET", "/v1/admin/webhook_endpoints/"+epID+"/deliveries?expand[]=attempts&limit=1", nil)
	items := list["data"].([]any)
	if len(items) != 1 || list["has_more"] != true {
		t.Fatalf("deliveries page: %v", list)
	}
	first := items[0].(map[string]any)
	if first["event_id"] != ev2 || len(first["attempts"].([]any)) != 10 {
		t.Fatalf("first delivery %v", first)
	}
	next := h.mustCall("GET", "/v1/admin/webhook_endpoints/"+epID+"/deliveries?starting_after="+first["id"].(string), nil)
	if d := next["data"].([]any); len(d) != 1 || d[0].(map[string]any)["event_id"] != evID {
		t.Fatalf("second page %v", next)
	}
	dead := h.mustCall("GET", "/v1/admin/webhook_endpoints/"+epID+"/deliveries?status=dead", nil)
	if len(dead["data"].([]any)) != 0 {
		t.Fatalf("dead after successful redelivery: %v", dead)
	}
}

func TestSecretRotationOutbound(t *testing.T) {
	h := newHarness(t)
	rc := &receiver{}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	epID, oldSecret := h.createEndpoint(srv.URL, "*")

	out := h.mustCall("POST", "/v1/admin/webhook_endpoints/"+epID+"/rotate_secret", map[string]any{"overlap_hours": 24})
	newSecret := out["secret"].(string)
	if newSecret == oldSecret || out["previous_secret_expires_at"] == nil {
		t.Fatalf("rotate: %v", out)
	}
	// TST-WHK-007: both signatures during the overlap.
	h.emit("refund.succeeded", "rfd_1", 1)
	h.dispatchAndDeliver()
	r := rc.reqs[0]
	sig := r.Header.Get(HeaderSignature)
	if strings.Count(sig, "v1=") != 2 {
		t.Fatalf("signature during overlap: %q", sig)
	}
	tsn, _ := strconv.ParseInt(r.Header.Get(HeaderTimestamp), 10, 64)
	for _, s := range []string{oldSecret, newSecret} {
		if err := Verify(sig, r.Header.Get(HeaderTimestamp), rc.bodies[0], []byte(s), SignatureTolerance, time.Unix(tsn, 0)); err != nil {
			t.Fatalf("verify with %s: %v", s[:10], err)
		}
	}
	// Only the new secret after the overlap (overlap 0 destroys the previous immediately).
	code, bad := h.call("POST", "/v1/admin/webhook_endpoints/"+epID+"/rotate_secret", map[string]any{"overlap_hours": 200}, nil)
	if code != 400 {
		t.Fatalf("overlap 200h: %d %v", code, bad)
	}
	out = h.mustCall("POST", "/v1/admin/webhook_endpoints/"+epID+"/rotate_secret", map[string]any{"expires_in_hours": 0})
	latest := out["secret"].(string)
	// The 24 h overlap of the first rotation has not ended: the first rotation's secret was
	// destroyed by this zero-overlap rotation together with older versions.
	h.emit("refund.succeeded", "rfd_2", 1)
	h.dispatchAndDeliver()
	r = rc.reqs[1]
	sig = r.Header.Get(HeaderSignature)
	if strings.Count(sig, "v1=") != 1 {
		t.Fatalf("signature after zero-overlap rotation: %q", sig)
	}
	tsn, _ = strconv.ParseInt(r.Header.Get(HeaderTimestamp), 10, 64)
	if err := Verify(sig, r.Header.Get(HeaderTimestamp), rc.bodies[1], []byte(latest), SignatureTolerance, time.Unix(tsn, 0)); err != nil {
		t.Fatal(err)
	}
	if n := h.count(`SELECT count(*) FROM audit_events WHERE action = 'webhook_endpoint.secret_rotated'`); n != 2 {
		t.Fatalf("rotation audits %d", n)
	}
}

func TestConcurrencyOrderingAndAutoDisable(t *testing.T) {
	h := newHarness(t)
	rc := &receiver{}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	epID, _ := h.createEndpoint(srv.URL, "payment.*")

	// Best-effort ordering: one in-flight delivery per object, lowest sequence first.
	a1 := h.emit("payment.processing", "pay_A", 1)
	h.emit("payment.succeeded", "pay_A", 2)
	b1 := h.emit("payment.processing", "pay_B", 1)
	if _, err := h.s.DispatchOnce(h.ctx); err != nil {
		t.Fatal(err)
	}
	got, _, err := h.s.claimDeliveries(h.ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].EventID != a1 || got[1].EventID != b1 {
		t.Fatalf("claimed %+v", got)
	}
	// While those are in flight nothing else of pay_A is claimable.
	if more, _, _ := h.s.claimDeliveries(h.ctx, 10); len(more) != 0 {
		t.Fatalf("claimed while object in flight: %+v", more)
	}
	// TST-WHK-004: a worker that dies mid-delivery leaves the claim; after the 60 s lease the
	// delivery is claimable again (same delivery, same event id).
	h.advance(61 * time.Second)
	again, _, err := h.s.claimDeliveries(h.ctx, 10)
	if err != nil || len(again) != 2 || again[0].ID != got[0].ID {
		t.Fatalf("after lease expiry: %+v %v", again, err)
	}
	h.exec(`UPDATE webhook_deliveries SET claimed_until = NULL`)

	// Per-endpoint concurrency cap.
	code, out := h.call("PATCH", "/v1/admin/webhook_endpoints/"+epID, map[string]any{"max_concurrency": 2}, nil)
	if code != 200 || out["max_concurrency"].(float64) != 2 {
		t.Fatalf("patch: %d %v", code, out)
	}
	for i := 0; i < 6; i++ {
		h.emit("payment.created", fmt.Sprintf("pay_C%d", i), 1)
	}
	if _, err := h.s.DispatchOnce(h.ctx); err != nil {
		t.Fatal(err)
	}
	rc.block = make(chan struct{})
	done := make(chan int)
	go func() { n, _ := h.s.DeliverDue(h.ctx); done <- n }()
	time.Sleep(300 * time.Millisecond)
	if more, _, _ := h.s.claimDeliveries(h.ctx, 10); len(more) != 0 {
		t.Fatalf("claimed beyond max_concurrency: %d", len(more))
	}
	close(rc.block)
	if n := <-done; n != 2 {
		t.Fatalf("first batch %d, want 2", n)
	}
	rc.block = nil
	for i := 0; i < 10; i++ {
		if h.dispatchAndDeliver() == 0 {
			break
		}
	}
	if rc.maxSeen.Load() > 2 {
		t.Fatalf("max in flight %d", rc.maxSeen.Load())
	}
	if n := h.count(`SELECT count(*) FROM webhook_deliveries WHERE status = 'succeeded'`); n != 9 {
		t.Fatalf("succeeded %d of 9", n)
	}
	// TST-WHK-004 (continued): after the restart the abandoned delivery reached the merchant
	// exactly once, with its original event id.
	rc.mu.Lock()
	seen := 0
	for _, r := range rc.reqs {
		if r.Header.Get(HeaderEventID) == a1 {
			seen++
		}
	}
	rc.mu.Unlock()
	if seen != 1 {
		t.Fatalf("abandoned event %s delivered %d times after restart", a1, seen)
	}

	// Auto-disable: failing for more than 3 days without a success.
	rc.mu.Lock()
	rc.status = 503
	rc.mu.Unlock()
	var disabledCalls atomic.Int64
	h.s.cfg.OnEndpointDisabled = func(context.Context, db.Scope, string, string, string) { disabledCalls.Add(1) }
	h.emit("payment.failed", "pay_D", 1)
	h.dispatchAndDeliver()
	h.emit("payment.failed", "pay_E", 1)
	h.advance(73 * time.Hour)
	h.dispatchAndDeliver()
	// The second event has just failed for the first time: it gets its retries.
	if ep := h.mustCall("GET", "/v1/admin/webhook_endpoints/"+epID, nil); ep["status"] != EndpointActive {
		t.Fatalf("disabled before a delivery used up its retries: %v", ep)
	}
	for range h.s.cfg.MaxAttempts {
		h.advance(13 * time.Hour)
		h.dispatchAndDeliver()
	}
	ep := h.mustCall("GET", "/v1/admin/webhook_endpoints/"+epID, nil)
	if ep["status"] != EndpointDisabled || !strings.Contains(ep["disabled_reason"].(string), "3 days") {
		t.Fatalf("endpoint after 3 failing days: %v", ep)
	}
	if n := h.count(`SELECT count(*) FROM webhook_deliveries WHERE status IN ('pending','failed')`); n != 0 {
		t.Fatalf("%d deliveries not dead-lettered", n)
	}
	if disabledCalls.Load() != 1 || h.count(`SELECT count(*) FROM audit_events WHERE action = 'webhook_endpoint.disabled' AND actor_type = 'system'`) != 1 {
		t.Fatal("disable not notified/audited")
	}
	// Events of a disabled endpoint wait in its dead-letter queue; resume re-enables.
	h.emit("payment.created", "pay_F", 1)
	h.s.DispatchOnce(h.ctx)
	if n := h.count(`SELECT count(*) FROM webhook_deliveries d JOIN outbox_events e ON e.id = d.event_id WHERE e.object_id = 'pay_F' AND d.status = 'dead'`); n != 1 {
		t.Fatal("the event of a disabled endpoint is lost")
	}
	if out := h.mustCall("POST", "/v1/admin/webhook_endpoints/"+epID+"/resume", nil); out["status"] != EndpointActive || out["failing_since"] != nil {
		t.Fatalf("resume: %v", out)
	}
	// Paused endpoints queue deliveries without sending.
	h.mustCall("POST", "/v1/admin/webhook_endpoints/"+epID+"/pause", nil)
	rc.mu.Lock()
	rc.status, rc.reqs, rc.bodies = 0, nil, nil
	rc.mu.Unlock()
	h.emit("payment.created", "pay_G", 1)
	if n := h.dispatchAndDeliver(); n != 0 || rc.n() != 0 {
		t.Fatal("paused endpoint was called")
	}
	h.mustCall("POST", "/v1/admin/webhook_endpoints/"+epID+"/resume", nil)
	if n := h.dispatchAndDeliver(); n != 1 || rc.n() != 1 {
		t.Fatalf("after resume: %d", n)
	}
}

func TestEndpointAndEventsAPI(t *testing.T) {
	h := newHarness(t)
	rc := &receiver{}
	srv := httptest.NewServer(rc)
	defer srv.Close()

	// Validation.
	for _, body := range []map[string]any{
		{"url": "ftp://x.example", "events": []string{"*"}},
		{"url": "http://merchant.example/x", "events": []string{"*"}},
		{"url": srv.URL, "events": []string{}},
		{"url": srv.URL, "events": []string{"payment.succeded"}},
		{"url": srv.URL, "events": []string{"*"}, "api_version": "v2"},
		{"url": srv.URL, "events": []string{"*"}, "colour": "red"},
	} {
		if code, out := h.call("POST", "/v1/admin/webhook_endpoints", body, nil); code != 400 && code != 422 {
			t.Errorf("%v accepted: %d %v", body, code, out)
		}
	}
	// SSRF at create time without AllowPrivate (TST-WHK-006).
	strict := New(Config{DB: h.d, Vault: h.v, Registry: h.reg, Log: slog.New(slog.DiscardHandler)})
	smux := http.NewServeMux()
	strict.Routes(smux)
	for _, u := range []string{"https://169.254.169.254/latest", "https://10.0.0.1/x", "https://[::1]/x", "https://[::ffff:127.0.0.1]/x", "https://localhost/x"} {
		b, _ := json.Marshal(map[string]any{"url": u, "events": []string{"*"}})
		r := httptest.NewRequest("POST", "/v1/admin/webhook_endpoints", bytes.NewReader(b))
		r = r.WithContext(httpx.WithPrincipal(r.Context(), secretKey(h.sc)))
		w := httptest.NewRecorder()
		smux.ServeHTTP(w, r)
		if w.Code != 422 || !strings.Contains(w.Body.String(), "webhook_endpoint_invalid") {
			t.Errorf("%s: %d %s", u, w.Code, w.Body.String())
		}
	}

	// Scopes: a restricted key with webhooks:read cannot write; events:read is separate.
	rk := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", KeyID: "rk_1", TenantID: h.sc.TenantID,
		Environment: h.sc.Environment, Scopes: []string{auth.ScopeWebhooksRead}}
	if code, _ := h.call("POST", "/v1/admin/webhook_endpoints", map[string]any{"url": srv.URL, "events": []string{"*"}}, rk); code != 403 {
		t.Fatalf("restricted write: %d", code)
	}
	if code, _ := h.call("GET", "/v1/events", nil, rk); code != 403 {
		t.Fatalf("events without events:read: %d", code)
	}
	if code, _ := h.call("GET", "/v1/admin/webhook_endpoints", nil, rk); code != 200 {
		t.Fatalf("restricted read: %d", code)
	}

	epID, _ := h.createEndpoint(srv.URL, "payment.*", "refund.succeeded")
	got := h.mustCall("GET", "/v1/admin/webhook_endpoints/"+epID, nil)
	if got["secret"] != nil || got["api_version"] != "2026-12-01" || got["description"] != "test" {
		t.Fatalf("get: %v", got)
	}
	upd := h.mustCall("PATCH", "/v1/admin/webhook_endpoints/"+epID, map[string]any{"events": []string{"*"}, "description": ""})
	if upd["description"] != nil || len(upd["events"].([]any)) != 1 {
		t.Fatalf("patch: %v", upd)
	}
	if list := h.mustCall("GET", "/v1/admin/webhook_endpoints", nil); len(list["data"].([]any)) != 1 {
		t.Fatalf("list: %v", list)
	}

	// Test delivery: synchronous, synthetic event not listed.
	td := h.mustCall("POST", "/v1/admin/webhook_endpoints/"+epID+"/test", map[string]any{"event_type": "refund.succeeded"})
	if td["status"] != DeliverySucceeded || td["event_type"] != "refund.succeeded" || rc.n() != 1 {
		t.Fatalf("test delivery: %v", td)
	}
	if code, _ := h.call("GET", "/v1/events/"+td["event_id"].(string), nil, nil); code != 404 {
		t.Fatal("test event visible")
	}

	// Events API.
	e1 := h.emit("payment.created", "pay_1", 1)
	e2 := h.emit("payment.succeeded", "pay_1", 2)
	e3 := h.emit("refund.created", "rfd_1", 1)
	all := h.mustCall("GET", "/v1/events", nil)
	if d := all["data"].([]any); len(d) != 3 || d[0].(map[string]any)["id"] != e3 {
		t.Fatalf("list events: %v", all)
	}
	page := h.mustCall("GET", "/v1/events?limit=2", nil)
	if page["has_more"] != true || page["next_cursor"] != e2 {
		t.Fatalf("page: %v", page)
	}
	page2 := h.mustCall("GET", "/v1/events?limit=2&starting_after="+e2, nil)
	if d := page2["data"].([]any); len(d) != 1 || d[0].(map[string]any)["id"] != e1 {
		t.Fatalf("page2: %v", page2)
	}
	if d := h.mustCall("GET", "/v1/events?type=payment.*", nil)["data"].([]any); len(d) != 2 {
		t.Fatalf("wildcard filter: %d", len(d))
	}
	if d := h.mustCall("GET", "/v1/events?type=refund.created&object_id=rfd_1", nil)["data"].([]any); len(d) != 1 {
		t.Fatalf("type+object filter: %d", len(d))
	}
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if d := h.mustCall("GET", "/v1/events?created[gte]="+future, nil)["data"].([]any); len(d) != 0 {
		t.Fatalf("created filter: %d", len(d))
	}
	ev := h.mustCall("GET", "/v1/events/"+e2, nil)
	if ev["type"] != "payment.succeeded" || ev["sequence"].(float64) != 2 || ev["tenant_id"] != h.sc.TenantID {
		t.Fatalf("get event: %v", ev)
	}
	// Another tenant (or environment) cannot see it.
	other := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", KeyID: "k2", TenantID: testdb.SeedTenant(t, h.d, "ten_other"), Environment: "test"}
	if code, _ := h.call("GET", "/v1/events/"+e2, nil, other); code != 404 {
		t.Fatalf("cross-tenant event: %d", code)
	}
	live := secretKey(db.Scope{TenantID: h.sc.TenantID, Environment: "live"})
	if code, _ := h.call("GET", "/v1/admin/webhook_endpoints/"+epID, nil, live); code != 404 {
		t.Fatalf("live key on test endpoint: %d", code)
	}

	// Delete (audited) removes the endpoint and its secret.
	del := h.mustCall("DELETE", "/v1/admin/webhook_endpoints/"+epID, nil)
	if del["deleted"] != true {
		t.Fatalf("delete: %v", del)
	}
	if code, _ := h.call("GET", "/v1/admin/webhook_endpoints/"+epID, nil, nil); code != 404 {
		t.Fatal("deleted endpoint still readable")
	}
	if n := h.count(`SELECT count(*) FROM secrets WHERE owner_id = $1 AND status <> 'destroyed'`, epID); n != 0 {
		t.Fatal("secret not destroyed")
	}
	for _, a := range []string{"webhook_endpoint.created", "webhook_endpoint.updated", "webhook_endpoint.deleted", "webhook_endpoint.tested"} {
		if h.count(`SELECT count(*) FROM audit_events WHERE action = $1`, a) == 0 {
			t.Errorf("no audit event %s", a)
		}
	}
}

func TestEventStream(t *testing.T) {
	h := newHarness(t)
	h.emit("payment.created", "pay_old", 1) // before the stream: not replayed
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mux.ServeHTTP(w, r.WithContext(httpx.WithPrincipal(r.Context(), secretKey(h.sc))))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/v1/events/stream?type=payment.*", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	lines := make(chan string, 100)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	// Wait for the stream to be established, then emit.
	for l := range lines {
		if l == ": connected" {
			break
		}
	}
	h.emit("refund.created", "rfd_x", 1) // filtered out
	want := h.emit("payment.succeeded", "pay_new", 1)
	var ids []string
	for l := range lines {
		if id, ok := strings.CutPrefix(l, "id: "); ok {
			ids = append(ids, id)
		}
		if strings.HasPrefix(l, "data: ") && strings.Contains(l, want) {
			break
		}
	}
	if len(ids) != 1 || ids[0] != want {
		t.Fatalf("streamed %v, want only %s", ids, want)
	}
}

func TestRetentionPurge(t *testing.T) {
	h := newHarness(t)
	rc := &receiver{}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	h.createEndpoint(srv.URL, "*")
	old := h.emit("payment.created", "pay_old", 1)
	fresh := h.emit("payment.created", "pay_new", 1)
	h.dispatchAndDeliver()
	undispatched := h.emit("payment.created", "pay_undispatched", 1)
	h.exec(`UPDATE outbox_events SET created_at = now() - interval '31 days' WHERE id IN ($1, $2)`, old, undispatched)
	h.exec(`UPDATE webhook_deliveries SET created_at = now() - interval '31 days' WHERE event_id = $1`, old)
	h.exec(`UPDATE webhook_delivery_attempts SET created_at = now() - interval '31 days'
		WHERE delivery_id IN (SELECT id FROM webhook_deliveries WHERE event_id = $1)`, old)
	conn := h.addSandboxConn()
	h.exec(`INSERT INTO inbound_webhooks (tenant_id, environment, connection_id, dedupe_key, status, received_at)
		VALUES ($1,'test',$2,'old','processed', now() - interval '31 days'), ($1,'test',$2,'new','processed', now())`, h.sc.TenantID, conn)
	res, err := h.s.Purge(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Inbound != 1 || res.Events != 1 || res.Deliveries != 1 || res.Attempts != 1 {
		t.Fatalf("purge %+v", res)
	}
	if h.count(`SELECT count(*) FROM outbox_events WHERE id IN ($1, $2)`, fresh, undispatched) != 2 {
		t.Fatal("purged a fresh or undispatched event")
	}
}

// TestWorkerEndToEnd drives dispatch and delivery through the job runner's crons.
func TestWorkerEndToEnd(t *testing.T) {
	h := newHarness(t)
	h.s.cfg.Now = time.Now // real time: the runner schedules with the database clock
	h.s.pumpBudget = 2 * time.Second
	rc := &receiver{}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	h.createEndpoint(srv.URL, "payment.*")
	runner := jobs.NewRunner(h.d, 8, slog.New(slog.DiscardHandler))
	runner.PollEvery = 100 * time.Millisecond
	h.s.Register(runner)
	ctx, cancel := context.WithCancel(h.ctx)
	done := make(chan struct{})
	go func() { _ = runner.Run(ctx); close(done) }()
	evID := h.emit("payment.succeeded", "pay_w", 1)
	deadline := time.Now().Add(20 * time.Second)
	for rc.n() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("event not delivered by the worker")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got := rc.reqs[0].Header.Get(HeaderEventID); got != evID {
		t.Fatalf("delivered %s", got)
	}
	h.s.Close()
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("runner did not stop after Close")
	}
}

// Where live events go, and the secret that proves them, need a recent re-authentication from a
// dashboard user, as live API keys do; test endpoints and API keys do not.
func TestLiveEndpointChangesNeedReauth(t *testing.T) {
	h := newHarness(t)
	live := &auth.Principal{Kind: auth.KindUser, UserID: "usr_1", Role: auth.RoleOwner, TenantID: h.sc.TenantID, Environment: "live"}
	ep := ids.New(ids.WebhookEndpoint)
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/v1/admin/webhook_endpoints", map[string]any{"url": "https://hooks.example/live", "events": []string{"*"}}},
		{"POST", "/v1/admin/webhook_endpoints/" + ep + "/rotate_secret", map[string]any{}},
		{"PATCH", "/v1/admin/webhook_endpoints/" + ep, map[string]any{"url": "https://hooks.example/other"}},
	} {
		if code, out := h.call(c.method, c.path, c.body, live); code != 403 || out["error"].(map[string]any)["code"] != "reauthentication_required" {
			t.Fatalf("%s %s without re-authentication: %d %v", c.method, c.path, code, out)
		}
	}
	now := h.now()
	live.ReauthAt = &now
	if code, out := h.call("POST", "/v1/admin/webhook_endpoints/"+ep+"/rotate_secret", map[string]any{}, live); code != 404 {
		t.Fatalf("after re-authentication: %d %v", code, out)
	}
	test := &auth.Principal{Kind: auth.KindUser, UserID: "usr_1", Role: auth.RoleOwner, TenantID: h.sc.TenantID, Environment: "test"}
	if code, out := h.call("POST", "/v1/admin/webhook_endpoints/"+ep+"/rotate_secret", map[string]any{}, test); code != 404 {
		t.Fatalf("test endpoint: %d %v", code, out)
	}
}
