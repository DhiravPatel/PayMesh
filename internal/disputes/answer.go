package disputes

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// answerTimeout bounds one evidence submission: every file is a request of its own.
const answerTimeout = 90 * time.Second

// answerRetry: at a provider that cannot be asked for a dispute's status, an unconfirmed answer
// may be sent again after this long (its adapter recognises an answer that did arrive).
const answerRetry = 5 * time.Minute

// Answer says how a dispute can be answered through PayMesh. Without Evidence or Accept the
// merchant does it in the provider's dashboard.
type Answer struct {
	Evidence       bool     `json:"evidence"`
	Accept         bool     `json:"accept"`
	FileTypes      []string `json:"file_types"`
	OneFilePerType bool     `json:"one_file_per_type"`
	FileRequired   bool     `json:"file_required"`
	MaxText        int      `json:"max_text"`
	MaxFileBytes   int64    `json:"max_file_bytes"` // all files together
	// DefenseReasons: the evidence needs one of GET /v1/disputes/{id}/defense_reasons and a document
	// type for each file (document_types).
	DefenseReasons bool `json:"defense_reasons"`
	// NoText: the provider takes documents only.
	NoText bool `json:"no_text"`
	// ContentTypes are the file types the provider takes (empty: all PayMesh accepts).
	ContentTypes []string `json:"content_types"`
}

// answer reads what the connection's provider offers. rules is never nil.
func (s *Service) answer(ctx context.Context, conn *registry.Conn) (a Answer, rules sdk.EvidenceRules) {
	if conn != nil && conn.Adapter != nil {
		if caps, err := s.reg.Capabilities(ctx, conn); err == nil && caps.Disputes != nil {
			_, submits := sdk.Optional[sdk.DisputeProvider](conn.Adapter.Provider)
			_, accepts := sdk.Optional[sdk.DisputeAccepter](conn.Adapter.Provider)
			a.Evidence = submits && caps.Disputes.API && caps.Disputes.Evidence
			a.Accept = accepts && caps.Disputes.Accept
			_, reasons := sdk.Optional[sdk.DefenseReasoner](conn.Adapter.Provider)
			a.DefenseReasons = reasons && caps.Disputes.Reasons
			if caps.Disputes.Rules != nil {
				rules = *caps.Disputes.Rules
			}
		}
	}
	if len(rules.FileTypes) == 0 {
		rules.FileTypes = sdk.EvidenceTypes
	}
	if rules.MaxBytes <= 0 || rules.MaxBytes > maxEvidenceBytes {
		rules.MaxBytes = maxEvidenceBytes
	}
	if rules.MaxText <= 0 {
		rules.MaxText = maxEvidenceText * maxEvidenceFields
	}
	a.FileTypes, a.OneFilePerType, a.FileRequired = rules.FileTypes, rules.OneFilePerType, rules.FileRequired
	a.MaxText, a.MaxFileBytes = rules.MaxText, rules.MaxBytes
	a.NoText, a.ContentTypes = rules.NoText, slices.Clone(rules.ContentTypes)
	if a.ContentTypes == nil {
		a.ContentTypes = []string{}
	}
	return a, rules
}

// withAnswer adds the answer options to a dispute that still needs one.
func (s *Service) withAnswer(ctx context.Context, sc db.Scope, d *Dispute) *Dispute {
	if open(d.Status) {
		conn, err := s.reg.Get(ctx, sc, d.ConnectionID)
		if err != nil {
			conn = nil
		}
		a, _ := s.answer(ctx, conn)
		d.Answer = &a
	}
	return d
}

// evidenceRequest is the body of POST /v1/disputes/{id}/evidence (IMPLEMENTATION_NOTES §8).
// Saving without submit keeps a draft: text fields are merged (null removes a field), and
// file_ids and file_types, when given, replace the saved ones.
type evidenceRequest struct {
	FileIDs   *[]string          `json:"file_ids"`
	FileTypes map[string]string  `json:"file_types"`
	Evidence  map[string]*string `json:"evidence"`
	// Explanation is shorthand for the evidence text field "explanation".
	Explanation *string `json:"explanation"`
	// DefenseReason and DocumentTypes are for providers that need them (Answer.DefenseReasons):
	// the reason's code, and the provider's document type of each file by file id. DocumentTypes,
	// when given, replaces the saved one; an empty defense_reason removes the saved one.
	DefenseReason *string           `json:"defense_reason"`
	DocumentTypes map[string]string `json:"document_types"`
	// Submit sends the evidence to the provider, which cannot be undone; the default saves a draft.
	Submit bool `json:"submit"`
	// HandledExternally records that the merchant answered in the provider's dashboard. Nothing
	// is sent.
	HandledExternally bool `json:"handled_externally"`
}

func checkEvidence(req evidenceRequest) error {
	for k, v := range req.Evidence {
		if !fieldNameRe.MatchString(k) {
			return apierr.Invalid("evidence."+k, "evidence field names are lower-case snake_case (at most 64 characters)")
		}
		if v == nil {
			continue
		}
		if len(*v) > maxEvidenceText {
			return apierr.Invalid("evidence."+k, "evidence text is limited to %d characters", maxEvidenceText)
		}
		if sdk.ContainsPAN(*v) {
			// REQ-PCI-001: never accept card numbers, whatever the field.
			return apierr.Invalid("evidence."+k, "evidence must not contain card numbers")
		}
	}
	if req.DefenseReason != nil && *req.DefenseReason != "" && !providerCodeRe.MatchString(*req.DefenseReason) {
		return apierr.Invalid("defense_reason", "defense_reason is a code from the dispute's defense_reasons")
	}
	for id, t := range req.DocumentTypes {
		if !providerCodeRe.MatchString(t) {
			return apierr.Invalid("document_types", "the document type of file %s is not a provider's document type code", id)
		}
	}
	for _, t := range req.FileTypes {
		if !slices.Contains(sdk.EvidenceTypes, t) {
			return apierr.Invalid("file_types", "unknown file type %q (one of %s)", t, strings.Join(sdk.EvidenceTypes, ", "))
		}
	}
	if req.FileIDs != nil {
		if len(*req.FileIDs) > maxEvidenceFiles {
			return apierr.Invalid("file_ids", "at most %d evidence files", maxEvidenceFiles)
		}
		seen := map[string]bool{}
		for _, f := range *req.FileIDs {
			if !strings.HasPrefix(f, ids.File) || len(f) > 80 || seen[f] {
				return apierr.Invalid("file_ids", "file_ids must be distinct %s... ids", ids.File)
			}
			seen[f] = true
		}
	}
	return nil
}

// checkFiles verifies that every file belongs to the caller's tenant and environment, was
// uploaded for dispute evidence, and has not expired. It returns their total size.
func checkFiles(ctx context.Context, tx db.Tx, sc db.Scope, fileIDs []string) (int64, map[string]string, error) {
	if len(fileIDs) == 0 {
		return 0, nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT id, size_bytes, coalesce(content_type, '') FROM files WHERE id = ANY($1) AND tenant_id=$2 AND environment=$3 AND purpose='dispute_evidence'
		AND (expires_at IS NULL OR expires_at > now())`, fileIDs, sc.TenantID, sc.Environment)
	if err != nil {
		return 0, nil, err
	}
	var total int64
	found := map[string]string{}
	for rows.Next() {
		var id, ct string
		var size int64
		if err := rows.Scan(&id, &size, &ct); err != nil {
			rows.Close()
			return 0, nil, err
		}
		total += size
		found[id] = ct
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, nil, err
	}
	for _, id := range fileIDs {
		if _, ok := found[id]; !ok {
			e := apierr.Missing("file", id)
			e.Param = "file_ids"
			e.Message += " (dispute evidence files are uploaded with purpose dispute_evidence)"
			return 0, nil, e
		}
	}
	return total, found, nil
}

// checkRules refuses evidence the provider has no place for, before anything is sent.
func checkRules(ev *Evidence, size int64, types map[string]string, rules sdk.EvidenceRules, reasons bool) error {
	if len(ev.Fields) == 0 && len(ev.FileIDs) == 0 && (!reasons || ev.DefenseReason == "") {
		return apierr.Invalid("evidence", "evidence is empty: add text fields or file_ids before submitting")
	}
	if rules.NoText && strings.TrimSpace(sdk.EvidenceText(ev.Fields)) != "" {
		return apierr.Invalid("evidence", "this provider takes documents only: put the text in a PDF and remove the text fields")
	}
	if reasons {
		if ev.DefenseReason == "" {
			return apierr.Invalid("defense_reason", "this provider needs a defense_reason: choose one of GET /v1/disputes/{id}/defense_reasons")
		}
		for _, id := range ev.FileIDs {
			if ev.DocumentTypes[id] == "" {
				return apierr.Invalid("document_types", "choose the provider's document type of file %s from the defence reason's documents", id)
			}
		}
	}
	if len(rules.ContentTypes) > 0 {
		for _, id := range ev.FileIDs {
			if ct := types[id]; !slices.Contains(rules.ContentTypes, ct) {
				return apierr.Invalid("file_ids", "this provider takes %s files only: file %s is %s", strings.Join(rules.ContentTypes, ", "), id, ct)
			}
		}
	}
	if rules.FileRequired && len(ev.FileIDs) == 0 && !reasons {
		return apierr.Invalid("file_ids", "this provider needs at least one document")
	}
	if n := utf8.RuneCountInString(sdk.EvidenceText(ev.Fields)); n > rules.MaxText {
		return apierr.Invalid("evidence", "this provider takes at most %d characters of text (you have %d)", rules.MaxText, n)
	}
	if size > rules.MaxBytes {
		return apierr.Invalid("file_ids", "this provider takes at most %d bytes of documents together (you have %d)", rules.MaxBytes, size)
	}
	seen := map[string]bool{}
	for _, id := range ev.FileIDs {
		t := ev.fileType(id)
		if !slices.Contains(rules.FileTypes, t) {
			return apierr.Invalid("file_types", "choose what file %s shows: this provider takes %s", id, strings.Join(rules.FileTypes, ", "))
		}
		if rules.OneFilePerType && seen[t] {
			return apierr.Invalid("file_types", "this provider takes one file of each type: there are two of type %s", t)
		}
		seen[t] = true
	}
	return nil
}

// draft merges a request into the saved evidence.
func draft(saved *Evidence, req evidenceRequest) (Evidence, error) {
	ev := Evidence{}
	if saved != nil {
		ev = *saved
	}
	ev.Fields, ev.FileTypes, ev.FileIDs = maps.Clone(ev.Fields), maps.Clone(ev.FileTypes), slices.Clone(ev.FileIDs)
	ev.DocumentTypes = maps.Clone(ev.DocumentTypes)
	if ev.Fields == nil {
		ev.Fields = map[string]string{}
	}
	if ev.FileIDs == nil {
		ev.FileIDs = []string{}
	}
	for k, v := range req.Evidence {
		if v == nil {
			delete(ev.Fields, k)
		} else {
			ev.Fields[k] = *v
		}
	}
	if len(ev.Fields) > maxEvidenceFields {
		return ev, apierr.Invalid("evidence", "at most %d evidence fields", maxEvidenceFields)
	}
	if req.FileIDs != nil {
		ev.FileIDs = slices.Clone(*req.FileIDs)
		maps.DeleteFunc(ev.FileTypes, func(id, _ string) bool { return !slices.Contains(ev.FileIDs, id) })
		maps.DeleteFunc(ev.DocumentTypes, func(id, _ string) bool { return !slices.Contains(ev.FileIDs, id) })
	}
	if req.DocumentTypes != nil {
		for id := range req.DocumentTypes {
			if !slices.Contains(ev.FileIDs, id) {
				return ev, apierr.Invalid("document_types", "file %s is not one of the file_ids", id)
			}
		}
		ev.DocumentTypes = maps.Clone(req.DocumentTypes)
	}
	if req.DefenseReason != nil {
		ev.DefenseReason = *req.DefenseReason
	}
	if req.FileTypes != nil {
		for id := range req.FileTypes {
			if !slices.Contains(ev.FileIDs, id) {
				return ev, apierr.Invalid("file_types", "file %s is not one of the file_ids", id)
			}
		}
		ev.FileTypes = maps.Clone(req.FileTypes)
	}
	return ev, nil
}

func (s *Service) evidence(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeDisputesWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Dispute)
	if err != nil {
		return err
	}
	var req evidenceRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Explanation != nil {
		if _, both := req.Evidence["explanation"]; both {
			return apierr.Invalid("explanation", "send explanation or evidence.explanation, not both")
		}
		if req.Evidence == nil {
			req.Evidence = map[string]*string{}
		}
		req.Evidence["explanation"] = req.Explanation
	}
	if err := checkEvidence(req); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)

	// Phase 1: save the draft, and for a submission claim it (evidence_submitted_at), so two
	// concurrent submissions can never both reach the provider.
	var d *Dispute
	var conn *registry.Conn
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if d, err = get(ctx, tx, sc, id, true); err != nil {
			return err
		}
		if !open(d.Status) {
			return apierr.Transition("evidence can only be added while the dispute needs a response (status %s)", d.Status)
		}
		// A merchant who answered in the provider's dashboard may say so while PayMesh still waits
		// for the provider.
		if !req.HandledExternally {
			if err := d.idle(); err != nil {
				return err
			}
			if d.EvidenceSubmittedAt != nil {
				return apierr.Transition("evidence for dispute %s was already submitted", id)
			}
		}
		ev, err := draft(d.Evidence, req)
		if err != nil {
			return err
		}
		size, types, err := checkFiles(ctx, tx, sc, ev.FileIDs)
		if err != nil {
			return err
		}
		details := map[string]any{"fields": slices.Sorted(maps.Keys(ev.Fields)), "file_ids": ev.FileIDs, "submit": req.Submit,
			"handled_externally": req.HandledExternally}
		if !req.Submit && !req.HandledExternally {
			if _, err := tx.Exec(ctx, `UPDATE disputes SET evidence=$2 WHERE id=$1 AND tenant_id=$3 AND environment=$4`,
				id, mustJSON(&ev), sc.TenantID, sc.Environment); err != nil {
				return err
			}
			_, err := audit.Write(ctx, tx, auditEvent(r, "dispute.evidence_saved", id, details))
			return err
		}
		if conn, err = s.reg.Get(ctx, sc, d.ConnectionID); err != nil {
			return err
		}
		now := s.now()
		ev.SubmittedBy = httpx.Principal(r).ActorID()
		if req.HandledExternally {
			ev.HandledExternally, ev.SubmissionPending, ev.AcceptPending, ev.AcceptedBy = true, nil, nil, ""
			next := *d
			next.Evidence, next.EvidenceSubmittedAt = &ev, stamp.Ptr(&now)
			if _, err := audit.Write(ctx, tx, auditEvent(r, "dispute.evidence_submitted", id, details)); err != nil {
				return err
			}
			return s.save(ctx, tx, conn, d, &next, map[string]any{"evidence_submitted_at": d.EvidenceSubmittedAt})
		}
		can, rules := s.answer(ctx, conn)
		if !can.Evidence {
			return notThroughAPI(conn, "send the evidence")
		}
		if err := checkRules(&ev, size, types, rules, can.DefenseReasons); err != nil {
			return err
		}
		if len(ev.FileIDs) > 0 && s.files == nil {
			return apierr.New("service_unavailable", "evidence files cannot be read on this server (no file store configured)")
		}
		ev.SubmissionPending = stamp.Ptr(&now)
		_, err = tx.Exec(ctx, `UPDATE disputes SET evidence=$2, evidence_submitted_at=$3 WHERE id=$1 AND tenant_id=$4 AND environment=$5`,
			id, mustJSON(&ev), now, sc.TenantID, sc.Environment)
		return err
	})
	if err != nil {
		return err
	}
	if req.Submit && !req.HandledExternally {
		if err := s.submit(r, conn, d.ID); err != nil {
			return err
		}
	}
	return s.reply(w, r, id)
}

// notThroughAPI refuses an answer PayMesh cannot deliver. It must never look delivered: the
// merchant would miss the deadline.
func notThroughAPI(conn *registry.Conn, what string) error {
	return apierr.New("capability_not_supported",
		"PayMesh cannot %s to %s: do it in the provider's dashboard, then send handled_externally: true to record it", what, conn.AdapterCode)
}

// idle refuses a new answer while the provider has not confirmed the last one.
func (d *Dispute) idle() error {
	if d.Evidence != nil && (d.Evidence.SubmissionPending != nil || d.Evidence.AcceptPending != nil) {
		return apierr.Transition("the last answer to dispute %s is awaiting the provider's confirmation", d.ID)
	}
	return nil
}

// claimedAfter reports an unconfirmed answer that was started after t.
func (d *Dispute) claimedAfter(t time.Time) bool {
	for _, p := range []*stamp.Time{d.Evidence.SubmissionPending, d.Evidence.AcceptPending} {
		if p != nil && p.After(t) {
			return true
		}
	}
	return false
}

func (s *Service) reply(w http.ResponseWriter, r *http.Request, id string) error {
	ctx, sc := r.Context(), httpx.Scope(r)
	d, err := s.load(ctx, sc, id)
	if err != nil {
		return err
	}
	httpx.OK(w, s.withAnswer(ctx, sc, d))
	return nil
}

func (s *Service) load(ctx context.Context, sc db.Scope, id string) (d *Dispute, err error) {
	err = s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		d, err = get(ctx, tx, sc, id, false)
		return err
	})
	return d, err
}

// submit sends claimed evidence to the provider and records the outcome (phase 2).
func (s *Service) submit(r *http.Request, conn *registry.Conn, id string) error {
	// The claim is made: a client that hangs up must not leave it half done.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), answerTimeout)
	defer cancel()
	sc := conn.Scope()
	d, err := s.load(ctx, sc, id)
	if err != nil {
		return s.release(r, conn, id, err)
	}
	req := sdk.EvidenceRequest{Ref: s.ref(ctx, sc, d), Text: d.Evidence.Fields, Reason: d.Evidence.DefenseReason}
	for _, fid := range d.Evidence.FileIDs {
		f, err := s.files.ReadFile(ctx, sc, fid)
		if err != nil {
			return s.release(r, conn, id, apierr.Internal(fmt.Errorf("read evidence file %s: %w", fid, err)))
		}
		f.Type, f.ProviderType = d.Evidence.fileType(fid), d.Evidence.DocumentTypes[fid]
		req.Files = append(req.Files, f)
	}
	dp, ok := sdk.Optional[sdk.DisputeProvider](conn.Adapter.Provider)
	if !ok {
		return s.release(r, conn, id, notThroughAPI(conn, "send the evidence"))
	}
	start := time.Now()
	obs, err := dp.SubmitEvidence(ctx, s.reg.SDKConn(conn), req)
	registry.ObserveCall(conn.AdapterCode, "submit_evidence", start, err)
	if err != nil {
		return s.failed(r, conn, id, "evidence", err)
	}
	return s.finish(r, conn, id, func(tx db.Tx, ctx context.Context, cur *Dispute, next *Dispute, ev *Evidence) (map[string]any, error) {
		ev.SubmissionPending = nil
		if obs.Status != "" && string(obs.Status) != cur.Status && sm.DisputeTransition(sdk.DisputeStatus(cur.Status), obs.Status) == nil {
			next.Status = string(obs.Status)
		}
		_, err := audit.Write(ctx, tx, auditEvent(r, "dispute.evidence_submitted", id, map[string]any{
			"fields": slices.Sorted(maps.Keys(ev.Fields)), "file_ids": ev.FileIDs, "provider_status": string(obs.Status)}))
		return map[string]any{"evidence_submitted_at": nil}, err
	})
}

// finish stores the provider's confirmation of an answer.
func (s *Service) finish(r *http.Request, conn *registry.Conn, id string,
	change func(tx db.Tx, ctx context.Context, cur, next *Dispute, ev *Evidence) (map[string]any, error)) error {
	ctx, sc := context.WithoutCancel(r.Context()), conn.Scope()
	return s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		cur, err := get(ctx, tx, sc, id, true)
		if err != nil {
			return err
		}
		next, ev := *cur, Evidence{FileIDs: []string{}, Fields: map[string]string{}}
		if cur.Evidence != nil {
			ev = *cur.Evidence
		}
		next.Evidence = &ev
		prev, err := change(tx, ctx, cur, &next, &ev)
		if err != nil {
			return err
		}
		if next.Status != cur.Status {
			prev["status"] = cur.Status
		}
		return s.save(ctx, tx, conn, cur, &next, prev)
	})
}

// failed handles an answer the provider did not confirm. A refusal releases the claim. Anything
// else may have arrived: the claim stays, so nothing is sent twice, and dispute.sync asks the
// provider.
func (s *Service) failed(r *http.Request, conn *registry.Conn, id, what string, err error) error {
	ctx, sc := context.WithoutCancel(r.Context()), conn.Scope()
	ae := sdk.AsAdapterError(err)
	syncAfter := 2 * time.Minute
	if s.statusByWebhook(ctx, conn) {
		syncAfter = answerRetry
	}
	if ae.ReachedProvider != sdk.ReachNo && !ae.NotProcessed {
		if qerr := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
			return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobSync, TenantID: sc.TenantID, Environment: sc.Environment,
				Payload: map[string]string{"dispute_id": id}, RunAt: s.now().Add(syncAfter), UniqueKey: JobSync + ":" + id})
		}); qerr != nil {
			s.log.Error("dispute: schedule sync after an unconfirmed answer", "dispute_id", id, "error", qerr)
		}
		if s.statusByWebhook(ctx, conn) {
			return apierr.New("provider_timeout", "the provider did not confirm the %s; if the dispute still needs a response in %s, send it again",
				what, answerRetry).Wrap(err)
		}
		return apierr.New("provider_timeout", "the provider did not confirm the %s; PayMesh will ask it for the dispute's status", what).Wrap(err)
	}
	var out *apierr.Error
	switch ae.Class {
	case sdk.ErrBadRequest, sdk.ErrNotFound:
		out = apierr.New("invalid_request", "the provider refused the %s%s", what, detail(conn, ae))
	case sdk.ErrAuthentication:
		out = apierr.New("credentials_invalid", "the provider refused the connection's credentials, or they may not manage disputes")
	case sdk.ErrUnsupported:
		out = apierr.New("capability_not_supported", "the provider does not take the %s through its API: answer in the provider's dashboard", what)
	default:
		out = apierr.New("provider_unavailable", "the provider could not take the %s; try again", what)
	}
	out.Provider = &apierr.ProviderInfo{Code: ae.Class.String(), ConnectionID: conn.ID, ProviderCode: conn.AdapterCode, RawCode: ae.ProviderCode}
	return s.release(r, conn, id, out.Wrap(err))
}

// release undoes the claim after a definitive failure and returns cause.
func (s *Service) release(r *http.Request, conn *registry.Conn, id string, cause error) error {
	ctx, sc := context.WithoutCancel(r.Context()), conn.Scope()
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		d, err := get(ctx, tx, sc, id, true)
		if err != nil || d.Evidence == nil {
			return err
		}
		action := "dispute.evidence_submission_failed"
		if d.Evidence.AcceptPending != nil {
			action = "dispute.accept_failed"
		}
		d.unclaim()
		if _, err := tx.Exec(ctx, `UPDATE disputes SET evidence=$2, evidence_submitted_at=$3 WHERE id=$1 AND tenant_id=$4 AND environment=$5`,
			id, mustJSON(d.Evidence), d.EvidenceSubmittedAt, sc.TenantID, sc.Environment); err != nil {
			return err
		}
		_, err = audit.Write(ctx, tx, auditEvent(r, action, id, map[string]any{"error": apiCode(cause)}))
		return err
	})
	if err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// unclaim takes back an answer that did not reach the provider.
func (d *Dispute) unclaim() {
	ev := *d.Evidence
	if ev.SubmissionPending != nil {
		ev.SubmittedBy, d.EvidenceSubmittedAt = "", nil
	}
	if ev.AcceptPending != nil {
		ev.AcceptedBy = ""
	}
	ev.SubmissionPending, ev.AcceptPending = nil, nil
	d.Evidence = &ev
}

func apiCode(err error) string {
	if ae, ok := apierr.As(err); ok {
		return ae.Code
	}
	return "internal_error"
}

// ref builds the provider reference of a dispute and its payment attempt.
func (s *Service) ref(ctx context.Context, sc db.Scope, d *Dispute) sdk.DisputeRef {
	ref := sdk.DisputeRef{ProviderDisputeID: d.ProviderDisputeID, Payment: sdk.PaymentRef{AttemptID: d.AttemptID,
		Amount: sdk.Money{Amount: d.Amount, Currency: d.Currency}}}
	_ = s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT provider_reference, coalesce(provider_payment_id,''), coalesce(provider_order_id,'')
			FROM payment_attempts WHERE id=$1 AND tenant_id=$2 AND environment=$3`, d.AttemptID, sc.TenantID, sc.Environment).
			Scan(&ref.Payment.ProviderReference, &ref.Payment.ProviderPaymentID, &ref.Payment.ProviderOrderID)
	})
	return ref
}

// accept concedes the dispute at the provider (03 §3.13 → accepted), or records that the
// merchant did so in the provider's dashboard.
func (s *Service) accept(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeDisputesWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Dispute)
	if err != nil {
		return err
	}
	var req struct {
		HandledExternally bool `json:"handled_externally"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	ctx, sc, actor := r.Context(), httpx.Scope(r), httpx.Principal(r).ActorID()
	var conn *registry.Conn
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		d, err := get(ctx, tx, sc, id, true)
		if err != nil {
			return err
		}
		if err := sm.DisputeTransition(sdk.DisputeStatus(d.Status), sdk.DisputeAccepted); err != nil {
			return apierr.Transition("a dispute in status %s cannot be accepted", d.Status)
		}
		if conn, err = s.reg.Get(ctx, sc, d.ConnectionID); err != nil {
			return err
		}
		ev, err := draft(d.Evidence, evidenceRequest{})
		if err != nil {
			return err
		}
		ev.AcceptedBy = actor
		if req.HandledExternally {
			ev.HandledExternally, ev.SubmissionPending, ev.AcceptPending = true, nil, nil
			next := *d
			next.Evidence, next.Status = &ev, string(sdk.DisputeAccepted)
			if _, err := audit.Write(ctx, tx, auditEvent(r, "dispute.accepted", id, map[string]any{"from": d.Status, "handled_externally": true})); err != nil {
				return err
			}
			return s.save(ctx, tx, conn, d, &next, map[string]any{"status": d.Status})
		}
		if !open(d.Status) {
			return apierr.Transition("a dispute in status %s cannot be accepted", d.Status)
		}
		if err := d.idle(); err != nil {
			return err
		}
		if can, _ := s.answer(ctx, conn); !can.Accept {
			return notThroughAPI(conn, "send the acceptance")
		}
		now := s.now()
		ev.AcceptPending = stamp.Ptr(&now)
		_, err = tx.Exec(ctx, `UPDATE disputes SET evidence=$2 WHERE id=$1 AND tenant_id=$3 AND environment=$4`,
			id, mustJSON(&ev), sc.TenantID, sc.Environment)
		return err
	})
	if err != nil {
		return err
	}
	if !req.HandledExternally {
		if err := s.acceptAtProvider(r, conn, id); err != nil {
			return err
		}
	}
	return s.reply(w, r, id)
}

func (s *Service) acceptAtProvider(r *http.Request, conn *registry.Conn, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer cancel()
	d, err := s.load(ctx, conn.Scope(), id)
	if err != nil {
		return s.release(r, conn, id, err)
	}
	da, ok := sdk.Optional[sdk.DisputeAccepter](conn.Adapter.Provider)
	if !ok {
		return s.release(r, conn, id, notThroughAPI(conn, "send the acceptance"))
	}
	start := time.Now()
	_, err = da.AcceptDispute(ctx, s.reg.SDKConn(conn), s.ref(ctx, conn.Scope(), d))
	registry.ObserveCall(conn.AdapterCode, "accept_dispute", start, err)
	if err != nil {
		return s.failed(r, conn, id, "acceptance", err)
	}
	return s.finish(r, conn, id, func(tx db.Tx, ctx context.Context, cur, next *Dispute, ev *Evidence) (map[string]any, error) {
		ev.AcceptPending = nil
		if cur.Status != string(sdk.DisputeAccepted) && sm.DisputeTransition(sdk.DisputeStatus(cur.Status), sdk.DisputeAccepted) == nil {
			next.Status = string(sdk.DisputeAccepted)
		}
		_, err := audit.Write(ctx, tx, auditEvent(r, "dispute.accepted", id, map[string]any{"from": cur.Status}))
		return map[string]any{}, err
	})
}

// reasonObject is one defence reason in GET /v1/disputes/{id}/defense_reasons.
type reasonObject struct {
	Object    string                `json:"object"`
	Code      string                `json:"code"`
	Satisfied bool                  `json:"satisfied"`
	Documents []sdk.DefenseDocument `json:"documents"`
}

// defenseReasons lists the provider's defence reasons for an open dispute (contract 2.10).
func (s *Service) defenseReasons(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeDisputesRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Dispute)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	d, err := s.load(ctx, sc, id)
	if err != nil {
		return err
	}
	if !open(d.Status) {
		return apierr.Transition("dispute %s no longer needs a response (status %s)", id, d.Status)
	}
	conn, err := s.reg.Get(ctx, sc, d.ConnectionID)
	if err != nil {
		return err
	}
	if a, _ := s.answer(ctx, conn); !a.DefenseReasons {
		return apierr.New("capability_not_supported", "the %s adapter has no defence reasons: answer with evidence text and files", conn.AdapterCode)
	}
	dr, _ := sdk.Optional[sdk.DefenseReasoner](conn.Adapter.Provider)
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	start := time.Now()
	reasons, err := dr.DefenseReasons(pctx, s.reg.SDKConn(conn), s.ref(ctx, sc, d))
	registry.ObserveCall(conn.AdapterCode, "defense_reasons", start, err)
	if err != nil {
		ae := sdk.AsAdapterError(err)
		var out *apierr.Error
		switch ae.Class {
		case sdk.ErrBadRequest, sdk.ErrNotFound:
			out = apierr.New("invalid_request", "the provider refused to list the dispute's defence reasons%s", detail(conn, ae))
		case sdk.ErrAuthentication:
			out = apierr.New("credentials_invalid", "the provider refused the connection's credentials, or they may not manage disputes")
		default:
			out = apierr.New("provider_unavailable", "the provider did not list the defence reasons; try again")
		}
		out.Provider = &apierr.ProviderInfo{Code: ae.Class.String(), ConnectionID: conn.ID, ProviderCode: conn.AdapterCode, RawCode: ae.ProviderCode}
		return out.Wrap(err)
	}
	data := make([]reasonObject, 0, len(reasons))
	for _, rs := range reasons {
		docs := rs.Documents
		if docs == nil {
			docs = []sdk.DefenseDocument{}
		}
		data = append(data, reasonObject{Object: "defense_reason", Code: rs.Code, Satisfied: rs.Satisfied, Documents: docs})
	}
	httpx.OK(w, map[string]any{"object": "list", "data": data, "has_more": false, "next_cursor": nil})
	return nil
}

// detail is the adapter's reason for a refusal, for the merchant. Only a message the adapter
// worded itself is shown: one that starts with "<adapter code>: ", as the adapters' own refusals
// do. Others (an HTTP error carrying a provider's description, which may echo request values, or
// a plugin's message) are left out.
func detail(conn *registry.Conn, ae *sdk.AdapterError) string {
	if ae == nil || ae.Err == nil {
		return ""
	}
	msg, own := strings.CutPrefix(ae.Err.Error(), conn.AdapterCode+": ")
	if !own || msg == "" || utf8.RuneCountInString(msg) > 300 {
		return ""
	}
	return ": " + msg
}
