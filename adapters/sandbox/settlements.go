package sandbox

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// The sandbox pays out once per UTC day and currency: everything captured that day, minus fees
// and refunds. The payout is "created" while the day lasts and "processed" after it.

const payoutPrefix = "sbx_setl_"

// payoutItems selects what a payout consists of.
const payoutItems = ` FROM sandbox_objects WHERE connection_id=$1 AND tenant_id=$2 AND environment=$3 AND state='succeeded'
	AND kind IN ('payment','refund') AND created_at >= $4 AND created_at < $5`

// payoutNet is an object's contribution to its payout.
const payoutNet = `CASE kind WHEN 'refund' THEN -amount ELSE coalesce((data->>'captured')::bigint,0) - coalesce((data->>'fee')::bigint,0)
	- coalesce((data->>'tax')::bigint,0) END`

// ListSettlements implements sdk.SettlementReporter: the payouts of the days in [From, To).
func (a *Adapter) ListSettlements(ctx context.Context, conn sdk.Connection, q sdk.SettlementQuery) (sdk.SettlementPage, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.SettlementPage{}, err
	}
	var page sdk.SettlementPage
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT (created_at AT TIME ZONE 'UTC')::date, currency, sum(`+payoutNet+`)::bigint`+payoutItems+`
			GROUP BY 1, 2 HAVING sum(`+payoutNet+`) > 0 ORDER BY 1, 2`,
			conn.ID, conn.TenantID, string(conn.Environment), q.From, q.To)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var day time.Time
			var cur string
			var net int64
			if err := rows.Scan(&day, &cur, &net); err != nil {
				return err
			}
			id := payoutPrefix + day.Format("20060102") + "_" + strings.TrimSpace(cur)
			s := sdk.Settlement{ProviderSettlementID: id, Amount: sdk.Money{Amount: net, Currency: strings.TrimSpace(cur)}, Net: net,
				Status: "created", SettledAt: day.AddDate(0, 0, 1)}
			if !conn.Now().Before(s.SettledAt) {
				s.Status, s.UTR = "processed", "SBXUTR"+day.Format("20060102")
			}
			page.Items = append(page.Items, s)
		}
		return rows.Err()
	})
	return page, err
}

// ListSettlementItems implements sdk.SettlementReporter, 200 per page.
func (a *Adapter) ListSettlementItems(ctx context.Context, conn sdk.Connection, settlementID, cursor string) (sdk.SettlementItemPage, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.SettlementItemPage{}, err
	}
	date, cur, ok := strings.Cut(strings.TrimPrefix(settlementID, payoutPrefix), "_")
	day, err := time.Parse("20060102", date)
	if !ok || err != nil {
		return sdk.SettlementItemPage{}, &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, NotProcessed: true,
			Err: errors.New("sandbox: unknown settlement")}
	}
	var page sdk.SettlementItemPage
	err = a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+objCols+payoutItems+` AND currency=$6 AND id > $7 ORDER BY id LIMIT 201`,
			conn.ID, conn.TenantID, string(conn.Environment), day, day.AddDate(0, 0, 1), cur, cursor)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			o, err := scanObject(rows)
			if err != nil {
				return err
			}
			if len(page.Items) == 200 {
				page.NextCursor = page.Items[199].SourceKey
				break
			}
			rec := sdk.TxnRecord{SourceKey: o.ID, SettlementID: settlementID, State: o.State, StatusRaw: o.State, OccurredAt: o.CreatedAt,
				ProviderReference: baseReference(o.Reference), Amount: sdk.Money{Amount: o.Amount, Currency: o.Currency}}
			if o.Kind == "payment" {
				rec.Kind, rec.ProviderPaymentID = sdk.TxnPayment, o.ID
				rec.Amount.Amount, rec.Fee, rec.Tax = o.Data.Captured, o.Data.Fee, o.Data.Tax
				rec.Net = rec.Amount.Amount - rec.Fee - rec.Tax
			} else {
				rec.Kind, rec.ProviderRefundID, rec.ProviderPaymentID, rec.Net = sdk.TxnRefund, o.ID, o.ParentID, -o.Amount
			}
			page.Items = append(page.Items, rec)
		}
		return rows.Err()
	})
	return page, err
}
