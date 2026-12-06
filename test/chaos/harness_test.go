package chaos

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The harness builds the real binary once (TestMain), gives every test its own scratch
// database (owned by the same non-superuser role internal/testdb uses, so row-level security
// applies as in production) and runs `paymesh` as child processes on free loopback ports.
// Tests skip without PAYMESH_TEST_DATABASE_URL and under -short. PAYMESH_TEST_FULL=1 runs the
// long variants (real lease expiry instead of fast-forwarded leases, more load).
// PAYMESH_CHAOS_RACE=1 builds the binary with -race.

const (
	envDB      = "PAYMESH_TEST_DATABASE_URL"
	appRole    = "paymesh_test_app"    // shared with internal/testdb
	appRolePW  = "paymesh_test_app_pw" // throwaway role on test servers only
	roleLockID = 7140431               // the advisory lock internal/testdb serialises role setup with
	apiVersion = "2026-12-01"
	adminEmail = "chaos@example.com"
	adminPass  = "chaos-owner-password-1"
)

var paymeshBin string

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	if os.Getenv(envDB) == "" || testing.Short() {
		return m.Run() // every test skips itself
	}
	dir, err := os.MkdirTemp("", "paymesh-chaos-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "chaos:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	paymeshBin = filepath.Join(dir, "paymesh")
	args := []string{"build", "-o", paymeshBin}
	if os.Getenv("PAYMESH_CHAOS_RACE") == "1" {
		args = append(args, "-race")
	}
	args = append(args, "github.com/paymesh/paymesh/cmd/paymesh")
	cmd := exec.Command("go", args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	start := time.Now()
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "chaos: building paymesh failed:", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "chaos: built %s in %s\n", paymeshBin, time.Since(start).Round(time.Millisecond))
	return m.Run()
}

// fullRun reports PAYMESH_TEST_FULL=1.
func fullRun() bool { return os.Getenv("PAYMESH_TEST_FULL") == "1" }

// requireHarness skips the test unless the harness is enabled and returns the admin DSN.
func requireHarness(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("chaos tests start real processes; skipped with -short")
	}
	u := os.Getenv(envDB)
	if u == "" {
		t.Skip(envDB + " not set; skipping chaos test")
	}
	if paymeshBin == "" {
		t.Fatal("paymesh binary was not built")
	}
	return u
}

// ---------------------------------------------------------------- databases

// scratchDB is an empty database owned by the test application role.
type scratchDB struct {
	t     *testing.T
	Name  string
	admin *url.URL // superuser DSN for this database
	pool  *pgxpool.Pool
}

func newScratchDB(t *testing.T) *scratchDB {
	t.Helper()
	adminDSN := requireHarness(t)
	// Generous: CREATE DATABASE waits for checkpoints when many test packages share a server.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	ac, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("scratch db: connect admin: %v", err)
	}
	defer ac.Close(ctx)
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "paymesh_chaos_" + hex.EncodeToString(b)
	if _, err := ac.Exec(ctx, `SELECT pg_advisory_lock($1)`, roleLockID); err != nil {
		t.Fatalf("scratch db: lock: %v", err)
	}
	_, err = ac.Exec(ctx, fmt.Sprintf(`DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%[1]s') THEN
			CREATE ROLE %[1]s LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '%[2]s';
		ELSE
			ALTER ROLE %[1]s LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '%[2]s';
		END IF; END $$`, appRole, appRolePW))
	_, _ = ac.Exec(ctx, `SELECT pg_advisory_unlock($1)`, roleLockID)
	if err != nil {
		t.Fatalf("scratch db: role: %v", err)
	}
	if _, err := ac.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s OWNER %s`, name, appRole)); err != nil {
		t.Fatalf("scratch db: create: %v", err)
	}
	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	q := u.Query()
	if q.Get("sslmode") == "" {
		q.Set("sslmode", "disable")
	}
	u.RawQuery = q.Encode()
	s := &scratchDB{t: t, Name: name, admin: u}
	// Registered before the pool's cleanup, so it runs after it (and after every process the
	// test started later has been stopped).
	t.Cleanup(func() {
		c2, cancel2 := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel2()
		ac2, err := pgx.Connect(c2, adminDSN)
		if err != nil {
			return
		}
		defer ac2.Close(c2)
		_, _ = ac2.Exec(c2, fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, name))
	})
	cfg, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 4
	// The admin is normally a superuser (RLS bypassed); the documented bypass covers the rest.
	cfg.ConnConfig.RuntimeParams["app.bypass_rls"] = "on"
	if s.pool, err = pgxpool.NewWithConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.pool.Close)
	return s
}

// HostPort is the PostgreSQL server address.
func (s *scratchDB) HostPort() string {
	h := s.admin.Host
	if !strings.Contains(h, ":") {
		h += ":5432"
	}
	return h
}

// AppURL is the DSN of the application role, optionally through another address (a proxy).
func (s *scratchDB) AppURL(hostport string) string {
	u := *s.admin
	u.User = url.UserPassword(appRole, appRolePW)
	if hostport != "" {
		u.Host = hostport
	}
	return u.String()
}

// Int runs a query returning one integer, as the admin (RLS bypassed).
func (s *scratchDB) Int(q string, args ...any) int64 {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var n int64
	if err := s.pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		s.t.Fatalf("query %q: %v", q, err)
	}
	return n
}

// Exec runs a statement as the admin.
func (s *scratchDB) Exec(q string, args ...any) int64 {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tag, err := s.pool.Exec(ctx, q, args...)
	if err != nil {
		s.t.Fatalf("exec %q: %v", q, err)
	}
	return tag.RowsAffected()
}

// Strings runs a query returning one text column.
func (s *scratchDB) Strings(q string, args ...any) []string {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		s.t.Fatalf("query %q: %v", q, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		s.t.Fatalf("query %q: %v", q, err)
	}
	return out
}

// TableCounts returns the row count of every table in the public schema.
func (s *scratchDB) TableCounts() map[string]int64 {
	s.t.Helper()
	out := map[string]int64{}
	for _, tbl := range s.Strings(`SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r','p') AND NOT c.relispartition ORDER BY 1`) {
		out[tbl] = s.Int(fmt.Sprintf(`SELECT count(*) FROM %s`, pgx.Identifier{tbl}.Sanitize()))
	}
	return out
}

// ---------------------------------------------------------------- processes

// cluster is one PayMesh installation: configuration shared by every process started for it.
type cluster struct {
	t        *testing.T
	db       *scratchDB
	dbAddr   string // where processes connect (the server or a proxy)
	dir      string
	master   string
	pepper   string
	baseURL  string
	extraEnv []string

	mu    sync.Mutex
	procs []*proc
	seq   int

	// Filled by Init.
	SecretKey    string
	ConnectionID string
}

func newCluster(t *testing.T, db *scratchDB, dbAddr string) *cluster {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	pep := make([]byte, 32)
	_, _ = rand.Read(pep)
	c := &cluster{t: t, db: db, dbAddr: dbAddr, dir: t.TempDir(),
		master: base64.StdEncoding.EncodeToString(key), pepper: base64.StdEncoding.EncodeToString(pep)}
	c.baseURL = "http://" + freeAddr(t)
	t.Cleanup(func() {
		c.mu.Lock()
		ps := append([]*proc(nil), c.procs...)
		c.mu.Unlock()
		for _, p := range ps {
			p.Kill()
		}
		if t.Failed() {
			for _, p := range ps {
				p.dumpLog(t, 60)
			}
		}
	})
	return c
}

// withKeys reuses another cluster's master key and pepper (restores and upgrades of the same
// installation).
func (c *cluster) withKeys(o *cluster) *cluster {
	c.master, c.pepper = o.master, o.pepper
	c.SecretKey, c.ConnectionID = o.SecretKey, o.ConnectionID
	return c
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// environ is the process environment: the parent's minus every PAYMESH_* variable, plus the
// cluster configuration.
func (c *cluster) environ(addr string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PAYMESH_") {
			env = append(env, kv)
		}
	}
	env = append(env,
		"PAYMESH_DATABASE_URL="+c.db.AppURL(c.dbAddr),
		// The production default. Clients in these tests stay well below it: see
		// TestConcurrentCreatesBeyondPoolSize for what happens above it.
		"PAYMESH_DATABASE_MAX_CONNS=20",
		"PAYMESH_ENVIRONMENT_MODE=development",
		"PAYMESH_SANDBOX_ENABLED=true",
		"PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS=true",
		"PAYMESH_PUBLIC_BASE_URL="+c.baseURL,
		"PAYMESH_HTTP_ADDR="+addr,
		"PAYMESH_KEK_PROVIDER=env",
		"PAYMESH_MASTER_KEY="+c.master,
		"PAYMESH_SECRET_PEPPER="+c.pepper,
		"PAYMESH_DATA_DIR="+filepath.Join(c.dir, "data"),
		"PAYMESH_LOG_LEVEL=info",
		"PAYMESH_WORKER_CONCURRENCY=16",
	)
	env = append(env, c.extraEnv...)
	return append(env, extra...)
}

// Run executes a one-shot CLI command and returns its combined output.
func (c *cluster) Run(timeout time.Duration, args ...string) (string, error) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, paymeshBin, args...)
	cmd.Env = c.environ(freeAddr(c.t))
	cmd.Dir = c.dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// MustRun is Run that fails the test on a non-zero exit.
func (c *cluster) MustRun(timeout time.Duration, args ...string) string {
	c.t.Helper()
	out, err := c.Run(timeout, args...)
	if err != nil {
		c.t.Fatalf("paymesh %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

var (
	secretKeyRE = regexp.MustCompile(`Test secret key:\s+(sk_test_\S+)`)
	connRE      = regexp.MustCompile(`Sandbox connection:\s+(\S+)`)
)

// Init runs `paymesh init` (migrations, tenant, owner, test keys, sandbox connection).
func (c *cluster) Init() {
	c.t.Helper()
	// Generous: init migrates a fresh database, which is slow when many test packages share a server.
	out := c.MustRun(5*time.Minute, "init", "--admin-email", adminEmail, "--admin-password", adminPass)
	c.parseInit(out)
	if c.SecretKey == "" || c.ConnectionID == "" {
		c.t.Fatalf("init printed no key or sandbox connection:\n%s", out)
	}
}

func (c *cluster) parseInit(out string) {
	if m := secretKeyRE.FindStringSubmatch(out); m != nil {
		c.SecretKey = m[1]
	}
	if m := connRE.FindStringSubmatch(out); m != nil {
		c.ConnectionID = m[1]
	}
}

// proc is one running paymesh process.
type proc struct {
	Name   string
	Addr   string
	logp   string
	cmd    *exec.Cmd
	exited chan struct{}
	err    error
}

// Start launches `paymesh <args...>` listening on addr (a free port when empty).
func (c *cluster) Start(name, addr string, args ...string) *proc {
	c.t.Helper()
	if addr == "" {
		addr = freeAddr(c.t)
	}
	c.mu.Lock()
	c.seq++
	logp := filepath.Join(c.dir, fmt.Sprintf("%02d-%s.log", c.seq, name))
	c.mu.Unlock()
	f, err := os.Create(logp)
	if err != nil {
		c.t.Fatal(err)
	}
	cmd := exec.Command(paymeshBin, args...)
	cmd.Env = c.environ(addr)
	cmd.Dir = c.dir
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		c.t.Fatalf("start %s: %v", name, err)
	}
	p := &proc{Name: name, Addr: addr, logp: logp, cmd: cmd, exited: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		_ = f.Close()
		close(p.exited)
	}()
	c.mu.Lock()
	c.procs = append(c.procs, p)
	c.mu.Unlock()
	return p
}

// Serve starts `paymesh serve <mode>` and waits until /health/ready answers 200.
func (c *cluster) Serve(name, mode, addr string) *proc {
	c.t.Helper()
	p := c.Start(name, addr, "serve", mode)
	p.WaitReady(c.t, 60*time.Second)
	return p
}

// URL is the process's base URL.
func (p *proc) URL() string { return "http://" + p.Addr }

// Running reports whether the process has not exited.
func (p *proc) Running() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

// Status GETs a path and returns the HTTP status (0 when unreachable).
func (p *proc) Status(path string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p.URL()+path, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return res.StatusCode
}

// WaitReady waits for /health/ready = 200, failing if the process exits first.
func (p *proc) WaitReady(t *testing.T, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !p.Running() {
			p.dumpLog(t, 40)
			t.Fatalf("%s exited before becoming ready: %v", p.Name, p.err)
		}
		if p.Status("/health/ready") == http.StatusOK {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	p.dumpLog(t, 40)
	t.Fatalf("%s not ready after %s", p.Name, timeout)
}

// Kill sends SIGKILL (kill -9) and waits for the process to exit.
func (p *proc) Kill() {
	if p.Running() {
		_ = p.cmd.Process.Signal(syscall.SIGKILL)
	}
	<-p.exited
}

// Stop sends SIGTERM and waits up to timeout; it returns the exit error and the time taken.
func (p *proc) Stop(timeout time.Duration) (time.Duration, error) {
	start := time.Now()
	if p.Running() {
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-p.exited:
		return time.Since(start), p.err
	case <-time.After(timeout):
		p.Kill()
		return time.Since(start), fmt.Errorf("%s did not stop within %s after SIGTERM", p.Name, timeout)
	}
}

// Log returns the process output so far.
func (p *proc) Log() string {
	b, _ := os.ReadFile(p.logp)
	return string(b)
}

func (p *proc) dumpLog(t *testing.T, lines int) {
	f, err := os.Open(p.logp)
	if err != nil {
		return
	}
	defer f.Close()
	var all []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		all = append(all, sc.Text())
	}
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	t.Logf("---- last %d lines of %s (%s) ----\n%s", len(all), p.Name, filepath.Base(p.logp), strings.Join(all, "\n"))
}

// ---------------------------------------------------------------- API client

type apiClient struct {
	base string
	key  string
	hc   *http.Client
	seq  atomic.Int64
}

func newAPI(base, key string) *apiClient {
	return &apiClient{base: base, key: key, hc: &http.Client{Timeout: 60 * time.Second}}
}

// Do sends a request; POST/PATCH/DELETE get a fresh Idempotency-Key. out may be nil.
func (a *apiClient) Do(method, path string, body, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, a.base+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	req.Header.Set("PayMesh-Version", apiVersion)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		req.Header.Set("Idempotency-Key", newKey())
	}
	res, err := a.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return res.StatusCode, err
	}
	if res.StatusCode >= 300 {
		return res.StatusCode, fmt.Errorf("%s %s: %d %s", method, path, res.StatusCode, strings.TrimSpace(string(b)))
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return res.StatusCode, fmt.Errorf("%s %s: decode: %w", method, path, err)
		}
	}
	return res.StatusCode, nil
}

func newKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type payment struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Amount   int64  `json:"amount"`
	Captured int64  `json:"amount_captured"`
	Refunded int64  `json:"amount_refunded"`
}

// CreatePayment creates a UPI collect payment; the last two digits of amount choose the
// sandbox scenario (12.2.2) and vpa the customer behaviour (success@sandbox approves).
func (a *apiClient) CreatePayment(amount int64, vpa string, capture string) (*payment, int, error) {
	if vpa == "" {
		vpa = "success@sandbox"
	}
	body := map[string]any{
		"amount":         amount,
		"currency":       "INR",
		"order_id":       fmt.Sprintf("chaos_%d_%s", a.seq.Add(1), newKey()[:8]),
		"payment_method": map[string]any{"type": "upi", "upi": map[string]any{"flow": "collect", "vpa": vpa}},
		"description":    "chaos test",
	}
	if capture == "manual" {
		// Manual capture is offered for cards and wallets only; the sandbox card is
		// provider-hosted.
		body["payment_method"] = map[string]any{"type": "card"}
		body["return_url"] = "https://merchant.example/return"
	}
	if capture != "" {
		body["capture_method"] = capture
	}
	var p payment
	code, err := a.Do(http.MethodPost, "/v1/payments", body, &p)
	return &p, code, err
}

// SetSandboxProfile patches the simulated provider profile of a sandbox connection (12.2.3).
func (a *apiClient) SetSandboxProfile(t *testing.T, connID string, profile map[string]any) {
	t.Helper()
	if _, err := a.Do(http.MethodPatch, "/v1/admin/connections/"+connID,
		map[string]any{"settings": map[string]any{"sandbox_profile": profile}}, nil); err != nil {
		t.Fatalf("set sandbox profile: %v", err)
	}
}

// ---------------------------------------------------------------- helpers

// eventually polls cond until it reports true or the timeout passes.
func eventually(t *testing.T, timeout, every time.Duration, what string, cond func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	last := ""
	for {
		ok, msg := cond()
		if ok {
			return
		}
		last = msg
		if time.Now().After(deadline) {
			t.Fatalf("%s: not reached within %s: %s", what, timeout, last)
		}
		time.Sleep(every)
	}
}

// verifyInvariants runs `paymesh verify invariants` (15.6) and fails on a non-zero exit.
func verifyInvariants(t *testing.T, c *cluster) {
	t.Helper()
	out, err := c.Run(2*time.Minute, "verify", "invariants")
	if err != nil || strings.Contains(out, "FAIL") || strings.Contains(out, "ERROR") {
		t.Fatalf("paymesh verify invariants: %v\n%s", err, out)
	}
	if n := strings.Count(out, "  ok    "); n < 5 {
		t.Fatalf("verify invariants ran only %d checks:\n%s", n, out)
	}
}

// exitCode extracts a process exit status (-1 when unknown).
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}
