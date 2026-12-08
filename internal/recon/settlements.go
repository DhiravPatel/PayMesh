package recon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/stamp"
)

// EventSettlementReported is emitted when a run first stores a provider payout, and again when
// the provider reports another status for it (07 §7.2.4).
const EventSettlementReported = "settlement.reported"

// SettlementObject is the settlement representation in events. Amounts are in minor units of
// Currency. Gross, Refunds and Chargebacks are sums over the payout's transactions, present when
// the provider listed them.
type SettlementObject struct {
	ID                   string      `json:"id"`
	Object               string      `json:"object"`
	ConnectionID         string      `json:"connection_id"`
	Provider             string      `json:"provider"`
	ProviderSettlementID string      `json:"provider_settlement_id"`
	Status               string      `json:"status,omitempty"` // as the provider reports it
	Currency             string      `json:"currency"`
	Gross                *int64      `json:"gross,omitempty"`
	Refunds              *int64      `json:"refunds,omitempty"`
	Chargebacks          *int64      `json:"chargebacks,omitempty"`
	Fees                 *int64      `json:"fees,omitempty"`
	Tax                  *int64      `json:"tax,omitempty"`
	Net                  int64       `json:"net"`
	ItemCount            int         `json:"item_count"`
	UTR                  string      `json:"utr,omitempty"`
	SettledAt            *stamp.Time `json:"settled_at,omitempty"`
	CreatedAt            stamp.Time  `json:"created_at"`
	Livemode             bool        `json:"livemode"`
}

// settlementID is stable for a payout: the same one read again keeps its id.
func settlementID(connectionID, providerID string) string {
	h := sha256.Sum256([]byte(connectionID + "\x1f" + providerID))
	return "stl_" + hex.EncodeToString(h[:16])
}

// settlementObject describes payout r with the transactions of recs that belong to it.
func settlementObject(run *Run, provider string, r *Record, recs []*Record) SettlementObject {
	o := SettlementObject{ID: settlementID(run.ConnectionID, r.SettlementID), Object: "settlement", ConnectionID: run.ConnectionID,
		Provider: provider, ProviderSettlementID: r.SettlementID, Status: r.StatusRaw, Currency: r.Currency, Net: r.Amount,
		Fees: r.Fee, Tax: r.Tax, UTR: r.BankReference, SettledAt: stamp.Ptr(r.SettledAt), Livemode: run.Environment == "live"}
	if r.Net != nil {
		o.Net = *r.Net
	}
	var gross, refunds, chargebacks, fees, tax int64
	mixed := false
	for _, it := range recs {
		if it.SettlementID != r.SettlementID || it.Kind == string(sdk.TxnPayout) {
			continue
		}
		o.ItemCount++
		mixed = mixed || it.Currency != r.Currency
		switch it.Kind {
		case string(sdk.TxnPayment):
			gross += it.Amount
		case string(sdk.TxnRefund):
			refunds += it.Amount
		case string(sdk.TxnChargeback):
			chargebacks += it.Amount
		}
		if it.Fee != nil {
			fees += *it.Fee
		}
		if it.Tax != nil {
			tax += *it.Tax
		}
	}
	if o.ItemCount == 0 || mixed {
		return o
	}
	o.Gross, o.Refunds, o.Chargebacks = &gross, &refunds, &chargebacks
	if o.Fees == nil || *o.Fees == 0 { // the payout itself names no fee (Stripe)
		o.Fees, o.Tax = &fees, &tax
	}
	return o
}

// emitSettlements emits settlement.reported for the payouts of recs that are new or have another
// status. It must run before recs are stored.
func (s *Service) emitSettlements(ctx context.Context, tx db.Tx, run *Run, recs []*Record) error {
	sc := run.Scope()
	provider, locked := "", false
	for _, r := range recs {
		if r.Kind != string(sdk.TxnPayout) || r.SettlementID == "" {
			continue
		}
		if !locked {
			// Two runs of a connection may read the same payout at the same time.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('settlements:' || $1))`, run.ConnectionID); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT adapter_code FROM provider_connections WHERE id=$1 AND tenant_id=$2`,
				run.ConnectionID, sc.TenantID).Scan(&provider); err != nil {
				return err
			}
			locked = true
		}
		var known, source string
		err := tx.QueryRow(ctx, `SELECT coalesce(status_at_source,''), source FROM recon_records WHERE tenant_id=$1 AND environment=$2 AND connection_id=$3
			AND settlement_id=$4 AND kind=$5 ORDER BY (source = $6) DESC, id DESC LIMIT 1`,
			sc.TenantID, sc.Environment, run.ConnectionID, r.SettlementID, r.Kind, r.Source).Scan(&known, &source)
		seen := err == nil
		if err != nil && !errors.Is(db.NotFound(err), db.ErrNotFound) {
			return err
		}
		// Another source (an uploaded file) has its own words for the same status.
		if seen && (source != r.Source || r.StatusRaw == "" || known == r.StatusRaw) {
			continue
		}
		now := s.now()
		o := settlementObject(run, provider, r, recs)
		o.CreatedAt = stamp.At(now)
		if _, err := outbox.Emit(ctx, tx, sc, outbox.Event{Type: EventSettlementReported, ObjectType: "settlement", ObjectID: o.ID,
			Sequence: now.UnixMicro(), Object: o}); err != nil {
			return err
		}
	}
	return nil
}
