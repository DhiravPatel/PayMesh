package payments

import (
	"testing"

	"github.com/paymesh/paymesh/internal/db"
)

func TestSearchFindsEveryReference(t *testing.T) {
	h := newHarness(t)
	h.addConn(1, nil)
	o, other := h.create(5000, card()), h.create(6000, card())
	h.sql(`UPDATE payment_attempts SET utr='UTR1', rrn='RRN1', arn='ARN1', provider_order_id='ORD1' WHERE payment_id=$1`, o.ID)
	var att, ref, ppid string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT id, provider_reference, provider_payment_id FROM payment_attempts WHERE payment_id=$1`, o.ID).Scan(&att, &ref, &ppid)
	}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{o.ID, o.OrderID, att, ref, ppid, "UTR1", "RRN1", "ARN1", "ORD1", " UTR1 "} {
		list, _, err := h.e.List(h.ctx, h.s, Filter{Query: q})
		if err != nil || len(list) != 1 || list[0].ID != o.ID {
			t.Errorf("search %q: %d results, %v", q, len(list), err)
		}
	}
	if list, _, err := h.e.List(h.ctx, h.s, Filter{Query: "UTR2"}); err != nil || list == nil || len(list) != 0 {
		t.Errorf("no match: %v %v, want an empty list", list, err)
	}
	// Another account finds nothing, and other filters still apply.
	foreign := h.s
	foreign.TenantID = "ten_other"
	if list, _, err := h.e.List(h.ctx, foreign, Filter{Query: "UTR1"}); err != nil || len(list) != 0 {
		t.Errorf("another account: %v %v", list, err)
	}
	if list, _, err := h.e.List(h.ctx, h.s, Filter{Query: other.ID, Status: []string{"expired"}}); err != nil || len(list) != 0 {
		t.Errorf("with a status filter: %v %v", list, err)
	}
}
