package exports

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
)

// Routes registers the export admin API (04 §4.11.8). Every route requires exports:write,
// which unrestricted secret keys and the owner, admin, finance and auditor roles hold.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/admin/exports", s.handleCreate)
	httpx.Route(m, "GET /v1/admin/exports", s.handleList)
	httpx.Route(m, "GET /v1/admin/exports/{id}", s.handleGet)
	httpx.Route(m, "GET /v1/admin/exports/{id}/download", s.handleDownload)
	httpx.Route(m, "POST /v1/customers/{id}/data_export", s.handleCustomerData)
}

// handleCustomerData queues the export of one customer's personal data. It needs exports:write
// (to download the file) and customers:read_pii (the file is in clear).
func (s *Service) handleCustomerData(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeExports); err != nil {
		return err
	}
	if err := httpx.Require(r, auth.ScopeCustomersPII); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Customer)
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	a := actorOf(r)
	e, err := s.CreateCustomerData(r.Context(), httpx.Scope(r), id, a.id,
		&audit.Event{ActorType: a.typ, ActorID: a.id, IP: a.ip, RequestID: a.requestID})
	if err != nil {
		return err
	}
	httpx.Created(w, e.Render())
	return nil
}

type createRequest struct {
	Objects []string        `json:"objects"`
	Format  string          `json:"format"`
	From    json.RawMessage `json:"from"`
	To      json.RawMessage `json:"to"`
	Filters *Filters        `json:"filters"`
}

// parseTime accepts an RFC 3339 string or unix seconds.
func parseTime(raw json.RawMessage, param string) (time.Time, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return time.Time{}, apierr.Invalid(param, "%s is required", param)
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return time.Unix(n, 0).UTC(), nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return time.Unix(n, 0).UTC(), nil
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, apierr.Invalid(param, "%s must be an RFC 3339 time or unix seconds", param)
}

type actor struct {
	typ, id, ip, requestID string
}

func actorOf(r *http.Request) actor {
	a := actor{typ: audit.ActorSystem, requestID: httpx.RequestID(r.Context())}
	if p := httpx.Principal(r); p != nil {
		a.typ, a.id = p.ActorType(), p.ActorID()
	}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		a.ip = ip.String()
	}
	return a
}

// canReadPII reports whether the caller may see unmasked personal data (09 §9.6).
func canReadPII(r *http.Request) bool {
	p := httpx.Principal(r)
	return p != nil && p.Can(auth.ScopeCustomersPII)
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeExports); err != nil {
		return err
	}
	var req createRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	from, err := parseTime(req.From, "from")
	if err != nil {
		return err
	}
	to, err := parseTime(req.To, "to")
	if err != nil {
		return err
	}
	if err := RequireRead(r, req.Objects); err != nil {
		return err
	}
	var f Filters
	if req.Filters != nil {
		f = *req.Filters
	}
	a := actorOf(r)
	// Personal data is written in clear only when the creator may read it; otherwise the file
	// holds masked values and no later download can reveal more.
	pii := canReadPII(r)
	e, err := s.Create(r.Context(), httpx.Scope(r), CreateParams{Objects: req.Objects, Format: strings.ToLower(req.Format),
		From: from, To: to, Filters: f, CreatedBy: a.id, IncludePII: pii,
		Audit: &audit.Event{ActorType: a.typ, ActorID: a.id, Action: "export.created", IP: a.ip, RequestID: a.requestID,
			Details: map[string]any{"objects": req.Objects, "format": req.Format, "from": from, "to": to, "filters": f,
				"pii_included": pii}}})
	if err != nil {
		return err
	}
	httpx.Created(w, e.Render())
	return nil
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeExports); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	list, more, err := s.List(r.Context(), httpx.Scope(r), pg.Limit, pg.StartingAfter)
	if err != nil {
		return err
	}
	data := make([]Object, 0, len(list))
	for _, e := range list {
		data = append(data, e.Render())
	}
	next := ""
	if len(list) > 0 {
		next = list[len(list)-1].ID
	}
	httpx.List(w, data, more, next)
	return nil
}

func (s *Service) load(r *http.Request) (*Export, error) {
	if err := httpx.Require(r, auth.ScopeExports); err != nil {
		return nil, err
	}
	id, err := httpx.IDParam(r, "id", ids.Export)
	if err != nil {
		return nil, err
	}
	e, err := s.Get(r.Context(), httpx.Scope(r), id)
	if errors.Is(err, ErrNotFound) {
		return nil, apierr.Missing("export", id)
	}
	return e, err
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) error {
	e, err := s.load(r)
	if err != nil {
		return err
	}
	httpx.OK(w, e.Render())
	return nil
}

func (s *Service) handleDownload(w http.ResponseWriter, r *http.Request) error {
	e, err := s.load(r)
	if err != nil {
		return err
	}
	if err := RequireRead(r, e.Objects); err != nil { // another member's export, or scopes taken away since
		return err
	}
	switch e.Status {
	case statusSucceeded:
	case statusExpired:
		return apierr.Transition("export %s has expired; create a new export", e.ID)
	default:
		return apierr.Transition("export %s is %s; it can be downloaded once completed", e.ID, APIStatus(e.Status))
	}
	sc := httpx.Scope(r)
	if e.IncludePII && !canReadPII(r) && e.isCustomerData() { // personal data throughout: nothing to mask it to
		return apierr.New("permission_denied", "downloading a customer's data needs the customers:read_pii scope")
	}
	f, rc, err := s.Files.Open(r.Context(), sc, e.FileID)
	if errors.Is(err, files.ErrNotFound) {
		return apierr.Transition("export %s has expired; create a new export", e.ID)
	}
	if err != nil {
		return err
	}
	defer rc.Close()
	mask := e.IncludePII && !canReadPII(r)
	a := actorOf(r)
	// The download is audited before any byte is sent (09 §9.6: exports are audited).
	if err := s.DB.Tenant(r.Context(), sc, func(tx db.Tx) error {
		_, err := audit.Write(r.Context(), tx, audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: a.typ,
			ActorID: a.id, Action: "export.downloaded", ObjectType: "export", ObjectID: e.ID, IP: a.ip, RequestID: a.requestID,
			Details: map[string]any{"file_id": e.FileID, "pii_masked": mask || !e.IncludePII}})
		return err
	}); err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", f.ContentType)
	h.Set("Content-Disposition", `attachment; filename="`+f.Filename+`"`)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if !mask {
		h.Set("Content-Length", strconv.FormatInt(f.Size, 10))
	}
	w.WriteHeader(http.StatusOK)
	switch {
	case !mask:
		_, err = io.Copy(w, rc)
	case e.Format == "jsonl":
		err = maskJSONL(w, rc)
	default:
		err = maskCSV(w, rc)
	}
	if err != nil {
		// Headers are sent; the truncated body is the only signal left to the client.
		httpx.Logger(r.Context()).Error("exports: download interrupted", "export_id", e.ID, "error", err)
	}
	return nil
}

// readScope is what a caller needs to read the objects of an export: holding exports:write is not
// enough to export what the caller could not list.
var readScope = map[string]string{"payments": auth.ScopePaymentsRead, "refunds": auth.ScopeRefundsRead, "attempts": auth.ScopePaymentsRead,
	"events": auth.ScopeEventsRead, "disputes": auth.ScopeDisputesRead, "customers": auth.ScopeCustomersRead,
	"reconciliation_items": auth.ScopeReconRead, "invoices": auth.ScopePaymentsRead, "transfers": auth.ScopePaymentsRead,
	"transfer_entries": auth.ScopePaymentsRead}

// RequireRead refuses objects the caller may not read (unknown objects are left to validation).
func RequireRead(r *http.Request, objects []string) error {
	for _, o := range objects {
		if sc, ok := readScope[o]; ok {
			if err := httpx.Require(r, sc); err != nil {
				return apierr.New("permission_denied", "exporting %s needs %s", o, sc)
			}
		}
	}
	return nil
}
