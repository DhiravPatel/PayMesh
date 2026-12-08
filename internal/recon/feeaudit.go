package recon

import (
	"context"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/stamp"
)

// FeeLabel accompanies every fee audit: estimates come from configuration, not the provider.
const FeeLabel = "Estimated fees come from your configured fee schedules; actual fees come from provider reconciliation data."

// FeeAuditRow aggregates matched transactions of one segment (08 §8.9).
type FeeAuditRow struct {
	ConnectionID  string `json:"connection_id"`
	Provider      string `json:"provider,omitempty"`
	Method        string `json:"method,omitempty"`
	Currency      string `json:"currency"`
	N             int64  `json:"n"`
	ActualFees    int64  `json:"actual_fees"`
	EstimatedFees int64  `json:"estimated_fees"`
	// Drift is actual − estimated (positive: the provider charged more than configured).
	Drift int64 `json:"drift"`
}

// FeeAudit is the fee audit report. Rows are ordered by absolute drift, so the first rows are
// the top drifting segments.
type FeeAudit struct {
	Object       string        `json:"object"`
	From         stamp.Time    `json:"from"`
	To           stamp.Time    `json:"to"`
	ConnectionID string        `json:"connection_id,omitempty"`
	Rows         []FeeAuditRow `json:"rows"`
	Label        string        `json:"label"`
}

// FeeAudit reports actual versus estimated fees of matched transactions that occurred in
// [from, to). Each transaction counts once (its latest classification across runs).
func (s *Service) FeeAudit(ctx context.Context, sc db.Scope, connectionID string, from, to time.Time) (*FeeAudit, error) {
	out := &FeeAudit{Object: "fee_audit", From: stamp.At(from), To: stamp.At(to), ConnectionID: connectionID, Rows: []FeeAuditRow{}, Label: FeeLabel}
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `WITH latest AS (
				SELECT DISTINCT ON (i.subject) r.connection_id, i.details
				FROM reconciliation_items i JOIN reconciliation_runs r ON r.id = i.run_id
				WHERE i.tenant_id = $1 AND i.environment = $2 AND i.outcome IN ('matched','fee_mismatch')
				  AND i.details ? 'actual_fee' AND i.details ? 'estimated_fee'
				  AND ($3 = '' OR r.connection_id = $3)
				  AND (i.details->>'occurred_at')::timestamptz >= $4 AND (i.details->>'occurred_at')::timestamptz < $5
				ORDER BY i.subject, i.created_at DESC)
			SELECT l.connection_id, coalesce(c.adapter_code, ''), coalesce(l.details->>'method',''), coalesce(l.details->>'currency',''),
				count(*), sum((l.details->>'actual_fee')::bigint), sum((l.details->>'estimated_fee')::bigint)
			FROM latest l LEFT JOIN provider_connections c ON c.id = l.connection_id
			GROUP BY 1, 2, 3, 4
			ORDER BY abs(sum((l.details->>'actual_fee')::bigint) - sum((l.details->>'estimated_fee')::bigint)) DESC, 1, 3, 4`,
			sc.TenantID, sc.Environment, connectionID, from, to)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r FeeAuditRow
			if err := rows.Scan(&r.ConnectionID, &r.Provider, &r.Method, &r.Currency, &r.N, &r.ActualFees, &r.EstimatedFees); err != nil {
				return err
			}
			r.Drift = r.ActualFees - r.EstimatedFees
			out.Rows = append(out.Rows, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
