package webhooks

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/vault"
)

// Job kinds owned by this package.
const (
	JobInboundProcess = "webhooks.inbound.process" // one stored inbound webhook → observations
	JobInboundSweep   = "webhooks.inbound.sweep"   // cron: re-enqueue received rows whose job is gone
	JobDispatch       = "webhooks.dispatch"        // cron pump: outbox_events → webhook_deliveries
	JobDeliver        = "webhooks.deliver"         // cron pump: due deliveries → merchant endpoints
	JobRetention      = "webhooks.retention"       // cron: purge per 15 §15.8
)

// Defaults (07 §7.2.3, 15 §15.8).
const (
	defaultRequestTimeout = 10 * time.Second
	defaultConnectTimeout = 3 * time.Second
	defaultLease          = 60 * time.Second // REQ-WHO-002
	// disabledKeep: events of that long after an endpoint was disabled go to its dead-letter queue.
	disabledKeep            = 30 * 24 * time.Hour
	defaultDisableAfter     = 72 * time.Hour // 3 consecutive days without a successful delivery
	defaultRetention        = 30 * 24 * time.Hour
	defaultOverlap          = 24 * time.Hour
	maxOverlap              = 7 * 24 * time.Hour
	maxEndpointConcurrency  = 10 // SaaS default, 07 §7.2.3
	defaultPumpBudget       = 30 * time.Second
	defaultPumpConcurrency  = 256     // a delivery in flight holds no database connection
	inboundBodyLimit        = 1 << 20 // 07 §7.1.2
	responseReadLimit       = 64 << 10
	responseExcerptLimit    = 1 << 10
	recentlyDisabledHorizon = 7 * 24 * time.Hour // 07 §7.1.2 "recently disabled"
	signingSecretField      = "signing_secret"
	endpointOwnerType       = "webhook_endpoint"
)

// ApplyFunc applies one verified, parsed provider observation (the wiring composes
// payments.Engine.ApplyObservation and the disputes service).
type ApplyFunc func(ctx context.Context, conn *registry.Conn, o sdk.Observation) error

// EndpointDisabledFunc is told when an endpoint is disabled automatically, so the owner can be
// notified by email (07 §7.2.3). The dashboard shows the status and reason without it.
type EndpointDisabledFunc func(ctx context.Context, s db.Scope, endpointID, url, reason string)

// Config holds the service's dependencies. DB, Vault, Registry and Apply are required.
type Config struct {
	DB       *db.DB
	Vault    *vault.Vault
	Registry *registry.Registry

	// Apply receives each non-ignored observation. It may return *jobs.RetryAfter to be called
	// again later (not counted as a failure); errors for which IsUnmatched reports true are
	// retried on a bounded schedule and the webhook then ends as 'unmatched'.
	Apply       ApplyFunc
	IsUnmatched func(error) bool

	// AllowPrivate lets outbound webhooks reach private, loopback, link-local and CGNAT
	// addresses (PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS; development, tests and self-hosted
	// operators who opt in). Cloud metadata addresses stay blocked. It also permits http://
	// to loopback hosts in the test environment.
	AllowPrivate bool

	// MaxAttempts is the number of delivery attempts before a delivery is dead-lettered
	// (PAYMESH_WEBHOOK_MAX_ATTEMPTS, default 9).
	MaxAttempts int
	// RequestTimeout (10 s) and ConnectTimeout (3 s) bound each delivery attempt; the connect
	// timeout covers DNS resolution and the TCP dial.
	RequestTimeout time.Duration
	ConnectTimeout time.Duration
	// Resolver resolves endpoint hosts (default net.DefaultResolver).
	Resolver Resolver
	// MaxEndpointConcurrency caps max_concurrency per endpoint (default and maximum 10 unless
	// a self-hosted operator raises it).
	MaxEndpointConcurrency int
	// PumpConcurrency is the number of parallel deliveries per delivery pump (default 256).
	PumpConcurrency int
	// DisableAfter is how long an endpoint may go without any successful delivery while
	// failing before it is disabled (default 72 h).
	DisableAfter time.Duration
	// OnEndpointDisabled is called after an automatic disable (optional).
	OnEndpointDisabled EndpointDisabledFunc

	// Retention (15 §15.8): inbound payloads (PAYMESH_INBOUND_PAYLOAD_RETENTION), events and
	// delivery records. Default 30 days each; a negative value disables that purge.
	InboundRetention  time.Duration
	EventRetention    time.Duration
	DeliveryRetention time.Duration

	// DefaultAPIVersion renders events for tenants whose version cannot be read.
	DefaultAPIVersion string

	Now func() time.Time
	Log *slog.Logger
	// Rand returns values in [0, 1) for retry jitter (tests make it deterministic).
	Rand func() float64
}

// Service implements inbound processing, outbound delivery and the events/endpoint API.
type Service struct {
	cfg    Config
	db     *db.DB
	vault  *vault.Vault
	reg    *registry.Registry
	log    *slog.Logger
	guard  guard
	client *http.Client
	hub    *hub

	// pumpBudget bounds one pump job run (below the runner's lease).
	pumpBudget time.Duration
	stop       chan struct{}
	stopOnce   sync.Once

	statsMu        sync.Mutex
	invalidSigs    map[string]int64 // provider → count since start
	inboundOK      atomic.Int64
	inboundDup     atomic.Int64
	deliveriesOK   atomic.Int64
	deliveriesFail atomic.Int64
}

// New builds the service.
func New(cfg Config) *Service {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.Float64
	}
	if cfg.Apply == nil {
		cfg.Apply = func(context.Context, *registry.Conn, sdk.Observation) error {
			return errors.New("webhooks: no Apply function configured")
		}
	}
	if cfg.IsUnmatched == nil {
		cfg.IsUnmatched = func(error) bool { return false }
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = DefaultMaxAttempts
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = defaultRequestTimeout
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = defaultConnectTimeout
	}
	if cfg.Resolver == nil {
		cfg.Resolver = net.DefaultResolver
	}
	if cfg.MaxEndpointConcurrency <= 0 {
		cfg.MaxEndpointConcurrency = maxEndpointConcurrency
	}
	if cfg.PumpConcurrency <= 0 {
		cfg.PumpConcurrency = defaultPumpConcurrency
	}
	if cfg.DisableAfter <= 0 {
		cfg.DisableAfter = defaultDisableAfter
	}
	for _, r := range []*time.Duration{&cfg.InboundRetention, &cfg.EventRetention, &cfg.DeliveryRetention} {
		if *r == 0 {
			*r = defaultRetention
		}
	}
	if cfg.DefaultAPIVersion == "" {
		cfg.DefaultAPIVersion = "2026-12-01"
	}
	g := guard{resolver: cfg.Resolver, allowPrivate: cfg.AllowPrivate, connectTimeout: cfg.ConnectTimeout}
	s := &Service{cfg: cfg, db: cfg.DB, vault: cfg.Vault, reg: cfg.Registry, log: cfg.Log.With("component", "webhooks"),
		guard: g, client: newHTTPClient(g, cfg.RequestTimeout), pumpBudget: defaultPumpBudget,
		stop: make(chan struct{}), invalidSigs: map[string]int64{}}
	s.hub = newHub(s)
	return s
}

func (s *Service) now() time.Time { return s.cfg.Now().UTC() }

// Routes registers the authenticated API (events and webhook endpoint administration).
// Authentication, idempotency and rate limiting are applied by the caller's middleware.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/events", s.listEvents)
	httpx.Route(m, "GET /v1/events/stream", s.streamEvents)
	httpx.Route(m, "GET /v1/events/{id}", s.getEvent)
	httpx.Route(m, "POST /v1/admin/events/{id}/redeliver", s.redeliver)

	httpx.Route(m, "POST /v1/admin/webhook_endpoints", s.createEndpoint)
	httpx.Route(m, "GET /v1/admin/webhook_endpoints", s.listEndpoints)
	httpx.Route(m, "GET /v1/admin/webhook_endpoints/{id}", s.getEndpoint)
	httpx.Route(m, "PATCH /v1/admin/webhook_endpoints/{id}", s.updateEndpoint)
	httpx.Route(m, "DELETE /v1/admin/webhook_endpoints/{id}", s.deleteEndpoint)
	httpx.Route(m, "POST /v1/admin/webhook_endpoints/{id}/rotate_secret", s.rotateSecret)
	httpx.Route(m, "POST /v1/admin/webhook_endpoints/{id}/test", s.testEndpoint)
	httpx.Route(m, "POST /v1/admin/webhook_endpoints/{id}/pause", s.pauseEndpoint)
	httpx.Route(m, "POST /v1/admin/webhook_endpoints/{id}/resume", s.resumeEndpoint)
	httpx.Route(m, "GET /v1/admin/webhook_endpoints/{id}/deliveries", s.listDeliveries)
}

// HookRoutes registers the public inbound provider webhook route. It must be mounted without
// API authentication, idempotency or the 256 KiB body limit: providers authenticate with
// signatures, and the handler enforces its own 1 MiB limit.
func (s *Service) HookRoutes(m httpx.Mux) {
	m.Handle("POST /hooks/{provider_code}/{connection_id}", http.HandlerFunc(s.handleInbound))
}

// Register installs job handlers and recurring jobs.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobInboundProcess, 90*time.Second, s.processJob)
	r.Handle(JobInboundSweep, 60*time.Second, func(ctx context.Context, _ *jobs.Job) error {
		_, err := s.SweepInbound(ctx)
		return err
	})
	// The pumps run for up to pumpBudget and then wait for in-flight work (bounded by the
	// request timeout). The runner renews the claim of running jobs (jobs.DefaultLease), so a
	// pump is never handed to a second worker while it runs, and a dead worker's pump is
	// re-claimed within one lease.
	r.Handle(JobDispatch, 100*time.Second, func(ctx context.Context, _ *jobs.Job) error {
		return s.again(s.runDispatchPump(ctx))
	})
	r.Handle(JobDeliver, 100*time.Second, func(ctx context.Context, _ *jobs.Job) error {
		return s.again(s.runDeliveryPump(ctx))
	})
	r.Handle(JobRetention, 10*time.Minute, func(ctx context.Context, _ *jobs.Job) error {
		_, err := s.Purge(ctx)
		return err
	})
	// One-second buckets: a pump that finished is rescheduled at the next cron tick.
	r.Every(jobs.Cron{Kind: JobDispatch, Interval: time.Second})
	r.Every(jobs.Cron{Kind: JobDeliver, Interval: time.Second})
	r.Every(jobs.Cron{Kind: JobInboundSweep, Interval: 5 * time.Minute})
	r.Every(jobs.Cron{Kind: JobRetention, Interval: time.Hour})
}

// again keeps the pumps running, here or (during shutdown) on another replica: waiting for the
// next cron tick would stop all deliveries for seconds after every budget.
func (s *Service) again(err error) error {
	if err != nil {
		return err
	}
	return &jobs.RetryAfter{Reason: "pump continues"}
}

// Close stops the pumps from claiming more work and ends open event streams. Call it when
// shutdown begins, before draining the job runner and calling http.Server.Shutdown (job
// handlers run on a context detached from the runner's, and SSE responses never go idle, so
// neither would otherwise notice). In-flight deliveries still finish and are recorded.
func (s *Service) Close() {
	s.stopOnce.Do(func() { close(s.stop) })
}

func (s *Service) stopping() bool {
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

// pause waits d; false when ctx ended or Close was called.
func (s *Service) pause(ctx context.Context, d time.Duration) bool { return s.pauseOr(ctx, d, nil) }

// pauseOr is pause that also ends when early delivers.
func (s *Service) pauseOr(ctx context.Context, d time.Duration, early <-chan struct{}) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-s.stop:
		return false
	case <-early:
		return true
	case <-t.C:
		return true
	}
}

// sleepCtx waits d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// fmtTime renders API timestamps: RFC 3339 UTC with milliseconds (04 §4.1).
func fmtTime(t time.Time) string { return stamp.Format(t) }

func fmtTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := fmtTime(*t)
	return &s
}
