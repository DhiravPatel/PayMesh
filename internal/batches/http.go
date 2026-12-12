package batches

import (
	"net/http"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
)

// Routes registers the batch API. A batch needs the scopes of what it makes: those of payment links
// or those of refunds.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/batches", s.handleCreate)
	httpx.Route(m, "GET /v1/batches", s.handleList)
	httpx.Route(m, "GET /v1/batches/{id}", s.handleGet)
	httpx.Route(m, "GET /v1/batches/{id}/rows", s.handleRows)
	httpx.Route(m, "POST /v1/batches/{id}/cancel", s.handleCancel)
}

func merchant(r *http.Request) (*auth.Principal, error) {
	p := httpx.Principal(r)
	if p == nil {
		return nil, apierr.New("authentication_required", "authentication required")
	}
	return p, nil
}

// require refuses a caller without any of the scopes.
func require(r *http.Request, scopes []string) error {
	p, err := merchant(r)
	if err != nil || can(p, scopes) {
		return err
	}
	return httpx.Require(r, scopes[0])
}

func actorOf(r *http.Request, p *auth.Principal) audit.Event {
	sc := httpx.Scope(r)
	e := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(),
		RequestID: httpx.RequestID(r.Context())}
	if a := httpx.ClientIP(r); a.IsValid() {
		e.IP = a.String()
	}
	return e
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) error {
	p, err := merchant(r)
	if err != nil {
		return err
	}
	// Before the body is read: a caller who may create neither learns nothing from it.
	if !can(p, writeScopes(TypeLinks)) && !can(p, writeScopes(TypeRefunds)) {
		return httpx.Require(r, writeScopes(TypeLinks)[0])
	}
	var in CreateParams
	if err := httpx.Decode(w, r, &in); err != nil {
		return err
	}
	if in.Type == TypeLinks || in.Type == TypeRefunds {
		if err := require(r, writeScopes(in.Type)); err != nil {
			return err
		}
	}
	o, err := s.Create(r.Context(), httpx.Scope(r), in, p, actorOf(r, p))
	if err != nil {
		return err
	}
	httpx.Created(w, o)
	return nil
}

// readable lists the types of batches the caller may read.
func readable(p *auth.Principal) []string {
	var out []string
	for _, t := range []string{TypeLinks, TypeRefunds} {
		if can(p, readScopes(t)) {
			out = append(out, t)
		}
	}
	return out
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) error {
	p, err := merchant(r)
	if err != nil {
		return err
	}
	types := readable(p)
	if len(types) == 0 {
		return httpx.Require(r, readScopes(TypeLinks)[0])
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	if pg.StartingAfter != "" && !ids.Valid(pg.StartingAfter, ids.Batch) {
		return apierr.Invalid("starting_after", "starting_after must be a bat_ id")
	}
	switch t := r.URL.Query().Get("type"); t {
	case "":
	case TypeLinks, TypeRefunds:
		if err := require(r, readScopes(t)); err != nil {
			return err
		}
		types = []string{t}
	default:
		return apierr.Invalid("type", "type must be payment_links or refunds")
	}
	status := r.URL.Query().Get("status")
	switch status {
	case "", StatusPending, StatusRunning, StatusCompleted, StatusCancelled:
	default:
		return apierr.Invalid("status", "status must be pending, running, completed or cancelled")
	}
	out, more, err := s.List(r.Context(), httpx.Scope(r), pg, types, status)
	if err != nil {
		return err
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

// find reads the batch of the path, if the caller may (scopes of its type).
func (s *Service) find(r *http.Request, scopes func(string) []string) (*Object, error) {
	p, err := merchant(r)
	if err != nil {
		return nil, err
	}
	if !can(p, scopes(TypeLinks)) && !can(p, scopes(TypeRefunds)) {
		return nil, httpx.Require(r, scopes(TypeLinks)[0])
	}
	id, err := httpx.IDParam(r, "id", ids.Batch)
	if err != nil {
		return nil, err
	}
	o, err := s.Get(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return nil, err
	}
	return o, require(r, scopes(o.Type))
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) error {
	o, err := s.find(r, readScopes)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

func (s *Service) handleRows(w http.ResponseWriter, r *http.Request) error {
	o, err := s.find(r, readScopes)
	if err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	status := r.URL.Query().Get("status")
	switch status {
	case "", RowPending, RowCreated, RowFailed, RowSkipped:
	default:
		return apierr.Invalid("status", "status must be pending, created, failed or skipped")
	}
	out, more, err := s.Rows(r.Context(), httpx.Scope(r), o.ID, pg, status)
	if err != nil {
		return err
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

func (s *Service) handleCancel(w http.ResponseWriter, r *http.Request) error {
	o, err := s.find(r, writeScopes)
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	p := httpx.Principal(r)
	if o, err = s.Cancel(r.Context(), httpx.Scope(r), o.ID, actorOf(r, p)); err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}
