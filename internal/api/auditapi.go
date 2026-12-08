package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

func (s *Server) auditRoutes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/audit_events", s.listAuditEvents)
	httpx.Route(m, "POST /v1/admin/audit/verify", s.verifyAudit)
}

func auditReader(r *http.Request) (*auth.Principal, error) {
	return adminAccess(r, auth.ScopeAuditRead, true, auth.RoleOwner, auth.RoleAdmin, auth.RoleAuditor)
}

// auditEventOut is the AuditEvent schema (seq is the list cursor).
type auditEventOut struct {
	Seq         int64          `json:"seq"`
	ID          string         `json:"id"`
	Object      string         `json:"object"`
	Environment string         `json:"environment,omitempty"`
	ActorType   string         `json:"actor_type"`
	ActorID     string         `json:"actor_id"`
	Action      string         `json:"action"`
	ObjectType  string         `json:"object_type,omitempty"`
	ObjectID    string         `json:"object_id,omitempty"`
	Details     map[string]any `json:"details"`
	IP          string         `json:"ip,omitempty"`
	RequestID   string         `json:"request_id,omitempty"`
	Hash        string         `json:"hash"`
	CreatedAt   Time           `json:"created_at"`
}

func (s *Server) listAuditEvents(w http.ResponseWriter, r *http.Request) error {
	p, err := auditReader(r)
	if err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	f := audit.Filter{TenantID: p.TenantID, Actor: q.Get("actor"), Action: q.Get("action"), ObjectID: q.Get("object_id"), Limit: pg.Limit}
	if f.Environment, err = auditEnvironment(p, q.Get("environment")); err != nil {
		return err
	}
	from, to, err := httpx.TimeRange(r, "created")
	if err != nil {
		return err
	}
	if from != nil {
		f.From = *from
	}
	if to != nil {
		f.To = to.Add(time.Microsecond) // inclusive upper bound
	}
	// starting_after takes a seq (contract) or an audit event id.
	if sa := pg.StartingAfter; sa != "" {
		if strings.HasPrefix(sa, "aud_") {
			f.StartingAfter = sa
		} else {
			seq, err := strconv.ParseInt(sa, 10, 64)
			if err != nil || seq < 1 {
				return apierr.Invalid("starting_after", "starting_after must be an audit event seq")
			}
			err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
				return tx.QueryRow(r.Context(), `SELECT id FROM audit_events WHERE seq = $1 AND tenant_id = $2`, seq, p.TenantID).Scan(&f.StartingAfter)
			})
			if err != nil {
				return apierr.Invalid("starting_after", "unknown audit event seq %d", seq)
			}
		}
	}
	recs, more, err := audit.List(r.Context(), s.cfg.DB, f)
	if err != nil {
		return err
	}
	out := make([]auditEventOut, 0, len(recs))
	for _, e := range recs {
		d := e.Details
		if d == nil {
			d = map[string]any{}
		}
		out = append(out, auditEventOut{Seq: e.Seq, ID: e.ID, Object: "audit_event", Environment: e.Environment, ActorType: e.ActorType,
			ActorID: e.ActorID, Action: e.Action, ObjectType: e.ObjectType, ObjectID: e.ObjectID, Details: d, IP: e.IP,
			RequestID: e.RequestID, Hash: e.Hash, CreatedAt: Time(e.CreatedAt.Time)})
	}
	next := ""
	if len(out) > 0 {
		next = strconv.FormatInt(out[len(out)-1].Seq, 10)
	}
	httpx.List(w, out, more, next)
	return nil
}

// auditEnvironment is the environment an audit listing is limited to (with the tenant-level
// events of no environment). An API key reads its own environment only, like every other
// resource: a test key must not see live keys, refunds or settings changes. Dashboard sessions
// see every environment unless they filter.
func auditEnvironment(p *auth.Principal, param string) (string, error) {
	if param != "" && param != "test" && param != "live" {
		return "", apierr.Invalid("environment", "environment must be test or live")
	}
	if p.Kind != auth.KindAPIKey {
		return param, nil
	}
	if param != "" && param != p.Environment {
		return "", apierr.New("permission_denied", "a %s API key reads only %s audit events", p.Environment, p.Environment)
	}
	return p.Environment, nil
}

type auditVerifyRequest struct {
	FromSeq *int64 `json:"from_seq"`
	ToSeq   *int64 `json:"to_seq"`
}

// auditVerifyLimit bounds chain verification (a full scan of audit_events) per tenant.
var auditVerifyLimit = RateLimit{Rate: 1.0 / 60, Burst: 3}

// verifyAudit recomputes the hash chain and the row MACs (09 §9.4). The chain is global (every
// tenant's events link into one chain, internal/audit), so verification always covers the
// whole chain; from_seq/to_seq are accepted for contract compatibility and validated only.
// Counts in the response refer to the caller's own events so other tenants' activity is not
// disclosed; broken_at_seq and gaps are chain positions. The response carries the contract
// fields (valid, rows_checked, ...) and the dashboard's spelling (checked, first_invalid_seq,
// message).
func (s *Server) verifyAudit(w http.ResponseWriter, r *http.Request) error {
	p, err := auditReader(r)
	if err != nil {
		return err
	}
	var req auditVerifyRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.FromSeq != nil && *req.FromSeq < 1 {
		return apierr.Invalid("from_seq", "from_seq must be at least 1")
	}
	if req.ToSeq != nil && (*req.ToSeq < 1 || (req.FromSeq != nil && *req.ToSeq < *req.FromSeq)) {
		return apierr.Invalid("to_seq", "to_seq must be at least from_seq")
	}
	d := s.loginLimiter.take(r.Context(), "audit-verify|"+p.TenantID, auditVerifyLimit)
	if !d.allowed {
		e := apierr.New("rate_limited", "the audit chain was verified recently; try again later")
		e.RetryAfter = max(1, ceilSeconds(d.retryAfter))
		return e
	}
	res, err := audit.VerifyWith(r.Context(), s.cfg.DB, audit.VerifyOptions{TenantID: p.TenantID})
	if err != nil {
		return err
	}
	var rows int64
	var first, last *int64
	err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT count(*), min(seq), max(seq) FROM audit_events WHERE tenant_id = $1`, p.TenantID).
			Scan(&rows, &first, &last)
	})
	if err != nil {
		return err
	}
	gaps := res.Gaps
	if gaps == nil {
		gaps = []audit.Gap{}
	}
	out := map[string]any{
		"valid": res.OK, "rows_checked": rows, "checked": rows, "checked_at": Time(s.cfg.Now()),
		"first_seq": first, "last_seq": last, "scope": "global_chain",
		"mac_checked": res.Tenant.MACChecked, "mac_unchecked": res.Tenant.MACUnchecked,
		"legacy_rows": res.Tenant.LegacyRows, "unsigned_rows": res.Tenant.UnsignedRows, "gaps": gaps,
	}
	if res.OK {
		out["message"] = "The audit log hash chain is intact."
		out["first_invalid_seq"] = nil
	} else {
		out["broken_at_seq"], out["first_invalid_seq"] = res.BrokenAt, res.BrokenAt
		out["message"] = "The audit log hash chain is broken: " + res.Reason
		httpx.Logger(r.Context()).Error("audit chain verification failed", "broken_at_seq", res.BrokenAt, "reason", res.Reason)
	}
	s.audit(r, "audit.verified", "audit_log", "", map[string]any{"valid": res.OK})
	httpx.OK(w, out)
	return nil
}
