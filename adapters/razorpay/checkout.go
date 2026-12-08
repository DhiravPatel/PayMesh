package razorpay

import (
	"strings"
	"time"
	"unicode"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// checkoutOptions builds the options of Razorpay Standard Checkout (`new Razorpay(options)`)
// [Verified 2026-12-08: https://razorpay.com/docs/payments/payment-gateway/web-integration/standard/integration-steps].
//
// The result is stored and returned by the API as next_action, so it holds no customer data
// (`prefill`): Checkout asks for the contact itself. `callback_url` is left out on purpose:
// Razorpay POSTs to it and then skips the page's own handler.
func checkoutOptions(conn sdk.Connection, keyID string, o order, notes map[string]string, m sdk.PaymentMethod, description string, expiresAt time.Time) map[string]any {
	opts := map[string]any{
		"key":      keyID, // public key id; never the secret (REQ-NA-001)
		"order_id": o.ID,
		"amount":   o.Amount,
		"currency": o.Currency,
		"notes":    notes,
		// One attempt is one Razorpay payment: PayMesh offers the retry (and may route it
		// elsewhere). A retry inside the modal could pay an attempt PayMesh already closed.
		"retry": map[string]any{"enabled": false},
	}
	if name := conn.Setting("checkout_name", ""); name != "" {
		opts["name"] = name
	}
	// "Should start with an alphanumeric character."
	if d := strings.TrimLeftFunc(description, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }); d != "" {
		opts["description"] = truncate(d, 255)
	}
	if !expiresAt.IsZero() {
		if secs := int64(expiresAt.Sub(conn.Now()) / time.Second); secs > 0 {
			opts["timeout"] = secs
		}
	}
	if c := displayConfig(m); c != nil {
		opts["config"] = c
	}
	return opts
}

// displayConfig limits Checkout to the method the payment was routed for [Verified 2026-12-08:
// .../web-integration/standard/configure-payment-methods/sample-code]. The `method` option is
// no substitute: it needs the customer's contact and e-mail prefilled.
//
// A chosen bank, wallet or EMI issuer is listed first and the whole method after it: when the
// account does not offer that bank, the customer can still pay.
func displayConfig(m sdk.PaymentMethod) map[string]any {
	var name string
	whole, first := map[string]any{}, map[string]any(nil)
	switch m.Type {
	case sdk.MethodUPI:
		name, whole["method"] = "Pay by UPI", "upi"
	case sdk.MethodCard:
		name, whole["method"] = "Pay by card", "card"
	case sdk.MethodNetbanking:
		name, whole["method"] = "Pay by netbanking", "netbanking"
		if m.Netbanking != nil {
			if code := netbankingCode(m.Netbanking.BankCode); code != "" {
				first = map[string]any{"method": "netbanking", "banks": []string{code}}
			}
		}
	case sdk.MethodWallet:
		name, whole["method"] = "Pay by wallet", "wallet"
		if m.Wallet != nil && checkoutWallets[strings.ToLower(m.Wallet.Provider)] {
			first = map[string]any{"method": "wallet", "wallets": []string{strings.ToLower(m.Wallet.Provider)}}
		}
	case sdk.MethodEMI:
		name, whole["method"] = "Pay by EMI", "emi"
		if m.Flow() == "cardless" {
			whole["method"] = "cardless_emi"
			if m.EMI != nil && cardlessEMIProviders[strings.ToLower(m.EMI.BankCode)] {
				first = map[string]any{"method": "cardless_emi", "providers": []string{strings.ToLower(m.EMI.BankCode)}}
			}
		} else if m.EMI != nil && cardEMIIssuers[strings.ToUpper(m.EMI.BankCode)] {
			first = map[string]any{"method": "emi", "issuers": []string{strings.ToUpper(m.EMI.BankCode)}}
		}
	case sdk.MethodPaylater:
		name, whole["method"] = "Pay later", "paylater"
	default:
		return nil
	}
	instruments := []map[string]any{whole}
	if first != nil {
		instruments = []map[string]any{first, whole}
	}
	return map[string]any{"display": map[string]any{
		"blocks":      map[string]any{"paymesh": map[string]any{"name": name, "instruments": instruments}},
		"sequence":    []string{"block.paymesh"},
		"preferences": map[string]any{"show_default_blocks": false},
	}}
}

// The codes below are the ones on .../configure-payment-methods/supported-methods
// [Verified 2026-12-08]. A code that is not listed is not sent.

var netbankingBanks = set("AUBL ABPB AIRP UTIB BDBL BBKM BKID MAHB BACB CNRB CSBK CBIN CIUB COSB DCBL DEUT DBSS DLXB " +
	"ESAF ESFB FDRL HDFC ICIC IBKL IDFB IDIB IOBA INDB JAKA JSBP KCCB KJSB KARB KVBL KKBK MSNU NKGS NESF PSIB RATN " +
	"SRCB SVCB SIBL SCBL SBIN SURY TMBL TNSC TBSB TJSB UCBA UBIN VARA YESB ZCBL")

// Banks whose retail netbanking has its own Razorpay code.
var netbankingRetail = map[string]string{"BARB": "BARB_R", "PUNB": "PUNB_R", "LAVB": "LAVB_R"}

var (
	cardEMIIssuers       = set("AMEX BARB CITI FDRL HDFC HSBC ICIC INDB KKBK RATN SBIN SCBL UTIB YESB")
	cardlessEMIProviders = set("icic idfb hdfc kkbk walnut369 earlysalary zestmoney")
	checkoutWallets      = set("phonepe mobikwik payzapp olamoney airtelmoney amazonpay jiomoney paypal")
)

func set(s string) map[string]bool {
	m := map[string]bool{}
	for _, f := range strings.Fields(s) {
		m[f] = true
	}
	return m
}

// netbankingCode maps a PayMesh bank code (IFSC prefix) to Razorpay's, or "".
func netbankingCode(code string) string {
	code = strings.ToUpper(code)
	if c, ok := netbankingRetail[code]; ok {
		return c
	}
	if netbankingBanks[code] {
		return code
	}
	return ""
}
