package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/policies"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
)

// Options configure a run.
type Options struct {
	DB    *db.DB
	Vault *vault.Vault
	// Pepper keys risk lookups (any value works for scenarios).
	Pepper []byte
	Log    *slog.Logger
	// SettleTimeout bounds waiting for background work after each step (default 15s).
	SettleTimeout time.Duration
}

// StepResult is the outcome of one step.
type StepResult struct {
	Index   int    `json:"index"`
	Line    int    `json:"line"`
	Kind    string `json:"kind"`
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
}

// Report is the outcome of a scenario.
type Report struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	// Skipped is set (and nothing ran) when the file declares a known product gap.
	Skipped  string        `json:"skipped,omitempty"`
	TenantID string        `json:"tenant_id"`
	Steps    []StepResult  `json:"steps"`
	Failures []string      `json:"failures,omitempty"`
	Duration time.Duration `json:"duration"`
}

// env is the in-process stack of one run.
type env struct {
	opts   Options
	f      *File
	s      db.Scope
	fp     *faultProvider
	sbx    *all.Sandbox
	reg    *registry.Registry
	e      *payments.Engine
	hooks  *webhooks.Service
	runner *jobs.Runner
	conns  map[string]string // name → connection id

	offset atomic.Int64 // virtual clock offset (ns) applied to the engine
	// sbxBase is the simulated provider's real-time clock, frozen for the run: provider time
	// moves only through the sandbox clock offset (advance_clock and settle's jumps), so
	// short provider-side delays never elapse on their own while a slow step settles.
	sbxBase time.Time

	payment string // current payment id
	refund  string // latest refund id

	recvMu    sync.Mutex
	delivered map[string]bool // event ids received by the merchant endpoint
	receiver  *httptest.Server
	secret    []byte
}

func (v *env) now() time.Time { return time.Now().UTC().Add(time.Duration(v.offset.Load())) }

// Run executes a scenario in a fresh tenant.
func Run(ctx context.Context, f *File, o Options) *Report {
	start := time.Now()
	rep := &Report{Name: f.Name}
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if o.SettleTimeout <= 0 {
		o.SettleTimeout = 15 * time.Second
	}
	if len(o.Pepper) == 0 {
		o.Pepper = []byte("paymesh-scenario-runner-pepper-0000")
	}
	if f.Gap != "" {
		rep.Passed, rep.Skipped = true, "GAP: "+f.Gap
		return rep
	}
	v := &env{opts: o, f: f, conns: map[string]string{}, delivered: map[string]bool{}}
	fail := func(msg string) *Report {
		rep.Failures = append(rep.Failures, msg)
		rep.Duration = time.Since(start)
		return rep
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := v.setup(ctx); err != nil {
		return fail("setup: " + err.Error())
	}
	defer v.close()
	rep.TenantID = v.s.TenantID
	go func() { _ = v.runner.Run(ctx) }()

	// Fault steps directly after an action are armed before that action.
	order := make([]int, 0, len(f.Steps))
	armed := map[int]bool{}
	for i := 0; i < len(f.Steps); i++ {
		st := f.Steps[i]
		if armed[i] {
			continue
		}
		if st.Kind != "provider" && st.Kind != "expect" && st.Kind != "customer" {
			for j := i + 1; j < len(f.Steps) && isFault(f.Steps[j]); j++ {
				order = append(order, j)
				armed[j] = true
			}
		}
		order = append(order, i)
	}
	ok := true
	for _, i := range order {
		st := f.Steps[i]
		res := StepResult{Index: i + 1, Line: st.Line, Kind: st.Kind, OK: true}
		if err := v.step(ctx, st); err != nil {
			res.OK, res.Message, ok = false, err.Error(), false
			rep.Failures = append(rep.Failures, fmt.Sprintf("step %d (%s, line %d): %v", i+1, st.Kind, st.Line, err))
		}
		rep.Steps = append(rep.Steps, res)
		if !ok {
			break
		}
	}
	if ok {
		if errs := v.invariants(ctx); len(errs) > 0 {
			ok = false
			rep.Failures = append(rep.Failures, errs...)
		}
	}
	rep.Passed = ok
	rep.Duration = time.Since(start)
	return rep
}

func isFault(st Step) bool {
	if st.Kind != "provider" {
		return false
	}
	_, ok := st.Opts["on"]
	return ok
}

func (v *env) setup(ctx context.Context) error {
	o := v.opts
	tenantID := ids.New(ids.Tenant)
	v.s = db.Scope{TenantID: tenantID, Environment: "test"}
	if err := o.DB.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, country, default_currency, api_version) VALUES ($1,$2,'IN','INR','2026-12-01')`,
			tenantID, "Scenario: "+v.f.Name)
		return err
	}); err != nil {
		return err
	}
	// Merchant webhook receiver.
	v.receiver = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		v.recvMu.Lock()
		sec := v.secret
		v.recvMu.Unlock()
		if err := webhooks.Verify(r.Header.Get("PayMesh-Signature"), r.Header.Get("PayMesh-Timestamp"), b, sec, 5*time.Minute, time.Now()); err != nil {
			http.Error(w, "bad signature", http.StatusBadRequest)
			return
		}
		v.recvMu.Lock()
		v.delivered[r.Header.Get("PayMesh-Event-Id")] = true
		v.recvMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))

	v.sbxBase = time.Now().UTC()
	v.sbx = all.NewSandbox(all.SandboxConfig{Pool: o.DB.Pool, BaseURL: "http://localhost", Now: func() time.Time { return v.sbxBase }})
	v.fp = newFaultProvider(v.sbx)
	reg, err := registry.New(o.DB, o.Vault, append(all.Providers(), v.fp), "http://localhost", true, o.Log)
	if err != nil {
		return err
	}
	v.reg = reg
	facts := &risk.PGFacts{DB: o.DB, Pepper: o.Pepper}
	v.e = payments.New(o.DB, o.Vault, reg, health.New(health.Config{}, nil), &risk.Engine{Facts: facts}, facts,
		&tenant.Cache{DB: o.DB, TTL: time.Minute}, "http://localhost", o.Pepper, o.Log)
	v.e.Now = v.now
	v.hooks = webhooks.New(webhooks.Config{DB: o.DB, Vault: o.Vault, Registry: reg, AllowPrivate: true, Log: o.Log,
		Apply:       v.e.ApplyObservation,
		IsUnmatched: func(err error) bool { return errors.Is(err, payments.ErrUnmatched) }})
	v.sbx.SetHooks(v.hooks.SandboxDeliver, func(ctx context.Context, id string) (sdk.Connection, error) {
		c, err := reg.GetAny(ctx, id)
		if err != nil {
			return sdk.Connection{}, err
		}
		return reg.SDKConn(c), nil
	})
	v.runner = jobs.NewRunner(o.DB, 8, o.Log)
	v.runner.PollEvery = 100 * time.Millisecond
	v.e.Register(v.runner)
	v.hooks.Register(v.runner)

	// Connections, in declaration order (routing_order).
	for i, c := range v.f.Connections {
		id, err := v.addConnection(ctx, i, c)
		if err != nil {
			return fmt.Errorf("connection %s: %w", c.Name, err)
		}
		v.conns[c.Name] = id
		v.fp.name(id, c.Name)
		if c.SandboxScenario != "" {
			v.fp.force(id, c.SandboxScenario)
		}
	}
	if v.f.Routing != nil {
		if err := v.addPolicy(ctx); err != nil {
			return fmt.Errorf("routing: %w", err)
		}
	}
	return v.addEndpoint(ctx)
}

func (v *env) close() {
	v.hooks.Close()
	if v.receiver != nil {
		v.receiver.Close()
	}
}

func (v *env) addConnection(ctx context.Context, order int, c ConnSpec) (string, error) {
	id := ids.New(ids.Connection)
	methods := c.Methods
	if methods == nil {
		methods = map[string][]string{"upi": {"intent", "qr", "collect"}, "card": {}, "netbanking": {}, "wallet": {}}
	}
	cur := c.Currencies
	if len(cur) == 0 {
		cur = []string{"INR"}
	}
	settings := map[string]any{}
	if c.Profile != nil {
		b, err := json.Marshal(c.Profile)
		if err != nil {
			return "", err
		}
		settings["sandbox_profile"] = string(b)
	}
	mb, _ := json.Marshal(methods)
	sb, _ := json.Marshal(settings)
	err := v.opts.DB.Tenant(ctx, v.s, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies, settings, routing_order, credentials_status)
			VALUES ($1,$2,$3,'sandbox',$4,'active',$5,$6,$7,$8,'valid')`, id, v.s.TenantID, v.s.Environment, c.Name, mb, cur, sb, order); err != nil {
			return err
		}
		return v.opts.Vault.PutSecrets(ctx, tx, vault.SecretRef{Scope: v.s, OwnerType: "connection", OwnerID: id},
			map[string][]byte{"webhook_secret": []byte("whsec_scenario_" + ids.Random(24))}, 0)
	})
	return id, err
}

func (v *env) addPolicy(ctx context.Context) error {
	r := v.f.Routing
	strat := routing.Strategy{Type: r.Strategy}
	if strat.Type == "" {
		strat.Type = routing.StrategyPriority
	}
	var list []string
	for _, n := range r.Connections {
		list = append(list, v.conns[n])
	}
	if len(list) == 0 {
		for _, c := range v.f.Connections {
			list = append(list, v.conns[c.Name])
		}
	}
	if len(r.Weights) > 0 {
		strat.Weights = map[string]int{}
		for n, w := range r.Weights {
			strat.Weights[v.conns[n]] = w
		}
	}
	doc := map[string]any{"name": "scenario", "defaults": map[string]any{"max_attempts": 3},
		"rules": []any{map[string]any{"id": "scenario", "strategy": map[string]any{"type": strat.Type, "connections": list, "weights": strat.Weights}}}}
	if strat.Weights == nil {
		doc["rules"] = []any{map[string]any{"id": "scenario", "strategy": map[string]any{"type": strat.Type, "connections": list}}}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return v.opts.DB.Tenant(ctx, v.s, func(tx db.Tx) error {
		conns, err := v.reg.ListScope(ctx, tx, v.s)
		if err != nil {
			return err
		}
		rec, err := policies.Create(ctx, tx, v.s, "scenario", "", raw)
		if err != nil {
			return err
		}
		if _, err := policies.Activate(ctx, tx, v.s, rec.ID, nil, "scenario-runner",
			routing.ValidationInput{Connections: v.reg.RoutingInfo(ctx, conns)}); err != nil {
			var ve *policies.ValidationError
			if errors.As(err, &ve) {
				return fmt.Errorf("policy invalid: %+v", ve.Issues)
			}
			return err
		}
		_, err = policies.SetDefault(ctx, tx, v.s, rec.ID)
		return err
	})
}

// addEndpoint registers the scenario's merchant endpoint through the real API handler.
func (v *env) addEndpoint(ctx context.Context) error {
	mux := http.NewServeMux()
	v.hooks.Routes(mux)
	body := `{"url":"` + v.receiver.URL + `/webhooks","events":["*"]}`
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/admin/webhook_endpoints", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(httpx.WithPrincipal(req.Context(), &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", KeyID: "scenario-runner",
		TenantID: v.s.TenantID, Environment: v.s.Environment}))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code/100 != 2 {
		return fmt.Errorf("create webhook endpoint: HTTP %d %s", w.Code, w.Body.String())
	}
	var ep struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ep); err != nil || ep.Secret == "" {
		return fmt.Errorf("create webhook endpoint: no secret in response")
	}
	v.recvMu.Lock()
	v.secret = []byte(ep.Secret)
	v.recvMu.Unlock()
	return nil
}

// settle runs background work until nothing is due: simulated provider transitions and
// webhooks, inbound processing, status polling on the virtual clock, outbox dispatch and
// merchant deliveries.
func (v *env) settle(ctx context.Context) error {
	deadline := time.Now().Add(v.opts.SettleTimeout)
	quiet := 0
	for time.Now().Before(deadline) {
		if err := v.sbx.Tick(ctx); err != nil {
			return fmt.Errorf("sandbox tick: %w", err)
		}
		for _, fn := range []func(context.Context) error{v.e.PollAttempts, v.e.PollRefunds, v.e.PollMandates, v.e.ExpireDue} {
			if err := fn(ctx); err != nil {
				return err
			}
		}
		d, err := v.hooks.DispatchOnce(ctx)
		if err != nil {
			return err
		}
		n, err := v.hooks.DeliverDue(ctx)
		if err != nil {
			return err
		}
		pending, err := v.pendingWork(ctx)
		if err != nil {
			return err
		}
		if d == 0 && n == 0 && pending == 0 {
			// Provider webhooks already scheduled (1–3 s ahead on the provider's clock) are
			// in-flight work: jump the simulated clock to the next one instead of sleeping.
			wait, err := v.nextProviderWebhook(ctx)
			if err != nil {
				return err
			}
			if wait > 0 {
				if _, err := v.sbx.AdvanceClock(ctx, v.s.TenantID, wait); err != nil {
					return err
				}
				quiet = 0
				continue
			}
			quiet++
			if quiet >= 3 {
				return nil
			}
		} else {
			quiet = 0
		}
		v.runner.Wake()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(60 * time.Millisecond):
		}
	}
	return errors.New("background work did not settle in time")
}

// pendingWork counts due one-off jobs of this tenant, unprocessed inbound webhooks and due
// simulated webhooks.
func (v *env) pendingWork(ctx context.Context) (int64, error) {
	var n int64
	err := v.opts.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM jobs WHERE tenant_id = $1 AND failed_at IS NULL AND run_at <= now()) +
			(SELECT count(*) FROM inbound_webhooks WHERE tenant_id = $1 AND status = 'received') +
			(SELECT count(*) FROM sandbox_webhooks w LEFT JOIN sandbox_clocks c ON c.tenant_id = w.tenant_id
			   WHERE w.tenant_id = $1 AND w.delivered_at IS NULL AND w.attempts < 10
			     AND w.deliver_at <= $2::timestamptz + make_interval(secs => coalesce(c.offset_seconds, 0)))`, v.s.TenantID, v.sbxBase).Scan(&n)
	})
	return n, err
}

// nextProviderWebhook returns how far the simulated clock must move for the next undelivered
// provider webhook (0 when none is pending within a minute).
func (v *env) nextProviderWebhook(ctx context.Context) (time.Duration, error) {
	var secs *float64
	err := v.opts.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT extract(epoch FROM min(w.deliver_at) - ($2::timestamptz + make_interval(secs => coalesce(max(c.offset_seconds), 0))))
			FROM sandbox_webhooks w LEFT JOIN sandbox_clocks c ON c.tenant_id = w.tenant_id
			WHERE w.tenant_id = $1 AND w.delivered_at IS NULL AND w.attempts < 10`, v.s.TenantID, v.sbxBase).Scan(&secs)
	})
	if err != nil || secs == nil || *secs <= 0 || *secs > 60 {
		return 0, err
	}
	// The sandbox clock moves in whole seconds.
	return time.Duration(math.Ceil(*secs)) * time.Second, nil
}
