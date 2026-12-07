package api

import (
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

func (s *Server) requestLogRoutes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/request_logs", s.listRequestLogs)
}

// requestLogOut is the RequestLog schema. Bodies are never stored (see requestLogRow), so
// request_body_redacted / response_body_redacted are always absent.
type requestLogOut struct {
	ID             string  `json:"id"`
	Object         string  `json:"object"`
	RequestID      string  `json:"request_id"`
	Method         string  `json:"method"`
	Path           string  `json:"path"`
	Status         int     `json:"status"`
	DurationMS     float64 `json:"duration_ms"`
	Environment    string  `json:"environment"`
	APIKeyID       string  `json:"api_key_id,omitempty"`
	APIKeyPrefix   string  `json:"api_key_prefix,omitempty"`
	UserID         string  `json:"user_id,omitempty"`
	Actor          string  `json:"actor,omitempty"`
	IdempotencyKey string  `json:"idempotency_key,omitempty"`
	ErrorCode      string  `json:"error_code,omitempty"`
	ObjectID       string  `json:"object_id,omitempty"`
	IP             string  `json:"ip,omitempty"`
	CreatedAt      Time    `json:"created_at"`
}

func (s *Server) listRequestLogs(w http.ResponseWriter, r *http.Request) error {
	_, err := adminAccess(r, auth.ScopeRequestLogsRead, true, auth.RoleOwner, auth.RoleAdmin, auth.RoleDeveloper)
	if err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	where := []string{"true"}
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	// Tenant and environment predicates in the query itself, not only row-level security (which
	// a superuser or BYPASSRLS connection skips): a test credential never sees live logs.
	sc := httpx.Scope(r)
	add("l.tenant_id = $%d", sc.TenantID)
	add("l.environment = $%d", sc.Environment)
	if v := q.Get("request_id"); v != "" {
		add("l.id = $%d", v)
	}
	if v := q.Get("status"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 100 || n > 599 {
			return apierr.Invalid("status", "status must be an HTTP status code")
		}
		add("l.status = $%d", n)
	}
	if v := q.Get("path"); v != "" {
		if len(v) > 512 {
			return apierr.Invalid("path", "path is too long")
		}
		add(`l.path LIKE $%d ESCAPE '\'`, likeEscape(v)+"%")
	}
	if v := q.Get("method"); v != "" {
		add("l.method = $%d", strings.ToUpper(v))
	}
	for _, f := range []struct{ param, col string }{{"object_id", "l.object_id"}, {"api_key_id", "l.api_key_id"},
		{"user_id", "l.user_id"}, {"error_code", "l.error_code"}, {"idempotency_key", "l.idempotency_key"}} {
		if v := q.Get(f.param); v != "" {
			add(f.col+" = $%d", v)
		}
	}
	from, to, err := httpx.TimeRange(r, "created")
	if err != nil {
		return err
	}
	if from != nil {
		add("l.created_at >= $%d", *from)
	}
	if to != nil {
		add("l.created_at <= $%d", *to)
	}
	if pg.StartingAfter != "" {
		add("(l.created_at, l.id) < (SELECT created_at, id FROM request_logs WHERE id = $%d AND tenant_id = $1 AND environment = $2)", pg.StartingAfter)
	}
	args = append(args, pg.Limit+1)
	query := `SELECT l.id, l.method, l.path, l.status, l.duration_ms, l.environment, coalesce(l.api_key_id,''), coalesce(k.display,''),
			coalesce(l.user_id,''), coalesce(u.email,''), coalesce(l.idempotency_key,''), coalesce(l.error_code,''),
			coalesce(l.object_id,''), l.ip, l.created_at
		FROM request_logs l
		LEFT JOIN api_keys k ON k.id = l.api_key_id
		LEFT JOIN users u ON u.id = l.user_id
		WHERE ` + strings.Join(where, " AND ") + fmt.Sprintf(` ORDER BY l.created_at DESC, l.id DESC LIMIT $%d`, len(args))
	var out []requestLogOut
	err = s.cfg.DB.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		rows, err := tx.Query(r.Context(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l requestLogOut
			var ip *netip.Addr
			var created time.Time
			var display, email string
			if err := rows.Scan(&l.ID, &l.Method, &l.Path, &l.Status, &l.DurationMS, &l.Environment, &l.APIKeyID, &display,
				&l.UserID, &email, &l.IdempotencyKey, &l.ErrorCode, &l.ObjectID, &ip, &created); err != nil {
				return err
			}
			l.Object, l.RequestID, l.CreatedAt = "request_log", l.ID, Time(created)
			if ip != nil {
				l.IP = ip.String()
			}
			if display != "" {
				l.APIKeyPrefix, _, _ = strings.Cut(display, "…")
			}
			switch {
			case email != "":
				l.Actor = email
			case l.APIKeyPrefix != "":
				l.Actor = l.APIKeyPrefix
			}
			out = append(out, l)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	more := len(out) > pg.Limit
	if more {
		out = out[:pg.Limit]
	}
	if out == nil {
		out = []requestLogOut{}
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

// likeEscape escapes LIKE metacharacters.
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
