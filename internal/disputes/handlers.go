package disputes

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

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

// Evidence limits.
const (
	maxEvidenceFiles  = 20
	maxEvidenceFields = 50
	maxEvidenceText   = 20000
)

var fieldNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Routes registers the handlers.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/disputes", s.list)
	httpx.Route(m, "GET /v1/disputes/{id}", s.get)
	httpx.Route(m, "POST /v1/disputes/{id}/evidence", s.evidence)
	httpx.Route(m, "POST /v1/disputes/{id}/accept", s.accept)
}

func auditEvent(r *http.Request, action, id string, details map[string]any) audit.Event {
	p := httpx.Principal(r)
	e := audit.Event{TenantID: p.TenantID, Environment: p.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(),
		Action: action, ObjectType: "dispute", ObjectID: id, Details: details, RequestID: httpx.RequestID(r.Context())}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		e.IP = ip.String()
	}
	return e
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeDisputesRead); err != nil {
		return err
	}
	page, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	from, to, err := httpx.TimeRange(r, "created")
	if err != nil {
		return err
	}
	q := r.URL.Query()
	sc := httpx.Scope(r)
	where := []string{"d.tenant_id = $1", "d.environment = $2"}
	args := []any{sc.TenantID, sc.Environment}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if st := q.Get("status"); st != "" {
		if !statuses[sdk.DisputeStatus(st)] {
			return apierr.Invalid("status", "unknown dispute status %q", st)
		}
		where = append(where, "d.status = "+arg(st))
	}
	for _, f := range []struct{ param, col, prefix string }{
		{"payment_id", "d.payment_id", ids.Payment}, {"connection_id", "d.connection_id", ids.Connection},
	} {
		if v := q.Get(f.param); v != "" {
			if !strings.HasPrefix(v, f.prefix) || len(v) > 80 {
				return apierr.Invalid(f.param, "%s must be a %s... id", f.param, f.prefix)
			}
			where = append(where, f.col+" = "+arg(v))
		}
	}
	if from != nil {
		where = append(where, "d.created_at >= "+arg(*from))
	}
	if to != nil {
		where = append(where, "d.created_at <= "+arg(*to))
	}
	if page.StartingAfter != "" {
		// Keyset pagination on (created_at, id) descending.
		where = append(where, fmt.Sprintf("(d.created_at, d.id) < (SELECT created_at, id FROM disputes WHERE id = %s AND tenant_id = $1 AND environment = $2)",
			arg(page.StartingAfter)))
	}
	query := `SELECT ` + columns + fromClause + ` WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY d.created_at DESC, d.id DESC LIMIT ` + arg(page.Limit+1)
	out := []*Dispute{}
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		if page.StartingAfter != "" {
			var ok bool
			if err := tx.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM disputes WHERE id=$1 AND tenant_id=$2 AND environment=$3)`,
				page.StartingAfter, sc.TenantID, sc.Environment).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return apierr.Invalid("starting_after", "no such dispute: '%s'", page.StartingAfter)
			}
		}
		rows, err := tx.Query(r.Context(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, err := scan(rows)
			if err != nil {
				return err
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	hasMore := len(out) > page.Limit
	if hasMore {
		out = out[:page.Limit]
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, hasMore, next)
	return nil
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeDisputesRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Dispute)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var d *Dispute
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		d, err = get(r.Context(), tx, sc, id, false)
		return err
	})
	if err != nil {
		return err
	}
	httpx.OK(w, d)
	return nil
}

// evidenceRequest is the body of POST /v1/disputes/{id}/evidence (IMPLEMENTATION_NOTES §8).
// Saving without submit keeps a draft: text fields are merged (null removes a field) and
// file_ids, when given, replace the list.
type evidenceRequest struct {
	FileIDs  *[]string          `json:"file_ids"`
	Evidence map[string]*string `json:"evidence"`
	// Explanation is shorthand for the evidence text field "explanation".
	Explanation *string `json:"explanation"`
	// Submit sends the evidence to the provider, which cannot be undone; the default saves a draft.
	Submit bool `json:"submit"`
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
	actor := httpx.Principal(r).ActorID()

	// Phase 1: save the draft, and for a submission claim it (evidence_submitted_at), so two
	// concurrent submissions can never both reach the provider.
	var d *Dispute
	var conn *registry.Conn
	var provider sdk.DisputeProvider
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if d, err = get(ctx, tx, sc, id, true); err != nil {
			return err
		}
		if !open(d.Status) {
			return apierr.Transition("evidence can only be added while the dispute needs a response (status %s)", d.Status)
		}
		if d.EvidenceSubmittedAt != nil {
			return apierr.Transition("evidence for dispute %s was already submitted", id)
		}
		ev := Evidence{Fields: map[string]string{}, FileIDs: []string{}}
		if d.Evidence != nil {
			ev = *d.Evidence
			ev.Fields = maps.Clone(ev.Fields)
			if ev.Fields == nil {
				ev.Fields = map[string]string{}
			}
		}
		for k, v := range req.Evidence {
			if v == nil {
				delete(ev.Fields, k)
			} else {
				ev.Fields[k] = *v
			}
		}
		if len(ev.Fields) > maxEvidenceFields {
			return apierr.Invalid("evidence", "at most %d evidence fields", maxEvidenceFields)
		}
		if req.FileIDs != nil {
			if err := checkFiles(ctx, tx, sc, *req.FileIDs); err != nil {
				return err
			}
			ev.FileIDs = slices.Clone(*req.FileIDs)
		}
		next := *d
		next.Evidence = &ev
		details := map[string]any{"fields": slices.Sorted(maps.Keys(ev.Fields)), "file_ids": ev.FileIDs, "submit": req.Submit}
		if !req.Submit {
			if _, err := tx.Exec(ctx, `UPDATE disputes SET evidence=$2 WHERE id=$1 AND tenant_id=$3 AND environment=$4`,
				id, mustJSON(&ev), sc.TenantID, sc.Environment); err != nil {
				return err
			}
			_, err := audit.Write(ctx, tx, auditEvent(r, "dispute.evidence_saved", id, details))
			return err
		}
		if len(ev.Fields) == 0 && len(ev.FileIDs) == 0 {
			return apierr.Invalid("evidence", "evidence is empty: add text fields or file_ids before submitting")
		}
		if conn, err = s.reg.Get(ctx, sc, d.ConnectionID); err != nil {
			return err
		}
		now := s.now()
		next.EvidenceSubmittedAt = stamp.Ptr(&now)
		ev.SubmittedBy = actor
		if provider = s.evidenceProvider(ctx, conn); provider == nil {
			// No evidence API: the merchant responds in the provider dashboard and PayMesh
			// records that it was handled externally (08 §8.3).
			ev.HandledExternally = true
			if _, err := audit.Write(ctx, tx, auditEvent(r, "dispute.evidence_submitted", id, details)); err != nil {
				return err
			}
			return s.save(ctx, tx, conn, d, &next, map[string]any{"evidence_submitted_at": nil})
		}
		if len(ev.FileIDs) > 0 && s.files == nil {
			return apierr.New("service_unavailable", "evidence files cannot be read on this server (no file store configured)")
		}
		ev.SubmissionPending = &now
		_, err := tx.Exec(ctx, `UPDATE disputes SET evidence=$2, evidence_submitted_at=$3 WHERE id=$1 AND tenant_id=$4 AND environment=$5`,
			id, mustJSON(&ev), now, sc.TenantID, sc.Environment)
		return err
	})
	if err != nil {
		return err
	}
	if req.Submit && provider != nil {
		if err := s.submit(r, conn, provider, d.ID); err != nil {
			return err
		}
	}
	err = s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		d, err = get(ctx, tx, sc, id, false)
		return err
	})
	if err != nil {
		return err
	}
	httpx.OK(w, d)
	return nil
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
// uploaded for dispute evidence, and has not expired.
func checkFiles(ctx context.Context, tx db.Tx, sc db.Scope, fileIDs []string) error {
	if len(fileIDs) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT id FROM files WHERE id = ANY($1) AND tenant_id=$2 AND environment=$3 AND purpose='dispute_evidence'
		AND (expires_at IS NULL OR expires_at > now())`, fileIDs, sc.TenantID, sc.Environment)
	if err != nil {
		return err
	}
	found := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		found[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range fileIDs {
		if !found[id] {
			e := apierr.Missing("file", id)
			e.Param = "file_ids"
			e.Message += " (dispute evidence files are uploaded with purpose dispute_evidence)"
			return e
		}
	}
	return nil
}

// evidenceProvider returns the adapter's dispute API when the connection declares evidence
// submission (Capabilities.Disputes.Evidence), else nil.
func (s *Service) evidenceProvider(ctx context.Context, conn *registry.Conn) sdk.DisputeProvider {
	if conn.Adapter == nil {
		return nil
	}
	dp, ok := conn.Adapter.Provider.(sdk.DisputeProvider)
	if !ok {
		return nil
	}
	caps, err := s.reg.Capabilities(ctx, conn)
	if err != nil || caps.Disputes == nil || !caps.Disputes.API || !caps.Disputes.Evidence {
		return nil
	}
	return dp
}

// submit sends claimed evidence to the provider and records the outcome (phase 2).
func (s *Service) submit(r *http.Request, conn *registry.Conn, dp sdk.DisputeProvider, id string) error {
	ctx, sc := r.Context(), conn.Scope()
	var d *Dispute
	if err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		d, err = get(ctx, tx, sc, id, false)
		return err
	}); err != nil {
		return err
	}
	req := sdk.EvidenceRequest{Ref: s.ref(ctx, sc, d), Text: d.Evidence.Fields}
	for _, fid := range d.Evidence.FileIDs {
		f, err := s.files.ReadFile(ctx, sc, fid)
		if err != nil {
			return s.release(r, conn, id, apierr.Internal(fmt.Errorf("read evidence file %s: %w", fid, err)))
		}
		req.Files = append(req.Files, f)
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	start := time.Now()
	obs, err := dp.SubmitEvidence(pctx, s.reg.SDKConn(conn), req)
	registry.ObserveCall(conn.AdapterCode, "submit_evidence", start, err)
	if err != nil {
		ae := sdk.AsAdapterError(err)
		definitive := ae.ReachedProvider == sdk.ReachNo || ae.NotProcessed
		if !definitive {
			// The provider may have accepted the evidence: keep the claim (no second
			// submission) and ask the provider shortly (dispute.sync).
			if qerr := s.db.Tenant(context.WithoutCancel(ctx), sc, func(tx db.Tx) error {
				return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobSync, TenantID: sc.TenantID, Environment: sc.Environment,
					Payload: map[string]string{"dispute_id": id}, RunAt: s.now().Add(time.Minute), UniqueKey: JobSync + ":" + id})
			}); qerr != nil {
				s.log.Error("dispute: schedule sync after uncertain submission", "dispute_id", id, "error", qerr)
			}
			return apierr.New("provider_timeout", "the provider did not confirm the evidence submission; the dispute will be refreshed from the provider").Wrap(err)
		}
		var out *apierr.Error
		switch ae.Class {
		case sdk.ErrBadRequest, sdk.ErrNotFound:
			out = apierr.New("invalid_request", "the provider rejected the evidence submission")
		case sdk.ErrAuthentication:
			out = apierr.New("credentials_invalid", "the provider rejected the connection credentials")
		case sdk.ErrUnsupported:
			out = apierr.New("capability_not_supported", "the provider does not accept evidence through its API")
		default:
			out = apierr.New("provider_unavailable", "the provider could not take the evidence; retry later")
		}
		out.Provider = &apierr.ProviderInfo{Code: ae.Class.String(), ConnectionID: conn.ID, ProviderCode: conn.AdapterCode, RawCode: ae.ProviderCode}
		return s.release(r, conn, id, out.Wrap(err))
	}
	return s.db.Tenant(context.WithoutCancel(ctx), sc, func(tx db.Tx) error {
		cur, err := get(ctx, tx, sc, id, true)
		if err != nil {
			return err
		}
		next := *cur
		ev := *cur.Evidence
		ev.SubmissionPending = nil
		next.Evidence = &ev
		if obs.Status != "" && string(obs.Status) != cur.Status && sm.DisputeTransition(sdk.DisputeStatus(cur.Status), obs.Status) == nil {
			next.Status = string(obs.Status)
		}
		if _, err := audit.Write(ctx, tx, auditEvent(r, "dispute.evidence_submitted", id, map[string]any{
			"fields": slices.Sorted(maps.Keys(ev.Fields)), "file_ids": ev.FileIDs, "provider_status": string(obs.Status)})); err != nil {
			return err
		}
		prev := map[string]any{"evidence_submitted_at": nil}
		if next.Status != cur.Status {
			prev["status"] = cur.Status
		}
		return s.save(ctx, tx, conn, cur, &next, prev)
	})
}

// release undoes the submission claim after a definitive failure and returns cause.
func (s *Service) release(r *http.Request, conn *registry.Conn, id string, cause error) error {
	ctx, sc := context.WithoutCancel(r.Context()), conn.Scope()
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		d, err := get(ctx, tx, sc, id, true)
		if err != nil {
			return err
		}
		ev := Evidence{}
		if d.Evidence != nil {
			ev = *d.Evidence
		}
		ev.SubmissionPending, ev.SubmittedBy = nil, ""
		if _, err := tx.Exec(ctx, `UPDATE disputes SET evidence=$2, evidence_submitted_at=NULL WHERE id=$1 AND tenant_id=$3 AND environment=$4`,
			id, mustJSON(&ev), sc.TenantID, sc.Environment); err != nil {
			return err
		}
		_, err = audit.Write(ctx, tx, auditEvent(r, "dispute.evidence_submission_failed", id, map[string]any{"error": apiCode(cause)}))
		return err
	})
	if err != nil {
		return errors.Join(cause, err)
	}
	return cause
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

// accept records that the merchant concedes the dispute (03 §3.13 → accepted).
//
// Adapter contract 2.0 has no "accept dispute" operation, so this records the merchant's
// decision in PayMesh only; at providers that need an explicit acceptance the merchant
// accepts in the provider dashboard (most treat an unanswered dispute as accepted when
// evidence_due_by passes).
func (s *Service) accept(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeDisputesWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Dispute)
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var d *Dispute
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if d, err = get(ctx, tx, sc, id, true); err != nil {
			return err
		}
		if err := sm.DisputeTransition(sdk.DisputeStatus(d.Status), sdk.DisputeAccepted); err != nil {
			return apierr.Transition("a dispute in status %s cannot be accepted", d.Status)
		}
		if d.Evidence != nil && d.Evidence.SubmissionPending != nil {
			return apierr.Transition("an evidence submission for dispute %s is awaiting the provider's answer", id)
		}
		conn, err := s.reg.Get(ctx, sc, d.ConnectionID)
		if err != nil {
			return err
		}
		next := *d
		ev := Evidence{FileIDs: []string{}, Fields: map[string]string{}}
		if d.Evidence != nil {
			ev = *d.Evidence
		}
		ev.AcceptedBy = httpx.Principal(r).ActorID()
		next.Evidence, next.Status = &ev, string(sdk.DisputeAccepted)
		if _, err := audit.Write(ctx, tx, auditEvent(r, "dispute.accepted", id, map[string]any{"from": d.Status})); err != nil {
			return err
		}
		return s.save(ctx, tx, conn, d, &next, map[string]any{"status": d.Status})
	})
	if err != nil {
		return err
	}
	httpx.OK(w, d)
	return nil
}
