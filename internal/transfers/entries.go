package transfers

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Statements. transfer_entries is the ledger of what reached each recipient and what was taken back; the
// database writes it whenever a transfer changes (trigger pm_transfer_entries, migration 0054), so it
// always adds up to the transfers' amounts less amount_reversed. Entries are only added.

// maxTotalsRange bounds the period of GET /v1/transfer_totals, as for analytics.
const maxTotalsRange = 366 * 24 * time.Hour

// Entry is the API representation of one movement of a recipient's money.
type Entry struct {
	ID          string     `json:"id"`
	Object      string     `json:"object"`
	Type        string     `json:"type"` // transfer or reversal
	RecipientID string     `json:"recipient_id"`
	TransferID  string     `json:"transfer_id"`
	PaymentID   string     `json:"payment_id"`
	OrderID     string     `json:"order_id,omitempty"`
	ReversalID  string     `json:"reversal_id,omitempty"` // absent for one made at the provider
	RefundID    string     `json:"refund_id,omitempty"`
	Amount      int64      `json:"amount"` // negative when taken back
	Currency    string     `json:"currency"`
	Description string     `json:"description,omitempty"`
	Livemode    bool       `json:"livemode"`
	CreatedAt   stamp.Time `json:"created_at"`
}

// Total is what moved in a period, for one recipient and currency, or for a currency.
type Total struct {
	ID                 string `json:"id"`
	Object             string `json:"object"`
	RecipientID        string `json:"recipient_id,omitempty"`
	RecipientName      string `json:"recipient_name,omitempty"`
	RecipientReference string `json:"recipient_reference,omitempty"`
	Currency           string `json:"currency"`
	Transferred        int64  `json:"transferred"`
	TransferCount      int64  `json:"transfer_count"`
	Reversed           int64  `json:"reversed"`
	ReversalCount      int64  `json:"reversal_count"`
	Net                int64  `json:"net"`
	Livemode           bool   `json:"livemode"`
}

// entryFilter is the part of a query both endpoints share: whose entries, of which time.
type entryFilter struct {
	where    []string
	args     []any
	from, to time.Time
}

func (f *entryFilter) arg(v any) string {
	f.args = append(f.args, v)
	return "$" + strconv.Itoa(len(f.args))
}

// entryFilterOf reads from, to, recipient_id and currency. from is included and to is not, so periods
// that follow each other never count an entry twice.
func entryFilterOf(r *http.Request, sc db.Scope) (*entryFilter, error) {
	f, q := &entryFilter{}, r.URL.Query()
	f.where = append(f.where, "e.tenant_id = "+f.arg(sc.TenantID), "e.environment = "+f.arg(sc.Environment))
	for _, p := range []struct {
		name, op string
		into     *time.Time
	}{{"from", ">=", &f.from}, {"to", "<", &f.to}} {
		v := q.Get(p.name)
		if v == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339, v)
		if err != nil || at.Year() < 1 || at.Year() > 9999 {
			return nil, apierr.Invalid(p.name, "%s must be an RFC 3339 time", p.name)
		}
		*p.into = at.UTC()
		f.where = append(f.where, "e.created_at "+p.op+" "+f.arg(at.UTC()))
	}
	if !f.from.IsZero() && !f.to.IsZero() && !f.to.After(f.from) {
		return nil, apierr.Invalid("to", "to must be after from")
	}
	if id := q.Get("recipient_id"); id != "" {
		if !ids.Valid(id, ids.TransferRecipient) {
			return nil, apierr.Invalid("recipient_id", "recipient_id must be a trcp_ id")
		}
		f.where = append(f.where, "e.recipient_id = "+f.arg(id))
	}
	if cur := q.Get("currency"); cur != "" {
		if !currencyCode(cur) {
			return nil, apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
		}
		f.where = append(f.where, "e.currency = "+f.arg(cur))
	}
	return f, nil
}

func currencyCode(s string) bool {
	return len(s) == 3 && strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == ""
}

// handleListEntries is GET /v1/transfer_entries: a recipient's statement, line by line, newest first.
func (s *Service) handleListEntries(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	f, err := entryFilterOf(r, sc)
	if err != nil {
		return err
	}
	if id := r.URL.Query().Get("transfer_id"); id != "" {
		if !ids.Valid(id, ids.Transfer) {
			return apierr.Invalid("transfer_id", "transfer_id must be a xfr_ id")
		}
		f.where = append(f.where, "e.transfer_id = "+f.arg(id))
	}
	if pg.StartingAfter != "" && !ids.Valid(pg.StartingAfter, ids.TransferEntry) {
		return apierr.Invalid("starting_after", "starting_after must be a xfe_ id")
	}
	out := []*Entry{}
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		out = out[:0]
		where, args := f.where, f.args
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM transfer_entries WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			n := len(args)
			where = append(where[:len(where):len(where)], fmt.Sprintf("(e.created_at, e.id) < ($%d, $%d)", n+1, n+2))
			args = append(args[:n:n], at, pg.StartingAfter)
		}
		rows, err := tx.Query(ctx, `SELECT e.id, e.type, e.recipient_id, e.transfer_id, e.payment_id, coalesce(e.reversal_id,''),
			coalesce(v.refund_id,''), e.amount, e.currency, coalesce(t.description,''), e.created_at
			FROM transfer_entries e JOIN transfers t ON t.id = e.transfer_id AND t.tenant_id = e.tenant_id
			LEFT JOIN transfer_reversals v ON v.id = e.reversal_id AND v.tenant_id = e.tenant_id
			WHERE `+strings.Join(where, " AND ")+fmt.Sprintf(` ORDER BY e.created_at DESC, e.id DESC LIMIT %d`, pg.Limit+1), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			e := &Entry{Object: "transfer_entry", Livemode: sc.Environment == "live"}
			var at time.Time
			if err := rows.Scan(&e.ID, &e.Type, &e.RecipientID, &e.TransferID, &e.PaymentID, &e.ReversalID, &e.RefundID, &e.Amount, &e.Currency,
				&e.Description, &at); err != nil {
				return err
			}
			e.CreatedAt = stamp.At(at)
			out = append(out, e)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return orderIDs(ctx, tx, sc, out)
	})
	if err != nil {
		return err
	}
	more := len(out) > pg.Limit
	if more {
		out = out[:pg.Limit]
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

// orderIDs fills in the payments' order ids, which a seller knows the sale by. payments is partitioned by
// its creation time: the times in the ids keep the lookup to the months it needs.
func orderIDs(ctx context.Context, tx db.Tx, sc db.Scope, list []*Entry) error {
	if len(list) == 0 {
		return nil
	}
	var pays []string
	from, to := ids.CreatedAround(list[0].PaymentID)
	for _, e := range list {
		pays = append(pays, e.PaymentID)
		lo, hi := ids.CreatedAround(e.PaymentID)
		if lo.Before(from) {
			from = lo
		}
		if hi.After(to) {
			to = hi
		}
	}
	rows, err := tx.Query(ctx, `SELECT id, coalesce(order_id,'') FROM payments WHERE id = ANY($1) AND tenant_id = $2 AND environment = $3
		AND created_at BETWEEN $4 AND $5`, pays, sc.TenantID, sc.Environment, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	orders := map[string]string{}
	for rows.Next() {
		var id, order string
		if err := rows.Scan(&id, &order); err != nil {
			return err
		}
		orders[id] = order
	}
	for _, e := range list {
		e.OrderID = orders[e.PaymentID]
	}
	return rows.Err()
}

// handleTotals is GET /v1/transfer_totals: what each recipient received in a period, or, with
// group_by=currency, what all of them did.
func (s *Service) handleTotals(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopePaymentsRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	f, err := entryFilterOf(r, sc)
	if err != nil {
		return err
	}
	switch {
	case f.from.IsZero():
		return apierr.Invalid("from", "from is required")
	case f.to.IsZero():
		return apierr.Invalid("to", "to is required")
	case f.to.Sub(f.from) > maxTotalsRange:
		return apierr.Invalid("from", "the range covers at most 366 days")
	}
	byRecipient := true
	switch r.URL.Query().Get("group_by") {
	case "", "recipient":
	case "currency":
		byRecipient = false
	default:
		return apierr.Invalid("group_by", "group_by must be recipient or currency")
	}
	if pg.StartingAfter != "" {
		rcp, cur, ok := strings.Cut(pg.StartingAfter, ":")
		if byRecipient {
			if !ok || !ids.Valid(rcp, ids.TransferRecipient) || !currencyCode(cur) {
				return apierr.Invalid("starting_after", "starting_after must be the next_cursor of the previous page")
			}
			f.where = append(f.where, "(e.recipient_id, e.currency) < ("+f.arg(rcp)+", "+f.arg(cur)+")")
		} else {
			if !currencyCode(pg.StartingAfter) {
				return apierr.Invalid("starting_after", "starting_after must be the next_cursor of the previous page")
			}
			f.where = append(f.where, "e.currency < "+f.arg(pg.StartingAfter))
		}
	}
	key, group := "''", "e.currency"
	if byRecipient {
		key, group = "e.recipient_id", "e.recipient_id, e.currency"
	}
	// A reversal can have several entries (migration 0054): it is counted once.
	q := `SELECT x.recipient_id, coalesce(c.name,''), coalesce(c.reference,''), x.currency, x.sent, x.sent_n, x.taken, x.taken_n
		FROM (SELECT ` + key + ` AS recipient_id, e.currency, coalesce(sum(e.amount) FILTER (WHERE e.type = 'transfer'), 0)::bigint AS sent,
			count(*) FILTER (WHERE e.type = 'transfer') AS sent_n, coalesce(-sum(e.amount) FILTER (WHERE e.type = 'reversal'), 0)::bigint AS taken,
			count(DISTINCT coalesce(e.reversal_id, e.id)) FILTER (WHERE e.type = 'reversal') AS taken_n
			FROM transfer_entries e WHERE ` + strings.Join(f.where, " AND ") + ` GROUP BY ` + group + `
			ORDER BY 1 DESC, 2 DESC LIMIT ` + strconv.Itoa(pg.Limit+1) + `) x
		LEFT JOIN transfer_recipients c ON c.id = x.recipient_id AND c.tenant_id = $1 ORDER BY x.recipient_id DESC, x.currency DESC`
	out := []*Total{}
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		out = out[:0]
		rows, err := tx.Query(ctx, q, f.args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			t := &Total{Object: "transfer_total", Livemode: sc.Environment == "live"}
			if err := rows.Scan(&t.RecipientID, &t.RecipientName, &t.RecipientReference, &t.Currency, &t.Transferred, &t.TransferCount,
				&t.Reversed, &t.ReversalCount); err != nil {
				return err
			}
			t.Net, t.ID = t.Transferred-t.Reversed, t.Currency
			if byRecipient {
				t.ID = t.RecipientID + ":" + t.Currency
			}
			out = append(out, t)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	more := len(out) > pg.Limit
	if more {
		out = out[:pg.Limit]
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}
