package httpx

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/apierr"
)

// FuzzDecodeBytes (REQ-SEC-006, JSON decoding): the strict request decoder never panics, fails
// only with API errors (so clients get a 400, never a 500), and accepts only a single valid JSON
// document.
func FuzzDecodeBytes(f *testing.F) {
	for _, s := range []string{`{}`, ``, `  `, `{"amount":250000,"currency":"INR"}`, `{"amount":1}{"amount":2}`,
		`{"amount":"1"}`, `{"amount":1e400}`, `{"amount":-9223372036854775809}`, `{"unknown":1}`, `[]`, `null`,
		`{"metadata":{"a":"b","c":"d"}}`, `{"payment_method":{"type":"upi","upi":{"flow":"intent"}}}`,
		`{"items":[[[[[[[[[[[[[[[[[[[[1]]]]]]]]]]]]]]]]]]]}`, `{"currency":"\ud800"}`, `{"amount":1,"amount":2}`, "\xef\xbb\xbf{}",
		`{"currency":"\u0000"}`, `{"currency":"\\u0000"}`, `{"metadata":{"k\u0000":"v"}}`} {
		f.Add([]byte(s))
	}
	type method struct {
		Type string          `json:"type"`
		UPI  json.RawMessage `json:"upi"`
	}
	type request struct {
		Amount   int64             `json:"amount"`
		Currency string            `json:"currency"`
		Metadata map[string]string `json:"metadata"`
		Method   *method           `json:"payment_method"`
		Items    []json.RawMessage `json:"items"`
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		var v request
		err := DecodeBytes(body, &v)
		if err != nil {
			if _, ok := apierr.As(err); !ok {
				t.Fatalf("DecodeBytes(%q) returned a non-API error %T: %v", body, err, err)
			}
			return
		}
		if len(bytes.TrimSpace(body)) > 0 && !json.Valid(body) {
			t.Fatalf("DecodeBytes accepted invalid JSON %q", body)
		}
		// Accepted strings are storable: PostgreSQL text cannot hold NUL (B-6).
		strs := []string{v.Currency}
		for k, val := range v.Metadata {
			strs = append(strs, k, val)
		}
		if v.Method != nil {
			strs = append(strs, v.Method.Type)
		}
		for _, s := range strs {
			if strings.IndexByte(s, 0) >= 0 {
				t.Fatalf("DecodeBytes(%q) accepted a NUL character", body)
			}
		}
	})
}
