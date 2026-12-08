package payu

import (
	"context"
	"net/url"
	"testing"
)

// FuzzParseWebhook builds callbacks from fuzzed field values with a valid reverse hash (so the
// parser is reached) and also feeds the raw fuzz input as a body. Nothing may panic
// (CNF-WHK-10).
func FuzzParseWebhook(f *testing.F) {
	f.Add("success", "captured", "2500.00", "A0000000000000000000000", "403993715521937565", "", []byte("status=success"))
	f.Add("failure", "failed", "1e9", "att_01JD6Z8Q7M4X2NABCDEFGHJKMN", "Not Found", "15.00", []byte(`{"status":1,"txnid":[1]}`))
	f.Add("", "", "", "", "", "", []byte("%zz"))
	f.Add("pending", "in progress", "-0.01", "Azzzzzzzzzzzzzzzzzzzzzz", "x", "", []byte{0xff, 0x00, '{'})
	a := New()
	conn := newConn(nil, nil)
	f.Fuzz(func(t *testing.T, status, unmapped, amount, txnid, mihpayid, charges string, raw []byte) {
		fields := map[string]string{"key": testKey, "txnid": txnid, "amount": amount, "status": status,
			"unmappedstatus": unmapped, "mihpayid": mihpayid, "additional_charges": charges, "udf1": unmapped,
			"productinfo": "p", "firstname": "f", "email": "e@x.test"}
		if h := reverseHashes(fields, testSalt); len(h) > 0 {
			fields["hash"] = h[len(h)-1]
		}
		vals := url.Values{}
		for k, v := range fields {
			vals.Set(k, v)
		}
		for _, body := range [][]byte{[]byte(vals.Encode()), raw} {
			v, err := a.VerifyWebhook(context.Background(), conn, webhookInput(body))
			if err != nil {
				// Unsigned input still exercises the parser directly.
				v.RawBody = body
			}
			obs, err := a.ParseWebhook(context.Background(), conn, v)
			if err != nil {
				t.Fatalf("ParseWebhook must not error: %v", err)
			}
			if len(obs) != 1 {
				t.Fatalf("observations = %d", len(obs))
			}
		}
		_ = expandRef(txnid)
		_, _ = compactRef(txnid, txnidMaxLen)
	})
}
