package exports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/vault"
)

// A customer's personal data, for a data subject's access request (DPDP Act s. 11, GDPR art. 15):
// one JSON document with everything PayMesh holds about one customer, decrypted. It is built like
// any export (a job writes an encrypted, expiring file) but only by callers who may read personal
// data. What payment providers hold is not included: they answer for their own records.

// CustomerData is the object name of a customer data export.
const CustomerData = "customer_data"

// customerDataPage is how many rows of each kind are read per transaction.
const customerDataPage = 500

// CreateCustomerData queues the data export of one customer. The caller must be allowed to read
// personal data; the request is audited as customer.data_exported.
func (s *Service) CreateCustomerData(ctx context.Context, sc db.Scope, customerID, createdBy string, a *audit.Event) (*Export, error) {
	if !ids.Valid(customerID, ids.Customer) {
		return nil, apierr.Missing("customer", customerID)
	}
	filters, err := json.Marshal(Filters{CustomerID: customerID})
	if err != nil {
		return nil, err
	}
	id := ids.New(ids.Export)
	now := s.now().UTC()
	var out *Export
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM customers WHERE id = $1 AND tenant_id = $2 AND environment = $3)`,
			customerID, sc.TenantID, sc.Environment).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return apierr.Missing("customer", customerID)
		}
		if err := checkActive(ctx, tx, sc); err != nil {
			return err
		}
		var err error
		out, err = scanExport(tx.QueryRow(ctx, `INSERT INTO exports (id, tenant_id, environment, objects, format, period_from, period_to,
				status, created_by, filters, include_pii)
			VALUES ($1,$2,$3,$4,'json',$5,$6,'pending',NULLIF($7,''),$8,true) RETURNING `+exportCols,
			id, sc.TenantID, sc.Environment, []string{CustomerData}, time.Unix(0, 0).UTC(), now, createdBy, filters))
		if err != nil {
			return err
		}
		if err := jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobBuild, TenantID: sc.TenantID, Environment: sc.Environment,
			Payload: map[string]string{"export_id": id}, UniqueKey: JobBuild + ":" + id, MaxAttempts: 5}); err != nil {
			return err
		}
		if a != nil {
			e := *a
			e.TenantID, e.Environment, e.Action, e.ObjectType, e.ObjectID = sc.TenantID, sc.Environment, "customer.data_exported", "customer", customerID
			e.Details = map[string]any{"export_id": id}
			if _, err := audit.Write(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// isCustomerData reports whether e is a customer data export.
func (e *Export) isCustomerData() bool { return len(e.Objects) == 1 && e.Objects[0] == CustomerData }

// jsonDoc writes one JSON object whose list members are streamed: no section is held in memory.
type jsonDoc struct {
	w     io.Writer
	first bool // the next member is the first of the document
	item  bool // an item was written to the open array
	err   error
}

func (d *jsonDoc) write(s string) {
	if d.err == nil {
		_, d.err = io.WriteString(d.w, s)
	}
}

func (d *jsonDoc) member(name string, v any) {
	b, err := json.Marshal(v)
	if err != nil && d.err == nil {
		d.err = err
	}
	if !d.first {
		d.write(",")
	}
	d.first = false
	d.write(fmt.Sprintf("%q:", name))
	d.write(string(b))
}

func (d *jsonDoc) open(name string) {
	if !d.first {
		d.write(",")
	}
	d.first = false
	d.write(fmt.Sprintf("%q:[", name))
	d.item = false
}

func (d *jsonDoc) add(v any) {
	b, err := json.Marshal(v)
	if err != nil && d.err == nil {
		d.err = err
	}
	if d.item {
		d.write(",")
	}
	d.item = true
	d.write(string(b))
}

func (d *jsonDoc) close() { d.write("]") }

// buildCustomerData writes the document of e's customer to w and returns the number of records.
func (s *Service) buildCustomerData(ctx context.Context, sc db.Scope, e *Export, w io.Writer) (int64, error) {
	cid := e.Filters.CustomerID
	d := &jsonDoc{w: w, first: true}
	d.write("{")
	d.member("object", "customer_data")
	d.member("generated_at", s.now().UTC().Format(time.RFC3339))
	d.member("livemode", sc.Environment == "live")
	d.member("note", "Personal data PayMesh holds about this customer for the merchant. Not included: what payment providers hold "+
		"about these payments (ask them), payments made without this customer's id, dispute evidence, payment links' contacts, "+
		"request-log IP addresses, blocklist entries, webhook events, provider webhooks received and the audit log.")
	var n int64
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		c, err := customerRecord(ctx, tx, sc, s.Vault, cid)
		if err != nil {
			return err
		}
		d.member("customer", c)
		n++
		return nil
	}); err != nil {
		return 0, err
	}
	for _, sec := range customerSections {
		d.open(sec.name)
		after := ""
		for {
			var page []map[string]any
			err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
				page = page[:0] // a retried transaction starts the page again
				rows, err := tx.Query(ctx, sec.query, sc.TenantID, sc.Environment, cid, after, customerDataPage)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					vals, err := rows.Values()
					if err != nil {
						return err
					}
					fields := rows.FieldDescriptions()
					rec := make(map[string]any, len(fields))
					for i, f := range fields {
						rec[f.Name] = vals[i]
					}
					page = append(page, rec)
				}
				if err := rows.Err(); err != nil {
					return err
				}
				rows.Close()
				for _, rec := range page {
					if err := decryptRecord(ctx, tx, sc, s.Vault, sec.table, rec); err != nil {
						return err
					}
					if sec.extra != nil {
						if err := sec.extra(ctx, tx, sc, s.Vault, rec); err != nil {
							return err
						}
					}
				}
				return nil
			})
			if err != nil {
				return n, err
			}
			for _, rec := range page {
				after, _ = rec["id"].(string)
				d.add(rec)
				n++
			}
			if d.err != nil {
				return n, d.err
			}
			if len(page) < customerDataPage {
				break
			}
		}
		d.close()
	}
	d.write("}\n")
	return n, d.err
}

// customerRecord is the customer row, decrypted.
func customerRecord(ctx context.Context, tx db.Tx, sc db.Scope, v *vault.Vault, id string) (map[string]any, error) {
	var ref string
	var name, email, phone, billing []byte
	var meta []byte
	var anonymised bool
	var created, updated time.Time
	err := tx.QueryRow(ctx, `SELECT coalesce(reference,''), name_enc, email_enc, phone_enc, billing_enc, metadata, anonymised_at IS NOT NULL,
		created_at, updated_at FROM customers WHERE id = $1 AND tenant_id = $2 AND environment = $3`, id, sc.TenantID, sc.Environment).
		Scan(&ref, &name, &email, &phone, &billing, &meta, &anonymised, &created, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &jobs.Permanent{Err: fmt.Errorf("exports: customer %s no longer exists", id)}
	}
	if err != nil {
		return nil, err
	}
	out := map[string]any{"id": id, "reference": ref, "anonymised": anonymised, "created_at": created, "updated_at": updated,
		"metadata": json.RawMessage(meta)}
	for col, blob := range map[string][]byte{"name": name, "email": email, "phone": phone, "billing": billing} {
		if blob == nil {
			continue
		}
		pt, err := v.DecryptField(ctx, tx, sc, "customers", id, col+"_enc", blob)
		if err != nil {
			return nil, fmt.Errorf("exports: decrypt customer %s: %w", id, err)
		}
		if col == "billing" && json.Valid(pt) {
			out["billing"] = json.RawMessage(pt)
		} else {
			out[col] = string(pt)
		}
	}
	return out, nil
}

// jsonColumns are the encrypted columns that hold JSON documents; the others hold text, which
// stays a string even when it reads as JSON (a numeric tax id, a buyer named "null").
var jsonColumns = map[string]bool{"payments.details_enc": true, "checkout_sessions.customer_enc": true, "invoices.buyer_address_enc": true}

// decryptRecord replaces every *_enc column of a record with its plaintext (as JSON for
// jsonColumns), named without the suffix, and drops empty ones.
func decryptRecord(ctx context.Context, tx db.Tx, sc db.Scope, v *vault.Vault, table string, rec map[string]any) error {
	id, _ := rec["id"].(string)
	for k, val := range rec {
		col, ok := strings.CutSuffix(k, "_enc")
		if !ok {
			continue
		}
		delete(rec, k)
		blob, _ := val.([]byte)
		if len(blob) == 0 {
			continue
		}
		pt, err := v.DecryptField(ctx, tx, sc, table, id, k, blob)
		if err != nil {
			return fmt.Errorf("exports: decrypt %s %s.%s: %w", table, id, k, err)
		}
		if jsonColumns[table+"."+k] && json.Valid(pt) {
			rec[col] = json.RawMessage(pt)
		} else {
			rec[col] = string(pt)
		}
	}
	return nil
}

// mandateVPA adds to a mandate record the UPI ID entered for it, which is kept only in the
// encrypted payload of its set-up operation (payments/mandates.go), and drops the helper columns.
func mandateVPA(ctx context.Context, tx db.Tx, sc db.Scope, v *vault.Vault, rec map[string]any) error {
	op, _ := rec["setup_operation"].(string)
	blob, _ := rec["setup_payload"].([]byte)
	delete(rec, "setup_operation")
	delete(rec, "setup_payload")
	if op == "" || len(blob) == 0 {
		return nil
	}
	pt, err := v.DecryptField(ctx, tx, sc, "operations", op, "payload_enc", blob)
	if err != nil {
		return fmt.Errorf("exports: decrypt operations %s.payload_enc: %w", op, err)
	}
	var p struct {
		VPA string `json:"vpa"`
	}
	if err := json.Unmarshal(pt, &p); err != nil {
		return fmt.Errorf("exports: mandate set-up payload %s: %w", op, err)
	}
	if p.VPA != "" {
		rec["vpa"] = p.VPA
	}
	return nil
}

// customerSections are the lists of the document. Each query takes $1 tenant, $2 environment,
// $3 customer id, $4 the last id of the previous page and $5 the page size, and returns rows in id
// order; columns ending in _enc are decrypted with the section's table, then extra runs.
var customerSections = []struct {
	name, table, query string
	extra              func(ctx context.Context, tx db.Tx, sc db.Scope, v *vault.Vault, rec map[string]any) error
}{
	{"payments", "payments", `SELECT id, created_at, order_id, amount, currency, status, amount_captured, amount_refunded, method_type,
		description, statement_descriptor, metadata, details_enc, method_pii_enc
		FROM payments WHERE tenant_id = $1 AND environment = $2 AND customer_id = $3 AND id > $4 ORDER BY id LIMIT $5`, nil},
	{"refunds", "refunds", `SELECT r.id, r.created_at, r.payment_id, r.amount, r.currency, r.status, r.reason, r.metadata
		FROM refunds r JOIN payments p ON p.id = r.payment_id AND p.tenant_id = r.tenant_id
		WHERE r.tenant_id = $1 AND r.environment = $2 AND p.customer_id = $3 AND r.id > $4 ORDER BY r.id LIMIT $5`, nil},
	{"disputes", "disputes", `SELECT d.id, d.created_at, d.payment_id, d.amount, d.currency, d.reason, d.status, d.closed_at
		FROM disputes d JOIN payments p ON p.id = d.payment_id AND p.tenant_id = d.tenant_id
		WHERE d.tenant_id = $1 AND d.environment = $2 AND p.customer_id = $3 AND d.id > $4 ORDER BY d.id LIMIT $5`, nil},
	{"checkout_sessions", "checkout_sessions", `SELECT cs.id, cs.created_at, cs.status, cs.amount, cs.currency, cs.customer_enc
		FROM checkout_sessions cs WHERE cs.tenant_id = $1 AND cs.environment = $2
		AND (cs.customer_id = $3 OR EXISTS (SELECT 1 FROM payments p WHERE p.tenant_id = cs.tenant_id AND p.checkout_session_id = cs.id
			AND p.customer_id = $3)) AND cs.id > $4 ORDER BY cs.id LIMIT $5`, nil},
	{"mandates", "mandates", `SELECT m.id, m.created_at, m.status, m.method_type, m.method, m.amount_rule, m.max_amount, m.currency,
		m.frequency, m.start_at, m.end_at, m.metadata, op.id AS setup_operation, op.payload_enc AS setup_payload
		FROM mandates m LEFT JOIN LATERAL (SELECT o.id, o.payload_enc FROM operations o WHERE o.target_id = m.id AND o.tenant_id = m.tenant_id
			AND o.environment = m.environment AND o.kind = 'mandate_create' AND o.payload_enc IS NOT NULL ORDER BY o.created_at DESC, o.id DESC LIMIT 1) op ON true
		WHERE m.tenant_id = $1 AND m.environment = $2 AND m.customer_id = $3 AND m.id > $4 ORDER BY m.id LIMIT $5`, mandateVPA},
	{"subscriptions", "subscriptions", `SELECT s.id, s.created_at, s.status, p.name AS plan, s.amount, s.currency, s.frequency,
		s.cancelled_at, s.metadata FROM subscriptions s JOIN plans p ON p.id = s.plan_id AND p.tenant_id = s.tenant_id
		WHERE s.tenant_id = $1 AND s.environment = $2 AND s.customer_id = $3 AND s.id > $4 ORDER BY s.id LIMIT $5`, nil},
	{"invoices", "invoices", `SELECT id, created_at, kind, status, number, issued_at, amount, currency, buyer_name_enc, buyer_tax_id_enc,
		buyer_address_enc FROM invoices WHERE tenant_id = $1 AND environment = $2 AND customer_id = $3 AND id > $4 ORDER BY id LIMIT $5`, nil},
	{"payment_methods", "payment_method_tokens", `SELECT id, created_at, type, display, status FROM payment_method_tokens
		WHERE tenant_id = $1 AND environment = $2 AND customer_id = $3 AND id > $4 ORDER BY id LIMIT $5`, nil},
	{"portal_sessions", "customer_portal_sessions", `SELECT id, created_at, expires_at, revoked_at, last_used_at FROM customer_portal_sessions
		WHERE tenant_id = $1 AND environment = $2 AND customer_id = $3 AND id > $4 ORDER BY id LIMIT $5`, nil},
}
