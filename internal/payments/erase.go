package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/messages"
	"github.com/paymesh/paymesh/internal/risk"
)

// Customer erasure (09 §9.6). DELETE /v1/customers/{id} anonymises the customer row
// (customers.Store.Erase); EraseCustomerData then removes the personal data that was copied
// from the customer, or collected with its payments, elsewhere: the customer, billing,
// shipping, browser and client-IP parts of payments.details_enc, checkout session prefills,
// finished mandate set-up payloads (the VPA), stored idempotent responses, the customer's IP
// in request logs of checkout calls, blocklist display values, and the content of queued SMS or
// WhatsApp messages about its payments and subscriptions (their record keeps the masked number). What accounting,
// reconciliation, refunds and disputes need stays: amounts, ids, statuses, provider references,
// the masked VPA, mandate terms.

// eraseBatch is the number of payments scrubbed per transaction (a variable for tests).
var eraseBatch = 200

// ErasureSummary counts what EraseCustomerData changed.
type ErasureSummary struct {
	Payments         int   // payment details rewritten
	Sessions         int   // checkout session prefills removed
	Operations       int   // finished mandate set-up payloads removed
	StoredResponses  int   // stored idempotent responses scrubbed
	RequestLogIPs    int64 // request log IP addresses removed
	BlocklistEntries int64 // blocklist display values removed
	Messages         int64 // queued SMS or WhatsApp messages given up (internal/messages)
}

// erasedMessage is the last_error of a queued customer message given up by an erasure.
const erasedMessage = "the customer's data was erased"

// erase removes the personal data from payment details and reports whether anything changed.
// The customer id, mandate terms, debit time and masked VPA stay.
func (d *Details) erase() bool {
	changed := false
	if c := d.Customer; c != nil && (c.Name != "" || c.Email != "" || c.Phone != "" || c.Reference != "") {
		d.Customer = &sdk.Customer{ID: c.ID}
		changed = true
	}
	if d.VPA != "" {
		if d.VPAMasked == "" {
			d.VPAMasked = sdk.MaskVPA(d.VPA)
		}
		d.VPA = ""
		changed = true
	}
	if d.Billing != nil || d.Shipping != nil || d.BrowserInfo != nil || d.IP != "" || d.IPCountry != "" {
		d.Billing, d.Shipping, d.BrowserInfo, d.IP, d.IPCountry = nil, nil, nil, "", ""
		changed = true
	}
	return changed
}

// EraseCustomerData removes an erased customer's personal data from its payments, their
// checkout sessions and its mandates; blocklist entries matching an identifier found there
// lose their display value in the same transaction. (The identifiers of the customer row
// itself are handled with the row: EraseSubjectLists.) Payments are scrubbed in batches,
// each in its own transaction, so any number of payments is handled; every step is
// idempotent, so an interrupted erasure is completed by running it again.
func (e *Engine) EraseCustomerData(ctx context.Context, s db.Scope, customerID string) (ErasureSummary, error) {
	var sum ErasureSummary
	var afterAt time.Time
	afterID := ""
	for {
		var b *erasedBatch
		err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
			var err error
			b, err = e.erasePayments(ctx, tx, s, customerID, afterAt, afterID, &sum)
			return err
		})
		if err != nil {
			return sum, err
		}
		if b.n == 0 {
			break
		}
		afterAt, afterID = b.afterAt, b.afterID
		// What surrounds the payments is scrubbed in a second transaction, after the payment
		// locks are released: checkout locks a session before its payment, so holding both
		// here could deadlock.
		if err := e.DB.Tenant(ctx, s, func(tx db.Tx) error { return e.eraseAround(ctx, tx, s, b, &sum) }); err != nil {
			return sum, err
		}
		if b.n < eraseBatch {
			break
		}
		if err := ctx.Err(); err != nil {
			return sum, err
		}
	}
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		if err := e.eraseMandates(ctx, tx, s, customerID, &sum); err != nil {
			return err
		}
		return e.eraseSubscriptionMessages(ctx, tx, s, customerID, &sum)
	})
	return sum, err
}

// eraseSubscriptionMessages gives up the queued messages about the customer's subscriptions: they
// hold its phone number (messages about its payments go with each batch, eraseAround).
func (e *Engine) eraseSubscriptionMessages(ctx context.Context, tx db.Tx, s db.Scope, customerID string, sum *ErasureSummary) error {
	rows, err := tx.Query(ctx, `SELECT id FROM subscriptions WHERE tenant_id=$1 AND environment=$2 AND customer_id=$3`,
		s.TenantID, s.Environment, customerID)
	if err != nil {
		return err
	}
	var subs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		subs = append(subs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	n, err := messages.DropQueued(ctx, tx, s, subs, erasedMessage)
	sum.Messages += n
	return err
}

// EraseSubjectLists removes the display value of blocklist entries matching the identifiers of
// a customer being erased, inside the transaction that anonymises it (the identifiers are gone
// once it commits). Without a facts store it does nothing.
func (e *Engine) EraseSubjectLists(ctx context.Context, tx db.Tx, s db.Scope, c *customers.Customer) (int64, error) {
	if e.Facts == nil || c == nil {
		return 0, nil
	}
	var ids risk.Identifiers
	ids.Add(c.Email, c.Phone, "")
	return e.Facts.EraseListValues(ctx, tx, s, ids)
}

// erasedBatch is one batch of the customer's payments: how many were read, the position
// after it, and the ids of the payments and their checkout sessions.
type erasedBatch struct {
	n                 int
	afterAt           time.Time
	afterID           string
	objects, sessions []string
}

// erasePayments scrubs the details of the next batch of the customer's payments after
// (afterAt, afterID), and the display value of blocklist entries matching an identifier found
// in them.
func (e *Engine) erasePayments(ctx context.Context, tx db.Tx, s db.Scope, customerID string, afterAt time.Time, afterID string,
	sum *ErasureSummary) (*erasedBatch, error) {
	// FOR UPDATE: engine steps rewrite details_enc from the row they locked, so none can put
	// back the details read before this batch.
	rows, err := tx.Query(ctx, `SELECT id, created_at, details_enc, coalesce(checkout_session_id,'') FROM payments
		WHERE tenant_id=$1 AND environment=$2 AND customer_id=$3 AND (created_at, id) > ($4, $5)
		ORDER BY created_at, id LIMIT $6 FOR UPDATE`, s.TenantID, s.Environment, customerID, afterAt, afterID, eraseBatch)
	if err != nil {
		return nil, err
	}
	recs, err := scanPaymentCopies(rows)
	if err != nil {
		return nil, err
	}
	b := &erasedBatch{n: len(recs)}
	if len(recs) == 0 {
		return b, nil
	}
	b.afterAt, b.afterID = recs[len(recs)-1].created, recs[len(recs)-1].id
	for _, r := range recs {
		b.add(r.id, r.session)
	}
	return b, e.scrubDetails(ctx, tx, s, recs, sum)
}

// paymentCopy is a locked payment row as far as the erasure needs it.
type paymentCopy struct {
	id      string
	created time.Time
	enc     []byte
	session string
}

func scanPaymentCopies(rows pgx.Rows) ([]paymentCopy, error) {
	defer rows.Close()
	var out []paymentCopy
	for rows.Next() {
		var r paymentCopy
		if err := rows.Scan(&r.id, &r.created, &r.enc, &r.session); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (b *erasedBatch) add(payment, session string) {
	b.objects = append(b.objects, payment)
	if session != "" {
		b.sessions = append(b.sessions, session)
		b.objects = append(b.objects, session)
	}
}

// scrubDetails removes the personal data from the details of locked payments, and the display
// value of blocklist entries matching an identifier found in them.
func (e *Engine) scrubDetails(ctx context.Context, tx db.Tx, s db.Scope, recs []paymentCopy, sum *ErasureSummary) error {
	var found risk.Identifiers
	for _, r := range recs {
		if len(r.enc) == 0 {
			continue
		}
		plain, err := e.Vault.DecryptField(ctx, tx, s, "payments", r.id, "details_enc", r.enc)
		if err != nil {
			return fmt.Errorf("decrypt payment details %s: %w", r.id, err)
		}
		d := &Details{}
		if err := json.Unmarshal(plain, d); err != nil {
			return fmt.Errorf("payment details %s: %w", r.id, err)
		}
		if c := d.Customer; c != nil {
			found.Add(c.Email, c.Phone, "")
		}
		found.Add("", "", d.VPA)
		if !d.erase() {
			continue
		}
		if plain, err = json.Marshal(d); err != nil {
			return err
		}
		enc, err := e.Vault.EncryptField(ctx, tx, s, "payments", r.id, "details_enc", plain)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE payments SET details_enc=$3 WHERE id=$1 AND created_at=$2 AND tenant_id=$4 AND environment=$5`,
			r.id, r.created, enc, s.TenantID, s.Environment); err != nil {
			return err
		}
		sum.Payments++
	}
	if e.Facts != nil {
		m, err := e.Facts.EraseListValues(ctx, tx, s, found)
		sum.BlocklistEntries += m
		if err != nil {
			return err
		}
	}
	return nil
}

// GuestPayment names a payment without a customer whose personal data is to be erased.
type GuestPayment struct {
	ID        string
	CreatedAt time.Time
	SessionID string // its checkout session, if any
}

// EraseGuestPayments removes the personal data of payments that name no customer, as
// EraseCustomerData does for the payments of one, and marks them (payments.guest_erased_at).
// The caller decides that they are final and old enough. Everything, record included, is one
// transaction. Payments that were erased or got a customer meanwhile are left out of erased.
func (e *Engine) EraseGuestPayments(ctx context.Context, s db.Scope, ps []GuestPayment, record func(tx db.Tx, erased int) error) (erased int, err error) {
	if len(ps) == 0 {
		return 0, nil
	}
	var b erasedBatch
	var paymentIDs []string
	from, to := ps[0].CreatedAt, ps[0].CreatedAt
	for _, p := range ps {
		b.add(p.ID, p.SessionID)
		paymentIDs = append(paymentIDs, p.ID)
		if p.CreatedAt.Before(from) {
			from = p.CreatedAt
		}
		if p.CreatedAt.After(to) {
			to = p.CreatedAt
		}
	}
	err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		var sum ErasureSummary
		if err := db.KeepUpdatedAt(ctx, tx); err != nil {
			return err
		}
		// Sessions before payments, the order in which checkout locks them.
		if err := e.eraseAround(ctx, tx, s, &b, &sum); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, created_at, details_enc, coalesce(checkout_session_id,'') FROM payments
			WHERE tenant_id=$1 AND environment=$2 AND id = ANY($3) AND created_at BETWEEN $4 AND $5
			AND customer_id IS NULL AND guest_erased_at IS NULL ORDER BY created_at, id FOR UPDATE`, s.TenantID, s.Environment, paymentIDs, from, to)
		if err != nil {
			return err
		}
		recs, err := scanPaymentCopies(rows)
		if err != nil {
			return err
		}
		if erased = len(recs); erased == 0 {
			return nil
		}
		if err := e.scrubDetails(ctx, tx, s, recs, &sum); err != nil {
			return err
		}
		locked := make([]string, len(recs))
		for i, r := range recs {
			locked[i] = r.id
		}
		if _, err := tx.Exec(ctx, `UPDATE payments SET guest_erased_at=now() WHERE tenant_id=$1 AND environment=$2 AND id = ANY($3)
			AND created_at BETWEEN $4 AND $5`, s.TenantID, s.Environment, locked, from, to); err != nil {
			return err
		}
		return record(tx, erased)
	})
	if err != nil {
		return 0, err
	}
	return erased, nil
}

// eraseAround scrubs what surrounds a batch of payments: checkout session prefills, payment page orders, stored
// idempotent responses, and the customer's IP in request logs.
func (e *Engine) eraseAround(ctx context.Context, tx db.Tx, s db.Scope, b *erasedBatch, sum *ErasureSummary) error {
	if len(b.sessions) > 0 {
		tag, err := tx.Exec(ctx, `UPDATE checkout_sessions SET customer_enc=NULL
			WHERE tenant_id=$1 AND environment=$2 AND id = ANY($3) AND customer_enc IS NOT NULL`, s.TenantID, s.Environment, b.sessions)
		if err != nil {
			return err
		}
		sum.Sessions += int(tag.RowsAffected())
		// What the customer entered on a payment page.
		if _, err := tx.Exec(ctx, `UPDATE payment_page_orders SET details_enc=NULL
			WHERE tenant_id=$1 AND environment=$2 AND session_id = ANY($3) AND details_enc IS NOT NULL`, s.TenantID, s.Environment, b.sessions); err != nil {
			return err
		}
	}
	n, err := e.Customers.ScrubStoredResponses(ctx, tx, s, b.objects)
	sum.StoredResponses += n
	if err != nil {
		return err
	}
	// Checkout calls (client secret, publishable key) come from the customer's browser: their
	// IP address is the customer's. Merchant server and dashboard calls keep theirs.
	tag, err := tx.Exec(ctx, `UPDATE request_logs SET ip=NULL WHERE tenant_id=$1 AND environment=$2 AND object_id = ANY($3) AND ip IS NOT NULL
		AND user_id IS NULL AND (api_key_id IS NULL OR api_key_id IN (SELECT id FROM api_keys WHERE tenant_id=$1 AND environment=$2 AND kind='publishable'))`,
		s.TenantID, s.Environment, b.objects)
	if err != nil {
		return err
	}
	sum.RequestLogIPs += tag.RowsAffected()
	// A queued receipt by SMS or WhatsApp holds the customer's phone number, and would still reach it.
	m, err := messages.DropQueued(ctx, tx, s, b.objects, erasedMessage)
	sum.Messages += m
	return err
}

// eraseMandates scrubs the customer's mandates: stored responses, and the payload (VPA) of
// finished set-up operations. A set-up still pending keeps its payload: the provider request
// cannot be sent without it.
func (e *Engine) eraseMandates(ctx context.Context, tx db.Tx, s db.Scope, customerID string, sum *ErasureSummary) error {
	rows, err := tx.Query(ctx, `SELECT id FROM mandates WHERE tenant_id=$1 AND environment=$2 AND customer_id=$3`,
		s.TenantID, s.Environment, customerID)
	if err != nil {
		return err
	}
	var mandates []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		mandates = append(mandates, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(mandates) == 0 {
		return err
	}
	// The customer's subscriptions are cancelled by their next run, which is now.
	if _, err := tx.Exec(ctx, `UPDATE subscriptions SET next_run_at=$4 WHERE tenant_id=$1 AND environment=$2 AND customer_id=$3
		AND status NOT IN ('cancelled','completed')`, s.TenantID, s.Environment, customerID, e.now()); err != nil {
		return err
	}
	n, err := e.Customers.ScrubStoredResponses(ctx, tx, s, mandates)
	sum.StoredResponses += n
	if err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `SELECT id, payload_enc FROM operations WHERE tenant_id=$1 AND environment=$2 AND target_id = ANY($3)
		AND kind=$4 AND status IN ($5, $6, $7) AND payload_enc IS NOT NULL FOR UPDATE`,
		s.TenantID, s.Environment, mandates, opMandateCreate, opSucceeded, opFailed, opUnknown)
	if err != nil {
		return err
	}
	type rec struct {
		id  string
		enc []byte
	}
	var ops []rec
	for rows.Next() {
		var r rec
		if err := rows.Scan(&r.id, &r.enc); err != nil {
			rows.Close()
			return err
		}
		ops = append(ops, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var found risk.Identifiers
	for _, op := range ops {
		if b, err := e.Vault.DecryptField(ctx, tx, s, "operations", op.id, "payload_enc", op.enc); err == nil {
			var pl mandatePayload
			if json.Unmarshal(b, &pl) == nil {
				found.Add("", "", pl.VPA)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE operations SET payload_enc=NULL WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
			op.id, s.TenantID, s.Environment); err != nil {
			return err
		}
		sum.Operations++
	}
	if e.Facts != nil {
		m, err := e.Facts.EraseListValues(ctx, tx, s, found)
		sum.BlocklistEntries += m
		return err
	}
	return nil
}
