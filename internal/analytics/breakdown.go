package analytics

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Dimensions are what a breakdown splits payments by. The method details (card network and type,
// issuer country, UPI app, bank, wallet) are those the provider reported on the payment's latest
// attempt. failure_code and failure_category split the failed payments only.
var Dimensions = []string{"method", "provider", "connection", "source", "channel", "card_network", "card_type", "card_country",
	"upi_app", "bank", "wallet", "failure_code", "failure_category", "hour_of_day", "day_of_week", "weekday_hour"}

// dimensionKey is the SQL of each dimension's key over payments p, attempts a, checkout sessions
// cs and connections pc; $6 is the account's time zone.
var dimensionKey = map[string]string{
	"method":           `coalesce(p.method_type, '')`,
	"provider":         `coalesce(pc.adapter_code, '')`,
	"connection":       `coalesce(p.selected_connection_id, '')`,
	"source":           sourceKey,
	"channel":          `coalesce(p.channel, '')`,
	"card_network":     `lower(coalesce(a.method_details->>'card_network', a.method_details->>'card_brand', ''))`,
	"card_type":        `lower(coalesce(a.method_details->>'card_type', ''))`,
	"card_country":     `upper(coalesce(a.method_details->>'card_issuer_country', ''))`,
	"upi_app":          `lower(coalesce(a.method_details->>'upi_app', ''))`,
	"bank":             `upper(coalesce(nullif(a.method_details->>'bank_code', ''), a.method_details->>'payer_bank', ''))`,
	"wallet":           `lower(coalesce(a.method_details->>'wallet', ''))`,
	"failure_code":     `coalesce(nullif(p.failure_code, ''), a.failure_code, 'unknown')`,
	"failure_category": `coalesce(a.failure_category, 'unknown')`,
	"hour_of_day":      `extract(hour FROM p.created_at AT TIME ZONE $6)::int::text`,
	"day_of_week":      `extract(isodow FROM p.created_at AT TIME ZONE $6)::int::text`,
	"weekday_hour":     `extract(isodow FROM p.created_at AT TIME ZONE $6)::int::text || '-' || extract(hour FROM p.created_at AT TIME ZONE $6)::int::text`,
}

// sourceKey is how a payment was made: a subscription's charge, another mandate execution, a payment
// link or page, a checkout session, a saved method or the API.
const sourceKey = `CASE
	WHEN EXISTS (SELECT 1 FROM subscription_charges sch WHERE sch.tenant_id = p.tenant_id AND sch.payment_id = p.id) THEN 'subscription'
	WHEN p.mandate_id IS NOT NULL THEN 'mandate'
	WHEN cs.subscription_charge_id IS NOT NULL THEN 'subscription'
	WHEN cs.payment_link_id IS NOT NULL THEN 'payment_link'
	WHEN cs.payment_page_id IS NOT NULL THEN 'payment_page'
	WHEN p.checkout_session_id IS NOT NULL THEN 'checkout'
	WHEN p.token_id IS NOT NULL THEN 'saved_method'
	ELSE 'api' END`

// failureDimension reports whether a dimension splits failed payments only.
func failureDimension(d string) bool { return d == "failure_code" || d == "failure_category" }

// timeDimension reports whether a dimension is a time of day or week; its rows are in key order
// and complete.
func timeDimension(d string) bool {
	return d == "hour_of_day" || d == "day_of_week" || d == "weekday_hour"
}

// BreakdownRow is one value of the dimension.
type BreakdownRow struct {
	Key string `json:"key"`
	// Label is a name for the key where PayMesh has one: a connection's display name, a weekday.
	Label     string `json:"label,omitempty"`
	Provider  string `json:"provider,omitempty"` // connection rows
	Payments  int64  `json:"payments"`
	Succeeded int64  `json:"succeeded"`
	Failed    int64  `json:"failed"`
	// SuccessRate is succeeded / payments that reached a provider and ended.
	SuccessRate  float64 `json:"success_rate"`
	GrossVolume  int64   `json:"gross_volume"`
	FailedAmount int64   `json:"failed_amount"` // amount of the failed payments
	// AverageOrderValue is gross_volume / succeeded, rounded down.
	AverageOrderValue int64   `json:"average_order_value"`
	PaymentShare      float64 `json:"payment_share"` // of all payments (failed payments for failure dimensions)
	VolumeShare       float64 `json:"volume_share"`  // of the gross volume
	ended             int64
}

// Breakdown is GET /v1/admin/analytics/breakdown.
type Breakdown struct {
	Object    string         `json:"object"`
	Dimension string         `json:"dimension"`
	Currency  string         `json:"currency"`
	Timezone  string         `json:"timezone"`
	From      stamp.Time     `json:"from"`
	To        stamp.Time     `json:"to"`
	Rows      []BreakdownRow `json:"rows"`
	// Other sums the rows past the limit, when there are any.
	Other *BreakdownRow `json:"other,omitempty"`
	Label string        `json:"label"`
}

var weekdays = []string{"", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}

// Breakdown splits the payments created in [from, to) in a currency by a dimension.
func (s *Service) Breakdown(ctx context.Context, sc db.Scope, dimension string, p BusinessParams) (*Breakdown, error) {
	keySQL, ok := dimensionKey[dimension]
	if !ok {
		return nil, apierr.Invalid("dimension", "dimension must be one of %s", strings.Join(Dimensions, ", "))
	}
	if err := checkRange(p.From, p.To); err != nil {
		return nil, err
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 20
	}
	out := &Breakdown{Object: "analytics_breakdown", Dimension: dimension, From: stamp.At(p.From), To: stamp.At(p.To), Rows: []BreakdownRow{},
		Label: RecordsLabel}
	var rows []*BreakdownRow
	err := s.businessRead(ctx, sc, p.Currency, func(tx db.Tx, loc *time.Location, cur string) error {
		out.Currency, out.Timezone = cur, loc.String()
		where := `p.tenant_id=$1 AND p.environment=$2 AND p.currency=$3 AND p.created_at >= $4 AND p.created_at < $5`
		if failureDimension(dimension) {
			where += ` AND p.status = 'failed'`
		}
		joins := ` LEFT JOIN payment_attempts a ON a.id = p.current_attempt_id`
		if dimension == "source" {
			joins += ` LEFT JOIN checkout_sessions cs ON cs.id = p.checkout_session_id`
		}
		if dimension == "provider" {
			joins += ` LEFT JOIN provider_connections pc ON pc.id = p.selected_connection_id`
		}
		args := []any{sc.TenantID, sc.Environment, cur, p.From, p.To}
		if timeDimension(dimension) {
			args = append(args, loc.String()) // $6
		}
		q, err := tx.Query(ctx, `SELECT `+keySQL+` AS k, count(*),
				count(*) FILTER (WHERE p.status = 'succeeded'), count(*) FILTER (WHERE p.status = 'failed'),
				count(*) FILTER (WHERE p.status IN ('succeeded','failed','expired','cancelled') AND p.attempt_count > 0),
				coalesce(sum(p.amount_captured) FILTER (WHERE p.status = 'succeeded'), 0)::bigint,
				coalesce(sum(p.amount) FILTER (WHERE p.status = 'failed'), 0)::bigint
			FROM payments p`+joins+` WHERE `+where+` GROUP BY 1`, args...)
		if err != nil {
			return err
		}
		for q.Next() {
			r := &BreakdownRow{}
			if err := q.Scan(&r.Key, &r.Payments, &r.Succeeded, &r.Failed, &r.ended, &r.GrossVolume, &r.FailedAmount); err != nil {
				q.Close()
				return err
			}
			rows = append(rows, r)
		}
		q.Close()
		if err := q.Err(); err != nil {
			return err
		}
		if dimension != "connection" || len(rows) == 0 {
			return nil
		}
		var connIDs []string
		for _, r := range rows {
			connIDs = append(connIDs, r.Key)
		}
		c, err := tx.Query(ctx, `SELECT id, adapter_code, display_name FROM provider_connections WHERE id = ANY($1) AND tenant_id=$2 AND environment=$3`,
			connIDs, sc.TenantID, sc.Environment)
		if err != nil {
			return err
		}
		defer c.Close()
		byID := map[string]*BreakdownRow{}
		for _, r := range rows {
			byID[r.Key] = r
		}
		for c.Next() {
			var id, code, name string
			if err := c.Scan(&id, &code, &name); err != nil {
				return err
			}
			if r := byID[id]; r != nil {
				r.Provider, r.Label = code, name
			}
		}
		return c.Err()
	})
	if err != nil {
		return nil, err
	}
	if timeDimension(dimension) {
		rows = completeTimes(dimension, rows)
	}
	var payments, gross int64
	for _, r := range rows {
		payments += r.Payments
		gross += r.GrossVolume
	}
	for _, r := range rows {
		finish(r, payments, gross)
		if dimension == "day_of_week" {
			if n, err := strconv.Atoi(r.Key); err == nil && n >= 1 && n <= 7 {
				r.Label = weekdays[n]
			}
		}
	}
	if !timeDimension(dimension) {
		sort.SliceStable(rows, func(i, j int) bool {
			if rows[i].Payments != rows[j].Payments {
				return rows[i].Payments > rows[j].Payments
			}
			return rows[i].Key < rows[j].Key
		})
		if len(rows) > limit {
			other := &BreakdownRow{Key: "other"}
			for _, r := range rows[limit:] {
				other.Payments += r.Payments
				other.Succeeded += r.Succeeded
				other.Failed += r.Failed
				other.ended += r.ended
				other.GrossVolume += r.GrossVolume
				other.FailedAmount += r.FailedAmount
			}
			finish(other, payments, gross)
			out.Other = other
			rows = rows[:limit]
		}
	}
	for _, r := range rows {
		out.Rows = append(out.Rows, *r)
	}
	return out, nil
}

func finish(r *BreakdownRow, payments, gross int64) {
	r.SuccessRate = rate(r.Succeeded, r.ended)
	r.PaymentShare = rate(r.Payments, payments)
	r.VolumeShare = rate(r.GrossVolume, gross)
	if r.Succeeded > 0 {
		r.AverageOrderValue = r.GrossVolume / r.Succeeded
	}
}

// completeTimes returns every hour, weekday or weekday-hour in order, with zeros where there were no
// payments.
func completeTimes(dimension string, rows []*BreakdownRow) []*BreakdownRow {
	have := map[string]*BreakdownRow{}
	for _, r := range rows {
		have[r.Key] = r
	}
	var keys []string
	switch dimension {
	case "hour_of_day":
		for h := 0; h < 24; h++ {
			keys = append(keys, strconv.Itoa(h))
		}
	case "day_of_week":
		for d := 1; d <= 7; d++ {
			keys = append(keys, strconv.Itoa(d))
		}
	default:
		for d := 1; d <= 7; d++ {
			for h := 0; h < 24; h++ {
				keys = append(keys, fmt.Sprintf("%d-%d", d, h))
			}
		}
	}
	out := make([]*BreakdownRow, 0, len(keys))
	for _, k := range keys {
		if r := have[k]; r != nil {
			out = append(out, r)
		} else {
			out = append(out, &BreakdownRow{Key: k})
		}
	}
	return out
}
