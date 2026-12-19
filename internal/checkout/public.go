package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// PublicPayment is the browser-safe view of a session's payment.
type PublicPayment struct {
	ID               string          `json:"id"`
	Status           string          `json:"status"`
	NextAction       *sdk.NextAction `json:"next_action,omitempty"`
	FailureCode      string          `json:"failure_code,omitempty"`
	OutcomeUncertain bool            `json:"outcome_uncertain"`
}

// PublicSession is checkout_session_public (IMPLEMENTATION_NOTES §6): no metadata, no customer
// data, no merchant-only fields.
type PublicSession struct {
	ID              string           `json:"id"`
	Object          string           `json:"object"`
	Status          string           `json:"status"`
	Amount          int64            `json:"amount"`
	Currency        string           `json:"currency"`
	OrderID         string           `json:"order_id"`
	AllowedMethods  []string         `json:"allowed_methods"`
	MethodOrder     []string         `json:"method_order"`
	ReturnURL       string           `json:"return_url,omitempty"`
	UI              UI               `json:"ui"`
	ExpiresAt       stamp.Time       `json:"expires_at"`
	Livemode        bool             `json:"livemode"`
	EligibleMethods []EligibleMethod `json:"eligible_methods"`
	Payment         *PublicPayment   `json:"payment,omitempty"`
}

func publicPayment(p *payments.Object) *PublicPayment {
	if p == nil {
		return nil
	}
	pp := &PublicPayment{ID: p.ID, Status: p.Status, FailureCode: p.FailureCode, OutcomeUncertain: p.OutcomeUncertain}
	if p.Status == string(sm.PaymentRequiresCustomerAction) {
		pp.NextAction = p.NextAction
	}
	return pp
}

// sessionState is a session with its current payment (merchant view) as read for rendering.
type sessionState struct {
	cs       *session
	payment  *payments.Object
	eligible []EligibleMethod
	// linkClosed: the session came from a payment link that no longer takes payments
	// (completed, deactivated or expired) or a payment page that is closed, or the subscription charge it pays is not open any more.
	// No new payment may start in it.
	linkClosed bool
	// unpinned: the recipients' connection of the split plan cannot take this payment of a subscription
	// charge, so any connection may; the plan then fails.
	unpinned bool
}

// loadState reads a session, its current payment and (while open) its eligible methods.
func (s *Service) loadState(ctx context.Context, sc db.Scope, id string) (*sessionState, error) {
	st := &sessionState{}
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		if st.cs, err = loadSession(ctx, tx, sc, id, false); err != nil {
			return err
		}
		if st.cs.PaymentLinkID != "" && st.cs.Status == StatusOpen {
			st.linkClosed, err = linkClosed(ctx, tx, st.cs, s.now())
		}
		if err == nil && st.cs.PaymentPageID != "" && st.cs.Status == StatusOpen {
			st.linkClosed, err = pageClosed(ctx, tx, st.cs, s.now())
		}
		if st.cs.ChargeID != "" && st.cs.Status == StatusOpen && s.Charges != nil {
			var open bool
			open, err = s.Charges.ChargeOpen(ctx, tx, sc, st.cs.ChargeID)
			st.linkClosed = !open
		}
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("checkout_session", id)
	}
	if err != nil {
		return nil, err
	}
	if st.cs.PaymentID != "" {
		if st.payment, err = s.engine.Get(ctx, sc, st.cs.PaymentID, payments.Expand{}); err != nil {
			return nil, err
		}
	}
	st.eligible = []EligibleMethod{}
	if st.cs.Status == StatusOpen && !st.cs.expiredAt(s.now()) && !st.linkClosed {
		q := eligQuery{Amount: st.cs.Amount, Currency: st.cs.Currency, ConnectionID: st.cs.ConnectionID}
		if len(st.cs.TransferPlan) > 0 && s.engine.Plans != nil {
			// A split payment is captured at its recipients' connection only: offer what that one takes.
			if q.Pinned, err = s.engine.Plans.CheckPlan(ctx, sc, st.cs.TransferPlan, payments.PlanCheck{Lenient: true}); err != nil {
				return nil, err
			}
		}
		all, err := s.eligibleMethods(ctx, sc, q)
		if err != nil {
			return nil, err
		}
		st.eligible = filterAllowed(all, st.cs.AllowedMethods, st.cs.MethodOrder)
		if q.Pinned != "" && len(st.eligible) == 0 && st.cs.ChargeID != "" {
			// The customer owes this payment, and its link is the way to pay when the mandate's provider cannot
			// debit: the split must not take that away.
			q.Pinned, st.unpinned = "", true
			if all, err = s.eligibleMethods(ctx, sc, q); err != nil {
				return nil, err
			}
			st.eligible = filterAllowed(all, st.cs.AllowedMethods, st.cs.MethodOrder)
		}
	}
	return st, nil
}

func (st *sessionState) public() *PublicSession {
	cs := st.cs
	ps := &PublicSession{ID: cs.ID, Object: "checkout_session_public", Status: cs.Status, Amount: cs.Amount, Currency: cs.Currency,
		OrderID: cs.OrderID, AllowedMethods: cs.AllowedMethods, MethodOrder: cs.MethodOrder, ReturnURL: cs.ReturnURL, UI: cs.UI,
		ExpiresAt: stamp.At(ms(cs.ExpiresAt)), Livemode: cs.Environment == "live", EligibleMethods: st.eligible, Payment: publicPayment(st.payment)}
	if ps.UI.Mode == "" {
		ps.UI.Mode = "hosted"
	}
	return ps
}

// PublicSession returns the browser view of a session.
func (s *Service) PublicSession(ctx context.Context, sc db.Scope, id string) (*PublicSession, error) {
	st, err := s.loadState(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	return st.public(), nil
}

// ---------------- pay ----------------

// PayOptions carries request context for Pay.
type PayOptions struct {
	ClientIP    string
	BrowserInfo *sdk.BrowserInfo
}

// Pay starts payment of an open session with the customer's method (POST .../pay). A session
// has at most one active payment:
//
//   - no payment yet, or the last one failed / was cancelled / expired: a new payment is created
//     (customers may "try another method" after a failure, 13 §13.4) and linked before it is
//     confirmed, so the hook always sees it as the session's current payment;
//   - a created payment (never sent) or one awaiting customer action whose attempts never reached
//     a provider: confirmed with the new method (the engine enforces the latter rule);
//   - a payment awaiting customer action with the same method: returned as is, so a repeated
//     "Pay" shows the existing next action instead of failing;
//   - any other in-flight payment: 409.
//
// A session opened from a payment link that has since been used up (max_uses), deactivated or
// expired starts nothing new (checkout_session_closed); only its payment already waiting for
// the customer may still complete.
//
// Requests for one session are serialised with an advisory lock (409 in progress, retryable).
func (s *Service) Pay(ctx context.Context, sc db.Scope, id string, pm *sdk.PaymentMethod, o PayOptions) (*PublicSession, error) {
	if pm == nil {
		return nil, apierr.Invalid("payment_method", "payment_method is required")
	}
	unlock, ok, err := s.trySessionLock(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, inProgress()
	}
	defer unlock()
	st, err := s.loadState(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	cs := st.cs
	if cs.Status != StatusOpen {
		return nil, apierr.New("checkout_session_closed", "this checkout session is %s", cs.Status)
	}
	if cs.expiredAt(s.now()) {
		return nil, apierr.New("checkout_session_closed", "this checkout session has expired")
	}
	cur := st.payment
	if st.linkClosed {
		// The link was used up (max_uses), deactivated or expired after this session opened: no
		// new payment and no new method. A payment already waiting for the customer may finish,
		// so a repeated "Pay" shows it unchanged.
		if cur != nil && cur.Status == string(sm.PaymentRequiresCustomerAction) {
			return st.public(), nil
		}
		if cs.ChargeID != "" {
			return nil, errChargeClosed()
		}
		return nil, apierr.New("checkout_session_closed", "the payment link or page of this checkout session no longer accepts payments")
	}
	if err := resolveMethod(cs, st.eligible, pm); err != nil {
		return nil, err
	}
	switch {
	case cur == nil || terminalFailure(cur.Status):
		prev := ""
		if cur != nil {
			prev = cur.ID
		} else if prev, err = s.earlierCheckout(ctx, sc, cs.OrderID); err != nil {
			return nil, err
		}
		if prev != "" {
			// The customer may still have the provider's page of the declined payment open. Close
			// it before taking the money elsewhere; the page may even have been paid meanwhile.
			if err := s.engine.CloseDeclined(ctx, sc, prev); err != nil {
				s.log.Warn("declined payment not closed at the provider", "payment_id", prev, "error", err)
			}
			again, err := s.engine.Get(ctx, sc, prev, payments.Expand{})
			if err != nil {
				return nil, err
			}
			if !terminalFailure(again.Status) {
				if cur == nil {
					return nil, apierr.New("checkout_session_closed", "this order has already been paid")
				}
				return s.PublicSession(ctx, sc, id)
			}
		}
		if err := s.reserve(ctx, sc, cs); err != nil {
			return nil, err
		}
		if err := s.newPayment(ctx, sc, cs, pm, st.unpinned, o); err != nil {
			s.releaseUnstarted(ctx, sc, cs)
			return nil, err
		}
	case cur.Status == string(sm.PaymentCreated):
		if err := s.claim(ctx, sc, cs); err != nil {
			return nil, err
		}
		if err := s.reserve(ctx, sc, cs); err != nil {
			return nil, err
		}
		if _, err := s.engine.Confirm(ctx, sc, cur.ID, payments.ConfirmParams{Method: pm, ClientIP: o.ClientIP, BrowserInfo: o.BrowserInfo}); err != nil {
			s.releaseUnstarted(ctx, sc, cs)
			return nil, err
		}
	case cur.Status == string(sm.PaymentRequiresCustomerAction):
		if cur.PaymentMethod != nil && sameMethod(&cur.PaymentMethod.PaymentMethod, pm) {
			break
		}
		if _, err := s.engine.Confirm(ctx, sc, cur.ID, payments.ConfirmParams{Method: pm, ClientIP: o.ClientIP, BrowserInfo: o.BrowserInfo}); err != nil {
			if ae, ok := apierr.As(err); ok && ae.Code == "state_transition_invalid" {
				return nil, apierr.Transition("a payment is already waiting for the customer; complete it or wait for it to expire before choosing another method")
			}
			return nil, err
		}
	default:
		return nil, apierr.Transition("the payment of this checkout session is already %s", cur.Status)
	}
	return s.PublicSession(ctx, sc, id)
}

// earlierCheckout returns the failed payment of an earlier checkout session for the same order ("" if
// there is none). It holds the order_id, which newPayment releases.
func (s *Service) earlierCheckout(ctx context.Context, sc db.Scope, orderID string) (string, error) {
	var id string
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		return db.NotFound(tx.QueryRow(ctx, `SELECT o.payment_id FROM payment_order_ids o JOIN payments p ON p.id = o.payment_id
			WHERE o.tenant_id=$1 AND o.environment=$2 AND o.order_id=$3 AND p.checkout_session_id IS NOT NULL
			AND p.status IN ('failed','cancelled','expired')`, sc.TenantID, sc.Environment, orderID).Scan(&id))
	})
	if errors.Is(err, db.ErrNotFound) {
		return "", nil
	}
	return id, err
}

// newPayment creates the session's next payment, links it, then confirms it. unpinned: not necessarily at the
// connection of the split plan's recipients (sessionState).
func (s *Service) newPayment(ctx context.Context, sc db.Scope, cs *session, pm *sdk.PaymentMethod, unpinned bool, o PayOptions) error {
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	var cust *payments.CustomerParams
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if cs.ChargeID != "" || t.Settings.OrderIDUniqueOn() {
			if err := releaseOrderID(ctx, tx, sc, cs.OrderID); err != nil {
				return err
			}
		}
		cust, err = s.sessionCustomer(ctx, tx, cs)
		return err
	})
	if err != nil {
		return err
	}
	meta := maps.Clone(cs.Metadata)
	if meta == nil {
		meta = map[string]string{}
	}
	if cs.PaymentLinkID != "" && len(meta) < 50 {
		meta["payment_link_id"] = cs.PaymentLinkID
	}
	if cs.PaymentPageID != "" && len(meta) < 50 {
		meta["payment_page_id"] = cs.PaymentPageID
	}
	var route *payments.RoutingOverride
	if cs.ConnectionID != "" {
		route = &payments.RoutingOverride{ConnectionID: cs.ConnectionID, Test: true}
	}
	obj, err := s.engine.Create(ctx, sc, payments.CreateParams{Routing: route, Amount: cs.Amount, Currency: cs.Currency, OrderID: cs.OrderID,
		Method: pm, Customer: cust, Description: cs.Description, ReturnURL: cs.ReturnURL, Metadata: meta,
		CheckoutSessionID: cs.ID, OrderOnce: cs.ChargeID != "", Channel: "web", ClientIP: o.ClientIP, BrowserInfo: o.BrowserInfo,
		TransferPlan: cs.TransferPlan, PlanChecked: unpinned})
	if err != nil {
		return err
	}
	linked, overtaken := false, false
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		cur, err := loadSession(ctx, tx, sc, cs.ID, true)
		if err != nil {
			return err
		}
		if cur.Status != StatusOpen {
			return nil
		}
		if cur.ChargeID != "" {
			if open, err := s.Charges.ClaimCharge(ctx, tx, sc, cur.ChargeID); err != nil || !open {
				return err
			}
		}
		if cur.PaymentID != "" && cur.PaymentID != cs.PaymentID && cur.PaymentID != obj.ID {
			// Another request linked its payment since this one read the session: this one lost the
			// session lock, which runs out when the database is too busy to renew it. Only the
			// payment linked first is sent.
			overtaken = true
			return nil
		}
		linked = true
		if cur.PaymentID == obj.ID {
			return nil
		}
		cur.PaymentID = obj.ID
		return saveSession(ctx, tx, cur)
	})
	if err != nil {
		return err
	}
	if !linked {
		// The session closed in between (late success of an earlier payment), or the subscription
		// charge is being debited: never send this one.
		if _, err := s.engine.Cancel(ctx, sc, obj.ID, "abandoned"); err != nil {
			s.log.Warn("cannot cancel unlinked checkout payment", "payment_id", obj.ID, "error", err)
		}
		if overtaken {
			return inProgress()
		}
		if cs.ChargeID != "" {
			return errChargeClosed()
		}
		return apierr.New("checkout_session_closed", "this checkout session is no longer open")
	}
	_, err = s.engine.Confirm(ctx, sc, obj.ID, payments.ConfirmParams{})
	return err
}

// claim makes sure the subscription charge a session pays is still open before a payment that was
// created, but never sent, is sent.
func (s *Service) claim(ctx context.Context, sc db.Scope, cs *session) error {
	if cs.ChargeID == "" {
		return nil
	}
	return s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		open, err := s.Charges.ClaimCharge(ctx, tx, sc, cs.ChargeID)
		if err == nil && !open {
			err = errChargeClosed()
		}
		return err
	})
}

// sessionCustomer returns the payment customer from the session (id or decrypted prefill).
func (s *Service) sessionCustomer(ctx context.Context, tx db.Tx, cs *session) (*payments.CustomerParams, error) {
	if cs.CustomerID != "" {
		return &payments.CustomerParams{ID: cs.CustomerID}, nil
	}
	if len(cs.CustomerEnc) == 0 {
		return nil, nil
	}
	b, err := s.vault.DecryptField(ctx, tx, cs.scope(), "checkout_sessions", cs.ID, "customer_enc", cs.CustomerEnc)
	if err != nil {
		return nil, err
	}
	var c CustomerInput
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	return &payments.CustomerParams{Name: c.Name, Email: c.Email, Phone: c.Phone, Reference: c.Reference}, nil
}

func sameMethod(a, b *sdk.PaymentMethod) bool {
	if a.Type != b.Type || a.Flow() != b.Flow() {
		return false
	}
	switch a.Type {
	case sdk.MethodNetbanking:
		return a.Netbanking != nil && b.Netbanking != nil && a.Netbanking.BankCode == b.Netbanking.BankCode
	case sdk.MethodWallet:
		return a.Wallet != nil && b.Wallet != nil && a.Wallet.Provider == b.Wallet.Provider
	case sdk.MethodBNPL:
		return a.BNPL != nil && b.BNPL != nil && a.BNPL.Provider == b.BNPL.Provider
	}
	return true
}

// resolveMethod checks the customer's selection against the session and its eligible methods and
// fills defaults checkout.js leaves out (UPI flow, wallet/BNPL provider, EMI kind).
func resolveMethod(cs *session, eligible []EligibleMethod, pm *sdk.PaymentMethod) error {
	t := string(pm.Type)
	if !pm.Type.Valid() {
		return apierr.Invalid("payment_method.type", "unknown payment method type %q", pm.Type)
	}
	if !slices.Contains(cs.AllowedMethods, t) {
		return apierr.Param("payment_method_not_enabled", "payment_method.type", "%s is not accepted for this checkout session", t)
	}
	em := findMethod(eligible, t)
	if em == nil {
		return apierr.Param("payment_method_not_enabled", "payment_method.type", "%s is not available for this payment right now", t)
	}
	notOffered := func(param, what string) error {
		return apierr.Param("payment_method_not_enabled", param, "%s is not available for this payment", what)
	}
	switch pm.Type {
	case sdk.MethodUPI:
		if pm.UPI == nil {
			pm.UPI = &sdk.UPIMethod{}
		}
		if pm.UPI.Flow == "" && len(em.Flows) > 0 {
			pm.UPI.Flow = em.Flows[0]
		}
		if len(em.Flows) > 0 && !slices.Contains(em.Flows, pm.UPI.Flow) {
			return notOffered("payment_method.upi.flow", "UPI "+pm.UPI.Flow)
		}
	case sdk.MethodCard:
		if pm.Card != nil && pm.Card.Token != "" {
			// Saved cards belong to a customer; a browser holding only a client secret must not
			// be able to charge one.
			return apierr.Invalid("payment_method.card.token", "saved cards cannot be used from checkout")
		}
		if pm.Card == nil {
			pm.Card = &sdk.CardMethod{}
		}
		pm.Card.ProviderHosted = true
	case sdk.MethodNetbanking:
		if pm.Netbanking == nil || pm.Netbanking.BankCode == "" {
			return apierr.Invalid("payment_method.netbanking.bank_code", "choose a bank")
		}
		i := slices.IndexFunc(em.Banks, func(b Bank) bool { return b.Code == pm.Netbanking.BankCode })
		if i < 0 {
			return notOffered("payment_method.netbanking.bank_code", "this bank")
		}
		if !em.Banks[i].Available {
			return apierr.Param("payment_method_not_enabled", "payment_method.netbanking.bank_code",
				"%s is temporarily unavailable; choose another bank or method", em.Banks[i].Name)
		}
	case sdk.MethodWallet:
		if pm.Wallet == nil {
			pm.Wallet = &sdk.WalletMethod{}
		}
		if pm.Wallet.Provider == "" && len(em.Providers) > 0 {
			pm.Wallet.Provider = em.Providers[0]
		}
		if pm.Wallet.Provider != "" && len(em.Providers) > 0 && !slices.Contains(em.Providers, pm.Wallet.Provider) {
			return notOffered("payment_method.wallet.provider", "this wallet")
		}
	case sdk.MethodBNPL:
		if pm.BNPL == nil {
			pm.BNPL = &sdk.BNPLMethod{}
		}
		if pm.BNPL.Provider == "" && len(em.Providers) > 0 {
			pm.BNPL.Provider = em.Providers[0]
		}
		if pm.BNPL.Provider != "" && len(em.Providers) > 0 && !slices.Contains(em.Providers, pm.BNPL.Provider) {
			return notOffered("payment_method.bnpl.provider", "this provider")
		}
	case sdk.MethodEMI:
		if pm.EMI == nil {
			pm.EMI = &sdk.EMIMethod{}
		}
		if pm.EMI.Kind == "" {
			pm.EMI.Kind = "card"
			if len(em.Flows) > 0 && !slices.Contains(em.Flows, "card") {
				pm.EMI.Kind = em.Flows[0]
			}
		}
	}
	return payments.ValidateMethod(pm)
}

// parseMethod accepts the payment_method shorthand ("upi") or the method object (04 §4.3.2).
func parseMethod(raw json.RawMessage) (*sdk.PaymentMethod, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, apierr.Invalid("payment_method", "payment_method is required")
	}
	var short string
	if json.Unmarshal(raw, &short) == nil {
		return &sdk.PaymentMethod{Type: sdk.MethodType(short)}, nil
	}
	var pm sdk.PaymentMethod
	if err := httpx.DecodeBytes(raw, &pm); err != nil {
		if ae, ok := apierr.As(err); ok && ae.Param != "" {
			ae.Param = "payment_method." + ae.Param
		}
		return nil, err
	}
	return &pm, nil
}

// ---------------- HTTP: browser API ----------------

// clientSecretFrom reads the client secret header or query parameter.
func clientSecretFrom(r *http.Request) string {
	if v := r.Header.Get("PayMesh-Client-Secret"); v != "" {
		return v
	}
	return r.URL.Query().Get("client_secret")
}

// checkoutScope authorises a browser request for session id. It accepts the checkout principal
// set by the API middleware and otherwise verifies the client secret itself, so the routes are
// safe even if the middleware passes them through unauthenticated. A publishable key, when
// present, must belong to the session's tenant and environment.
func (s *Service) checkoutScope(r *http.Request, id string) (db.Scope, error) {
	p := httpx.Principal(r)
	if p != nil && p.Kind == auth.KindCheckout {
		if p.CheckoutSessionID != id {
			return db.Scope{}, apierr.Missing("checkout_session", id)
		}
		return db.Scope{TenantID: p.TenantID, Environment: p.Environment}, nil
	}
	secret := clientSecretFrom(r)
	if secret == "" {
		return db.Scope{}, apierr.New("authentication_required", "a checkout session client secret is required (PayMesh-Client-Secret header)")
	}
	cp, err := s.AuthenticateClientSecret(r.Context(), id, secret)
	if err != nil {
		return db.Scope{}, err
	}
	if p != nil && p.Kind == auth.KindAPIKey && (p.TenantID != cp.TenantID || p.Environment != cp.Environment) {
		return db.Scope{}, errClientSecret()
	}
	return db.Scope{TenantID: cp.TenantID, Environment: cp.Environment}, nil
}

func (s *Service) handlePublic(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	sc, err := s.checkoutScope(r, id)
	if err != nil {
		return err
	}
	ps, err := s.PublicSession(r.Context(), sc, id)
	if err != nil {
		return err
	}
	httpx.OK(w, ps)
	return nil
}

func (s *Service) handlePay(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	sc, err := s.checkoutScope(r, id)
	if err != nil {
		return err
	}
	if r.Header.Get("Idempotency-Key") == "" {
		return apierr.New("idempotency_key_required", "the Idempotency-Key header is required")
	}
	var body struct {
		PaymentMethod json.RawMessage  `json:"payment_method"`
		BrowserInfo   *sdk.BrowserInfo `json:"browser_info"`
	}
	if err := httpx.DecodeLimit(w, r, &body, 16<<10); err != nil {
		return err
	}
	pm, err := parseMethod(body.PaymentMethod)
	if err != nil {
		return err
	}
	o := payOptions(r)
	if b := body.BrowserInfo; b != nil {
		// The customer's browser sends this: take what the request headers do not say, never an
		// address or country (risk rules trust those).
		o.BrowserInfo.ScreenWidth, o.BrowserInfo.ScreenHeight, o.BrowserInfo.ColorDepth = b.ScreenWidth, b.ScreenHeight, b.ColorDepth
		o.BrowserInfo.TimezoneMin, o.BrowserInfo.JavaScript = b.TimezoneMin, b.JavaScript
	}
	ps, err := s.Pay(r.Context(), sc, id, pm, o)
	if err != nil {
		return err
	}
	httpx.OK(w, ps)
	return nil
}

func payOptions(r *http.Request) PayOptions {
	var o PayOptions
	if ip := httpx.ClientIP(r); ip.IsValid() {
		o.ClientIP = ip.String()
	}
	o.BrowserInfo = &sdk.BrowserInfo{IP: o.ClientIP, UserAgent: truncate(r.UserAgent(), 512),
		AcceptHeader: truncate(r.Header.Get("Accept"), 256), Language: truncate(r.Header.Get("Accept-Language"), 64)}
	return o
}

var otpRe = regexp.MustCompile(`^[0-9]{4,8}$`)

// handleOTP is POST .../otp {otp} | {resend:true}. No adapter of this release exposes OTP
// submission, so after authentication and validation it answers 422 capability_not_supported
// (IMPLEMENTATION_NOTES §9); the route exists so clients have one stable target.
func (s *Service) handleOTP(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	sc, err := s.checkoutScope(r, id)
	if err != nil {
		return err
	}
	var body struct {
		OTP    string `json:"otp,omitempty"`
		Resend bool   `json:"resend,omitempty"`
	}
	if err := httpx.DecodeLimit(w, r, &body, 4<<10); err != nil {
		return err
	}
	if (body.OTP == "") == !body.Resend {
		return apierr.Invalid("otp", "send either otp or resend: true")
	}
	if body.OTP != "" && !otpRe.MatchString(body.OTP) {
		return apierr.Invalid("otp", "otp must be 4–8 digits")
	}
	if _, err := s.GetSession(r.Context(), sc, id); err != nil {
		return err
	}
	return apierr.New("capability_not_supported", "OTP submission is not supported by the provider handling this payment")
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
