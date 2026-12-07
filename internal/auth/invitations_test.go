package auth

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// Invitations are bound to one (user, tenant, role) membership (09 §9.4): a token chooses the
// password only of the account its own tenant's invitation created, and an account that exists
// apart from the invitation joins a tenant only with its current password.

func invTx[T any](t *testing.T, d *db.DB, fn func(ctx context.Context, tx db.Tx) (T, error)) T {
	t.Helper()
	var out T
	if err := d.System(context.Background(), func(tx db.Tx) error {
		var err error
		out, err = fn(context.Background(), tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func inviteEmail(t *testing.T, d *db.DB, email, tenantID, role string) *Invitation {
	t.Helper()
	return invTx(t, d, func(ctx context.Context, tx db.Tx) (*Invitation, error) {
		return InviteByEmail(ctx, tx, InviteRequest{Email: email, Name: "Typed by " + tenantID, TenantID: tenantID, Role: role,
			CreatedBy: "usr_inviter", TTL: time.Hour})
	})
}

func invMembership(t *testing.T, d *db.DB, userID, tenantID string) string {
	t.Helper()
	return invTx(t, d, func(ctx context.Context, tx db.Tx) (string, error) {
		var role string
		err := tx.QueryRow(ctx, `SELECT coalesce((SELECT role FROM memberships WHERE user_id = $1 AND tenant_id = $2), '')`, userID, tenantID).Scan(&role)
		return role, err
	})
}

func canLogin(u *Users, email, pw string) bool {
	_, err := u.Login(context.Background(), email, pw, "", netip.Addr{}, "t")
	return err == nil
}

func TestInvitationOfAnotherTenantCannotTakeOverAccount(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	a, b := testdb.SeedTenant(t, d, "ten_inv_a"), testdb.SeedTenant(t, d, "ten_inv_b")
	u := &Users{DB: d}
	const email, own, foreign = "newhire@inv.example.com", "the invitee's own password", "chosen by tenant b admin"

	invA := inviteEmail(t, d, email, a, RoleAdmin)
	if invA.PublicID != invA.UserID || invMembership(t, d, invA.UserID, a) != RoleAdmin {
		t.Fatalf("new address: public id %s, user %s, membership %q", invA.PublicID, invA.UserID, invMembership(t, d, invA.UserID, a))
	}
	invB := inviteEmail(t, d, email, b, RoleReadOnly)
	if invB.UserID != invA.UserID || invB.PublicID == invB.UserID {
		t.Fatalf("existing account must get a fresh public id: %+v", invB)
	}
	if invB.Name != "Typed by "+b || invB.Email != email || invB.Role != RoleReadOnly {
		t.Fatalf("invitation shows what the inviter typed: %+v", invB)
	}
	if r := invMembership(t, d, invB.UserID, b); r != "" {
		t.Fatalf("membership of B added before acceptance: %q", r)
	}

	// B's token cannot choose the password of the account A's invitation created.
	if err := u.AcceptInvite(ctx, invB.Token, foreign); !errors.Is(err, ErrInvitationInvalid) {
		t.Fatalf("foreign token set the password: %v", err)
	}
	if canLogin(u, email, foreign) {
		t.Fatal("tenant B's password opens the account")
	}
	// A's token does; the account joins A only.
	if err := u.AcceptInvite(ctx, invA.Token, own); err != nil {
		t.Fatal(err)
	}
	if !canLogin(u, email, own) || invMembership(t, d, invA.UserID, b) != "" {
		t.Fatal("after accepting A's invitation")
	}
	// A used token never works again, whatever password it carries.
	if err := u.AcceptInvite(ctx, invA.Token, foreign); !errors.Is(err, ErrInvitationInvalid) {
		t.Fatalf("used token: %v", err)
	}
	// B's token now needs the account's current password, and never changes it.
	if err := u.AcceptInvite(ctx, invB.Token, foreign); !errors.Is(err, ErrInvitationInvalid) {
		t.Fatalf("wrong current password: %v", err)
	}
	if err := u.AcceptInvite(ctx, invB.Token, own); err != nil {
		t.Fatalf("current password: %v", err)
	}
	if r := invMembership(t, d, invB.UserID, b); r != RoleReadOnly {
		t.Fatalf("membership of B after acceptance: %q", r)
	}
	if !canLogin(u, email, own) || canLogin(u, email, foreign) {
		t.Fatal("the password changed")
	}
}

func TestStaleInvitationCannotResetActivePassword(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	a, b := testdb.SeedTenant(t, d, "ten_inv_sa"), testdb.SeedTenant(t, d, "ten_inv_sb")
	u := &Users{DB: d}
	const email, own = "stale@inv.example.com", "the invitee's own password"
	inv := inviteEmail(t, d, email, a, RoleDeveloper)
	// A second link for the same membership, and an invitation of another tenant.
	second := invTx(t, d, func(ctx context.Context, tx db.Tx) (string, error) {
		return Invite(ctx, tx, inv.UserID, a, "usr_inviter", time.Hour)
	})
	other := inviteEmail(t, d, email, b, RoleFinance)
	if err := u.AcceptInvite(ctx, inv.Token, own); err != nil {
		t.Fatal(err)
	}
	// The other unused token of the same tenant stopped working.
	if err := u.AcceptInvite(ctx, second, own); !errors.Is(err, ErrInvitationInvalid) {
		t.Fatalf("second token of the same tenant after acceptance: %v", err)
	}
	// Another tenant's invitation stays pending; it needs the current password.
	if err := u.AcceptInvite(ctx, other.Token, "a brand new password"); !errors.Is(err, ErrInvitationInvalid) {
		t.Fatalf("other tenant's token reset the password: %v", err)
	}
	if !canLogin(u, email, own) {
		t.Fatal("the invitee is locked out of the account")
	}
	if err := u.AcceptInvite(ctx, other.Token, own); err != nil || invMembership(t, d, inv.UserID, b) != RoleFinance {
		t.Fatalf("other tenant's invitation with the current password: %v", err)
	}
}

func TestInvitationTokenLimitsPasswordGuesses(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	a, b := testdb.SeedTenant(t, d, "ten_inv_ga"), testdb.SeedTenant(t, d, "ten_inv_gb")
	u := &Users{DB: d}
	const email, own = "guess@inv.example.com", "the invitee's own password"
	if err := u.AcceptInvite(ctx, inviteEmail(t, d, email, a, RoleAdmin).Token, own); err != nil {
		t.Fatal(err)
	}
	inv := inviteEmail(t, d, email, b, RoleReadOnly)
	for i := 0; i < maxInviteAttempts; i++ {
		if err := u.AcceptInvite(ctx, inv.Token, "wrong guess number "+string(rune('a'+i))); !errors.Is(err, ErrInvitationInvalid) {
			t.Fatalf("guess %d: %v", i, err)
		}
	}
	if err := u.AcceptInvite(ctx, inv.Token, own); !errors.Is(err, ErrInvitationInvalid) {
		t.Fatalf("token still works after %d wrong passwords: %v", maxInviteAttempts, err)
	}
	failed := invTx(t, d, func(ctx context.Context, tx db.Tx) (int, error) {
		var n int
		err := tx.QueryRow(ctx, `SELECT failed_logins FROM users WHERE email = $1`, email).Scan(&n)
		return n, err
	})
	if failed < maxInviteAttempts {
		t.Fatalf("wrong passwords must count towards the sign-in lockout: failed_logins = %d", failed)
	}
	// Too short or too long: refused before the token is looked at, for either kind of token.
	if err := u.AcceptInvite(ctx, inviteEmail(t, d, "short@inv.example.com", a, RoleAdmin).Token, "short"); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("short password: %v", err)
	}
}

func TestInvitationAnswersAlikeAndAdoptsAbandonedAccounts(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	a, b := testdb.SeedTenant(t, d, "ten_inv_aa"), testdb.SeedTenant(t, d, "ten_inv_ab")
	u := &Users{DB: d}
	const email = "left@inv.example.com"
	again := func(tenantID string) error {
		return d.System(ctx, func(tx db.Tx) error {
			_, err := InviteByEmail(ctx, tx, InviteRequest{Email: email, TenantID: tenantID, Role: RoleAdmin, TTL: time.Hour})
			return err
		})
	}
	inv := inviteEmail(t, d, email, a, RoleAdmin)
	pending := inviteEmail(t, d, email, b, RoleAdmin)
	// Inviting again gets one answer whether the address became a member at once (a new
	// address) or only has a pending invitation (an existing account).
	for _, tenant := range []string{a, b} {
		if err := again(tenant); !errors.Is(err, ErrAlreadyInvited) {
			t.Fatalf("second invitation by %s: %v", tenant, err)
		}
	}
	// Tenant A withdraws its invitation (DELETE /v1/admin/users/{id}). B's pending one still
	// cannot choose the password: it was issued while A's could.
	invTx(t, d, func(ctx context.Context, tx db.Tx) (any, error) {
		for _, q := range []string{`DELETE FROM memberships WHERE user_id = $1 AND tenant_id = $2`,
			`DELETE FROM user_invitations WHERE user_id = $1 AND tenant_id = $2`} {
			if _, err := tx.Exec(ctx, q, inv.UserID, a); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	if err := u.AcceptInvite(ctx, pending.Token, "any password at all"); !errors.Is(err, ErrInvitationInvalid) {
		t.Fatalf("token issued while another tenant's could choose the password: %v", err)
	}
	// A new invitation of the abandoned, never-activated account may.
	invTx(t, d, func(ctx context.Context, tx db.Tx) (any, error) {
		_, err := tx.Exec(ctx, `DELETE FROM user_invitations WHERE user_id = $1 AND tenant_id = $2`, inv.UserID, b)
		return nil, err
	})
	adopted := inviteEmail(t, d, email, b, RoleDeveloper)
	if adopted.PublicID == adopted.UserID {
		t.Fatal("an account that existed gets a fresh public id")
	}
	if err := u.AcceptInvite(ctx, adopted.Token, "chosen by the invitee"); err != nil {
		t.Fatalf("abandoned account: %v", err)
	}
	if invMembership(t, d, adopted.UserID, b) != RoleDeveloper || !canLogin(u, email, "chosen by the invitee") {
		t.Fatal("after accepting the adopting invitation")
	}
}
