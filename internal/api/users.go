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
	"github.com/paymesh/paymesh/internal/notify"
)

// InvitationTTL is how long an invitation link stays valid.
const InvitationTTL = 72 * time.Hour

// Users of a tenant are its memberships, plus its pending invitations of accounts that already
// existed (they become members only when they accept; auth.InviteByEmail). users, memberships
// and user_invitations are not tenant-scoped tables (a user may belong to several tenants), so
// every query here filters on the caller's tenant explicitly and runs with the system role.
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
	// RefundLimit is the support role's rolling 24-hour refund maximum (09 §9.4; minor units,
	// same currency; failed and cancelled refunds do not count); null when unset, in which case
	// support cannot refund.
	RefundLimit *int64 `json:"refund_limit"`
	LastLoginAt *Time  `json:"last_login_at,omitempty"`
	CreatedAt   Time   `json:"created_at"`
	// InviteURL is returned once, by the request that created the invitation, and only when the
	// server does not e-mail it (InviteEmailed false): otherwise whoever invites could open it and
	// set the password of an account for an address they do not own.
	InviteURL string `json:"invite_url,omitempty"`
	// InviteEmailed: the server also e-mails InviteURL to the invited address.
	InviteEmailed bool `json:"invite_emailed,omitempty"`

	// userID is the account behind the row: ID, except for a pending invitation, whose ID is
	// the invitation's own (auth.Invitation.PublicID).
	userID string
}

// memberCols select a membership. inviteeCols select a pending invitation of an account that is
// not a member yet: only what the inviter typed, nothing about the account (its profile,
// status, MFA and sign-ins belong to whoever already owns it).
const (
	memberCols  = `u.id, u.email, coalesce(u.name,''), m.role, u.status, u.mfa_enabled, m.refund_limit, u.last_login_at, u.created_at, u.id`
	inviteeCols = `i.public_id, u.email, coalesce(i.name,''), i.role, 'invited', false, i.refund_limit, NULL::timestamptz, i.created_at, i.user_id`
	// pendingInvitation: an unused invitation (expired ones too, so they can be seen and
	// removed) of a user that has no membership of the tenant.
	pendingInvitation = `i.used_at IS NULL AND i.role IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM memberships mm WHERE mm.user_id = i.user_id AND mm.tenant_id = i.tenant_id)`
)

func scanUser(row pgx.Row) (*userOut, error) {
	var u userOut
	var last *time.Time
	var created time.Time
	if err := row.Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.Status, &u.MFAEnabled, &u.RefundLimit, &last, &created, &u.userID); err != nil {
		return nil, db.NotFound(err)
	}
	u.Object, u.LastLoginAt, u.CreatedAt = "user", tptr(last), Time(created)
	return &u, nil
}

// getMember loads a member of the tenant, or a pending invitation by the id it answered with.
func getMember(ctx context.Context, tx db.Tx, tenantID, id string, lock bool) (*userOut, error) {
	u, err := memberRow(ctx, tx, tenantID, id, lock)
	if errors.Is(err, db.ErrNotFound) {
		u, err = inviteeRow(ctx, tx, tenantID, id, lock)
	}
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("user", id)
	}
	return u, err
}

func memberRow(ctx context.Context, tx db.Tx, tenantID, userID string, lock bool) (*userOut, error) {
	q := `SELECT ` + memberCols + ` FROM memberships m JOIN users u ON u.id = m.user_id WHERE m.tenant_id = $1 AND m.user_id = $2`
	if lock {
		q += ` FOR UPDATE OF m`
	}
	return scanUser(tx.QueryRow(ctx, q, tenantID, userID))
}

// inviteeRow resolves an invitation's id (auth.Invitation.PublicID): the pending invitation,
// or once accepted the membership it created.
func inviteeRow(ctx context.Context, tx db.Tx, tenantID, id string, lock bool) (*userOut, error) {
	var userID string
	if err := tx.QueryRow(ctx, `SELECT user_id FROM user_invitations WHERE tenant_id = $1 AND public_id = $2
		ORDER BY created_at DESC LIMIT 1`, tenantID, id).Scan(&userID); err != nil {
		return nil, db.NotFound(err)
	}
	if u, err := memberRow(ctx, tx, tenantID, userID, lock); !errors.Is(err, db.ErrNotFound) {
		return u, err
	}
	q := `SELECT ` + inviteeCols + ` FROM user_invitations i JOIN users u ON u.id = i.user_id
		WHERE i.tenant_id = $1 AND i.public_id = $2 AND ` + pendingInvitation + ` ORDER BY i.created_at DESC LIMIT 1`
	if lock {
		q += ` FOR UPDATE OF i`
	}
	return scanUser(tx.QueryRow(ctx, q, tenantID, id))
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
		q := `SELECT x.* FROM (
			SELECT ` + memberCols + ` FROM memberships m JOIN users u ON u.id = m.user_id WHERE m.tenant_id = $1
			UNION ALL
			SELECT p.* FROM (SELECT DISTINCT ON (i.user_id) ` + inviteeCols + `
				FROM user_invitations i JOIN users u ON u.id = i.user_id
				WHERE i.tenant_id = $1 AND ` + pendingInvitation + `
				ORDER BY i.user_id, i.created_at DESC) p
		) x (id, email, name, role, status, mfa_enabled, refund_limit, last_login_at, created_at, user_id)
		WHERE x.id > $3 ORDER BY x.id LIMIT $2`
		rows, err := tx.Query(r.Context(), q, p.TenantID, pg.Limit+1, pg.StartingAfter)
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

// userAdmin authorizes user management: users:write (owner/admin) or a live secret key, with
// recent re-authentication for dashboard users (membership changes grant access to live data).
// Test-mode keys never hold users:write (auth.TenantWideScope): a member's role applies to both
// environments.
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

// createUser invites a user to the tenant. It answers alike whether or not the address already
// has an account (D-2): an invitation (status invited, a one-time invite_url valid
// InvitationTTL) under an id of its own. A new address gets an invited account; an existing
// account joins only when its owner accepts with its current password (auth.InviteByEmail).
func (s *Server) createUser(w http.ResponseWriter, r *http.Request) error {
	// Authorize before validating the body (09 §9.4).
	p, err := s.userAdmin(r)
	if err != nil {
		return err
	}
	if err := s.refuseLimitedKey(r, p); err != nil {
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
	var inv *auth.Invitation
	var link string
	mail := s.cfg.Users.Mail
	err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		ctx := r.Context()
		var err error
		inv, err = auth.InviteByEmail(ctx, tx, auth.InviteRequest{Email: req.Email, Name: req.Name, TenantID: p.TenantID,
			Role: req.Role, CreatedBy: p.ActorID(), TTL: InvitationTTL})
		if errors.Is(err, auth.ErrAlreadyInvited) {
			return apierr.Invalid("email", "%s is already a member of this account or has a pending invitation", req.Email)
		}
		if err != nil {
			return err
		}
		// The token travels in the fragment: it never reaches server logs or Referer headers.
		link = s.cfg.BaseURL + "/dashboard/accept-invite#token=" + url.QueryEscape(inv.Token)
		if mail.Enabled() {
			var tenantName string
			if err := tx.QueryRow(ctx, `SELECT name FROM tenants WHERE id = $1`, p.TenantID).Scan(&tenantName); err != nil {
				return err
			}
			err := mail.Invitation(ctx, tx, notify.Invitation{To: inv.Email, Tenant: tenantName, Role: inv.Role, InvitedBy: p.Email,
				Link: link, ExpiresAt: inv.ExpiresAt})
			if errors.Is(err, notify.ErrRecipient) {
				return apierr.Invalid("email", "a valid email address is required")
			}
			if err != nil {
				return err
			}
		}
		// No "new account" detail: the audit log is readable by the tenant.
		return auditTx(ctx, tx, r, "user.invited", "user", inv.PublicID, map[string]any{"role": req.Role})
	})
	if err != nil {
		return err
	}
	u := &userOut{ID: inv.PublicID, Object: "user", Email: inv.Email, Name: inv.Name, Role: inv.Role, Status: "invited",
		CreatedAt: Time(inv.CreatedAt), InviteEmailed: mail.Sends()}
	if !u.InviteEmailed {
		// E-mail is off (or only written to files in development): the inviter passes the link on.
		u.InviteURL = link
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.Created(w, u)
	return nil
}

type userUpdateRequest struct {
	Role   *string `json:"role"`
	Status *string `json:"status"`
	// RefundLimit sets the support role's rolling 24-hour refund maximum (minor units, same
	// currency; failed and cancelled refunds do not count).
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
	if err := s.refuseLimitedKey(r, p); err != nil {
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
		statusChange := req.Status != nil && *req.Status != cur.Status
		limitChange := req.RefundLimit != nil && (cur.RefundLimit == nil || *cur.RefundLimit != *req.RefundLimit)
		// Only owners manage owners: disabling one or changing its refund limit too, as
		// removing one does (removeUser).
		if cur.Role == auth.RoleOwner && (statusChange || limitChange) && !canGrant(p, auth.RoleOwner) {
			return apierr.New("permission_denied", "only owners can change another owner's status or refund limit")
		}
		// Only an active owner counts towards the last-owner rule (ownerCount).
		losesOwner := cur.Role == auth.RoleOwner && cur.Status == "active" &&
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
		// A pending invitation carries the membership it will create, so changes apply to it too.
		if req.Role != nil && *req.Role != cur.Role {
			for _, q := range []string{
				`UPDATE memberships SET role = $3 WHERE tenant_id = $1 AND user_id = $2`,
				`UPDATE user_invitations SET role = $3 WHERE tenant_id = $1 AND user_id = $2 AND used_at IS NULL`,
			} {
				if _, err := tx.Exec(ctx, q, p.TenantID, cur.userID, *req.Role); err != nil {
					return err
				}
			}
			if err := auditTx(ctx, tx, r, "user.role_changed", "user", cur.ID, map[string]any{"from": cur.Role, "to": *req.Role}); err != nil {
				return err
			}
		}
		if statusChange {
			if err := s.setUserStatus(ctx, tx, r, p, cur, *req.Status); err != nil {
				return err
			}
		}
		if limitChange {
			for _, q := range []string{
				`UPDATE memberships SET refund_limit = $3 WHERE tenant_id = $1 AND user_id = $2`,
				`UPDATE user_invitations SET refund_limit = $3 WHERE tenant_id = $1 AND user_id = $2 AND used_at IS NULL`,
			} {
				if _, err := tx.Exec(ctx, q, p.TenantID, cur.userID, *req.RefundLimit); err != nil {
					return err
				}
			}
			if err := auditTx(ctx, tx, r, "user.refund_limit_changed", "user", cur.ID, map[string]any{"from": cur.RefundLimit, "to": *req.RefundLimit}); err != nil {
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
	if p.Kind == auth.KindUser && p.UserID == cur.userID {
		return apierr.Param("invalid_request", "status", "you cannot change your own status")
	}
	if cur.Status == "invited" {
		return apierr.Transition("the user has not accepted the invitation yet; remove them instead")
	}
	var others int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM memberships WHERE user_id = $1 AND tenant_id <> $2`, cur.userID, p.TenantID).Scan(&others); err != nil {
		return err
	}
	if others > 0 {
		return apierr.Transition("this user also belongs to other accounts; remove them from this account instead")
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET status = $2 WHERE id = $1`, cur.userID, status); err != nil {
		return err
	}
	action := "user.enabled"
	if status == "disabled" {
		action = "user.disabled"
		if _, err := tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, cur.userID); err != nil {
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
			if _, err := tx.Exec(ctx, q, p.TenantID, cur.userID); err != nil {
				return err
			}
		}
		// Disabled is a state of the account. Without a membership it opens nothing, and it would keep
		// the person from ever being invited again.
		if _, err := tx.Exec(ctx, `UPDATE users SET status = 'active' WHERE id = $1 AND status = 'disabled' AND password_hash IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM memberships m WHERE m.user_id = $1)`, cur.userID); err != nil {
			return err
		}
		return auditTx(ctx, tx, r, "user.removed", "user", cur.ID, map[string]any{"role": cur.Role})
	})
	if err != nil {
		return err
	}
	httpx.OK(w, deleted{ID: id, Object: "user", Deleted: true})
	return nil
}
