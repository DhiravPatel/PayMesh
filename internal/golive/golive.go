// Package golive answers "is this account ready to take real payments?": GET
// /v1/admin/go_live reads the live environment of the tenant and the instance settings and
// reports, item by item, what passes, what is missing and where to fix it.
//
// It covers what PayMesh can check itself. The rest of the going-live checklist (provider KYC,
// settlement accounts, legal pages, backups) stays a manual list in
// docs/guides/going-live-checklist.md, which the report links to.
package golive

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/connections"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/tenant"
)

// Item statuses. A report is ready when no item failed; warnings are worth fixing but do not
// stop real payments from working.
const (
	Pass = "pass"
	Warn = "warn"
	Fail = "fail"
)

// ChecklistURL is the full going-live checklist, including what PayMesh cannot check.
const ChecklistURL = "https://github.com/paymesh/paymesh/blob/main/docs/guides/going-live-checklist.md"

// Instance holds the instance settings the report looks at (from the process configuration).
type Instance struct {
	// PublicBaseURL is PAYMESH_PUBLIC_BASE_URL; providers send their webhooks under it.
	PublicBaseURL string
	// EnvironmentMode is PAYMESH_ENVIRONMENT_MODE: development or production.
	EnvironmentMode string
	// EmailTransport is PAYMESH_EMAIL_TRANSPORT ("off" sends nothing).
	EmailTransport string
	// SandboxEnabled is PAYMESH_SANDBOX_ENABLED.
	SandboxEnabled bool
	// Heartbeat reports that PAYMESH_HEARTBEAT_URL is set (outside monitoring).
	Heartbeat bool
}

// Connections reads the connections of a scope with their connection check
// (*connections.Service).
type Connections interface {
	States(ctx context.Context, tx db.Tx, sc db.Scope) ([]connections.State, error)
}

// Config holds the service's dependencies.
type Config struct {
	DB          *db.DB
	Connections Connections
	Instance    Instance
	// Now overrides the clock (tests).
	Now func() time.Time
	Log *slog.Logger
}

// Service serves the go-live report.
type Service struct {
	cfg Config
}

// New creates the service.
func New(cfg Config) *Service {
	if cfg.DB == nil || cfg.Connections == nil {
		panic("golive: DB and Connections are required")
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Service{cfg: cfg}
}

// Routes registers the handler.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/go_live", s.get)
}

// Report is the GoLiveReport schema.
type Report struct {
	Object string `json:"object"`
	// Ready: nothing failed, so real payments can work. Warnings may remain.
	Ready bool `json:"ready"`
	// Status is ready, ready_with_warnings or not_ready.
	Status       string     `json:"status"`
	Passed       int        `json:"passed"`
	Warnings     int        `json:"warnings"`
	Failed       int        `json:"failed"`
	Items        []Item     `json:"items"`
	ChecklistURL string     `json:"checklist_url"`
	CheckedAt    stamp.Time `json:"checked_at"`
}

// Item is one check of the report.
type Item struct {
	// ID is stable: public_url, production_mode, live_connection, connections_checked,
	// routing_policy, webhook_endpoint, alert_channel, two_step, live_api_key, email, sandbox,
	// outside_monitoring.
	ID      string `json:"id"`
	Group   string `json:"group"` // instance, providers, operations or security
	Title   string `json:"title"`
	Status  string `json:"status"`
	Message string `json:"message"`
	// Fix names where to fix it: a dashboard path, or "" for instance settings.
	Fix string `json:"fix,omitempty"`
	// Objects lists the records the item is about (connections, endpoints, channels).
	Objects []Object `json:"objects,omitempty"`
}

// Object is a record an item refers to.
type Object struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"` // the item status this record causes
	Detail string `json:"detail,omitempty"`
}

func (s *Service) now() time.Time {
	if s.cfg.Now != nil {
		return s.cfg.Now().UTC()
	}
	return time.Now().UTC()
}

// access allows dashboard owners, admins and developers, and unrestricted live secret keys. A
// test key never sees the live environment.
func access(r *http.Request) error {
	p := httpx.Principal(r)
	if p == nil {
		return apierr.New("authentication_required", "authentication required")
	}
	switch {
	case p.Kind == auth.KindUser:
		if p.Role != auth.RoleOwner && p.Role != auth.RoleAdmin && p.Role != auth.RoleDeveloper {
			return apierr.New("permission_denied", "your role (%s) cannot read the go-live report", p.Role)
		}
	case p.Kind == auth.KindAPIKey && p.KeyKind == "secret":
		if p.Environment != "live" {
			return apierr.New("permission_denied", "the go-live report reads the live environment: use a live secret key or a dashboard session")
		}
	default:
		return apierr.New("permission_denied", "this action requires an unrestricted live secret key or a dashboard session")
	}
	return nil
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) error {
	if err := access(r); err != nil {
		return err
	}
	rep, err := s.Check(r.Context(), httpx.Principal(r).TenantID)
	if err != nil {
		return err
	}
	httpx.OK(w, rep)
	return nil
}

// Check builds the report of a tenant.
func (s *Service) Check(ctx context.Context, tenantID string) (*Report, error) {
	now := s.now()
	sc := db.Scope{TenantID: tenantID, Environment: "live"}
	rep := &Report{Object: "go_live_report", ChecklistURL: ChecklistURL, CheckedAt: stamp.Time{Time: now}}
	rep.Items = append(rep.Items, InstanceItems(s.cfg.Instance)...)
	err := s.cfg.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		states, err := s.cfg.Connections.States(ctx, tx, sc)
		if err != nil {
			return err
		}
		active := 0
		for _, c := range states {
			if c.Status == "active" {
				active++
			}
		}
		rep.Items = append(rep.Items, connectionItems(states)...)
		steps := []func(context.Context, db.Tx, db.Scope, int) (Item, error){routingItem, webhookItem, alertItem, twoStepItem, apiKeyItem}
		for _, step := range steps {
			it, err := step(ctx, tx, sc, active)
			if err != nil {
				return err
			}
			rep.Items = append(rep.Items, it)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, it := range rep.Items {
		switch it.Status {
		case Pass:
			rep.Passed++
		case Warn:
			rep.Warnings++
		default:
			rep.Failed++
		}
	}
	rep.Ready = rep.Failed == 0
	switch {
	case !rep.Ready:
		rep.Status = "not_ready"
	case rep.Warnings > 0:
		rep.Status = "ready_with_warnings"
	default:
		rep.Status = "ready"
	}
	return rep, nil
}

// InstanceItems check the instance settings. They are the same for every tenant; `paymesh doctor`
// reports them too.
func InstanceItems(in Instance) []Item {
	pub := Item{ID: "public_url", Group: "instance", Title: "Public address", Status: Pass,
		Message: "Providers can reach " + in.PublicBaseURL + " to send their webhooks."}
	switch u, err := url.Parse(in.PublicBaseURL); {
	case in.PublicBaseURL == "" || err != nil || u.Host == "":
		pub.Status, pub.Message = Fail, "PAYMESH_PUBLIC_BASE_URL is not set. Providers send their webhooks to this address, and payment pages and links use it."
	case localHost(u.Hostname()):
		pub.Status, pub.Message = Fail, fmt.Sprintf("PAYMESH_PUBLIC_BASE_URL is %s, which providers cannot reach. Set it to the public https address of this server.", in.PublicBaseURL)
	case u.Scheme != "https":
		pub.Status, pub.Message = Fail, fmt.Sprintf("PAYMESH_PUBLIC_BASE_URL is %s. Live payments need https: providers refuse plain http webhook URLs and browsers warn customers.", in.PublicBaseURL)
	}
	mode := Item{ID: "production_mode", Group: "instance", Title: "Production mode", Status: Pass,
		Message: "PayMesh runs in production mode: database TLS, secure cookies and the other production defaults are on."}
	if in.EnvironmentMode != "production" {
		mode.Status, mode.Message = Fail, "PAYMESH_ENVIRONMENT_MODE is development, which relaxes security checks meant for a laptop. Set it to production."
	}
	mail := Item{ID: "email", Group: "instance", Title: "Email", Status: Pass,
		Message: "PayMesh can send email: password resets, invitations, receipts and email alerts."}
	switch in.EmailTransport {
	case "smtp":
	case "file":
		mail.Status, mail.Message = Warn, "PAYMESH_EMAIL_TRANSPORT is file, which writes each email to a folder instead of sending it. Configure SMTP."
	default:
		mail.Status, mail.Message = Warn, "PAYMESH_EMAIL_TRANSPORT is off, so password resets, invitations, receipts and email alerts are not sent. Configure SMTP."
	}
	sbx := Item{ID: "sandbox", Group: "instance", Title: "Sandbox", Status: Pass,
		Message: "The sandbox simulator is off."}
	if in.SandboxEnabled {
		sbx.Status, sbx.Message = Warn, "The sandbox simulator is on. It only touches the test environment, but a production server usually turns it off (PAYMESH_SANDBOX_ENABLED=false)."
	}
	beat := Item{ID: "outside_monitoring", Group: "instance", Title: "Outside monitoring", Status: Pass,
		Message: "The worker pings your monitoring service while it works, so you hear when PayMesh stops."}
	if !in.Heartbeat {
		beat.Status, beat.Message = Warn, "Nobody outside PayMesh notices when the worker, the database or the server stops: PayMesh's own alerts stop with them. Set PAYMESH_HEARTBEAT_URL to a check at Healthchecks.io, Better Stack or Cronitor."
	}
	return []Item{pub, mode, mail, sbx, beat}
}

// localHost reports an address that providers on the internet cannot reach.
func localHost(h string) bool {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && (a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsUnspecified())
}

func connectionItems(states []connections.State) []Item {
	have := Item{ID: "live_connection", Group: "providers", Title: "Live provider connection", Fix: "/providers"}
	checked := Item{ID: "connections_checked", Group: "providers", Title: "Connection check", Fix: "/providers", Status: Pass}
	var active []connections.State
	for _, c := range states {
		if c.Status == "active" {
			active = append(active, c)
		}
	}
	switch {
	case len(active) == 1:
		have.Status, have.Message = Pass, "1 live connection takes payments."
	case len(active) > 1:
		have.Status, have.Message = Pass, fmt.Sprintf("%d live connections take payments.", len(active))
	case len(states) > 0:
		have.Status, have.Message = Fail, "No live connection is enabled for payments. Finish the connection check of a live connection, then enable it."
	default:
		have.Status, have.Message = Fail, "There is no live connection yet. Add one with your provider's live keys."
	}
	for _, c := range active {
		o := Object{ID: c.ID, Name: c.Name, Status: Pass}
		switch {
		case c.CredentialsStatus == "invalid":
			o.Status, o.Detail = Fail, "The provider refuses the live keys. Rotate the credentials."
		case !c.Verified:
			o.Status, o.Detail = Warn, "Enabled without a passed connection check. Still open: "+strings.Join(c.OpenChecks, ", ")+"."
		}
		checked.Objects = append(checked.Objects, o)
		checked.Status = worse(checked.Status, o.Status)
	}
	switch {
	case len(active) == 0:
		checked.Message = "Nothing to check yet: no live connection takes payments."
		checked.Status = Warn
	case checked.Status == Pass:
		checked.Message = "Every live connection passed its connection check: a real payment, its webhook, a status lookup and a refund went through."
	case checked.Status == Fail:
		checked.Message = "A live connection's keys are refused by the provider, so its payments fail."
	default:
		checked.Message = "A live connection was enabled without passing its connection check. Make a small real payment and refund it to prove it works."
	}
	return []Item{have, checked}
}

func worse(a, b string) string {
	rank := map[string]int{Pass: 0, Warn: 1, Fail: 2}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func routingItem(ctx context.Context, tx db.Tx, sc db.Scope, active int) (Item, error) {
	it := Item{ID: "routing_policy", Group: "providers", Title: "Live routing policy", Fix: "/routing", Status: Pass}
	var name string
	err := tx.QueryRow(ctx, `SELECT name FROM routing_policies WHERE tenant_id=$1 AND environment=$2 AND is_default AND active_version IS NOT NULL AND archived_at IS NULL`,
		sc.TenantID, sc.Environment).Scan(&name)
	found := err == nil
	if err != nil && !errors.Is(db.NotFound(err), db.ErrNotFound) {
		return it, err
	}
	switch {
	case found:
		it.Message = fmt.Sprintf("The default live policy %q decides which provider takes each payment.", name)
	case active > 1:
		it.Status, it.Message = Warn, "There is no active default live routing policy, so payments go to the live connections in the order they were added, without your fallback and cost rules."
	default:
		it.Message = "No live routing policy, which is fine with a single live connection: every payment goes to it. Add a policy when you add a second provider."
	}
	return it, nil
}

func webhookItem(ctx context.Context, tx db.Tx, sc db.Scope, _ int) (Item, error) {
	it := Item{ID: "webhook_endpoint", Group: "operations", Title: "Webhooks to your server", Fix: "/webhooks", Status: Pass}
	rows, err := tx.Query(ctx, `SELECT id, url, failing_since FROM webhook_endpoints WHERE tenant_id=$1 AND environment=$2 AND status='active' ORDER BY created_at, id`,
		sc.TenantID, sc.Environment)
	if err != nil {
		return it, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, u string
		var failing *time.Time
		if err := rows.Scan(&id, &u, &failing); err != nil {
			return it, err
		}
		o := Object{ID: id, Name: u, Status: Pass}
		switch {
		case failing != nil:
			o.Status, o.Detail = Fail, "Deliveries have been failing since "+failing.UTC().Format(time.RFC3339)+"."
		case !strings.HasPrefix(strings.ToLower(u), "https://"):
			o.Status, o.Detail = Warn, "Not https: payment events travel unencrypted."
		}
		it.Objects = append(it.Objects, o)
		it.Status = worse(it.Status, o.Status)
	}
	if err := rows.Err(); err != nil {
		return it, err
	}
	switch {
	case len(it.Objects) == 0:
		it.Status, it.Message = Warn, "No active live webhook endpoint, so your server only learns a payment's result by asking. Add an endpoint so late successes and refunds reach your orders."
	case it.Status == Fail:
		it.Message = "Your server is refusing PayMesh's live webhooks, so orders may not be marked paid. See the endpoint's deliveries."
	case it.Status == Warn:
		it.Message = "A live webhook endpoint uses plain http. Use an https URL."
	default:
		it.Message = "Your server receives live payment events, and recent deliveries succeed."
	}
	return it, nil
}

func alertItem(ctx context.Context, tx db.Tx, sc db.Scope, _ int) (Item, error) {
	it := Item{ID: "alert_channel", Group: "operations", Title: "Alerts", Fix: "/alerts", Status: Pass}
	rows, err := tx.Query(ctx, `SELECT id, name, type, last_error IS NOT NULL FROM alert_channels WHERE tenant_id=$1 AND environment=$2 AND status='active' ORDER BY created_at, id`,
		sc.TenantID, sc.Environment)
	if err != nil {
		return it, err
	}
	defer rows.Close()
	working := 0
	for rows.Next() {
		var id, name, typ string
		var broken bool
		if err := rows.Scan(&id, &name, &typ, &broken); err != nil {
			return it, err
		}
		o := Object{ID: id, Name: name + " (" + typ + ")", Status: Pass}
		if broken {
			o.Status, o.Detail = Warn, "The latest alert could not be sent."
		} else {
			working++
		}
		it.Objects = append(it.Objects, o)
	}
	if err := rows.Err(); err != nil {
		return it, err
	}
	switch {
	case len(it.Objects) == 0:
		it.Status, it.Message = Warn, "No live alert channel, so nobody hears about a provider outage, a failing webhook or a payment spike. Add Slack, email or a webhook."
	case working == 0:
		it.Status, it.Message = Warn, "Every live alert channel failed to send its latest alert. Send a test alert."
	default:
		it.Message = "Live alerts reach your team."
	}
	return it, nil
}

func twoStepItem(ctx context.Context, tx db.Tx, sc db.Scope, _ int) (Item, error) {
	it := Item{ID: "two_step", Group: "security", Title: "Two-step verification", Fix: "/settings/security", Status: Pass}
	t, err := tenant.Get(ctx, tx, sc.TenantID)
	if err != nil {
		return it, err
	}
	var without int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.role IN ('owner','admin') AND u.status = 'active' AND NOT u.mfa_enabled`, sc.TenantID).Scan(&without); err != nil {
		return it, err
	}
	switch t.Settings.RequireMFA {
	case "all":
		it.Message = "Every member must use a second factor to sign in."
	case "admins":
		it.Message = "Owners and admins must use a second factor to sign in."
	default:
		it.Status = Warn
		it.Message = "Two-step verification is optional. Require it at least for owners and admins: they can change live keys and refund money."
		if without > 0 {
			it.Message += fmt.Sprintf(" %d of them have no second factor yet.", without)
		}
	}
	return it, nil
}

func apiKeyItem(ctx context.Context, tx db.Tx, sc db.Scope, _ int) (Item, error) {
	it := Item{ID: "live_api_key", Group: "security", Title: "Live API key", Fix: "/developers/api-keys", Status: Pass}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM api_keys WHERE tenant_id=$1 AND environment=$2 AND kind IN ('secret','restricted')
		AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())`, sc.TenantID, sc.Environment).Scan(&n); err != nil {
		return it, err
	}
	if n == 0 {
		it.Status, it.Message = Warn, "There is no live secret or restricted key, so your server cannot create live payments yet. Create one and store it in your server's secrets."
	} else {
		it.Message = "Your server has a live key to create payments."
	}
	return it, nil
}
