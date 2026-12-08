package disputes

import (
	"errors"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// opened returns a dispute that needs a response, and a function that applies later news.
func (h *harness) opened(prov string) (id string, apply func(st sdk.DisputeStatus, at time.Time)) {
	h.t.Helper()
	connID, attID, _ := h.seed("fakedisp")
	apply = func(st sdk.DisputeStatus, at time.Time) {
		h.t.Helper()
		o := obs(prov, sdk.PaymentRef{AttemptID: attID}, st, h.now.Add(20*24*time.Hour))
		o.Dispute.ObservedAt = at
		if err := h.svc.Apply(h.ctx, h.conn(connID), o); err != nil {
			h.t.Fatal(err)
		}
	}
	apply(sdk.DisputeNeedsResponse, h.now)
	return h.disputeID(connID, prov), apply
}

func (h *harness) file() string {
	h.t.Helper()
	id := ids.New(ids.File)
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `INSERT INTO files (id, tenant_id, environment, sha256, size_bytes, purpose, storage_ref)
			VALUES ($1,$2,'test',decode(md5($1),'hex'),600,'dispute_evidence',$1)`, id, h.s.TenantID)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	h.files[id] = sdk.EvidenceFile{Name: "a.pdf", ContentType: "application/pdf", Data: []byte("pdf")}
	return id
}

func TestAcceptAtProvider(t *testing.T) {
	h := newHarness(t)
	id, _ := h.opened("dp_a")
	path := "/v1/disputes/" + id + "/accept"

	h.disp.acceptErr = &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, NotProcessed: true, Err: errors.New("no")}
	if code, d := h.do("POST", path, nil); code != 400 {
		t.Fatalf("refused: %d %v", code, d)
	}
	if _, d := h.do("GET", "/v1/disputes/"+id, nil); d["status"] != "needs_response" || d["evidence"].(map[string]any)["accept_pending_since"] != nil {
		t.Fatalf("after a refusal: %v", d)
	}
	h.disp.acceptErr = nil
	code, d := h.do("POST", path, nil)
	if code != 200 || d["status"] != "accepted" || d["closed_at"] == nil || len(h.disp.accepted) != 2 || h.disp.accepted[1].ProviderDisputeID != "dp_a" {
		t.Fatalf("accept: %d %v", code, d)
	}

	// Unconfirmed: nothing else can be sent, and the provider's "lost" means accepted.
	id, _ = h.opened("dp_b")
	h.disp.acceptErr = &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("timeout")}
	if code, d := h.do("POST", "/v1/disputes/"+id+"/accept", nil); code != 504 {
		t.Fatalf("unconfirmed: %d %v", code, d)
	}
	for p, body := range map[string]any{"/accept": nil, "/evidence": map[string]any{"explanation": "x", "submit": true}} {
		if code, d := h.do("POST", "/v1/disputes/"+id+p, body); code != 409 {
			t.Fatalf("%s while unconfirmed: %d %v", p, code, d)
		}
	}
	h.disp.current = sdk.DisputeObservation{Status: sdk.DisputeLost}
	if err := h.svc.Sync(h.ctx, h.s, id); err != nil {
		t.Fatal(err)
	}
	if _, d := h.do("GET", "/v1/disputes/"+id, nil); d["status"] != "accepted" || d["evidence"].(map[string]any)["accept_pending_since"] != nil {
		t.Fatalf("after the refresh: %v", d)
	}
}

func TestEvidenceRules(t *testing.T) {
	h := newHarness(t)
	h.disp.rules = sdk.EvidenceRules{FileTypes: []string{sdk.EvidenceReceipt, sdk.EvidenceShipping}, OneFilePerType: true, FileRequired: true, MaxText: 10, MaxBytes: 1200}
	id, _ := h.opened("dp_r")
	_, d := h.do("GET", "/v1/disputes/"+id, nil)
	if a := d["answer"].(map[string]any); a["evidence"] != true || a["accept"] != true || a["file_required"] != true || a["max_text"] != 10.0 ||
		a["max_file_bytes"] != 1200.0 || len(a["file_types"].([]any)) != 2 {
		t.Fatalf("answer: %v", a)
	}
	f1, f2, f3 := h.file(), h.file(), h.file()
	path := "/v1/disputes/" + id + "/evidence"
	for name, body := range map[string]map[string]any{
		"empty":         {},
		"no file":       {"explanation": "short"},
		"long text":     {"explanation": "longer than ten", "file_ids": []string{f1}, "file_types": map[string]string{f1: "receipt"}},
		"no type":       {"file_ids": []string{f1}},
		"unknown type":  {"file_ids": []string{f1}, "file_types": map[string]string{f1: "selfie"}},
		"not attached":  {"file_ids": []string{f1}, "file_types": map[string]string{f2: "receipt"}},
		"same type":     {"file_ids": []string{f1, f2}, "file_types": map[string]string{f1: "receipt", f2: "receipt"}},
		"too many data": {"file_ids": []string{f1, f2, f3}, "file_types": map[string]string{f1: "receipt", f2: "shipping", f3: "shipping"}},
	} {
		body["submit"] = true
		if code, d := h.do("POST", path, body); code != 400 {
			t.Errorf("%s: %d %v", name, code, d)
		}
	}
	if len(h.disp.submitted) != 0 {
		t.Fatalf("sent: %+v", h.disp.submitted)
	}
	code, d := h.do("POST", path, map[string]any{"explanation": "short", "file_ids": []string{f1, f2},
		"file_types": map[string]string{f1: "receipt", f2: "shipping"}, "submit": true})
	if code != 200 || len(h.disp.submitted) != 1 || h.disp.submitted[0].Files[1].Type != sdk.EvidenceShipping {
		t.Fatalf("submit: %d %v %+v", code, d, h.disp.submitted)
	}
}

// The provider may ask for more evidence. Old news, delivered late, must not reopen a dispute.
func TestReopenedForMoreEvidence(t *testing.T) {
	h := newHarness(t)
	id, apply := h.opened("dp_o")
	if code, d := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"explanation": "first", "submit": true}); code != 200 || d["status"] != "under_review" {
		t.Fatalf("submit: %d %v", code, d)
	}
	apply(sdk.DisputeNeedsResponse, time.Now().Add(-time.Hour))
	if _, d := h.do("GET", "/v1/disputes/"+id, nil); d["status"] != "under_review" {
		t.Fatalf("reopened by old news: %v", d)
	}
	apply(sdk.DisputeNeedsResponse, time.Now().Add(time.Hour))
	_, d := h.do("GET", "/v1/disputes/"+id, nil)
	if d["status"] != "needs_response" || d["evidence_submitted_at"] != nil || d["evidence"].(map[string]any)["evidence"].(map[string]any)["explanation"] != "first" {
		t.Fatalf("not reopened: %v", d)
	}
	if code, d := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"explanation": "second", "submit": true}); code != 200 || len(h.disp.submitted) != 2 {
		t.Fatalf("second answer: %d %v", code, d)
	}
	// An answered inquiry closes without a verdict.
	apply(sdk.DisputeWarningClosed, time.Now().Add(2*time.Hour))
	if _, d := h.do("GET", "/v1/disputes/"+id, nil); d["status"] != "warning_closed" || d["closed_at"] == nil {
		t.Fatalf("inquiry not closed: %v", d)
	}
}

// A dispute whose webhook never came is found in the provider's list.
func TestListDisputes(t *testing.T) {
	h := newHarness(t)
	connID, attID, _ := h.seed("fakedisp")
	plain, _, _ := h.seed("fakeplain")
	if err := h.svc.Poll(h.ctx); err != nil {
		t.Fatal(err)
	}
	if k := h.jobKeys(JobList); len(k) != 1 || k[0] != JobList+":"+connID {
		t.Fatalf("list jobs: %v", k)
	}
	h.disp.listed = []sdk.DisputeObservation{
		*obs("dp_foreign", sdk.PaymentRef{ProviderPaymentID: "not_ours"}, sdk.DisputeNeedsResponse, time.Time{}).Dispute,
		*obs("dp_missed", sdk.PaymentRef{AttemptID: attID}, sdk.DisputeNeedsResponse, h.now.Add(5*24*time.Hour)).Dispute,
	}
	if err := h.svc.List(h.ctx, h.s, connID); err != nil {
		t.Fatal(err)
	}
	if q := h.disp.queries; len(q) != 2 || q[1].Cursor != "1" || !q[0].From.Equal(h.now.AddDate(0, 0, -listDays)) {
		t.Fatalf("queries: %+v", q)
	}
	if ev := h.events(h.disputeID(connID, "dp_missed")); len(ev) != 1 || ev[0] != EventCreated {
		t.Fatalf("events: %v", ev)
	}
	if err := h.svc.List(h.ctx, h.s, plain); err != nil {
		t.Fatal(err)
	}
}
