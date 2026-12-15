package adaptersdk

import "testing"

// Contract 2.1 is additive: 2.0 adapters still load (same major, older minor), newer minors and
// other majors do not, and only a 2.1+ adapter that declares Payment.ThreeDS may be sent
// RequestThreeDS (a 2.0 ThreeDS flag had no request field behind it).
func TestContractVersions(t *testing.T) {
	for v, want := range map[string]bool{"2.1": true, "2.0": true, "2": true, "2.2": true, "2.3": true, "2.4": true, "2.5": true, "2.6": true, "2.7": true, "2.8": true, "2.9": true, "2.10": true, "2.11": true, "2.12": false, "1.9": false, "3.0": false,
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
