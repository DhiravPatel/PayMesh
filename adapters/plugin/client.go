package adapterplugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Endpoint says how to reach a plugin: a Unix socket, or an HTTPS address with mutual TLS.
type Endpoint struct {
	Socket  string
	Address string      // host:port
	TLS     *tls.Config // client certificate and the plugin's CA; required with Address
	Token   string
}

// DefaultCallTimeout bounds a call whose context has no deadline.
const DefaultCallTimeout = 2 * time.Minute

// Client is the core's side of a plugin: an sdk.Provider (and every optional interface, with
// sdk.Dynamic saying which the plugin really implements) whose calls go to the plugin.
type Client struct {
	ep           Endpoint
	base         string
	http         *http.Client
	manifest     sdk.Manifest
	manifestYAML string
	implements   map[string]bool

	// Gate, when set, is asked before every call; an error fails the call at once as not sent
	// (the host's plugin is down or restarting).
	Gate func() error
}

// Dial connects to a plugin and performs the handshake: GetInfo, a valid manifest of a contract
// this core supports, and known optional interfaces.
func Dial(ctx context.Context, ep Endpoint) (*Client, error) {
	c := &Client{ep: ep}
	switch {
	case ep.Socket != "":
		c.base = "http://plugin"
		c.http = &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", ep.Socket)
			},
			MaxIdleConnsPerHost: 64, IdleConnTimeout: 90 * time.Second,
		}}
	case ep.Address != "" && ep.TLS != nil:
		c.base = "https://" + ep.Address
		c.http = &http.Client{Transport: &http.Transport{TLSClientConfig: ep.TLS, MaxIdleConnsPerHost: 64, IdleConnTimeout: 90 * time.Second,
			ForceAttemptHTTP2: false}}
	default:
		return nil, errors.New("a plugin endpoint needs a socket, or an address with TLS")
	}
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	info, err := c.GetInfo(ctx)
	if err != nil {
		return nil, fmt.Errorf("plugin handshake: %w", err)
	}
	m, err := sdk.ParseManifest([]byte(info.Manifest))
	if err != nil {
		return nil, fmt.Errorf("plugin handshake: %w", err)
	}
	c.manifest, c.manifestYAML = m, info.Manifest
	c.implements = map[string]bool{}
	for _, name := range info.Implements {
		if !slices.Contains(sdk.OptionalInterfaces, name) {
			return nil, fmt.Errorf("plugin handshake: %s implements %q, which is not an optional interface of contract %s", m.Code, name, sdk.ContractVersion)
		}
		c.implements[name] = true
	}
	return c, nil
}

// GetInfo asks for the plugin's manifest and interfaces.
func (c *Client) GetInfo(ctx context.Context) (GetInfoResponse, error) {
	var r Result[GetInfoResponse]
	if err := c.post(ctx, MethodGetInfo, Empty{}, &r); err != nil {
		return GetInfoResponse{}, err
	}
	if r.Error != nil {
		return GetInfoResponse{}, FromWire(r.Error)
	}
	return r.Result, nil
}

// Health asks whether the plugin answers.
func (c *Client) Health(ctx context.Context) error {
	var r Result[Empty]
	if err := c.post(ctx, MethodHealth, Empty{}, &r); err != nil {
		return err
	}
	return FromWire(r.Error)
}

// CloseIdleConnections drops pooled connections (they went to a plugin process that ended).
func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

// ManifestSHA256 is the hex SHA-256 of the manifest the plugin sent, for pinning.
func (c *Client) ManifestSHA256() string { return ManifestHash(c.manifestYAML) }

// ManifestHash is the hex SHA-256 of a manifest's text.
func ManifestHash(yaml string) string {
	sum := sha256.Sum256([]byte(yaml))
	return hex.EncodeToString(sum[:])
}

// ImplementsList lists the optional interfaces in contract order.
func (c *Client) ImplementsList() []string {
	var out []string
	for _, name := range sdk.OptionalInterfaces {
		if c.implements[name] {
			out = append(out, name)
		}
	}
	return out
}

// post sends one request. Every failure is an *sdk.AdapterError whose reach says whether the
// plugin may have acted on it: a plugin that crashes after the request was written is a timeout
// that may have reached the provider (05 §5.6).
func (c *Client) post(ctx context.Context, method string, body any, out any) error {
	b, err := Marshal(body)
	if err != nil {
		return &sdk.AdapterError{Class: sdk.ErrProtocol, ReachedProvider: sdk.ReachNo, Err: err}
	}
	if _, has := ctx.Deadline(); !has {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultCallTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+PathPrefix+method, bytes.NewReader(b))
	if err != nil {
		return &sdk.AdapterError{Class: sdk.ErrProtocol, ReachedProvider: sdk.ReachNo, Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderProtocol, Protocol)
	req.Header.Set(HeaderAuthorization, "Bearer "+c.ep.Token)
	resp, err := sdk.Do(ctx, c.http, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() // ReadBody closes it too
	data, err := sdk.ReadBody(resp, MaxBody)
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge:
		// Refused before the adapter ran.
		return &sdk.AdapterError{Class: sdk.ErrProtocol, ReachedProvider: sdk.ReachNo, NotProcessed: true,
			Err: fmt.Errorf("plugin refused %s with HTTP %d: %s", method, resp.StatusCode, firstLine(data))}
	default:
		return &sdk.AdapterError{Class: sdk.ErrProtocol, ReachedProvider: sdk.ReachMaybe,
			Err: fmt.Errorf("plugin answered %s with HTTP %d: %s", method, resp.StatusCode, firstLine(data))}
	}
	if err := Unmarshal(data, out); err != nil {
		return &sdk.AdapterError{Class: sdk.ErrProtocol, ReachedProvider: sdk.ReachMaybe, Err: err}
	}
	return nil
}

func firstLine(b []byte) string {
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		b = b[:i]
	}
	if len(b) > 200 {
		b = b[:200]
	}
	return string(b)
}

// invoke calls a contract method for a connection.
func invoke[Req, Res any](ctx context.Context, c *Client, method string, conn sdk.Connection, req Req) (Res, error) {
	var zero Res
	if c.Gate != nil {
		if err := c.Gate(); err != nil {
			return zero, &sdk.AdapterError{Class: sdk.ErrConnect, ReachedProvider: sdk.ReachNo, Err: err}
		}
	}
	if _, has := ctx.Deadline(); !has { // the plugin is always told when PayMesh stops waiting
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultCallTimeout)
		defer cancel()
	}
	cc, err := c.context(ctx, conn)
	if err != nil {
		return zero, err
	}
	call := Call[Req]{Connection: cc, Request: req}
	call.Deadline, _ = ctx.Deadline()
	var r Result[Res]
	if err := c.post(ctx, method, call, &r); err != nil {
		return zero, err
	}
	if r.Error != nil {
		return zero, FromWire(r.Error)
	}
	return r.Result, nil
}

// context builds the connection context, with the credentials the manifest declares decrypted
// for this call only. A credential the connection does not have is left out; the plugin reports
// it as the adapter would.
func (c *Client) context(ctx context.Context, conn sdk.Connection) (ConnectionContext, error) {
	cc := ConnectionContext{ID: conn.ID, TenantID: conn.TenantID, Environment: conn.Environment, Settings: conn.Settings,
		NotifyURL: conn.NotifyURL, Now: conn.Now()}
	if conn.Credentials == nil {
		return cc, nil
	}
	for _, f := range c.manifest.Credentials {
		s, err := conn.Credentials.Get(ctx, f.Name)
		if err != nil {
			if ctx.Err() != nil {
				return cc, sdk.ClassifyTransportError(ctx.Err(), false)
			}
			continue
		}
		if cc.Credentials == nil {
			cc.Credentials = map[string]string{}
		}
		cc.Credentials[f.Name] = s.Reveal()
		s.Close()
	}
	return cc, nil
}

// ---- sdk.Provider ----

var (
	_ sdk.Provider           = (*Client)(nil)
	_ sdk.ManifestProvider   = (*Client)(nil)
	_ sdk.Dynamic            = (*Client)(nil)
	_ sdk.Capturer           = (*Client)(nil)
	_ sdk.Voider             = (*Client)(nil)
	_ sdk.Canceller          = (*Client)(nil)
	_ sdk.MandateProvider    = (*Client)(nil)
	_ sdk.SettlementReporter = (*Client)(nil)
	_ sdk.TransactionLister  = (*Client)(nil)
	_ sdk.DisputeProvider    = (*Client)(nil)
	_ sdk.DisputeAccepter    = (*Client)(nil)
	_ sdk.DisputeLister      = (*Client)(nil)
	_ sdk.DefenseReasoner    = (*Client)(nil)
	_ sdk.ReportFetcher      = (*Client)(nil)
	_ sdk.MethodRemover      = (*Client)(nil)
	_ sdk.HealthProber       = (*Client)(nil)
)

// Code returns the manifest's code.
func (c *Client) Code() string { return c.manifest.Code }

// Info returns the manifest's adapter information.
func (c *Client) Info() sdk.AdapterInfo { return c.manifest.Info() }

// Manifest returns the plugin's manifest.
func (c *Client) Manifest() sdk.Manifest { return c.manifest }

// Implements reports whether the plugin implements an optional interface (sdk.Dynamic).
func (c *Client) Implements(iface string) bool { return c.implements[iface] }

// Capabilities implements sdk.Provider.
func (c *Client) Capabilities(ctx context.Context, conn sdk.Connection) (sdk.Capabilities, error) {
	return invoke[Empty, sdk.Capabilities](ctx, c, MethodGetCapabilities, conn, Empty{})
}

// ValidateCredentials implements sdk.Provider.
func (c *Client) ValidateCredentials(ctx context.Context, conn sdk.Connection) error {
	_, err := invoke[Empty, Empty](ctx, c, MethodValidateCredentials, conn, Empty{})
	return err
}

// CreatePayment implements sdk.Provider.
func (c *Client) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	return invoke[sdk.CreatePaymentRequest, sdk.PaymentObservation](ctx, c, MethodCreatePayment, conn, req)
}

// GetPayment implements sdk.Provider.
func (c *Client) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return invoke[sdk.PaymentRef, sdk.PaymentObservation](ctx, c, MethodGetPayment, conn, ref)
}

// CreateRefund implements sdk.Provider.
func (c *Client) CreateRefund(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	return invoke[sdk.CreateRefundRequest, sdk.RefundObservation](ctx, c, MethodCreateRefund, conn, req)
}

// GetRefund implements sdk.Provider.
func (c *Client) GetRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	return invoke[sdk.RefundRef, sdk.RefundObservation](ctx, c, MethodGetRefund, conn, ref)
}

// VerifyWebhook implements sdk.Provider.
func (c *Client) VerifyWebhook(ctx context.Context, conn sdk.Connection, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	return invoke[sdk.WebhookInput, sdk.VerifiedWebhook](ctx, c, MethodVerifyWebhook, conn, in)
}

// ParseWebhook implements sdk.Provider.
func (c *Client) ParseWebhook(ctx context.Context, conn sdk.Connection, v sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	r, err := invoke[sdk.VerifiedWebhook, Observations](ctx, c, MethodParseWebhook, conn, v)
	return r.Observations, err
}

// Capture implements sdk.Capturer.
func (c *Client) Capture(ctx context.Context, conn sdk.Connection, req sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	return invoke[sdk.CaptureRequest, sdk.PaymentObservation](ctx, c, MethodCapture, conn, req)
}

// Void implements sdk.Voider.
func (c *Client) Void(ctx context.Context, conn sdk.Connection, req sdk.VoidRequest) (sdk.PaymentObservation, error) {
	return invoke[sdk.VoidRequest, sdk.PaymentObservation](ctx, c, MethodVoid, conn, req)
}

// CancelPending implements sdk.Canceller.
func (c *Client) CancelPending(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return invoke[sdk.PaymentRef, sdk.PaymentObservation](ctx, c, MethodCancelPending, conn, ref)
}

// CreateMandate implements sdk.MandateProvider.
func (c *Client) CreateMandate(ctx context.Context, conn sdk.Connection, req sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	return invoke[sdk.CreateMandateRequest, sdk.MandateObservation](ctx, c, MethodCreateMandate, conn, req)
}

// GetMandate implements sdk.MandateProvider.
func (c *Client) GetMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	return invoke[sdk.MandateRef, sdk.MandateObservation](ctx, c, MethodGetMandate, conn, ref)
}

// ExecuteMandate implements sdk.MandateProvider.
func (c *Client) ExecuteMandate(ctx context.Context, conn sdk.Connection, req sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	return invoke[sdk.ExecuteMandateRequest, sdk.PaymentObservation](ctx, c, MethodExecuteMandate, conn, req)
}

// RevokeMandate implements sdk.MandateProvider.
func (c *Client) RevokeMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	return invoke[sdk.MandateRef, sdk.MandateObservation](ctx, c, MethodRevokeMandate, conn, ref)
}

// ListSettlements implements sdk.SettlementReporter.
func (c *Client) ListSettlements(ctx context.Context, conn sdk.Connection, q sdk.SettlementQuery) (sdk.SettlementPage, error) {
	return invoke[sdk.SettlementQuery, sdk.SettlementPage](ctx, c, MethodListSettlements, conn, q)
}

// ListSettlementItems implements sdk.SettlementReporter.
func (c *Client) ListSettlementItems(ctx context.Context, conn sdk.Connection, settlementID, cursor string) (sdk.SettlementItemPage, error) {
	return invoke[SettlementItemsRequest, sdk.SettlementItemPage](ctx, c, MethodListSettlementItems, conn,
		SettlementItemsRequest{SettlementID: settlementID, Cursor: cursor})
}

// ListTransactions implements sdk.TransactionLister.
func (c *Client) ListTransactions(ctx context.Context, conn sdk.Connection, q sdk.TxnQuery) (sdk.TxnPage, error) {
	return invoke[sdk.TxnQuery, sdk.TxnPage](ctx, c, MethodListTransactions, conn, q)
}

// GetDispute implements sdk.DisputeProvider.
func (c *Client) GetDispute(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	return invoke[sdk.DisputeRef, sdk.DisputeObservation](ctx, c, MethodGetDispute, conn, ref)
}

// SubmitEvidence implements sdk.DisputeProvider.
func (c *Client) SubmitEvidence(ctx context.Context, conn sdk.Connection, req sdk.EvidenceRequest) (sdk.DisputeObservation, error) {
	return invoke[sdk.EvidenceRequest, sdk.DisputeObservation](ctx, c, MethodSubmitEvidence, conn, req)
}

// AcceptDispute implements sdk.DisputeAccepter.
func (c *Client) AcceptDispute(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	return invoke[sdk.DisputeRef, sdk.DisputeObservation](ctx, c, MethodAcceptDispute, conn, ref)
}

// ListDisputes implements sdk.DisputeLister.
func (c *Client) ListDisputes(ctx context.Context, conn sdk.Connection, q sdk.DisputeQuery) (sdk.DisputePage, error) {
	return invoke[sdk.DisputeQuery, sdk.DisputePage](ctx, c, MethodListDisputes, conn, q)
}

// DefenseReasons implements sdk.DefenseReasoner.
func (c *Client) DefenseReasons(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) ([]sdk.DefenseReason, error) {
	r, err := invoke[sdk.DisputeRef, DefenseReasonsResponse](ctx, c, MethodDefenseReasons, conn, ref)
	return r.Reasons, err
}

// FetchReport implements sdk.ReportFetcher. The answer is bounded by the protocol's MaxBody as well.
func (c *Client) FetchReport(ctx context.Context, conn sdk.Connection, name string, limit int64) ([]byte, error) {
	r, err := invoke[FetchReportRequest, FetchReportResponse](ctx, c, MethodFetchReport, conn, FetchReportRequest{Name: name, Max: limit})
	if err == nil && int64(len(r.Data)) > limit {
		return nil, &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, NotProcessed: true,
			Err: fmt.Errorf("plugin %s: report larger than %d bytes", c.manifest.Code, limit)}
	}
	return r.Data, err
}

// RemoveMethod implements sdk.MethodRemover.
func (c *Client) RemoveMethod(ctx context.Context, conn sdk.Connection, ref sdk.SavedMethodRef) error {
	_, err := invoke[sdk.SavedMethodRef, Empty](ctx, c, MethodRemoveMethod, conn, ref)
	return err
}

// Probe implements sdk.HealthProber.
func (c *Client) Probe(ctx context.Context, conn sdk.Connection) error {
	_, err := invoke[Empty, Empty](ctx, c, MethodProbe, conn, Empty{})
	return err
}
