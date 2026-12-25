package disputes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// fakeBase is a minimal adapter without a dispute API.
type fakeBase struct{ code string }

var errNo = errors.New("not used in dispute tests")

func (f *fakeBase) Code() string { return f.code }
func (f *fakeBase) Info() sdk.AdapterInfo {
	return sdk.AdapterInfo{Code: f.code, DisplayName: f.code, Version: "1.0.0", ContractVersion: sdk.ContractVersion, Maturity: sdk.MaturityExperimental}
}
func (f *fakeBase) Capabilities(context.Context, sdk.Connection) (sdk.Capabilities, error) {
	return sdk.Capabilities{Methods: []sdk.MethodCapability{{Type: sdk.MethodCard, Flows: []string{"hosted"}}}, Currencies: []string{"INR"},
		Disputes: &sdk.DisputeCaps{Webhooks: true}}, nil
}
func (f *fakeBase) ValidateCredentials(context.Context, sdk.Connection) error { return nil }
func (f *fakeBase) CreatePayment(context.Context, sdk.Connection, sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	return sdk.PaymentObservation{}, errNo
}
func (f *fakeBase) GetPayment(context.Context, sdk.Connection, sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return sdk.PaymentObservation{}, errNo
}
func (f *fakeBase) CreateRefund(context.Context, sdk.Connection, sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	return sdk.RefundObservation{}, errNo
}
func (f *fakeBase) GetRefund(context.Context, sdk.Connection, sdk.RefundRef) (sdk.RefundObservation, error) {
	return sdk.RefundObservation{}, errNo
}
func (f *fakeBase) VerifyWebhook(context.Context, sdk.Connection, sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	return sdk.VerifiedWebhook{}, errNo
}
func (f *fakeBase) ParseWebhook(context.Context, sdk.Connection, sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	return nil, errNo
}

// fakeDisp adds the dispute API.
type fakeDisp struct {
	fakeBase
	mu        sync.Mutex
	submitted []sdk.EvidenceRequest
	submitErr error
	accepted  []sdk.DisputeRef
	acceptErr error
	rules     sdk.EvidenceRules
	current   sdk.DisputeObservation
	listed    []sdk.DisputeObservation
	queries   []sdk.DisputeQuery
}

func (f *fakeDisp) AcceptDispute(_ context.Context, _ sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accepted = append(f.accepted, ref)
	return sdk.DisputeObservation{ProviderDisputeID: ref.ProviderDisputeID, Status: sdk.DisputeLost}, f.acceptErr
}

// ListDisputes returns one dispute per page.
func (f *fakeDisp) ListDisputes(_ context.Context, _ sdk.Connection, q sdk.DisputeQuery) (sdk.DisputePage, error) {
	f.queries = append(f.queries, q)
	i := len(f.queries) - 1
	p := sdk.DisputePage{Disputes: f.listed[i : i+1]}
	if i+1 < len(f.listed) {
		p.NextCursor = strconv.Itoa(i + 1)
	}
	return p, nil
}

func (f *fakeDisp) Capabilities(context.Context, sdk.Connection) (sdk.Capabilities, error) {
	return sdk.Capabilities{Methods: []sdk.MethodCapability{{Type: sdk.MethodCard, Flows: []string{"hosted"}}}, Currencies: []string{"INR"},
		Disputes: &sdk.DisputeCaps{Webhooks: true, API: true, Evidence: true, Accept: true, List: true, Rules: &f.rules}}, nil
}
func (f *fakeDisp) GetDispute(_ context.Context, _ sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := f.current
	o.ProviderDisputeID = ref.ProviderDisputeID
	return o, nil
}
func (f *fakeDisp) SubmitEvidence(_ context.Context, _ sdk.Connection, req sdk.EvidenceRequest) (sdk.DisputeObservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.submitErr != nil {
		return sdk.DisputeObservation{}, f.submitErr
	}
	f.submitted = append(f.submitted, req)
	return sdk.DisputeObservation{ProviderDisputeID: req.Ref.ProviderDisputeID, Status: sdk.DisputeUnderReview}, nil
}

type memFiles map[string]sdk.EvidenceFile

func (m memFiles) ReadFile(_ context.Context, _ db.Scope, id string) (sdk.EvidenceFile, error) {
	f, ok := m[id]
	if !ok {
		return f, errors.New("missing")
	}
	return f, nil
}

type harness struct {
	t      *testing.T
	ctx    context.Context
	d      *db.DB
	reg    *registry.Registry
	svc    *Service
	disp   *fakeDisp
	reason *fakeReason
	mux    *http.ServeMux
	s      db.Scope
	now    time.Time
	files  memFiles
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	d := testdb.New(t)
	contract.Events(t, d)
	h := &harness{t: t, ctx: context.Background(), d: d, now: time.Now().UTC().Truncate(time.Second),
		s: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_dsp"), Environment: "test"}, files: memFiles{}}
	key, _ := vault.GenerateKey()
	kek, _ := vault.NewLocalKEK(key)
	h.disp = &fakeDisp{fakeBase: fakeBase{code: "fakedisp"}}
	h.reason = &fakeReason{fakeDisp: fakeDisp{fakeBase: fakeBase{code: "fakereason"}}}
	var err error
	h.reg, err = registry.New(d, vault.New(d, kek), []sdk.Provider{h.disp, &fakeBase{code: "fakeplain"}, h.reason}, "http://localhost", false,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h.svc = New(Config{DB: d, Registry: h.reg, Files: h.files, Now: func() time.Time { return h.now }})
	h.mux = http.NewServeMux()
	h.svc.Routes(h.mux)
	return h
}

// seed inserts a connection and a succeeded attempt; returns connection and attempt ids.
func (h *harness) seed(adapter string) (connID, attemptID, paymentID string) {
	h.t.Helper()
	connID, attemptID, paymentID = ids.New(ids.Connection), ids.New(ids.Attempt), ids.New(ids.Payment)
	err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
			VALUES ($1,$2,'test',$3,'Fake','active','{"card":[]}','{INR}')`, connID, h.s.TenantID, adapter); err != nil {
			return err
		}
		_, err := tx.Exec(h.ctx, `INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code,
			adapter_version, routing_decision_id, provider_reference, provider_payment_id, amount, currency, status, amount_captured)
			VALUES ($1,$2,$3,'test',1,$4,$5,'1.0.0','rtd_x',$1,$6,50000,'INR','succeeded',50000)`,
			attemptID, paymentID, h.s.TenantID, connID, adapter, "prov_pay_"+attemptID[len(attemptID)-6:])
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return
}

func (h *harness) conn(id string) *registry.Conn {
	c, err := h.reg.Get(h.ctx, h.s, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

func (h *harness) events(objectID string) []string {
	var out []string
	_ = h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT type FROM outbox_events WHERE object_id=$1 AND tenant_id=$2 ORDER BY sequence, created_at`,
			objectID, h.s.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return nil
	})
	return out
}

func (h *harness) jobKeys(kind string) []string {
	var out []string
	_ = h.d.System(h.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT unique_key FROM jobs WHERE kind=$1 ORDER BY run_at`, kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return nil
	})
	return out
}

func (h *harness) do(method, path string, body any) (int, map[string]any) {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req = req.WithContext(httpx.WithPrincipal(req.Context(), &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", KeyID: "key_1",
		TenantID: h.s.TenantID, Environment: "test"}))
	rec := httptest.NewRecorder()
	contract.Handler(h.t, h.mux).ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (h *harness) disputeID(connID, provID string) string {
	var id string
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT id FROM disputes WHERE connection_id=$1 AND provider_dispute_id=$2 AND tenant_id=$3`,
			connID, provID, h.s.TenantID).Scan(&id)
	}); err != nil {
		h.t.Fatal(err)
	}
	return id
}

func obs(prov string, ref sdk.PaymentRef, st sdk.DisputeStatus, due time.Time) sdk.Observation {
	return sdk.Observation{Kind: sdk.ObsDispute, Dispute: &sdk.DisputeObservation{ProviderDisputeID: prov, Payment: ref,
		Amount: sdk.Money{Amount: 50000, Currency: "INR"}, Reason: "fraudulent", NetworkReasonCode: "4837", Status: st, EvidenceDueBy: due}}
}

func TestApplyLifecycle(t *testing.T) {
	h := newHarness(t)
	connID, attID, payID := h.seed("fakedisp")
	c := h.conn(connID)
	due := h.now.Add(10 * 24 * time.Hour)

	// Unknown references are unmatched (retried by the webhook worker).
	if err := h.svc.Apply(h.ctx, c, obs("dp_1", sdk.PaymentRef{ProviderPaymentID: "nope"}, sdk.DisputeNeedsResponse, due)); !errors.Is(err, ErrUnmatched) {
		t.Fatalf("expected ErrUnmatched, got %v", err)
	}
	if err := h.svc.Apply(h.ctx, c, sdk.Observation{Kind: sdk.ObsDispute, Dispute: &sdk.DisputeObservation{ProviderDisputeID: "x", Status: "weird"}}); !errors.Is(err, ErrInvalidObservation) {
		t.Fatalf("expected ErrInvalidObservation, got %v", err)
	}

	ref := sdk.PaymentRef{ProviderPaymentID: "prov_pay_" + attID[len(attID)-6:]}
	o := obs("dp_1", ref, sdk.DisputeNeedsResponse, due)
	if err := h.svc.Apply(h.ctx, c, o); err != nil {
		t.Fatal(err)
	}
	// A replay changes nothing.
	if err := h.svc.Apply(h.ctx, c, o); err != nil {
		t.Fatal(err)
	}
	id := h.disputeID(connID, "dp_1")
	code, d := h.do("GET", "/v1/disputes/"+id, nil)
	if code != 200 || d["payment_id"] != payID || d["attempt_id"] != attID || d["status"] != "needs_response" ||
		d["provider"] != "fakedisp" || d["reason"] != "fraudulent" || d["amount"].(float64) != 50000 || d["evidence_due_by"] == nil {
		t.Fatalf("dispute: %d %v", code, d)
	}
	if ev := h.events(id); len(ev) != 1 || ev[0] != EventCreated {
		t.Fatalf("events after create+replay: %v", ev)
	}
	if k := h.jobKeys(JobReminder); len(k) != 3 {
		t.Fatalf("reminders scheduled: %v", k)
	}
	if k := h.jobKeys(JobSync); len(k) != 1 {
		t.Fatalf("sync scheduled: %v", k)
	}

	// Stale move (won → needs_response is not allowed after close) and normal progression.
	if err := h.svc.Apply(h.ctx, c, obs("dp_1", ref, sdk.DisputeUnderReview, due)); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Apply(h.ctx, c, obs("dp_1", ref, sdk.DisputeWon, due)); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Apply(h.ctx, c, obs("dp_1", ref, sdk.DisputeNeedsResponse, due)); err != nil {
		t.Fatal(err)
	}
	_, d = h.do("GET", "/v1/disputes/"+id, nil)
	if d["status"] != "won" || d["closed_at"] == nil {
		t.Fatalf("after close: %v", d)
	}
	if ev := h.events(id); len(ev) != 3 || ev[1] != EventUpdated || ev[2] != EventClosed {
		t.Fatalf("events: %v", ev)
	}

	// List with filters and pagination.
	if err := h.svc.Apply(h.ctx, c, obs("dp_2", sdk.PaymentRef{AttemptID: attID}, "", time.Time{})); err != nil {
		t.Fatal(err)
	}
	code, l := h.do("GET", "/v1/disputes?limit=1", nil)
	if code != 200 || len(l["data"].([]any)) != 1 || l["has_more"] != true {
		t.Fatalf("list: %d %v", code, l)
	}
	code, l = h.do("GET", "/v1/disputes?limit=1&starting_after="+l["next_cursor"].(string), nil)
	if code != 200 || len(l["data"].([]any)) != 1 || l["has_more"] != false {
		t.Fatalf("list page 2: %d %v", code, l)
	}
	if code, l = h.do("GET", "/v1/disputes?status=won&payment_id="+payID, nil); code != 200 || len(l["data"].([]any)) != 1 {
		t.Fatalf("filtered list: %d %v", code, l)
	}
}

func TestEvidenceSubmitAndAccept(t *testing.T) {
	h := newHarness(t)
	connID, attID, _ := h.seed("fakedisp")
	c := h.conn(connID)
	due := h.now.Add(2 * 24 * time.Hour)
	if err := h.svc.Apply(h.ctx, c, obs("dp_e", sdk.PaymentRef{AttemptID: attID}, sdk.DisputeNeedsResponse, due)); err != nil {
		t.Fatal(err)
	}
	id := h.disputeID(connID, "dp_e")
	// Inside the 3-day window: one immediate reminder (3d) plus the 1-day one.
	if k := h.jobKeys(JobReminder); len(k) != 2 {
		t.Fatalf("reminders: %v", k)
	}
	fileID := ids.New(ids.File)
	otherFile := ids.New(ids.File)
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `INSERT INTO files (id, tenant_id, environment, sha256, size_bytes, purpose, storage_ref) VALUES
			($1,$3,'test','\x01',3,'dispute_evidence','mem:1'), ($2,$3,'test','\x02',3,'reconciliation','mem:2')`, fileID, otherFile, h.s.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.files[fileID] = sdk.EvidenceFile{Name: "receipt.pdf", ContentType: "application/pdf", Data: []byte("pdf")}

	if code, out := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"file_ids": []string{otherFile}}); code != 404 {
		t.Fatalf("wrong-purpose file accepted: %d %v", code, out)
	}
	if code, out := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"evidence": map[string]any{"note": "card 4111 1111 1111 1111"}}); code != 400 {
		t.Fatalf("PAN accepted: %d %v", code, out)
	}
	// Draft, then submit.
	code, d := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"evidence": map[string]any{"product_description": "Shoes"}, "explanation": "Delivered on 2 December.", "file_ids": []string{fileID}})
	if code == 200 && d["evidence"].(map[string]any)["evidence"].(map[string]any)["explanation"] != "Delivered on 2 December." {
		t.Fatalf("explanation is lost: %v", d["evidence"])
	}
	if code != 200 || d["evidence_submitted_at"] != nil || d["evidence"].(map[string]any)["evidence"].(map[string]any)["product_description"] != "Shoes" {
		t.Fatalf("draft: %d %v", code, d)
	}
	code, d = h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"evidence": map[string]any{"customer_name": "A"}, "submit": true})
	if code != 200 || d["status"] != "under_review" || d["evidence_submitted_at"] == nil {
		t.Fatalf("submit: %d %v", code, d)
	}
	if len(h.disp.submitted) != 1 || h.disp.submitted[0].Text["product_description"] != "Shoes" || len(h.disp.submitted[0].Files) != 1 ||
		h.disp.submitted[0].Ref.Payment.ProviderReference != attID {
		t.Fatalf("provider request: %+v", h.disp.submitted)
	}
	if code, _ := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"submit": true}); code != 409 {
		t.Fatalf("second submission: %d", code)
	}
	if ev := h.events(id); len(ev) != 2 || ev[1] != EventUpdated {
		t.Fatalf("events: %v", ev)
	}
	// Reminders for a dispute with submitted evidence are dropped.
	if err := h.svc.Remind(h.ctx, h.s, id, 1, due); err != nil {
		t.Fatal(err)
	}
	if ev := h.events(id); len(ev) != 2 {
		t.Fatalf("reminder after submission emitted: %v", ev)
	}
	// Under review, only an acceptance made in the provider's dashboard can be recorded.
	if code, _ := h.do("POST", "/v1/disputes/"+id+"/accept", nil); code != 409 || len(h.disp.accepted) != 0 {
		t.Fatalf("accept under review: %d", code)
	}
	code, d = h.do("POST", "/v1/disputes/"+id+"/accept", map[string]any{"handled_externally": true})
	if code != 200 || d["status"] != "accepted" || d["closed_at"] == nil || d["answer"] != nil {
		t.Fatalf("accept: %d %v", code, d)
	}
	if code, _ := h.do("POST", "/v1/disputes/"+id+"/accept", nil); code != 409 {
		t.Fatalf("accept twice: %d", code)
	}
}

func TestEvidenceFailuresAndExternal(t *testing.T) {
	h := newHarness(t)
	connID, attID, _ := h.seed("fakedisp")
	c := h.conn(connID)
	due := h.now.Add(20 * 24 * time.Hour)
	if err := h.svc.Apply(h.ctx, c, obs("dp_f", sdk.PaymentRef{AttemptID: attID}, sdk.DisputeNeedsResponse, due)); err != nil {
		t.Fatal(err)
	}
	id := h.disputeID(connID, "dp_f")
	// Definitive rejection releases the claim.
	h.disp.submitErr = &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, NotProcessed: true, Err: errors.New("bad")}
	if code, out := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"evidence": map[string]any{"a": "b"}, "submit": true}); code != 400 {
		t.Fatalf("rejected submission: %d %v", code, out)
	}
	_, d := h.do("GET", "/v1/disputes/"+id, nil)
	if d["evidence_submitted_at"] != nil {
		t.Fatalf("claim kept after definitive failure: %v", d)
	}
	// Uncertain outcome keeps the claim and schedules a refresh; the refresh settles it.
	h.disp.submitErr = &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("timeout")}
	if code, out := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"submit": true}); code != 504 {
		t.Fatalf("uncertain submission: %d %v", code, out)
	}
	if code, _ := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"submit": true}); code != 409 {
		t.Fatalf("resubmission while uncertain: %d", code)
	}
	// A refresh while the request may still be on its way keeps the claim; a later one frees it.
	h.disp.current = sdk.DisputeObservation{Status: sdk.DisputeNeedsResponse}
	h.now = h.now.Add(30 * time.Second)
	_ = h.svc.Sync(h.ctx, h.s, id)
	if _, d := h.do("GET", "/v1/disputes/"+id, nil); d["evidence_submitted_at"] == nil {
		t.Fatalf("claim freed while the request may be on its way: %v", d)
	}
	h.now = h.now.Add(2 * time.Minute)
	_ = h.svc.Sync(h.ctx, h.s, id)
	if _, d := h.do("GET", "/v1/disputes/"+id, nil); d["evidence_submitted_at"] != nil || d["evidence"].(map[string]any)["submission_pending_since"] != nil {
		t.Fatalf("claim kept though the provider took nothing: %v", d)
	}
	if code, out := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"submit": true}); code != 504 {
		t.Fatalf("second uncertain submission: %d %v", code, out)
	}
	h.disp.current = sdk.DisputeObservation{Status: sdk.DisputeUnderReview}
	err := h.svc.Sync(h.ctx, h.s, id)
	var ra interface{ Error() string }
	if err == nil || !errors.As(err, &ra) {
		t.Fatalf("sync should reschedule while open: %v", err)
	}
	_, d = h.do("GET", "/v1/disputes/"+id, nil)
	if d["status"] != "under_review" || d["evidence_submitted_at"] == nil || d["evidence"].(map[string]any)["submission_pending_since"] != nil {
		t.Fatalf("after sync: %v", d)
	}
	h.disp.current = sdk.DisputeObservation{Status: sdk.DisputeLost}
	if err := h.svc.Sync(h.ctx, h.s, id); err != nil {
		t.Fatalf("sync of a closing dispute: %v", err)
	}

	// Adapter without an evidence API: refused, unless the merchant says it was done elsewhere.
	plainConn, plainAtt, _ := h.seed("fakeplain")
	pc := h.conn(plainConn)
	if err := h.svc.Apply(h.ctx, pc, obs("dp_p", sdk.PaymentRef{AttemptID: plainAtt}, sdk.DisputeNeedsResponse, due)); err != nil {
		t.Fatal(err)
	}
	pid := h.disputeID(plainConn, "dp_p")
	if k := h.jobKeys(JobSync); len(k) != 1 {
		t.Fatalf("sync must not be scheduled without a dispute API: %v", k)
	}
	_, d = h.do("GET", "/v1/disputes/"+pid, nil)
	if a, _ := d["answer"].(map[string]any); a == nil || a["evidence"] != false || a["accept"] != false {
		t.Fatalf("answer: %v", d["answer"])
	}
	for path, body := range map[string]map[string]any{"/evidence": {"evidence": map[string]any{"x": "y"}, "submit": true}, "/accept": nil} {
		code, d := h.do("POST", "/v1/disputes/"+pid+path, body)
		if e, _ := d["error"].(map[string]any); code < 400 || e["code"] != "capability_not_supported" {
			t.Fatalf("%s without an API: %d %v", path, code, d)
		}
	}
	code, d := h.do("POST", "/v1/disputes/"+pid+"/evidence", map[string]any{"handled_externally": true})
	if code != 200 || d["evidence_submitted_at"] == nil || d["evidence"].(map[string]any)["handled_externally"] != true || d["status"] != "needs_response" {
		t.Fatalf("external: %d %v", code, d)
	}
}

func TestReminder(t *testing.T) {
	h := newHarness(t)
	connID, attID, _ := h.seed("fakeplain")
	c := h.conn(connID)
	due := h.now.Add(8 * 24 * time.Hour)
	if err := h.svc.Apply(h.ctx, c, obs("dp_r", sdk.PaymentRef{AttemptID: attID}, sdk.DisputeNeedsResponse, due)); err != nil {
		t.Fatal(err)
	}
	id := h.disputeID(connID, "dp_r")
	if err := h.svc.Remind(h.ctx, h.s, id, 7, due); err != nil {
		t.Fatal(err)
	}
	// A reminder for an old deadline is dropped.
	if err := h.svc.Remind(h.ctx, h.s, id, 3, due.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ev := h.events(id); len(ev) != 2 || ev[1] != EventEvidenceDueSoon {
		t.Fatalf("events: %v", ev)
	}
	// The deadline moves: new reminders keyed on the new deadline.
	if err := h.svc.Apply(h.ctx, c, obs("dp_r", sdk.PaymentRef{AttemptID: attID}, sdk.DisputeNeedsResponse, due.Add(48*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if k := h.jobKeys(JobReminder); len(k) != 6 {
		t.Fatalf("reminders after deadline move: %v", k)
	}
}

// A dispute that takes the money waits for the payment row a refund holds, so the refund's count
// of charged back money and the dispute cannot pass each other. It also records the provider
// payment it names, which tells a chargeback of a duplicate capture from one of the payment.
func TestDisputeWaitsForPaymentLock(t *testing.T) {
	h := newHarness(t)
	connID, attID, payID := h.seed("fakedisp")
	c := h.conn(connID)
	ref := sdk.PaymentRef{ProviderPaymentID: "prov_pay_" + attID[len(attID)-6:]}
	done := make(chan error, 1)
	err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `INSERT INTO payments (id, tenant_id, environment, order_id, amount, amount_captured, currency, status,
			capture_method, expires_at) VALUES ($1,$2,'test',$1,50000,50000,'INR','succeeded','automatic',now())`, payID, h.s.TenantID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `SELECT 1 FROM payments WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, payID, h.s.TenantID); err != nil {
			return err
		}
		go func() { done <- h.svc.Apply(h.ctx, c, obs("dp_lock", ref, sdk.DisputeNeedsResponse, time.Time{})) }()
		select {
		case err := <-done:
			t.Fatalf("the dispute was stored while the payment was locked (err %v)", err)
		case <-time.After(500 * time.Millisecond):
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var pid string
	id := h.disputeID(connID, "dp_lock")
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT metadata->>'provider_payment_id' FROM disputes WHERE id=$1 AND tenant_id=$2`, id, h.s.TenantID).Scan(&pid)
	}); err != nil || pid != ref.ProviderPaymentID {
		t.Fatalf("provider payment id %q, %v", pid, err)
	}
}
