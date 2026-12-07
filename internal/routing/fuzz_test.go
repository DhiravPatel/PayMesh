package routing

import (
	"bytes"
	"slices"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// FuzzPolicy (REQ-SEC-006, routing policy parser): any document parses, validates and hashes
// without panicking; a document that validates evaluates without panicking, picks only
// connections of the snapshot, and replays to the same decision from its recorded condition
// results (06 §6.3.4).
func FuzzPolicy(f *testing.F) {
	f.Add([]byte(examplePolicy), int64(250000), uint8(0))
	f.Add([]byte(`{"name":"x","rules":[{"id":"u","when":{"field":"payment_method.type","op":"eq","value":"upi"},"strategy":{"type":"priority","connections":["conn_cashfree"]}}]}`), int64(100), uint8(0))
	f.Add([]byte(`{"name":"w","rules":[{"id":"w","when":{"all":[{"field":"amount","op":"gte","value":100},{"not":{"field":"currency","op":"in","value":["USD"]}}]},"strategy":{"type":"weighted","weights":{"conn_razorpay":3,"conn_payu":1}}}]}`), int64(2000000), uint8(2))
	f.Add([]byte(`{"name":"c","rules":[{"id":"c","strategy":{"type":"lowest_cost","connections":["conn_cashfree","conn_razorpay"]}}],"defaults":{"max_attempts":0,"sticky_ttl":"-1h"}}`), int64(1), uint8(1))
	f.Add([]byte(`{}`), int64(0), uint8(0))
	f.Add([]byte(`null`), int64(-1), uint8(3))
	f.Add([]byte(`{"name":"deep","rules":[{"id":"d","when":{"any":[{"any":[{"any":[{"field":"metadata.tier","op":"eq","value":"vip"}]}]}]},"strategy":{"type":"priority","connections":["conn_stripe"]}}]}`), int64(5000), uint8(1))
	s := snapshot()
	vin := ValidationInput{Connections: s.Connections}
	known := map[string]bool{}
	for _, c := range s.Connections {
		known[c.ID] = true
	}
	methods := []sdk.MethodType{sdk.MethodUPI, sdk.MethodCard, sdk.MethodNetbanking, sdk.MethodWallet}
	f.Fuzz(func(t *testing.T, doc []byte, amount int64, method uint8) {
		p, err := ParsePolicy(doc)
		if err != nil {
			return
		}
		if !bytes.Equal(SHA256(doc), SHA256(doc)) {
			t.Fatal("policy hash is not deterministic")
		}
		if issues := Validate(p, vin); len(issues) > 0 {
			return
		}
		// The API only routes amounts inside the money bounds (REQ-MNY-003).
		if amount < sdk.MinAmount || amount > sdk.MaxAmount {
			amount = sdk.MinAmount + (amount&0x7fffffffffff)%(sdk.MaxAmount-sdk.MinAmount+1)
		}
		c := ctx("pay_fuzz", methods[int(method)%len(methods)], amount)
		d := Evaluate(c, p, "rtp_fuzz", 1, s, nil)
		for _, cand := range d.Candidates {
			if !known[cand.ConnectionID] {
				t.Fatalf("candidate %q is not a connection of the snapshot", cand.ConnectionID)
			}
		}
		r := Evaluate(c, p, "rtp_fuzz", 1, s, d.ConditionResults)
		if !slices.Equal(ids(d), ids(r)) {
			t.Fatalf("replay %v differs from live decision %v", ids(r), ids(d))
		}
	})
}
