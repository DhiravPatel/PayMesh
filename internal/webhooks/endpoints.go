package webhooks

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/vault"
)

// Endpoint statuses.
const (
	EndpointActive   = "active"
	EndpointPaused   = "paused"   // events are queued and delivered after resume
	EndpointDisabled = "disabled" // no new deliveries; outstanding ones were dead-lettered
)

// endpoint is a webhook_endpoints row.
type endpoint struct {
	ID             string
	TenantID       string
	Environment    string
	URL            string
	Description    *string
	Events         []string
	APIVersion     string
	Status         string
	DisabledReason *string
	MaxConcurrency int
	LastSuccessAt  *time.Time
	FailingSince   *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

const endpointColumns = `id, tenant_id, environment, url, description, events, api_version, status, disabled_reason,
	max_concurrency, last_success_at, failing_since, created_at, updated_at`

func scanEndpoint(row pgx.Row) (*endpoint, error) {
	var e endpoint
	if err := row.Scan(&e.ID, &e.TenantID, &e.Environment, &e.URL, &e.Description, &e.Events, &e.APIVersion, &e.Status,
		&e.DisabledReason, &e.MaxConcurrency, &e.LastSuccessAt, &e.FailingSince, &e.CreatedAt, &e.UpdatedAt); err != nil {
		return nil, db.NotFound(err)
	}
	return &e, nil
}

// EndpointObject is the webhook_endpoint API object (IMPLEMENTATION_NOTES §6).
type EndpointObject struct {
	ID             string   `json:"id"`
	Object         string   `json:"object"`
	URL            string   `json:"url"`
	Events         []string `json:"events"`
	APIVersion     string   `json:"api_version"`
	Description    string   `json:"description,omitempty"`
	Status         string   `json:"status"`
	DisabledReason string   `json:"disabled_reason,omitempty"`
	MaxConcurrency int      `json:"max_concurrency"`
	// Secret is present only in create and rotate_secret responses.
	Secret string `json:"secret,omitempty"`
	// SecretExpiresAt is when the previous secret stops signing (rotate_secret response only).
	PreviousSecretExpiresAt *string `json:"previous_secret_expires_at,omitempty"`
	LastSuccessAt           *string `json:"last_success_at,omitempty"`
	FailingSince            *string `json:"failing_since,omitempty"`
	Livemode                bool    `json:"livemode"`
	Deleted                 bool    `json:"deleted,omitempty"`
	CreatedAt               string  `json:"created_at"`
	UpdatedAt               string  `json:"updated_at"`
}

func (e *endpoint) render() EndpointObject {
	o := EndpointObject{ID: e.ID, Object: "webhook_endpoint", URL: e.URL, Events: e.Events, APIVersion: e.APIVersion,
		Status: e.Status, MaxConcurrency: e.MaxConcurrency, LastSuccessAt: fmtTimePtr(e.LastSuccessAt),
		FailingSince: fmtTimePtr(e.FailingSince), Livemode: e.Environment == "live", CreatedAt: fmtTime(e.CreatedAt),
		UpdatedAt: fmtTime(e.UpdatedAt)}
	if e.Description != nil {
		o.Description = *e.Description
	}
	if e.DisabledReason != nil {
		o.DisabledReason = *e.DisabledReason
	}
	if o.Events == nil {
		o.Events = []string{}
	}
	return o
}

func secretRef(sc db.Scope, endpointID string) vault.SecretRef {
	return vault.SecretRef{Scope: sc, OwnerType: endpointOwnerType, OwnerID: endpointID}
}

func (s *Service) loadEndpoint(ctx context.Context, tx db.Tx, sc db.Scope, id string, lock bool) (*endpoint, error) {
	q := `SELECT ` + endpointColumns + ` FROM webhook_endpoints WHERE id = $1 AND tenant_id = $2 AND environment = $3`
	if lock {
		q += ` FOR UPDATE`
	}
	e, err := scanEndpoint(tx.QueryRow(ctx, q, id, sc.TenantID, sc.Environment))
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("webhook_endpoint", id)
	}
	return e, err
}

// CheckURL validates a merchant URL like an endpoint URL (internal/alerts).
func (s *Service) CheckURL(ctx context.Context, raw, environment string) (string, error) {
	return s.checkURL(ctx, raw, environment)
}

// HTTPClient returns the client that may reach merchant URLs (REQ-WHO-003).
func (s *Service) HTTPClient() *http.Client { return s.client }

// DescribeError turns an error of HTTPClient into a short message without the URL.
func (s *Service) DescribeError(err error) string { return describeError(err) }

// checkURL validates an endpoint URL statically and by resolution.
func (s *Service) checkURL(ctx context.Context, raw, environment string) (string, error) {
	u, err := validateURL(strings.TrimSpace(raw), environment, s.cfg.AllowPrivate)
	if err != nil {
		return "", apierr.Param("webhook_endpoint_invalid", "url", "%s", err.Error())
	}
	if err := s.guard.checkResolvable(ctx, u); err != nil {
		if errors.Is(err, ErrBlockedAddress) {
			return "", apierr.Param("webhook_endpoint_invalid", "url", "url resolves to a private or reserved address (for an app on your own machine use 'paymesh listen', or set PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS=true on the server)")
		}
		return "", apierr.Param("webhook_endpoint_invalid", "url", "url host could not be resolved")
	}
	return u.String(), nil
}

func validDescription(d *string) error {
	if d != nil && len(*d) > 500 {
		return apierr.Invalid("description", "description must be at most 500 characters")
	}
	return nil
}

func (s *Service) validConcurrency(n *int) error {
	if n != nil && (*n < 1 || *n > s.cfg.MaxEndpointConcurrency) {
		return apierr.Invalid("max_concurrency", "max_concurrency must be between 1 and %d", s.cfg.MaxEndpointConcurrency)
	}
	return nil
}

// auditEvent builds an audit entry for the request's principal.
func auditEvent(r *http.Request, action, objectID string, details map[string]any) audit.Event {
	p := httpx.Principal(r)
	sc := httpx.Scope(r)
	e := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, Action: action, ObjectType: "webhook_endpoint",
		ObjectID: objectID, Details: details, RequestID: httpx.RequestID(r.Context())}
	if p != nil {
		e.ActorType, e.ActorID = p.ActorType(), p.ActorID()
	}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		e.IP = ip.String()
	}
	return e
}

type createEndpointRequest struct {
	URL            string   `json:"url"`
	Events         []string `json:"events"`
	APIVersion     string   `json:"api_version"`
	Description    *string  `json:"description"`
	MaxConcurrency *int     `json:"max_concurrency"`
}

// liveReauth: where live events go, and the secret that proves them, are as sensitive as live
// API keys. A dashboard user must have re-authenticated recently to change them (API keys are
// exempt, as everywhere).
func (s *Service) liveReauth(r *http.Request) error {
	if httpx.Scope(r).Environment != "live" {
		return nil
	}
	return httpx.RequireReauth(r, s.now())
}

func (s *Service) createEndpoint(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksWrite); err != nil {
		return err
	}
	if err := s.liveReauth(r); err != nil {
		return err
	}
	var req createEndpointRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	sc := httpx.Scope(r)
	ctx := r.Context()
	url, err := s.checkURL(ctx, req.URL, sc.Environment)
	if err != nil {
		return err
	}
	events, err := validatePatterns(req.Events)
	if err != nil {
		return err
	}
	if err := requireReadablePatterns(r, events); err != nil {
		return err
	}
	if req.APIVersion != "" && !validAPIVersion(req.APIVersion) {
		return apierr.Invalid("api_version", "api_version must be a dated version such as 2026-12-01")
	}
	if err := validDescription(req.Description); err != nil {
		return err
	}
	if err := s.validConcurrency(req.MaxConcurrency); err != nil {
		return err
	}
	conc := min(maxEndpointConcurrency, s.cfg.MaxEndpointConcurrency)
	if req.MaxConcurrency != nil {
		conc = *req.MaxConcurrency
	}
	secret, err := NewSecret()
	if err != nil {
		return err
	}
	var out EndpointObject
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		version := req.APIVersion
		if version == "" {
			version = s.tenantAPIVersion(ctx, tx, sc.TenantID)
		}
		id := ids.New(ids.WebhookEndpoint)
		var desc *string
		if req.Description != nil && *req.Description != "" {
			desc = req.Description
		}
		e, err := scanEndpoint(tx.QueryRow(ctx, `INSERT INTO webhook_endpoints (id, tenant_id, environment, url, description, events,
			api_version, status, max_concurrency) VALUES ($1,$2,$3,$4,$5,$6,$7,'active',$8) RETURNING `+endpointColumns,
			id, sc.TenantID, sc.Environment, url, desc, events, version, conc))
		if err != nil {
			return err
		}
		if err := s.vault.PutSecrets(ctx, tx, secretRef(sc, id), map[string][]byte{signingSecretField: []byte(secret)}, 0); err != nil {
			return err
		}
		if _, err := audit.Write(ctx, tx, auditEvent(r, "webhook_endpoint.created", id,
			map[string]any{"url": url, "events": events, "api_version": version})); err != nil {
			return err
		}
		out = e.render()
		out.Secret = secret
		return nil
	})
	if err != nil {
		return err
	}
	httpx.Created(w, out)
	return nil
}

func (s *Service) listEndpoints(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksRead); err != nil {
		return err
	}
	page, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var out []EndpointObject
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		ctx := r.Context()
		args := []any{sc.TenantID, sc.Environment}
		q := `SELECT ` + endpointColumns + ` FROM webhook_endpoints WHERE tenant_id = $1 AND environment = $2`
		if st := r.URL.Query().Get("status"); st != "" {
			if st != EndpointActive && st != EndpointPaused && st != EndpointDisabled {
				return apierr.Invalid("status", "status must be active, paused or disabled")
			}
			args = append(args, st)
			q += ` AND status = $` + itoa(len(args))
		}
		if page.StartingAfter != "" {
			args = append(args, page.StartingAfter)
			n := itoa(len(args))
			q += ` AND (created_at, id) < (SELECT created_at, id FROM webhook_endpoints WHERE id = $` + n + ` AND tenant_id = $1 AND environment = $2)`
		}
		args = append(args, page.Limit+1)
		q += ` ORDER BY created_at DESC, id DESC LIMIT $` + itoa(len(args))
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			e, err := scanEndpoint(rows)
			if err != nil {
				return err
			}
			out = append(out, e.render())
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
	if hasMore {
		next = out[len(out)-1].ID
	}
	if out == nil {
		out = []EndpointObject{}
	}
	httpx.List(w, out, hasMore, next)
	return nil
}

func (s *Service) getEndpoint(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.WebhookEndpoint)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var out EndpointObject
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		e, err := s.loadEndpoint(r.Context(), tx, sc, id, false)
		if err != nil {
			return err
		}
		out = e.render()
		return nil
	})
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

type updateEndpointRequest struct {
	URL            *string   `json:"url"`
	Events         *[]string `json:"events"`
	APIVersion     *string   `json:"api_version"`
	Description    *string   `json:"description"` // "" clears
	MaxConcurrency *int      `json:"max_concurrency"`
}

func (s *Service) updateEndpoint(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.WebhookEndpoint)
	if err != nil {
		return err
	}
	var req updateEndpointRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	sc := httpx.Scope(r)
	ctx := r.Context()
	changes := map[string]any{}
	var url string
	if req.URL != nil {
		if err := s.liveReauth(r); err != nil {
			return err
		}
		if url, err = s.checkURL(ctx, *req.URL, sc.Environment); err != nil {
			return err
		}
		changes["url"] = url
	}
	var events []string
	if req.Events != nil {
		if events, err = validatePatterns(*req.Events); err != nil {
			return err
		}
		changes["events"] = events
	}
	if req.APIVersion != nil {
		if !validAPIVersion(*req.APIVersion) {
			return apierr.Invalid("api_version", "api_version must be a dated version such as 2026-12-01")
		}
		changes["api_version"] = *req.APIVersion
	}
	if err := validDescription(req.Description); err != nil {
		return err
	}
	if req.Description != nil {
		changes["description"] = *req.Description
	}
	if err := s.validConcurrency(req.MaxConcurrency); err != nil {
		return err
	}
	if req.MaxConcurrency != nil {
		changes["max_concurrency"] = *req.MaxConcurrency
	}
	var out EndpointObject
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		e, err := s.loadEndpoint(ctx, tx, sc, id, true)
		if err != nil {
			return err
		}
		if req.URL != nil {
			e.URL = url
		}
		if req.Events != nil {
			e.Events = events
		}
		if req.APIVersion != nil {
			e.APIVersion = *req.APIVersion
		}
		if req.Description != nil {
			if *req.Description == "" {
				e.Description = nil
			} else {
				d := *req.Description
				e.Description = &d
			}
		}
		if req.MaxConcurrency != nil {
			e.MaxConcurrency = *req.MaxConcurrency
		}
		// The endpoint receives what it subscribes to: whoever chooses its events or its URL
		// must be able to read every resource those events carry.
		if req.URL != nil || req.Events != nil {
			if err := requireReadablePatterns(r, e.Events); err != nil {
				return err
			}
		}
		if len(changes) > 0 {
			e, err = scanEndpoint(tx.QueryRow(ctx, `UPDATE webhook_endpoints SET url = $2, events = $3, api_version = $4,
				description = $5, max_concurrency = $6, failing_since = CASE WHEN url = $2 THEN failing_since END WHERE id = $1 AND tenant_id = $7 AND environment = $8 RETURNING `+endpointColumns,
				id, e.URL, e.Events, e.APIVersion, e.Description, e.MaxConcurrency, sc.TenantID, sc.Environment))
			if err != nil {
				return err
			}
			if _, err := audit.Write(ctx, tx, auditEvent(r, "webhook_endpoint.updated", id, changes)); err != nil {
				return err
			}
		}
		out = e.render()
		return nil
	})
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

func (s *Service) deleteEndpoint(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.WebhookEndpoint)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	ctx := r.Context()
	var out EndpointObject
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		e, err := s.loadEndpoint(ctx, tx, sc, id, true)
		if err != nil {
			return err
		}
		// Deliveries and their attempts cascade (16: webhook_deliveries ON DELETE CASCADE).
		if _, err := tx.Exec(ctx, `DELETE FROM webhook_endpoints WHERE id = $1 AND tenant_id = $2 AND environment = $3`, id, sc.TenantID, sc.Environment); err != nil {
			return err
		}
		if err := s.vault.DestroySecrets(ctx, tx, secretRef(sc, id)); err != nil {
			return err
		}
		if _, err := audit.Write(ctx, tx, auditEvent(r, "webhook_endpoint.deleted", id, map[string]any{"url": e.URL})); err != nil {
			return err
		}
		out = e.render()
		out.Deleted = true
		return nil
	})
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

// rotateSecretRequest: overlap_hours is the spec name (04 §4.11.4); expires_in_hours is
// accepted as an alias (it mirrors api_keys roll's old_key_expires_in_hours). 0..168, default 24.
type rotateSecretRequest struct {
	OverlapHours   *int `json:"overlap_hours"`
	ExpiresInHours *int `json:"expires_in_hours"`
}

func (s *Service) rotateSecret(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksWrite); err != nil {
		return err
	}
	if err := s.liveReauth(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.WebhookEndpoint)
	if err != nil {
		return err
	}
	var req rotateSecretRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.OverlapHours != nil && req.ExpiresInHours != nil {
		return apierr.Invalid("overlap_hours", "send either overlap_hours or expires_in_hours, not both")
	}
	overlap := defaultOverlap
	param := "overlap_hours"
	h := req.OverlapHours
	if req.ExpiresInHours != nil {
		h, param = req.ExpiresInHours, "expires_in_hours"
	}
	if h != nil {
		if *h < 0 || time.Duration(*h)*time.Hour > maxOverlap {
			return apierr.Invalid(param, "%s must be between 0 and 168", param)
		}
		overlap = time.Duration(*h) * time.Hour
	}
	secret, err := NewSecret()
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	ctx := r.Context()
	var out EndpointObject
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		e, err := s.loadEndpoint(ctx, tx, sc, id, true)
		if err != nil {
			return err
		}
		// PutSecrets keeps the current version as 'previous' until now+overlap (signing with
		// both during the overlap, REQ-WHO-004); overlap 0 destroys it immediately.
		if err := s.vault.PutSecrets(ctx, tx, secretRef(sc, id), map[string][]byte{signingSecretField: []byte(secret)}, overlap); err != nil {
			return err
		}
		if _, err := audit.Write(ctx, tx, auditEvent(r, "webhook_endpoint.secret_rotated", id,
			map[string]any{"overlap_hours": int(overlap / time.Hour)})); err != nil {
			return err
		}
		out = e.render()
		out.Secret = secret
		if overlap > 0 {
			out.PreviousSecretExpiresAt = fmtTimePtr(ptr(time.Now().Add(overlap)))
		}
		return nil
	})
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

func ptr[T any](v T) *T { return &v }

func (s *Service) pauseEndpoint(w http.ResponseWriter, r *http.Request) error {
	return s.setStatus(w, r, EndpointPaused)
}

func (s *Service) resumeEndpoint(w http.ResponseWriter, r *http.Request) error {
	return s.setStatus(w, r, EndpointActive)
}

// setStatus pauses (active → paused) or resumes (paused|disabled → active). Resuming clears
// the failure clock so a re-enabled endpoint gets a fresh 3-day window.
func (s *Service) setStatus(w http.ResponseWriter, r *http.Request, to string) error {
	if err := httpx.Require(r, auth.ScopeWebhooksWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.WebhookEndpoint)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	ctx := r.Context()
	var out EndpointObject
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		e, err := s.loadEndpoint(ctx, tx, sc, id, true)
		if err != nil {
			return err
		}
		if e.Status == to {
			out = e.render()
			return nil
		}
		prev := e.Status
		action := "webhook_endpoint.resumed"
		if to == EndpointPaused {
			if e.Status != EndpointActive {
				return apierr.Transition("only an active endpoint can be paused (status is %s)", e.Status)
			}
			action = "webhook_endpoint.paused"
		}
		e, err = scanEndpoint(tx.QueryRow(ctx, `UPDATE webhook_endpoints SET status = $2,
			disabled_reason = CASE WHEN $2 = 'active' THEN NULL ELSE disabled_reason END,
			failing_since = CASE WHEN $2 = 'active' THEN NULL ELSE failing_since END
			WHERE id = $1 AND tenant_id = $3 AND environment = $4 RETURNING `+endpointColumns, id, to, sc.TenantID, sc.Environment))
		if err != nil {
			return err
		}
		if _, err := audit.Write(ctx, tx, auditEvent(r, action, id, map[string]any{"previous_status": prev})); err != nil {
			return err
		}
		out = e.render()
		return nil
	})
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}
