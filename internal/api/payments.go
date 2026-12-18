package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/payments"
)

var paymentsExpandNone = payments.Expand{}

func (s *Server) paymentRoutes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/payments", s.createPayment)
	httpx.Route(m, "GET /v1/payments", s.listPayments)
	httpx.Route(m, "GET /v1/payments/{id}", s.getPayment)
	httpx.Route(m, "POST /v1/payments/{id}/confirm", s.confirmPayment)
	httpx.Route(m, "POST /v1/payments/{id}/capture", s.capturePayment)
	httpx.Route(m, "POST /v1/payments/{id}/cancel", s.cancelPayment)
	httpx.Route(m, "POST /v1/payments/{id}/sync", s.syncPayment)
	httpx.Route(m, "POST /v1/payments/{id}/review", s.reviewPayment)
	httpx.Route(m, "POST /v1/payments/{id}/refunds", s.createPaymentRefund)
	httpx.Route(m, "GET /v1/payments/{id}/timeline", s.paymentTimeline)
}

// methodInput accepts the payment_method shorthand ("upi") or the object (04 §4.3.2). The
// object is decoded strictly: unknown fields are rejected like everywhere else.
type methodInput struct{ m *sdk.PaymentMethod }

// UnmarshalJSON implements json.Unmarshaler.
func (mi *methodInput) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case bytes.Equal(b, []byte("null")):
		mi.m = nil
		return nil
	case len(b) > 0 && b[0] == '"':
		var t string
		if err := json.Unmarshal(b, &t); err != nil {
			return apierr.Invalid("payment_method", "payment_method must be a method type or an object")
		}
		mi.m = &sdk.PaymentMethod{Type: sdk.MethodType(t)}
		return nil
	case len(b) > 0 && b[0] == '{':
		var pm sdk.PaymentMethod
		if err := httpx.DecodeBytes(b, &pm); err != nil {
			if ae, ok := apierr.As(err); ok && ae.Param != "" && !strings.HasPrefix(ae.Param, "payment_method") {
				c := *ae
				c.Param = "payment_method." + ae.Param
				return &c
			}
			return err
		}
		mi.m = &pm
		return nil
	}
	return apierr.Invalid("payment_method", "payment_method must be a method type or an object")
}

func (mi *methodInput) method() *sdk.PaymentMethod {
	if mi == nil {
		return nil
	}
	return mi.m
}

// amountInput is an amount in minor units. Anything but an integer literal (a fraction,
// an exponent, a string, an out-of-range number) is amount_invalid (04 §4.3.1, TST-PAY-003),
// not a generic type error.
type amountInput int64

// UnmarshalJSON implements json.Unmarshaler.
func (a *amountInput) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	if len(b) == 0 || bytes.ContainsAny(b, `.eE"`) {
		return apierr.Param("amount_invalid", "amount", "amount must be a positive integer in minor units")
	}
	n, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return apierr.Param("amount_invalid", "amount", "amount must be a positive integer in minor units")
	}
	*a = amountInput(n)
	return nil
}

type createPaymentRequest struct {
	Amount              amountInput               `json:"amount"`
	Currency            string                    `json:"currency"`
	OrderID             string                    `json:"order_id"`
	PaymentMethod       *methodInput              `json:"payment_method"`
	CaptureMethod       string                    `json:"capture_method"`
	Customer            *payments.CustomerParams  `json:"customer"`
	Description         string                    `json:"description"`
	ReturnURL           string                    `json:"return_url"`
	CancelURL           string                    `json:"cancel_url"`
	Confirm             *bool                     `json:"confirm"`
	Routing             *payments.RoutingOverride `json:"routing"`
	ExpiresIn           *int                      `json:"expires_in"`
	StatementDescriptor string                    `json:"statement_descriptor"`
	BillingAddress      *payments.Address         `json:"billing_address"`
	ShippingAddress     *payments.Address         `json:"shipping_address"`
	BrowserInfo         *sdk.BrowserInfo          `json:"browser_info"`
	Mandate             *payments.MandateParams   `json:"mandate"`
	SetupFutureUsage    string                    `json:"setup_future_usage"`
	OffSession          bool                      `json:"off_session"`
	Channel             string                    `json:"channel"`
	Metadata            map[string]string         `json:"metadata"`
	Transfers           []payments.PlanItem       `json:"transfers"`
}

// scenario reads the sandbox scenario header (test environment only, 12 §12.2.2).
func scenario(r *http.Request, p *auth.Principal) (string, error) {
	v := strings.TrimSpace(r.Header.Get(HeaderSandboxScenario))
	if v == "" {
		return "", nil
	}
	if p.Environment != "test" {
		return "", apierr.Param("invalid_request", HeaderSandboxScenario, "%s is only accepted in the test environment", HeaderSandboxScenario)
	}
	if len(v) > 200 {
		return "", apierr.Param("invalid_request", HeaderSandboxScenario, "%s must be at most 200 characters", HeaderSandboxScenario)
	}
	return v, nil
}

func (s *Server) createPayment(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsWrite); err != nil {
		return err
	}
	p, err := requireMerchant(r)
	if err != nil {
		return err
	}
	var req createPaymentRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	sc, err := scenario(r, p)
	if err != nil {
		return err
	}
	switch req.CaptureMethod {
	case "", "automatic", "manual":
	default:
		return apierr.Invalid("capture_method", "capture_method must be automatic or manual")
	}
	switch req.SetupFutureUsage {
	case "", "on_session", "off_session":
	default:
		return apierr.Invalid("setup_future_usage", "setup_future_usage must be on_session or off_session")
	}
	switch req.Channel {
	case "":
		req.Channel = "api"
	case "web", "app", "pos", "api":
	default:
		return apierr.Invalid("channel", "channel must be web, app, pos or api")
	}
	cp := payments.CreateParams{Amount: int64(req.Amount), Currency: req.Currency, OrderID: req.OrderID, Method: req.PaymentMethod.method(),
		CaptureMethod: sdk.CaptureMethod(req.CaptureMethod), Customer: req.Customer, Description: req.Description,
		ReturnURL: req.ReturnURL, CancelURL: req.CancelURL, Confirm: req.Confirm == nil || *req.Confirm, Routing: req.Routing,
		StatementDescriptor: req.StatementDescriptor, Billing: req.BillingAddress, Shipping: req.ShippingAddress,
		BrowserInfo: req.BrowserInfo, Mandate: req.Mandate, SetupFutureUsage: req.SetupFutureUsage, OffSession: req.OffSession, Metadata: req.Metadata,
		IdempotencyKey: IdempotencyKey(r.Context()), Scenario: sc, ActorID: p.ActorID(), Channel: req.Channel,
		TransferPlan: req.Transfers}
	if cp.CaptureMethod == "" {
		cp.CaptureMethod = sdk.CaptureAutomatic
	}
	if req.ExpiresIn != nil {
		if *req.ExpiresIn < 60 || *req.ExpiresIn > 86400 {
			return apierr.Invalid("expires_in", "expires_in must be between 60 and 86400 seconds")
		}
		cp.ExpiresIn = *req.ExpiresIn
	}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		cp.ClientIP = ip.String()
	}
	obj, err := s.cfg.Payments.Create(r.Context(), httpx.Scope(r), cp)
	if err != nil {
		return err
	}
	if cp.Confirm && obj.Status == "failed" && s.declineAsError(r, p) {
		// Tenant setting decline_as_error (04 §4.3.1): a declined confirm=true create answers
		// 402. The payment exists; its id is in the details.
		code := "payment_declined"
		if obj.FailureCode == string(sdk.FailRiskBlocked) {
			code = "risk_blocked"
		}
		msg := obj.FailureMessage
		if msg == "" {
			msg = "the payment was declined"
		}
		return apierr.New(code, "%s", msg).WithDetails(map[string]any{"payment_id": obj.ID, "failure_code": obj.FailureCode})
	}
	httpx.Created(w, obj)
	return nil
}

func (s *Server) declineAsError(r *http.Request, p *auth.Principal) bool {
	if s.cfg.Tenants == nil {
		return false
	}
	t, err := s.cfg.Tenants.Get(r.Context(), p.TenantID)
	return err == nil && t.Settings.DeclineAsError
}

func expandOf(r *http.Request) payments.Expand {
	ex := httpx.Expand(r)
	return payments.Expand{Attempts: ex["attempts"], Refunds: ex["refunds"]}
}

func (s *Server) getPayment(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "pay_")
	if err != nil {
		return err
	}
	o, err := s.cfg.Payments.Get(r.Context(), httpx.Scope(r), id, expandOf(r))
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

func (s *Server) listPayments(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	f := payments.Filter{Status: queryList(r, "status"), OrderID: q.Get("order_id"), CustomerID: q.Get("customer_id"),
		MandateID: q.Get("mandate_id"), PaymentLinkID: q.Get("payment_link_id"), QRCodeID: q.Get("qr_code_id"), VirtualAccountID: q.Get("virtual_account_id"), Provider: q.Get("provider"), ConnectionID: q.Get("connection_id"),
		MethodType: q.Get("payment_method_type"), Currency: q.Get("currency"), Query: q.Get("q"),
		Limit: pg.Limit, StartingAfter: pg.StartingAfter, EndingBefore: q.Get("ending_before")}
	if f.CreatedGTE, f.CreatedLT, err = createdRange(r); err != nil {
		return err
	}
	if f.AmountGTE, err = httpx.Int64(r, "amount[gte]"); err != nil {
		return err
	}
	if f.AmountLTE, err = httpx.Int64(r, "amount[lte]"); err != nil {
		return err
	}
	if f.OutcomeUncertain, err = httpx.Bool(r, "outcome_uncertain"); err != nil {
		return err
	}
	list, more, err := s.cfg.Payments.List(r.Context(), httpx.Scope(r), f)
	if err != nil {
		return err
	}
	if ex := expandOf(r); ex.Attempts || ex.Refunds {
		// Expansion on lists re-reads each payment (at most 100) with its relations.
		for i := range list {
			o, err := s.cfg.Payments.Get(r.Context(), httpx.Scope(r), list[i].ID, ex)
			if err != nil {
				return err
			}
			list[i] = *o
		}
	}
	if list == nil {
		list = []payments.Object{}
	}
	next := ""
	if len(list) > 0 {
		next = list[len(list)-1].ID
	}
	httpx.List(w, list, more, next)
	return nil
}

type confirmRequest struct {
	PaymentMethod *methodInput     `json:"payment_method"`
	ReturnURL     string           `json:"return_url"`
	BrowserInfo   *sdk.BrowserInfo `json:"browser_info"`
}

func (s *Server) confirmPayment(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsWrite); err != nil {
		return err
	}
	p, err := requireMerchant(r)
	if err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "pay_")
	if err != nil {
		return err
	}
	var req confirmRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	sc, err := scenario(r, p)
	if err != nil {
		return err
	}
	cp := payments.ConfirmParams{Method: req.PaymentMethod.method(), ReturnURL: req.ReturnURL, BrowserInfo: req.BrowserInfo, Scenario: sc}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		cp.ClientIP = ip.String()
	}
	o, err := s.cfg.Payments.Confirm(r.Context(), httpx.Scope(r), id, cp)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

type captureRequest struct {
	Amount *int64 `json:"amount"`
	// Final releases the uncaptured remainder (default true). Send false to keep the rest
	// capturable on connections with the capture.multiple capability.
	Final *bool `json:"final"`
}

func (s *Server) capturePayment(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsWrite); err != nil {
		return err
	}
	if _, err := requireMerchant(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "pay_")
	if err != nil {
		return err
	}
	var req captureRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Amount != nil && *req.Amount <= 0 {
		return apierr.Param("amount_invalid", "amount", "amount must be a positive integer in minor units")
	}
	o, err := s.cfg.Payments.Capture(r.Context(), httpx.Scope(r), id, req.Amount, req.Final == nil || *req.Final)
	if err != nil {
		return err
	}
	details := map[string]any{"status": o.Status}
	if req.Amount != nil {
		details["amount"] = *req.Amount
	}
	s.audit(r, "payment.capture_requested", "payment", id, details)
	httpx.OK(w, o)
	return nil
}

type cancelRequest struct {
	Reason string `json:"reason"`
}

func (s *Server) cancelPayment(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsWrite); err != nil {
		return err
	}
	if _, err := requireMerchant(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "pay_")
	if err != nil {
		return err
	}
	var req cancelRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	switch req.Reason {
	case "", "requested_by_customer", "duplicate", "fraudulent", "abandoned":
	default:
		return apierr.Invalid("reason", "reason must be requested_by_customer, duplicate, fraudulent or abandoned")
	}
	o, err := s.cfg.Payments.Cancel(r.Context(), httpx.Scope(r), id, req.Reason)
	if err != nil {
		return err
	}
	s.audit(r, "payment.cancel_requested", "payment", id, map[string]any{"reason": req.Reason, "status": o.Status})
	httpx.OK(w, o)
	return nil
}

func (s *Server) syncPayment(w http.ResponseWriter, r *http.Request) error {
	if err := requireAny(r, auth.ScopePaymentsWrite, auth.ScopePaymentsRead); err != nil {
		return err
	}
	if _, err := requireMerchant(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "pay_")
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	o, err := s.cfg.Payments.Sync(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

type reviewRequest struct {
	Decision string `json:"decision"`
}

func (s *Server) reviewPayment(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsWrite); err != nil {
		return err
	}
	if _, err := requireMerchant(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "pay_")
	if err != nil {
		return err
	}
	var req reviewRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Decision != "approve" && req.Decision != "reject" {
		return apierr.Invalid("decision", "decision must be approve or reject")
	}
	o, err := s.cfg.Payments.Review(r.Context(), httpx.Scope(r), id, req.Decision)
	if err != nil {
		return err
	}
	s.audit(r, "payment.review_"+req.Decision, "payment", id, map[string]any{"status": o.Status})
	httpx.OK(w, o)
	return nil
}
