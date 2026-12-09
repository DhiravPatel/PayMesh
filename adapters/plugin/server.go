package adapterplugin

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// ServerOptions configure a Go plugin.
type ServerOptions struct {
	// Manifest is the adapter's manifest.yaml (required). It must describe the adapter served.
	Manifest []byte
	// Token is the bearer token every request must carry. Serve takes it from
	// PAYMESH_PLUGIN_TOKEN.
	Token string
	// Logger receives the adapter's logs (stderr when nil; PayMesh logs a launched plugin's
	// stderr under its code).
	Logger *slog.Logger
	// Transport is the base transport of the provider HTTP client (tests). The client still
	// enforces the manifest's egress hosts and honours HTTPS_PROXY, which PayMesh points at its
	// egress proxy.
	Transport http.RoundTripper
}

// Serve runs p as a plugin until SIGTERM or SIGINT: on the Unix socket PAYMESH_PLUGIN_SOCKET when
// PayMesh launched it, otherwise as a sidecar on PAYMESH_PLUGIN_ADDR with mutual TLS
// (PAYMESH_PLUGIN_TLS_CERT, PAYMESH_PLUGIN_TLS_KEY, PAYMESH_PLUGIN_TLS_CLIENT_CA). The token is
// PAYMESH_PLUGIN_TOKEN in both cases.
func Serve(p sdk.Provider, manifest []byte) error {
	return ServeWith(p, ServerOptions{Manifest: manifest})
}

// ServeWith is Serve with options; an empty Token is taken from PAYMESH_PLUGIN_TOKEN.
func ServeWith(p sdk.Provider, opts ServerOptions) error {
	if opts.Token == "" {
		opts.Token = os.Getenv(EnvToken)
	}
	h, err := Handler(p, opts)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	var ln net.Listener
	if sock := os.Getenv(EnvSocket); sock != "" {
		if ln, err = ListenUnix(sock); err != nil {
			return err
		}
		if os.Getenv(EnvLaunched) == "1" {
			// PayMesh launched this process and holds its stdin open: end-of-file means PayMesh is gone.
			go func() {
				_, _ = io.Copy(io.Discard, os.Stdin)
				stop()
			}()
		}
	} else {
		addr := os.Getenv("PAYMESH_PLUGIN_ADDR")
		if addr == "" {
			return fmt.Errorf("%s or PAYMESH_PLUGIN_ADDR must be set", EnvSocket)
		}
		cfg, err := ServerTLS(os.Getenv("PAYMESH_PLUGIN_TLS_CERT"), os.Getenv("PAYMESH_PLUGIN_TLS_KEY"), os.Getenv("PAYMESH_PLUGIN_TLS_CLIENT_CA"))
		if err != nil {
			return err
		}
		if ln, err = tls.Listen("tcp", addr, cfg); err != nil {
			return err
		}
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// ServerTLS is the TLS configuration of a sidecar plugin: TLS 1.3 and a client certificate
// signed by clientCA.
func ServerTLS(certFile, keyFile, clientCAFile string) (*tls.Config, error) {
	if certFile == "" || keyFile == "" || clientCAFile == "" {
		return nil, errors.New("a sidecar plugin needs a certificate, its key and the CA of PayMesh's client certificate")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	pool, err := certPool(clientCAFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientCAs: pool,
		ClientAuth: tls.RequireAndVerifyClientCert}, nil
}

func certPool(file string) (*x509.CertPool, error) {
	b, err := os.ReadFile(file) //nolint:gosec // G703: the plugin's own configuration names it
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("%s holds no PEM certificate", file)
	}
	return pool, nil
}

type server struct {
	p        sdk.Provider
	manifest sdk.Manifest
	yaml     string
	token    string
	log      *slog.Logger
	client   *http.Client
	methods  map[string]func(context.Context, []byte) ([]byte, error)
}

// Handler serves p over the plugin protocol. Use it to run a plugin in a server of your own.
func Handler(p sdk.Provider, o ServerOptions) (http.Handler, error) {
	m, err := sdk.ParseManifest(o.Manifest)
	if err != nil {
		return nil, err
	}
	if m.Code != p.Code() {
		return nil, fmt.Errorf("manifest code %q is not the adapter's code %q", m.Code, p.Code())
	}
	if len(o.Token) < 16 {
		return nil, fmt.Errorf("the plugin token (%s) must be set and at least 16 characters long", EnvToken)
	}
	log := o.Logger
	if log == nil {
		log = slog.New(slog.NewJSONHandler(os.Stderr, nil))
	}
	var hosts []string
	for _, hs := range m.EgressHosts {
		hosts = append(hosts, hs...)
	}
	s := &server{p: p, manifest: m, yaml: string(o.Manifest), token: o.Token, log: log,
		client: sdk.NewHTTPClient(sdk.HTTPClientOptions{AllowedHosts: hosts, Transport: o.Transport, UserAgent: "PayMesh-plugin/" + m.Code + "/" + m.Version})}
	s.methods = s.table()
	return s, nil
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get(HeaderAuthorization)
	if subtle.ConstantTimeCompare([]byte(auth), []byte("Bearer "+s.token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Header.Get(HeaderProtocol) != Protocol {
		http.Error(w, "protocol "+Protocol+" expected", http.StatusBadRequest)
		return
	}
	name, ok := strings.CutPrefix(r.URL.Path, PathPrefix)
	fn := s.methods[name]
	if !ok || fn == nil || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxBody+1))
	if err != nil || len(body) > MaxBody {
		http.Error(w, "request body unreadable or too large", http.StatusRequestEntityTooLarge)
		return
	}
	out, err := fn(r.Context(), body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

// table maps each method to its handler; an optional interface the adapter lacks answers
// ErrUnsupported without reaching the provider.
func (s *server) table() map[string]func(context.Context, []byte) ([]byte, error) {
	p := s.p
	t := map[string]func(context.Context, []byte) ([]byte, error){
		MethodGetInfo: func(context.Context, []byte) ([]byte, error) {
			return Marshal(Result[GetInfoResponse]{Result: GetInfoResponse{Manifest: s.yaml, Implements: Implemented(p)}})
		},
		MethodHealth: func(context.Context, []byte) ([]byte, error) { return Marshal(Result[Empty]{}) },
		MethodGetCapabilities: call(s, func(ctx context.Context, c sdk.Connection, _ Empty) (sdk.Capabilities, error) {
			return p.Capabilities(ctx, c)
		}),
		MethodValidateCredentials: call(s, func(ctx context.Context, c sdk.Connection, _ Empty) (Empty, error) {
			return Empty{}, p.ValidateCredentials(ctx, c)
		}),
		MethodCreatePayment: call(s, p.CreatePayment),
		MethodGetPayment:    call(s, p.GetPayment),
		MethodCreateRefund:  call(s, p.CreateRefund),
		MethodGetRefund:     call(s, p.GetRefund),
		MethodVerifyWebhook: call(s, p.VerifyWebhook),
		MethodParseWebhook: call(s, func(ctx context.Context, c sdk.Connection, v sdk.VerifiedWebhook) (Observations, error) {
			obs, err := p.ParseWebhook(ctx, c, v)
			return Observations{Observations: obs}, err
		}),
	}
	optional := func(name string, fn func(context.Context, []byte) ([]byte, error)) {
		t[name] = fn
	}
	unsupported := func(context.Context, []byte) ([]byte, error) {
		return Marshal(Result[Empty]{Error: &Error{Class: sdk.ErrUnsupported.String(), ReachedProvider: sdk.ReachNo,
			NotProcessed: true, Message: "not implemented by this plugin"}})
	}
	for _, m := range []string{MethodCapture, MethodVoid, MethodCancelPending, MethodCreateMandate, MethodGetMandate,
		MethodExecuteMandate, MethodRevokeMandate, MethodListSettlements, MethodListSettlementItems, MethodListTransactions,
		MethodGetDispute, MethodSubmitEvidence, MethodAcceptDispute, MethodListDisputes, MethodRemoveMethod, MethodProbe,
		MethodDefenseReasons, MethodFetchReport} {
		t[m] = unsupported
	}
	if x, ok := p.(sdk.Capturer); ok {
		optional(MethodCapture, call(s, x.Capture))
	}
	if x, ok := p.(sdk.Voider); ok {
		optional(MethodVoid, call(s, x.Void))
	}
	if x, ok := p.(sdk.Canceller); ok {
		optional(MethodCancelPending, call(s, x.CancelPending))
	}
	if x, ok := p.(sdk.MandateProvider); ok {
		optional(MethodCreateMandate, call(s, x.CreateMandate))
		optional(MethodGetMandate, call(s, x.GetMandate))
		optional(MethodExecuteMandate, call(s, x.ExecuteMandate))
		optional(MethodRevokeMandate, call(s, x.RevokeMandate))
	}
	if x, ok := p.(sdk.SettlementReporter); ok {
		optional(MethodListSettlements, call(s, x.ListSettlements))
		optional(MethodListSettlementItems, call(s, func(ctx context.Context, c sdk.Connection, r SettlementItemsRequest) (sdk.SettlementItemPage, error) {
			return x.ListSettlementItems(ctx, c, r.SettlementID, r.Cursor)
		}))
	}
	if x, ok := p.(sdk.TransactionLister); ok {
		optional(MethodListTransactions, call(s, x.ListTransactions))
	}
	if x, ok := p.(sdk.DisputeProvider); ok {
		optional(MethodGetDispute, call(s, x.GetDispute))
		optional(MethodSubmitEvidence, call(s, x.SubmitEvidence))
	}
	if x, ok := p.(sdk.DisputeAccepter); ok {
		optional(MethodAcceptDispute, call(s, x.AcceptDispute))
	}
	if x, ok := p.(sdk.DisputeLister); ok {
		optional(MethodListDisputes, call(s, x.ListDisputes))
	}
	if x, ok := p.(sdk.DefenseReasoner); ok {
		optional(MethodDefenseReasons, call(s, func(ctx context.Context, c sdk.Connection, r sdk.DisputeRef) (DefenseReasonsResponse, error) {
			reasons, err := x.DefenseReasons(ctx, c, r)
			return DefenseReasonsResponse{Reasons: reasons}, err
		}))
	}
	if x, ok := p.(sdk.ReportFetcher); ok {
		optional(MethodFetchReport, call(s, func(ctx context.Context, c sdk.Connection, r FetchReportRequest) (FetchReportResponse, error) {
			data, err := x.FetchReport(ctx, c, r.Name, r.Max)
			return FetchReportResponse{Data: data}, err
		}))
	}
	if x, ok := p.(sdk.MethodRemover); ok {
		optional(MethodRemoveMethod, call(s, func(ctx context.Context, c sdk.Connection, r sdk.SavedMethodRef) (Empty, error) {
			return Empty{}, x.RemoveMethod(ctx, c, r)
		}))
	}
	if x, ok := p.(sdk.HealthProber); ok {
		optional(MethodProbe, call(s, func(ctx context.Context, c sdk.Connection, _ Empty) (Empty, error) {
			return Empty{}, x.Probe(ctx, c)
		}))
	}
	return t
}

// Implemented lists the optional interfaces p implements.
func Implemented(p sdk.Provider) []string {
	var out []string
	checks := map[string]bool{}
	_, checks["Capturer"] = p.(sdk.Capturer)
	_, checks["Voider"] = p.(sdk.Voider)
	_, checks["Canceller"] = p.(sdk.Canceller)
	_, checks["MandateProvider"] = p.(sdk.MandateProvider)
	_, checks["SettlementReporter"] = p.(sdk.SettlementReporter)
	_, checks["TransactionLister"] = p.(sdk.TransactionLister)
	_, checks["DisputeProvider"] = p.(sdk.DisputeProvider)
	_, checks["DisputeAccepter"] = p.(sdk.DisputeAccepter)
	_, checks["DisputeLister"] = p.(sdk.DisputeLister)
	_, checks["DefenseReasoner"] = p.(sdk.DefenseReasoner)
	_, checks["ReportFetcher"] = p.(sdk.ReportFetcher)
	_, checks["MethodRemover"] = p.(sdk.MethodRemover)
	_, checks["HealthProber"] = p.(sdk.HealthProber)
	for _, name := range sdk.OptionalInterfaces {
		if checks[name] {
			out = append(out, name)
		}
	}
	return out
}

// call adapts one contract method to the wire: decode the call, rebuild the connection, run the
// adapter under the call's deadline and encode its answer. A panic in the adapter is an error
// that may have reached the provider, as a crash would be.
func call[Req, Res any](s *server, fn func(context.Context, sdk.Connection, Req) (Res, error)) func(context.Context, []byte) ([]byte, error) {
	return func(ctx context.Context, body []byte) (out []byte, err error) {
		var c Call[Req]
		if err := Unmarshal(body, &c); err != nil {
			return nil, err
		}
		if !c.Deadline.IsZero() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, c.Deadline)
			defer cancel()
		}
		conn := s.connection(c.Connection)
		defer func() {
			if r := recover(); r != nil {
				s.log.Error("adapter panicked", "panic", fmt.Sprint(r))
				out, err = Marshal(Result[Empty]{Error: &Error{Class: sdk.ErrProtocol.String(), ReachedProvider: sdk.ReachMaybe,
					Message: "the adapter panicked"}})
			}
		}()
		res, aerr := fn(ctx, conn, c.Request)
		if aerr != nil {
			return Marshal(Result[Empty]{Error: ToWire(aerr)})
		}
		if out, err := Marshal(Result[Res]{Result: res}); err == nil {
			return out, nil
		}
		// The adapter ran: never answer 400 (which says "not processed") from here on.
		return Marshal(Result[Empty]{Error: &Error{Class: sdk.ErrProtocol.String(), ReachedProvider: sdk.ReachMaybe,
			Message: "the adapter's answer could not be encoded"}})
	}
}

func (s *server) connection(cc ConnectionContext) sdk.Connection {
	settings := cc.Settings
	if settings == nil {
		settings = map[string]string{}
	}
	return sdk.Connection{ID: cc.ID, TenantID: cc.TenantID, Environment: cc.Environment, Settings: settings, NotifyURL: cc.NotifyURL,
		Credentials: sdk.StaticCredentials(cc.Credentials), HTTPClient: s.client, Clock: offsetClock{at: cc.Now, start: time.Now()},
		Logger: s.log.With("connection_id", cc.ID, "provider", s.manifest.Code)}
}

// offsetClock runs from PayMesh's time for the connection when the call was made.
type offsetClock struct {
	at, start time.Time
}

func (c offsetClock) Now() time.Time {
	if c.at.IsZero() {
		return time.Now()
	}
	return c.at.Add(time.Since(c.start))
}
