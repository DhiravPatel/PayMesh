package checkout

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/vault"
)

// Config wires the checkout service. DB and Engine are required; the other dependencies
// default to the engine's.
type Config struct {
	DB     *db.DB
	Engine *payments.Engine
	// Registry and Health compute eligible methods (10 §10.9).
	Registry *registry.Registry
	Health   *health.Monitor
	Tenants  *tenant.Cache
	// Vault encrypts customer prefill data and payment-link notification contacts.
	Vault *vault.Vault
	// Mail sends live payment links to customer_notify.email (optional).
	Mail *notify.Mailer
	// BaseURL is the public base URL of hosted pages (defaults to Engine.BaseURL).
	BaseURL string
	// Now is the clock (tests).
	Now func() time.Time
	Log *slog.Logger
	// EligibleCacheTTL caches eligible methods per (tenant, environment, amount, currency);
	// default 10 s, negative disables.
	EligibleCacheTTL time.Duration
}

// Service implements checkout sessions, hosted pages, payment links and method eligibility.
type Service struct {
	// wrongCodes budgets wrong discount codes per account (couponguard.go).
	wrongCodes codeGuard
	db         *db.DB
	engine     *payments.Engine
	registry   *registry.Registry
	health     *health.Monitor
	tenants    *tenant.Cache
	vault      *vault.Vault
	mail       *notify.Mailer
	baseURL    string
	nowFn      func() time.Time
	log        *slog.Logger
	https      bool

	// Charges lets customers pay failed subscription charges (set after New; may be nil).
	Charges Charges
	// Subscriptions serves the customer's subscription page (set after New; may be nil).
	Subscriptions Subscriptions
	// Invoices serves invoice pages (set after New; may be nil).
	Invoices Invoices

	eligTTL time.Duration
	eligMu  sync.Mutex
	elig    map[string]eligEntry
}

// New returns the checkout service.
func New(cfg Config) (*Service, error) {
	if cfg.DB == nil || cfg.Engine == nil {
		return nil, errors.New("checkout: DB and Engine are required")
	}
	s := &Service{db: cfg.DB, engine: cfg.Engine, registry: cfg.Registry, health: cfg.Health, tenants: cfg.Tenants,
		vault: cfg.Vault, mail: cfg.Mail, baseURL: strings.TrimRight(cfg.BaseURL, "/"), nowFn: cfg.Now, log: cfg.Log, eligTTL: cfg.EligibleCacheTTL,
		elig: map[string]eligEntry{}}
	if s.registry == nil {
		s.registry = cfg.Engine.Registry
	}
	if s.health == nil {
		s.health = cfg.Engine.Health
	}
	if s.tenants == nil {
		s.tenants = cfg.Engine.Tenants
	}
	if s.vault == nil {
		s.vault = cfg.Engine.Vault
	}
	if s.baseURL == "" {
		s.baseURL = strings.TrimRight(cfg.Engine.BaseURL, "/")
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.log = s.log.With("component", "checkout")
	if s.eligTTL == 0 {
		s.eligTTL = 10 * time.Second
	}
	if s.registry == nil || s.tenants == nil || s.vault == nil {
		return nil, errors.New("checkout: Registry, Tenants and Vault are required (directly or through the engine)")
	}
	s.https = strings.HasPrefix(s.baseURL, "https://")
	return s, nil
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Hook returns the payments.SessionHook to install as engine.SessionHook.
func (s *Service) Hook() payments.SessionHook { return s.onPayment }

// Routes registers every checkout route. See doc.go for which routes need which
// authentication.
func (s *Service) Routes(m httpx.Mux) {
	// Merchant API (secret/restricted key or dashboard session).
	httpx.Route(m, "POST /v1/checkout/sessions", s.handleCreateSession)
	httpx.Route(m, "GET /v1/checkout/sessions/{id}", s.handleGetSession)
	httpx.Route(m, "POST /v1/checkout/sessions/{id}/expire", s.handleExpireSession)
	httpx.Route(m, "POST /v1/admin/connections/{id}/test_payment", s.handleTestPayment)
	httpx.Route(m, "POST /v1/payment_links", s.handleCreateLink)
	httpx.Route(m, "GET /v1/payment_links", s.handleListLinks)
	httpx.Route(m, "GET /v1/payment_links/{id}", s.handleGetLink)
	httpx.Route(m, "POST /v1/payment_links/{id}/deactivate", s.handleDeactivateLink)
	httpx.Route(m, "POST /v1/payment_links/{id}/send", s.handleSendLink)
	httpx.Route(m, "PATCH /v1/payment_links/{id}", s.handleUpdateLink)
	httpx.Route(m, "POST /v1/payment_links/{id}/activate", s.handleActivateLink)
	httpx.Route(m, "POST /v1/payment_pages", s.handleCreatePage)
	httpx.Route(m, "GET /v1/payment_pages", s.handleListPages)
	httpx.Route(m, "GET /v1/payment_pages/{id}", s.handleGetPage)
	httpx.Route(m, "PATCH /v1/payment_pages/{id}", s.handleUpdatePage)
	httpx.Route(m, "POST /v1/payment_pages/{id}/activate", s.pageAction(s.ActivatePage))
	httpx.Route(m, "POST /v1/payment_pages/{id}/deactivate", s.pageAction(s.DeactivatePage))
	httpx.Route(m, "GET /v1/payment_page_orders", s.handleListOrders)
	httpx.Route(m, "GET /v1/payment_page_orders/{id}", s.handleGetOrder)
	httpx.Route(m, "POST /v1/payment_page_orders/{id}/restock", s.handleRestockOrder)
	httpx.Route(m, "POST /v1/customer_portal/sessions", s.handleCreatePortal)
	httpx.Route(m, "GET /v1/customer_portal/sessions", s.handleListPortals)
	httpx.Route(m, "POST /v1/customer_portal/sessions/{id}/expire", s.handleExpirePortal)
	httpx.Route(m, "GET /v1/payment_methods", s.handlePaymentMethods)

	// Browser API (client secret, optional publishable key), with CORS.
	m.Handle("GET /v1/checkout/sessions/{id}/public", CORS(httpx.Handler(s.handlePublic)))
	m.Handle("POST /v1/checkout/sessions/{id}/pay", CORS(httpx.Handler(s.handlePay)))
	m.Handle("POST /v1/checkout/sessions/{id}/otp", CORS(httpx.Handler(s.handleOTP)))
	for _, p := range publicAPISuffixes {
		m.Handle("OPTIONS /v1/checkout/sessions/{id}/"+p, CORS(http.NotFoundHandler())) // CORS answers the preflight
	}

	// Hosted pages (no API authentication; each verifies its own capability token).
	m.Handle("GET /checkout/{cs_id}", s.pageHandler(s.handleCheckoutPage))
	m.Handle("POST /checkout/{cs_id}/pay", s.pageHandler(s.handleCheckoutForm))
	m.Handle("GET /checkout/pay/{payment_id}", s.pageHandler(s.handlePaymentPage))
	m.Handle("GET /checkout/pay/{payment_id}/status", httpx.Handler(s.handlePaymentStatus))
	m.Handle("GET /checkout/{cs_id}/provider/open", s.pageHandler(s.handleSessionProvider))
	m.Handle("GET /checkout/pay/{payment_id}/provider/open", s.pageHandler(s.handlePaymentProvider))
	m.Handle("GET /checkout/receipt/{payment_id}", s.pageHandler(s.handleReceipt))
	m.Handle("GET /checkout/invoice/{invoice_id}", s.pageHandler(s.handleInvoicePage))
	m.Handle("POST /checkout/invoice/{invoice_id}/details", s.pageHandler(s.handleInvoiceDetails))
	m.Handle("GET /checkout/subscription/{sub_id}", s.pageHandler(s.handleSubscriptionPage))
	m.Handle("POST /checkout/subscription/{sub_id}/{action}", s.pageHandler(s.handleSubscriptionChange))
	m.Handle("GET /checkout/mandate/{mandate_id}", s.pageHandler(s.handleMandatePage))
	m.Handle("POST /checkout/mandate/{mandate_id}/start", s.pageHandler(s.handleMandateStart))
	m.Handle("GET /checkout/mandate/{mandate_id}/status", httpx.Handler(s.handleMandateStatus))
	m.Handle("GET /checkout/mandate/{mandate_id}/provider/open", s.pageHandler(s.handleMandateProvider))
	m.Handle("GET /checkout/mandate/{mandate_id}/done", s.pageHandler(s.handleMandateReturn))
	m.Handle("POST /checkout/mandate/{mandate_id}/done", s.pageHandler(s.handleMandateReturn))
	m.Handle("GET /checkout/return/{attempt_id}", s.pageHandler(s.handleReturn))
	// What providers are given. PayU posts the customer back, and a POST on the shorter path would
	// clash with the hosted form's route. That path stays for payments made before this one.
	m.Handle("GET /checkout/return/{attempt_id}/done", s.pageHandler(s.handleReturn))
	m.Handle("POST /checkout/return/{attempt_id}/done", s.pageHandler(s.handleReturn))
	m.Handle("GET /checkout/assets/{file}", assetHandler())
	m.Handle("GET /portal/{cps_id}", s.pageHandler(s.handlePortal))
	m.Handle("POST /portal/{cps_id}/methods/{pmt_id}/remove", s.pageHandler(s.handlePortalRemove))
	m.Handle("POST /portal/{cps_id}/details", s.pageHandler(s.handlePortalDetails))
	m.Handle("GET /pay/{token}", s.pageHandler(s.handleLinkLanding))
	m.Handle("POST /pay/{token}", s.pageHandler(s.handleLinkStart))
	m.Handle("GET /page/{slug}", s.pageHandler(s.handlePage))
	m.Handle("POST /page/{slug}", s.pageHandler(s.handlePageOrder))
}

// Job kinds owned by the checkout service.
const (
	JobSessionsExpire = "checkout.sessions_expire" // cron: expire due sessions and payment links
)

// Register installs the recurring expiry job.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobSessionsExpire, 100*time.Second, func(ctx context.Context, _ *jobs.Job) error { return s.ExpireDue(ctx) })
	r.Every(jobs.Cron{Kind: JobSessionsExpire, Interval: 30 * time.Second})
	r.Handle(JobLinkReminders, 100*time.Second, func(ctx context.Context, _ *jobs.Job) error { return s.SendReminders(ctx) })
	r.Every(jobs.Cron{Kind: JobLinkReminders, Interval: time.Minute})
}

// ---------------- per-session serialisation ----------------

// trySessionLock makes sure that payment creation, merchant expiry and the expiry job never act on
// one session concurrently (a session has at most one active payment). The engine runs its own
// transactions in between. ok=false means another request holds the lock.
func (s *Service) trySessionLock(ctx context.Context, sessionID string) (unlock func(), ok bool, err error) {
	return s.db.TryLock(ctx, "checkout:"+sessionID)
}
