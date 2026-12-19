package checkout

import (
	"slices"
	"testing"

	"github.com/paymesh/paymesh/internal/payments"
)

// What is paid for the lines of a discounted order adds up to the payment, whatever is rounded, and the
// largest totals do not overflow.
func TestNetAmounts(t *testing.T) {
	big := int64(100 * 1_000_000_000_000_000)
	for _, c := range []struct {
		amounts []int64
		off     int64
		want    []int64
	}{
		{[]int64{100, 200}, 0, []int64{100, 200}},
		{[]int64{10000, 30000}, 10000, []int64{7500, 22500}},
		{[]int64{100, 100, 100}, 100, []int64{67, 67, 66}},
		{[]int64{1, 1, 1}, 2, []int64{1, 0, 0}},
		{[]int64{big, big, big}, big, nil},
		{[]int64{0, 5}, 4, []int64{0, 1}},
	} {
		var lines []OrderLine
		var total int64
		for _, a := range c.amounts {
			lines, total = append(lines, OrderLine{Amount: a}), total+a
		}
		got := netAmounts(lines, total, c.off)
		var sum int64
		for i, n := range got {
			if n < 0 || n > c.amounts[i] {
				t.Errorf("%v less %d: %v", c.amounts, c.off, got)
			}
			sum += n
		}
		if sum != total-c.off || c.want != nil && !slices.Equal(got, c.want) {
			t.Errorf("%v less %d: %v, want %v", c.amounts, c.off, got, c.want)
		}
	}
}

// An order's plan adds up the items' own plans and the page's of the rest: one transfer for a recipient on
// the same terms, none of nothing, never more than is paid.
func TestOrderPlan(t *testing.T) {
	pct := func(r string, p float64) payments.PlanItem { return payments.PlanItem{RecipientID: r, Percent: p} }
	held := payments.PlanItem{RecipientID: "a", Percent: 10, OnHold: true, HoldDays: 7}
	p := &payPage{TransferPlan: []payments.PlanItem{pct("a", 10)}, Items: []*PageItem{
		{ID: "own", Transfers: []payments.PlanItem{pct("a", 50), pct("b", 50), held}}, {ID: "x"}, {ID: "y"}, {ID: "c", Transfers: []payments.PlanItem{pct("c", 100)}}}}
	line := func(id string, n int64) OrderLine { return OrderLine{ItemID: id, Amount: n} }
	amount := func(r string, n int64) payments.PlanItem { return payments.PlanItem{RecipientID: r, Amount: n} }
	heldFor := held
	heldFor.Percent, heldFor.Amount = 0, 10
	for name, c := range map[string]struct {
		lines []OrderLine
		off   int64
		want  []payments.PlanItem
	}{
		// 55 and 55 of the page's part: rounded down together, not each.
		"together":   {[]OrderLine{line("own", 101), line("x", 55), line("y", 55)}, 0, []payments.PlanItem{amount("a", 50+11), amount("b", 50), heldFor}},
		"only page":  {[]OrderLine{line("x", 1000)}, 0, []payments.PlanItem{amount("a", 100)}},
		"only own":   {[]OrderLine{line("c", 1000)}, 0, []payments.PlanItem{amount("c", 1000)}},
		"discounted": {[]OrderLine{line("x", 3000), line("c", 1000)}, 1000, []payments.PlanItem{amount("c", 750), amount("a", 225)}},
		"too little": {[]OrderLine{line("x", 9)}, 0, nil},
	} {
		var total int64
		for _, l := range c.lines {
			total += l.Amount
		}
		got := p.orderPlan(c.lines, total, c.off)
		byRecipient := func(a, b payments.PlanItem) int {
			if a.RecipientID+a.Description < b.RecipientID+b.Description {
				return -1
			}
			return 1
		}
		want := slices.Clone(c.want)
		slices.SortStableFunc(got, byRecipient)
		slices.SortStableFunc(want, byRecipient)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	// Without plans of items the page's stays by percent.
	plain := &payPage{TransferPlan: p.TransferPlan, Items: []*PageItem{{ID: "x"}}}
	if got := plain.orderPlan([]OrderLine{line("x", 9)}, 9, 0); !slices.Equal(got, p.TransferPlan) {
		t.Errorf("page plan %v", got)
	}
}

func TestSplitsChanged(t *testing.T) {
	plan := []payments.PlanItem{{RecipientID: "a", Percent: 10}}
	other := []payments.PlanItem{{RecipientID: "a", Percent: 11}}
	was := []*PageItem{{ID: "1", Transfers: plan}, {ID: "2"}}
	for name, c := range map[string]struct {
		now  []*PageItem
		want bool
	}{
		"same":         {[]*PageItem{{ID: "2"}, {ID: "1", Transfers: slices.Clone(plan)}}, false},
		"plain gone":   {[]*PageItem{{ID: "1", Transfers: plan}}, false},
		"plain new":    {[]*PageItem{{ID: "1", Transfers: plan}, {ID: ""}}, false},
		"ended":        {[]*PageItem{{ID: "1"}, {ID: "2"}}, true},
		"changed":      {[]*PageItem{{ID: "1", Transfers: other}, {ID: "2"}}, true},
		"set":          {[]*PageItem{{ID: "1", Transfers: plan}, {ID: "2", Transfers: plan}}, true},
		"new with one": {[]*PageItem{{ID: "1", Transfers: plan}, {Transfers: plan}}, true},
		"removed":      {[]*PageItem{{ID: "2"}}, true},
	} {
		if got := splitsChanged(was, c.now); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
