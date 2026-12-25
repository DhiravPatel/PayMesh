package checkout

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
)

// RestockLine puts quantity of an order's item back into the item's stock.
type RestockLine struct {
	ItemID   string `json:"item_id"`
	Quantity int    `json:"quantity"`
}

// RestockParams is the body of POST /v1/payment_page_orders/{id}/restock. Without lines, everything
// of the order that is not back in stock yet goes back.
type RestockParams struct {
	Lines []RestockLine `json:"lines"`
}

// RestockOrder puts items of a paid order back into stock, for example after a refund or a
// cancellation: their `sold` goes down, so they can be sold again, and the order's lines count what
// went back (`restocked`), so nothing goes back twice. The order and its payment do not change.
func (s *Service) RestockOrder(ctx context.Context, sc db.Scope, id string, p RestockParams, actor *audit.Event) (*OrderObject, error) {
	if len(p.Lines) > maxPageItems {
		return nil, apierr.Invalid("lines", "lines can have at most %d entries", maxPageItems)
	}
	seen := map[string]bool{}
	for i, l := range p.Lines {
		at := func(f string) string { return "lines[" + strconv.Itoa(i) + "]." + f }
		if !ids.Valid(l.ItemID, ids.PaymentPageItem) {
			return nil, apierr.Invalid(at("item_id"), "item_id must be a ppi_ id")
		}
		if seen[l.ItemID] {
			return nil, apierr.Invalid(at("item_id"), "item %s is listed twice", l.ItemID)
		}
		seen[l.ItemID] = true
		if l.Quantity < 1 {
			return nil, apierr.Invalid(at("quantity"), "quantity must be at least 1")
		}
	}
	var out *OrderObject
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		// The order first, so that two restocks of it wait for each other; then the items in id order, as
		// a payment locks them (countPageOrder).
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM payment_page_orders WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR NO KEY UPDATE`,
			id, sc.TenantID, sc.Environment).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.Missing("payment_page_order", id)
		}
		if err != nil {
			return err
		}
		if status != OrderPaid {
			return apierr.Transition("order %s is not paid: an open order holds no stock once its payment fails", id)
		}
		list, err := loadOrders(ctx, tx, sc, `o.id = $3`, id)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return apierr.Missing("payment_page_order", id)
		}
		left := map[string]int{}
		for _, l := range list[0].lines {
			left[l.ItemID] = l.Quantity - l.Restocked
		}
		back := map[string]int{}
		if len(p.Lines) == 0 {
			for item, n := range left {
				if n > 0 {
					back[item] = n
				}
			}
			if len(back) == 0 {
				return apierr.Transition("every item of order %s is back in stock already", id)
			}
		}
		for i, l := range p.Lines {
			n, ok := left[l.ItemID]
			switch {
			case !ok:
				return apierr.Invalid("lines["+strconv.Itoa(i)+"].item_id", "order %s has no item %s", id, l.ItemID)
			case l.Quantity > n:
				return apierr.Invalid("lines["+strconv.Itoa(i)+"].quantity", "only %d of item %s can go back into stock", n, l.ItemID)
			}
			back[l.ItemID] = l.Quantity
		}
		items := slices.Sorted(maps.Keys(back))
		if _, err := tx.Exec(ctx, `SELECT 1 FROM payment_page_items WHERE tenant_id = $1 AND environment = $2 AND id = ANY($3)
			ORDER BY id FOR NO KEY UPDATE`, sc.TenantID, sc.Environment, items); err != nil {
			return err
		}
		var lines []map[string]any
		for _, item := range slices.Sorted(maps.Keys(back)) {
			n := back[item]
			if _, err := tx.Exec(ctx, `UPDATE payment_page_items SET sold = greatest(sold - $4, 0) WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				item, sc.TenantID, sc.Environment, n); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE payment_page_order_lines SET restocked = restocked + $4 WHERE order_id = $1 AND tenant_id = $2
				AND environment = $3 AND item_id = $5`, id, sc.TenantID, sc.Environment, n, item); err != nil {
				return err
			}
			lines = append(lines, map[string]any{"item_id": item, "quantity": n})
		}
		if actor != nil {
			e := *actor
			e.Action, e.ObjectType, e.ObjectID, e.Details = "payment_page_order.restock", "payment_page_order", id, map[string]any{"lines": lines}
			if _, err := audit.Write(ctx, tx, e); err != nil {
				return err
			}
		}
		if list, err = loadOrders(ctx, tx, sc, `o.id = $3`, id); err != nil {
			return err
		}
		list[0].enc = nil // the answer carries no customer: read the order for that
		out, err = s.renderOrder(ctx, tx, list[0], false)
		return err
	})
	return out, err
}

func (s *Service) handleRestockOrder(w http.ResponseWriter, r *http.Request) error {
	if err := requirePageWrite(r); err != nil {
		return err
	}
	id, err := idParam(r, "id", ids.PaymentPageOrder, "payment_page_order")
	if err != nil {
		return err
	}
	var p RestockParams
	if err := httpx.Decode(w, r, &p); err != nil {
		return err
	}
	o, err := s.RestockOrder(r.Context(), httpx.Scope(r), id, p, actorOf(r))
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}
