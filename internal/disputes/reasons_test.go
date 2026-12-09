package disputes

import (
	"context"
	"errors"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/registry"
)

// fakeReason is a provider like Adyen: evidence needs a defence reason and document types, takes
// no text, and dispute status comes only from webhooks (contract 2.10).
type fakeReason struct {
	fakeDisp
	reasons    []sdk.DefenseReason
	reasonsErr error
	gets       int
}

func (f *fakeReason) Capabilities(context.Context, sdk.Connection) (sdk.Capabilities, error) {
	return sdk.Capabilities{Methods: []sdk.MethodCapability{{Type: sdk.MethodCard, Flows: []string{"hosted"}}}, Currencies: []string{"INR"},
		Disputes: &sdk.DisputeCaps{Webhooks: true, API: true, Evidence: true, Accept: true, List: true, Reasons: true, StatusByWebhook: true,
			Rules: &sdk.EvidenceRules{FileRequired: true, NoText: true, ContentTypes: []string{"application/pdf", "image/jpeg"}}}}, nil
}

func (f *fakeReason) DefenseReasons(context.Context, sdk.Connection, sdk.DisputeRef) ([]sdk.DefenseReason, error) {
	return f.reasons, f.reasonsErr
}

func (f *fakeReason) GetDispute(context.Context, sdk.Connection, sdk.DisputeRef) (sdk.DisputeObservation, error) {
	f.gets++
	return sdk.DisputeObservation{}, errors.New("never called")
}

func (h *harness) openedOn(adapter, prov string) string {
	h.t.Helper()
	connID, attID, _ := h.seed(adapter)
	if err := h.svc.Apply(h.ctx, h.conn(connID), obs(prov, sdk.PaymentRef{AttemptID: attID}, sdk.DisputeNeedsResponse, h.now.Add(20*24*time.Hour))); err != nil {
		h.t.Fatal(err)
	}
	return h.disputeID(connID, prov)
}

func (h *harness) fileOf(ct string) string {
	h.t.Helper()
	id := ids.New(ids.File)
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `INSERT INTO files (id, tenant_id, environment, sha256, size_bytes, purpose, storage_ref, content_type)
			VALUES ($1,$2,'test',decode(md5($1),'hex'),600,'dispute_evidence',$1,$3)`, id, h.s.TenantID, ct)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	h.files[id] = sdk.EvidenceFile{Name: "a", ContentType: ct, Data: []byte("x")}
	return id
}

func TestDefenseReasons(t *testing.T) {
	h := newHarness(t)
	h.reason.reasons = []sdk.DefenseReason{{Code: "GoodsOrServicesProvided", Documents: []sdk.DefenseDocument{
		{Code: "TIDorInvoice", Requirement: sdk.DocumentRequired}}}}
	id := h.openedOn("fakereason", "dp_x")
	_, d := h.do("GET", "/v1/disputes/"+id, nil)
	if a := d["answer"].(map[string]any); a["defense_reasons"] != true || a["no_text"] != true || len(a["content_types"].([]any)) != 2 {
		t.Fatalf("answer %v", a)
	}
	code, d := h.do("GET", "/v1/disputes/"+id+"/defense_reasons", nil)
	data, _ := d["data"].([]any)
	if code != 200 || len(data) != 1 || data[0].(map[string]any)["code"] != "GoodsOrServicesProvided" ||
		data[0].(map[string]any)["documents"].([]any)[0].(map[string]any)["requirement"] != "required" {
		t.Fatalf("reasons: %d %v", code, d)
	}
	refusal := "fakereason: Adyen: Dispute expired." // as the Adyen adapter words a documented refusal
	h.reason.reasonsErr = &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, NotProcessed: true,
		Err: errors.New(refusal)}
	if code, d := h.do("GET", "/v1/disputes/"+id+"/defense_reasons", nil); code != 400 || d["error"].(map[string]any)["message"] !=
		"the provider refused to list the dispute's defence reasons: Adyen: Dispute expired." {
		t.Fatalf("refused: %d %v", code, d)
	}
	// Providers without reasons say so.
	other := h.openedOn("fakedisp", "dp_y")
	if code, _ := h.do("GET", "/v1/disputes/"+other+"/defense_reasons", nil); code == 200 {
		t.Fatal("fakedisp has no reasons")
	}

	pdf, png := h.fileOf("application/pdf"), h.fileOf("image/png")
	path := "/v1/disputes/" + id + "/evidence"
	for name, body := range map[string]map[string]any{
		"no reason":        {"file_ids": []string{pdf}, "document_types": map[string]string{pdf: "TIDorInvoice"}},
		"no document type": {"defense_reason": "GoodsOrServicesProvided", "file_ids": []string{pdf}},
		"text":             {"defense_reason": "GoodsOrServicesProvided", "file_ids": []string{pdf}, "document_types": map[string]string{pdf: "TIDorInvoice"}, "explanation": "hi"},
		"png":              {"defense_reason": "GoodsOrServicesProvided", "file_ids": []string{png}, "document_types": map[string]string{png: "TIDorInvoice"}},
		"bad code":         {"defense_reason": "Goods Or Services", "file_ids": []string{pdf}, "document_types": map[string]string{pdf: "TIDorInvoice"}},
		"foreign file":     {"defense_reason": "GoodsOrServicesProvided", "file_ids": []string{pdf}, "document_types": map[string]string{png: "TIDorInvoice"}},
	} {
		body["submit"] = true
		if code, d := h.do("POST", path, body); code != 400 {
			t.Errorf("%s: %d %v", name, code, d)
		}
	}
	if len(h.reason.submitted) != 0 {
		t.Fatalf("sent %+v", h.reason.submitted)
	}
	// A draft keeps the reason and types; the submission carries them to the adapter.
	if code, d := h.do("POST", path, map[string]any{"defense_reason": "GoodsOrServicesProvided", "file_ids": []string{pdf},
		"document_types": map[string]string{pdf: "TIDorInvoice"}}); code != 200 || d["evidence"].(map[string]any)["defense_reason"] != "GoodsOrServicesProvided" {
		t.Fatalf("draft: %d %v", code, d)
	}
	code, d = h.do("POST", path, map[string]any{"submit": true})
	if code != 200 || d["status"] != "under_review" || len(h.reason.submitted) != 1 {
		t.Fatalf("submit: %d %v", code, d)
	}
	sent := h.reason.submitted[0]
	if sent.Reason != "GoodsOrServicesProvided" || len(sent.Files) != 1 || sent.Files[0].ProviderType != "TIDorInvoice" {
		t.Fatalf("sent %+v", sent)
	}
}

// Adyen cannot be asked for a dispute's status: an unconfirmed answer is released after a while
// so it can be sent again, and GetDispute is never called.
func TestUnconfirmedAnswerWithoutStatusAPI(t *testing.T) {
	h := newHarness(t)
	h.reason.reasons = []sdk.DefenseReason{{Code: "R", Documents: []sdk.DefenseDocument{}}}
	id := h.openedOn("fakereason", "dp_u")
	h.reason.submitErr = &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("timeout")}
	if code, d := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"defense_reason": "R", "submit": true}); code != 504 {
		t.Fatalf("unconfirmed: %d %v", code, d)
	}
	if code, _ := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"defense_reason": "R", "submit": true}); code != 409 {
		t.Fatal("second answer while unconfirmed")
	}
	err := h.svc.Sync(h.ctx, h.s, id)
	if !isRetryAfter(err) {
		t.Fatalf("early sync: %v", err)
	}
	h.now = h.now.Add(answerRetry + time.Second)
	if err := h.svc.Sync(h.ctx, h.s, id); err != nil {
		t.Fatal(err)
	}
	h.reason.submitErr = nil
	if code, d := h.do("POST", "/v1/disputes/"+id+"/evidence", map[string]any{"defense_reason": "R", "submit": true}); code != 200 ||
		d["status"] != "under_review" {
		t.Fatalf("again: %d %v", code, d)
	}
	if h.reason.gets != 0 {
		t.Fatal("GetDispute was called")
	}
}

func isRetryAfter(err error) bool {
	var ra *jobs.RetryAfter
	return errors.As(err, &ra)
}

// Only an adapter's own wording reaches the merchant: a provider's free text (which may echo request
// values) or a plugin's message is left out.
func TestRefusalDetail(t *testing.T) {
	conn := &registry.Conn{AdapterCode: "razorpay"}
	for msg, want := range map[string]string{
		"razorpay: choose one of the dispute's defence reasons":              ": choose one of the dispute's defence reasons",
		"razorpay submit_evidence: http 400: customer jane@example.com said": "",
		"plugin: provider said: card 4111 1111 1111 1111 is fine":            "",
		"razorpay: ": "",
	} {
		ae := &sdk.AdapterError{Class: sdk.ErrBadRequest, Err: errors.New(msg)}
		if got := detail(conn, ae); got != want {
			t.Errorf("%q: got %q, want %q", msg, got, want)
		}
	}
}
