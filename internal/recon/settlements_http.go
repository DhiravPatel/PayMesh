package recon

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/stamp"
)

func (s *Service) settlementRoutes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/settlements", s.handleSettlements)
	httpx.Route(m, "GET /v1/admin/settlements/summary", s.handleSettlementSummary)
	httpx.Route(m, "GET /v1/admin/settlements/{id}", s.handleSettlement)
	httpx.Route(m, "GET /v1/admin/settlements/{id}/transactions", s.handleSettlementTransactions)
	httpx.Route(m, "POST /v1/admin/settlements/{id}/bank_check", s.handleBankCheck)
}

// SettlementFilter filters payout listings.
type SettlementFilter struct {
	ConnectionID, State, BankStatus string
	From, To                        *time.Time // of settled_at; without one, of when it was first seen
	Limit                           int
	StartingAfter                   string
}

// ListSettlements lists payouts, newest first.
func (s *Service) ListSettlements(ctx context.Context, sc db.Scope, f SettlementFilter) ([]*Settlement, bool, error) {
	var out []*Settlement
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var after *time.Time
		if f.StartingAfter != "" {
			err := db.NotFound(tx.QueryRow(ctx, `SELECT sort_at FROM settlements WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
				f.StartingAfter, sc.TenantID, sc.Environment).Scan(&after))
			if errors.Is(err, db.ErrNotFound) {
				return apierr.Invalid("starting_after", "no such settlement")
			}
			if err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT `+settlementCols+settlementFrom+`
			WHERE s.tenant_id=$1 AND s.environment=$2 AND ($3 = '' OR s.connection_id=$3) AND ($4 = '' OR s.state=$4) AND ($5 = '' OR s.bank_status=$5)
			  AND ($6::timestamptz IS NULL OR s.sort_at >= $6) AND ($7::timestamptz IS NULL OR s.sort_at <= $7)
			  AND ($8::timestamptz IS NULL OR (s.sort_at, s.id) < ($8, $9))
			ORDER BY s.sort_at DESC, s.id DESC LIMIT $10`,
			sc.TenantID, sc.Environment, f.ConnectionID, f.State, f.BankStatus, f.From, f.To, after, f.StartingAfter, f.Limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			st, err := scanSettlement(rows)
			if err != nil {
				return err
			}
			out = append(out, st)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	more := len(out) > f.Limit
	if more {
		out = out[:f.Limit]
	}
	return out, more, nil
}

func getSettlement(ctx context.Context, tx db.Tx, sc db.Scope, id, lock string) (*Settlement, error) {
	st, err := scanSettlement(tx.QueryRow(ctx, `SELECT `+settlementCols+settlementFrom+`WHERE s.id=$1 AND s.tenant_id=$2 AND s.environment=$3`+lock,
		id, sc.TenantID, sc.Environment))
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("settlement", id)
	}
	return st, err
}

func (s *Service) handleSettlements(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeReconRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	f := SettlementFilter{ConnectionID: q.Get("connection_id"), State: q.Get("state"), BankStatus: q.Get("bank_status"), Limit: pg.Limit, StartingAfter: pg.StartingAfter}
	switch f.State {
	case "", PayoutInTransit, PayoutPaid, PayoutFailed, PayoutUnknown:
	default:
		return apierr.Invalid("state", "state must be in_transit, paid, failed or unknown")
	}
	switch f.BankStatus {
	case "", BankUnconfirmed, BankReceived, BankMissing:
	default:
		return apierr.Invalid("bank_status", "bank_status must be unconfirmed, received or missing")
	}
	if f.From, f.To, err = httpx.TimeRange(r, "settled"); err != nil {
		return err
	}
	list, more, err := s.ListSettlements(r.Context(), httpx.Scope(r), f)
	if err != nil {
		return err
	}
	data, next := make([]SettlementObject, 0, len(list)), ""
	for _, st := range list {
		data, next = append(data, st.Render()), st.ID
	}
	httpx.List(w, data, more, next)
	return nil
}

func (s *Service) handleSettlement(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeReconRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "stl_")
	if err != nil {
		return apierr.Missing("settlement", r.PathValue("id"))
	}
	var st *Settlement
	if err := s.DB.TenantRead(r.Context(), httpx.Scope(r), func(tx db.Tx) error {
		st, err = getSettlement(r.Context(), tx, httpx.Scope(r), id, "")
		return err
	}); err != nil {
		return err
	}
	httpx.OK(w, st.Render())
	return nil
}

// SettlementTransaction is one transaction of a payout. payment_id and refund_id are set when
// PayMesh knows it.
type SettlementTransaction struct {
	ID                string      `json:"id"`
	Object            string      `json:"object"`
	SettlementID      string      `json:"settlement_id"`
	Kind              string      `json:"kind"`
	Amount            int64       `json:"amount"`
	Currency          string      `json:"currency"`
	Fee               *int64      `json:"fee,omitempty"`
	Tax               *int64      `json:"tax,omitempty"`
	Net               *int64      `json:"net,omitempty"`
	ProviderPaymentID string      `json:"provider_payment_id,omitempty"`
	ProviderRefundID  string      `json:"provider_refund_id,omitempty"`
	PaymentID         string      `json:"payment_id,omitempty"`
	RefundID          string      `json:"refund_id,omitempty"`
	OccurredAt        *stamp.Time `json:"occurred_at,omitempty"`
}

func (s *Service) handleSettlementTransactions(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeReconRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "stl_")
	if err != nil {
		return apierr.Missing("settlement", r.PathValue("id"))
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	var after int64
	if pg.StartingAfter != "" {
		if after, err = strconv.ParseInt(strings.TrimPrefix(pg.StartingAfter, "stx_"), 10, 64); err != nil {
			return apierr.Invalid("starting_after", "starting_after must be a settlement transaction id")
		}
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var st *Settlement
	var recs []*Record
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		if st, err = getSettlement(ctx, tx, sc, id, ""); err != nil {
			return err
		}
		// The same source as the payout's sums (addParts).
		rows, err := tx.Query(ctx, `SELECT `+recordCols+` FROM recon_records WHERE tenant_id=$1 AND environment=$2 AND connection_id=$3 AND settlement_id=$4
			AND kind <> 'payout' AND id > $5 AND source = (SELECT source FROM recon_records WHERE tenant_id=$1 AND environment=$2 AND connection_id=$3
				AND settlement_id=$4 AND kind <> 'payout' ORDER BY (source = 'provider_settlement') DESC, source LIMIT 1)
			ORDER BY id LIMIT $6`, sc.TenantID, sc.Environment, st.ConnectionID, st.ProviderSettlementID, after, pg.Limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanRecord(rows)
			if err != nil {
				return err
			}
			recs = append(recs, rec)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	more := len(recs) > pg.Limit
	if more {
		recs = recs[:pg.Limit]
	}
	atts, rfds, err := s.loadPayMesh(ctx, sc, st.ConnectionID, recs)
	if err != nil {
		return err
	}
	ix := NewIndex(atts, rfds)
	data, next := make([]SettlementTransaction, 0, len(recs)), ""
	for _, rec := range recs {
		t := SettlementTransaction{ID: "stx_" + strconv.FormatInt(rec.ID, 10), Object: "settlement_transaction", SettlementID: st.ID, Kind: rec.Kind,
			Amount: rec.Amount, Currency: rec.Currency, Fee: rec.Fee, Tax: rec.Tax, Net: rec.Net, ProviderPaymentID: rec.ProviderPaymentID,
			ProviderRefundID: rec.ProviderRefundID, OccurredAt: stamp.Ptr(rec.OccurredAt)}
		switch sdk.TxnKind(rec.Kind) {
		case sdk.TxnPayment:
			if a, _ := ix.attempt(rec); a != nil {
				t.PaymentID = a.PaymentID
			}
		case sdk.TxnRefund:
			if f, _ := ix.refund(rec); f != nil {
				t.PaymentID, t.RefundID = f.PaymentID, f.ID
			}
		}
		data, next = append(data, t), t.ID
	}
	httpx.List(w, data, more, next)
	return nil
}

// handleBankCheck records whether the merchant found the payout in their bank account.
func (s *Service) handleBankCheck(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeReconWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "stl_")
	if err != nil {
		return apierr.Missing("settlement", r.PathValue("id"))
	}
	var req struct {
		Status string `json:"status"`
		Note   string `json:"note"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	req.Note = strings.TrimSpace(req.Note)
	switch {
	case req.Status != BankUnconfirmed && req.Status != BankReceived && req.Status != BankMissing:
		return apierr.Invalid("status", "status must be received, missing or unconfirmed")
	case utf8.RuneCountInString(req.Note) > 500:
		return apierr.Invalid("note", "note is limited to 500 characters")
	}
	ctx, sc, a := r.Context(), httpx.Scope(r), actorOf(r)
	var st *Settlement
	if err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		old, err := getSettlement(ctx, tx, sc, id, " FOR UPDATE OF s")
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE settlements SET bank_status=$4, bank_note=NULLIF($5,''),
				bank_checked_by = CASE WHEN $4 = 'unconfirmed' THEN NULL ELSE $6 END, bank_checked_at = CASE WHEN $4 = 'unconfirmed' THEN NULL ELSE now() END
			WHERE id=$1 AND tenant_id=$2 AND environment=$3`, id, sc.TenantID, sc.Environment, req.Status, req.Note, a.ID); err != nil {
			return err
		}
		if _, err := audit.Write(ctx, tx, audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: a.Type, ActorID: a.ID,
			Action: "settlement.bank_checked", ObjectType: "settlement", ObjectID: id, IP: a.IP, RequestID: a.RequestID,
			Details: map[string]any{"from": old.BankStatus, "to": req.Status, "note": req.Note}}); err != nil {
			return err
		}
		st, err = getSettlement(ctx, tx, sc, id, "")
		return err
	}); err != nil {
		return err
	}
	httpx.OK(w, st.Render())
	return nil
}

// Settlement summary limits.
const (
	summaryDays = 30
	// maxWaitingRows bounds how many captured payments per connection the summary reads.
	maxWaitingRows = 50000
)

// SettlementSummaryRow adds up one connection and currency over the last 30 days. Paid and
// in_transit are payouts; waiting is captured payments that are in no payout yet, late the part of
// it older than the connection's settlement_days. Waiting is absent when the provider does not say
// which payments a payout contains.
type SettlementSummaryRow struct {
	ConnectionID    string      `json:"connection_id"`
	Provider        string      `json:"provider"`
	Currency        string      `json:"currency"`
	Paid            int64       `json:"paid"`
	PaidCount       int64       `json:"paid_count"`
	InTransit       int64       `json:"in_transit"`
	InTransitCount  int64       `json:"in_transit_count"`
	FailedCount     int64       `json:"failed_count"`
	MissingCount    int64       `json:"missing_count"`
	Waiting         *int64      `json:"waiting,omitempty"`
	WaitingCount    *int64      `json:"waiting_count,omitempty"`
	Late            *int64      `json:"late,omitempty"`
	LateCount       *int64      `json:"late_count,omitempty"`
	SettlementDays  int         `json:"settlement_days"`
	WaitingPartial  bool        `json:"waiting_partial,omitempty"`
	LatestSettledAt *stamp.Time `json:"latest_settled_at,omitempty"`
}

// SettlementSummary is GET /v1/admin/settlements/summary.
type SettlementSummary struct {
	Object string                 `json:"object"`
	From   stamp.Time             `json:"from"`
	To     stamp.Time             `json:"to"`
	Rows   []SettlementSummaryRow `json:"rows"`
}

func (s *Service) handleSettlementSummary(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeReconRead); err != nil {
		return err
	}
	out, err := s.SettlementSummary(r.Context(), httpx.Scope(r), r.URL.Query().Get("connection_id"))
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

// SettlementSummary adds up the payouts of the last 30 days and the payments waiting for one.
func (s *Service) SettlementSummary(ctx context.Context, sc db.Scope, connID string) (*SettlementSummary, error) {
	now := s.now()
	from := now.AddDate(0, 0, -summaryDays)
	out := &SettlementSummary{Object: "settlement_summary", From: stamp.At(from), To: stamp.At(now), Rows: []SettlementSummaryRow{}}
	type key struct{ conn, cur string }
	at := map[key]int{}
	row := func(conn, provider, cur string) *SettlementSummaryRow {
		k := key{conn, strings.TrimSpace(cur)}
		i, ok := at[k]
		if !ok {
			i = len(out.Rows)
			at[k] = i
			out.Rows = append(out.Rows, SettlementSummaryRow{ConnectionID: conn, Provider: provider, Currency: k.cur})
		}
		return &out.Rows[i]
	}
	listed := map[string]string{} // connections whose payouts name their payments → provider
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT s.connection_id, coalesce(c.adapter_code,''), s.currency, coalesce(sum(s.net) FILTER (WHERE s.state='paid'),0)::bigint,
				count(*) FILTER (WHERE s.state='paid'), coalesce(sum(s.net) FILTER (WHERE s.state='in_transit'),0)::bigint,
				count(*) FILTER (WHERE s.state='in_transit'), count(*) FILTER (WHERE s.state='failed'),
				count(*) FILTER (WHERE s.bank_status='missing'), max(s.settled_at) FILTER (WHERE s.state='paid'), bool_or(s.item_count > 0)`+settlementFrom+`
			WHERE s.tenant_id=$1 AND s.environment=$2 AND ($3 = '' OR s.connection_id=$3) AND s.sort_at >= $4
			GROUP BY 1, 2, 3 ORDER BY 2, 1, 3`, sc.TenantID, sc.Environment, connID, from)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var conn, provider, cur string
			var t SettlementSummaryRow
			var latest *time.Time
			var items bool
			if err := rows.Scan(&conn, &provider, &cur, &t.Paid, &t.PaidCount, &t.InTransit, &t.InTransitCount, &t.FailedCount, &t.MissingCount,
				&latest, &items); err != nil {
				return err
			}
			p := row(conn, provider, cur)
			t.ConnectionID, t.Provider, t.Currency, t.LatestSettledAt = p.ConnectionID, p.Provider, p.Currency, stamp.Ptr(latest)
			*p = t
			if items {
				listed[conn] = provider
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	for conn, provider := range listed {
		c, err := s.Registry.Get(ctx, sc, conn)
		if err != nil {
			return nil, err
		}
		if err := s.addWaiting(ctx, sc, conn, from, now.Add(-s.unsettledAfter(c)), func(cur string) *SettlementSummaryRow { return row(conn, provider, cur) }); err != nil {
			return nil, err
		}
	}
	for i := range out.Rows {
		c, err := s.Registry.Get(ctx, sc, out.Rows[i].ConnectionID)
		if err != nil {
			return nil, err
		}
		out.Rows[i].SettlementDays = int(s.unsettledAfter(c) / (24 * time.Hour))
		if _, ok := listed[c.ID]; ok && out.Rows[i].Waiting == nil {
			out.Rows[i].Waiting, out.Rows[i].WaitingCount, out.Rows[i].Late, out.Rows[i].LateCount = new(int64), new(int64), new(int64), new(int64)
		}
	}
	return out, nil
}

// addWaiting adds the connection's captured payments that are in no payout.
func (s *Service) addWaiting(ctx context.Context, sc db.Scope, conn string, from, late time.Time, row func(cur string) *SettlementSummaryRow) error {
	return s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `WITH a AS MATERIALIZED (SELECT currency, coalesce(nullif(amount_captured,0), amount) AS amount, completed_at, connection_id,
				provider_payment_id, provider_reference FROM payment_attempts WHERE connection_id=$1 AND tenant_id=$2 AND environment=$3
				AND status='succeeded' AND completed_at >= $4 ORDER BY completed_at LIMIT $6)
			SELECT currency, sum(amount)::bigint, count(*), coalesce(sum(amount) FILTER (WHERE completed_at < $5),0)::bigint,
				count(*) FILTER (WHERE completed_at < $5), (SELECT count(*) FROM a) = $6
			FROM a WHERE NOT EXISTS (SELECT 1 FROM recon_records r WHERE r.connection_id = a.connection_id AND r.tenant_id=$2 AND r.kind='payment'
					AND r.settlement_id IS NOT NULL AND r.provider_payment_id = a.provider_payment_id)
				AND NOT EXISTS (SELECT 1 FROM recon_records r WHERE r.connection_id = a.connection_id AND r.tenant_id=$2 AND r.kind='payment'
					AND r.settlement_id IS NOT NULL AND r.provider_reference = a.provider_reference)
			GROUP BY currency ORDER BY currency`, conn, sc.TenantID, sc.Environment, from, late, maxWaitingRows)
		if err != nil {
			return err
		}
		var cur string
		var waiting, count, lateSum, lateCount int64
		var partial bool
		_, err = pgx.ForEachRow(rows, []any{&cur, &waiting, &count, &lateSum, &lateCount, &partial}, func() error {
			w, n, l, ln := waiting, count, lateSum, lateCount
			r := row(cur)
			r.Waiting, r.WaitingCount, r.Late, r.LateCount, r.WaitingPartial = &w, &n, &l, &ln, partial
			return nil
		})
		return err
	})
}
