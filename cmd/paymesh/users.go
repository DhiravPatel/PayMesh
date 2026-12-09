package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webauthn"
)

// newMailer builds the e-mail sender from configuration. With PAYMESH_EMAIL_TRANSPORT=off it
// has no transport and queues nothing.
func newMailer(c *config.Config, v *vault.Vault, log *slog.Logger) *notify.Mailer {
	m := &notify.Mailer{From: c.EmailFrom, Sealer: v, BaseURL: c.BaseURL(), Log: log}
	switch c.EmailTransport {
	case "smtp":
		m.Transport = &notify.SMTP{Addr: c.SMTPAddr, Username: c.SMTPUsername, Password: c.SMTPPassword, TLS: c.SMTPTLS}
	case "file":
		m.Transport = notify.Dir{Path: c.EmailFileDir}
	}
	return m
}

// newUsers builds the dashboard account service.
func newUsers(c *config.Config, d *db.DB, v *vault.Vault, mail *notify.Mailer, log *slog.Logger) *auth.Users {
	enc, dec := mfaCrypto(v)
	u := &auth.Users{DB: d, EncryptMFA: enc, DecryptMFA: dec, IdleTimeout: c.SessionIdleTimeout, MaxAge: c.SessionMaxAge,
		// Password hashes keyed by the previous pepper verify and are rewritten at the next sign-in.
		Pepper: c.SecretPepper, PepperPrevious: c.SecretPepperPrevious,
		Breach: auth.NewBreachChecker(c.PasswordBreachCheck, log), Mail: mail, Log: log}
	if c.WebAuthnRPID != "" {
		u.WebAuthn = &webauthn.RelyingParty{ID: c.WebAuthnRPID, Name: "PayMesh",
			Origins: []string{strings.ToLower(c.PublicBaseURL.Scheme + "://" + c.PublicBaseURL.Host)}}
	}
	return u
}

// mailEndpointDisabled tells the tenant's active owners that an endpoint was disabled
// automatically (07 §7.2.3).
func mailEndpointDisabled(ctx context.Context, d *db.DB, mail *notify.Mailer, sc db.Scope, endpointID, url, reason string) error {
	if !mail.Enabled() {
		return nil
	}
	return d.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT u.email, t.name FROM memberships m JOIN users u ON u.id = m.user_id JOIN tenants t ON t.id = m.tenant_id
			WHERE m.tenant_id = $1 AND m.role = 'owner' AND u.status = 'active' ORDER BY u.id`, sc.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		var out []notify.WebhookEndpointDisabled
		for rows.Next() {
			n := notify.WebhookEndpointDisabled{TenantID: sc.TenantID, Environment: sc.Environment, EndpointID: endpointID, URL: url,
				Reason: strings.TrimPrefix(reason, "endpoint disabled: ")}
			if err := rows.Scan(&n.To, &n.Tenant); err != nil {
				return err
			}
			out = append(out, n)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, n := range out {
			// An owner such as admin@localhost may have no deliverable address: tell the others.
			if err := mail.WebhookEndpointDisabled(ctx, tx, n); err != nil && !errors.Is(err, notify.ErrRecipient) {
				return err
			}
		}
		return nil
	})
}

// cmdUsers recovers dashboard accounts whose owner lost every second factor, or the password on
// a server without e-mail. Whoever runs it has the server's configuration, and must check that
// the request really comes from the account's owner (ASVS V2.5.7).
func cmdUsers(ctx context.Context, args []string) error {
	return subcommand(ctx, "users", args, map[string]func(context.Context, []string) error{
		"reset-mfa":           usersResetMFA,
		"password-reset-link": usersPasswordResetLink,
	})
}

// userCommand parses --email and runs fn in one transaction with an account service.
func userCommand(ctx context.Context, name string, args []string, fn func(ctx context.Context, tx db.Tx, u *auth.Users, email string) error) (*config.Config, error) {
	fs := newFlags(name, "--email <email> [-config file]")
	file := fs.String("config", "", "config file")
	email := fs.String("email", "", "e-mail address of the dashboard account (required)")
	if err := parseFlags(fs, args); err != nil {
		return nil, err
	}
	if *email == "" || fs.NArg() > 0 {
		fs.Usage()
		return nil, errUsage
	}
	c, err := loadConfig(*file, false)
	if err != nil {
		return nil, err
	}
	d, err := openDB(ctx, c, "paymesh-users")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	v, _, err := openVault(ctx, c, d)
	if err != nil {
		return nil, err
	}
	log := newLogger(c.LogLevel)
	u := newUsers(c, d, v, newMailer(c, v, log), log)
	err = d.System(ctx, func(tx db.Tx) error { return fn(ctx, tx, u, *email) })
	if errors.Is(err, auth.ErrUserNotFound) {
		return nil, fmt.Errorf("no active account with the address %s", *email)
	}
	return c, err
}

func auditUserCommand(ctx context.Context, tx db.Tx, action, userID, tenantID string) error {
	_, err := audit.Write(ctx, tx, audit.Event{TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "paymesh-cli",
		Action: action, ObjectType: "user", ObjectID: userID})
	return err
}

func usersResetMFA(ctx context.Context, args []string) error {
	_, err := userCommand(ctx, "users reset-mfa", args, func(ctx context.Context, tx db.Tx, u *auth.Users, email string) error {
		userID, tenantID, err := u.ResetMFA(ctx, tx, email)
		if err != nil {
			return err
		}
		return auditUserCommand(ctx, tx, "user.mfa_reset", userID, tenantID)
	})
	if err != nil {
		return err
	}
	stdout("Second factors and recovery codes removed; the account is signed out everywhere.\n" +
		"The user signs in with the password and sets up two-step verification again.\n")
	return nil
}

func usersPasswordResetLink(ctx context.Context, args []string) error {
	var token string
	var expires time.Time
	c, err := userCommand(ctx, "users password-reset-link", args, func(ctx context.Context, tx db.Tx, u *auth.Users, email string) error {
		var userID, tenantID string
		var err error
		if token, expires, userID, tenantID, err = u.PasswordResetLink(ctx, tx, email, "paymesh-cli"); err != nil {
			return err
		}
		return auditUserCommand(ctx, tx, "user.password_reset_link_created", userID, tenantID)
	})
	if err != nil {
		return err
	}
	stdout("%s\n\nThe link works once and expires at %s. Give it to the account's owner only.\n"+
		"A second factor is still asked for when the account has one.\n", c.BaseURL()+auth.ResetPath(token), expires.UTC().Format(time.RFC3339))
	return nil
}
