package payments

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
)

// A customer's payments are erased in batches, each its own transaction, and a second run
// changes nothing (an interrupted erasure is completed by running it again).
func TestEraseCustomerDataInBatches(t *testing.T) {
	h := newHarness(t)
	defer func(n int) { eraseBatch = n }(eraseBatch)
	eraseBatch = 2
	name, email := "Batch Subject", "batch.subject@example.com"
	var cus *customers.Customer
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		var err error
		cus, err = h.e.Customers.Create(h.ctx, tx, h.s, customers.Params{Name: &name, Email: &email})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var pays []string
	for i := range 5 {
		o, err := h.e.Create(h.ctx, h.s, CreateParams{Amount: 100, Currency: "INR", OrderID: "ord-batch-" + string(rune('a'+i)),
			Customer: &CustomerParams{ID: cus.ID}, Method: upi("collect", "batch.subject@okbank"), ClientIP: "203.0.113.5",
			Billing: &Address{Line1: "1 Erasure Road", Country: "IN"}})
		if err != nil {
			t.Fatal(err)
		}
		pays = append(pays, o.ID)
	}
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, _, err := h.e.Customers.Erase(h.ctx, tx, h.s, cus.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sum, err := h.e.EraseCustomerData(h.ctx, h.s, cus.ID)
	if err != nil || sum.Payments != 5 {
		t.Fatalf("erase: %+v %v", sum, err)
	}
	for _, id := range pays {
		if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
			p, err := loadPayment(h.ctx, tx, h.s, id, false)
			if err != nil {
				return err
			}
			d, err := h.e.details(h.ctx, tx, p)
			if err != nil {
				return err
			}
			raw, _ := json.Marshal(d)
			b := string(raw)
			for _, leak := range []string{name, email, "batch.subject@okbank", "203.0.113.5", "Erasure Road"} {
				if strings.Contains(b, leak) {
					t.Errorf("payment %s still holds %q: %s", id, leak, b)
				}
			}
			if d.Customer == nil || d.Customer.ID != cus.ID || d.VPAMasked == "" {
				t.Errorf("payment %s lost what accounting needs: %s", id, b)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if sum, err := h.e.EraseCustomerData(h.ctx, h.s, cus.ID); err != nil || sum != (ErasureSummary{}) {
		t.Fatalf("second erase changed %+v (%v)", sum, err)
	}
}
