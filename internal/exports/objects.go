package exports

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/vault"
)

// Objects are the exportable object types (04 §4.11.8, OpenAPI ExportCreateRequest).
var Objects = []string{"payments", "refunds", "attempts", "events", "disputes", "customers", "reconciliation_items", "invoices", "transfers",
	"transfer_entries"}

// PIIColumns are masked unless the downloader holds customers:read_pii (09 §9.6).
var PIIColumns = []string{"name", "email", "phone", "buyer_name", "buyer_tax_id"}

type column struct {
	name string
	expr string
}

// objectDef describes how one object type is exported. Columns are documented and stable
// within an API version (08 §8.11); new columns are only appended.
type objectDef struct {
	name    string // export object name (plural)
	single  string // value of the "object" column
	prefix  string // id prefix (ids are time-ordered ULIDs, used for keyset pagination)
	table   string
	cols    []column
	filters map[string]string // filter key → SQL expression
	// when is the time the period applies to (default t.created_at). With another one the scan is not
	// bounded by ids, which are created_at ordered.
	when string
	// where is an extra condition.
	where string
	// post rewrites a row in place (decryption of personal data).
	post func(ctx context.Context, tx db.Tx, sc db.Scope, v *vault.Vault, includePII bool, vals []any) error
}

var defs = map[string]*objectDef{
	"payments": {name: "payments", single: "payment", prefix: ids.Payment, table: "payments",
		cols: []column{{"id", "t.id"}, {"created_at", "t.created_at"}, {"updated_at", "t.updated_at"}, {"status", "t.status"},
			{"amount", "t.amount"}, {"currency", "t.currency"}, {"amount_captured", "t.amount_captured"},
			{"amount_refunded", "t.amount_refunded"}, {"amount_refund_pending", "t.amount_refund_pending"},
			{"method_type", "t.method_type"}, {"order_id", "t.order_id"}, {"customer_id", "t.customer_id"},
			{"connection_id", "t.selected_connection_id"}, {"attempt_count", "t.attempt_count"}, {"late_success", "t.late_success"},
			{"outcome_uncertain", "t.outcome_uncertain"}, {"failure_code", "t.failure_code"}, {"description", "t.description"},
			{"metadata", "t.metadata"}},
		filters: map[string]string{"connection_id": "t.selected_connection_id", "status": "t.status", "currency": "t.currency"}},
	"refunds": {name: "refunds", single: "refund", prefix: ids.Refund, table: "refunds",
		cols: []column{{"id", "t.id"}, {"created_at", "t.created_at"}, {"completed_at", "t.completed_at"}, {"payment_id", "t.payment_id"},
			{"attempt_id", "t.attempt_id"}, {"connection_id", "t.connection_id"}, {"amount", "t.amount"}, {"currency", "t.currency"},
			{"status", "t.status"}, {"reason", "t.reason"}, {"refund_reference", "t.refund_reference"},
			{"provider_refund_id", "t.provider_refund_id"}, {"origin", "t.origin"}, {"failure_code", "t.failure_code"},
			{"metadata", "t.metadata"}},
		filters: map[string]string{"connection_id": "t.connection_id", "status": "t.status", "currency": "t.currency"}},
	"attempts": {name: "attempts", single: "payment_attempt", prefix: ids.Attempt, table: "payment_attempts",
		cols: []column{{"id", "t.id"}, {"created_at", "t.created_at"}, {"completed_at", "t.completed_at"}, {"payment_id", "t.payment_id"},
			{"sequence", "t.sequence"}, {"connection_id", "t.connection_id"}, {"provider", "t.adapter_code"},
			{"method_type", "t.method_type"}, {"flow", "t.flow"}, {"status", "t.status"}, {"amount", "t.amount"},
			{"currency", "t.currency"}, {"amount_captured", "t.amount_captured"}, {"provider_reference", "t.provider_reference"},
			{"provider_payment_id", "t.provider_payment_id"}, {"failure_code", "t.failure_code"},
			{"failure_category", "t.failure_category"}, {"failover_reason", "t.failover_reason"},
			{"three_ds_requested", "t.three_ds_requested"}, {"reattempt_reason", "t.reattempt_reason"}, {"provider_fee", "t.provider_fee"},
			{"provider_tax", "t.provider_tax"}, {"latency_ms", "t.latency_ms"}},
		filters: map[string]string{"connection_id": "t.connection_id", "status": "t.status", "currency": "t.currency"}},
	"events": {name: "events", single: "event", prefix: ids.Event, table: "outbox_events",
		cols: []column{{"id", "t.id"}, {"created_at", "t.created_at"}, {"type", "t.type"}, {"object_type", "t.object_type"},
			{"object_id", "t.object_id"}, {"sequence", "t.sequence"}, {"payload", "t.payload"}},
		filters: map[string]string{}},
	"disputes": {name: "disputes", single: "dispute", prefix: ids.Dispute, table: "disputes",
		cols: []column{{"id", "t.id"}, {"created_at", "t.created_at"}, {"updated_at", "t.updated_at"}, {"payment_id", "t.payment_id"},
			{"attempt_id", "t.attempt_id"}, {"connection_id", "t.connection_id"}, {"provider_dispute_id", "t.provider_dispute_id"},
			{"amount", "t.amount"}, {"currency", "t.currency"}, {"reason", "t.reason"},
			{"network_reason_code", "t.network_reason_code"}, {"status", "t.status"}, {"evidence_due_by", "t.evidence_due_by"},
			{"closed_at", "t.closed_at"}},
		filters: map[string]string{"connection_id": "t.connection_id", "status": "t.status", "currency": "t.currency"}},
	"customers": {name: "customers", single: "customer", prefix: ids.Customer, table: "customers",
		cols: []column{{"id", "t.id"}, {"created_at", "t.created_at"}, {"updated_at", "t.updated_at"}, {"reference", "t.reference"},
			{"name", "t.name_enc"}, {"email", "t.email_enc"}, {"phone", "t.phone_enc"},
			{"anonymised", "t.anonymised_at IS NOT NULL"}, {"metadata", "t.metadata"}},
		filters: map[string]string{}, post: decryptCustomer},
	// For tax returns: one row per issued invoice or credit note, by the time it was issued. The buyer's name and tax number are personal data.
	"invoices": {name: "invoices", single: "invoice", prefix: ids.Invoice, table: "invoices",
		cols: []column{{"id", "t.id"}, {"created_at", "t.created_at"}, {"kind", "t.kind"}, {"status", "t.status"}, {"number", "t.number"},
			{"issue_date", "to_char(t.issue_date, 'YYYY-MM-DD')"}, {"title", "t.title"}, {"payment_id", "t.payment_id"}, {"order_id", "t.order_id"},
			{"customer_id", "t.customer_id"}, {"invoice_id", "t.invoice_id"},
			{"invoice_number", "(SELECT o.number FROM invoices o WHERE o.id = t.invoice_id)"}, {"refund_id", "t.refund_id"},
			{"currency", "t.currency"}, {"amount", "t.amount"}, {"taxable_amount", "t.taxable_amount"}, {"tax_amount", "t.tax_amount"},
			{"taxes", "t.taxes"}, {"place_of_supply", "t.place_of_supply"}, {"buyer_name", "t.buyer_name_enc"}, {"buyer_tax_id", "t.buyer_tax_id_enc"}},
		filters: map[string]string{"currency": "t.currency"}, post: decryptBuyer,
		// A return counts documents by their date, and a draft is not one yet.
		when: "t.issued_at", where: "t.status = 'issued'"},
	"transfers": {name: "transfers", single: "transfer", prefix: ids.Transfer, table: "transfers",
		cols: []column{{"id", "t.id"}, {"created_at", "t.created_at"}, {"processed_at", "t.processed_at"}, {"payment_id", "t.payment_id"},
			{"recipient_id", "t.recipient_id"}, {"recipient_name", recipientOf("name")},
			{"recipient_reference", recipientOf("reference")}, {"connection_id", "t.connection_id"},
			{"provider_transfer_id", "t.provider_transfer_id"}, {"amount", "t.amount"}, {"amount_reversed", "t.amount_reversed"},
			{"currency", "t.currency"}, {"status", "t.status"}, {"on_hold", "t.on_hold"}, {"hold_until", "t.hold_until"},
			{"settlement_status", "t.settlement_status"}, {"failure_code", "t.failure_code"}, {"description", "t.description"},
			{"metadata", "t.metadata"}},
		filters: map[string]string{"connection_id": "t.connection_id", "status": "t.status", "currency": "t.currency",
			"recipient_id": "t.recipient_id"}},
	// Sellers' statements: what reached each recipient (positive) and what was taken back (negative).
	"transfer_entries": {name: "transfer_entries", single: "transfer_entry", prefix: ids.TransferEntry, table: "transfer_entries",
		cols: []column{{"id", "t.id"}, {"created_at", "t.created_at"}, {"type", "t.type"}, {"recipient_id", "t.recipient_id"},
			{"recipient_name", recipientOf("name")}, {"recipient_reference", recipientOf("reference")},
			{"transfer_id", "t.transfer_id"}, {"payment_id", "t.payment_id"}, {"reversal_id", "t.reversal_id"},
			{"refund_id", "(SELECT v.refund_id FROM transfer_reversals v WHERE v.id = t.reversal_id)"}, {"amount", "t.amount"},
			{"currency", "t.currency"}, {"description", "(SELECT x.description FROM transfers x WHERE x.id = t.transfer_id)"}},
		filters: map[string]string{"currency": "t.currency", "recipient_id": "t.recipient_id",
			"connection_id": "(SELECT x.connection_id FROM transfers x WHERE x.id = t.transfer_id)"}},
	"reconciliation_items": {name: "reconciliation_items", single: "reconciliation_item", prefix: ids.ReconItem, table: "reconciliation_items",
		cols: []column{{"id", "t.id"}, {"created_at", "t.created_at"}, {"run_id", "t.run_id"},
			{"connection_id", "(SELECT r.connection_id FROM reconciliation_runs r WHERE r.id = t.run_id)"}, {"outcome", "t.outcome"},
			{"status", "t.status"}, {"paymesh_object_type", "t.paymesh_object_type"}, {"paymesh_object_id", "t.paymesh_object_id"},
			{"amount_difference", "t.amount_difference"}, {"resolution", "t.resolution"}, {"resolved_by", "t.resolved_by"},
			{"resolved_at", "t.resolved_at"}, {"note", "t.note"}, {"details", "t.details"}},
		filters: map[string]string{"connection_id": "(SELECT r.connection_id FROM reconciliation_runs r WHERE r.id = t.run_id)",
			"status": "t.status"}},
}

func recipientOf(col string) string {
	return "(SELECT r." + col + " FROM transfer_recipients r WHERE r.id = t.recipient_id)"
}

// decryptCustomer replaces the encrypted name/email/phone columns (indexes 4–6) with plaintext,
// masked unless the export includes personal data.
func decryptCustomer(ctx context.Context, tx db.Tx, sc db.Scope, v *vault.Vault, includePII bool, vals []any) error {
	id, _ := vals[0].(string)
	for i, colName := range []string{"name_enc", "email_enc", "phone_enc"} {
		blob, _ := vals[4+i].([]byte)
		if blob == nil {
			vals[4+i] = nil
			continue
		}
		pt, err := v.DecryptField(ctx, tx, sc, "customers", id, colName, blob)
		if err != nil {
			return fmt.Errorf("exports: decrypt customer %s: %w", id, err)
		}
		s := string(pt)
		if !includePII {
			s = MaskPII(PIIColumns[i], s)
		}
		vals[4+i] = s
	}
	return nil
}

// decryptBuyer replaces the buyer's encrypted name and tax number (the last two columns).
func decryptBuyer(ctx context.Context, tx db.Tx, sc db.Scope, v *vault.Vault, includePII bool, vals []any) error {
	id, _ := vals[0].(string)
	n := len(vals)
	for i, col := range []string{"buyer_name_enc", "buyer_tax_id_enc"} {
		blob, _ := vals[n-2+i].([]byte)
		if blob == nil {
			vals[n-2+i] = nil
			continue
		}
		pt, err := v.DecryptField(ctx, tx, sc, "invoices", id, col, blob)
		if err != nil {
			return fmt.Errorf("exports: decrypt invoice %s: %w", id, err)
		}
		s := string(pt)
		if !includePII {
			s = MaskPII([]string{"buyer_name", "buyer_tax_id"}[i], s)
		}
		vals[n-2+i] = s
	}
	return nil
}

// MaskPII masks one personal data column value the way the customers API does.
func MaskPII(col, v string) string {
	switch col {
	case "name", "buyer_name":
		return customers.MaskName(v)
	case "email":
		return customers.MaskEmail(v)
	case "phone", "buyer_tax_id":
		return customers.MaskPhone(v)
	}
	return v
}

// timeFormat renders timestamps as RFC 3339 UTC with milliseconds (notes §6).
const timeFormat = "2006-01-02T15:04:05.000Z07:00"

// csvValue renders a column value for CSV. Strings that a spreadsheet would evaluate as a
// formula are prefixed with an apostrophe (CSV injection).
func csvValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return escapeFormula(x)
	case time.Time:
		return x.UTC().Format(timeFormat)
	case bool:
		return strconv.FormatBool(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int16:
		return strconv.FormatInt(int64(x), 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	b, err := json.Marshal(jsonValue(v))
	if err != nil {
		return ""
	}
	return string(b)
}

func escapeFormula(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// jsonValue normalises a column value for JSON Lines.
func jsonValue(v any) any {
	switch x := v.(type) {
	case time.Time:
		return x.UTC().Format(timeFormat)
	}
	return v
}
