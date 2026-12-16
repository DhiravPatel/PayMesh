package main

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// A credit's order_id is the account's (or code's) reference cut to fit before the provider's payment
// id. The reference may hold 64 characters of any script; the cut was by bytes, so it could split a
// character, and Postgres refused the invalid text: every credit to such an account failed to record,
// by webhook and by listing alike.
func TestReview45ReceivedOrderIDCutsWholeCharacters(t *testing.T) {
	b := newBatchTest(t)
	// Sandbox payment ids are 32 bytes, so 31 bytes of the reference fit: 15½ two-byte characters.
	ref := strings.Repeat("é", 20)
	va := b.call(201, "POST", "/v1/virtual_accounts", fmt.Sprintf(`{"reference":%q}`, ref))["id"].(string)
	b.call(200, "POST", "/v1/virtual_accounts/"+va+"/test_transfer", `{"amount":1500}`)
	b.inbound()
	pays := b.vaPayments(va)
	if len(pays) != 1 {
		t.Fatalf("%d credits recorded", len(pays))
	}
	qr := b.call(201, "POST", "/v1/qr_codes", fmt.Sprintf(`{"currency":"INR","reference":%q}`, ref))["id"].(string)
	b.call(200, "POST", "/v1/qr_codes/"+qr+"/test_payment", `{"amount":700}`)
	b.inbound()
	qpays := b.qrPayments(qr)
	if len(qpays) != 1 {
		t.Fatalf("%d QR code payments recorded", len(qpays))
	}
	for _, p := range append(pays, qpays...) {
		o := fmt.Sprint(p["order_id"])
		if !utf8.ValidString(o) || len(o) > 64 || !strings.HasPrefix(o, strings.Repeat("é", 15)+"/") {
			t.Fatalf("order_id %q", o)
		}
	}
}

// The API's bank_transfer.mode (and transfer_mode) is NEFT, RTGS, IMPS or UPI: a provider's other mode
// (an intra-bank "FT", say) was copied into the payment as it came, outside the published enum.
func TestReview45UnknownTransferModeLeftOut(t *testing.T) {
	b := newBatchTest(t)
	id := b.call(201, "POST", "/v1/virtual_accounts", `{}`)["id"].(string)
	connID, pid := b.providerVA(id)
	conn, err := b.s.reg.Get(b.ctx, b.sc, connID)
	if err != nil {
		t.Fatal(err)
	}
	for i, mode := range []string{"FT", "imps"} {
		obs := sdk.Observation{Kind: sdk.ObsVirtualAccount, VirtualAccount: &sdk.VAObservation{ProviderVAID: pid, State: sdk.VAActive,
			Payment: &sdk.VAPayment{Amount: sdk.Money{Amount: int64(100 + i), Currency: "INR"}, Mode: mode, PayerAccountLast4: "1234",
				Payment: sdk.PaymentObservation{State: sdk.AttemptSucceeded, ProviderPaymentID: fmt.Sprintf("sbx_pay_mode%d", i),
					AmountCaptured: int64(100 + i)}}}}
		if err := b.s.va.Apply(b.ctx, conn, obs); err != nil {
			t.Fatal(err)
		}
	}
	modes := map[float64]any{}
	for _, p := range b.vaPayments(id) {
		pm := p["payment_method"].(map[string]any)
		d := pm["details"].(map[string]any)
		bt := d["bank_transfer"].(map[string]any)
		if pm["type"] != "bank_transfer" || bt["payer_account_last4"] != "1234" || bt["mode"] != d["transfer_mode"] {
			t.Fatalf("payment %v", p)
		}
		modes[p["amount"].(float64)] = bt["mode"]
	}
	if len(modes) != 2 || modes[100] != nil || modes[101] != "IMPS" {
		t.Fatalf("modes %v", modes)
	}
}
