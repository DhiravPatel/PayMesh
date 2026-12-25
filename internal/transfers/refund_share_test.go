package transfers

import (
	"math/big"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Each refund rounded its share down on its own, so many small partial refunds with reverse_transfers
// left up to a minor unit per transfer per refund with the recipient. The shares now add up to
// floor(transfer * total refunded / captured), never more than the transfer.
func TestRefundSharesDoNotAccumulateRounding(t *testing.T) {
	exact := func(transfer, refunded, captured int64) int64 {
		v := new(big.Int).Mul(big.NewInt(transfer), big.NewInt(refunded))
		return v.Quo(v, big.NewInt(captured)).Int64()
	}
	for _, c := range []struct {
		transfer, captured int64
		refunds            []int64
	}{
		{333, 1000, []int64{1, 1, 1, 1, 1, 1, 1, 1, 1, 1}},          // each alone: floor(0.333) = 0
		{999, 1000, []int64{3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3}}, // each alone: 2, together: 38
		{7001, 10007, []int64{13, 1000, 7, 2999, 1, 5986}},          // refunded in full
		{1, 3, []int64{1, 1, 1}},
		{sdk.MaxAmount, sdk.MaxAmount, []int64{1, sdk.MaxAmount / 2, sdk.MaxAmount/2 - 1}},
		{500, 1000, []int64{400, 400, 400}}, // more than captured: capped at the transfer
	} {
		var before, total int64
		for i, r := range c.refunds {
			share := shareOfRefund(c.transfer, before, r, c.captured)
			if share < 0 {
				t.Fatalf("%+v refund %d: negative share %d", c, i, share)
			}
			before += r
			total += share
			if want := exact(c.transfer, min(before, c.captured), c.captured); total != want {
				t.Fatalf("%+v after refund %d: reversed %d in all, want floor(transfer * %d / captured) = %d", c, i, total, before, want)
			}
		}
		if total > c.transfer {
			t.Fatalf("%+v: reversed %d, more than the transfer", c, total)
		}
	}
	if shareOfRefund(100, 0, 10, 0) != 0 || shareOfRefund(100, 50, 0, 100) != 0 || shareOfRefund(100, 100, 10, 100) != 0 {
		t.Fatal("degenerate inputs must take nothing back")
	}
}
