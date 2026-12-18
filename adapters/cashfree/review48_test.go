package cashfree

import (
	"bytes"
	"context"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// The same split asked again with its transfers in another order sent the same idempotency key with
// another body: a provider that checks the body under a key refuses the repeat (or, keyed by body, splits
// again). The body follows the ids' order, as the key does.
func TestReview48SplitAskedAgainIsTheSameRequest(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/easy-split/orders/"+splitOrder+"/split", testkit.JSON(200, map[string]any{"status": "OK"}))
	a, conn := New(), newConn(ps, nil)
	req := sdk.CreateTransfersRequest{Payment: sdk.PaymentRef{ProviderReference: splitOrder},
		Transfers: []sdk.TransferSpec{{TransferID: "xfr_B", Account: "vendor_b", Amount: sdk.Money{Amount: 60050, Currency: "INR"}},
			{TransferID: "xfr_A", Account: "vendor_a", Amount: sdk.Money{Amount: 10000, Currency: "INR"}}}}
	for range 2 {
		got, err := a.CreateTransfers(context.Background(), conn, req)
		if err != nil || len(got) != 2 || got[0].TransferID != req.Transfers[0].TransferID || got[0].Amount != req.Transfers[0].Amount {
			t.Fatalf("got %+v err=%v", got, err)
		}
		req.Transfers[0], req.Transfers[1] = req.Transfers[1], req.Transfers[0]
	}
	first, second := ps.Calls()[0], ps.Calls()[1]
	if first.Header.Get("x-idempotency-key") != second.Header.Get("x-idempotency-key") || !bytes.Equal(first.Body, second.Body) {
		t.Fatalf("asked again with another request:\n%s\n%s", first.Body, second.Body)
	}
}

// A vendor id with a ':' made a split id that could not be read back: every reversal of the transfer was
// refused (definitive) though the money had moved.
func TestReview48SplitIDWithAColonInTheVendor(t *testing.T) {
	order, vendor, xfr, ok := parseSplitID(splitID(splitOrder, "mkt:seller:7", "xfr_A"))
	if !ok || order != splitOrder || vendor != "mkt:seller:7" || xfr != "xfr_A" {
		t.Fatalf("%q %q %q %v", order, vendor, xfr, ok)
	}
	for _, bad := range []string{"split:", "split:o:x", "split::v:x", "split:o::x", "split:o:v:", "o:v:x"} {
		if _, _, _, ok := parseSplitID(bad); ok {
			t.Fatalf("%q read as a split id", bad)
		}
	}
}
