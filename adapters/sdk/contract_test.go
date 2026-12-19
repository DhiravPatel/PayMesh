package adaptersdk

import (
	"strings"
	"testing"
)

// Contract 2.1 is additive: 2.0 adapters still load (same major, older minor), newer minors and
// other majors do not, and only a 2.1+ adapter that declares Payment.ThreeDS may be sent
// RequestThreeDS (a 2.0 ThreeDS flag had no request field behind it).
func TestContractVersions(t *testing.T) {
	for v, want := range map[string]bool{"2.1": true, "2.0": true, "2": true, "2.2": true, "2.3": true, "2.4": true, "2.5": true, "2.6": true, "2.7": true, "2.8": true, "2.9": true, "2.10": true, "2.11": true, "2.12": true, "2.13": true, "2.14": true, "2.15": true, "2.16": true, "2.17": false, "1.9": false, "3.0": false,
		"": false, "x": false, "2.x": false, "-2.0": false} {
		if got := ContractCompatible(v); got != want {
			t.Errorf("ContractCompatible(%q) = %v, want %v", v, got, want)
		}
	}
	caps := Capabilities{Payment: PaymentCaps{ThreeDS: true}}
	for v, want := range map[string]bool{"2.2": true, "2.1": true, "2.0": false, "": false, "3.1": false} {
		if got := CanRequestThreeDS(AdapterInfo{ContractVersion: v}, caps); got != want {
			t.Errorf("CanRequestThreeDS(contract %q) = %v, want %v", v, got, want)
		}
	}
	if CanRequestThreeDS(AdapterInfo{ContractVersion: ContractVersion}, Capabilities{}) {
		t.Error("CanRequestThreeDS without Payment.ThreeDS")
	}
}

// A bank transfer's payer (name and full account number) never reaches a log; the account the
// merchant gives out is redacted too, which costs nothing.
func TestRedactPayerBankAccount(t *testing.T) {
	out := RedactJSON([]byte(`{"payload":{"bank_transfer":{"entity":{"mode":"NEFT","payer_bank_account":{"name":"Asha Rao","account_number":"765432123456789","ifsc":"HDFC0001234"}}},
		"virtual_account":{"entity":{"receivers":[{"account_number":"1112220061746877"}]}}}}`))
	for _, leak := range []string{"Asha", "765432123456789", "1112220061746877"} {
		if strings.Contains(out, leak) {
			t.Fatalf("%q in %s", leak, out)
		}
	}
	if !strings.Contains(out, "NEFT") {
		t.Fatalf("too much redacted: %s", out)
	}
}
