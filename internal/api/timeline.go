package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/payments"
)

// timelineEntry is one line of the payment timeline (14 §14.2, IMPLEMENTATION_NOTES §6).
type timelineEntry struct {
	At        Time           `json:"at"`
	Kind      string         `json:"kind"`
	AttemptID string         `json:"attempt_id,omitempty"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details"`

	at  time.Time
	seq int
}

type timeline struct {
	PaymentID string          `json:"payment_id"`
	Entries   []timelineEntry `json:"entries"`
}

// timelineLimit bounds each source so a pathological payment cannot produce a huge response.
const timelineLimit = 500

// paymentTimeline assembles routing decisions, attempts, provider observations (status
// inquiries and inbound webhooks appear as observations with their source), outbox events,
// outbound webhook deliveries and refunds, in time order.
//
// Inbound webhook rows (inbound_webhooks) carry no reference to PayMesh objects (their payload
// is encrypted), so the timeline shows their effect — the attempt observation with source
// "webhook", kind inbound_webhook — rather than the raw rows.
func (s *Server) paymentTimeline(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "pay_")
	if err != nil {
		return err
	}
	ctx := r.Context()
	sc := httpx.Scope(r)
	pay, err := s.cfg.Payments.Get(ctx, sc, id, payments.Expand{Attempts: true, Refunds: true})
	if err != nil {
		return err
	}
	var entries []timelineEntry
	add := func(at time.Time, kind, attempt, msg string, details map[string]any) {
		if details == nil {
			details = map[string]any{}
		}
		entries = append(entries, timelineEntry{At: Time(at), Kind: kind, AttemptID: attempt, Message: msg, Details: details,
			at: at, seq: len(entries)})
	}

	add(pay.CreatedAt.Time, "event", "", fmt.Sprintf("Payment created (%d %s, order %s)", pay.Amount, pay.Currency, pay.OrderID),
		map[string]any{"status": "created"})
	for _, a := range pay.Attempts {
		if a.FailoverReason != "" {
			add(a.CreatedAt.Time, "failover", a.ID, fmt.Sprintf("Failover to %s: %s", a.Provider, humanize(a.FailoverReason)),
				map[string]any{"reason": a.FailoverReason, "connection_id": a.ConnectionID})
		}
		if a.ReattemptReason != "" { // 3DS re-attempt on the same connection: not a failover (06 §6.9.5)
			add(a.CreatedAt.Time, "attempt", a.ID, fmt.Sprintf("Re-attempt on %s with 3-D Secure: %s (not a failover)", a.Provider, humanize(a.ReattemptReason)),
				map[string]any{"reason": a.ReattemptReason, "connection_id": a.ConnectionID, "three_ds_requested": a.ThreeDSRequested})
		}
		add(a.CreatedAt.Time, "attempt", a.ID, fmt.Sprintf("Attempt %d %s created (ref %s)", a.Sequence, a.Provider, a.ProviderReference),
			map[string]any{"connection_id": a.ConnectionID, "provider": a.Provider, "sequence": a.Sequence})
		if a.RequestSentAt != nil {
			add(a.RequestSentAt.Time, "attempt", a.ID, fmt.Sprintf("Attempt %d %s request sent", a.Sequence, a.Provider),
				map[string]any{"reached_provider": a.ReachedProvider})
		}
		if a.CompletedAt != nil {
			msg := fmt.Sprintf("Attempt %d %s %s", a.Sequence, a.Provider, a.Status)
			if a.FailureCode != "" {
				msg += " (" + a.FailureCode + ")"
			}
			d := map[string]any{"status": a.Status, "reached_provider": a.ReachedProvider}
			if a.FailureCode != "" {
				d["failure_code"], d["failure_category"] = a.FailureCode, a.FailureCategory
			}
			if a.ProviderPaymentID != "" {
				d["provider_payment_id"] = a.ProviderPaymentID
			}
			add(a.CompletedAt.Time, "attempt", a.ID, msg, d)
		}
	}
	for _, rf := range pay.Refunds {
		msg := fmt.Sprintf("Refund %s of %d %s: %s", rf.ID, rf.Amount, rf.Currency, rf.Status)
		add(rf.CreatedAt.Time, "refund", "", msg, map[string]any{"refund_id": rf.ID, "status": rf.Status, "origin": rf.Origin})
	}

	err = s.cfg.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		// Routing decisions.
		rows, err := tx.Query(ctx, `SELECT id, result, created_at FROM routing_decisions WHERE payment_id = $1 AND tenant_id = $3
			ORDER BY created_at, id LIMIT $2`, id, timelineLimit, sc.TenantID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var did string
			var raw []byte
			var at time.Time
			if err := rows.Scan(&did, &raw, &at); err != nil {
				rows.Close()
				return err
			}
			msg, details := describeDecision(did, raw)
			add(at, "routing", "", msg, details)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		// Provider observations (webhooks, status inquiries, synchronous responses).
		rows, err = tx.Query(ctx, `SELECT o.attempt_id, o.source, o.state, o.applied, coalesce(o.reason,''), coalesce(o.failure_code,''),
				coalesce(o.provider_status_raw,''), o.observed_at, o.received_at
			FROM attempt_observations o JOIN payment_attempts a ON a.id = o.attempt_id
			WHERE a.payment_id = $1 AND a.tenant_id = $3 AND o.tenant_id = $3 ORDER BY o.id LIMIT $2`, id, timelineLimit, sc.TenantID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var att, source, state, reason, fcode, raw string
			var applied bool
			var observed, received time.Time
			if err := rows.Scan(&att, &source, &state, &applied, &reason, &fcode, &raw, &observed, &received); err != nil {
				rows.Close()
				return err
			}
			kind := "observation"
			switch source {
			case "webhook":
				kind = "inbound_webhook"
			case "status_inquiry":
				kind = "inquiry"
			}
			msg := fmt.Sprintf("Provider reported %s via %s", state, strings.ReplaceAll(source, "_", " "))
			if !applied {
				msg += " (no change"
				if reason != "" {
					msg += ": " + reason
				}
				msg += ")"
			}
			d := map[string]any{"source": source, "state": state, "applied": applied, "observed_at": Time(observed)}
			if reason != "" {
				d["reason"] = reason
			}
			if fcode != "" {
				d["failure_code"] = fcode
			}
			if raw != "" {
				d["provider_status"] = raw
			}
			add(received, kind, att, msg, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		// Events of the payment and its refunds, and their outbound deliveries.
		objects := []string{id}
		for _, rf := range pay.Refunds {
			objects = append(objects, rf.ID)
		}
		rows, err = tx.Query(ctx, `SELECT id, type, object_type, object_id, created_at FROM outbox_events
			WHERE tenant_id = $3 AND object_id = ANY($1) ORDER BY created_at, id LIMIT $2`, pgx.QueryExecModeCacheDescribe, objects, timelineLimit, sc.TenantID)
		if err != nil {
			return err
		}
		var eventIDs []string
		for rows.Next() {
			var eid, typ, ot, oid string
			var at time.Time
			if err := rows.Scan(&eid, &typ, &ot, &oid, &at); err != nil {
				rows.Close()
				return err
			}
			eventIDs = append(eventIDs, eid)
			add(at, "event", "", "Event "+typ, map[string]any{"event_id": eid, "type": typ, "object_type": ot, "object_id": oid})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(eventIDs) == 0 {
			return nil
		}
		rows, err = tx.Query(ctx, `SELECT d.event_id, ev.type, d.endpoint_id, e.url, d.status, d.attempt_count, d.last_status_code,
				d.last_duration_ms, d.created_at, d.last_attempt_at, d.delivered_at
			FROM webhook_deliveries d JOIN webhook_endpoints e ON e.id = d.endpoint_id JOIN outbox_events ev ON ev.id = d.event_id
			WHERE d.event_id = ANY($1) AND d.tenant_id = $3 ORDER BY d.id LIMIT $2`, eventIDs, timelineLimit, sc.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var eid, typ, endpoint, url, status string
			var attempts int
			var code, ms *int
			var created time.Time
			var lastAt, delivered *time.Time
			if err := rows.Scan(&eid, &typ, &endpoint, &url, &status, &attempts, &code, &ms, &created, &lastAt, &delivered); err != nil {
				return err
			}
			at := created
			if delivered != nil {
				at = *delivered
			} else if lastAt != nil {
				at = *lastAt
			}
			msg := fmt.Sprintf("Webhook %s → %s (%s", typ, url, status)
			if code != nil {
				msg += fmt.Sprintf(", HTTP %d", *code)
			}
			if ms != nil {
				msg += fmt.Sprintf(", %d ms", *ms)
			}
			msg += ")"
			d := map[string]any{"event_id": eid, "endpoint_id": endpoint, "status": status, "attempt_count": attempts}
			if code != nil {
				d["last_status_code"] = *code
			}
			add(at, "webhook_delivery", "", msg, d)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].at.Equal(entries[j].at) {
			return entries[i].at.Before(entries[j].at)
		}
		return entries[i].seq < entries[j].seq
	})
	if entries == nil {
		entries = []timelineEntry{}
	}
	httpx.OK(w, timeline{PaymentID: id, Entries: entries})
	return nil
}

// describeDecision renders a stored routing decision in plain language (14 §14.2).
func describeDecision(id string, raw []byte) (string, map[string]any) {
	var d struct {
		PolicyID      string `json:"policy_id"`
		PolicyVersion int    `json:"policy_version"`
		MatchedRule   string `json:"matched_rule"`
		Strategy      string `json:"strategy"`
		Candidates    []struct {
			ConnectionID string `json:"connection_id"`
			Provider     string `json:"provider"`
		} `json:"candidates"`
		Excluded []struct {
			ConnectionID string `json:"connection_id"`
			Reason       string `json:"reason"`
		} `json:"excluded"`
		Selected        string `json:"selected_connection_id"`
		ForcedByRequest bool   `json:"forced_by_request"`
	}
	details := map[string]any{"routing_decision_id": id}
	if err := json.Unmarshal(raw, &d); err != nil {
		return "Routing decision " + id, details
	}
	var b strings.Builder
	b.WriteString("Routing")
	if d.PolicyID != "" {
		fmt.Fprintf(&b, " policy %s v%d", d.PolicyID, d.PolicyVersion)
	}
	if d.MatchedRule != "" {
		fmt.Fprintf(&b, ", rule %q", d.MatchedRule)
	}
	if d.ForcedByRequest {
		b.WriteString(", connection forced by request")
	}
	var cands []string
	for _, c := range d.Candidates {
		cands = append(cands, c.Provider+" ("+c.ConnectionID+")")
	}
	if len(cands) > 0 {
		b.WriteString(", candidates: " + strings.Join(cands, ", "))
	} else {
		b.WriteString(", no eligible candidates")
	}
	var excl []string
	for _, e := range d.Excluded {
		excl = append(excl, e.ConnectionID+" excluded ("+humanize(e.Reason)+")")
	}
	if len(excl) > 0 {
		b.WriteString("; " + strings.Join(excl, ", "))
	}
	details["policy_id"], details["policy_version"], details["strategy"] = d.PolicyID, d.PolicyVersion, d.Strategy
	details["selected_connection_id"] = d.Selected
	details["candidates"], details["excluded"] = d.Candidates, d.Excluded
	return b.String(), details
}

func humanize(code string) string { return strings.ReplaceAll(code, "_", " ") }
