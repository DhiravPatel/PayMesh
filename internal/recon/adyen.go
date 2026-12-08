package recon

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Adyen's settlement details report [Verified 2026-12-08:
// https://docs.adyen.com/reporting/settlement-reconciliation/transaction-level/settlement-details-report].
// Each row is one journal entry of a payable batch; the MerchantPayout row is the payout. Debit and
// credit are separate columns with decimal amounts. Gross amounts are in the payment's currency,
// net amounts and fees in the payout's.

var adyenRequired = []string{"merchantaccount", "pspreference", "type", "grosscurrency", "grossdebitgc", "grosscreditgc",
	"netcurrency", "netdebitnc", "netcreditnc", "batchnumber"}

func adyenHeader(h string) string {
	return strings.NewReplacer("(", "", ")", "").Replace(normHeader(h))
}

func adyenColumns(header []string) (map[string]int, bool) {
	cols := map[string]int{}
	for i, h := range header {
		cols[adyenHeader(h)] = i
	}
	for _, c := range adyenRequired {
		if _, ok := cols[c]; !ok {
			return nil, false
		}
	}
	return cols, true
}

// adyenKinds maps journal types; the others (corrections, reserves, transfers, invoices) are
// adjustments.
var adyenKinds = map[string]sdk.TxnKind{
	"settled": sdk.TxnPayment, "settledinstallment": sdk.TxnPayment,
	"refunded": sdk.TxnRefund, "refundedinstallment": sdk.TxnRefund,
	"chargeback": sdk.TxnChargeback, "secondchargeback": sdk.TxnChargeback, "chargebackreversed": sdk.TxnChargebackReversal,
	"fee": sdk.TxnFee, "merchantpayout": sdk.TxnPayout,
}

func parseAdyen(cr *csv.Reader, cols map[string]int, account string) ([]*Record, *ImportReport, error) {
	rep := &ImportReport{}
	var out []*Record
	seen := map[string]int{}
	for {
		row, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return out, rep, nil
		}
		if err != nil {
			var pe *csv.ParseError
			line := 0
			if errors.As(err, &pe) {
				line = pe.Line
			}
			rep.Rows++
			rep.reject(line, "malformed CSV row")
			return out, rep, nil
		}
		if blankRow(row) {
			continue
		}
		line, _ := cr.FieldPos(0)
		rep.Rows++
		get := func(name string) string {
			if i, ok := cols[name]; ok && i < len(row) {
				return strings.TrimSpace(row[i])
			}
			return ""
		}
		if account != "" && !strings.EqualFold(get("merchantaccount"), account) {
			rep.reject(line, fmt.Sprintf("the row belongs to merchant account %q", get("merchantaccount")))
			continue
		}
		rec, msg := adyenRecord(get)
		if msg != "" {
			rep.reject(line, msg)
			continue
		}
		// Equal rows of a batch are separate entries (two equal corrections): number them.
		h := sha256.Sum256([]byte(strings.Join(row, "\x1f")))
		key := "item:" + rec.SettlementID + ":" + hex.EncodeToString(h[:16])
		if rec.Kind == string(sdk.TxnPayout) {
			key = "settlement:" + rec.SettlementID
		}
		seen[key]++
		if rec.Kind == string(sdk.TxnPayout) && seen[key] > 1 {
			rep.reject(line, "the batch has a second payout")
			continue
		}
		if n := seen[key]; n > 1 {
			key = fmt.Sprintf("%s:%d", key, n)
		}
		rec.SourceKey = key
		rep.Accepted++
		out = append(out, rec)
	}
}

func adyenRecord(get func(string) string) (*Record, string) {
	batch := get("batchnumber")
	if batch == "" {
		return nil, "the row has no batch number"
	}
	netCur := strings.ToUpper(get("netcurrency"))
	if !sdk.ValidCurrency(netCur) {
		return nil, fmt.Sprintf("invalid net currency %q", netCur)
	}
	net, msg := adyenBalance(get("netcreditnc"), get("netdebitnc"), netCur)
	if msg != "" {
		return nil, "net: " + msg
	}
	raw := get("type")
	kind, ok := adyenKinds[strings.ToLower(raw)]
	if !ok {
		kind = sdk.TxnAdjustment
	}
	rec := &Record{Source: SourceProviderSettlement, Kind: string(kind), StatusRaw: raw, Amount: absInt(net), Currency: netCur, Net: &net,
		SettlementID: get("merchantaccount") + ":" + batch}
	if t, ok := adyenTime(get("creationdate"), get("timezone")); ok {
		rec.OccurredAt = &t
	}
	if kind == sdk.TxnPayout {
		paid := -net // the payout leaves the batch
		rec.Net, rec.StatusRaw, rec.SettledAt = &paid, "paid", rec.OccurredAt
		// "..., batch 12, TX...XT, ...": the reference on the bank statement.
		for _, f := range strings.FieldsFunc(get("modificationreference"), func(r rune) bool { return r == ' ' || r == ',' || r == ';' }) {
			if strings.HasPrefix(f, "TX") && strings.HasSuffix(f, "XT") {
				rec.BankReference = f
			}
		}
		return rec, ""
	}
	if kind != sdk.TxnPayment && kind != sdk.TxnRefund && kind != sdk.TxnChargeback {
		return rec, ""
	}
	rec.ProviderPaymentID = get("pspreference")
	grossCur := strings.ToUpper(get("grosscurrency"))
	if !sdk.ValidCurrency(grossCur) {
		return nil, fmt.Sprintf("invalid gross currency %q", grossCur)
	}
	gross, msg := adyenBalance(get("grosscreditgc"), get("grossdebitgc"), grossCur)
	if msg != "" {
		return nil, "gross: " + msg
	}
	rec.Amount, rec.Currency = absInt(gross), grossCur
	if grossCur == netCur {
		fee := gross - net
		rec.Fee = &fee
	}
	switch kind {
	case sdk.TxnPayment:
		rec.ProviderReference, rec.State = adyenReference(get("merchantreference")), string(sdk.AttemptSucceeded)
	case sdk.TxnRefund:
		rec.ProviderRefundID, rec.ProviderReference = get("modificationreference"), adyenReference(get("modificationmerchantreference"))
		rec.State = string(sdk.RefundSucceeded)
	}
	return rec, ""
}

// adyenBalance is credit minus debit.
func adyenBalance(credit, debit, cur string) (int64, string) {
	var v [2]int64
	for i, s := range []string{credit, debit} {
		if s == "" {
			continue
		}
		n, err := sdk.ParseDecimal(strings.ReplaceAll(s, ",", ""), cur)
		if err != nil {
			return 0, fmt.Sprintf("%q is not a valid %s amount", s, cur)
		}
		v[i] = n
	}
	return v[0] - v[1], ""
}

// adyenTime reads a report time; the zone is a name or abbreviation of the account's time zone.
func adyenTime(s, zone string) (time.Time, bool) {
	loc := time.UTC
	if l, err := time.LoadLocation(zone); err == nil {
		loc = l
	}
	if zone == "CEST" { // not a zone name; CET has the summer time
		loc = time.FixedZone(zone, 2*3600)
	}
	t, err := time.ParseInLocation(time.DateTime, s, loc)
	return t.UTC(), err == nil
}

// adyenReference removes the capture suffix that the Adyen adapter adds to our reference.
func adyenReference(s string) string {
	return strings.TrimSuffix(strings.TrimSuffix(s, "-manual"), "-direct")
}
