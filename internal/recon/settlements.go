package recon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/stamp"
)

// EventSettlementReported is emitted when a run first stores a provider payout, and again when
// the provider reports another status for it (07 §7.2.4).
const EventSettlementReported = "settlement.reported"

// Payout states.
const (
	PayoutInTransit = "in_transit"
	PayoutPaid      = "paid"
	PayoutFailed    = "failed"
	PayoutUnknown   = "unknown"
)

// Bank statuses: what the merchant found in their bank account.
const (
	BankUnconfirmed = "unconfirmed"
	BankReceived    = "received"
	BankMissing     = "missing"
)

// payoutRefreshDays is how far back a run looks for payouts whose status changed: a payout can
// still fail days after it was sent.
const payoutRefreshDays = 7

// PayoutState normalizes a provider's payout status.
func PayoutState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "paid", "processed", "success", "successful", "succeeded", "completed", "complete", "settled":
		return PayoutPaid
	case "created", "initiated", "pending", "processing", "in_transit", "partially_processed", "pending_with_cashfree", "pending_with_bank":
		return PayoutInTransit
	case "failed", "failure", "canceled", "cancelled", "reversed", "returned":
		return PayoutFailed
	}
	return PayoutUnknown
}

// Settlement is a provider payout (settlements row).
type Settlement struct {
	ID, ConnectionID, Provider, ProviderSettlementID string
	Environment, Source, State, StatusRaw, Currency  string
	Gross, Refunds, Chargebacks, Fees, Tax           *int64
	Net                                              int64
	ItemCount                                        int
	UTR                                              string
	SettledAt                                        *time.Time
	BankStatus, BankNote, BankCheckedBy              string
	BankCheckedAt                                    *time.Time
	RunID                                            string
	SortAt, CreatedAt                                time.Time
}

// SettlementObject is the settlement representation in the API and in events. Amounts are in minor
// units of Currency. The parts are sums over the payout's transactions, present when the provider
// listed them: net = gross - refunds - chargebacks - fees - tax + adjustments.
type SettlementObject struct {
	ID                   string      `json:"id"`
	Object               string      `json:"object"`
	ConnectionID         string      `json:"connection_id"`
	Provider             string      `json:"provider"`
	ProviderSettlementID string      `json:"provider_settlement_id"`
	State                string      `json:"state"`
	Status               string      `json:"status,omitempty"` // as the provider reports it
	Currency             string      `json:"currency"`
	Gross                *int64      `json:"gross,omitempty"`
	Refunds              *int64      `json:"refunds,omitempty"`
	Chargebacks          *int64      `json:"chargebacks,omitempty"`
	Fees                 *int64      `json:"fees,omitempty"`
	Tax                  *int64      `json:"tax,omitempty"`
	Adjustments          *int64      `json:"adjustments,omitempty"`
	Net                  int64       `json:"net"`
	ItemCount            int         `json:"item_count"`
	UTR                  string      `json:"utr,omitempty"`
	SettledAt            *stamp.Time `json:"settled_at,omitempty"`
	BankStatus           string      `json:"bank_status"`
	BankNote             string      `json:"bank_note,omitempty"`
	BankCheckedBy        string      `json:"bank_checked_by,omitempty"`
	BankCheckedAt        *stamp.Time `json:"bank_checked_at,omitempty"`
	CreatedAt            stamp.Time  `json:"created_at"`
	Livemode             bool        `json:"livemode"`
}

// Render returns the API object.
func (s *Settlement) Render() SettlementObject {
	o := SettlementObject{ID: s.ID, Object: "settlement", ConnectionID: s.ConnectionID, Provider: s.Provider,
		ProviderSettlementID: s.ProviderSettlementID, State: s.State, Status: s.StatusRaw, Currency: s.Currency, Gross: s.Gross,
		Refunds: s.Refunds, Chargebacks: s.Chargebacks, Fees: s.Fees, Tax: s.Tax, Net: s.Net, ItemCount: s.ItemCount, UTR: s.UTR,
		SettledAt: stamp.Ptr(s.SettledAt), BankStatus: s.BankStatus, BankNote: s.BankNote, BankCheckedBy: s.BankCheckedBy,
		BankCheckedAt: stamp.Ptr(s.BankCheckedAt), CreatedAt: stamp.At(s.CreatedAt), Livemode: s.Environment == "live"}
	if s.Gross != nil {
		adj := s.Net - *s.Gross
		for _, p := range []*int64{s.Refunds, s.Chargebacks, s.Fees, s.Tax} {
			if p != nil {
				adj += *p
			}
		}
		o.Adjustments = &adj
	}
	return o
}

const settlementCols = `s.id, s.connection_id, coalesce(c.adapter_code,''), s.provider_settlement_id, s.environment, s.source, s.state,
	s.provider_status, s.currency, s.gross, s.refunds, s.chargebacks, s.fees, s.tax, s.net, s.item_count, coalesce(s.utr,''), s.settled_at,
	s.bank_status, coalesce(s.bank_note,''), coalesce(s.bank_checked_by,''), s.bank_checked_at, coalesce(s.run_id,''), s.sort_at, s.created_at`

const settlementFrom = ` FROM settlements s LEFT JOIN provider_connections c ON c.id = s.connection_id AND c.tenant_id = s.tenant_id `

func scanSettlement(row pgx.Row) (*Settlement, error) {
	var s Settlement
	err := row.Scan(&s.ID, &s.ConnectionID, &s.Provider, &s.ProviderSettlementID, &s.Environment, &s.Source, &s.State, &s.StatusRaw, &s.Currency,
		&s.Gross, &s.Refunds, &s.Chargebacks, &s.Fees, &s.Tax, &s.Net, &s.ItemCount, &s.UTR, &s.SettledAt, &s.BankStatus, &s.BankNote,
		&s.BankCheckedBy, &s.BankCheckedAt, &s.RunID, &s.SortAt, &s.CreatedAt)
	if err != nil {
		return nil, db.NotFound(err)
	}
	s.Currency = strings.TrimSpace(s.Currency)
	return &s, nil
}

// settlementID is stable for a payout: the same one read again keeps its id.
func settlementID(connectionID, providerID string) string {
	h := sha256.Sum256([]byte(connectionID + "\x1f" + providerID))
	return "stl_" + hex.EncodeToString(h[:16])
}

// addParts sums the payout's stored transactions. A report file and the provider's API can both
// have listed them: the API wins.
func addParts(ctx context.Context, tx db.Tx, sc db.Scope, st *Settlement, payout *Record) error {
	var gross, refunds, chargebacks, fees, tax int64
	var n int
	var oneCurrency bool
	err := tx.QueryRow(ctx, `SELECT count(*), coalesce(bool_and(currency = $5), true),
			coalesce(sum(amount) FILTER (WHERE kind = 'payment'), 0)::bigint, coalesce(sum(amount) FILTER (WHERE kind = 'refund'), 0)::bigint,
			coalesce(sum(amount) FILTER (WHERE kind = 'chargeback'), 0)::bigint,
			coalesce(sum(CASE kind WHEN 'fee' THEN coalesce(-net, amount) ELSE fee END), 0)::bigint,
			coalesce(sum(CASE kind WHEN 'tax' THEN coalesce(-net, amount) ELSE tax END), 0)::bigint
		FROM recon_records WHERE tenant_id = $1 AND environment = $2 AND connection_id = $3 AND settlement_id = $4 AND kind <> 'payout'
		GROUP BY source ORDER BY (source = 'provider_settlement') DESC, source LIMIT 1`,
		sc.TenantID, sc.Environment, st.ConnectionID, st.ProviderSettlementID, st.Currency).
		Scan(&n, &oneCurrency, &gross, &refunds, &chargebacks, &fees, &tax)
	if err = db.NotFound(err); errors.Is(err, db.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	st.ItemCount = n
	if !oneCurrency {
		return nil
	}
	if payout.Fee != nil { // what the payout itself cost
		fees += *payout.Fee
	}
	if payout.Tax != nil {
		tax += *payout.Tax
	}
	st.Gross, st.Refunds, st.Chargebacks, st.Fees, st.Tax = &gross, &refunds, &chargebacks, &fees, &tax
	return nil
}

// syncSettlements stores the payouts of recs in settlements and emits settlement.reported for
// those that are new or have another status. The records of their transactions must be stored
// already. withItems says that this run read the transactions too.
func (s *Service) syncSettlements(ctx context.Context, tx db.Tx, run *Run, recs []*Record, withItems bool) error {
	sc := run.Scope()
	provider, locked := "", false
	for _, r := range recs {
		if r.Kind != string(sdk.TxnPayout) || r.SettlementID == "" {
			continue
		}
		if !locked {
			// A file import and an API run may read the same payout at the same time.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('settlements:' || $1))`, run.ConnectionID); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT adapter_code FROM provider_connections WHERE id=$1 AND tenant_id=$2`,
				run.ConnectionID, sc.TenantID).Scan(&provider); err != nil {
				return err
			}
			locked = true
		}
		id, now := settlementID(run.ConnectionID, r.SettlementID), s.now()
		old, err := scanSettlement(tx.QueryRow(ctx, `SELECT `+settlementCols+settlementFrom+`WHERE s.id=$1 AND s.tenant_id=$2 AND s.environment=$3`,
			id, sc.TenantID, sc.Environment))
		if err != nil && !errors.Is(err, db.ErrNotFound) {
			return err
		}
		// Another source (an uploaded file) has its own words for the same status.
		if old != nil && old.Source != r.Source && r.Source != SourceProviderSettlement {
			continue
		}
		st := &Settlement{ID: id, ConnectionID: run.ConnectionID, Provider: provider, ProviderSettlementID: r.SettlementID,
			Environment: sc.Environment, Source: r.Source, State: PayoutState(r.StatusRaw), StatusRaw: r.StatusRaw, Currency: r.Currency,
			Net: r.Amount, UTR: r.BankReference, SettledAt: r.SettledAt, BankStatus: BankUnconfirmed, SortAt: now, CreatedAt: now}
		if r.Net != nil {
			st.Net = *r.Net
		}
		changed := true
		if old != nil {
			changed = r.StatusRaw != "" && r.StatusRaw != old.StatusRaw && r.Source == old.Source
			st.BankStatus, st.BankNote, st.BankCheckedBy, st.BankCheckedAt = old.BankStatus, old.BankNote, old.BankCheckedBy, old.BankCheckedAt
			st.RunID, st.SortAt, st.CreatedAt = old.RunID, old.SortAt, old.CreatedAt
			if r.StatusRaw == "" {
				st.State, st.StatusRaw = old.State, old.StatusRaw
			}
			if st.UTR == "" {
				st.UTR = old.UTR
			}
			if st.SettledAt == nil {
				st.SettledAt = old.SettledAt
			}
		}
		if st.SettledAt != nil {
			st.SortAt = *st.SettledAt
		}
		if withItems {
			st.RunID = run.ID
		}
		if err := addParts(ctx, tx, sc, st, r); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO settlements (id, tenant_id, environment, connection_id, provider_settlement_id, source, state,
				provider_status, currency, gross, refunds, chargebacks, fees, tax, net, item_count, utr, settled_at, run_id, sort_at, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,NULLIF($17,''),$18,NULLIF($19,''),$20,$21)
			ON CONFLICT (id) DO UPDATE SET source=EXCLUDED.source, state=EXCLUDED.state, provider_status=EXCLUDED.provider_status,
				currency=EXCLUDED.currency, gross=EXCLUDED.gross, refunds=EXCLUDED.refunds, chargebacks=EXCLUDED.chargebacks, fees=EXCLUDED.fees,
				tax=EXCLUDED.tax, net=EXCLUDED.net, item_count=EXCLUDED.item_count, utr=EXCLUDED.utr, settled_at=EXCLUDED.settled_at,
				run_id=EXCLUDED.run_id, sort_at=EXCLUDED.sort_at,
				state_at = CASE WHEN settlements.state = EXCLUDED.state THEN settlements.state_at ELSE now() END
			WHERE settlements.tenant_id = EXCLUDED.tenant_id AND settlements.environment = EXCLUDED.environment`,
			st.ID, sc.TenantID, sc.Environment, st.ConnectionID, st.ProviderSettlementID, st.Source, st.State, st.StatusRaw, st.Currency,
			st.Gross, st.Refunds, st.Chargebacks, st.Fees, st.Tax, st.Net, st.ItemCount, st.UTR, st.SettledAt, st.RunID, st.SortAt, st.CreatedAt); err != nil {
			return err
		}
		if !changed {
			continue
		}
		if _, err := outbox.Emit(ctx, tx, sc, outbox.Event{Type: EventSettlementReported, ObjectType: "settlement", ObjectID: st.ID,
			Sequence: now.UnixMicro(), Object: st.Render()}); err != nil {
			return err
		}
	}
	return nil
}

// knownSettlements returns the stored payouts of providerIDs whose transactions are stored too:
// by any run, or only by run runID when it is set.
func (s *Service) knownSettlements(ctx context.Context, run *Run, providerIDs []string, runID string) (map[string]bool, error) {
	out := map[string]bool{}
	sc := run.Scope()
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT provider_settlement_id FROM settlements WHERE tenant_id=$1 AND environment=$2 AND connection_id=$3
			AND provider_settlement_id = ANY($4) AND CASE WHEN $5 = '' THEN item_count > 0 AND run_id IS DISTINCT FROM $6 ELSE run_id = $5 END`,
			sc.TenantID, sc.Environment, run.ConnectionID, providerIDs, runID, run.ID) // a payout can continue on the next page
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, id := range ids {
			out[id] = true
		}
		return err
	})
	return out, err
}

// hasSettlements reports whether any payout of the connection is known.
func (s *Service) hasSettlements(ctx context.Context, sc db.Scope, connID string) (bool, error) {
	var ok bool
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM settlements WHERE connection_id=$1 AND tenant_id=$2 AND environment=$3)`,
			connID, sc.TenantID, sc.Environment).Scan(&ok)
	})
	return ok, err
}

// settledBefore returns the payments among ids that a stored payout contains.
func (s *Service) settledBefore(ctx context.Context, sc db.Scope, connID string, ids []string, settled map[string]bool) error {
	return s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		for part := range slices.Chunk(ids, 1000) {
			rows, err := tx.Query(ctx, `SELECT DISTINCT provider_payment_id FROM recon_records WHERE tenant_id=$1 AND environment=$2
				AND connection_id=$3 AND provider_payment_id = ANY($4) AND kind='payment' AND source='provider_settlement'`,
				sc.TenantID, sc.Environment, connID, part)
			if err != nil {
				return err
			}
			found, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for _, id := range found {
				settled[id] = true
			}
		}
		return nil
	})
}

// siblings returns the payout records of other runs for the payments and refunds of recs: a
// payment captured in parts can be spread over several payouts.
func (s *Service) siblings(ctx context.Context, sc db.Scope, run *Run, recs []*Record) ([]*Record, error) {
	var ids []string
	have := map[int64]bool{}
	for _, r := range recs {
		have[r.ID] = true
		if r.Kind == string(sdk.TxnPayment) && r.ProviderPaymentID != "" {
			ids = append(ids, r.ProviderPaymentID)
		}
	}
	var out []*Record
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		for part := range slices.Chunk(ids, 1000) {
			rows, err := tx.Query(ctx, `SELECT `+recordCols+` FROM recon_records WHERE tenant_id=$1 AND environment=$2 AND connection_id=$3
				AND provider_payment_id = ANY($4) AND kind='payment' AND source='provider_settlement' AND run_id IS DISTINCT FROM $5 ORDER BY id`,
				sc.TenantID, sc.Environment, run.ConnectionID, part, run.ID)
			if err != nil {
				return err
			}
			for rows.Next() {
				r, err := scanRecord(rows)
				if err != nil {
					rows.Close()
					return err
				}
				if !have[r.ID] {
					have[r.ID] = true
					out = append(out, r)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}
