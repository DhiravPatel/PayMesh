package checkout

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
)

// Split plans of payment pages. The page's plan splits its orders by percent; an item may have a plan of its
// own, which splits its part of an order in place of the page's. An order has one payment and so one plan:
// orderPlan adds the parts up.

// maxPageSplits bounds the different transfers one order can make: what the plan of a payment holds.
const maxPageSplits = 10

// planKey tells which planned transfers of an order become one: the same recipient on the same terms.
type planKey struct {
	recipient, description string
	onHold                 bool
	holdDays               int
}

func keyOfPlan(it payments.PlanItem) planKey {
	return planKey{it.RecipientID, it.Description, it.OnHold, it.HoldDays}
}

// itemsSplit reports whether an item has a plan of its own.
func itemsSplit(items []*PageItem) bool {
	return slices.ContainsFunc(items, func(it *PageItem) bool { return len(it.Transfers) > 0 })
}

// splitsChanged reports whether replacing a page's items by now changes how any of them is split: a plan set,
// changed or ended, or an item with one removed.
func splitsChanged(was, now []*PageItem) bool {
	plans := map[string][]payments.PlanItem{}
	for _, it := range was {
		if len(it.Transfers) > 0 {
			plans[it.ID] = it.Transfers
		}
	}
	for _, it := range now {
		if !slices.Equal(it.Transfers, plans[it.ID]) {
			return true
		}
		delete(plans, it.ID)
	}
	return len(plans) > 0
}

// splitState is the plans of a page and its items, to see whether they changed meanwhile.
func splitState(page []payments.PlanItem, items []*PageItem) string {
	own := map[string][]payments.PlanItem{}
	for _, it := range items {
		if len(it.Transfers) > 0 {
			own[it.ID] = it.Transfers
		}
	}
	return string(mustJSON([]any{page, own}))
}

// keepPlans gives the items of an update that do not say how they are split the plans they have.
func keepPlans(was, now []*PageItem) {
	for _, it := range now {
		if at := slices.IndexFunc(was, func(o *PageItem) bool { return o.ID == it.ID }); it.keepPlan && it.ID != "" && at >= 0 {
			it.Transfers = was[at].Transfers
		}
	}
}

// checkPageSplit checks the plans of a page and its items, alone and together: every order is paid at one
// connection. The totals of orders vary, so they are by percent only. A plan that was (nil for a new page)
// has already is only checked together with the others: a recipient or connection disabled since must not
// stop another change, least of all one that ends a split.
func (s *Service) checkPageSplit(ctx context.Context, sc db.Scope, page []payments.PlanItem, items []*PageItem, was *PageObject, currency string) error {
	if len(page) == 0 && !itemsSplit(items) {
		return nil
	}
	if s.engine.Plans == nil {
		return apierr.Invalid("transfers", "this server does not make transfers")
	}
	had := map[string][]payments.PlanItem{} // by item; the page's under ""
	if was != nil {
		had[""] = was.Transfers
		for _, it := range was.Items {
			had[it.ID] = it.Transfers
		}
	}
	checked := map[string]bool{} // items often share one plan
	var together []payments.PlanItem
	seen := map[planKey]bool{}
	one := func(prefix, id string, plan []payments.PlanItem) error {
		k := string(mustJSON(plan))
		if len(plan) > 0 && !checked[k] && !slices.Equal(plan, had[id]) {
			if _, err := s.engine.Plans.CheckPlan(ctx, sc, plan, payments.PlanCheck{Currency: currency, PercentOnly: true}); err != nil {
				if ae, ok := apierr.As(err); ok && ae.Param != "" {
					ae.Param = prefix + ae.Param
				}
				return err
			}
			checked[k] = true
		}
		for _, it := range plan {
			if k := keyOfPlan(it); !seen[k] {
				seen[k] = true
				it.Percent, it.Amount = 0, 1
				together = append(together, it)
			}
		}
		return nil
	}
	if err := one("", "", page); err != nil {
		return err
	}
	for i, it := range items {
		id := it.ID
		if id == "" {
			id = "new"
		}
		if err := one(fmt.Sprintf("items[%d].", i), id, it.Transfers); err != nil {
			return err
		}
	}
	if len(checked) == 0 {
		return nil // plans were only ended
	}
	if len(together) > maxPageSplits {
		return apierr.Invalid("items", "the page and its items name %d different transfers; an order can make at most %d", len(together), maxPageSplits)
	}
	// As an order of everything would be: by amounts, which only the connection limits here.
	if _, err := s.engine.Plans.CheckPlan(ctx, sc, together, payments.PlanCheck{Currency: currency, InUse: true}); err != nil {
		if ae, ok := apierr.As(err); ok && ae.Param != "" {
			ae.Param = "items"
		}
		return err
	}
	return nil
}

// netAmounts is what is paid for each line once off is taken from their total, each by its part. They add up
// to total - off.
func netAmounts(lines []OrderLine, total, off int64) []int64 {
	out := make([]int64, len(lines))
	var sum, taken int64
	for i, l := range lines {
		sum += l.Amount
		upTo := int64(0)
		if off > 0 && total > 0 { // the product overflows for the largest totals
			n := new(big.Int).Mul(big.NewInt(sum), big.NewInt(off))
			upTo = n.Div(n, big.NewInt(total)).Int64()
		}
		out[i] = l.Amount - (upTo - taken)
		taken = upTo
	}
	return out
}

// orderPlan is the split plan of an order's payment. Where no item has a plan it is the page's, by percent.
// Otherwise it is amounts: each item's plan of what is paid for the item, and the page's of the rest.
func (p *payPage) orderPlan(lines []OrderLine, total, off int64) []payments.PlanItem {
	if !itemsSplit(p.Items) {
		return p.TransferPlan
	}
	own := map[string][]payments.PlanItem{}
	for _, it := range p.Items {
		own[it.ID] = it.Transfers
	}
	var out []payments.PlanItem
	at := map[planKey]int{}
	add := func(plan []payments.PlanItem, paid int64) {
		for _, it := range plan {
			amount := it.Of(paid)
			if amount <= 0 {
				continue
			}
			k := keyOfPlan(it)
			if i, ok := at[k]; ok {
				out[i].Amount += amount
				continue
			}
			at[k] = len(out)
			it.Percent, it.Amount = 0, amount
			out = append(out, it)
		}
	}
	var rest int64
	for i, net := range netAmounts(lines, total, off) {
		if plan := own[lines[i].ItemID]; len(plan) > 0 {
			add(plan, net)
		} else {
			rest += net
		}
	}
	add(p.TransferPlan, rest)
	return out
}

// itemSplits lists the items with a plan of their own, for the audit log.
func itemSplits(items []*PageItem) []map[string]any {
	out := []map[string]any{}
	for _, it := range items {
		if len(it.Transfers) > 0 {
			out = append(out, map[string]any{"item_id": it.ID, "name": it.Name, "transfers": it.Transfers})
		}
	}
	return out
}

func readPlan(raw []byte, into *[]payments.PlanItem) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, into)
}

// errSplitItems: the caller may change a page, but not where its money goes.
func errSplitItems(scope string) error {
	return apierr.New("permission_denied",
		"this changes how items of the page are split, which needs the %s scope; send the items that have transfers with them unchanged", scope)
}
