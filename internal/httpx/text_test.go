package httpx

import (
	"testing"

	"github.com/paymesh/paymesh/internal/apierr"
)

// ASVS V5.1.3, V5.1.4, V5.2.2: the allowed characters of API strings.
func TestDecodeBytesAllowedText(t *testing.T) {
	var v struct {
		S string `json:"s"`
	}
	for _, s := range []string{"tab\\t line\\n\\r", "नमस्ते क्\u200dष", "مرحبا \u2067x\u2069", "👩\u200d👩\u200d👧 \\uD83D\\uDE00", "é ñ 中文", "\\\\b \\\\u202E", "a\\/b\\\"c"} {
		if err := DecodeBytes([]byte(`{"s":"`+s+`"}`), &v); err != nil {
			t.Errorf("%q refused: %v", s, err)
		}
	}
	if err := DecodeBytes([]byte("{\r\n\t\"s\": \"x\"\n}\n"), &v); err != nil {
		t.Errorf("formatted JSON refused: %v", err)
	}
	for _, s := range []string{"\\u0001", "\\b", "\\f", "\x7f", "\\u009F", "\u0085", "gpj.\u202eexe", "\\u202e", "\uffff", "\\uFDD0", "\xff\xfe", "\xc3"} {
		err := DecodeBytes([]byte(`{"s":"`+s+`"}`), &v)
		if ae, ok := apierr.As(err); !ok || ae.Code != "invalid_request" {
			t.Errorf("%q: %v, want invalid_request", s, err)
		}
	}
}
