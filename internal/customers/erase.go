package customers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/idempotency"
)

// Data subject erasure (09 §9.6). Erase anonymises the customer row; the personal data copied
// from it into payments, checkout sessions, mandates and blocklists is removed by the caller
// (payments.Engine.EraseCustomerData, risk.PGFacts.EraseListValues), which is why Erase returns
// the customer as it was. Stored idempotent responses that show the customer are rewritten
// (ScrubStoredResponses) so that a replay of the original request cannot return the erased
// data.

// GetForShare reads a customer and holds a share lock on its row until the transaction ends.
// A payment attaching the customer uses it: an erasure (row update) then waits for the payment
// to commit, so its scan sees the payment, and a payment that waited for an erasure sees the
// customer as anonymised.
func (s *Store) GetForShare(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*Customer, error) {
	c, err := s.scan(ctx, tx, sc, tx.QueryRow(ctx, `SELECT `+cols+` FROM customers WHERE id=$1 AND tenant_id=$2 AND environment=$3 FOR SHARE`,
		id, sc.TenantID, sc.Environment))
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, ErrNotFound
	}
	return c, err
}

// Erase anonymises a customer and returns the customer as it was (with its identifiers) and as
// it is now. It is safe to repeat: an anonymised customer is returned again, with no
// identifiers left.
func (s *Store) Erase(ctx context.Context, tx db.Tx, sc db.Scope, id string) (before, after *Customer, err error) {
	before, err = s.scan(ctx, tx, sc, tx.QueryRow(ctx, `SELECT `+cols+` FROM customers WHERE id=$1 AND tenant_id=$2 AND environment=$3 FOR UPDATE`,
		id, sc.TenantID, sc.Environment))
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE customers SET name_enc=NULL, email_enc=NULL, phone_enc=NULL, email_hash=NULL, phone_hash=NULL,
		reference=NULL, metadata='{}', anonymised_at=coalesce(anonymised_at, now()) WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
		id, sc.TenantID, sc.Environment); err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE payment_method_tokens SET status='detached'
		WHERE customer_id=$1 AND tenant_id=$2 AND environment=$3 AND status='active'`, id, sc.TenantID, sc.Environment); err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sticky_routes WHERE customer_id=$1 AND tenant_id=$2 AND environment=$3`,
		id, sc.TenantID, sc.Environment); err != nil {
		return nil, nil, err
	}
	if _, err := s.ScrubStoredResponses(ctx, tx, sc, []string{id}); err != nil {
		return nil, nil, err
	}
	after, err = s.Get(ctx, tx, sc, id)
	return before, after, err
}

// Stored responses are encrypted with the tenant's data key (idempotency_records.response_enc,
// migration 0015) at the idempotency package's coordinates. Rows stored before that keep a
// plaintext response_body.
const (
	storedTable  = idempotency.SealTable
	storedColumn = idempotency.SealColumn
)

// ScrubStoredResponses removes personal data from the stored idempotent responses of the given
// resources (idempotency_records.resource_id), so that replaying the request that created or
// changed them returns the object without it. The records themselves stay: the key remains
// used, and a replay does not create the resource again. Returns the number rewritten.
func (s *Store) ScrubStoredResponses(ctx context.Context, tx db.Tx, sc db.Scope, resourceIDs []string) (int, error) {
	if len(resourceIDs) == 0 {
		return 0, nil
	}
	rows, err := tx.Query(ctx, `SELECT key, response_body, response_enc FROM idempotency_records
		WHERE tenant_id=$1 AND environment=$2 AND resource_id = ANY($3) AND (response_body IS NOT NULL OR response_enc IS NOT NULL)
		FOR UPDATE`, sc.TenantID, sc.Environment, resourceIDs)
	if err != nil {
		return 0, err
	}
	type rec struct {
		key       string
		body, enc []byte
	}
	var recs []rec
	for rows.Next() {
		var r rec
		if err := rows.Scan(&r.key, &r.body, &r.enc); err != nil {
			rows.Close()
			return 0, err
		}
		recs = append(recs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, r := range recs {
		body := r.body
		if r.enc != nil {
			if body, err = s.Vault.DecryptField(ctx, tx, sc, storedTable, r.key, storedColumn, r.enc); err != nil {
				return n, err
			}
		}
		out, changed := ScrubPersonalData(body)
		if !changed {
			continue
		}
		if r.enc != nil {
			enc, err := s.Vault.EncryptField(ctx, tx, sc, storedTable, r.key, storedColumn, out)
			if err != nil {
				return n, err
			}
			_, err = tx.Exec(ctx, `UPDATE idempotency_records SET response_enc=$4 WHERE tenant_id=$1 AND environment=$2 AND key=$3`,
				sc.TenantID, sc.Environment, r.key, enc)
			if err != nil {
				return n, err
			}
		} else if _, err := tx.Exec(ctx, `UPDATE idempotency_records SET response_body=$4 WHERE tenant_id=$1 AND environment=$2 AND key=$3`,
			sc.TenantID, sc.Environment, r.key, out); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// personalKeys are object fields that carry a customer's personal data in API objects of an
// erased customer (customers, payments, checkout sessions, mandates).
var personalKeys = []string{"email", "phone", "billing_address", "shipping_address", "billing", "shipping", "browser_info",
	"vpa", "ip", "client_ip"}

// ScrubPersonalData removes personal data from a JSON document: every customer object (object
// "customer", or a "customer" field) keeps only its id and non-personal fields and is marked
// anonymised; personalKeys are dropped everywhere. It reports whether anything changed.
func ScrubPersonalData(b []byte) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return b, false
	}
	if !scrubValue(v, false) {
		return b, false
	}
	out, err := json.Marshal(v)
	if err != nil {
		return b, false
	}
	return out, true
}

// scrubValue scrubs v in place; customer marks a customer object.
func scrubValue(v any, customer bool) bool {
	changed := false
	switch t := v.(type) {
	case map[string]any:
		if customer || t["object"] == "customer" {
			for _, k := range []string{"name", "reference"} {
				if _, ok := t[k]; ok {
					delete(t, k)
					changed = true
				}
			}
			if m, ok := t["metadata"].(map[string]any); ok && len(m) > 0 {
				t["metadata"] = map[string]any{}
				changed = true
			}
			if a, ok := t["anonymised"]; ok && a != true {
				t["anonymised"] = true
				changed = true
			}
		}
		for _, k := range personalKeys {
			if _, ok := t[k]; ok {
				delete(t, k)
				changed = true
			}
		}
		for k, c := range t {
			if scrubValue(c, k == "customer") {
				changed = true
			}
		}
	case []any:
		for _, c := range t {
			if scrubValue(c, false) {
				changed = true
			}
		}
	}
	return changed
}
