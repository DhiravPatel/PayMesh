package api

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// FindPAN reports whether a request body contains something that looks like a card number
// (a Luhn-valid run of 13–19 digits, REQ-PCI-001) and where. JSON bodies are walked
// structurally: every object key and string value is scanned (digits may be separated by
// spaces or dashes) and every integer literal of 13–19 digits is checked, so a PAN sent as a
// number is caught too. Form bodies are scanned per value, and any other body as text
// (multipart uploads never reach this: they are streamed to their handler). The returned
// field is a path such as "metadata.note" or "items[2]"; the value itself is never returned
// or logged.
func FindPAN(mediaType string, body []byte) (field string, found bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return "", false
	}
	switch {
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") ||
		(mediaType == "" && (trimmed[0] == '{' || trimmed[0] == '[')):
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			// Malformed JSON is rejected by the handler; still refuse to pass a PAN along
			// in its error path.
			return "", sdk.ContainsPAN(string(trimmed))
		}
		return walkPAN(v, "")
	case mediaType == "application/x-www-form-urlencoded":
		vals, err := url.ParseQuery(string(trimmed))
		if err != nil {
			return "", sdk.ContainsPAN(string(trimmed))
		}
		for k, vs := range vals {
			if sdk.ContainsPAN(k) {
				return k, true
			}
			for _, v := range vs {
				if sdk.ContainsPAN(v) {
					return k, true
				}
			}
		}
	}
	// text/plain, XML, unknown or missing types: a handler might still interpret the bytes, so
	// the whole body is scanned.
	return "", sdk.ContainsPAN(string(trimmed))
}

func walkPAN(v any, path string) (string, bool) {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			p := k
			if path != "" {
				p = path + "." + k
			}
			if sdk.ContainsPAN(k) {
				return path, true
			}
			if f, ok := walkPAN(val, p); ok {
				return f, true
			}
		}
	case []any:
		for i, val := range t {
			if f, ok := walkPAN(val, path+"["+strconv.Itoa(i)+"]"); ok {
				return f, true
			}
		}
	case string:
		if sdk.ContainsPAN(t) {
			return path, true
		}
	case json.Number:
		s := strings.TrimPrefix(t.String(), "-")
		if len(s) >= 13 && len(s) <= 19 && strings.Trim(s, "0123456789") == "" && sdk.LuhnValid(s) {
			return path, true
		}
	}
	return "", false
}
