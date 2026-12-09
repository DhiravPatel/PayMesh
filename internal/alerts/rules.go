package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/paymesh/paymesh/internal/anomaly"
	"github.com/paymesh/paymesh/internal/db"
)

// Severities.
const (
	warning  = "warning"
	critical = "critical"
)

// Thresholds of the spec (14 §14.3.3), and the floors that keep a handful of payments from raising
// an alert.
const (
	successWindow   = 15 * time.Minute
	successMin      = 200  // ended attempts, in the window and in the baseline
	successDrop     = 0.10 // percentage points / 100
	unknownWindow   = 15 * time.Minute
	unknownShare    = 0.005
	unknownMin      = 3
	unknownOld      = time.Hour
	dlqWindow       = 7 * 24 * time.Hour
	breakerFresh    = 5 * time.Minute // replicas publish an open breaker every 10 s (internal/healthsync)
	incidentsWindow = 24 * time.Hour
)

// rule finds one kind of problem. Its query returns tenant_id, environment, subject, level and
// details (jsonb) of everything that is wrong at $1.
type rule struct {
	kind     string
	title    string
	severity string
	// once: something that happened, not a state. The alert ends silently.
	once bool
	// ownersTold: the owners already get an e-mail of their own about it.
	ownersTold bool
	query      string
	args       func(now time.Time) []any
	summary    func(d map[string]any) string
	path       func(a *alert) string
}

// scopes is every active tenant's environments, for rules that look up one index range each.
const scopes = ` FROM tenants t CROSS JOIN (VALUES ('test'), ('live')) e(env) `

var rules = []rule{
	{
		kind: "breaker_open", title: "Provider unavailable", severity: critical,
		// An operator's override is a decision, not an incident.
		query: `SELECT h.tenant_id, h.environment, h.connection_id || ':' || h.method, 0,
				jsonb_build_object('connection_id', h.connection_id, 'connection', c.display_name, 'provider', c.adapter_code, 'method', h.method)
			FROM connection_health h JOIN provider_connections c ON c.id = h.connection_id AND c.tenant_id = h.tenant_id
			WHERE h.notified_state = 'open' AND h.override IS NULL AND h.updated_at > $1 AND c.status <> 'disabled'`,
		args: func(now time.Time) []any { return []any{now.Add(-breakerFresh)} },
		summary: func(d map[string]any) string {
			return fmt.Sprintf("%s is failing for %s payments, so new payments avoid it.", d["connection"], d["method"])
		},
		path: connectionPath,
	},
	{
		kind: "credentials_invalid", title: "Credentials rejected", severity: critical,
		query: `SELECT tenant_id, environment, id, 0, jsonb_build_object('connection_id', id, 'connection', display_name, 'provider', adapter_code)
			FROM provider_connections WHERE credentials_status = 'invalid' AND status <> 'disabled'`,
		summary: func(d map[string]any) string {
			return fmt.Sprintf("%s refuses the credentials of %s. Update them.", d["provider"], d["connection"])
		},
		path: connectionPath,
	},
	{
		kind: "success_rate_drop", title: "Success rate dropped", severity: warning,
		// Attempts the customer abandoned do not count (14 §14.3.1).
		query: `SELECT x.tenant_id, x.env, x.method, 0, jsonb_build_object('method', x.method, 'success_rate', round(x.s / x.n, 3),
				'usual_success_rate', round(b.s / b.n, 3), 'attempts', x.n)
			FROM (SELECT t.id AS tenant_id, e.env, r.*` + scopes + `
				CROSS JOIN LATERAL (SELECT method, sum(succeeded) AS s, sum(succeeded + failed) AS n FROM analytics_rollups
					WHERE tenant_id = t.id AND environment = e.env AND granularity = 'minute' AND bucket >= $1 AND kind = 'attempt'
					GROUP BY method) r
				WHERE t.status = 'active' AND r.n >= $3) x
			CROSS JOIN LATERAL (SELECT sum(succeeded) AS s, sum(succeeded + failed) AS n FROM analytics_rollups
				WHERE tenant_id = x.tenant_id AND environment = x.env AND granularity = 'hour' AND bucket = ANY($2::timestamptz[])
					AND kind = 'attempt' AND method = x.method) b
			WHERE b.n >= $3 AND b.s / b.n - x.s / x.n > $4::numeric`,
		args: func(now time.Time) []any {
			hours := make([]time.Time, 7) // the same hour of the last 7 days
			for i := range hours {
				hours[i] = now.Truncate(time.Hour).Add(-time.Duration(i+1) * 24 * time.Hour)
			}
			return []any{now.Add(-successWindow), hours, successMin, successDrop}
		},
		summary: func(d map[string]any) string {
			return fmt.Sprintf("%s payments succeed %s of the time, usually %s at this hour.", d["method"], percent(d["success_rate"]), percent(d["usual_success_rate"]))
		},
		path: func(*alert) string { return "/analytics" },
	},
	{
		kind: "unknown_outcomes", title: "Unknown payment outcomes", severity: warning,
		query: `SELECT u.tenant_id, u.environment, '', 0, jsonb_build_object('unknown', u.n, 'older_than_an_hour', u.old, 'oldest_at', u.oldest)
			FROM (SELECT tenant_id, environment, count(*) AS n, count(*) FILTER (WHERE created_at < $1) AS old,
					count(*) FILTER (WHERE created_at >= $2) AS recent, min(created_at) AS oldest
				FROM payment_attempts WHERE status = 'unknown' GROUP BY tenant_id, environment) u
			WHERE u.old > 0 OR (u.recent >= $3 AND u.recent > $4::numeric * (u.recent + (SELECT coalesce(sum(total), 0) FROM analytics_rollups r
				WHERE r.tenant_id = u.tenant_id AND r.environment = u.environment AND r.granularity = 'minute' AND r.bucket >= $2 AND r.kind = 'attempt')))`,
		args: func(now time.Time) []any {
			return []any{now.Add(-unknownOld), now.Add(-unknownWindow), unknownMin, unknownShare}
		},
		summary: func(d map[string]any) string {
			return fmt.Sprintf("The outcome is unknown for %s, %s older than an hour. PayMesh keeps asking the provider.",
				count(d["unknown"], "payment attempt"), count(d["older_than_an_hour"], ""))
		},
		path: func(*alert) string { return "/payments?outcome_uncertain=true" },
	},
	{
		kind: "webhook_delivery_failed", title: "Webhooks not delivered", severity: warning,
		query: `SELECT d.tenant_id, d.environment, d.endpoint_id, 0, jsonb_build_object('endpoint_id', d.endpoint_id, 'undelivered', d.n,
				'host', substring(w.url FROM '^[a-z]+://([^/?]+)'))
			FROM (SELECT tenant_id, environment, endpoint_id, count(*) AS n FROM webhook_deliveries
				WHERE status = 'dead' AND coalesce(last_attempt_at, created_at) > $1 GROUP BY tenant_id, environment, endpoint_id) d
			JOIN webhook_endpoints w ON w.id = d.endpoint_id AND w.tenant_id = d.tenant_id`,
		args: func(now time.Time) []any { return []any{now.Add(-dlqWindow)} },
		summary: func(d map[string]any) string {
			return fmt.Sprintf("PayMesh gave up sending %s to %s. Fix the endpoint and redeliver.", count(d["undelivered"], "event"), d["host"])
		},
		path: func(a *alert) string { return "/webhooks/" + a.Subject },
	},
	{
		kind: "reconciliation_discrepancy", title: "Reconciliation discrepancies", severity: warning,
		// An item without an amount difference is a payment missing on one side: no threshold applies.
		query: `SELECT x.tenant_id, x.environment, x.connection_id, 0, jsonb_build_object('connection_id', x.connection_id, 'connection', c.display_name,
				'run_id', x.run_id, 'discrepancies', x.n)
			FROM (SELECT i.tenant_id, i.environment, r.connection_id, max(i.run_id) AS run_id, count(*) AS n,
					sum(abs(i.amount_difference)) AS diff, count(*) FILTER (WHERE i.amount_difference IS NULL) AS whole
				FROM reconciliation_items i JOIN reconciliation_runs r ON r.id = i.run_id AND r.tenant_id = i.tenant_id
				WHERE i.status = 'open' AND i.outcome <> 'matched' GROUP BY i.tenant_id, i.environment, r.connection_id) x
			JOIN provider_connections c ON c.id = x.connection_id AND c.tenant_id = x.tenant_id
			JOIN tenants t ON t.id = x.tenant_id
			WHERE x.whole > 0 OR x.diff > coalesce((t.settings->>'reconciliation_alert_threshold')::bigint, 0)`,
		summary: func(d map[string]any) string {
			return fmt.Sprintf("%s of %s do not match PayMesh.", count(d["discrepancies"], "record"), d["connection"])
		},
		path: func(a *alert) string { return fmt.Sprintf("/reconciliation/%v", a.Details["run_id"]) },
	},
	{
		kind: "payout_failed", title: "Payout failed", severity: critical,
		// Ends when the provider pays, the merchant finds the money, or after two weeks.
		query: `SELECT s.tenant_id, s.environment, s.id, 0, jsonb_build_object('settlement_id', s.id, 'connection_id', s.connection_id,
				'connection', c.display_name, 'provider_settlement_id', s.provider_settlement_id)
			FROM settlements s JOIN provider_connections c ON c.id = s.connection_id AND c.tenant_id = s.tenant_id
			WHERE s.state = 'failed' AND s.state_at > $1 AND s.bank_status <> 'received'`,
		args: func(now time.Time) []any { return []any{now.AddDate(0, 0, -14)} },
		summary: func(d map[string]any) string {
			return fmt.Sprintf("%s could not pay out %s. Check your bank details at the provider.", d["connection"], d["provider_settlement_id"])
		},
		path: func(a *alert) string { return "/payouts/" + a.Subject },
	},
	{
		kind: "dispute_deadline", title: "Dispute deadline", severity: warning,
		// Sent 7, 3 and 1 days before the deadline.
		query: `SELECT tenant_id, environment, id, CASE WHEN evidence_due_by <= $1::timestamptz + interval '1 day' THEN 3
				WHEN evidence_due_by <= $1::timestamptz + interval '3 days' THEN 2 ELSE 1 END,
				jsonb_build_object('dispute_id', id, 'payment_id', payment_id, 'evidence_due_by', evidence_due_by)
			FROM disputes WHERE status IN ('needs_response','warning_needs_response') AND evidence_submitted_at IS NULL
				AND evidence_due_by > $1 AND evidence_due_by <= $1::timestamptz + interval '7 days'`,
		args: func(now time.Time) []any { return []any{now} },
		summary: func(d map[string]any) string {
			due := fmt.Sprint(d["evidence_due_by"])
			if t, err := time.Parse(time.RFC3339Nano, due); err == nil {
				due = t.UTC().Format("2 Jan 15:04 MST")
			}
			return fmt.Sprintf("Dispute %s needs your evidence by %s.", d["dispute_id"], due)
		},
		path: func(a *alert) string { return "/disputes/" + a.Subject },
	},
	paymentIncident("capture_failed", "Capture failed", "payment.capture_failed", "A capture of payment %s failed: the money has not arrived."),
	paymentIncident("duplicate_charge", "Customer charged twice", "payment.duplicate_detected", "The customer was charged twice for payment %s. Check that the duplicate is refunded."),
	auditIncident("refunded_twice", "Customer refunded twice", "payment.refunded_twice",
		"A refund of payment %s that the provider did not know has gone through after all, and it was made again. The customer probably got the money twice."),
	auditIncident("money_held", "Money still held", "payment.money_held",
		"The customer's money is still held for payment %s, which nobody will collect. PayMesh could not release it: void it in the provider's dashboard."),
	{
		kind: "refund_burst", title: "Unusual refunds", severity: critical, once: true, ownersTold: true,
		query: `SELECT t.id, e.env, '', 0, r.details` + scopes + `CROSS JOIN LATERAL (SELECT jsonb_build_object('refunds', details->'refunds',
					'usual_busy_hour', details->'usual_busy_hour') AS details
				FROM audit_events WHERE tenant_id = t.id AND action = '` + anomaly.ActionRefundBurst + `' AND environment = e.env AND created_at > $1
				ORDER BY created_at DESC LIMIT 1) r WHERE t.status = 'active'`,
		args: func(now time.Time) []any { return []any{now.Add(-time.Hour)} },
		summary: func(d map[string]any) string {
			return fmt.Sprintf("%s in an hour; a usual busy hour has %v. Check that your team made them.", count(d["refunds"], "refund"), d["usual_busy_hour"])
		},
		path: func(*alert) string { return "/refunds" },
	},
}

// paymentIncident alerts about a payment event of the last day.
func paymentIncident(kind, title, event, text string) rule {
	return rule{
		kind: kind, title: title, severity: critical, once: true,
		query: `SELECT t.id, e.env, o.object_id, 0, jsonb_build_object('payment_id', o.object_id)` + scopes + `CROSS JOIN LATERAL (
				SELECT DISTINCT object_id FROM outbox_events WHERE tenant_id = t.id AND environment = e.env AND type = $2 AND object_type <> 'webhook_test' AND created_at > $1) o
			WHERE t.status = 'active'`,
		args:    func(now time.Time) []any { return []any{now.Add(-incidentsWindow), event} },
		summary: func(d map[string]any) string { return fmt.Sprintf(text, d["payment_id"]) },
		path:    func(a *alert) string { return "/payments/" + a.Subject },
	}
}

// auditIncident alerts about a payment that the engine put in the audit log in the last day.
func auditIncident(kind, title, action, text string) rule {
	r := paymentIncident(kind, title, action, text)
	r.query = `SELECT t.id, e.env, o.object_id, 0, jsonb_build_object('payment_id', o.object_id)` + scopes + `CROSS JOIN LATERAL (
			SELECT DISTINCT object_id FROM audit_events WHERE tenant_id = t.id AND environment = e.env AND action = $2 AND created_at > $1) o
		WHERE t.status = 'active'`
	return r
}

func connectionPath(a *alert) string { return fmt.Sprintf("/providers/%v", a.Details["connection_id"]) }

// Kinds lists the alert kinds.
func Kinds() []string {
	out := make([]string, len(rules))
	for i := range rules {
		out[i] = rules[i].kind
	}
	return out
}

func ruleOf(kind string) *rule {
	for i := range rules {
		if rules[i].kind == kind {
			return &rules[i]
		}
	}
	return nil
}

func (r *rule) find(ctx context.Context, tx db.Tx, now time.Time) ([]*alert, error) {
	var args []any
	if r.args != nil {
		args = r.args(now)
	}
	rows, err := tx.Query(ctx, r.query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*alert
	for rows.Next() {
		a := &alert{Kind: r.kind, Severity: r.severity}
		var details []byte
		if err := rows.Scan(&a.Scope.TenantID, &a.Scope.Environment, &a.Subject, &a.Level, &details); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(details, &a.Details); err != nil {
			return nil, err
		}
		if a.Level >= 3 {
			a.Severity = critical
		}
		a.Summary = r.summary(a.Details)
		out = append(out, a)
	}
	return out, rows.Err()
}

func number(v any) float64 { f, _ := v.(float64); return f }

func percent(v any) string { return fmt.Sprintf("%.0f%%", math.Round(number(v)*100)) }

// count renders "1 event", "3 events", or the bare number without a noun.
func count(v any, noun string) string {
	n := int64(number(v))
	switch {
	case noun == "":
		return fmt.Sprint(n)
	case n == 1:
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
