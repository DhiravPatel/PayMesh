package recon

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
)

// Routes registers the reconciliation admin API (04 §4.11.5).
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/admin/reconciliation/runs", s.handleCreate)
	httpx.Route(m, "GET /v1/admin/reconciliation/runs", s.handleList)
	httpx.Route(m, "GET /v1/admin/reconciliation/runs/{id}", s.handleGet)
	httpx.Route(m, "GET /v1/admin/reconciliation/runs/{id}/items", s.handleItems)
	httpx.Route(m, "POST /v1/admin/reconciliation/items/{id}/resolve", s.handleResolve)
	httpx.Route(m, "GET /v1/admin/reconciliation/fee_audit", s.handleFeeAudit)
	s.settlementRoutes(m)
}

func actorOf(r *http.Request) Actor {
	p := httpx.Principal(r)
	a := Actor{Type: audit.ActorSystem, RequestID: httpx.RequestID(r.Context())}
	if p != nil {
		a.Type, a.ID = p.ActorType(), p.ActorID()
	}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		a.IP = ip.String()
	}
	return a
}

// parseDay accepts a calendar date (YYYY-MM-DD) or an RFC 3339 time; the UTC date is used.
func parseDay(v, param string) (time.Time, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, apierr.Invalid(param, "%s is required", param)
	}
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		return t, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, apierr.Invalid(param, "%s must be a date (YYYY-MM-DD) or an RFC 3339 time", param)
	}
	return utcDate(t), nil
}

type createRequest struct {
	ConnectionID string `json:"connection_id"`
	Source       string `json:"source"`
	FileID       string `json:"file_id"`
	PeriodStart  string `json:"period_start"`
	PeriodEnd    string `json:"period_end"`
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeReconWrite); err != nil {
		return err
	}
	var req createRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if !ids.Valid(req.ConnectionID, ids.Connection) {
		return apierr.Invalid("connection_id", "connection_id must be a connection id")
	}
	if req.FileID != "" && !ids.Valid(req.FileID, ids.File) {
		return apierr.Invalid("file_id", "file_id must be a file id")
	}
	start, err := parseDay(req.PeriodStart, "period_start")
	if err != nil {
		return err
	}
	end, err := parseDay(req.PeriodEnd, "period_end")
	if err != nil {
		return err
	}
	a := actorOf(r)
	run, err := s.CreateRun(r.Context(), httpx.Scope(r), CreateParams{ConnectionID: req.ConnectionID, Source: req.Source,
		FileID: req.FileID, PeriodStart: start, PeriodEnd: end, CreatedBy: a.ID,
		Audit: &audit.Event{ActorType: a.Type, ActorID: a.ID, Action: "reconciliation_run.created", IP: a.IP, RequestID: a.RequestID,
			Details: map[string]any{"connection_id": req.ConnectionID, "source": req.Source, "file_id": req.FileID,
				"period_start": start.Format(time.DateOnly), "period_end": end.Format(time.DateOnly)}}})
	if err != nil {
		return err
	}
	httpx.Created(w, run.Render())
	return nil
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeReconRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	f := RunFilter{ConnectionID: q.Get("connection_id"), Limit: pg.Limit, StartingAfter: pg.StartingAfter}
	switch st := q.Get("status"); st {
	case "":
	case "queued":
		f.Status = runPending
	case runRunning, runCompleted, runFailed:
		f.Status = st
	default:
		return apierr.Invalid("status", "status must be queued, running, completed or failed")
	}
	runs, more, err := s.ListRuns(r.Context(), httpx.Scope(r), f)
	if err != nil {
		return err
	}
	data := make([]RunObject, 0, len(runs))
	for _, run := range runs {
		data = append(data, run.Render())
	}
	next := ""
	if len(runs) > 0 {
		next = runs[len(runs)-1].ID
	}
	httpx.List(w, data, more, next)
	return nil
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeReconRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.ReconRun)
	if err != nil {
		return err
	}
	run, err := s.GetRun(r.Context(), httpx.Scope(r), id)
	if errors.Is(err, ErrNotFound) {
		return apierr.Missing("reconciliation_run", id)
	}
	if err != nil {
		return err
	}
	httpx.OK(w, run.Render())
	return nil
}

func (s *Service) handleItems(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeReconRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.ReconRun)
	if err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	f := ItemFilter{Outcome: q.Get("outcome"), Status: q.Get("status"), Limit: pg.Limit, StartingAfter: pg.StartingAfter}
	if f.Outcome != "" && !slices.Contains(Outcomes, f.Outcome) {
		return apierr.Invalid("outcome", "unknown outcome %q", f.Outcome)
	}
	if f.Status != "" && f.Status != ItemOpen && f.Status != ItemResolved && f.Status != ItemAutoResolved {
		return apierr.Invalid("status", "status must be open, resolved or auto_resolved")
	}
	items, more, err := s.ListItems(r.Context(), httpx.Scope(r), id, f)
	if errors.Is(err, ErrNotFound) {
		return apierr.Missing("reconciliation_run", id)
	}
	if err != nil {
		return err
	}
	data := make([]ItemObject, 0, len(items))
	for _, it := range items {
		data = append(data, it.Render())
	}
	next := ""
	if len(items) > 0 {
		next = items[len(items)-1].ID
	}
	httpx.List(w, data, more, next)
	return nil
}

func (s *Service) handleResolve(w http.ResponseWriter, r *http.Request) error {
	// 08 §8.10: finance operator or above. The finance, admin and owner roles hold
	// reconciliation:write; so do unrestricted secret keys and restricted keys granted it.
	if err := httpx.Require(r, auth.ScopeReconWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.ReconItem)
	if err != nil {
		return err
	}
	var req ResolveParams
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.AttemptID != "" && !ids.Valid(req.AttemptID, ids.Attempt) {
		return apierr.Invalid("attempt_id", "attempt_id must be an attempt id")
	}
	it, err := s.Resolve(r.Context(), httpx.Scope(r), id, req, actorOf(r))
	if err != nil {
		return err
	}
	httpx.OK(w, it.Render())
	return nil
}

func (s *Service) handleFeeAudit(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeReconRead); err != nil {
		return err
	}
	from, to, err := httpx.TimeRange(r, "occurred")
	if err != nil {
		return err
	}
	now := s.now().UTC()
	if to == nil {
		to = &now
	}
	if from == nil {
		f := to.AddDate(0, 0, -30)
		from = &f
	}
	if !to.After(*from) {
		return apierr.Invalid("to", "to must be after from")
	}
	connID := r.URL.Query().Get("connection_id")
	if connID != "" && !ids.Valid(connID, ids.Connection) {
		return apierr.Invalid("connection_id", "connection_id must be a connection id")
	}
	out, err := s.FeeAudit(r.Context(), httpx.Scope(r), connID, *from, *to)
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}
