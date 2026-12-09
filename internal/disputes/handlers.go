package disputes

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
)

// Evidence limits.
const (
	maxEvidenceFiles  = 20
	maxEvidenceFields = 50
	maxEvidenceText   = 20000
	maxEvidenceBytes  = 20 << 20
)

var fieldNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// providerCodeRe bounds a provider's defence reason or document type code.
var providerCodeRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)

// Routes registers the handlers.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/disputes", s.list)
	httpx.Route(m, "GET /v1/disputes/{id}", s.get)
	httpx.Route(m, "POST /v1/disputes/{id}/evidence", s.evidence)
	httpx.Route(m, "POST /v1/disputes/{id}/accept", s.accept)
	httpx.Route(m, "GET /v1/disputes/{id}/defense_reasons", s.defenseReasons)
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
	httpx.OK(w, s.withAnswer(r.Context(), sc, d))
	return nil
}
