package template

import (
	"context"
	"encoding/json"
	"testing"
)

// FuzzParseWebhook (CNF-WHK-10): ParseWebhook must never panic or return an error, whatever
// the body. It runs the raw fuzz input, and an event built from fuzzed field values that is
// correctly signed so the full verify → parse path is reached.
//
//	go test -run '^$' -fuzz FuzzParseWebhook -fuzztime 10m ./adapters/template/
func FuzzParseWebhook(f *testing.F) {
	f.Add("payment.updated", "paid", "2500.00", "INR", "upi", int64(1733306400), []byte(`{"type":"payment.updated","data":{}}`))
	f.Add("refund.updated", "processed", "1e9", "XXX", "", int64(0), []byte(`{"type":"refund.updated","data":[1]}`))
	f.Add("payment.updated", "created", "-0.01", "JPY", "card", int64(-1), []byte(`{"data":null}`))
	f.Add("", "", "", "", "", int64(0), []byte{0xff, 0x00, '{'})
	a := New()
	conn := newConn(nil, nil)
	f.Fuzz(func(t *testing.T, typ, status, amount, currency, method string, created int64, raw []byte) {
		event, _ := json.Marshal(map[string]any{"id": "evt_fuzz", "type": typ, "created": created, "data": map[string]any{
			"id": "pay_1", "reference": attemptRef, "status": status, "amount": amount, "currency": currency,
			"method": method, "payment_id": "pay_1", "next_action": map[string]any{"type": method, "url": amount},
			"error": map[string]any{"code": status, "message": amount},
		}})
		for _, body := range [][]byte{event, raw} {
			v, err := a.VerifyWebhook(context.Background(), conn, signedInput(body, testWebhookSecret, t0))
			if err != nil {
				t.Fatalf("correctly signed body rejected: %v", err)
			}
			obs, err := a.ParseWebhook(context.Background(), conn, v)
			if err != nil {
				t.Fatalf("ParseWebhook must not return an error: %v", err)
			}
			if len(obs) != 1 {
				t.Fatalf("observations = %d", len(obs))
			}
		}
	})
}
