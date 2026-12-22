package batches

import (
	"fmt"
	"testing"
)

// Refunds of one payment, or of one order, stay in row order in one group; links are independent.
func TestGroupRows(t *testing.T) {
	row := func(n int, input string) pendingRow {
		return pendingRow{ID: fmt.Sprintf("brw_%d", n), Number: n, Input: []byte(input)}
	}
	rows := []pendingRow{
		row(1, `{"payment_id":"pay_a","amount":100}`),
		row(2, `{"order_id":"ord_1"}`),
		row(3, `{"payment_id":"pay_b"}`),
		row(4, `{"payment_id":"pay_a","amount":200}`),
		row(5, `{"order_id":"ord_1","amount":5}`),
		row(6, `not json`),
	}
	var got []string
	for _, g := range groupRows(TypeRefunds, rows) {
		s := ""
		for _, r := range g {
			s += fmt.Sprint(r.Number)
		}
		got = append(got, s)
	}
	if fmt.Sprint(got) != "[14 25 3 6]" {
		t.Fatalf("refund groups %v", got)
	}
	if n := len(groupRows(TypeLinks, rows)); n != 6 {
		t.Fatalf("links in %d groups, want 6", n)
	}
}
