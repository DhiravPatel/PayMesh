package adyen

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Dispute answers through the Disputes API [Verified 2026-12-09: https://docs.adyen.com/risk-management/
// disputes-api, its disputes-api-reference and dispute-notifications pages, and DisputeService-v30.json of
// github.com/Adyen/adyen-openapi].
//
//   - The API key needs the role "API dispute management".
//   - A defence is a reason code from retrieveApplicableDefenseReasons, the documents that reason asks
//     for (supplyDefenseDocument) and then defendDispute, which hands everything in. After that nothing
//     can be added.
//   - There is no call that returns a dispute's status: webhooks are the only source
//     (Disputes.StatusByWebhook), so GetDispute is never called.
//   - There is no idempotency key. A defence whose answer was lost is sent again; Adyen then answers
//     "Dispute already defended.", which means the first one arrived.
//   - The live host is taken from Adyen's Go library (DisputesEndpointLive) [Unverified on docs.adyen.com].

const (
	disputeTestBase = "https://ca-test.adyen.com/ca/services/DisputeService/v30"
	disputeLiveBase = "https://ca-live.adyen.com/ca/services/DisputeService/v30"
	// documentsMax bounds one supplyDefenseDocument request: the files, base64 encoded.
	documentsMax = 40 << 20
)

// Documented errorMessage values (disputes-api-reference). Only these are shown to the merchant:
// they are fixed texts that echo nothing from the request.
const msgAlreadyDefended = "Dispute already defended."

var disputeMessages = []string{
	"Dispute expired.", "Dispute is not defendable.", "Error retrieving dispute.", "Invalid disputePspReference provided.",
	"Accept dispute failed.", "Defend dispute failed.", msgAlreadyDefended, "Dispute defense period has ended.",
	"No defense reason code specified.", "No defense documents supplied.", "No content of defense document specified.",
	"No content type of defense document specified.", "No defense document type of defense document specified.",
	"Failed to store defense documents.", "Failed to validate defense documents.",
}

// Accepted content types and the size of one file (disputes-api, "Supply defense documents"). Some
// schemes take less (Diners and Discover 3 MB, Mexico 800 KB); Adyen then refuses the file.
var documentLimits = map[string]int64{
	"application/pdf": 2 << 20,
	"image/jpeg":      10 << 20,
	"image/tiff":      10 << 20,
}

var documentTypes = slices.Sorted(func(yield func(string) bool) {
	for k := range documentLimits {
		if !yield(k) {
			return
		}
	}
})

// requirementLevels maps Adyen's requirementLevel.
var requirementLevels = map[string]string{
	"Required": sdk.DocumentRequired, "OneOrMore": sdk.DocumentOneOrMore, "Optional": sdk.DocumentOptional,
	"AlternativeRequired": sdk.DocumentAlternative,
}

// evidenceRules: Adyen takes documents, no text.
func evidenceRules() *sdk.EvidenceRules {
	return &sdk.EvidenceRules{FileRequired: true, NoText: true, ContentTypes: slices.Clone(documentTypes)}
}

func disputeBase(conn sdk.Connection) string {
	if conn.Environment == sdk.EnvLive {
		return disputeLiveBase
	}
	return disputeTestBase
}

type disputeServiceResult struct {
	Success      bool   `json:"success"`
	ErrorMessage string `json:"errorMessage"`
}

// errAlreadyDefended marks Adyen's answer to a second defence.
var errAlreadyDefended = errors.New("adyen: dispute already defended")

// disputeCall POSTs to the Disputes API and decodes out, which must hold the disputeServiceResult.
// A refusal (success false) is a bad request that reached Adyen and changed nothing.
func (a *Adapter) disputeCall(ctx context.Context, conn sdk.Connection, op string, body any, out any, result func() disputeServiceResult) error {
	status, b, err := a.send(ctx, conn, outbound{method: http.MethodPost, url: disputeBase(conn) + "/" + op, body: body,
		cred: credAPIKey, max: maxBody})
	if err != nil {
		if r, ok := serviceResult(b); ok && !r.Success {
			return refused(r.ErrorMessage)
		}
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return sdk.ProtocolError(status, errors.New("adyen: unreadable disputes answer"))
	}
	if r := result(); !r.Success {
		return refused(r.ErrorMessage)
	}
	return nil
}

// serviceResult reads a disputeServiceResult from an error answer, if it is one.
func serviceResult(b []byte) (disputeServiceResult, bool) {
	var r struct {
		Result *disputeServiceResult `json:"disputeServiceResult"`
	}
	if json.Unmarshal(b, &r) != nil || r.Result == nil {
		return disputeServiceResult{}, false
	}
	return *r.Result, true
}

func refused(msg string) error {
	if msg == msgAlreadyDefended {
		return errAlreadyDefended
	}
	return disputeRefusal(msg)
}

// disputeRefusal is Adyen's refusal for the merchant: one of the documented texts, or a general one.
func disputeRefusal(msg string) *sdk.AdapterError {
	text := "the dispute service refused the request"
	if slices.Contains(disputeMessages, msg) {
		text = "Adyen: " + msg
	}
	return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, NotProcessed: true, Err: errors.New("adyen: " + text)}
}

func disputeRequest(conn sdk.Connection, ref sdk.DisputeRef) (map[string]any, error) {
	ma, err := merchantAccount(conn)
	if err != nil {
		return nil, err
	}
	if ref.ProviderDisputeID == "" {
		return nil, badRequest("dispute reference required")
	}
	return map[string]any{"disputePspReference": ref.ProviderDisputeID, "merchantAccountCode": ma}, nil
}

// DefenseReasons implements sdk.DefenseReasoner. A dispute that was defended has no reasons left.
func (a *Adapter) DefenseReasons(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) ([]sdk.DefenseReason, error) {
	reasons, err := a.defenseReasons(ctx, conn, ref)
	if errors.Is(err, errAlreadyDefended) {
		return nil, disputeRefusal(msgAlreadyDefended)
	}
	return reasons, err
}

func (a *Adapter) defenseReasons(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) ([]sdk.DefenseReason, error) {
	body, err := disputeRequest(conn, ref)
	if err != nil {
		return nil, err
	}
	var r struct {
		Result         disputeServiceResult `json:"disputeServiceResult"`
		DefenseReasons []struct {
			Code      string `json:"defenseReasonCode"`
			Satisfied bool   `json:"satisfied"`
			Documents []struct {
				Code        string `json:"defenseDocumentTypeCode"`
				Requirement string `json:"requirementLevel"`
				Available   bool   `json:"available"`
			} `json:"defenseDocumentTypes"`
		} `json:"defenseReasons"`
	}
	if err := a.disputeCall(ctx, conn, "retrieveApplicableDefenseReasons", body, &r,
		func() disputeServiceResult { return r.Result }); err != nil {
		return nil, err
	}
	out := make([]sdk.DefenseReason, 0, len(r.DefenseReasons))
	for _, d := range r.DefenseReasons {
		if d.Code == "" {
			continue
		}
		reason := sdk.DefenseReason{Code: d.Code, Satisfied: d.Satisfied, Documents: []sdk.DefenseDocument{}}
		for _, doc := range d.Documents {
			level, ok := requirementLevels[doc.Requirement]
			if doc.Code == "" {
				continue
			}
			if !ok {
				level = sdk.DocumentOptional // unknown level: never claimed as required by PayMesh; Adyen decides
			}
			reason.Documents = append(reason.Documents, sdk.DefenseDocument{Code: doc.Code, Requirement: level, Available: doc.Available})
		}
		out = append(out, reason)
	}
	return out, nil
}

// GetDispute implements sdk.DisputeProvider. Adyen has no such call (Disputes.StatusByWebhook).
func (a *Adapter) GetDispute(context.Context, sdk.Connection, sdk.DisputeRef) (sdk.DisputeObservation, error) {
	return sdk.DisputeObservation{}, unsupported("Adyen reports dispute status only in webhooks")
}

// checkDefense refuses, before anything is sent, a defence Adyen would refuse.
func checkDefense(reasons []sdk.DefenseReason, req sdk.EvidenceRequest) error {
	i := slices.IndexFunc(reasons, func(r sdk.DefenseReason) bool { return r.Code == req.Reason })
	if req.Reason == "" || i < 0 {
		return badRequest("choose one of the dispute's defence reasons")
	}
	reason := reasons[i]
	count := map[string]int{}
	alternative := false
	for _, f := range req.Files {
		j := slices.IndexFunc(reason.Documents, func(d sdk.DefenseDocument) bool { return d.Code == f.ProviderType })
		if j < 0 {
			return badRequest("%s is not a document type of the defence reason %s", printable(f.ProviderType), reason.Code)
		}
		limit, ok := documentLimits[f.ContentType]
		if !ok {
			return badRequest("Adyen takes PDF, JPEG and TIFF documents only")
		}
		if int64(len(f.Data)) > limit {
			return badRequest("Adyen takes %s documents of at most %d MB", f.ContentType, limit>>20)
		}
		count[f.ProviderType]++
		alternative = alternative || reason.Documents[j].Requirement == sdk.DocumentAlternative
	}
	for _, d := range reason.Documents {
		switch {
		case count[d.Code] > 1 && d.Requirement != sdk.DocumentOneOrMore:
			return badRequest("the defence reason %s takes one document of type %s", reason.Code, d.Code)
		case count[d.Code] == 0 && !d.Available && !reason.Satisfied && !alternative &&
			(d.Requirement == sdk.DocumentRequired || d.Requirement == sdk.DocumentOneOrMore):
			return badRequest("the defence reason %s needs a document of type %s", reason.Code, d.Code)
		}
	}
	return nil
}

// printable keeps a merchant-chosen code readable in an error.
func printable(s string) string {
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return -1
	}, s)
	if s == "" {
		return "(no document type)"
	}
	return s[:min(len(s), 64)]
}

// SubmitEvidence implements sdk.DisputeProvider: it checks the defence against the dispute's reasons,
// uploads the documents and defends the dispute. Each step before defendDispute changes nothing the
// merchant cannot replace, so their failures are reported as not submitted.
func (a *Adapter) SubmitEvidence(ctx context.Context, conn sdk.Connection, req sdk.EvidenceRequest) (sdk.DisputeObservation, error) {
	base, err := disputeRequest(conn, req.Ref)
	if err != nil {
		return sdk.DisputeObservation{}, err
	}
	defended := func() (sdk.DisputeObservation, error) {
		return sdk.DisputeObservation{ProviderDisputeID: req.Ref.ProviderDisputeID, Payment: req.Ref.Payment,
			Status: sdk.DisputeUnderReview, ObservedAt: conn.Now()}, nil
	}
	reasons, err := a.defenseReasons(ctx, conn, req.Ref)
	if errors.Is(err, errAlreadyDefended) {
		return defended()
	}
	if err != nil {
		return sdk.DisputeObservation{}, sdk.NotSubmitted(err)
	}
	if err := checkDefense(reasons, req); err != nil {
		return sdk.DisputeObservation{}, err
	}
	if len(req.Files) > 0 {
		docs := make([]map[string]string, 0, len(req.Files))
		size := 0
		for _, f := range req.Files {
			content := base64.StdEncoding.EncodeToString(f.Data)
			size += len(content)
			docs = append(docs, map[string]string{"content": content, "contentType": f.ContentType, "defenseDocumentTypeCode": f.ProviderType})
		}
		if size > documentsMax {
			return sdk.DisputeObservation{}, badRequest("the documents are larger than %d MB together", documentsMax>>20)
		}
		body := map[string]any{"defenseDocuments": docs}
		for k, v := range base {
			body[k] = v
		}
		var r struct {
			Result disputeServiceResult `json:"disputeServiceResult"`
		}
		err := a.disputeCall(ctx, conn, "supplyDefenseDocument", body, &r, func() disputeServiceResult { return r.Result })
		if errors.Is(err, errAlreadyDefended) {
			return defended()
		}
		if err != nil {
			// Documents are handed in only by defendDispute: an upload that may have arrived is
			// replaced by the next one.
			return sdk.DisputeObservation{}, sdk.NotSubmitted(err)
		}
	}
	body := map[string]any{"defenseReasonCode": req.Reason}
	for k, v := range base {
		body[k] = v
	}
	var r struct {
		Result disputeServiceResult `json:"disputeServiceResult"`
	}
	err = a.disputeCall(ctx, conn, "defendDispute", body, &r, func() disputeServiceResult { return r.Result })
	if err != nil && !errors.Is(err, errAlreadyDefended) {
		return sdk.DisputeObservation{}, err
	}
	return defended()
}

// AcceptDispute implements sdk.DisputeAccepter.
func (a *Adapter) AcceptDispute(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	body, err := disputeRequest(conn, ref)
	if err != nil {
		return sdk.DisputeObservation{}, err
	}
	var r struct {
		Result disputeServiceResult `json:"disputeServiceResult"`
	}
	if err := a.disputeCall(ctx, conn, "acceptDispute", body, &r, func() disputeServiceResult { return r.Result }); err != nil {
		if errors.Is(err, errAlreadyDefended) {
			return sdk.DisputeObservation{}, disputeRefusal(msgAlreadyDefended)
		}
		return sdk.DisputeObservation{}, err
	}
	return sdk.DisputeObservation{ProviderDisputeID: ref.ProviderDisputeID, Payment: ref.Payment, Status: sdk.DisputeAccepted,
		ObservedAt: conn.Now()}, nil
}

// disputeStatus refines the status of an event with additionalData.disputeStatus (dispute-
// notifications). The field is not signed, and Adyen defines "Pending" only for CHARGEBACK_REVERSED,
// so it never ends the time to respond: it may only say that a CHARGEBACK is over (Lost or Accepted).
// A dispute PayMesh defended that a later event reopens is answered "already defended" when sent again.
func disputeStatus(eventCode, status string, fallback sdk.DisputeStatus) sdk.DisputeStatus {
	if eventCode == "CHARGEBACK" && (status == "Lost" || status == "Accepted") {
		return sdk.DisputeLost
	}
	return fallback
}
