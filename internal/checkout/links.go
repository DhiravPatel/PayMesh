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

	sdk "github.com/paymesh/paymesh/adapters/sdk"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/messages"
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
	MessagedAt     *time.Time // last SMS or WhatsApp message
	CreatedAt      time.Time

	Reference          string
	AcceptPartial      bool   // the customer chooses how much to pay, until Amount is paid
	MinPartial         *int64 // the least one payment may be, except the last
	AmountPaid         int64  // payment_link_payments
	ReminderDays       []int32
	RemindBeforeExpiry bool
	NextReminderAt     *time.Time
	RemindersSent      int
	Version            int

	AmountType string // fixed or customer_choice (Amount is then the suggestion)
	MinAmount  *int64 // customer_choice bounds
	MaxAmount  *int64
	Presets    []int64 // customer_choice buttons

	TransferPlan []payments.PlanItem // split plan passed on to each payment
}

// chosen reports whether the customer chooses the amount.
func (l *link) chosen() bool { return l.AmountType == AmountCustomerChoice }

// due is what is left to pay of a link paid in parts.
func (l *link) due() int64 { return max(l.Amount-l.AmountPaid, 0) }

func (l *link) scope() db.Scope { return db.Scope{TenantID: l.TenantID, Environment: l.Environment} }

// effectiveStatus applies time-based expiry before the expiry job has persisted it.
func (l *link) effectiveStatus(now time.Time) string {
	if l.Status == LinkActive && l.ExpiresAt != nil && !now.Before(*l.ExpiresAt) {
		return LinkExpired
	}
	if l.Status == LinkActive && (l.MaxUses != nil && l.Uses >= *l.MaxUses || l.AcceptPartial && l.due() == 0) {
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
	customer_notify, coalesce(return_url,''), metadata, expires_at, emailed_at, created_at, coalesce(reference,''), accept_partial,
	min_partial_amount, amount_paid, reminder_days, remind_before_expiry, next_reminder_at, reminders_sent, version,
	amount_type, min_amount, max_amount, presets, messaged_at, transfer_plan`

func scanLink(row pgx.Row) (*link, error) {
	var l link
	var notify, meta, plan []byte
	if err := row.Scan(&l.ID, &l.TenantID, &l.Environment, &l.Token, &l.Status, &l.Amount, &l.Currency, &l.Description, &l.AllowedMethods,
		&l.MaxUses, &l.Uses, &notify, &l.ReturnURL, &meta, &l.ExpiresAt, &l.EmailedAt, &l.CreatedAt, &l.Reference, &l.AcceptPartial,
		&l.MinPartial, &l.AmountPaid, &l.ReminderDays, &l.RemindBeforeExpiry, &l.NextReminderAt, &l.RemindersSent, &l.Version,
		&l.AmountType, &l.MinAmount, &l.MaxAmount, &l.Presets, &l.MessagedAt, &plan); err != nil {
		return nil, db.NotFound(err)
	}
	if len(plan) > 0 && string(plan) != "null" {
		_ = json.Unmarshal(plan, &l.TransferPlan)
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
	MessagedAt     *stamp.Time       `json:"messaged_at"`       // last SMS or WhatsApp message to the customer
	QRCode         string            `json:"qr_code,omitempty"` // SVG, with expand[]=qr_code
	AllowedMethods []string          `json:"allowed_methods,omitempty"`
	ReturnURL      string            `json:"return_url,omitempty"`
	Metadata       map[string]string `json:"metadata"`
	Livemode       bool              `json:"livemode"`
	CreatedAt      stamp.Time        `json:"created_at"`

	Reference          string      `json:"reference,omitempty"`
	AcceptPartial      bool        `json:"accept_partial"`
	MinPartialAmount   *int64      `json:"min_partial_amount,omitempty"`
	AmountPaid         int64       `json:"amount_paid"`
	AmountDue          *int64      `json:"amount_due,omitempty"` // links paid in parts
	ReminderDays       []int       `json:"reminder_days,omitempty"`
	RemindBeforeExpiry bool        `json:"remind_before_expiry"`
	NextReminderAt     *stamp.Time `json:"next_reminder_at"`
	RemindersSent      int         `json:"reminders_sent"`

	AmountType string  `json:"amount_type"`
	MinAmount  *int64  `json:"min_amount,omitempty"`
	MaxAmount  *int64  `json:"max_amount,omitempty"`
	Presets    []int64 `json:"presets,omitempty"`

	// Transfers splits each payment of the link once it is captured (a split plan).
	Transfers []payments.PlanItem `json:"transfers,omitempty"`
}

func (s *Service) renderLink(l *link) LinkObject {
	st := l.effectiveStatus(s.now())
	o := LinkObject{ID: l.ID, Object: "payment_link", URL: s.baseURL + "/pay/" + l.Token, Amount: l.Amount, Currency: l.Currency,
		Description: l.Description, Status: st, Active: st == LinkActive, MaxUses: l.MaxUses, Uses: l.Uses, UseCount: l.Uses,
		CustomerNotify: l.NotifyMasked, AllowedMethods: l.AllowedMethods, ReturnURL: l.ReturnURL, Metadata: l.Metadata,
		Livemode: l.Environment == "live", CreatedAt: stamp.At(ms(l.CreatedAt)), Transfers: l.TransferPlan}
	if l.ExpiresAt != nil {
		t := ms(*l.ExpiresAt)
		o.ExpiresAt = stamp.Ptr(&t)
	}
	if l.EmailedAt != nil {
		t := ms(*l.EmailedAt)
		o.EmailedAt = stamp.Ptr(&t)
	}
	if l.MessagedAt != nil {
		t := ms(*l.MessagedAt)
		o.MessagedAt = stamp.Ptr(&t)
	}
	o.Reference, o.AcceptPartial, o.MinPartialAmount, o.AmountPaid = l.Reference, l.AcceptPartial, l.MinPartial, l.AmountPaid
	if l.AcceptPartial {
		due := l.due()
		o.AmountDue = &due
	}
	for _, d := range l.ReminderDays {
		o.ReminderDays = append(o.ReminderDays, int(d))
	}
	o.RemindBeforeExpiry, o.RemindersSent = l.RemindBeforeExpiry, l.RemindersSent
	o.AmountType, o.MinAmount, o.MaxAmount, o.Presets = l.AmountType, l.MinAmount, l.MaxAmount, l.Presets
	if o.AmountType == "" {
		o.AmountType = AmountFixed
	}
	if l.NextReminderAt != nil {
		t := ms(*l.NextReminderAt)
		o.NextReminderAt = stamp.Ptr(&t)
	}
	return o
}

// QRSVG draws a QR code of data as an SVG image (UPI QR codes of the sandbox and of providers that
// give the code's text).
func QRSVG(data string) (string, error) { return qrSVG(data) }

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

	Reference          string `json:"reference,omitempty"`
	AcceptPartial      bool   `json:"accept_partial,omitempty"`
	MinPartialAmount   *int64 `json:"min_partial_amount,omitempty"`
	ReminderDays       []int  `json:"reminder_days,omitempty"`
	RemindBeforeExpiry bool   `json:"remind_before_expiry,omitempty"`

	AmountType string  `json:"amount_type,omitempty"`
	MinAmount  *int64  `json:"min_amount,omitempty"`
	MaxAmount  *int64  `json:"max_amount,omitempty"`
	Presets    []int64 `json:"presets,omitempty"`

	// Transfers splits each payment of the link once it is captured (a split plan).
	Transfers []payments.PlanItem `json:"transfers,omitempty"`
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
	if err := validateNotify(p.CustomerNotify); err != nil {
		return err
	}
	if p.CustomerNotify != nil && *p.CustomerNotify == (NotifyInput{}) {
		p.CustomerNotify = nil
	}
	if err := checkReference(p.Reference); err != nil {
		return err
	}
	if err := checkPartial(p.AcceptPartial, p.MinPartialAmount, p.MaxUses, p.Amount); err != nil {
		return err
	}
	if p.AmountType == "" {
		p.AmountType = AmountFixed
	}
	presets, err := checkChoice(p.AmountType, p.Amount, p.MinAmount, p.MaxAmount, p.Presets, p.AcceptPartial)
	if err != nil {
		return err
	}
	p.Presets = presets
	days, err := checkReminders(p.ReminderDays, p.RemindBeforeExpiry, p.ExpiresAt, p.CustomerNotify)
	p.ReminderDays = days
	return err
}

// validateNotify checks the contacts of customer_notify.
func validateNotify(n *NotifyInput) error {
	if n == nil {
		return nil
	}
	cp := customers.Params{}
	if n.Email != "" {
		cp.Email = &n.Email
	}
	if n.Phone != "" {
		cp.Phone = &n.Phone
	}
	err := cp.Validate()
	if ae, ok := apierr.As(err); ok && ae.Param != "" {
		ae.Param = "customer_notify." + ae.Param
	}
	return err
}

// maskNotify is the stored, masked copy of customer_notify.
func maskNotify(n *NotifyInput) *NotifyInput {
	m := &NotifyInput{}
	if n.Email != "" {
		m.Email = customers.MaskEmail(strings.ToLower(n.Email))
	}
	if n.Phone != "" {
		m.Phone = customers.MaskPhone(customers.NormalizePhone(n.Phone))
	}
	return m
}

// CheckLink validates the fields of a new payment link, without creating it.
func (s *Service) CheckLink(ctx context.Context, sc db.Scope, p *CreateLinkParams) error {
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	if err := validateLink(p, sc.Environment, t.Settings.AllowedCurrencies, s.now()); err != nil {
		return err
	}
	if len(p.Transfers) > 0 {
		if err := s.checkLinkPlan(ctx, sc, p.Transfers, p.Amount, p.Currency, p.AcceptPartial || p.AmountType == AmountCustomerChoice); err != nil {
			return err
		}
	}
	return payments.CheckReturnDomain(t, p.ReturnURL, sc.Environment)
}

// checkLinkPlan checks the split plan of a link. One whose payments vary in amount splits them by percent only.
func (s *Service) checkLinkPlan(ctx context.Context, sc db.Scope, items []payments.PlanItem, amount int64, currency string, varies bool) error {
	if s.engine.Plans == nil {
		return apierr.Invalid("transfers", "this server does not make transfers")
	}
	_, err := s.engine.Plans.CheckPlan(ctx, sc, items, payments.PlanCheck{Amount: amount, Currency: currency, PercentOnly: varies})
	return err
}

// CreateLink creates a payment link. actor is recorded in the audit log.
func (s *Service) CreateLink(ctx context.Context, sc db.Scope, p CreateLinkParams, actor *audit.Event) (*LinkObject, error) {
	return s.CreateLinkWithin(ctx, sc, p, actor, nil)
}

// CreateLinkWithin is CreateLink with a step of the caller in the same transaction: the link exists
// only if it succeeds (internal/batches).
func (s *Service) CreateLinkWithin(ctx context.Context, sc db.Scope, p CreateLinkParams, actor *audit.Event,
	within func(ctx context.Context, tx db.Tx, linkID string) error) (*LinkObject, error) {
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	if err := s.CheckLink(ctx, sc, &p); err != nil {
		return nil, err
	}
	l := &link{ID: ids.New(ids.PaymentLink), TenantID: sc.TenantID, Environment: sc.Environment, Token: ids.Random(linkTokenLen),
		Status: LinkActive, Amount: p.Amount, Currency: p.Currency, Description: p.Description, AllowedMethods: p.AllowedMethods,
		MaxUses: p.MaxUses, ReturnURL: p.ReturnURL, Metadata: p.Metadata, ExpiresAt: p.ExpiresAt, CreatedAt: now,
		Reference: p.Reference, AcceptPartial: p.AcceptPartial, MinPartial: p.MinPartialAmount, RemindBeforeExpiry: p.RemindBeforeExpiry,
		AmountType: p.AmountType, MinAmount: p.MinAmount, MaxAmount: p.MaxAmount, Presets: p.Presets, TransferPlan: p.Transfers}
	for _, d := range p.ReminderDays {
		l.ReminderDays = append(l.ReminderDays, int32(d))
	}
	if l.Metadata == nil {
		l.Metadata = map[string]string{}
	}
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		var masked, enc []byte
		if n := p.CustomerNotify; n != nil {
			l.NotifyMasked = maskNotify(n)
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
			allowed_methods, max_uses, customer_notify, customer_notify_enc, return_url, metadata, expires_at, created_at, updated_at,
			reference, accept_partial, min_partial_amount, reminder_days, remind_before_expiry, amount_type, min_amount, max_amount, presets,
			transfer_plan)
			VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),$9,$10,$11,$12,NULLIF($13,''),$14,$15,$16,$16,NULLIF($17,''),$18,$19,$20,$21,$22,$23,$24,$25,$26)`,
			l.ID, l.TenantID, l.Environment, l.Token, l.Status, l.Amount, l.Currency, l.Description, allowed, l.MaxUses, masked, enc,
			l.ReturnURL, mustJSON(l.Metadata), l.ExpiresAt, l.CreatedAt, l.Reference, l.AcceptPartial, l.MinPartial, l.ReminderDays,
			l.RemindBeforeExpiry, l.AmountType, l.MinAmount, l.MaxAmount, l.Presets, planJSON(l.TransferPlan)); err != nil {
			if db.IsUniqueViolation(err, "payment_links_reference") {
				return apierr.Param("invalid_request", "reference", "a payment link with reference %q already exists", l.Reference)
			}
			return err
		}
		if err := idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), l.ID); err != nil {
			return err
		}
		if within != nil {
			if err := within(ctx, tx, l.ID); err != nil {
				return err
			}
		}
		notified, err := s.notifyCustomer(ctx, tx, t.Name, l, p.CustomerNotify, false)
		if err != nil {
			return err
		}
		if err := s.scheduleReminder(ctx, tx, l); err != nil {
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

// notifyCustomer sends a link to its customer, in the caller's transaction: by e-mail to
// customer_notify.email (live links only: test addresses are often made up), and by SMS or WhatsApp to
// customer_notify.phone when the merchant's message endpoint asks for payment links. It reports
// whether either went.
func (s *Service) notifyCustomer(ctx context.Context, tx db.Tx, tenantName string, l *link, n *NotifyInput, reminder bool) (bool, error) {
	if n == nil {
		return false, nil
	}
	emailed, err := s.emailLink(ctx, tx, tenantName, l, n, reminder)
	if err != nil {
		return false, err
	}
	texted, err := s.messageLink(ctx, tx, tenantName, l, n, reminder)
	if err != nil || !emailed && !texted {
		return false, err
	}
	now := s.now()
	if emailed {
		l.EmailedAt = &now
	}
	if texted {
		l.MessagedAt = &now
	}
	_, err = tx.Exec(ctx, `UPDATE payment_links SET emailed_at = CASE WHEN $4 THEN $6 ELSE emailed_at END,
		messaged_at = CASE WHEN $5 THEN $6 ELSE messaged_at END WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
		l.ID, l.TenantID, l.Environment, emailed, texted, now)
	return err == nil, err
}

// lastSent is when the link was last sent to its customer, by e-mail or message (nil: never).
func (l *link) lastSent() *time.Time {
	switch {
	case l.EmailedAt == nil:
		return l.MessagedAt
	case l.MessagedAt == nil || l.EmailedAt.After(*l.MessagedAt):
		return l.EmailedAt
	}
	return l.MessagedAt
}

// messageLink queues the SMS or WhatsApp message of a link.
func (s *Service) messageLink(ctx context.Context, tx db.Tx, tenantName string, l *link, n *NotifyInput, reminder bool) (bool, error) {
	if n.Phone == "" || !s.engine.Messages.Enabled() {
		return false, nil
	}
	amount := l.Amount
	if l.AcceptPartial {
		amount = l.due()
	}
	shown := formatAmount(amount, l.Currency) // "INR 1,500.00" below: plain text keeps an SMS in the 7-bit alphabet
	if dec, err := sdk.FormatDecimal(amount, l.Currency); err == nil {
		shown = l.Currency + " " + dec
	}
	url := s.baseURL + "/pay/" + l.Token
	kind, lead := messages.KindPaymentLink, ""
	if reminder {
		kind, lead = messages.KindPaymentLinkReminder, "Reminder: "
	}
	text := lead + tenantName + " asks you to pay " + shown
	if l.chosen() {
		text = lead + tenantName + " invites you to pay an amount of your choice"
	}
	if l.Description != "" {
		text += " for " + l.Description
	}
	text += ". Pay securely: " + url
	vars := map[string]string{"merchant": tenantName, "amount": shown, "description": l.Description, "url": url}
	if l.ExpiresAt != nil {
		vars["expires_at"] = l.ExpiresAt.UTC().Format(time.RFC3339)
	}
	sent, err := s.engine.Messages.Send(ctx, tx, l.scope(), messages.Message{Kind: kind, To: n.Phone, ObjectType: "payment_link",
		ObjectID: l.ID, Text: text, Variables: vars})
	return sent > 0, err
}

// emailLink queues the e-mail of a link.
func (s *Service) emailLink(ctx context.Context, tx db.Tx, tenantName string, l *link, n *NotifyInput, reminder bool) (bool, error) {
	if n.Email == "" || l.Environment != "live" || !s.mail.Enabled() {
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
	amount := l.Amount
	if l.AcceptPartial {
		amount = l.due()
	}
	err := s.mail.PaymentLink(ctx, tx, notify.PaymentLink{To: n.Email, Tenant: tenantName, Amount: formatAmount(amount, l.Currency),
		Description: l.Description, URL: s.baseURL + "/pay/" + l.Token, ExpiresAt: l.ExpiresAt, Reminder: reminder,
		Partial: l.AcceptPartial, Total: formatAmount(l.Amount, l.Currency), Choice: l.chosen()})
	if errors.Is(err, notify.ErrRecipient) {
		return false, apierr.Invalid("customer_notify.email", "a valid email address is required")
	}
	return err == nil, err
}

// SendLink sends an active link to its customer again: by e-mail (live links) and by SMS or WhatsApp.
func (s *Service) SendLink(ctx context.Context, sc db.Scope, id string, actor *audit.Event) (*LinkObject, error) {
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
		if last := l.lastSent(); last != nil && s.now().Sub(*last) < linkEmailInterval {
			return apierr.New("rate_limited", "this payment link was sent at %s; it can be sent again an hour later", last.UTC().Format("15:04 MST"))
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
		if n.Email == "" && n.Phone == "" {
			return apierr.New("invalid_request", "the payment link has no customer_notify.email or phone; share its url instead")
		}
		sent, err := s.notifyCustomer(ctx, tx, t.Name, l, &n, false)
		if err != nil {
			return err
		}
		if !sent {
			return apierr.New("invalid_request", "nothing could be sent: test links are not e-mailed, this server may not send e-mail "+
				"(PAYMESH_EMAIL_TRANSPORT), and no message endpoint asks for payment links; share the link's url instead")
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
func (s *Service) ListLinks(ctx context.Context, sc db.Scope, pg httpx.Page, f LinkFilter) ([]LinkObject, bool, error) {
	out := []LinkObject{}
	var hasMore bool
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		q := `SELECT ` + linkCols + ` FROM payment_links WHERE tenant_id = $1 AND environment = $2`
		args := []any{sc.TenantID, sc.Environment}
		arg := func(v any) string {
			args = append(args, v)
			return fmt.Sprintf("$%d", len(args))
		}
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			q += ` AND (created_at, id) < (` + arg(at) + `, ` + arg(pg.StartingAfter) + `)`
		}
		now := s.now()
		switch f.Status { // as effectiveStatus shows it, before the expiry job has stored it
		case LinkActive:
			q += ` AND status = 'active' AND (expires_at IS NULL OR expires_at > ` + arg(now) + `)`
		case LinkExpired:
			q += ` AND (status = 'expired' OR status = 'active' AND expires_at <= ` + arg(now) + `)`
		case LinkInactive, LinkCompleted:
			q += ` AND status = ` + arg(f.Status)
		}
		if f.Reference != "" {
			q += ` AND reference = ` + arg(f.Reference)
		}
		if f.CreatedFrom != nil {
			q += ` AND created_at >= ` + arg(*f.CreatedFrom)
		}
		if f.CreatedTo != nil {
			q += ` AND created_at <= ` + arg(*f.CreatedTo)
		}
		if f.AcceptsPartial != nil {
			q += ` AND accept_partial = ` + arg(*f.AcceptsPartial)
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
		l, err = scanLink(tx.QueryRow(ctx, `UPDATE payment_links SET status = CASE WHEN status = 'active' THEN 'inactive' ELSE status END,
			version = version + CASE WHEN status = 'active' THEN 1 ELSE 0 END, next_reminder_at = NULL
			WHERE id = $1 AND tenant_id = $2 AND environment = $3 RETURNING `+linkCols,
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
	o, err := s.startLinkSession(ctx, token, "")
	if err != nil {
		return "", err
	}
	return o.URL, nil
}

// amount is what the customer typed on the page of a link paid in parts, in major units ("" for
// all that is due).
func (s *Service) startLinkSession(ctx context.Context, token, amount string) (*SessionObject, error) {
	l, err := s.linkByToken(ctx, token)
	if err != nil {
		return nil, err
	}
	if st := l.effectiveStatus(s.now()); st != LinkActive {
		return nil, &pageError{status: http.StatusGone, heading: "This payment link is no longer available", message: linkClosedText(st)}
	}
	pay := l.Amount
	if l.chosen() {
		if pay, err = typedAmount(l, amount, l.Amount); err != nil {
			return nil, err
		}
		if err := choiceAmount(l, pay); err != nil {
			return nil, err
		}
	}
	if l.AcceptPartial {
		if pay, err = typedAmount(l, amount, l.due()); err != nil {
			return nil, err
		}
		if err := partialAmount(l, pay); err != nil {
			return nil, err
		}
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
	return s.CreateSession(ctx, l.scope(), CreateSessionParams{Amount: pay, Currency: l.Currency,
		OrderID: l.ID + "_" + ids.Random(10), AllowedMethods: l.AllowedMethods, ReturnURL: l.ReturnURL, Description: l.Description,
		ExpiresIn: int(ttl / time.Second), Metadata: meta, paymentLinkID: l.ID, Transfers: l.TransferPlan})
}

// ungroup removes the digit-grouping commas of an amount typed on a link's page: 1,500.00 and
// 1,50,000 (lakh grouping). A comma that does not group digits is refused, since in much of the
// world it is the decimal separator: "1,50" must not become 150.
// typedAmount reads the amount a customer typed on a link's page, in major units with "." for
// decimals and commas only to group digits; def when they typed nothing.
func typedAmount(l *link, text string, def int64) (int64, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return def, nil
	}
	digits, ok := ungroup(text)
	v, err := sdk.ParseDecimal(digits, l.Currency)
	if !ok || err != nil {
		example, _ := sdk.FormatDecimal(def, l.Currency)
		return 0, linkAmountError("Enter an amount such as " + example + ".")
	}
	return v, nil
}

func ungroup(amount string) (string, bool) {
	whole, frac, dot := strings.Cut(amount, ".")
	groups := strings.Split(whole, ",")
	if len(groups) == 1 {
		return amount, true
	}
	first := strings.TrimLeft(groups[0], "+-")
	if len(first) < 1 || len(first) > 3 || len(groups[len(groups)-1]) != 3 {
		return "", false
	}
	for _, g := range groups[1 : len(groups)-1] {
		if len(g) != 2 && len(g) != 3 {
			return "", false
		}
	}
	out := strings.Join(groups, "")
	if dot {
		out += "." + frac
	}
	return out, true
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
	if err := requireSplit(r, len(p.Transfers) > 0); err != nil {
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
	f, err := linkFilter(r)
	if err != nil {
		return err
	}
	out, more, err := s.ListLinks(r.Context(), httpx.Scope(r), pg, f)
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
