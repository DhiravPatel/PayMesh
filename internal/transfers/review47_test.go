package transfers

import (
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/payments"
)

// A percent of the largest amounts overflowed (amount * 10000 > 2^63): the share came out negative and the
// plan was marked done without making the transfer.
func TestReview47ShareOfTheLargestAmounts(t *testing.T) {
	for _, c := range []struct{ amount, percent, want int64 }{
		{sdk.MaxAmount, 10000, sdk.MaxAmount},
		{sdk.MaxAmount, 3333, sdk.MaxAmount / 10000 * 3333},
		{100001, 3333, 33330},
		{1, 9999, 0},
		{999_999_999_999_999, 1, 99_999_999_999},
	} {
		if got := payments.ShareOf(c.amount, c.percent); got != c.want {
			t.Fatalf("%d bps of %d: %d, want %d", c.percent, c.amount, got, c.want)
		}
		if b := c.amount * c.percent; b >= 0 && b/c.percent == c.amount && b/10000 != c.want {
			t.Fatalf("%d bps of %d: the exact share is %d", c.percent, c.amount, b/10000)
		}
	}
}
