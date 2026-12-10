package webhooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/registry"
)

// Inbound statuses (inbound_webhooks.status).
const (
	InboundReceived  = "received"  // stored, waiting for (re)processing
	InboundProcessed = "processed" // at least one observation applied
	InboundIgnored   = "ignored"   // only unknown/irrelevant event types
	InboundFailed    = "failed"    // parse failed 5 times, or processing kept failing
	InboundUnmatched = "unmatched" // observations matched no PayMesh object after bounded retries
)

// Inbound errors.
var (
	// ErrUnknownConnection: no such connection, provider mismatch, adapter missing, or
	// disabled for more than 7 days. Rendered as 404 without detail.
	ErrUnknownConnection = errors.New("webhooks: unknown connection")
	// ErrInvalidSignature wraps verification failures (sdk.ErrInvalidSignature,
	// sdk.ErrReplayWindow, sdk.ErrMissingSecret). Rendered as 401.
	ErrInvalidSignature = errors.New("webhooks: webhook signature invalid")
	// ErrTooLarge is returned for bodies above 1 MiB.
	ErrTooLarge = errors.New("webhooks: webhook body exceeds 1 MiB")
)

// inboundMeta is stored encrypted in inbound_webhooks.headers_enc: what ParseWebhook needs
// besides the body.
type inboundMeta struct {
	Headers    http.Header `json:"headers"`
	Query      string      `json:"query,omitempty"`
	Timestamp  time.Time   `json:"timestamp"`
	ReceivedAt time.Time   `json:"received_at"`
}

// handleInbound serves POST /hooks/{provider_code}/{connection_id} (07 §7.1).
func (s *Service) handleInbound(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, inboundBodyLimit))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			httpx.Error(w, r, apierr.New("payload_too_large", "webhook body exceeds %d bytes", inboundBodyLimit))
			return
		}
		httpx.Error(w, r, apierr.New("invalid_request", "could not read the request body"))
		return
	}
	in := sdk.WebhookInput{RawBody: body, Headers: r.Header.Clone(), ReceivedAt: s.now(), Query: r.URL.RawQuery}
	vw, err := s.receive(r.Context(), r.PathValue("provider_code"), r.PathValue("connection_id"), in)
	switch {
	case err == nil:
	case errors.Is(err, ErrUnknownConnection):
		httpx.Error(w, r, apierr.New("resource_missing", "no such webhook endpoint"))
		return
	case errors.Is(err, ErrInvalidSignature):
		httpx.Error(w, r, apierr.New("authentication_failed", "webhook signature verification failed"))
		return
	default:
		// Storage failed: a 5xx makes the provider retry later.
		httpx.Error(w, r, err)
		return
	}
	status := vw.AckStatus
	if status == 0 {
		status = http.StatusOK
	}
	if vw.AckBody != "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, vw.AckBody)
		return
	}
	w.WriteHeader(status)
}

// SandboxDeliver hands a simulated provider webhook to the real pipeline (verify, dedupe,
// store, enqueue) without HTTP. It matches adapters/all.SandboxDeliverFunc. A forged webhook
// returns an error wrapping ErrInvalidSignature; a duplicate returns nil.
func (s *Service) SandboxDeliver(ctx context.Context, connectionID string, in sdk.WebhookInput) error {
	if len(in.RawBody) > inboundBodyLimit {
		return ErrTooLarge
	}
	if in.ReceivedAt.IsZero() {
		in.ReceivedAt = s.now()
	}
	if in.Headers == nil {
		in.Headers = http.Header{}
	}
	_, err := s.receive(ctx, "", connectionID, in)
	return err
}

// receive locates the connection, verifies, dedupes and stores. providerCode "" skips the
// provider check (sandbox delivery, where the connection id alone is authoritative).
func (s *Service) receive(ctx context.Context, providerCode, connID string, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	c, err := s.locate(ctx, providerCode, connID)
	if err != nil {
		return sdk.VerifiedWebhook{}, err
	}
	// REQ-WHI-001: nothing in the body is read before verification succeeds.
	vw, err := s.verify(ctx, c, in)
	if err != nil {
		if errors.Is(err, sdk.ErrInvalidSignature) || errors.Is(err, sdk.ErrReplayWindow) || errors.Is(err, sdk.ErrMissingSecret) {
			s.countInvalid(c.AdapterCode)
			inboundTotal.With(c.AdapterCode, verifyReason(err)).Inc()
			// Security log without the body (07 §7.1.2).
			s.log.Warn("inbound webhook rejected", "provider", c.AdapterCode, "connection_id", c.ID, "tenant_id", c.TenantID,
				"reason", verifyReason(err), "body_bytes", len(in.RawBody))
			return sdk.VerifiedWebhook{}, fmt.Errorf("%w: %w", ErrInvalidSignature, err)
		}
		return sdk.VerifiedWebhook{}, fmt.Errorf("verify webhook: %w", err)
	}
	if s.staleSignedTime(vw) {
		// Older than any dedupe record kept for it: acknowledged like a duplicate (the provider
		// stops retrying), never stored or processed.
		s.inboundDup.Add(1)
		inboundTotal.With(c.AdapterCode, "stale").Inc()
		s.log.Warn("inbound webhook dropped: signed event time is past the dedupe horizon", "provider", c.AdapterCode,
			"connection_id", c.ID, "tenant_id", c.TenantID, "signed_at", vw.Timestamp)
		return vw, nil
	}
	dup, err := s.store(ctx, c, vw, in)
	if err != nil {
		return sdk.VerifiedWebhook{}, err
	}
	if dup {
		s.inboundDup.Add(1)
		inboundTotal.With(c.AdapterCode, "duplicate").Inc()
	} else {
		s.inboundOK.Add(1)
		inboundTotal.With(c.AdapterCode, "ok").Inc()
	}
	return vw, nil
}

// inboundTotal counts received webhooks by outcome: ok, duplicate, stale (a signed time past the
// dedupe horizon) or why verification failed (verifyReason).
var inboundTotal = metrics.Default.NewCounterVec(metrics.InboundWebhooksTotal,
	"Inbound provider webhooks of known connections, by provider and outcome.", "provider", "outcome")

func verifyReason(err error) string {
	switch {
	case errors.Is(err, sdk.ErrReplayWindow):
		return "replay_window"
	case errors.Is(err, sdk.ErrMissingSecret):
		return "secret_not_configured"
	}
	return "invalid_signature"
}

func (s *Service) countInvalid(provider string) {
	s.statsMu.Lock()
	s.invalidSigs[provider]++
	s.statsMu.Unlock()
}

// locate applies 07 §7.1.2 "Locate": the connection exists, matches the provider code, its
// adapter is in this build, and it is enabled or was disabled less than 7 days ago (so
// in-flight payments still resolve).
func (s *Service) locate(ctx context.Context, providerCode, connID string) (*registry.Conn, error) {
	if !strings.HasPrefix(connID, ids.Connection) || len(connID) > 80 {
		return nil, ErrUnknownConnection
	}
	c, err := s.reg.GetAny(ctx, connID)
	if errors.Is(err, registry.ErrNotFound) {
		return nil, ErrUnknownConnection
	}
	if err != nil {
		return nil, err
	}
	if (providerCode != "" && c.AdapterCode != providerCode) || c.Adapter == nil {
		return nil, ErrUnknownConnection
	}
	if c.Status == "disabled" && (c.DisabledAt == nil || c.DisabledAt.Before(s.now().Add(-recentlyDisabledHorizon))) {
		return nil, ErrUnknownConnection
	}
	return c, nil
}

// verify checks the signature with the current webhook secret and, when that fails, with every
// secret version still inside its rotation overlap (07 §7.1.2, 09 credential rotation).
func (s *Service) verify(ctx context.Context, c *registry.Conn, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	p := c.Adapter.Provider
	vw, err := p.VerifyWebhook(ctx, s.reg.SDKConn(c), in)
	if err == nil {
		return vw, nil
	}
	if !errors.Is(err, sdk.ErrInvalidSignature) && !errors.Is(err, sdk.ErrMissingSecret) {
		return vw, err // replay window or an operational error: another secret would not help
	}
	name := ""
	if c.Adapter.Manifest != nil {
		name = c.Adapter.Manifest.WebhookCredential()
	}
	if name == "" {
		return vw, err
	}
	var versions []*sdk.Secret
	if rerr := s.db.TenantRead(ctx, c.Scope(), func(tx db.Tx) error {
		var e error
		versions, e = s.vault.GetSecretVersions(ctx, tx, registry.SecretRef(c), name)
		return e
	}); rerr != nil {
		return vw, fmt.Errorf("load webhook secret versions: %w", rerr)
	}
	defer func() {
		for _, v := range versions {
			v.Close()
		}
	}()
	// The active version is tried again among them; HMAC is cheap and the vault does not
	// say which row is active.
	for _, v := range versions {
		pv, perr := p.VerifyWebhook(ctx, s.reg.WithCredential(c, name, v), in)
		if perr == nil {
			return pv, nil
		}
		if !errors.Is(perr, sdk.ErrInvalidSignature) {
			return pv, perr
		}
	}
	return vw, err
}

// dedupeKey normalises the adapter's dedupe key: a hash of the body when the provider has no
// event id, and a hash when the key is unreasonably long.
func dedupeKey(key string, body []byte) string {
	key = strings.TrimSpace(key)
	if key == "" {
		sum := sha256.Sum256(body)
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	if len(key) > 200 {
		sum := sha256.Sum256([]byte(key))
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	return key
}

func nullable(s string, n int) *string {
	s = truncate(strings.TrimSpace(s), n)
	if s == "" {
		return nil
	}
	return &s
}

// staleSignedTime reports a webhook whose Timestamp is older than the dedupe horizon. Adapters
// set Timestamp to a signed time when the scheme has one (a signed delivery timestamp, or a
// signed event time such as Razorpay's created_at) and to the receive time otherwise, so only
// a signed time can make a webhook stale. Its tombstone may already be gone, so a replay of it
// could not be told from a first delivery.
func (s *Service) staleSignedTime(vw sdk.VerifiedWebhook) bool {
	return !vw.Timestamp.IsZero() && vw.Timestamp.Before(s.now().Add(-s.tombstoneHorizon()))
}

// store inserts the dedupe row, encrypts body and metadata with the tenant's data key and
// enqueues processing, atomically. dup reports an existing (connection, dedupe key) row, or a
// tombstone left by the retention purge for that key (retention.go).
func (s *Service) store(ctx context.Context, c *registry.Conn, vw sdk.VerifiedWebhook, in sdk.WebhookInput) (bool, error) {
	sc := c.Scope()
	key := dedupeKey(vw.DedupeKey, in.RawBody)
	headers := vw.Headers
	if headers == nil {
		headers = in.Headers
	}
	meta, err := json.Marshal(inboundMeta{Headers: headers, Query: in.Query, Timestamp: vw.Timestamp, ReceivedAt: in.ReceivedAt})
	if err != nil {
		return false, err
	}
	body := vw.RawBody
	if body == nil {
		body = in.RawBody
	}
	dup := false
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		dup = false
		var id int64
		err := tx.QueryRow(ctx, `INSERT INTO inbound_webhooks (tenant_id, environment, connection_id, dedupe_key, event_type,
			provider_event_id, status, received_at) SELECT $1::text, $2::text, $3::text, $4::text, $5::text, $6::text, 'received', $7::timestamptz
			WHERE NOT EXISTS (SELECT 1 FROM inbound_webhook_tombstones t
				WHERE t.connection_id = $3 AND t.dedupe_key = $4 AND t.tenant_id = $1)
			ON CONFLICT (connection_id, dedupe_key) DO NOTHING RETURNING id`,
			sc.TenantID, sc.Environment, c.ID, key, nullable(vw.EventType, 200), nullable(vw.ProviderEventID, 200),
			in.ReceivedAt).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			dup = true
			return nil
		}
		if err != nil {
			return err
		}
		sid := strconv.FormatInt(id, 10)
		pEnc, err := s.vault.EncryptField(ctx, tx, sc, "inbound_webhooks", sid, "payload_enc", body)
		if err != nil {
			return err
		}
		hEnc, err := s.vault.EncryptField(ctx, tx, sc, "inbound_webhooks", sid, "headers_enc", meta)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE inbound_webhooks SET payload_enc = $2, headers_enc = $3 WHERE id = $1 AND tenant_id = $4 AND environment = $5`,
			id, pEnc, hEnc, sc.TenantID, sc.Environment); err != nil {
			return err
		}
		return jobs.Enqueue(ctx, tx, inboundJob(sc, id))
	})
	return dup, err
}

type inboundPayload struct {
	ID int64 `json:"id"`
}

func inboundJob(sc db.Scope, id int64) jobs.Spec {
	// The handler bounds its own retries (RetryAfter is not counted by the runner), so
	// max_attempts only guards against handler panics.
	return jobs.Spec{Kind: JobInboundProcess, TenantID: sc.TenantID, Environment: sc.Environment,
		Payload: inboundPayload{ID: id}, UniqueKey: "webhooks.inbound:" + strconv.FormatInt(id, 10), MaxAttempts: 10}
}

func (s *Service) processJob(ctx context.Context, j *jobs.Job) error {
	sc, ok := j.Scope()
	if !ok {
		return &jobs.Permanent{Err: errors.New("inbound webhook job without tenant scope")}
	}
	var p inboundPayload
	if err := j.Decode(&p); err != nil || p.ID <= 0 {
		return &jobs.Permanent{Err: errors.New("inbound webhook job without id")}
	}
	return s.ProcessInbound(ctx, sc, p.ID)
}

// failure kinds for bounded retries.
const (
	failParse = iota
	failUnmatched
	failOther
)

// ProcessInbound parses a stored webhook and applies its observations (07 §7.1.2 Process).
// It returns *jobs.RetryAfter when the row must be processed again later, nil when the row
// reached a final status (or was already final), and an error only when the row could not be
// read or updated.
func (s *Service) ProcessInbound(ctx context.Context, sc db.Scope, id int64) error {
	var (
		connID, status, key, evType, provEvID string
		attempts                              int
		body                                  []byte
		meta                                  inboundMeta
	)
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		var pEnc, hEnc []byte
		var et, pe *string
		if err := tx.QueryRow(ctx, `SELECT connection_id, status, attempts, dedupe_key, event_type, provider_event_id, payload_enc, headers_enc
			FROM inbound_webhooks WHERE id = $1 AND tenant_id = $2 AND environment = $3`, id, sc.TenantID, sc.Environment).
			Scan(&connID, &status, &attempts, &key, &et, &pe, &pEnc, &hEnc); err != nil {
			return db.NotFound(err)
		}
		if status != InboundReceived {
			return nil
		}
		if et != nil {
			evType = *et
		}
		if pe != nil {
			provEvID = *pe
		}
		sid := strconv.FormatInt(id, 10)
		var err error
		if body, err = s.vault.DecryptField(ctx, tx, sc, "inbound_webhooks", sid, "payload_enc", pEnc); err != nil {
			return err
		}
		mb, err := s.vault.DecryptField(ctx, tx, sc, "inbound_webhooks", sid, "headers_enc", hEnc)
		if err != nil {
			return err
		}
		if len(mb) > 0 {
			return json.Unmarshal(mb, &meta)
		}
		return nil
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil // purged by retention
	}
	if err != nil {
		return err
	}
	if status != InboundReceived {
		return nil
	}
	conn, err := s.reg.Get(ctx, sc, connID)
	if errors.Is(err, registry.ErrNotFound) {
		return s.finish(ctx, sc, id, InboundFailed, "connection no longer exists")
	}
	if err != nil {
		return s.fail(ctx, sc, id, attempts, failOther, err)
	}
	if conn.Adapter == nil {
		return s.finish(ctx, sc, id, InboundFailed, fmt.Sprintf("adapter %q is not available in this build", conn.AdapterCode))
	}
	vw := sdk.VerifiedWebhook{DedupeKey: key, ProviderEventID: provEvID, EventType: evType, Timestamp: meta.Timestamp,
		RawBody: body, Headers: meta.Headers}
	if vw.Headers == nil {
		vw.Headers = http.Header{}
	}
	obs, err := conn.Adapter.Provider.ParseWebhook(ctx, s.reg.SDKConn(conn), vw)
	if err != nil {
		return s.fail(ctx, sc, id, attempts, parseFailure(err), err)
	}
	applied := 0
	for _, o := range obs {
		if o.Ignored {
			continue
		}
		err := s.cfg.Apply(ctx, conn, o)
		if err == nil {
			applied++
			continue
		}
		// Observations already applied are applied again on retry; that is safe because
		// observation application is idempotent (same state machine as every other source).
		var ra *jobs.RetryAfter
		switch {
		case errors.As(err, &ra):
			return ra
		case s.cfg.IsUnmatched(err):
			return s.fail(ctx, sc, id, attempts, failUnmatched, err)
		default:
			return s.fail(ctx, sc, id, attempts, failOther, err)
		}
	}
	if applied == 0 {
		return s.finish(ctx, sc, id, InboundIgnored, "")
	}
	return s.finish(ctx, sc, id, InboundProcessed, "")
}

// parseFailure classifies a ParseWebhook error. An adapter that has to ask the provider while
// parsing (Adyen looks up a saved card) says that the provider could not answer yet with an
// AdapterError of a passing class; that is retried like any other passing failure, so it does not
// use up the few tries a malformed payload gets. The attempt counter is shared by every kind, and
// a parse budget spent on database errors once ended a payment's only success webhook.
func parseFailure(err error) int {
	var ae *sdk.AdapterError
	if errors.As(err, &ae) {
		switch ae.Class {
		case sdk.ErrTimeout, sdk.ErrConnect, sdk.ErrRateLimited, sdk.ErrProviderUnavailable:
			return failOther
		}
	}
	return failParse
}

// fail records a failed processing attempt and either schedules another (RetryAfter) or
// moves the row to its final status.
func (s *Service) fail(ctx context.Context, sc db.Scope, id int64, attempts, kind int, cause error) error {
	n := attempts + 1
	var final string
	var wait time.Duration
	switch kind {
	case failParse:
		if n >= maxParseAttempts {
			final = InboundFailed
		} else {
			wait = scheduleAt(parseBackoff, n)
		}
	case failUnmatched:
		if n >= len(unmatchedBackoff) {
			final = InboundUnmatched
		} else {
			wait = scheduleAt(unmatchedBackoff, n)
		}
	default:
		if n >= maxOtherAttempts {
			final = InboundFailed
		} else {
			wait = otherBackoff(n)
		}
	}
	msg := truncate(cause.Error(), 1000)
	ctx = context.WithoutCancel(ctx)
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE inbound_webhooks SET attempts = $2, last_error = $3,
			status = coalesce($4, status), processed_at = CASE WHEN $4::text IS NULL THEN processed_at ELSE $5 END
			WHERE id = $1 AND tenant_id = $6 AND environment = $7 AND status = 'received'`, id, n, msg, nullable(final, 20), s.now(), sc.TenantID, sc.Environment)
		return err
	})
	if err != nil {
		return err
	}
	if final != "" {
		s.log.Error("inbound webhook processing gave up", "tenant_id", sc.TenantID, "inbound_webhook_id", id,
			"status", final, "attempts", n, "error", msg)
		return nil
	}
	return &jobs.RetryAfter{After: wait, Reason: msg}
}

func (s *Service) finish(ctx context.Context, sc db.Scope, id int64, status, lastError string) error {
	ctx = context.WithoutCancel(ctx)
	return s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE inbound_webhooks SET status = $2, processed_at = $3, last_error = $4
			WHERE id = $1 AND tenant_id = $5 AND environment = $6 AND status = 'received'`, id, status, s.now(), nullable(lastError, 1000), sc.TenantID, sc.Environment)
		return err
	})
}

// SweepInbound re-enqueues stored webhooks still 'received' after 10 minutes whose job is
// missing, and marks failed those whose job was dead-lettered (handler panics), so no row
// stays pending silently. It returns the number of rows touched.
func (s *Service) SweepInbound(ctx context.Context) (int, error) {
	n := 0
	err := s.db.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT w.id, w.tenant_id, w.environment, j.id IS NOT NULL, coalesce(j.failed_at IS NOT NULL, false),
			coalesce(j.last_error, '')
			FROM inbound_webhooks w LEFT JOIN jobs j ON j.unique_key = 'webhooks.inbound:' || w.id::text
			WHERE w.status = 'received' AND w.received_at < $1 ORDER BY w.received_at LIMIT 500`, s.now().Add(-10*time.Minute))
		if err != nil {
			return err
		}
		type rec struct {
			id           int64
			tenant, env  string
			hasJob, dead bool
			lastErr      string
		}
		var recs []rec
		for rows.Next() {
			var r rec
			if err := rows.Scan(&r.id, &r.tenant, &r.env, &r.hasJob, &r.dead, &r.lastErr); err != nil {
				rows.Close()
				return err
			}
			recs = append(recs, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range recs {
			switch {
			case r.dead:
				msg := "processing job failed: " + truncate(r.lastErr, 900)
				if _, err := tx.Exec(ctx, `UPDATE inbound_webhooks SET status = 'failed', last_error = $2, processed_at = $3
					WHERE id = $1 AND status = 'received'`, r.id, msg, s.now()); err != nil {
					return err
				}
				n++
			case !r.hasJob:
				if err := jobs.EnqueueIfAbsent(ctx, tx, inboundJob(db.Scope{TenantID: r.tenant, Environment: r.env}, r.id)); err != nil {
					return err
				}
				n++
			}
		}
		return nil
	})
	return n, err
}
