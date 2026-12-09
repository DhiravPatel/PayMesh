package webhooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/tracing"
)

// Delivery statuses (IMPLEMENTATION_NOTES §6 webhook_delivery):
//
//	pending   created, not attempted yet
//	failed    the latest attempt failed; next_attempt_at is set while a retry is scheduled
//	succeeded delivered (a later failed manual redelivery does not undo this)
//	dead      retries exhausted, or the endpoint was disabled: the dead-letter queue (07 §7.2.3)
const (
	DeliveryPending   = "pending"
	DeliveryFailed    = "failed"
	DeliverySucceeded = "succeeded"
	DeliveryDead      = "dead"
)

// claimed is a delivery claimed for one attempt.
type claimed struct {
	ID          int64
	TenantID    string
	Environment string
	EndpointID  string
	EventID     string
	ObjectID    string
	// TraceContext is the event's stored traceparent ("" when none): the parent of the
	// webhooks.deliver span (15 §15.1.3).
	TraceContext string
}

func (c claimed) scope() db.Scope { return db.Scope{TenantID: c.TenantID, Environment: c.Environment} }

// failingConcurrency is the number of parallel deliveries to an endpoint whose latest delivery
// failed. Servers that hang keep every delivery for the full timeout; this way a few of them
// cannot occupy the pump. The first success lifts it.
const failingConcurrency = 2

// claimDeliveries claims up to n due deliveries with a lease (REQ-WHO-002) and reports whether
// more are due that have to wait for one in flight.
//
// Every endpoint with due deliveries gets its turn, so the backlog of one merchant does not
// delay the others. It honours each endpoint's max_concurrency across replicas (the endpoint
// rows are locked while counting in-flight deliveries) and orders per object on a best-effort
// basis: a delivery is not claimed while another delivery of the same object to the same
// endpoint is in flight or earlier in this batch, so a merchant usually sees an object's events
// in sequence. A failed delivery waits for its retry and never blocks later events (07 §7.2.1:
// ordering is best effort; sequence makes it checkable).
func (s *Service) claimDeliveries(ctx context.Context, n int) (out []claimed, more bool, err error) {
	if n <= 0 {
		return nil, false, nil
	}
	now := s.now()
	err = s.db.System(ctx, func(tx db.Tx) error {
		out, more = nil, false
		// The endpoints with open deliveries, one index probe each, and the first due ones of
		// each. The limit leaves room for deliveries that wait for another of their object.
		rows, err := tx.Query(ctx, `WITH RECURSIVE open(endpoint_id) AS (
				(SELECT endpoint_id FROM webhook_deliveries WHERE status IN ('pending','failed') ORDER BY endpoint_id LIMIT 1)
				UNION ALL
				SELECT (SELECT d.endpoint_id FROM webhook_deliveries d WHERE d.status IN ('pending','failed') AND d.endpoint_id > open.endpoint_id
					ORDER BY d.endpoint_id LIMIT 1)
				FROM open WHERE open.endpoint_id IS NOT NULL)
			SELECT d.id, d.tenant_id, d.environment, d.endpoint_id, d.event_id, coalesce(ev.object_id, ''), coalesce(ev.trace_context, '')
			FROM (SELECT q.*, row_number() OVER (PARTITION BY q.endpoint_id ORDER BY q.next_attempt_at, q.id) AS turn
				FROM open JOIN webhook_endpoints e ON e.id = open.endpoint_id AND e.status = 'active'
				CROSS JOIN LATERAL (SELECT id, tenant_id, environment, endpoint_id, event_id, next_attempt_at FROM webhook_deliveries
					WHERE endpoint_id = e.id AND status IN ('pending','failed') AND next_attempt_at <= $1
					  AND (claimed_until IS NULL OR claimed_until < $1)
					ORDER BY next_attempt_at, id LIMIT $2) q) d
			LEFT JOIN outbox_events ev ON ev.id = d.event_id
			ORDER BY d.turn, d.next_attempt_at, d.id LIMIT $3`, now, 4*s.cfg.MaxEndpointConcurrency, 8*n)
		if err != nil {
			return err
		}
		var cands []claimed
		var endpoints []string
		for rows.Next() {
			var c claimed
			if err := rows.Scan(&c.ID, &c.TenantID, &c.Environment, &c.EndpointID, &c.EventID, &c.ObjectID, &c.TraceContext); err != nil {
				rows.Close()
				return err
			}
			cands = append(cands, c)
			if !slices.Contains(endpoints, c.EndpointID) {
				endpoints = append(endpoints, c.EndpointID)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil || len(cands) == 0 {
			return err
		}
		slices.Sort(endpoints)
		// Serialise claimers per endpoint (sorted to avoid lock-order deadlocks).
		capRows, err := tx.Query(ctx, `SELECT id, max_concurrency, failing_since IS NOT NULL FROM webhook_endpoints WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE`, endpoints)
		if err != nil {
			return err
		}
		limit := map[string]int{}
		for capRows.Next() {
			var id string
			var m int
			var failing bool
			if err := capRows.Scan(&id, &m, &failing); err != nil {
				capRows.Close()
				return err
			}
			limit[id] = min(max(m, 1), s.cfg.MaxEndpointConcurrency)
			if failing {
				limit[id] = min(limit[id], failingConcurrency)
			}
		}
		capRows.Close()
		if err := capRows.Err(); err != nil {
			return err
		}
		inflight := map[string]int{}
		busy := map[string]bool{} // endpoint|object
		fl, err := tx.Query(ctx, `SELECT d.endpoint_id, coalesce(ev.object_id, '') FROM webhook_deliveries d
			LEFT JOIN outbox_events ev ON ev.id = d.event_id
			WHERE d.endpoint_id = ANY($1) AND d.claimed_until IS NOT NULL AND d.claimed_until >= $2`, endpoints, now)
		if err != nil {
			return err
		}
		for fl.Next() {
			var ep, obj string
			if err := fl.Scan(&ep, &obj); err != nil {
				fl.Close()
				return err
			}
			inflight[ep]++
			if obj != "" {
				busy[ep+"|"+obj] = true
			}
		}
		fl.Close()
		if err := fl.Err(); err != nil {
			return err
		}
		chosen := map[int64]claimed{}
		var ids []int64
		for _, c := range cands {
			key := c.EndpointID + "|" + c.ObjectID
			if len(ids) >= n || inflight[c.EndpointID] >= limit[c.EndpointID] || (c.ObjectID != "" && busy[key]) {
				more = true
				continue
			}
			inflight[c.EndpointID]++
			if c.ObjectID != "" {
				busy[key] = true
			}
			chosen[c.ID] = c
			ids = append(ids, c.ID)
		}
		if len(ids) == 0 {
			return nil
		}
		// The candidates were read before the endpoints were locked: another replica may have
		// taken some. SKIP LOCKED, because record locks a delivery first and its endpoint second.
		got, err := tx.Query(ctx, `UPDATE webhook_deliveries SET claimed_until = $2 WHERE id IN (
				SELECT id FROM webhook_deliveries WHERE id = ANY($1) AND status IN ('pending','failed') AND next_attempt_at <= $3
				  AND (claimed_until IS NULL OR claimed_until < $3) FOR UPDATE SKIP LOCKED) RETURNING id`, ids, now.Add(defaultLease), now)
		if err != nil {
			return err
		}
		mine := map[int64]bool{}
		for got.Next() {
			var id int64
			if err := got.Scan(&id); err != nil {
				got.Close()
				return err
			}
			mine[id] = true
		}
		got.Close()
		for _, id := range ids {
			if mine[id] {
				out = append(out, chosen[id])
			}
		}
		return got.Err()
	})
	return out, more, err
}

// DeliverDue claims one batch of due deliveries, attempts them concurrently and waits for
// them. It returns the number attempted (tests and operators; the worker uses the pump).
func (s *Service) DeliverDue(ctx context.Context) (int, error) {
	batch, _, err := s.claimDeliveries(ctx, s.cfg.PumpConcurrency)
	if err != nil {
		return 0, err
	}
	var wg sync.WaitGroup
	for _, c := range batch {
		wg.Add(1)
		go func(c claimed) {
			defer wg.Done()
			s.deliverClaimed(ctx, c)
		}(c)
	}
	wg.Wait()
	return len(batch), nil
}

// runDeliveryPump keeps up to PumpConcurrency deliveries in flight until the budget is spent,
// then waits for the in-flight ones (each bounded by the request timeout).
func (s *Service) runDeliveryPump(ctx context.Context) error {
	deadline := time.Now().Add(s.pumpBudget)
	sem := make(chan struct{}, s.cfg.PumpConcurrency)
	done := make(chan struct{}, 1) // a delivery ended since the last claim
	var wg sync.WaitGroup
	defer wg.Wait()
	for time.Now().Before(deadline) && ctx.Err() == nil && !s.stopping() {
		batch, more, err := s.claimDeliveries(ctx, cap(sem)-len(sem))
		if err != nil {
			return err
		}
		for _, c := range batch {
			sem <- struct{}{}
			wg.Add(1)
			go func(c claimed) {
				defer wg.Done()
				defer func() {
					<-sem
					select {
					case done <- struct{}{}:
					default:
					}
				}()
				s.deliverClaimed(ctx, c)
			}(c)
		}
		// Due deliveries that wait for a slot go out as soon as one is free.
		var next chan struct{}
		if more || len(sem) == cap(sem) {
			next = done
		}
		if !s.pauseOr(ctx, 500*time.Millisecond, next) {
			break
		}
	}
	return nil
}

// deliverClaimed performs one automatic attempt and records it. Errors are logged: the lease
// expires and the delivery is claimed again.
func (s *Service) deliverClaimed(ctx context.Context, c claimed) {
	defer func() {
		if p := recover(); p != nil {
			s.log.Error("webhook delivery panicked", "delivery_id", c.ID, "panic", p)
		}
	}()
	if _, err := s.attempt(ctx, c, false); err != nil {
		s.log.Error("webhook delivery attempt could not be recorded", "delivery_id", c.ID, "endpoint_id", c.EndpointID, "error", err)
	}
}

// attemptResult is the outcome of one HTTP attempt.
type attemptResult struct {
	StatusCode int
	Err        string
	Excerpt    string
	Duration   time.Duration
}

func (r attemptResult) ok() bool { return r.Err == "" && r.StatusCode >= 200 && r.StatusCode < 300 }

// attempt sends one delivery and records the result. manual attempts (test, redeliver) run
// whatever the endpoint status, do not consume the automatic retry budget and are marked
// manual in webhook_delivery_attempts.
func (s *Service) attempt(ctx context.Context, c claimed, manual bool) (*attemptResult, error) {
	sc := c.scope()
	var (
		ev      *storedEvent
		ep      *endpoint
		secrets [][]byte
		skip    bool
	)
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		ep, err = scanEndpoint(tx.QueryRow(ctx, `SELECT `+endpointColumns+` FROM webhook_endpoints WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			c.EndpointID, sc.TenantID, sc.Environment))
		if errors.Is(err, db.ErrNotFound) {
			skip = true // deleted meanwhile; its deliveries are gone with it
			return nil
		}
		if err != nil {
			return err
		}
		if !manual && ep.Status != EndpointActive {
			skip = true
			return nil
		}
		ev, err = scanEvent(tx.QueryRow(ctx, `SELECT `+eventColumns+` FROM outbox_events WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			c.EventID, sc.TenantID, sc.Environment))
		if errors.Is(err, db.ErrNotFound) {
			ev = nil
			return nil
		}
		if err != nil {
			return err
		}
		vs, err := s.vault.GetSecretVersions(ctx, tx, secretRef(sc, c.EndpointID), signingSecretField)
		if err != nil {
			return err
		}
		for _, v := range vs {
			secrets = append(secrets, append([]byte(nil), v.Bytes()...))
			v.Close()
		}
		return nil
	})
	defer func() {
		for _, b := range secrets {
			clear(b)
		}
	}()
	if err != nil {
		return nil, err
	}
	if skip {
		return nil, s.release(ctx, c)
	}
	ctx, span := startDeliverSpan(ctx, c, manual)
	defer span.End()
	var res attemptResult
	switch {
	case ev == nil:
		res.Err = "event no longer available (retention)"
		span.Fail("event_unavailable")
	case len(secrets) == 0:
		res.Err = "endpoint has no signing secret"
		span.Fail("no_signing_secret")
	default:
		res = s.send(ctx, ep, ev, secrets)
		traceResult(span, res)
	}
	if ev == nil && !manual {
		// Nothing can ever be sent: dead-letter immediately instead of retrying for 38 h.
		return &res, s.record(ctx, c, res, manual, true)
	}
	return &res, s.record(ctx, c, res, manual, false)
}

// startDeliverSpan starts the webhooks.deliver span. Its parent is the trace context stored
// on the outbox event (the request that caused the event), else the span in ctx (a manual
// redelivery request).
func startDeliverSpan(ctx context.Context, c claimed, manual bool) (context.Context, *tracing.Span) {
	if !tracing.Enabled() {
		return ctx, nil
	}
	return tracing.StartWith(ctx, "webhooks.deliver",
		tracing.Options{Kind: tracing.KindClient, Parent: tracing.Extract(c.TraceContext)},
		tracing.String(tracing.AttrTenantID, c.TenantID), tracing.String(tracing.AttrEnvironment, c.Environment),
		tracing.String(tracing.AttrWebhookEndpointID, c.EndpointID), tracing.Int64(tracing.AttrWebhookDeliveryID, c.ID),
		tracing.String(tracing.AttrEventID, c.EventID), tracing.Bool(tracing.AttrWebhookManual, manual))
}

// traceResult records the HTTP outcome (status code or a transport failure class; never the
// URL, the error text or the response).
func traceResult(span *tracing.Span, res attemptResult) {
	if span == nil {
		return
	}
	if res.StatusCode > 0 {
		span.SetAttr(tracing.Int(tracing.AttrHTTPStatusCode, res.StatusCode))
	}
	switch {
	case res.ok():
	case res.StatusCode > 0:
		span.Fail(strconv.Itoa(res.StatusCode))
	default:
		span.Fail("transport")
	}
}

// send performs the HTTP request.
func (s *Service) send(ctx context.Context, ep *endpoint, ev *storedEvent, secrets [][]byte) attemptResult {
	var res attemptResult
	u, err := validateURL(ep.URL, ep.Environment, s.cfg.AllowPrivate)
	if err != nil {
		res.Err = "url not allowed: " + err.Error()
		return res
	}
	body, err := ev.render(ep.APIVersion).body()
	if err != nil {
		res.Err = "could not render event"
		return res
	}
	ts := s.now().Unix()
	ctx, cancel := context.WithTimeout(ctx, s.cfg.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		res.Err = "invalid url"
		return res
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set(HeaderEventID, ev.ID)
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(HeaderSignature, SignatureHeader(secrets, ts, body))
	start := time.Now()
	resp, err := s.client.Do(req)
	if err != nil {
		res.Duration = time.Since(start)
		res.Err = describeError(err)
		return res
	}
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, responseReadLimit))
	_ = resp.Body.Close()
	res.Duration = time.Since(start)
	res.StatusCode = resp.StatusCode
	res.Excerpt = excerpt(raw)
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		res.Err = fmt.Sprintf("HTTP %d: redirects are not followed", resp.StatusCode)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		res.Err = fmt.Sprintf("HTTP %d", resp.StatusCode)
	case rerr != nil && !errors.Is(rerr, io.EOF):
		// A 2xx is a success even if the body could not be read completely.
		s.log.Debug("webhook response body read failed", "endpoint_id", ep.ID, "error", rerr)
	}
	return res
}

// describeError turns transport errors into short, merchant-safe messages.
func describeError(err error) string {
	var ne net.Error
	var dnsErr *net.DNSError
	var opErr *net.OpError
	switch {
	case errors.Is(err, ErrBlockedAddress):
		return "destination address not allowed (private, loopback or reserved)"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.As(err, &dnsErr):
		return "dns resolution failed"
	case strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:"):
		return "tls error: " + lastLine(err)
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return "connection failed: " + lastLine(err)
	}
	return "request failed: " + lastLine(err)
}

func lastLine(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 && i+2 < len(s) {
		s = s[i+2:]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// excerpt redacts a response body and keeps its first 1 KiB (07 §7.2.3), as valid UTF-8 text.
func excerpt(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	s := sdk.RedactJSON(b)
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "�")
	if len(s) > responseExcerptLimit {
		cut := responseExcerptLimit
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return s
}

// release gives a claim back without recording an attempt (endpoint paused or deleted).
func (s *Service) release(ctx context.Context, c claimed) error {
	ctx = context.WithoutCancel(ctx)
	return s.db.Tenant(ctx, c.scope(), func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET claimed_until = NULL WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			c.ID, c.TenantID, c.Environment)
		return err
	})
}

// record stores the attempt and moves the delivery and endpoint state.
func (s *Service) record(ctx context.Context, c claimed, res attemptResult, manual, deadNow bool) error {
	ctx = context.WithoutCancel(ctx)
	now := s.now()
	sc := c.scope()
	var disabled *endpoint
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		disabled = nil
		var status string
		var attemptCount int
		err := tx.QueryRow(ctx, `SELECT status, attempt_count FROM webhook_deliveries WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR UPDATE`,
			c.ID, sc.TenantID, sc.Environment).Scan(&status, &attemptCount)
		if err != nil {
			return db.NotFound(err)
		}
		var automatic int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM webhook_delivery_attempts WHERE delivery_id = $1 AND tenant_id = $2 AND environment = $3 AND NOT manual`,
			c.ID, sc.TenantID, sc.Environment).Scan(&automatic); err != nil {
			return err
		}
		attemptNo := attemptCount + 1
		var code *int
		if res.StatusCode > 0 {
			code = &res.StatusCode
		}
		var errText *string
		if res.Err != "" {
			e := truncate(res.Err, 500)
			errText = &e
		}
		ms := int(res.Duration.Milliseconds())
		if _, err := tx.Exec(ctx, `INSERT INTO webhook_delivery_attempts (delivery_id, tenant_id, environment, attempt, status_code, error,
			response_excerpt, duration_ms, manual, created_at) VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8,$9,$10)`,
			c.ID, c.TenantID, c.Environment, attemptNo, code, errText, res.Excerpt, ms, manual, now); err != nil {
			return err
		}
		var next *time.Time
		newStatus := status
		var deliveredAt *time.Time
		switch {
		case res.ok():
			newStatus, deliveredAt = DeliverySucceeded, &now
		case status == DeliverySucceeded:
			// Already delivered once (a manual redelivery failed): keep succeeded.
		case manual:
			if status != DeliveryDead {
				newStatus = DeliveryFailed
			}
			// Keep any scheduled automatic retry.
			var cur *time.Time
			if err := tx.QueryRow(ctx, `SELECT next_attempt_at FROM webhook_deliveries WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				c.ID, sc.TenantID, sc.Environment).Scan(&cur); err != nil {
				return err
			}
			if status != DeliveryDead {
				next = cur
			}
		case status == DeliveryDead:
			// Dead-lettered while this attempt was in flight (endpoint disabled): stay dead.
		default:
			automatic++
			if deadNow || automatic >= s.cfg.MaxAttempts {
				newStatus = DeliveryDead
			} else {
				newStatus = DeliveryFailed
				t := now.Add(retryDelay(automatic, s.cfg.Rand))
				next = &t
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET status = $2, attempt_count = $3, next_attempt_at = $4,
			claimed_until = NULL, last_status_code = $5, last_error = $6, last_response_excerpt = NULLIF($7,''),
			last_duration_ms = $8, last_attempt_at = $9, delivered_at = coalesce($10, delivered_at) WHERE id = $1 AND tenant_id = $11 AND environment = $12`,
			c.ID, newStatus, attemptNo, next, code, errText, res.Excerpt, ms, now, deliveredAt, sc.TenantID, sc.Environment); err != nil {
			return err
		}
		db.AfterCommit(tx, func() { s.countDelivery(res.ok(), newStatus) })
		if res.ok() {
			_, err := tx.Exec(ctx, `UPDATE webhook_endpoints SET last_success_at = $2, failing_since = NULL
				WHERE id = $1 AND tenant_id = $4 AND environment = $5 AND (failing_since IS NOT NULL OR last_success_at IS NULL OR last_success_at < $3)`,
				c.EndpointID, now, now.Add(-time.Minute), sc.TenantID, sc.Environment)
			return err
		}
		if res.Err == "event no longer available (retention)" {
			return nil // not the endpoint's fault
		}
		if manual {
			return nil // a test before the receiver is ready says nothing about its reliability
		}
		if _, err := tx.Exec(ctx, `UPDATE webhook_endpoints SET failing_since = $2 WHERE id = $1 AND tenant_id = $3 AND environment = $4 AND failing_since IS NULL`,
			c.EndpointID, now, sc.TenantID, sc.Environment); err != nil {
			return err
		}
		// Auto-disable after DisableAfter without any successful delivery (07 §7.2.3), once a delivery
		// has used up its retries: on a quiet endpoint the last failure can be days old.
		if newStatus != DeliveryDead {
			return nil
		}
		e, err := scanEndpoint(tx.QueryRow(ctx, `UPDATE webhook_endpoints SET status = 'disabled', disabled_reason = $3
			WHERE id = $1 AND tenant_id = $4 AND environment = $5 AND status = 'active' AND failing_since IS NOT NULL AND failing_since <= $2
			RETURNING `+endpointColumns, c.EndpointID, now.Add(-s.cfg.DisableAfter), disableReason(s.cfg.DisableAfter), sc.TenantID, sc.Environment))
		if errors.Is(err, db.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		disabled = e
		_, err = audit.Write(ctx, tx, audit.Event{TenantID: c.TenantID, Environment: c.Environment, ActorType: audit.ActorSystem,
			Action: "webhook_endpoint.disabled", ObjectType: "webhook_endpoint", ObjectID: c.EndpointID,
			Details: map[string]any{"reason": *e.DisabledReason, "failing_since": fmtTime(*e.FailingSince)}})
		return err
	})
	if err != nil {
		return err
	}
	if disabled != nil {
		s.afterDisable(ctx, sc, disabled)
	}
	return nil
}

var deliveriesTotal = metrics.Default.NewCounterVec(metrics.WebhookDeliveriesTotal, "Webhook delivery attempts, by outcome.", "outcome")

// countDelivery counts one recorded attempt: succeeded, failed, or dead when no automatic retry
// follows because this delivery is (or already was) in the dead-letter queue.
func (s *Service) countDelivery(ok bool, status string) {
	outcome := DeliveryFailed
	switch {
	case ok:
		s.deliveriesOK.Add(1)
		outcome = DeliverySucceeded
	default:
		s.deliveriesFail.Add(1)
		if status == DeliveryDead {
			outcome = DeliveryDead
		}
	}
	deliveriesTotal.With(outcome).Inc()
}

func disableReason(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		return fmt.Sprintf("no successful delivery for %d days", int(d/(24*time.Hour)))
	}
	return fmt.Sprintf("no successful delivery for %s", d)
}

// afterDisable dead-letters the endpoint's outstanding deliveries (in its own transaction, so
// the disable never waits on claimers holding delivery rows) and notifies the owner.
func (s *Service) afterDisable(ctx context.Context, sc db.Scope, e *endpoint) {
	reason := "endpoint disabled"
	if e.DisabledReason != nil {
		reason += ": " + *e.DisabledReason
	}
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET status = 'dead', next_attempt_at = NULL, last_error = $2
			WHERE endpoint_id = $1 AND tenant_id = $3 AND environment = $4 AND status IN ('pending','failed')`, e.ID, reason, sc.TenantID, sc.Environment)
		return err
	})
	if err != nil {
		s.log.Error("could not dead-letter deliveries of a disabled endpoint", "endpoint_id", e.ID, "error", err)
	}
	s.log.Warn("webhook endpoint disabled automatically", "tenant_id", sc.TenantID, "environment", sc.Environment,
		"endpoint_id", e.ID, "reason", reason)
	if s.cfg.OnEndpointDisabled != nil {
		s.cfg.OnEndpointDisabled(ctx, sc, e.ID, e.URL, reason)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
