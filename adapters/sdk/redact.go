package adaptersdk

import (
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"strings"
)

// sensitiveKeys are JSON keys whose values are always redacted in logs.
var sensitiveKeys = map[string]bool{
	"password": true, "secret": true, "key_secret": true, "client_secret": true, "api_key": true,
	"apikey": true, "authorization": true, "token": true, "access_token": true, "refresh_token": true,
	"card_number": true, "number": true, "pan": true, "cvv": true, "cvc": true, "cvv2": true,
	"pin": true, "otp": true, "vpa": true, "upi_id": true, "payer_vpa": true, "email": true,
	"phone": true, "contact": true, "mobile": true, "salt": true, "hash": true, "signature": true,
	"webhook_secret": true, "x-client-secret": true, "x-api-key": true, "expiry": true,
	"exp_month": true, "exp_year": true, "customer_email": true, "customer_phone": true,
	// The payer's bank account of a transfer (name and number) is personal data.
	"payer_bank_account": true, "payer_account": true,
}

// sensitiveFragments match normalised keys (lowercase, separators removed) anywhere in the key:
// payerVpa, mobileNumber, X-Client-Secret, customerEmail, cardNumber, ...
var sensitiveFragments = []string{"secret", "password", "passwd", "token", "apikey", "authorization",
	"cardnumber", "cvv", "cvc", "vpa", "upiid", "email", "phone", "mobile", "signature", "checksum",
	"xverify", "salt", "otp", "accountnumber", "payeraccount"}

// SensitiveKey reports whether a JSON/header key holds sensitive data.
func SensitiveKey(k string) bool {
	lk := strings.ToLower(k)
	if sensitiveKeys[lk] {
		return true
	}
	n := strings.NewReplacer("_", "", "-", "", ".", "", " ", "").Replace(lk)
	if sensitiveKeys[n] || n == "pan" || n == "pin" || n == "hash" || n == "number" || n == "contact" {
		return true
	}
	for _, f := range sensitiveFragments {
		if strings.Contains(n, f) {
			return true
		}
	}
	return false
}

// digitRunRe finds candidate PANs: 13–19 digits, optionally separated by spaces or dashes.
var digitRunRe = regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`)

// LuhnValid reports whether the digits of s pass the Luhn check.
func LuhnValid(s string) bool {
	sum, n, double := 0, 0, false
	for i := len(s) - 1; i >= 0; i-- {
		c := s[i]
		if c == ' ' || c == '-' {
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
		d := int(c - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
		n++
	}
	return n >= 13 && n <= 19 && sum%10 == 0
}

// ContainsPAN reports whether s contains a Luhn-valid 13–19 digit sequence (REQ-PCI-001).
func ContainsPAN(s string) bool {
	for _, m := range digitRunRe.FindAllString(s, -1) {
		if LuhnValid(m) {
			return true
		}
	}
	return false
}

// RedactPANs replaces Luhn-valid PAN-like sequences with [PAN REDACTED].
func RedactPANs(s string) string {
	return digitRunRe.ReplaceAllStringFunc(s, func(m string) string {
		if LuhnValid(m) {
			return "[PAN REDACTED]"
		}
		return m
	})
}

// RedactJSON returns body with sensitive keys masked and PANs removed. Non-JSON bodies are
// returned with PANs removed and truncated.
func RedactJSON(body []byte) string {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		s := RedactPANs(string(body))
		if len(s) > 2048 {
			s = s[:2048] + "…"
		}
		return s
	}
	v = redactValue(v)
	out, _ := json.Marshal(v)
	return RedactPANs(string(out))
}

func redactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if SensitiveKey(k) {
				t[k] = redacted
				continue
			}
			t[k] = redactValue(val)
		}
		return t
	case []any:
		for i := range t {
			t[i] = redactValue(t[i])
		}
		return t
	default:
		return v
	}
}

// LogRedacted logs a provider request/response body through the redactor. Adapters MUST use
// this instead of logging bodies directly (05 §5.4).
func LogRedacted(ctx context.Context, logger *slog.Logger, msg string, body []byte, attrs ...any) {
	if logger == nil {
		return
	}
	attrs = append(attrs, slog.String("body", RedactJSON(body)))
	logger.DebugContext(ctx, msg, attrs...)
}

// MaskVPA renders a VPA as first 2 characters + "****" + handle (10 §10.2.8).
func MaskVPA(vpa string) string {
	user, handle, ok := strings.Cut(vpa, "@")
	if !ok {
		if len(vpa) <= 2 {
			return "****"
		}
		return vpa[:2] + "****"
	}
	if len(user) > 2 {
		user = user[:2]
	}
	return user + "****@" + handle
}
