package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

// InvitationTTL is how long an invitation link stays valid.
const InvitationTTL = 72 * time.Hour

// Users of a tenant are its memberships. users and memberships are not tenant-scoped tables
// (a user may belong to several tenants), so every query here filters on the caller's tenant
// explicitly and runs with the system role.
func (s *Server) userRoutes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/users", s.listUsers)
	httpx.Route(m, "POST /v1/admin/users", s.createUser)
	httpx.Route(m, "GET /v1/admin/users/{id}", s.getUser)
	httpx.Route(m, "PATCH /v1/admin/users/{id}", s.updateUser)
	httpx.Route(m, "DELETE /v1/admin/users/{id}", s.removeUser)
}

type userOut struct {
	ID         string `json:"id"`
	Object     string `json:"object"`
	Email      string `json:"email"`
	Name       string `json:"name,omitempty"`
	Role       string `json:"role"`
	Status     string `json:"status"`
	MFAEnabled bool   `json:"mfa_enabled"`
	// RefundLimit is the support role's per-refund maximum in minor units (09 §9.4); null when
	// unset, in which case support cannot refund.
	RefundLimit *int64 `json:"refund_limit"`
	LastLoginAt *Time  `json:"last_login_at,omitempty"`
	CreatedAt   Time   `json:"created_at"`
	// InviteURL is returned once, by the request that created the invitation.
	InviteURL string `json:"invite_url,omitempty"`
}

const userCols = `u.id, u.email, coalesce(u.name,''), m.role, u.status, u.mfa_enabled, m.refund_limit, u.last_login_at, u.created_at`

func scanUser(row pgx.Row) (*userOut, error) {
	var u userOut
	var last *time.Time
	var created time.Time
	if err := row.Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.Status, &u.MFAEnabled, &u.RefundLimit, &last, &created); err != nil {
		return nil, db.NotFound(err)
	}
	u.Object, u.LastLoginAt, u.CreatedAt = "user", tptr(last), Time(created)
	return &u, nil
}

func getMember(ctx context.Context, tx db.Tx, tenantID, userID string, lock bool) (*userOut, error) {
	q := `SELECT ` + userCols + ` FROM memberships m JOIN users u ON u.id = m.user_id WHERE m.tenant_id = $1 AND m.user_id = $2`
	if lock {
		q += ` FOR UPDATE OF m`
	}
	u, err := scanUser(tx.QueryRow(ctx, q, tenantID, userID))
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("user", userID)
	}
	return u, err
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) error {
	p, err := adminAccess(r, "", false, auth.RoleOwner, auth.RoleAdmin)
	if err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	var list []*userOut
	err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		args := []any{p.TenantID, pg.Limit + 1}
		q := `SELECT ` + userCols + ` FROM memberships m JOIN users u ON u.id = m.user_id WHERE m.tenant_id = $1`
		if pg.StartingAfter != "" {
			args = append(args, pg.StartingAfter)
			q += ` AND u.id > $3`
		}
		rows, err := tx.Query(r.Context(), q+` ORDER BY u.id LIMIT $2`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			u, err := scanUser(rows)
			if err != nil {
				return err
			}
			list = append(list, u)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	more := len(list) > pg.Limit
	if more {
		list = list[:pg.Limit]
	}
	if list == nil {
		list = []*userOut{}
	}
	next := ""
	if len(list) > 0 {
		next = list[len(list)-1].ID
	}
	httpx.List(w, list, more, next)
	return nil
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request) error {
	p, err := adminAccess(r, "", false, auth.RoleOwner, auth.RoleAdmin)
	if err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "usr_")
	if err != nil {
		return err
	}
	var u *userOut
	err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		var err error
		u, err = getMember(r.Context(), tx, p.TenantID, id, false)
		return err
	})
	if err != nil {
		return err
	}
	httpx.OK(w, u)
	return nil
}

// userAdmin authorizes user management: users:write (owner/admin) or a secret key, with
// recent re-authentication for dashboard users (membership changes grant access to live data).
func (s *Server) userAdmin(r *http.Request) (*auth.Principal, error) {
	p, err := adminAccess(r, auth.ScopeUsersWrite, false, auth.RoleOwner, auth.RoleAdmin)
	if err != nil {
		return nil, err
	}
	if err := httpx.RequireReauth(r, s.cfg.Now()); err != nil {
		return nil, err
	}
	return p, nil
}

// canGrant reports whether p may give or take away role: only owners manage owners.
func canGrant(p *auth.Principal, role string) bool {
	if role != auth.RoleOwner {
		return true
	}
	return p.Kind == auth.KindUser && p.Role == auth.RoleOwner
}

type userCreateRequest struct {
	Email string `json:"email"`
	Name  string `json:"name"`
	Role  string `json:"role"`
}

// createUser invites a user to the tenant. A new address gets an invited account and a
// one-time invitation link (invite_url, valid InvitationTTL); an existing account is added as
// a member directly.
func (s *Server) createUser(w http.ResponseWriter, r *http.Request) error {
	// Authorize before validating the body (09 §9.4).
	p, err := s.userAdmin(r)
	if err != nil {
		return err
	}
	var req userCreateRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	if req.Email == "" || len(req.Email) > 254 || !strings.Contains(req.Email, "@") || strings.ContainsAny(req.Email, " \t\r\n<>") {
		return apierr.Invalid("email", "a valid email address is required")
	}
	if !auth.ValidRole(req.Role) {
		return apierr.Invalid("role", "role must be one of %s", strings.Join(auth.Roles, ", "))
	}
	if len(req.Name) > 200 {
		return apierr.Invalid("name", "name must be at most 200 characters")
	}
	if !canGrant(p, req.Role) {
		return apierr.Param("permission_denied", "role", "only owners can add owners")
	}
	var u *userOut
	var token string
	err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		ctx := r.Context()
		var existing, status string
		err := tx.QueryRow(ctx, `SELECT id, status FROM users WHERE email = $1 FOR UPDATE`, req.Email).Scan(&existing, &status)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			nu, err := auth.CreateUser(ctx, tx, req.Email, req.Name, "", p.TenantID, req.Role)
			if err != nil {
				if strings.Contains(err.Error(), "email") { // validation or a concurrent duplicate
					return apierr.Invalid("email", "%s", err.Error())
				}
				return err
			}
			existing, status = nu.ID, nu.Status
		case err != nil:
			return err
		default:
			tag, err := tx.Exec(ctx, `INSERT INTO memberships (user_id, tenant_id, role) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`,
				existing, p.TenantID, req.Role)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return apierr.Invalid("email", "%s is already a member of this account", req.Email)
			}
		}
		if status == "invited" {
			if token, err = auth.Invite(ctx, tx, existing, p.TenantID, p.ActorID(), InvitationTTL); err != nil {
				return err
			}
		}
		if u, err = getMember(ctx, tx, p.TenantID, existing, false); err != nil {
			return err
		}
		return auditTx(ctx, tx, r, "user.invited", "user", existing, map[string]any{"role": req.Role, "new_account": token != ""})
	})
	if err != nil {
		return err
	}
	if token != "" {
		// The token travels in the fragment: it never reaches server logs or Referer headers.
		u.InviteURL = s.cfg.BaseURL + "/dashboard/accept-invite#token=" + url.QueryEscape(token)
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.Created(w, u)
	return nil
}

type userUpdateRequest struct {
	Role   *string `json:"role"`
	Status *string `json:"status"`
	// RefundLimit sets the per-refund maximum (minor units) used by the support role.
	RefundLimit *int64 `json:"refund_limit"`
}

// maxRefundLimit matches the largest accepted amount (04 §4.3.1).
const maxRefundLimit = 1_000_000_000_000_000

// ownerCount counts the tenant's active owners (locking their memberships).
func ownerCount(ctx context.Context, tx db.Tx, tenantID string) (int, error) {
	rows, err := tx.Query(ctx, `SELECT m.user_id FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.role = 'owner' AND u.status = 'active' FOR UPDATE OF m`, tenantID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
	}
	return n, rows.Err()
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.IDParam(r, "id", "usr_")
	if err != nil {
		return err
	}
	// Authorize before validating the body (09 §9.4).
	p, err := s.userAdmin(r)
	if err != nil {
		return err
	}
	var req userUpdateRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Role == nil && req.Status == nil && req.RefundLimit == nil {
		return apierr.New("invalid_request", "send role, status and/or refund_limit")
	}
	if req.RefundLimit != nil && (*req.RefundLimit < 0 || *req.RefundLimit > maxRefundLimit) {
		return apierr.Invalid("refund_limit", "refund_limit must be between 0 and %d (minor units)", int64(maxRefundLimit))
	}
	if req.Role != nil && !auth.ValidRole(*req.Role) {
		return apierr.Invalid("role", "role must be one of %s", strings.Join(auth.Roles, ", "))
	}
	if req.Status != nil && *req.Status != "active" && *req.Status != "disabled" {
		return apierr.Invalid("status", "status must be active or disabled")
	}
	var u *userOut
	err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		ctx := r.Context()
		cur, err := getMember(ctx, tx, p.TenantID, id, true)
		if err != nil {
			return err
		}
		losesOwner := cur.Role == auth.RoleOwner &&
			((req.Role != nil && *req.Role != auth.RoleOwner) || (req.Status != nil && *req.Status == "disabled"))
		if req.Role != nil && *req.Role != cur.Role {
			if !canGrant(p, *req.Role) || !canGrant(p, cur.Role) {
				return apierr.Param("permission_denied", "role", "only owners can grant or remove the owner role")
			}
		}
		if losesOwner {
			if n, err := ownerCount(ctx, tx, p.TenantID); err != nil {
				return err
			} else if n <= 1 {
				return apierr.Transition("this is the account's last owner; make someone else owner first")
			}
		}
		if req.Role != nil && *req.Role != cur.Role {
			if _, err := tx.Exec(ctx, `UPDATE memberships SET role = $3 WHERE tenant_id = $1 AND user_id = $2`, p.TenantID, id, *req.Role); err != nil {
				return err
			}
			if err := auditTx(ctx, tx, r, "user.role_changed", "user", id, map[string]any{"from": cur.Role, "to": *req.Role}); err != nil {
				return err
			}
		}
		if req.Status != nil && *req.Status != cur.Status {
			if err := s.setUserStatus(ctx, tx, r, p, cur, *req.Status); err != nil {
				return err
			}
		}
		if req.RefundLimit != nil && (cur.RefundLimit == nil || *cur.RefundLimit != *req.RefundLimit) {
			if _, err := tx.Exec(ctx, `UPDATE memberships SET refund_limit = $3 WHERE tenant_id = $1 AND user_id = $2`, p.TenantID, id, *req.RefundLimit); err != nil {
				return err
			}
			if err := auditTx(ctx, tx, r, "user.refund_limit_changed", "user", id, map[string]any{"from": cur.RefundLimit, "to": *req.RefundLimit}); err != nil {
				return err
			}
		}
		u, err = getMember(ctx, tx, p.TenantID, id, false)
		return err
	})
	if err != nil {
		return err
	}
	httpx.OK(w, u)
	return nil
}

// setUserStatus disables or re-enables an account. The status is global to the user, so a
// tenant may only change it for users that belong to no other tenant; for shared users the
// membership is removed instead (DELETE).
func (s *Server) setUserStatus(ctx context.Context, tx db.Tx, r *http.Request, p *auth.Principal, cur *userOut, status string) error {
	if p.Kind == auth.KindUser && p.UserID == cur.ID {
		return apierr.Param("invalid_request", "status", "you cannot change your own status")
	}
	if cur.Status == "invited" {
		return apierr.Transition("the user has not accepted the invitation yet; remove them instead")
	}
	var others int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM memberships WHERE user_id = $1 AND tenant_id <> $2`, cur.ID, p.TenantID).Scan(&others); err != nil {
		return err
	}
	if others > 0 {
		return apierr.Transition("this user also belongs to other accounts; remove them from this account instead")
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET status = $2 WHERE id = $1`, cur.ID, status); err != nil {
		return err
	}
	action := "user.enabled"
	if status == "disabled" {
		action = "user.disabled"
		if _, err := tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, cur.ID); err != nil {
			return err
		}
	}
	return auditTx(ctx, tx, r, action, "user", cur.ID, nil)
}

// removeUser removes the membership, ends the user's sessions in this tenant and cancels
// pending invitations to it. The user account and its audit history remain.
func (s *Server) removeUser(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.IDParam(r, "id", "usr_")
	if err != nil {
		return err
	}
	p, err := s.userAdmin(r)
	if err != nil {
		return err
	}
	err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		ctx := r.Context()
		cur, err := getMember(ctx, tx, p.TenantID, id, true)
		if err != nil {
			return err
		}
		if cur.Role == auth.RoleOwner {
			if !canGrant(p, auth.RoleOwner) {
				return apierr.New("permission_denied", "only owners can remove an owner")
			}
			if n, err := ownerCount(ctx, tx, p.TenantID); err != nil {
				return err
			} else if n <= 1 && cur.Status == "active" {
				return apierr.Transition("this is the account's last owner; make someone else owner first")
			}
		}
		for _, q := range []string{
			`DELETE FROM memberships WHERE tenant_id = $1 AND user_id = $2`,
			`UPDATE user_sessions SET revoked_at = now() WHERE tenant_id = $1 AND user_id = $2 AND revoked_at IS NULL`,
			`DELETE FROM user_invitations WHERE tenant_id = $1 AND user_id = $2 AND used_at IS NULL`,
		} {
			if _, err := tx.Exec(ctx, q, p.TenantID, id); err != nil {
				return err
			}
		}
		return auditTx(ctx, tx, r, "user.removed", "user", id, map[string]any{"role": cur.Role})
	})
	if err != nil {
		return err
	}
	httpx.OK(w, deleted{ID: id, Object: "user", Deleted: true})
	return nil
}
