package customers

import (
	"strings"
	"testing"
)

func TestScrubPersonalData(t *testing.T) {
	in := `{"id":"cus_1","object":"customer","name":"Asha Rao","email":"asha@example.com","phone":"+919876543210","reference":"crm-1",
		"metadata":{"crm":"x"},"anonymised":false,"livemode":false,"amount":12345678901234567890,
		"nested":[{"customer":{"id":"cus_1","name":"Asha Rao","email":"asha@example.com"},"billing_address":{"line1":"1 Main St"},"ip":"198.51.100.7"}]}`
	out, changed := ScrubPersonalData([]byte(in))
	if !changed {
		t.Fatal("expected a change")
	}
	for _, leak := range []string{"Asha", "asha@", "9876543210", "crm-1", `"crm"`, "Main St", "198.51.100.7"} {
		if strings.Contains(string(out), leak) {
			t.Errorf("scrubbed document still holds %q: %s", leak, out)
		}
	}
	for _, kept := range []string{`"id":"cus_1"`, `"anonymised":true`, `"livemode":false`, `12345678901234567890`} {
		if !strings.Contains(string(out), kept) {
			t.Errorf("scrubbed document lost %s: %s", kept, out)
		}
	}
	if again, changed := ScrubPersonalData(out); changed || string(again) != string(out) {
		t.Errorf("scrubbing is not idempotent: %s", again)
	}
	pay := `{"id":"pay_1","object":"payment","amount":100,"customer_id":"cus_1","payment_method":{"type":"upi","payer_vpa_masked":"as****@okbank"}}`
	if _, changed := ScrubPersonalData([]byte(pay)); changed {
		t.Error("a payment without personal data must be left as stored")
	}
}
