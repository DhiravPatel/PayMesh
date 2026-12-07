package httpx

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/paymesh/paymesh/internal/apierr"
)

// TestDecodeBytesRejectsNUL: a \u0000 escape is refused with 400 invalid_request before it
// reaches the database (where it was a 500, including on the unauthenticated login), while the
// escaped text "\\u0000" is an ordinary string.
func TestDecodeBytesRejectsNUL(t *testing.T) {
	var v struct {
		Email string `json:"email"`
	}
	for _, body := range []string{`{"email":"a\u0000@example.com"}`, `{"email":"\u0000"}`, `{"email":"x\\\u0000"}`} {
		err := DecodeBytes([]byte(body), &v)
		ae, ok := apierr.As(err)
		if !ok || ae.Code != "invalid_request" {
			t.Fatalf("DecodeBytes(%s) = %v, want invalid_request", body, err)
		}
	}
	for _, body := range []string{`{"email":"\\u0000"}`, `{"email":"\\\\u0000"}`, `{"email":"\u0001"}`} {
		if err := DecodeBytes([]byte(body), &v); err != nil {
			t.Fatalf("DecodeBytes(%s) = %v, want ok", body, err)
		}
	}
}

// TestErrorMapsUnstorableText: a database refusal of input text (NUL in a form value or a
// query parameter) renders as 400 invalid_request, not as a retryable 500.
func TestErrorMapsUnstorableText(t *testing.T) {
	for _, code := range []string{"22021", "22P05"} {
		pg := &pgconn.PgError{Code: code, Message: "invalid byte sequence"}
		for _, err := range []error{pg, fmt.Errorf("insert: %w", pg), apierr.Internal(pg)} {
			w := httptest.NewRecorder()
			Error(w, httptest.NewRequest("POST", "/v1/customers", nil), err)
			var body struct {
				Error struct {
					Code      string `json:"code"`
					Retryable bool   `json:"retryable"`
				} `json:"error"`
			}
			if jerr := json.Unmarshal(w.Body.Bytes(), &body); jerr != nil {
				t.Fatal(jerr)
			}
			if w.Code != 400 || body.Error.Code != "invalid_request" || body.Error.Retryable {
				t.Fatalf("%s via %T: status %d body %s", code, err, w.Code, w.Body.String())
			}
		}
	}
}
