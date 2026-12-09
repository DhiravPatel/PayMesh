// Package notify sends PayMesh's e-mail: invitations, password reset links, security notices
// to users (ASVS V2.2.3, V2.5.5), webhook endpoint auto-disable notices (spec 07 §7.2.3) and
// unusual refund activity notices (ASVS V11.1.8) to tenant owners, and payment-link requests to
// customers (spec 04 §4.7 customer_notify).
//
// Delivery is durable and asynchronous: Enqueue (and the typed helpers) add a "notify.email"
// job inside the caller's transaction, so a notice is queued only if the change that caused it
// commits, and the worker sends it with the job queue's retries and backoff. The rendered
// message (recipient, subject and body, reset links included) is sealed with the vault before
// it is stored in the jobs table, so a database reader cannot use a queued reset link.
//
// Without a transport (PAYMESH_EMAIL_TRANSPORT=off) nothing is queued and callers carry on: the
// change itself is still audited.
package notify

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
)

// JobKind is the job that delivers one message.
const JobKind = "notify.email"

// maxAttempts bounds retries of one message (with the queue's exponential backoff, about a day).
const maxAttempts = 12

// Sealer encrypts queued messages (vault.SealGlobal / OpenGlobal: a fresh data key wrapped by
// the KEK, bound to purpose).
type Sealer interface {
	SealGlobal(ctx context.Context, purpose string, plaintext []byte) ([]byte, error)
	OpenGlobal(ctx context.Context, purpose string, blob []byte) ([]byte, error)
}

// Mailer queues and delivers messages. A nil *Mailer, or one without a Transport, is disabled:
// every method is then a no-op.
type Mailer struct {
	From      string // RFC 5322 From (PAYMESH_EMAIL_FROM)
	Transport Transport
	Sealer    Sealer
	// BaseURL is the public base URL links point to (PAYMESH_PUBLIC_BASE_URL).
	BaseURL string
	Log     *slog.Logger
	Now     func() time.Time
}

// Enabled reports whether messages are delivered.
func (m *Mailer) Enabled() bool { return m != nil && m.Transport != nil && m.Sealer != nil }

// Sends reports whether messages reach their recipient. The development transport Dir only
// writes them to files.
func (m *Mailer) Sends() bool {
	if !m.Enabled() {
		return false
	}
	_, files := m.Transport.(Dir)
	return !files
}

func (m *Mailer) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Mailer) log() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.Default()
}

// Link returns an absolute dashboard link (path starts with /).
func (m *Mailer) Link(path string) string { return strings.TrimRight(m.BaseURL, "/") + path }

// linkIn is Link for an object of an account and mode: the dashboard starts in test mode.
func (m *Mailer) linkIn(path, env, tenantID string) string {
	return m.Link(path + "?" + url.Values{"mode": {env}, "account": {tenantID}}.Encode())
}

type sealedMessage struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Text    string `json:"text"`
}

type jobPayload struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Sealed string `json:"sealed"`
}

// Purpose is what the sealed message of job id is bound to.
func Purpose(id string) string { return "notify-email:" + id }

// Enqueue queues msg inside tx. The recipient is validated now, so a bad address fails the
// caller's request instead of a background job.
func (m *Mailer) Enqueue(ctx context.Context, tx db.Tx, msg Message) error {
	if !m.Enabled() {
		return nil
	}
	to, err := recipient(msg.To)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(sealedMessage{To: to, Subject: msg.Subject, Text: msg.Text})
	if err != nil {
		return err
	}
	idb := make([]byte, 16)
	if _, err := rand.Read(idb); err != nil {
		return err
	}
	id := hex.EncodeToString(idb)
	sealed, err := m.Sealer.SealGlobal(ctx, Purpose(id), raw)
	if err != nil {
		return fmt.Errorf("notify: seal message: %w", err)
	}
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobKind, MaxAttempts: maxAttempts,
		Payload: jobPayload{ID: id, Kind: msg.Kind, Sealed: base64.StdEncoding.EncodeToString(sealed)}})
}

// Register adds the delivery handler to the worker. It is registered even when e-mail is off,
// so messages queued before the transport was turned off are dropped with a log line instead
// of piling up.
func (m *Mailer) Register(r *jobs.Runner) {
	r.Handle(JobKind, time.Minute, m.deliver)
}

func (m *Mailer) deliver(ctx context.Context, j *jobs.Job) error {
	var p jobPayload
	if err := j.Decode(&p); err != nil {
		return &jobs.Permanent{Err: fmt.Errorf("notify: payload: %w", err)}
	}
	if !m.Enabled() {
		m.log().Warn("e-mail delivery is off: queued message dropped", "kind", p.Kind, "job_id", j.ID)
		return nil
	}
	blob, err := base64.StdEncoding.DecodeString(p.Sealed)
	if err != nil {
		return &jobs.Permanent{Err: fmt.Errorf("notify: payload: %w", err)}
	}
	raw, err := m.Sealer.OpenGlobal(ctx, Purpose(p.ID), blob)
	if err != nil {
		return fmt.Errorf("notify: open queued message: %w", err) // KEK unavailable: retry
	}
	var sm sealedMessage
	if err := json.Unmarshal(raw, &sm); err != nil {
		return &jobs.Permanent{Err: fmt.Errorf("notify: message: %w", err)}
	}
	now := m.now()
	msg, err := build(m.From, Message{To: sm.To, Subject: sm.Subject, Text: sm.Text, Kind: p.Kind}, now, messageID(m.From, now))
	if err != nil {
		return &jobs.Permanent{Err: err}
	}
	if err := m.Transport.Send(ctx, envelopeFrom(m.From), sm.To, msg); err != nil {
		if errors.Is(err, ErrPermanent) {
			return &jobs.Permanent{Err: err}
		}
		return err
	}
	// The recipient is personal data: log the kind only.
	m.log().Info("e-mail sent", "kind", p.Kind, "job_id", j.ID)
	return nil
}
