package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Payment link states (IMPLEMENTATION_NOTES §8).
const (
	LinkActive    = "active"
	LinkInactive  = "inactive"
	LinkExpired   = "expired"
	LinkCompleted = "completed"
)

const (
	linkTokenLen   = 32
	maxLinkUses    = 1_000_000
	maxLinkLife    = 366 * 24 * time.Hour
	linkSessionTTL = 30 * time.Minute
)

// linkTokenRe matches the unguessable URL component of a payment link.
var linkTokenRe = regexp.MustCompile(`^[0-9A-Za-z]{32}$`)

// link is a payment_links row.
type link struct {
	ID             string
	TenantID       string
	Environment    string
	Token          string
	Status         string
	Amount         int64
	Currency       string
	Description    string
	AllowedMethods []string
	MaxUses        *int
	Uses           int
	NotifyMasked   *NotifyInput
	ReturnURL      string
	Metadata       map[string]string
	ExpiresAt      *time.Time
	EmailedAt      *time.Time
	CreatedAt      time.Time
}

func (l *link) scope() db.Scope { return db.Scope{TenantID: l.TenantID, Environment: l.Environment} }

// effectiveStatus applies time-based expiry before the expiry job has persisted it.
func (l *link) effectiveStatus(now time.Time) string {
	if l.Status == LinkActive && l.ExpiresAt != nil && !now.Before(*l.ExpiresAt) {
		return LinkExpired
	}
	if l.Status == LinkActive && l.MaxUses != nil && l.Uses >= *l.MaxUses {
		return LinkCompleted
	}
	return l.Status
}

// linkClosed reports whether the payment link session cs came from no longer takes payments
// (completed, deactivated, expired or deleted).
func linkClosed(ctx context.Context, tx db.Tx, cs *session, now time.Time) (bool, error) {
	l, err := scanLink(tx.QueryRow(ctx, `SELECT `+linkCols+` FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
		cs.PaymentLinkID, cs.TenantID, cs.Environment))
	if errors.Is(err, db.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return l.effectiveStatus(now) != LinkActive, nil
}

// NotifyInput is customer_notify: contacts the link is meant for. The stored and returned copy
// is masked; the original is encrypted (customer_notify_enc). A live link is e-mailed to Email when
// the server sends e-mail (notifyCustomer); Phone is only stored.
type NotifyInput struct {
	Email string `json:"email,omitempty"`
	Phone string `json:"phone,omitempty"`
}

const linkCols = `id, tenant_id, environment, token, status, amount, currency, coalesce(description,''), allowed_methods, max_uses, uses,
	customer_notify, coalesce(return_url,''), metadata, expires_at, emailed_at, created_at`

func scanLink(row pgx.Row) (*link, error) {
	var l link
	var notify, meta []byte
	if err := row.Scan(&l.ID, &l.TenantID, &l.Environment, &l.Token, &l.Status, &l.Amount, &l.Currency, &l.Description, &l.AllowedMethods,
		&l.MaxUses, &l.Uses, &notify, &l.ReturnURL, &meta, &l.ExpiresAt, &l.EmailedAt, &l.CreatedAt); err != nil {
		return nil, db.NotFound(err)
	}
	l.Currency = strings.TrimSpace(l.Currency)
	if len(notify) > 0 && string(notify) != "null" {
		l.NotifyMasked = &NotifyInput{}
		_ = json.Unmarshal(notify, l.NotifyMasked)
	}
	_ = json.Unmarshal(meta, &l.Metadata)
	if l.Metadata == nil {
		l.Metadata = map[string]string{}
	}
	return &l, nil
}

// LinkObject is the payment_link representation (IMPLEMENTATION_NOTES §8).
type LinkObject struct {
	ID             string            `json:"id"`
	Object         string            `json:"object"`
	URL            string            `json:"url"`
	Amount         int64             `json:"amount"`
	Currency       string            `json:"currency"`
	Description    string            `json:"description"`
	Status         string            `json:"status"`
	Active         bool              `json:"active"`
	MaxUses        *int              `json:"max_uses"`
	Uses           int               `json:"uses"`
	UseCount       int               `json:"use_count"` // same as uses
	CustomerNotify *NotifyInput      `json:"customer_notify"`
	ExpiresAt      *stamp.Time       `json:"expires_at"`
	EmailedAt      *stamp.Time       `json:"emailed_at"`        // last e-mail to the customer
	QRCode         string            `json:"qr_code,omitempty"` // SVG, with expand[]=qr_code
	AllowedMethods []string          `json:"allowed_methods,omitempty"`
	ReturnURL      string            `json:"return_url,omitempty"`
	Metadata       map[string]string `json:"metadata"`
	Livemode       bool              `json:"livemode"`
	CreatedAt      stamp.Time        `json:"created_at"`
}

func (s *Service) renderLink(l *link) LinkObject {
	st := l.effectiveStatus(s.now())
	o := LinkObject{ID: l.ID, Object: "payment_link", URL: s.baseURL + "/pay/" + l.Token, Amount: l.Amount, Currency: l.Currency,
		Description: l.Description, Status: st, Active: st == LinkActive, MaxUses: l.MaxUses, Uses: l.Uses, UseCount: l.Uses,
		CustomerNotify: l.NotifyMasked, AllowedMethods: l.AllowedMethods, ReturnURL: l.ReturnURL, Metadata: l.Metadata,
		Livemode: l.Environment == "live", CreatedAt: stamp.At(ms(l.CreatedAt))}
	if l.ExpiresAt != nil {
		t := ms(*l.ExpiresAt)
		o.ExpiresAt = stamp.Ptr(&t)
	}
	if l.EmailedAt != nil {
		t := ms(*l.EmailedAt)
		o.EmailedAt = stamp.Ptr(&t)
	}
	return o
}

// qrSVG draws a QR code of data as an SVG image.
func qrSVG(data string) (string, error) {
	q, err := encodeQR([]byte(data))
	if err != nil {
		return "", err
	}
	path, size := q.svgPath()
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %[1]d %[1]d" shape-rendering="crispEdges"><path fill="#fff" d="M0 0h%[1]dv%[1]dH0z"/><path d="%[2]s"/></svg>`,
		size, path), nil
}

// CreateLinkParams is POST /v1/payment_links (04 §4.7).
type CreateLinkParams struct {
	Amount         int64             `json:"amount"`
	Currency       string            `json:"currency"`
	Description    string            `json:"description,omitempty"`
	ExpiresAt      *time.Time        `json:"expires_at,omitempty"`
	MaxUses        *int              `json:"max_uses,omitempty"`
	CustomerNotify *NotifyInput      `json:"customer_notify,omitempty"`
	AllowedMethods []string          `json:"allowed_methods,omitempty"`
	ReturnURL      string            `json:"return_url,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

func validateLink(p *CreateLinkParams, env string, allowedCurrencies []string, now time.Time) error {
	// Reuse the session rules for the fields a link passes on to its sessions.
	sp := CreateSessionParams{Amount: p.Amount, Currency: p.Currency, OrderID: "link", AllowedMethods: p.AllowedMethods,
		ReturnURL: p.ReturnURL, Description: p.Description, Metadata: p.Metadata, paymentLinkID: "x"}
	if err := validateSession(&sp, env, allowedCurrencies); err != nil {
		return err
	}
	p.Currency = sp.Currency
	if len(p.AllowedMethods) > 0 {
		p.AllowedMethods = sp.AllowedMethods
	}
	if len(p.Metadata) >= 50 {
		return apierr.Invalid("metadata", "payment link metadata may have at most 49 keys (payment_link_id is added to payments)")
	}
	if p.ExpiresAt != nil {
		t := p.ExpiresAt.UTC()
		if !t.After(now.Add(time.Minute)) {
			return apierr.Invalid("expires_at", "expires_at must be at least one minute in the future")
		}
		if t.After(now.Add(maxLinkLife)) {
			return apierr.Invalid("expires_at", "expires_at must be within one year")
		}
		p.ExpiresAt = &t
	}
	if p.MaxUses != nil && (*p.MaxUses < 1 || *p.MaxUses > maxLinkUses) {
		return apierr.Invalid("max_uses", "max_uses must be between 1 and %d", maxLinkUses)
	}
	if n := p.CustomerNotify; n != nil {
		cp := customers.Params{}
		if n.Email != "" {
			cp.Email = &n.Email
		}
		if n.Phone != "" {
			cp.Phone = &n.Phone
		}
		if err := cp.Validate(); err != nil {
			if ae, ok := apierr.As(err); ok && ae.Param != "" {
				ae.Param = "customer_notify." + ae.Param
			}
			return err
		}
		if *n == (NotifyInput{}) {
			p.CustomerNotify = nil
		}
	}
	return nil
}

// CreateLink creates a payment link. actor is recorded in the audit log.
func (s *Service) CreateLink(ctx context.Context, sc db.Scope, p CreateLinkParams, actor *audit.Event) (*LinkObject, error) {
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	if err := validateLink(&p, sc.Environment, t.Settings.AllowedCurrencies, now); err != nil {
		return nil, err
	}
	if err := payments.CheckReturnDomain(t, p.ReturnURL, sc.Environment); err != nil {
		return nil, err
	}
	l := &link{ID: ids.New(ids.PaymentLink), TenantID: sc.TenantID, Environment: sc.Environment, Token: ids.Random(linkTokenLen),
		Status: LinkActive, Amount: p.Amount, Currency: p.Currency, Description: p.Description, AllowedMethods: p.AllowedMethods,
		MaxUses: p.MaxUses, ReturnURL: p.ReturnURL, Metadata: p.Metadata, ExpiresAt: p.ExpiresAt, CreatedAt: now}
	if l.Metadata == nil {
		l.Metadata = map[string]string{}
	}
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		var masked, enc []byte
		if n := p.CustomerNotify; n != nil {
			l.NotifyMasked = &NotifyInput{}
			if n.Email != "" {
				l.NotifyMasked.Email = customers.MaskEmail(strings.ToLower(n.Email))
			}
			if n.Phone != "" {
				l.NotifyMasked.Phone = customers.MaskPhone(customers.NormalizePhone(n.Phone))
			}
			masked = mustJSON(l.NotifyMasked)
			var err error
			if enc, err = s.vault.EncryptField(ctx, tx, sc, "payment_links", l.ID, "customer_notify_enc", mustJSON(n)); err != nil {
				return err
			}
		}
		var allowed any
		if len(l.AllowedMethods) > 0 {
			allowed = l.AllowedMethods
		}
		if _, err := tx.Exec(ctx, `INSERT INTO payment_links (id, tenant_id, environment, token, status, amount, currency, description,
			allowed_methods, max_uses, customer_notify, customer_notify_enc, return_url, metadata, expires_at, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),$9,$10,$11,$12,NULLIF($13,''),$14,$15,$16,$16)`,
			l.ID, l.TenantID, l.Environment, l.Token, l.Status, l.Amount, l.Currency, l.Description, allowed, l.MaxUses, masked, enc,
			l.ReturnURL, mustJSON(l.Metadata), l.ExpiresAt, l.CreatedAt); err != nil {
			return err
		}
		if err := idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), l.ID); err != nil {
			return err
		}
		notified, err := s.notifyCustomer(ctx, tx, t.Name, l, p.CustomerNotify)
		if err != nil {
			return err
		}
		return writeAudit(ctx, tx, actor, "payment_link.create", l.ID, map[string]any{"amount": l.Amount, "currency": l.Currency,
			"customer_notified": notified})
	})
	if err != nil {
		return nil, err
	}
	o := s.renderLink(l)
	return &o, nil
}

// maxLinkEmailsPerHour bounds the customer e-mails of one tenant, so a leaked API key cannot use
// the installation's mail server to send spam.
const maxLinkEmailsPerHour = 500

// linkEmailInterval is how long a link must wait before it can be e-mailed again. With at most one
// e-mail per link in an hour, counting the links e-mailed in the last hour counts the e-mails.
const linkEmailInterval = time.Hour

// notifyCustomer queues the e-mail of a link to its customer_notify.email, in the caller's
// transaction. Test links are never sent: their addresses are often made up.
func (s *Service) notifyCustomer(ctx context.Context, tx db.Tx, tenantName string, l *link, n *NotifyInput) (bool, error) {
	if n == nil || n.Email == "" || l.Environment != "live" || !s.mail.Enabled() {
		return false, nil
	}
	now := s.now()
	var recent int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM payment_links WHERE tenant_id = $1 AND environment = $2
		AND emailed_at > $3`, l.TenantID, l.Environment, now.Add(-linkEmailInterval)).Scan(&recent); err != nil {
		return false, err
	}
	if recent >= maxLinkEmailsPerHour {
		return false, apierr.Param("rate_limited", "customer_notify.email",
			"at most %d payment links an hour can be e-mailed to customers; try later, or create the link without customer_notify.email", maxLinkEmailsPerHour)
	}
	err := s.mail.PaymentLink(ctx, tx, notify.PaymentLink{To: n.Email, Tenant: tenantName, Amount: formatAmount(l.Amount, l.Currency),
		Description: l.Description, URL: s.baseURL + "/pay/" + l.Token, ExpiresAt: l.ExpiresAt})
	if errors.Is(err, notify.ErrRecipient) {
		return false, apierr.Invalid("customer_notify.email", "a valid email address is required")
	}
	if err != nil {
		return false, err
	}
	l.EmailedAt = &now
	_, err = tx.Exec(ctx, `UPDATE payment_links SET emailed_at = $4 WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
		l.ID, l.TenantID, l.Environment, now)
	return err == nil, err
}

// SendLink e-mails an active live link to its customer_notify.email again.
func (s *Service) SendLink(ctx context.Context, sc db.Scope, id string, actor *audit.Event) (*LinkObject, error) {
	if sc.Environment != "live" {
		return nil, apierr.New("invalid_request", "test payment links are not e-mailed; share the link's url instead")
	}
	if !s.mail.Enabled() {
		return nil, apierr.New("invalid_request", "this server does not send e-mail (PAYMESH_EMAIL_TRANSPORT); share the link's url instead")
	}
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return nil, err
	}
	var l *link
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		if l, err = scanLink(tx.QueryRow(ctx, `SELECT `+linkCols+` FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR UPDATE`,
			id, sc.TenantID, sc.Environment)); err != nil {
			return err
		}
		if st := l.effectiveStatus(s.now()); st != LinkActive {
			return apierr.Transition("the payment link is %s", st)
		}
		if l.EmailedAt != nil && s.now().Sub(*l.EmailedAt) < linkEmailInterval {
			return apierr.New("rate_limited", "this payment link was e-mailed at %s; it can be sent again an hour later", l.EmailedAt.UTC().Format("15:04 MST"))
		}
		var enc []byte
		if err := tx.QueryRow(ctx, `SELECT customer_notify_enc FROM payment_links WHERE id = $1 AND tenant_id = $2`, id, sc.TenantID).Scan(&enc); err != nil {
			return err
		}
		var n NotifyInput
		if len(enc) > 0 {
			raw, err := s.vault.DecryptField(ctx, tx, sc, "payment_links", id, "customer_notify_enc", enc)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &n); err != nil {
				return err
			}
		}
		if n.Email == "" {
			return apierr.New("invalid_request", "the payment link has no customer_notify.email; share its url instead")
		}
		if _, err := s.notifyCustomer(ctx, tx, t.Name, l, &n); err != nil {
			return err
		}
		return writeAudit(ctx, tx, actor, "payment_link.send", id, nil)
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("payment_link", id)
	}
	if err != nil {
		return nil, err
	}
	o := s.renderLink(l)
	return &o, nil
}

func writeAudit(ctx context.Context, tx db.Tx, actor *audit.Event, action, id string, details map[string]any) error {
	if actor == nil {
		return nil
	}
	e := *actor
	e.Action, e.ObjectType, e.ObjectID, e.Details = action, "payment_link", id, details
	_, err := audit.Write(ctx, tx, e)
	return err
}

// GetLink returns a payment link.
func (s *Service) GetLink(ctx context.Context, sc db.Scope, id string) (*LinkObject, error) {
	var l *link
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		l, err = scanLink(tx.QueryRow(ctx, `SELECT `+linkCols+` FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			id, sc.TenantID, sc.Environment))
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("payment_link", id)
	}
	if err != nil {
		return nil, err
	}
	o := s.renderLink(l)
	return &o, nil
}

// ListLinks lists payment links newest first (keyset pagination on created_at, id).
func (s *Service) ListLinks(ctx context.Context, sc db.Scope, pg httpx.Page) ([]LinkObject, bool, error) {
	out := []LinkObject{}
	var hasMore bool
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		q := `SELECT ` + linkCols + ` FROM payment_links WHERE tenant_id = $1 AND environment = $2`
		args := []any{sc.TenantID, sc.Environment}
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			args = append(args, at, pg.StartingAfter)
			q += ` AND (created_at, id) < ($3, $4)`
		}
		q += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT %d`, pg.Limit+1)
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			l, err := scanLink(rows)
			if err != nil {
				return err
			}
			out = append(out, s.renderLink(l))
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	if len(out) > pg.Limit {
		hasMore, out = true, out[:pg.Limit]
	}
	return out, hasMore, nil
}

// DeactivateLink stops a link from starting new checkouts. Sessions already opened from it can
// no longer start a payment (Pay); a payment already waiting for the customer may complete.
func (s *Service) DeactivateLink(ctx context.Context, sc db.Scope, id string, actor *audit.Event) (*LinkObject, error) {
	var l *link
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		l, err = scanLink(tx.QueryRow(ctx, `UPDATE payment_links SET status = CASE WHEN status = 'active' THEN 'inactive' ELSE status END WHERE id = $1 AND tenant_id = $2 AND environment = $3 RETURNING `+linkCols,
			id, sc.TenantID, sc.Environment))
		if err != nil {
			return err
		}
		return writeAudit(ctx, tx, actor, "payment_link.deactivate", id, nil)
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("payment_link", id)
	}
	if err != nil {
		return nil, err
	}
	o := s.renderLink(l)
	return &o, nil
}

// linkByToken finds a link from its public URL token (system lookup: the tenant is unknown).
func (s *Service) linkByToken(ctx context.Context, token string) (*link, error) {
	if !linkTokenRe.MatchString(token) {
		return nil, db.ErrNotFound
	}
	var l *link
	err := s.db.System(ctx, func(tx db.Tx) error {
		var err error
		l, err = scanLink(tx.QueryRow(ctx, `SELECT `+linkCols+` FROM payment_links WHERE token = $1`, token))
		return err
	})
	return l, err
}

// StartLinkCheckout opens a checkout session for a payment link and returns its hosted URL
// (with the client secret). Uses are counted when a session completes (hook), so abandoned
// visits do not consume a single-use link. Once the link completes, sessions opened earlier
// cannot start a payment; customers whose payment was already in flight can still finish it,
// so max_uses can be overshot by the payments in flight at that moment. Unpaid sessions are
// purged 30 days after they expire (internal/retention).
func (s *Service) StartLinkCheckout(ctx context.Context, token string) (string, error) {
	o, err := s.startLinkSession(ctx, token)
	if err != nil {
		return "", err
	}
	return o.URL, nil
}

func (s *Service) startLinkSession(ctx context.Context, token string) (*SessionObject, error) {
	l, err := s.linkByToken(ctx, token)
	if err != nil {
		return nil, err
	}
	if st := l.effectiveStatus(s.now()); st != LinkActive {
		return nil, &pageError{status: http.StatusGone, heading: "This payment link is no longer available", message: linkClosedText(st)}
	}
	ttl := linkSessionTTL
	if l.ExpiresAt != nil && l.ExpiresAt.Sub(s.now()) < ttl {
		ttl = max(l.ExpiresAt.Sub(s.now()), time.Minute)
	}
	meta := map[string]string{}
	for k, v := range l.Metadata {
		meta[k] = v
	}
	meta["payment_link_id"] = l.ID
	return s.CreateSession(ctx, l.scope(), CreateSessionParams{Amount: l.Amount, Currency: l.Currency,
		OrderID: l.ID + "_" + ids.Random(10), AllowedMethods: l.AllowedMethods, ReturnURL: l.ReturnURL, Description: l.Description,
		ExpiresIn: int(ttl / time.Second), Metadata: meta, paymentLinkID: l.ID})
}

func linkClosedText(status string) string {
	switch status {
	case LinkExpired:
		return "The payment link has expired. Please contact the merchant for a new link."
	case LinkCompleted:
		return "This payment link has already been used. Please contact the merchant if you need to pay again."
	}
	return "The merchant has deactivated this payment link."
}

// ---------------- HTTP ----------------

func actorOf(r *http.Request) *audit.Event {
	p := httpx.Principal(r)
	if p == nil {
		return nil
	}
	sc := httpx.Scope(r)
	e := &audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(),
		RequestID: httpx.RequestID(r.Context())}
	if a := httpx.ClientIP(r); a.IsValid() {
		e.IP = a.String()
	}
	return e
}

func (s *Service) handleCreateLink(w http.ResponseWriter, r *http.Request) error {
	if err := requireAny(r, auth.ScopePaymentsWrite, auth.ScopePaymentLinksWrite); err != nil {
		return err
	}
	var p CreateLinkParams
	if err := httpx.Decode(w, r, &p); err != nil {
		return err
	}
	o, err := s.CreateLink(r.Context(), httpx.Scope(r), p, actorOf(r))
	if err != nil {
		return err
	}
	httpx.Created(w, o)
	return nil
}

func (s *Service) handleListLinks(w http.ResponseWriter, r *http.Request) error {
	if err := requireAny(r, auth.ScopePaymentsRead, auth.ScopePaymentLinksRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	if pg.StartingAfter != "" && !ids.Valid(pg.StartingAfter, ids.PaymentLink) {
		return apierr.Invalid("starting_after", "starting_after must be a plink_ id")
	}
	out, more, err := s.ListLinks(r.Context(), httpx.Scope(r), pg)
	if err != nil {
		return err
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

func (s *Service) handleGetLink(w http.ResponseWriter, r *http.Request) error {
	if err := requireAny(r, auth.ScopePaymentsRead, auth.ScopePaymentLinksRead); err != nil {
		return err
	}
	id, err := idParam(r, "id", ids.PaymentLink, "payment_link")
	if err != nil {
		return err
	}
	o, err := s.GetLink(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	if httpx.Expand(r)["qr_code"] {
		if o.QRCode, err = qrSVG(o.URL); err != nil {
			return err
		}
	}
	httpx.OK(w, o)
	return nil
}

func (s *Service) handleDeactivateLink(w http.ResponseWriter, r *http.Request) error {
	return s.linkAction(w, r, s.DeactivateLink)
}

func (s *Service) handleSendLink(w http.ResponseWriter, r *http.Request) error {
	return s.linkAction(w, r, s.SendLink)
}

func (s *Service) linkAction(w http.ResponseWriter, r *http.Request, do func(context.Context, db.Scope, string, *audit.Event) (*LinkObject, error)) error {
	if err := requireAny(r, auth.ScopePaymentsWrite, auth.ScopePaymentLinksWrite); err != nil {
		return err
	}
	id, err := idParam(r, "id", ids.PaymentLink, "payment_link")
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	o, err := do(r.Context(), httpx.Scope(r), id, actorOf(r))
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}
