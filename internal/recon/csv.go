package recon

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Generic settlement/transaction report mapping (08 §8.5). The specification calls for
// per-provider column templates but does not define any, so one documented generic layout is
// accepted; operators convert provider reports to it (or name their columns with an alias).
//
// The first row is a header. Column names are matched case-insensitively, ignoring spaces,
// dashes and underscores. Columns:
//
//	column              aliases                                       required
//	id                  transaction_id, txn_id, source_key             no (default: hash of the row)
//	kind                type, transaction_type                         no (default payment)
//	provider_reference  reference, merchant_reference, paymesh_reference
//	provider_payment_id payment_id, charge_id
//	provider_refund_id  refund_id
//	settlement_id       payout_id
//	bank_reference      utr, rrn
//	amount              gross, gross_amount                            yes
//	currency                                                           yes
//	fee                 fees, mdr
//	tax                 gst, fee_tax
//	net                 net_amount
//	status              state
//	occurred_at         created_at, transaction_date, date
//	settled_at          settlement_date
//
// Amounts are minor units when they contain no decimal point ("250000"), otherwise major units
// converted with the currency's exponent ("2500.00" INR = 250000). kind is one of payment,
// refund, chargeback, chargeback_reversal, fee, tax, adjustment, payout. Timestamps are RFC 3339,
// "YYYY-MM-DD HH:MM:SS" (UTC) or "YYYY-MM-DD". Comma, semicolon and tab delimiters are detected
// from the header line; a UTF-8 BOM is ignored.

// ImportReport is the schema validation report of an imported file (08 §8.5).
type ImportReport struct {
	FileID   string     `json:"file_id,omitempty"`
	SHA256   string     `json:"sha256,omitempty"`
	Rows     int        `json:"rows"`
	Accepted int        `json:"accepted"`
	Rejected int        `json:"rejected"`
	Errors   []RowError `json:"errors,omitempty"`
}

// RowError describes one rejected row (1-based line number in the file).
type RowError struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// maxReportedErrors bounds the errors kept in the report.
const maxReportedErrors = 50

var columnAliases = map[string][]string{
	"id":                  {"id", "transactionid", "txnid", "sourcekey"},
	"kind":                {"kind", "type", "transactiontype"},
	"provider_reference":  {"providerreference", "reference", "merchantreference", "paymeshreference"},
	"provider_payment_id": {"providerpaymentid", "paymentid", "chargeid"},
	"provider_refund_id":  {"providerrefundid", "refundid"},
	"settlement_id":       {"settlementid", "payoutid"},
	"bank_reference":      {"bankreference", "utr", "rrn"},
	"amount":              {"amount", "gross", "grossamount"},
	"currency":            {"currency"},
	"fee":                 {"fee", "fees", "mdr"},
	"tax":                 {"tax", "gst", "feetax"},
	"net":                 {"net", "netamount"},
	"status":              {"status", "state"},
	"occurred_at":         {"occurredat", "createdat", "transactiondate", "date"},
	"settled_at":          {"settledat", "settlementdate"},
}

func normHeader(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.NewReplacer("_", "", "-", "", " ", "", ".", "").Replace(s)
}

// csvReader reads a report: UTF-8 text with a comma, semicolon or tab between the columns.
func csvReader(data []byte) (*csv.Reader, []string, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		return nil, nil, errors.New("the file is not valid UTF-8 text; export it as CSV")
	}
	line, _, _ := bytes.Cut(data, []byte("\n"))
	delim := ','
	if c := bytes.Count(line, []byte(";")); c > bytes.Count(line, []byte(",")) && c >= bytes.Count(line, []byte("\t")) {
		delim = ';'
	} else if bytes.Count(line, []byte("\t")) > bytes.Count(line, []byte(",")) {
		delim = '\t'
	}
	cr := csv.NewReader(bytes.NewReader(data))
	cr.Comma = delim
	cr.FieldsPerRecord = -1
	cr.TrimLeadingSpace = true
	header, err := cr.Read()
	if err != nil {
		return nil, nil, fmt.Errorf("could not read the header row: %w", err)
	}
	return cr, header, nil
}

// ParseReport parses an uploaded report: Adyen's settlement details report, recognised by its
// columns, or the generic layout. merchantAccount is the connection's Adyen account.
func ParseReport(data []byte, merchantAccount string) ([]*Record, *ImportReport, error) {
	cr, header, err := csvReader(data)
	if err != nil {
		return nil, nil, err
	}
	if cols, ok := adyenColumns(header); ok {
		return parseAdyen(cr, cols, merchantAccount)
	}
	recs, rep, err := ParseCSV(data)
	return append(recs, derivedPayouts(recs)...), rep, err
}

// derivedPayouts adds the payouts a file implies: rows that name a settlement_id the file has no
// payout row for. A file must hold all rows of such a payout.
func derivedPayouts(recs []*Record) []*Record {
	byID := map[string]*Record{}
	var out []*Record
	for _, r := range recs {
		if r.SettlementID != "" && r.Kind == string(sdk.TxnPayout) {
			byID[r.SettlementID] = nil
		}
	}
	for _, r := range recs {
		if r.SettlementID == "" {
			continue
		}
		p, seen := byID[r.SettlementID]
		if seen && p == nil {
			continue
		}
		if !seen {
			p = &Record{Source: r.Source, SourceKey: "payout:" + r.SettlementID, Kind: string(sdk.TxnPayout), SettlementID: r.SettlementID,
				Currency: r.Currency, Net: new(int64)}
			byID[r.SettlementID] = p
			out = append(out, p)
		}
		if r.Currency != p.Currency {
			p.Currency = "" // a payout has one currency
			continue
		}
		net := signedAmount(r)
		if r.Net != nil {
			net = *r.Net
			if signedAmount(r) < 0 && net > 0 {
				net = -net
			}
		} else {
			for _, v := range []*int64{r.Fee, r.Tax} {
				if v != nil {
					net -= *v
				}
			}
		}
		*p.Net += net
		if r.SettledAt != nil {
			p.SettledAt, p.OccurredAt, p.StatusRaw = r.SettledAt, r.SettledAt, "settled"
		}
		if p.BankReference == "" && r.SettledAt != nil {
			p.BankReference = r.BankReference
		}
	}
	for _, p := range out {
		p.Amount = absInt(*p.Net)
	}
	return slices.DeleteFunc(out, func(p *Record) bool { return p.Currency == "" })
}

// ParseCSV parses a report into normalized records (source provider_txn). Rows that fail
// validation are reported and skipped; a missing required column fails the whole file.
func ParseCSV(data []byte) ([]*Record, *ImportReport, error) {
	cr, header, err := csvReader(data)
	if err != nil {
		return nil, nil, err
	}
	cols := map[string]int{}
	byNorm := map[string]int{}
	for i, h := range header {
		byNorm[normHeader(h)] = i
	}
	for canon, aliases := range columnAliases {
		for _, a := range aliases {
			if i, ok := byNorm[a]; ok {
				cols[canon] = i
				break
			}
		}
	}
	for _, req := range []string{"amount", "currency"} {
		if _, ok := cols[req]; !ok {
			return nil, nil, fmt.Errorf("the header has no %s column", req)
		}
	}
	if _, ok := cols["provider_reference"]; !ok {
		if _, ok := cols["provider_payment_id"]; !ok {
			if _, ok := cols["provider_refund_id"]; !ok {
				return nil, nil, errors.New("the header needs a provider_reference, provider_payment_id or provider_refund_id column")
			}
		}
	}
	rep := &ImportReport{}
	var out []*Record
	seen := map[string]bool{}
	for {
		row, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			lineNo := 0
			var pe *csv.ParseError
			if errors.As(err, &pe) {
				lineNo = pe.Line
			}
			rep.Rows++
			rep.reject(lineNo, "malformed CSV row")
			// A structural error (unterminated quote) may desynchronise the reader: stop.
			if !errors.Is(err, csv.ErrFieldCount) {
				break
			}
			continue
		}
		if blankRow(row) {
			continue
		}
		lineNo, _ := cr.FieldPos(0)
		rep.Rows++
		rec, msg := parseRow(row, cols)
		if msg != "" {
			rep.reject(lineNo, msg)
			continue
		}
		if seen[rec.SourceKey] {
			rep.reject(lineNo, "duplicate transaction id "+rec.SourceKey)
			continue
		}
		seen[rec.SourceKey] = true
		rep.Accepted++
		out = append(out, rec)
	}
	return out, rep, nil
}

func (r *ImportReport) reject(line int, msg string) {
	r.Rejected++
	if len(r.Errors) < maxReportedErrors {
		r.Errors = append(r.Errors, RowError{Line: line, Message: msg})
	}
}

func blankRow(row []string) bool {
	for _, c := range row {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}

func parseRow(row []string, cols map[string]int) (*Record, string) {
	get := func(name string) string {
		i, ok := cols[name]
		if !ok || i >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[i])
	}
	rec := &Record{Source: SourceProviderTxn, Kind: string(sdk.TxnPayment)}
	if k := strings.ToLower(get("kind")); k != "" {
		switch sdk.TxnKind(k) {
		case sdk.TxnPayment, sdk.TxnRefund, sdk.TxnChargeback, sdk.TxnChargebackReversal, sdk.TxnFee, sdk.TxnTax,
			sdk.TxnAdjustment, sdk.TxnPayout:
			rec.Kind = k
		default:
			return nil, fmt.Sprintf("unknown kind %q", k)
		}
	}
	rec.Currency = strings.ToUpper(get("currency"))
	if !sdk.ValidCurrency(rec.Currency) {
		return nil, fmt.Sprintf("invalid currency %q", get("currency"))
	}
	amt, err := parseAmount(get("amount"), rec.Currency)
	if err != nil {
		return nil, "amount: " + err.Error()
	}
	if amt < 0 {
		// Some reports sign refunds negative; the record keeps magnitudes and the kind says the direction.
		amt = -amt
	}
	rec.Amount = amt
	for _, f := range []struct {
		col string
		dst **int64
	}{{"fee", &rec.Fee}, {"tax", &rec.Tax}, {"net", &rec.Net}} {
		if s := get(f.col); s != "" {
			v, err := parseAmount(s, rec.Currency)
			if err != nil {
				return nil, f.col + ": " + err.Error()
			}
			*f.dst = &v
		}
	}
	rec.ProviderReference, rec.ProviderPaymentID, rec.ProviderRefundID = get("provider_reference"), get("provider_payment_id"), get("provider_refund_id")
	rec.SettlementID, rec.BankReference = get("settlement_id"), get("bank_reference")
	if rec.ProviderReference == "" && rec.ProviderPaymentID == "" && rec.ProviderRefundID == "" && rec.Kind != string(sdk.TxnPayout) {
		// Never match on amount and date alone (08 §8.7).
		return nil, "the row has no provider_reference, provider_payment_id or provider_refund_id"
	}
	rec.StatusRaw = get("status")
	if rec.Kind == string(sdk.TxnRefund) {
		rec.State = NormalizeRefundState(rec.StatusRaw)
	} else {
		rec.State = NormalizePaymentState(rec.StatusRaw)
	}
	if rec.StatusRaw != "" && rec.State == "" {
		return nil, fmt.Sprintf("unknown status %q", rec.StatusRaw)
	}
	for _, f := range []struct {
		col string
		dst **time.Time
	}{{"occurred_at", &rec.OccurredAt}, {"settled_at", &rec.SettledAt}} {
		if s := get(f.col); s != "" {
			t, err := parseTime(s)
			if err != nil {
				return nil, fmt.Sprintf("%s: unrecognised time %q", f.col, s)
			}
			*f.dst = &t
		}
	}
	rec.SourceKey = get("id")
	if rec.SourceKey == "" {
		// Without an id the row content is the key, so importing the same file twice is a no-op.
		h := sha256.Sum256([]byte(strings.Join(row, "\x1f")))
		rec.SourceKey = "row:" + hex.EncodeToString(h[:16])
	}
	if len(rec.SourceKey) > 200 {
		return nil, "id is longer than 200 characters"
	}
	return rec, ""
}

func parseAmount(s, cur string) (int64, error) {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	if s == "" {
		return 0, errors.New("missing")
	}
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(strings.TrimPrefix(s, "-"), "+")
	var v int64
	var err error
	if strings.Contains(s, ".") {
		v, err = sdk.ParseDecimal(s, cur)
	} else {
		v, err = strconv.ParseInt(s, 10, 64)
	}
	if err != nil {
		return 0, fmt.Errorf("%q is not a valid amount", s)
	}
	if neg {
		v = -v
	}
	return v, nil
}

func parseTime(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05", time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, errors.New("unrecognised time")
}
