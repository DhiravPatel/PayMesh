package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/admin"
	"github.com/paymesh/paymesh/internal/alerts"
	"github.com/paymesh/paymesh/internal/analytics"
	"github.com/paymesh/paymesh/internal/anomaly"
	"github.com/paymesh/paymesh/internal/api"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/backlog"
	"github.com/paymesh/paymesh/internal/batches"
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/connections"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/disputes"
	"github.com/paymesh/paymesh/internal/edition"
	"github.com/paymesh/paymesh/internal/exports"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/golive"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/healthsync"
	"github.com/paymesh/paymesh/internal/heartbeat"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/invoices"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/messages"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/plugins"
	"github.com/paymesh/paymesh/internal/qrcodes"
	"github.com/paymesh/paymesh/internal/ratelimit"
	"github.com/paymesh/paymesh/internal/recon"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/reports"
	"github.com/paymesh/paymesh/internal/retention"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/subscriptions"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/transfers"
	"github.com/paymesh/paymesh/internal/vaccounts"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
	"github.com/paymesh/paymesh/migrations"
)

// cmdServe runs the API, the worker or both (02 §2.2).
func cmdServe(ctx context.Context, args []string) error {
	fs := newFlags("serve", "[api|worker|all] [-config file]")
	file := fs.String("config", "", "config file")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		fs.Usage()
		return errUsage
	}
	c, err := loadConfig(*file, false)
	if err != nil {
		return err
	}
	if fs.NArg() == 1 {
		c.Mode = fs.Arg(0)
	}
	switch c.Mode {
	case "api", "worker", "all":
	default:
		return &exitError{code: 2, msg: fmt.Sprintf("serve: unknown mode %q (api, worker or all)", c.Mode)}
	}
	return serve(ctx, c)
}

// sandboxDefaults are the settings of a local sandbox. They apply only where neither the
// environment nor the configuration file says something else.
var sandboxDefaults = map[string]string{
	"ENVIRONMENT_MODE":               "development",
	"SANDBOX_ENABLED":                "true",
	"WEBHOOK_ALLOW_PRIVATE_NETWORKS": "true",
	"MODE":                           "all",
}

// cmdSandboxStart runs everything locally with the sandbox and seed data (13 §13.5): it
// initialises the installation if needed (master key, tenant, owner, test keys, sandbox
// connection), then serves api + worker in development mode. Only PAYMESH_DATABASE_URL is
// needed: the master key and data live in ~/.paymesh unless configured.
func cmdSandboxStart(ctx context.Context, args []string) error {
	fs := newFlags("sandbox start", "[--admin-email you@example.com] [-config file]\n"+
		"Needs PAYMESH_DATABASE_URL, an empty PostgreSQL database. The master key and files are kept in ~/.paymesh.")
	file := fs.String("config", "", "config file")
	email := fs.String("admin-email", "admin@localhost", "owner email of the first tenant (created when it does not exist)")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	c, err := loadConfigWith(config.Options{File: *file, Local: true, Defaults: sandboxDefaults})
	if err != nil {
		return err
	}
	if !c.Development() {
		return &exitError{code: 2, msg: "sandbox start is for local development, but this configuration says environment_mode " +
			c.EnvironmentMode + "; set PAYMESH_ENVIRONMENT_MODE=development, or use 'paymesh serve' for a server"}
	}
	c.Mode = "all"
	// On later starts the tenant, the owner and the keys are reused. The generated password
	// does not have to be changed: this is a local sandbox.
	if err := runInit(ctx, c, initOptions{tenantName: "Default", country: "IN", currency: "INR", adminEmail: *email, sandboxConnection: true}); err != nil {
		return fmt.Errorf("sandbox start: %w", err)
	}
	if c.KEKProvider == "file" && os.Getenv("PAYMESH_MASTER_KEY_FILE") == "" {
		stdout("Other commands on this database (doctor, backup, keys) need:\n"+
			"  export PAYMESH_ENVIRONMENT_MODE=development PAYMESH_PUBLIC_BASE_URL=%s PAYMESH_MASTER_KEY_FILE=%s\n", c.BaseURL(), c.MasterKeyFile)
	}
	stdout("Press Ctrl+C to stop.\n\n")
	return serve(ctx, c)
}

// deriveKey derives a purpose-specific key from the secret pepper, so every replica computes
// the same key and no extra secret needs configuring. Without a pepper it is nil: an HMAC under an
// empty (or the KEK-id development) key could be computed by anybody, so the caller uses a random
// per-process key instead (secretOrRandom; api.Config.PageKey does so itself).
func deriveKey(pepper []byte, purpose string) []byte {
	if len(pepper) == 0 {
		return nil
	}
	m := hmac.New(sha256.New, pepper)
	m.Write([]byte("paymesh:" + purpose))
	return m.Sum(nil)
}

// secretOrRandom is key, or 32 random bytes when key is nil (no secret pepper): tokens it signs
// then do not survive a restart, and separate api and worker processes do not accept each other's.
func secretOrRandom(key []byte) ([]byte, error) {
	if key != nil {
		return key, nil
	}
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, nil
}

// replicaID names this process in shared state (breaker snapshots, job claims in logs).
func replicaID() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		h = "paymesh"
	}
	return fmt.Sprintf("%s-%d", h, os.Getpid())
}

// stack is the wired application.
type stack struct {
	c        *config.Config
	log      *slog.Logger
	d        *db.DB
	lookup   *db.DB // see openLookupDB
	v        *vault.Vault
	kek      vault.KEK
	ed       edition.Provider
	sbx      *all.Sandbox
	plugins  *plugins.Host
	reg      *registry.Registry
	mon      *health.Monitor
	tenants  *tenant.Cache
	eng      *payments.Engine
	hooks    *webhooks.Service
	checkout *checkout.Service
	subs     *subscriptions.Service
	invoices *invoices.Service
	disputes *disputes.Service
	files    *files.Service
	recon    *recon.Service
	analytic *analytics.Service
	exports  *exports.Service
	retain   *retention.Service
	conns    *connections.Service
	golive   *golive.Service
	admin    *admin.Service
	mail     *notify.Mailer
	users    *auth.Users
	alerts   *alerts.Service
	messages *messages.Service
	batches  *batches.Service
	reports  *reports.Service
	qr       *qrcodes.Service
	va       *vaccounts.Service
	xfr      *transfers.Service
}

func build(ctx context.Context, c *config.Config, log *slog.Logger) (*stack, error) {
	s := &stack{c: c, log: log}
	d, err := openDB(ctx, c, "paymesh-"+c.Mode)
	if err != nil {
		return nil, err
	}
	s.d = d
	fail := func(err error) (*stack, error) {
		s.plugins.Close()
		if s.lookup != nil {
			s.lookup.Close()
		}
		d.Close()
		return nil, err
	}
	// Short cache-miss reads (connections, tenants) that happen inside open transactions use
	// their own pool, so concurrent requests cannot exhaust the main pool and deadlock it.
	if s.lookup, err = openLookupDB(ctx, c, "paymesh-"+c.Mode+"-lookup"); err != nil {
		return fail(err)
	}
	if err := checkMigrations(ctx, c, d, log); err != nil {
		return fail(err)
	}
	if s.v, s.kek, err = openVault(ctx, c, d); err != nil {
		return fail(err)
	}
	if s.ed, err = loadEdition(ctx, c, d); err != nil {
		return fail(fmt.Errorf("licence: %w", err))
	}
	peps := peppers(c, s.kek) // with the previous pepper during a rotation (pepper.go)
	if len(c.SecretPepper) == 0 {
		if !c.Development() {
			return fail(errors.New("PAYMESH_SECRET_PEPPER is required in production (API keys, risk counters and page tokens are keyed by it)"))
		}
		// The development pepper is derived from the KEK id, which backups and the data_keys table
		// show: anybody with either could compute API key verifiers and page tokens. Fine on a
		// laptop; a server others can reach must have a real pepper even in development mode.
		if !c.LocalOnly() {
			return fail(errors.New("PAYMESH_SECRET_PEPPER is required unless PAYMESH_PUBLIC_BASE_URL is localhost and PAYMESH_HTTP_ADDR listens on loopback only (127.0.0.1:<port>), in development mode too (the development pepper can be computed from the KEK id)"))
		}
		log.Warn("PAYMESH_SECRET_PEPPER is not set: using a development pepper derived from the KEK id (localhost only); " +
			"page tokens and links use a key of this process and stop working when it restarts")
	}
	backfillPepperIDs(ctx, c, d, peps, log)
	s.mail = newMailer(c, s.v, log)
	s.users = newUsers(c, d, s.v, s.mail, log)

	providers := all.Providers()
	if c.SandboxEnabled {
		s.sbx = all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: c.BaseURL()})
		providers = append(providers, s.sbx)
	}
	if c.PluginsFile != "" { // out-of-process adapters (05 §5.6)
		pc, err := plugins.LoadConfig(c.PluginsFile, !c.Development())
		if err != nil {
			return fail(err)
		}
		if s.plugins, err = plugins.Start(ctx, pc, plugins.Options{Log: log, Dir: c.PluginDir}); err != nil {
			return fail(err)
		}
		providers = append(providers, s.plugins.Providers()...)
	}
	if s.reg, err = registry.New(d, s.v, providers, c.BaseURL(), c.SandboxEnabled, log); err != nil {
		return fail(err)
	}
	s.reg.Lookup = s.lookup
	s.mon = health.New(health.Config{}, nil)
	facts := &risk.PGFacts{DB: d, Pepper: peps.Current, PreviousPepper: peps.Previous, Log: log}
	s.tenants = &tenant.Cache{DB: s.lookup, TTL: 10 * time.Second}
	enterprise := edition.Func(s.ed, edition.FeatureAdvancedRouting)

	// Page tokens are keyed by PAYMESH_SECRET_PEPPER only, never by the development pepper (the KEK
	// id can be read from backups): without one they are signed by a key of this process.
	tokenKey, err := secretOrRandom(deriveKey(c.SecretPepper, "payment-page-token"))
	if err != nil {
		return fail(err)
	}
	s.eng = payments.New(d, s.v, s.reg, s.mon, &risk.Engine{Facts: facts}, facts, s.tenants, c.BaseURL(), tokenKey, log)
	s.eng.PreviousTokenKey = previousKey(peps, "payment-page-token") // links already sent keep working
	s.eng.Enterprise = enterprise

	s.files = files.New(d, s.v)
	if c.ClamAVAddr != "" {
		s.files.Scan = (&files.ClamAV{Addr: c.ClamAVAddr}).Scan
	}
	s.disputes = disputes.New(disputes.Config{DB: d, Registry: s.reg, Files: evidenceStore{s.files}, Log: log})
	s.hooks = webhooks.New(webhooks.Config{DB: d, Vault: s.v, Registry: s.reg, Log: log,
		Apply: func(ctx context.Context, conn *registry.Conn, o sdk.Observation) error {
			switch o.Kind {
			case sdk.ObsDispute:
				return s.disputes.Apply(ctx, conn, o)
			case sdk.ObsReport:
				return s.recon.ApplyReport(ctx, conn, o)
			case sdk.ObsQRCode:
				return s.qr.Apply(ctx, conn, o)
			case sdk.ObsVirtualAccount:
				return s.va.Apply(ctx, conn, o)
			case sdk.ObsTransfer:
				return s.xfr.Apply(ctx, conn, o)
			}
			return s.eng.ApplyObservation(ctx, conn, o)
		},
		IsUnmatched: func(err error) bool {
			return errors.Is(err, payments.ErrUnmatched) || errors.Is(err, disputes.ErrUnmatched) || errors.Is(err, disputes.ErrAmbiguous) ||
				errors.Is(err, qrcodes.ErrUnmatched) || errors.Is(err, vaccounts.ErrUnmatched) ||
				errors.Is(err, transfers.ErrUnmatched)
		},
		AllowPrivate:      c.WebhookAllowPrivateNetworks,
		MaxAttempts:       c.WebhookMaxAttempts,
		InboundRetention:  c.InboundPayloadRetention,
		DefaultAPIVersion: api.CurrentAPIVersion,
		// The owners also see it in the dashboard (home warning from the overview's
		// webhook_health.disabled_endpoints; reason and Re-enable on the endpoint page).
		OnEndpointDisabled: func(ctx context.Context, sc db.Scope, endpointID, url, reason string) {
			if err := mailEndpointDisabled(ctx, d, s.mail, sc, endpointID, url, reason); err != nil {
				log.Error("could not e-mail the owners about a disabled webhook endpoint", "tenant_id", sc.TenantID,
					"endpoint_id", endpointID, "error", err)
			}
		},
	})
	s.alerts = &alerts.Service{DB: d, Vault: s.v, Mail: s.mail, Dest: s.hooks, BaseURL: strings.TrimRight(c.BaseURL(), "/"), Log: log}
	s.messages = &messages.Service{DB: d, Vault: s.v, Dest: s.hooks, Log: log}
	if s.checkout, err = checkout.New(checkout.Config{DB: d, Engine: s.eng, Health: s.mon, Mail: s.mail, Log: log}); err != nil {
		return fail(err)
	}
	s.eng.SessionHook = s.checkout.Hook()
	s.eng.Mail = s.mail
	s.eng.Messages = s.messages
	s.batches = &batches.Service{DB: d, Vault: s.v, Checkout: s.checkout, Payments: s.eng, Tenants: s.tenants,
		BaseURL: strings.TrimRight(c.BaseURL(), "/"), Log: log.With("component", "batches")}
	s.subs = subscriptions.New(d, s.eng, s.mail, log)
	s.checkout.Charges, s.checkout.Subscriptions = s.subs, s.subs
	s.invoices = invoices.New(d, s.eng, s.mail, log)
	s.invoices.Items = func(ctx context.Context, tx db.Tx, sc db.Scope, paymentID string) ([]invoices.Item, error) {
		items, err := subscriptions.ChargeItems(ctx, tx, sc, paymentID)
		out := make([]invoices.Item, 0, len(items))
		for _, it := range items {
			out = append(out, invoices.Item{Description: it.Description, Amount: it.Amount})
		}
		if err != nil || len(out) > 0 {
			return out, err
		}
		lines, err := checkout.PageItems(ctx, tx, sc, paymentID) // what was bought on a payment page
		for _, l := range lines {
			d := l.Name
			if l.Quantity > 1 {
				d = fmt.Sprintf("%s x %d", l.Name, l.Quantity)
			}
			out = append(out, invoices.Item{Description: d, Amount: l.Amount})
		}
		return out, err
	}
	s.checkout.Invoices = s.invoices
	s.conns = connections.New(connections.Config{DB: d, Vault: s.v, Registry: s.reg, Health: s.mon, Plugins: pluginStatus(s.plugins), Log: log})
	s.eng.Credentials = s.conns.CredentialsSeen
	s.eng.Proved = s.conns.Proved
	s.golive = golive.New(golive.Config{DB: d, Connections: s.conns, Log: log, Instance: goLiveInstance(c)})
	s.admin = admin.New(admin.Config{DB: d, Registry: s.reg, Health: s.mon, Facts: facts, Enterprise: enterprise, Log: log})
	s.recon = recon.New(d, s.reg, s.files, s.eng, log)
	s.analytic = analytics.New(d, log)
	s.exports = exports.New(d, s.v, s.files, log)
	s.retain = retention.New(d, log)
	s.reports = &reports.Service{DB: d, Tenants: s.tenants, Analytics: s.analytic, Exports: s.exports, Mail: s.mail, Log: log.With("component", "reports")}
	s.qr = &qrcodes.Service{DB: d, Registry: s.reg, Payments: s.eng, Log: log.With("component", "qr_codes")}
	s.va = &vaccounts.Service{DB: d, Registry: s.reg, Payments: s.eng, Log: log.With("component", "virtual_accounts")}
	s.xfr = &transfers.Service{DB: d, Registry: s.reg, Log: log.With("component", "transfers")}
	s.eng.Plans = s.xfr // split plans
	if s.sbx != nil {
		s.qr.Simulator = s.sbx
		s.va.Simulator = s.sbx
	}

	if s.sbx != nil {
		reg := s.reg
		s.sbx.SetHooks(s.hooks.SandboxDeliver, func(ctx context.Context, id string) (sdk.Connection, error) {
			c, err := reg.GetAny(ctx, id)
			if err != nil {
				return sdk.Connection{}, err
			}
			return reg.SDKConn(c), nil
		})
	}
	return s, nil
}

// checkMigrations applies pending migrations in development and refuses to start otherwise
// (15 §15.5: production upgrades run `paymesh migrate up` first, as a separate step).
func checkMigrations(ctx context.Context, c *config.Config, d *db.DB, log *slog.Logger) error {
	if c.Development() {
		applied, err := d.Migrate(ctx, migrations.FS, func(f string, a ...any) { log.Info(fmt.Sprintf(f, a...)) })
		if err != nil {
			var pe *pgconn.PgError
			if errors.As(err, &pe) && pe.Code == "42501" { // insufficient_privilege: the restricted application role
				return fmt.Errorf("migrations: %w; run 'paymesh migrate up' with PAYMESH_DATABASE_URL set to the role that owns the tables", err)
			}
			return fmt.Errorf("migrations: %w", err)
		}
		if len(applied) > 0 {
			log.Info("migrations applied (development mode)", "count", len(applied))
		}
		return nil
	}
	_, pending, err := d.MigrationStatus(ctx, migrations.FS)
	if err != nil {
		return fmt.Errorf("migration status: %w", err)
	}
	if len(pending) > 0 {
		return &exitError{code: 3, msg: fmt.Sprintf("%d migration(s) pending: run 'paymesh migrate up' before starting", len(pending))}
	}
	return nil
}

// evidenceStore adapts the files service to disputes.FileStore.
type evidenceStore struct{ f *files.Service }

const maxEvidenceFile = 8 << 20

func (e evidenceStore) ReadFile(ctx context.Context, sc db.Scope, id string) (sdk.EvidenceFile, error) {
	data, f, err := e.f.ReadAll(ctx, sc, id, maxEvidenceFile)
	if err != nil {
		return sdk.EvidenceFile{}, err
	}
	if f.Purpose != files.PurposeDisputeEvidence {
		return sdk.EvidenceFile{}, fmt.Errorf("file %s was not uploaded as dispute evidence", id)
	}
	return sdk.EvidenceFile{Name: f.Filename, ContentType: f.ContentType, Data: data}, nil
}

// licenseModule serves GET /v1/admin/license (REQ-ED-003).
type licenseModule struct{ ed edition.Provider }

func (l licenseModule) Routes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/license", func(w http.ResponseWriter, r *http.Request) error {
		httpx.OK(w, l.ed.Status())
		return nil
	})
}

// hookRoutes mounts the public inbound provider webhook endpoint.
type hookRoutes struct{ s *webhooks.Service }

func (h hookRoutes) Routes(m httpx.Mux) { h.s.HookRoutes(m) }

// cachedProbe runs a KEK round trip at most every 30 s (readiness is polled often; Vault
// Transit is a network call).
type cachedProbe struct {
	k   vault.KEK
	mu  sync.Mutex
	at  time.Time
	err error
}

func (p *cachedProbe) check(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.at) < 30*time.Second {
		return p.err
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	p.err, p.at = vault.Probe(cctx, p.k), time.Now()
	return p.err
}

func (s *stack) apiServer() (*api.Server, error) {
	d := s.d
	peps := peppers(s.c, s.kek)
	probe := &cachedProbe{k: s.kek}
	cfg := api.Config{
		DB:          d,
		Keys:        newKeys(d, peps, s.log),
		Users:       s.users,
		Idempotency: &idempotency.Store{DB: d, Retention: s.c.IdempotencyRetention, Sealer: s.v},
		Payments:    s.eng,
		ResumeResolvers: map[string]api.ResumeResolver{
			"sub_": func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
				o, err := s.subs.Get(ctx, sc, id)
				return o, err == nil, err
			},
			"plink_": func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
				o, err := s.checkout.GetLink(ctx, sc, id)
				return o, err == nil, err
			},
			"ppg_": func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
				o, err := s.checkout.GetPage(ctx, sc, id)
				return o, err == nil, err
			},
			"bat_": func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
				o, err := s.batches.Get(ctx, sc, id)
				return o, err == nil, err
			},
			// Final once the provider confirmed (or refused) the code or account.
			"qrc_": func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
				o, err := s.qr.Get(ctx, sc, id)
				return o, err == nil && o.Status != qrcodes.StatusCreating, err
			},
			"vacc_": func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
				o, err := s.va.Get(ctx, sc, id)
				return o, err == nil && o.Status != vaccounts.StatusCreating, err
			},
			// Without its client_secret, which is shown once.
			"cs_": func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
				o, err := s.checkout.GetSession(ctx, sc, id)
				return o, err == nil, err
			},
			"cus_": func(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
				var c *customers.Customer
				err := d.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
					c, err = s.eng.Customers.Get(ctx, tx, sc, id)
					return err
				})
				if err != nil {
					return nil, false, err
				}
				return c.Render(false), true, nil
			},
		},
		Tenants: s.tenants,
		Sandbox: s.sbx,
		AuthenticateClientSecret: func(ctx context.Context, sessionID, secret string) (*auth.Principal, error) {
			return s.checkout.AuthenticateClientSecret(ctx, sessionID, secret)
		},
		Modules: []api.Module{hookRoutes{s.hooks}, s.hooks, s.conns, s.golive, s.admin, s.disputes, s.checkout, s.subs, s.invoices, s.files, s.recon,
			s.analytic, s.exports, s.alerts, s.messages, s.batches, s.reports, s.qr, s.va, s.xfr, licenseModule{s.ed}},
		Logger:  s.log,
		Version: version,
		// Without PAYMESH_SECRET_PEPPER nil: the server uses a random key of this process.
		PageKey: deriveKey(s.c.SecretPepper, "api-page-key"),
		// Simulator pages rendered before a pepper rotation still submit.
		PreviousPageKey: previousKey(peps, "api-page-key"),
		ReadyChecks: map[string]func(ctx context.Context) error{
			"kek": probe.check,
		},
		HealthDetails: map[string]func(ctx context.Context) (any, error){
			"webhooks": func(ctx context.Context) (any, error) { return s.hooks.Stats(ctx) },
			"breakers_open": func(context.Context) (any, error) {
				n := 0
				for _, st := range s.mon.States() {
					if st.State == "open" || st.State == "forced_open" {
						n++
					}
				}
				return n, nil
			},
			"jobs_pending":       s.count(`SELECT count(*) FROM jobs WHERE failed_at IS NULL AND run_at <= now()`),
			"jobs_dead":          s.count(`SELECT count(*) FROM jobs WHERE failed_at IS NOT NULL`),
			"outbox_lag_seconds": s.count(`SELECT coalesce(extract(epoch FROM now() - min(created_at)), 0)::bigint FROM outbox_events WHERE dispatched_at IS NULL`),
			"license":            func(context.Context) (any, error) { return s.ed.Status(), nil },
		},
	}
	if s.sbx != nil {
		sbx := s.sbx
		cfg.OnSandboxClockAdvance = func(ctx context.Context, _ string, _ time.Duration) error {
			// Simulated provider events that became due are resolved and their webhooks
			// delivered now; PayMesh's own timers keep real time.
			return sbx.Tick(ctx)
		}
	}
	cfg.ApplyConfig(s.c)
	cfg.MetricsToken = s.c.MetricsToken
	for prefix, fn := range s.xfr.Resolvers() { // recipients, reversals, the transfers of one request
		cfg.ResumeResolvers[prefix] = fn
	}
	return api.New(cfg)
}

// count returns a health detail reading one number.
func (s *stack) count(q string) func(ctx context.Context) (any, error) {
	return func(ctx context.Context) (any, error) {
		var n int64
		err := s.d.System(ctx, func(tx db.Tx) error { return tx.QueryRow(ctx, q).Scan(&n) })
		return n, err
	}
}

// worker registers every background job.
func (s *stack) worker() *jobs.Runner {
	r := jobs.NewRunner(s.d, s.c.WorkerConcurrency, s.log)
	s.eng.Register(r)
	s.hooks.Register(r)
	s.checkout.Register(r)
	s.subs.Register(r)
	s.invoices.Register(r)
	s.disputes.Register(r)
	s.recon.Register(r)
	s.analytic.Register(r)
	s.exports.Register(r)
	s.retain.Register(r)
	// Daily: customers inactive for the tenant's customer_retention_days are erased.
	(&retention.CustomerRetention{DB: s.d, Log: s.log, Eraser: &retention.Eraser{DB: s.d, Customers: s.eng.Customers,
		Payments: s.eng, Log: s.log}}).Register(r)
	s.mail.Register(r)
	s.users.Register(r) // password reset requests
	// Idle rows of the shared rate-limit store (PAYMESH_RATE_LIMIT_STORE=postgres), every minute.
	ratelimit.Register(r, s.d, s.log)
	audit.Register(r, s.d, s.log) // hourly "audit anchor" log line: an off-database anchor (09 §9.4)
	// Refund bursts far above a tenant's own normal, every 5 minutes (ASVS V11.1.8).
	(&anomaly.Detector{DB: s.d, Mail: s.mail, Log: s.log}).Register(r)
	// Problems that need a person, every minute (14 §14.3.3).
	s.alerts.Register(r)
	s.messages.Register(r)
	s.batches.Register(r)
	s.reports.Register(r)
	// UPI QR codes: lost answers, expiry, payments missed by webhooks, every minute.
	s.qr.Register(r)
	// Virtual accounts: the same, and accounts the provider closed without an event.
	s.va.Register(r)
	// Transfers and reversals whose answer was lost, and pending transfers.
	s.xfr.Register(r)
	// Blocklist identifiers stored before hashing (e-mail, phone, VPA) are converted to keyed
	// hashes plus a mask, hourly until none is left.
	risk.Register(r, s.d, peppers(s.c, s.kek), s.log)
	// Previous secret versions (credential and webhook-secret rotation overlap) are destroyed
	// once their overlap ends (09 §9.1.4).
	r.Handle("vault.expire_previous", time.Minute, func(ctx context.Context, _ *jobs.Job) error {
		n, err := s.v.ExpirePrevious(ctx)
		if n > 0 {
			s.log.Info("previous secret versions destroyed", "count", n)
		}
		return err
	})
	r.Every(jobs.Cron{Kind: "vault.expire_previous", Interval: 5 * time.Minute})
	// Outside monitoring: a ping every interval while events and jobs keep moving, so a monitor
	// alerts when the worker, the database or the server stops (PAYMESH_HEARTBEAT_URL).
	heartbeat.New(heartbeat.Config{DB: s.d, URL: s.c.HeartbeatURL, FailURL: s.c.HeartbeatFailURL, Interval: s.c.HeartbeatInterval,
		MaxLag: s.c.HeartbeatMaxLag, Replica: replicaID(), Version: version, Log: s.log}, metrics.Default).Register(r)
	return r
}

func serve(ctx context.Context, c *config.Config) error {
	log := newLogger(c.LogLevel).With("mode", c.Mode, "replica", replicaID())
	stopTracing, err := startTracing(c, log)
	if err != nil {
		return err
	}
	defer stopTracing() // runs last: after the HTTP server, the workers and the request logs
	if c.RedisURL != "" || c.RabbitMQURL != "" {
		log.Info("PAYMESH_REDIS_URL / PAYMESH_RABBITMQ_URL are not used by this release: PostgreSQL carries queues and shared state")
	}
	s, err := build(ctx, c, log)
	if err != nil {
		return err
	}
	defer s.d.Close()
	defer s.lookup.Close()
	defer s.plugins.Close() // after the workers: a job may still be calling a plugin
	st := s.ed.Status()
	log.Info("starting PayMesh", "edition", editionName, "license_state", st.State,
		"sandbox", c.SandboxEnabled, "base_url", c.BaseURL(), "addr", c.HTTPAddr, "rate_limit_store", c.RateLimitStore,
		"email", c.EmailTransport, "webauthn_rp_id", c.WebAuthnRPID)
	if st.Problem != "" {
		log.Warn("licence problem", "problem", st.Problem)
	}
	if err := checkDatabaseSecurity(ctx, c, s.d, log); err != nil {
		return err
	}

	runCtx, cancelRun := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRun()
	var bg sync.WaitGroup
	goBG := func(fn func()) {
		bg.Add(1)
		go func() { defer bg.Done(); fn() }()
	}
	goBG(func() { s.reg.Listen(runCtx) })
	hsync := &healthsync.Syncer{DB: s.d, Monitor: s.mon, Replica: replicaID(), Log: log, Changed: s.conns.HealthChanged}
	goBG(func() { hsync.Run(runCtx) })
	s.mon.ExportMetrics(metrics.Default)
	metrics.ExportProcess(metrics.Default)
	metrics.Default.NewGaugeFunc(metrics.DBPoolMax, "Size of the process's database pool (PAYMESH_DATABASE_MAX_CONNS).",
		func() float64 { return float64(s.d.Pool.Stat().MaxConns()) })
	metrics.Default.NewCounterFunc(metrics.DBPoolWaitSecondsTotal, "Time spent waiting for a database connection, in seconds, added up over all callers.",
		func() float64 { return s.d.Pool.Stat().AcquireDuration().Seconds() })

	var handler http.Handler
	var srv *api.Server
	if c.Mode == "api" || c.Mode == "all" {
		if srv, err = s.apiServer(); err != nil {
			return err
		}
		handler = srv.Handler()
	} else {
		handler = workerHealth(s)
		metrics.Default.NewGaugeFunc(metrics.DBPoolInUse, "Database connections in use.", // as the API server does
			func() float64 { return float64(s.d.Pool.Stat().AcquiredConns()) })
	}

	var runner *jobs.Runner
	runnerDone := make(chan struct{})
	var kinds []string
	if c.Mode == "worker" || c.Mode == "all" {
		runner = s.worker()
		kinds = runner.Kinds()
		go func() {
			defer close(runnerDone)
			if err := runner.Run(runCtx); err != nil {
				log.Error("job runner stopped", "error", err)
			}
		}()
		if s.sbx != nil {
			goBG(func() { sandboxTicker(runCtx, s, log) })
		}
	} else {
		close(runnerDone)
	}
	// Every mode exports the backlog gauges: they matter most while the workers are down.
	bl := &backlog.Sampler{DB: s.d, Kinds: kinds, Log: log}
	for _, a := range s.reg.Adapters() {
		bl.Providers = append(bl.Providers, a.Info.Code)
	}
	bl.Register()
	goBG(func() { bl.Run(runCtx) })

	hs := &http.Server{
		Addr:              c.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		// No overall Read/WriteTimeout: the SSE event stream is long-lived. The API applies its
		// own per-request deadlines and body limits.
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	ln, err := net.Listen("tcp", c.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", c.HTTPAddr, err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- hs.Serve(ln) }()
	log.Info("listening", "addr", ln.Addr().String())

	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server failed", "error", err)
		}
	}
	// Graceful shutdown: stop accepting requests and finish in-flight ones, stop the SSE
	// streams and delivery pumps, let running jobs finish, then flush request logs.
	shCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s.hooks.Close()
	if err := hs.Shutdown(shCtx); err != nil {
		log.Warn("http shutdown", "error", err)
	}
	cancelRun()
	select {
	case <-runnerDone:
	case <-shCtx.Done():
		log.Warn("jobs still running at shutdown; their leases expire and another worker retries them")
	}
	bg.Wait()
	if srv != nil {
		srv.Close(shCtx)
	}
	log.Info("stopped")
	return nil
}

// sandboxTicker resolves due simulated provider events and delivers simulated webhooks.
func sandboxTicker(ctx context.Context, s *stack, log *slog.Logger) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := s.sbx.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Warn("sandbox tick failed", "error", err)
		}
	}
}

// workerHealth serves /health/live and /health/ready for worker-only processes.
func workerHealth(s *stack) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	probe := &cachedProbe{k: s.kek}
	mux.HandleFunc("GET /health/ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		w.Header().Set("Content-Type", "application/json")
		if err := s.d.Pool.Ping(ctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unavailable"}`))
			return
		}
		if err := probe.check(ctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unavailable"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	// Workers export their own job, delivery and outbox metrics: the Helm ServiceMonitor scrapes
	// every api and worker pod.
	mux.Handle("GET /metrics", metricsHandler(s.c.MetricsToken))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/health/") {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		http.NotFound(w, r)
	})
	return mux
}

// metricsHandler serves this process's Prometheus registry. With PAYMESH_METRICS_TOKEN set the
// scrape must send "Authorization: Bearer <token>", compared in constant time like the API
// listener's /metrics.
func metricsHandler(token string) http.Handler {
	h := metrics.Default.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" {
			got := strings.TrimSpace(r.Header.Get("Authorization"))
			if len(got) <= 7 || !strings.EqualFold(got[:7], "bearer ") ||
				subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got[7:])), []byte(token)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
				http.Error(w, "metrics require the configured bearer token", http.StatusUnauthorized)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// pluginStatus reports the plugins to the adapters list (nil without plugins).
func pluginStatus(h *plugins.Host) func() map[string]connections.PluginState {
	if h == nil {
		return nil
	}
	return func() map[string]connections.PluginState {
		out := map[string]connections.PluginState{}
		for _, st := range h.Status() {
			out[st.Code] = connections.PluginState{Kind: st.Kind, State: st.State, Since: stamp.At(st.Since), Restarts: st.Restarts}
		}
		return out
	}
}
