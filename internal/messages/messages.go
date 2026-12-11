// Package messages sends customer messages by SMS or WhatsApp through the merchant's own provider.
//
// PayMesh does not contract an SMS or WhatsApp provider. The merchant registers a message endpoint
// per channel: an https URL of theirs that receives each message, signed like a webhook, and sends
// it with the provider they use (and, in India, under their DLT-registered templates). A message
// carries ready text for SMS and a template name with variables for WhatsApp. Payment links,
// subscription notices and receipts are sent this way when the customer has a phone number and the
// endpoint asks for that kind.
package messages

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
)

// Message kinds; an endpoint lists the kinds it wants.
const (
	KindPaymentLink           = "payment_link"
	KindPaymentLinkReminder   = "payment_link_reminder"
	KindSubscriptionApproval  = "subscription_approval"
	KindSubscriptionStarted   = "subscription_started"
	KindSubscriptionFailed    = "subscription_payment_failed"
	KindSubscriptionEnds      = "subscription_cancelled"
	KindSubscriptionContinues = "subscription_continues"
	KindSubscriptionPrice     = "subscription_price_change"
	KindReceipt               = "receipt"
	KindTest                  = "test"
)

// Kinds lists the kinds an endpoint can ask for.
var Kinds = []string{KindPaymentLink, KindPaymentLinkReminder, KindSubscriptionApproval, KindSubscriptionStarted, KindSubscriptionFailed,
	KindSubscriptionEnds, KindSubscriptionContinues, KindSubscriptionPrice, KindReceipt}

// Channels.
const (
	ChannelSMS      = "sms"
	ChannelWhatsApp = "whatsapp"
)

const (
	// JobSend delivers one message.
	JobSend = "messages.send"
	// maxPerHour bounds the messages of one environment: a leaked key must not turn the merchant's
	// SMS account into someone's spam relay.
	maxPerHour  = 1000
	maxAttempts = 12
	ownerType   = "message_endpoint"
	fieldURL    = "url"
	fieldSecret = "signing_secret"
	maxText     = 640 // four SMS segments
	maxVar      = 300
)

// e164 is a phone number in international format.
var e164 = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)

// Destinations checks and reaches merchant URLs (webhooks.Service): the address rules of webhook
// endpoints apply.
type Destinations interface {
	CheckURL(ctx context.Context, raw, environment string) (string, error)
	HTTPClient() *http.Client
	DescribeError(err error) string
}

// Service queues and delivers messages and serves the endpoint API.
type Service struct {
	DB    *db.DB
	Vault *vault.Vault
	Dest  Destinations
	Log   *slog.Logger
	Now   func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Message is a message to queue.
type Message struct {
	Kind       string
	To         string // the customer's phone number
	ObjectType string // payment_link, subscription, payment
	ObjectID   string
	Text       string            // ready to send as SMS
	Variables  map[string]string // for a WhatsApp template named after the kind
}

// Payload is what an endpoint receives (CustomerMessage in api/openapi.yaml).
type Payload struct {
	ID         string            `json:"id"`
	Object     string            `json:"object"`
	Kind       string            `json:"kind"`
	Channel    string            `json:"channel"`
	To         string            `json:"to"`
	Text       string            `json:"text"`
	Template   string            `json:"template"`
	Variables  map[string]string `json:"variables"`
	ObjectType string            `json:"object_type"`
	ObjectID   string            `json:"object_id"`
	Livemode   bool              `json:"livemode"`
	CreatedAt  string            `json:"created_at"`
}

// Enabled reports whether s can send at all.
func (s *Service) Enabled() bool { return s != nil && s.DB != nil && s.Vault != nil && s.Dest != nil }

// Send queues m, in the caller's transaction, to each active endpoint of sc that asks for its kind,
// and returns how many it queued. A phone number that is not in international format, or a reached
// hourly limit, sends nothing (and is logged): a message never fails the change that causes it.
func (s *Service) Send(ctx context.Context, tx db.Tx, sc db.Scope, m Message) (int, error) {
	if !s.Enabled() {
		return 0, nil
	}
	// A savepoint: a message that cannot be queued must not fail the link, subscription or payment
	// change it rides on.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return 0, err
	}
	n, err := s.send(ctx, sp, sc, m)
	if err != nil {
		s.log().Warn("customer message not queued", "kind", m.Kind, "object_id", m.ObjectID, "error", err)
		return 0, sp.Rollback(ctx)
	}
	return n, sp.Commit(ctx)
}

func (s *Service) send(ctx context.Context, tx db.Tx, sc db.Scope, m Message) (int, error) {
	if !s.Enabled() {
		return 0, nil
	}
	to := customers.NormalizePhone(m.To)
	if !e164.MatchString(to) {
		return 0, nil
	}
	rows, err := tx.Query(ctx, `SELECT id, channel FROM message_endpoints WHERE tenant_id = $1 AND environment = $2 AND status = 'active'
		AND $3 = ANY(kinds) ORDER BY channel`, sc.TenantID, sc.Environment, m.Kind)
	if err != nil {
		return 0, err
	}
	type ep struct{ id, channel string }
	var eps []ep
	for rows.Next() {
		var e ep
		if err := rows.Scan(&e.id, &e.channel); err != nil {
			rows.Close()
			return 0, err
		}
		eps = append(eps, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(eps) == 0 {
		return 0, err
	}
	now := s.now()
	var recent int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM customer_messages WHERE tenant_id = $1 AND environment = $2 AND created_at > $3`,
		sc.TenantID, sc.Environment, now.Add(-time.Hour)).Scan(&recent); err != nil {
		return 0, err
	}
	if recent+len(eps) > maxPerHour {
		s.log().Warn("customer message not sent: hourly limit reached", "tenant_id", sc.TenantID, "kind", m.Kind, "object_id", m.ObjectID)
		return 0, nil
	}
	vars := map[string]string{}
	for k, v := range m.Variables {
		vars[k] = clip(oneLine(v), maxVar)
	}
	n := 0
	for _, e := range eps {
		p := Payload{ID: ids.New(ids.CustomerMessage), Object: "customer_message", Kind: m.Kind, Channel: e.channel, To: to,
			Text: clip(plainText(m.Text), maxText), Template: m.Kind, Variables: vars, ObjectType: m.ObjectType, ObjectID: m.ObjectID,
			Livemode: sc.Environment == "live", CreatedAt: now.Format(time.RFC3339)}
		if err := s.queue(ctx, tx, sc, e.id, p, now, true); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// queue stores p for endpoint and, with job, the job that delivers it. A test message is delivered
// by its request alone: a job as well could post it a second time while the request's post is open.
func (s *Service) queue(ctx context.Context, tx db.Tx, sc db.Scope, endpoint string, p Payload, now time.Time, job bool) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	enc, err := s.Vault.EncryptField(ctx, tx, sc, "customer_messages", p.ID, "payload_enc", raw)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO customer_messages (id, tenant_id, environment, endpoint_id, channel, kind, object_type, object_id,
		to_masked, payload_enc, created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, p.ID, sc.TenantID, sc.Environment, endpoint,
		p.Channel, p.Kind, p.ObjectType, p.ObjectID, customers.MaskPhone(p.To), enc, now); err != nil {
		return err
	}
	if !job {
		return nil
	}
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobSend, TenantID: sc.TenantID, Environment: sc.Environment,
		Payload: map[string]string{"message_id": p.ID}, UniqueKey: JobSend + ":" + p.ID, MaxAttempts: maxAttempts})
}

// clip shortens s to n characters.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// plainText removes control characters other than newlines (as a space) and bidirectional
// controls from an SMS text: neither is in the GSM alphabet, and bidi controls can reorder how a
// URL is shown.
func plainText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case unicode.Is(unicode.Bidi_Control, r):
			return -1
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, strings.ReplaceAll(s, "\r\n", "\n"))
}

// oneLine makes a template variable one line: WhatsApp refuses template parameters with newlines,
// tabs or more than four spaces in a row.
func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Bidi_Control, r):
			return -1
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, s)), " ")
}

// DropQueued gives up the queued messages about objects (the payments, checkout sessions and
// subscriptions of a customer being erased): their content, with the phone number, goes; their
// record, with the masked number, stays. It works whether or not this server sends messages.
func DropQueued(ctx context.Context, tx db.Tx, sc db.Scope, objects []string, reason string) (int64, error) {
	if len(objects) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE customer_messages SET status = 'failed', payload_enc = NULL, last_error = $4
		WHERE tenant_id = $1 AND environment = $2 AND object_id = ANY($3) AND status = 'queued'`, sc.TenantID, sc.Environment, objects, reason)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// Register adds the delivery job to a worker.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobSend, time.Minute, s.handleSend)
}

func (s *Service) handleSend(ctx context.Context, j *jobs.Job) error {
	sc, ok := j.Scope()
	var p struct {
		MessageID string `json:"message_id"`
	}
	if !ok || j.Decode(&p) != nil || p.MessageID == "" {
		return &jobs.Permanent{Err: errors.New("messages.send job: bad payload")}
	}
	last := j.Attempts >= j.MaxAttempts
	problem, again, err := s.deliver(ctx, sc, p.MessageID)
	switch {
	case err != nil && !last:
		return err
	case err != nil:
		problem, again = "internal error", false
	}
	if problem == "" {
		return nil
	}
	if again && !last {
		return fmt.Errorf("messages: %s", problem)
	}
	return s.finish(ctx, sc, p.MessageID, "failed", problem)
}

// deliver posts one queued message. problem is empty when the endpoint accepted it; again says
// whether a retry may help.
func (s *Service) deliver(ctx context.Context, sc db.Scope, id string) (problem string, again bool, err error) {
	var status, endpoint, epStatus string
	var enc []byte
	var url, secret []byte
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT m.status, m.endpoint_id, m.payload_enc, coalesce(e.status, '')
			FROM customer_messages m LEFT JOIN message_endpoints e ON e.id = m.endpoint_id AND e.tenant_id = m.tenant_id
			WHERE m.id = $1 AND m.tenant_id = $2 AND m.environment = $3`, id, sc.TenantID, sc.Environment).Scan(&status, &endpoint, &enc, &epStatus); err != nil {
			return db.NotFound(err)
		}
		if status != "queued" || epStatus != "active" || len(enc) == 0 {
			return nil
		}
		u, err := s.Vault.GetSecret(ctx, tx, secretRef(sc, endpoint), fieldURL)
		if err != nil {
			return err
		}
		defer u.Close()
		url = bytes.Clone(u.Bytes())
		k, err := s.Vault.GetSecret(ctx, tx, secretRef(sc, endpoint), fieldSecret)
		if err != nil {
			return err
		}
		defer k.Close()
		secret = bytes.Clone(k.Bytes())
		return nil
	})
	if errors.Is(err, db.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	switch {
	case status != "queued":
		return "", false, nil
	case epStatus != "active":
		return "the message endpoint was removed or paused", false, nil
	}
	var body []byte
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		body, err = s.Vault.DecryptField(ctx, tx, sc, "customer_messages", id, "payload_enc", enc)
		return err
	}); err != nil {
		return "", false, err
	}
	now := s.now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, string(url), bytes.NewReader(body))
	if err != nil {
		return "the stored endpoint address is not a URL", false, nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", webhooks.UserAgent)
	req.Header.Set(webhooks.HeaderEventID, id)
	req.Header.Set(webhooks.HeaderTimestamp, strconv.FormatInt(now.Unix(), 10))
	req.Header.Set(webhooks.HeaderSignature, webhooks.SignatureHeader([][]byte{secret}, now.Unix(), body))
	resp, sendErr := s.Dest.HTTPClient().Do(req)
	switch {
	case sendErr != nil:
		problem, again = s.Dest.DescribeError(sendErr), true
	default:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			problem = "HTTP " + strconv.Itoa(resp.StatusCode)
			again = resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout
		}
	}
	// The result is stored even when ctx ended after the post (a job timeout, a test caller gone):
	// otherwise a delivered message would stay queued with its content.
	ctx = context.WithoutCancel(ctx)
	if err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE message_endpoints SET last_sent_at = CASE WHEN $4 = '' THEN $5 ELSE last_sent_at END,
			last_error = NULLIF($4, ''), last_error_at = CASE WHEN $4 = '' THEN NULL ELSE $5 END WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			endpoint, sc.TenantID, sc.Environment, problem, now)
		if err != nil {
			return err
		}
		if problem == "" {
			_, err = tx.Exec(ctx, `UPDATE customer_messages SET status = 'sent', sent_at = $4, payload_enc = NULL, attempts = attempts + 1, last_error = NULL
				WHERE id = $1 AND tenant_id = $2 AND environment = $3 AND status = 'queued'`, id, sc.TenantID, sc.Environment, now)
		} else {
			_, err = tx.Exec(ctx, `UPDATE customer_messages SET attempts = attempts + 1, last_error = $4
				WHERE id = $1 AND tenant_id = $2 AND environment = $3 AND status = 'queued'`, id, sc.TenantID, sc.Environment, problem)
		}
		return err
	}); err != nil { // the endpoint took the message: do not send it twice
		s.log().Warn("customer message result not stored", "message_id", id, "error", err)
	}
	return problem, again, nil
}

// finish gives a message up: it keeps its record, not its content.
func (s *Service) finish(ctx context.Context, sc db.Scope, id, status, problem string) error {
	return s.DB.Tenant(context.WithoutCancel(ctx), sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE customer_messages SET status = $4, last_error = $5, payload_enc = NULL
			WHERE id = $1 AND tenant_id = $2 AND environment = $3 AND status = 'queued'`, id, sc.TenantID, sc.Environment, status, problem)
		return err
	})
}

func secretRef(sc db.Scope, id string) vault.SecretRef {
	return vault.SecretRef{Scope: sc, OwnerType: ownerType, OwnerID: id}
}

func validKinds(list []string) ([]string, error) {
	if len(list) == 0 {
		return nil, errors.New("kinds must list at least one message kind")
	}
	var out []string
	for _, k := range list {
		if !slices.Contains(Kinds, k) {
			return nil, fmt.Errorf("unknown message kind %q", k)
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}
