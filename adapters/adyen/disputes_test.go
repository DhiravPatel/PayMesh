package adyen

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures written from DisputeService-v30.json (github.com/Adyen/adyen-openapi) and the
// disputes-api pages, reviewed 2026-12-09; none were recorded against an Adyen account.

const disputePath = "/ca/services/DisputeService/v30/"

var reasonsOK = testkit.JSON(200, map[string]any{
	"disputeServiceResult": map[string]any{"success": true},
	"defenseReasons": []any{
		map[string]any{"defenseReasonCode": "GoodsOrServicesProvided", "satisfied": false, "defenseDocumentTypes": []any{
			map[string]any{"defenseDocumentTypeCode": "TIDorInvoice", "requirementLevel": "Required", "available": false},
			map[string]any{"defenseDocumentTypeCode": "ProofOfDelivery", "requirementLevel": "OneOrMore", "available": false},
			map[string]any{"defenseDocumentTypeCode": "DefenseMaterial", "requirementLevel": "Optional", "available": false},
			map[string]any{"defenseDocumentTypeCode": "Generic", "requirementLevel": "SomethingNew", "available": false},
		}},
		map[string]any{"defenseReasonCode": "SupplyDefenseMaterial", "satisfied": false, "defenseDocumentTypes": []any{
			map[string]any{"defenseDocumentTypeCode": "DefenseMaterial", "requirementLevel": "OneOrMore", "available": true},
		}},
	},
})

var resultOK = testkit.JSON(200, map[string]any{"disputeServiceResult": map[string]any{"success": true}})

func refusedWith(msg string) testkit.Route {
	return testkit.JSON(200, map[string]any{"disputeServiceResult": map[string]any{"success": false, "errorMessage": msg}})
}

func disputeRef() sdk.DisputeRef {
	return sdk.DisputeRef{ProviderDisputeID: "9915555555555555", Payment: sdk.PaymentRef{ProviderPaymentID: "8815555555555555"}}
}

func pdf(n int) []byte { return append([]byte("%PDF-1.7\n"), make([]byte, n)...) }

func evidence(files ...sdk.EvidenceFile) sdk.EvidenceRequest {
	return sdk.EvidenceRequest{Ref: disputeRef(), Reason: "GoodsOrServicesProvided", Files: files}
}

func doc(typ, ct string, data []byte) sdk.EvidenceFile {
	return sdk.EvidenceFile{Name: "f", Type: sdk.EvidenceReceipt, ProviderType: typ, ContentType: ct, Data: data}
}

func TestDefenseReasons(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", disputePath+"retrieveApplicableDefenseReasons", reasonsOK)
	got, err := New().DefenseReasons(context.Background(), newConn(ps), disputeRef())
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	b := jsonBody(t, lastCall(t, ps))
	if b["disputePspReference"] != "9915555555555555" || b["merchantAccountCode"] != testMA || lastCall(t, ps).Header.Get("X-API-Key") != testAPIKey {
		t.Fatalf("request %v", b)
	}
	d := got[0].Documents
	if got[0].Code != "GoodsOrServicesProvided" || len(d) != 4 || d[0].Requirement != sdk.DocumentRequired ||
		d[1].Requirement != sdk.DocumentOneOrMore || d[2].Requirement != sdk.DocumentOptional || d[3].Requirement != sdk.DocumentOptional {
		t.Fatalf("reason %+v", got[0])
	}
	if !got[1].Documents[0].Available {
		t.Fatal("available")
	}
}

func TestDisputeHosts(t *testing.T) {
	live := testkit.Conn(sdk.EnvLive, creds(), settings(), nil, nil)
	if disputeBase(newConn(nil)) != "https://ca-test.adyen.com/ca/services/DisputeService/v30" ||
		disputeBase(live) != "https://ca-live.adyen.com/ca/services/DisputeService/v30" {
		t.Fatal("dispute hosts")
	}
	for _, h := range []string{"ca-test.adyen.com"} {
		if !strings.Contains(strings.Join(manifest.EgressHosts[sdk.EnvTest], " "), h) {
			t.Fatalf("egress %s", h)
		}
	}
	if !strings.Contains(strings.Join(manifest.EgressHosts[sdk.EnvLive], " "), "ca-live.adyen.com") {
		t.Fatal("live egress")
	}
}

func TestSubmitEvidenceDefends(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", disputePath+"retrieveApplicableDefenseReasons", reasonsOK)
	ps.Handle("POST", disputePath+"supplyDefenseDocument", resultOK)
	ps.Handle("POST", disputePath+"defendDispute", resultOK)
	file := pdf(100)
	obs, err := New().SubmitEvidence(context.Background(), newConn(ps), evidence(
		doc("TIDorInvoice", "application/pdf", file), doc("ProofOfDelivery", "image/jpeg", []byte("jpeg")),
		doc("ProofOfDelivery", "image/tiff", []byte("tiff"))))
	if err != nil || obs.Status != sdk.DisputeUnderReview || obs.ProviderDisputeID != "9915555555555555" {
		t.Fatalf("%+v %v", obs, err)
	}
	cs := ps.Calls()
	if len(cs) != 3 || !strings.HasSuffix(cs[1].Path, "supplyDefenseDocument") || !strings.HasSuffix(cs[2].Path, "defendDispute") {
		t.Fatalf("calls %v", cs)
	}
	sup := jsonBody(t, cs[1])
	docs := sup["defenseDocuments"].([]any)
	first := docs[0].(map[string]any)
	if len(docs) != 3 || first["defenseDocumentTypeCode"] != "TIDorInvoice" || first["contentType"] != "application/pdf" ||
		first["content"] != base64.StdEncoding.EncodeToString(file) || sup["disputePspReference"] != "9915555555555555" {
		t.Fatalf("supply %v", sup)
	}
	if d := jsonBody(t, cs[2]); d["defenseReasonCode"] != "GoodsOrServicesProvided" || d["merchantAccountCode"] != testMA {
		t.Fatalf("defend %v", d)
	}
}

func TestSubmitEvidenceRefusedBeforeSending(t *testing.T) {
	big := pdf(2 << 20)
	for name, req := range map[string]sdk.EvidenceRequest{
		"no reason":           {Ref: disputeRef(), Files: []sdk.EvidenceFile{doc("TIDorInvoice", "application/pdf", pdf(1))}},
		"unknown reason":      {Ref: disputeRef(), Reason: "Nope", Files: []sdk.EvidenceFile{doc("TIDorInvoice", "application/pdf", pdf(1))}},
		"unknown document":    evidence(doc("TIDorInvoice", "application/pdf", pdf(1)), doc("ProofOfDelivery", "image/jpeg", nil), doc("Other", "application/pdf", pdf(1))),
		"png":                 evidence(doc("TIDorInvoice", "image/png", []byte("png")), doc("ProofOfDelivery", "image/jpeg", nil)),
		"pdf too large":       evidence(doc("TIDorInvoice", "application/pdf", big), doc("ProofOfDelivery", "image/jpeg", nil)),
		"required missing":    evidence(doc("ProofOfDelivery", "image/jpeg", nil)),
		"one or more missing": evidence(doc("TIDorInvoice", "application/pdf", pdf(1))),
		"two required":        evidence(doc("TIDorInvoice", "application/pdf", pdf(1)), doc("TIDorInvoice", "application/pdf", pdf(2)), doc("ProofOfDelivery", "image/jpeg", nil)),
		"two optional":        evidence(doc("TIDorInvoice", "application/pdf", pdf(1)), doc("ProofOfDelivery", "image/jpeg", nil), doc("DefenseMaterial", "application/pdf", pdf(1)), doc("DefenseMaterial", "application/pdf", pdf(2))),
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", disputePath+"retrieveApplicableDefenseReasons", reasonsOK)
		_, err := New().SubmitEvidence(context.Background(), newConn(ps), req)
		ae := adapterErr(t, err)
		if ae.Class != sdk.ErrBadRequest || !ae.NotProcessed || ps.CallCount("POST", disputePath+"supplyDefenseDocument") != 0 ||
			ps.CallCount("POST", disputePath+"defendDispute") != 0 {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestSubmitEvidenceAvailableDocument(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", disputePath+"retrieveApplicableDefenseReasons", reasonsOK)
	ps.Handle("POST", disputePath+"defendDispute", resultOK)
	// The only document of SupplyDefenseMaterial is available at Adyen already: no upload needed.
	req := sdk.EvidenceRequest{Ref: disputeRef(), Reason: "SupplyDefenseMaterial"}
	if _, err := New().SubmitEvidence(context.Background(), newConn(ps), req); err != nil {
		t.Fatal(err)
	}
	if ps.CallCount("POST", disputePath+"supplyDefenseDocument") != 0 || ps.CallCount("POST", disputePath+"defendDispute") != 1 {
		t.Fatal("calls")
	}
}

// stepServer answers every Disputes API call successfully except those in override (the testkit
// takes the first of two routes with the same path).
func stepServer(t *testing.T, override map[string]testkit.Route) *testkit.ProviderServer {
	ps := testkit.NewProviderServer(t)
	for step, ok := range map[string]testkit.Route{"retrieveApplicableDefenseReasons": reasonsOK, "supplyDefenseDocument": resultOK,
		"defendDispute": resultOK} {
		if r, found := override[step]; found {
			ok = r
		}
		ps.Handle("POST", disputePath+step, ok)
	}
	return ps
}

func TestSubmitEvidenceAlreadyDefended(t *testing.T) {
	// A defence whose answer was lost is sent again: "already defended" means the first arrived.
	for _, step := range []string{"retrieveApplicableDefenseReasons", "supplyDefenseDocument", "defendDispute"} {
		ps := stepServer(t, map[string]testkit.Route{step: refusedWith("Dispute already defended.")})
		obs, err := New().SubmitEvidence(context.Background(), newConn(ps),
			evidence(doc("TIDorInvoice", "application/pdf", pdf(1)), doc("ProofOfDelivery", "image/jpeg", []byte("j"))))
		if err != nil || obs.Status != sdk.DisputeUnderReview {
			t.Fatalf("%s: %+v %v", step, obs, err)
		}
	}
}

func TestSubmitEvidenceRefusals(t *testing.T) {
	ev := evidence(doc("TIDorInvoice", "application/pdf", pdf(1)), doc("ProofOfDelivery", "image/jpeg", []byte("j")))
	for _, c := range []struct {
		step, msg, want string
	}{
		{"supplyDefenseDocument", "Failed to validate defense documents.", "Adyen: Failed to validate defense documents."},
		{"defendDispute", "Dispute defense period has ended.", "Adyen: Dispute defense period has ended."},
		{"defendDispute", "Some text with 4111111111111111 in it", "the dispute service refused the request"},
	} {
		ps := stepServer(t, map[string]testkit.Route{c.step: refusedWith(c.msg)})
		_, err := New().SubmitEvidence(context.Background(), newConn(ps), ev)
		ae := adapterErr(t, err)
		// "adyen: " marks the adapter's own wording, which the core shows to the merchant.
		if ae.Class != sdk.ErrBadRequest || !ae.NotProcessed || ae.Err.Error() != "adyen: "+c.want {
			t.Fatalf("%s %q: %v", c.step, c.msg, err)
		}
	}
	// A defence that may have arrived is not reported as refused.
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", disputePath+"retrieveApplicableDefenseReasons", reasonsOK)
	ps.Handle("POST", disputePath+"supplyDefenseDocument", resultOK)
	ps.Handle("POST", disputePath+"defendDispute", testkit.JSON(500, map[string]any{"status": 500, "errorType": "internal"}))
	_, err := New().SubmitEvidence(context.Background(), newConn(ps), ev)
	if ae := adapterErr(t, err); ae.NotProcessed {
		t.Fatalf("500 on defend: %+v", ae)
	}
	// A 4xx with a service result is a refusal too.
	ps = testkit.NewProviderServer(t)
	ps.Handle("POST", disputePath+"retrieveApplicableDefenseReasons",
		testkit.JSON(422, map[string]any{"disputeServiceResult": map[string]any{"success": false, "errorMessage": "Dispute expired."}}))
	_, err = New().SubmitEvidence(context.Background(), newConn(ps), ev)
	if ae := adapterErr(t, err); ae.Class != sdk.ErrBadRequest || !strings.Contains(ae.Err.Error(), "Dispute expired.") {
		t.Fatalf("422: %v", err)
	}
}

func TestDefenseReasonsAfterDefence(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", disputePath+"retrieveApplicableDefenseReasons", refusedWith("Dispute already defended."))
	_, err := New().DefenseReasons(context.Background(), newConn(ps), disputeRef())
	if ae := adapterErr(t, err); ae.Class != sdk.ErrBadRequest || !strings.Contains(ae.Err.Error(), "Dispute already defended.") {
		t.Fatalf("%v", err)
	}
}

func TestAcceptDispute(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", disputePath+"acceptDispute", resultOK)
	obs, err := New().AcceptDispute(context.Background(), newConn(ps), disputeRef())
	if err != nil || obs.Status != sdk.DisputeAccepted || jsonBody(t, lastCall(t, ps))["disputePspReference"] != "9915555555555555" {
		t.Fatalf("%+v %v", obs, err)
	}
	ps = testkit.NewProviderServer(t)
	ps.Handle("POST", disputePath+"acceptDispute", refusedWith("Dispute is not defendable."))
	_, err = New().AcceptDispute(context.Background(), newConn(ps), disputeRef())
	if ae := adapterErr(t, err); ae.Class != sdk.ErrBadRequest || !ae.NotProcessed {
		t.Fatal(err)
	}
	if _, err := New().GetDispute(context.Background(), newConn(nil), disputeRef()); adapterErr(t, err).Class != sdk.ErrUnsupported {
		t.Fatal("GetDispute")
	}
}

func TestDisputeCapabilities(t *testing.T) {
	a := New()
	caps, err := a.Capabilities(context.Background(), newConn(nil))
	if err != nil {
		t.Fatal(err)
	}
	d := caps.Disputes
	if !d.API || !d.Evidence || !d.Accept || !d.Reasons || !d.StatusByWebhook || d.List || d.Rules == nil || !d.Rules.NoText ||
		!d.Rules.FileRequired || len(d.Rules.ContentTypes) != 3 || caps.Settlement == nil || !caps.Settlement.Reports {
		t.Fatalf("%+v %+v", d, caps.Settlement)
	}
	if err := sdk.CheckInterfaces(a, caps); err != nil {
		t.Fatal(err)
	}
}

func TestDisputeStatusFromWebhook(t *testing.T) {
	for _, c := range []struct {
		code, status string
		want         sdk.DisputeStatus
	}{
		{"NOTIFICATION_OF_CHARGEBACK", "Undefended", sdk.DisputeNeedsResponse},
		{"NOTIFICATION_OF_CHARGEBACK", "Pending", sdk.DisputeNeedsResponse}, // unsigned: never ends the time to respond
		{"CHARGEBACK", "Pending", sdk.DisputeNeedsResponse},
		{"CHARGEBACK", "Lost", sdk.DisputeLost},
		{"CHARGEBACK", "Accepted", sdk.DisputeLost},
		{"CHARGEBACK", "", sdk.DisputeNeedsResponse},
		{"REQUEST_FOR_INFORMATION", "Responded", sdk.DisputeWarningNeedsResponse},
		{"REQUEST_FOR_INFORMATION", "Unresponded", sdk.DisputeWarningNeedsResponse},
		{"SECOND_CHARGEBACK", "Pending", sdk.DisputeLost}, // never reopens
		{"PREARBITRATION_WON", "Lost", sdk.DisputeWon},    // signed event code wins
	} {
		it := defaultItem(c.code, "true")
		it.orig = "8815555555555555"
		it.extra = map[string]string{"disputeStatus": c.status}
		o := parseOne(t, newConn(nil), it)
		if o.Kind != sdk.ObsDispute || o.Dispute.Status != c.want {
			t.Fatalf("%s %s: %+v", c.code, c.status, o.Dispute)
		}
	}
}

func reportItem(name string) item {
	it := defaultItem("REPORT_AVAILABLE", "true")
	it.psp, it.ref, it.value, it.cur = name, "", 0, "EUR"
	it.reason = "https://evil.example/steal"
	return it
}

func reportConn(ps *testkit.ProviderServer) sdk.Connection {
	c := creds()
	c[credReportKey] = "REPORTKEYsecret"
	var hc = ps.Client()
	return testkit.Conn(sdk.EnvTest, c, settings(), hc, testkit.NewFakeClock(t0))
}

func TestReportAvailable(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	o := parseOne(t, reportConn(ps), reportItem("settlement_detail_report_batch_12.csv"))
	if o.Kind != sdk.ObsReport || o.Ignored || o.Report == nil || o.Report.Name != "settlement_detail_report_batch_12.csv" {
		t.Fatalf("%+v", o)
	}
	for name, c := range map[string]sdk.Connection{
		"settlement_detail_report_2026-12-04.csv":        reportConn(ps), // not a batch report
		"payments_accounting_report_2026_12_04.csv":      reportConn(ps),
		"../settlement_detail_report_batch_12.csv":       reportConn(ps),
		"settlement_detail_report_batch_12.csv":          newConn(ps), // no report key
		"settlement_detail_report_batch_12.csv/../x.csv": reportConn(ps),
	} {
		if o := parseOne(t, c, reportItem(name)); !o.Ignored {
			t.Fatalf("%s: %+v", name, o)
		}
	}
}

func TestFetchReport(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	csv := []byte("Company Account,Merchant Account\nX,PayMeshECOM\n")
	ps.Handle("GET", "/reports/download/MerchantAccount/", testkit.Raw(200, "text/csv", csv))
	conn := reportConn(ps)
	got, err := New().FetchReport(context.Background(), conn, "settlement_detail_report_batch_12.csv", 1<<20)
	if err != nil || string(got) != string(csv) {
		t.Fatalf("%q %v", got, err)
	}
	c := lastCall(t, ps)
	if c.Path != "/reports/download/MerchantAccount/PayMeshECOM/settlement_detail_report_batch_12.csv" || c.Header.Get("X-API-Key") != "REPORTKEYsecret" {
		t.Fatalf("%s %v", c.Path, c.Header)
	}
	if _, err := New().FetchReport(context.Background(), conn, "../../x.csv", 1<<20); adapterErr(t, err).Class != sdk.ErrBadRequest {
		t.Fatal("name")
	}
	if _, err := New().FetchReport(context.Background(), conn, "settlement_detail_report_batch_12.csv", 10); err == nil {
		t.Fatal("limit")
	}
	if _, err := New().FetchReport(context.Background(), newConn(ps), "settlement_detail_report_batch_12.csv", 1<<20); adapterErr(t, err).Class != sdk.ErrAuthentication {
		t.Fatal("no report key")
	}
	ps.Handle("GET", "/reports/download/MerchantAccount/PayMeshECOM/settlement_detail_report_batch_13", testkit.JSON(404, map[string]any{}))
	_, err = New().FetchReport(context.Background(), conn, "settlement_detail_report_batch_13.csv", 1<<20)
	if ae := adapterErr(t, err); ae.Class != sdk.ErrNotFound && ae.Class != sdk.ErrBadRequest {
		t.Fatalf("404: %v", err)
	}
	if reportLiveBase != "https://ca-live.adyen.com/reports/download/MerchantAccount/" || errors.Is(err, nil) {
		t.Fatal("live base")
	}
}

// brokenBody answers 200 and then fails while the file is read.
type brokenBody struct{}

func (brokenBody) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/csv"}}, Request: r,
		Body: io.NopCloser(io.MultiReader(strings.NewReader("Company Account,"), iotest.ErrReader(io.ErrUnexpectedEOF)))}, nil
}

// A download cut off half way may succeed next time: only a file over the limit is refused for good.
func TestFetchReportReadErrorIsRetryable(t *testing.T) {
	c := creds()
	c[credReportKey] = "REPORTKEYsecret"
	conn := testkit.Conn(sdk.EnvTest, c, settings(), &http.Client{Transport: brokenBody{}}, testkit.NewFakeClock(t0))
	_, err := New().FetchReport(context.Background(), conn, "settlement_detail_report_batch_12.csv", 1<<20)
	if ae := adapterErr(t, err); ae.Class == sdk.ErrBadRequest || ae.NotProcessed {
		t.Fatalf("a broken download must be retried: %+v", ae)
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/reports/download/MerchantAccount/", testkit.Raw(200, "text/csv", []byte("Company Account,Merchant Account\n")))
	_, err = New().FetchReport(context.Background(), reportConn(ps), "settlement_detail_report_batch_12.csv", 10)
	if ae := adapterErr(t, err); ae.Class != sdk.ErrBadRequest {
		t.Fatalf("too large: %+v", ae)
	}
}
