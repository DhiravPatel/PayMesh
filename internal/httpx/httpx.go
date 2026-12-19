// Package httpx holds the HTTP conventions shared by every handler package (04 §4.1): strict
// JSON decoding, the error envelope (04 §4.2), list envelopes and pagination (04 §4.1.4),
// request-scoped values (request id, principal, logger) and scope checks.
//
// Handlers are plain net/http handlers registered on the standard library ServeMux with method
// patterns ("POST /v1/payments/{id}/capture"). Authentication, idempotency, rate limiting and
// logging run as middleware in internal/api; handler packages only read what the middleware
// put in the request context.
package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
)

// MaxBody is the request body limit (04 §4.1).
const MaxBody = 256 << 10

// DocsBase prefixes doc_url in error envelopes.
var DocsBase = "https://docs.paymesh.dev/reference/errors/"

type ctxKey int

const (
	keyPrincipal ctxKey = iota
	keyRequestID
	keyLogger
	keyClientIP
	keyExposeCodes
)

// WithPrincipal stores the authenticated caller.
func WithPrincipal(ctx context.Context, p *auth.Principal) context.Context {
	return context.WithValue(ctx, keyPrincipal, p)
}

// Principal returns the authenticated caller (nil on public routes).
func Principal(r *http.Request) *auth.Principal {
	p, _ := r.Context().Value(keyPrincipal).(*auth.Principal)
	return p
}

// WithRequestID stores the request id (req_...).
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, keyRequestID, id)
}

// RequestID returns the request id.
func RequestID(ctx context.Context) string {
	s, _ := ctx.Value(keyRequestID).(string)
	return s
}

// WithLogger stores the request logger.
func WithLogger(ctx context.Context, l *slog.Logger) context.Context {
	return context.WithValue(ctx, keyLogger, l)
}

// Logger returns the request logger (never nil).
func Logger(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(keyLogger).(*slog.Logger); ok && l != nil {
		return l
	}
	return slog.Default()
}

// WithClientIP stores the client address resolved by the middleware (trusted proxies applied).
func WithClientIP(ctx context.Context, ip netip.Addr) context.Context {
	return context.WithValue(ctx, keyClientIP, ip)
}

// ClientIP returns the client address (zero when unknown).
func ClientIP(r *http.Request) netip.Addr {
	ip, _ := r.Context().Value(keyClientIP).(netip.Addr)
	return ip
}

// WithExposeProviderCodes records whether raw provider codes may be shown (04 §4.2).
func WithExposeProviderCodes(ctx context.Context, on bool) context.Context {
	return context.WithValue(ctx, keyExposeCodes, on)
}

// Scope returns the tenant scope of the authenticated caller.
func Scope(r *http.Request) db.Scope {
	p := Principal(r)
	if p == nil {
		return db.Scope{}
	}
	return db.Scope{TenantID: p.TenantID, Environment: p.Environment}
}

// Require returns a permission error unless the caller holds scope.
func Require(r *http.Request, scope string) error {
	p := Principal(r)
	if p == nil {
		return apierr.New("authentication_required", "authentication required")
	}
	if !p.Can(scope) {
		return apierr.New("permission_denied", "this key or role lacks the %s scope", scope)
	}
	return nil
}

// RequireReauth enforces recent re-authentication for sensitive dashboard actions (09 §9.4).
func RequireReauth(r *http.Request, now time.Time) error {
	p := Principal(r)
	if p != nil && !p.RecentlyReauthenticated(now) {
		return apierr.New("reauthentication_required", "confirm your password to continue")
	}
	return nil
}

// Decode reads a strict JSON body into v: unknown fields are rejected (04 §4.1), the body is
// limited to MaxBody, and trailing data is an error. An empty body decodes as {}.
func Decode(w http.ResponseWriter, r *http.Request, v any) error {
	return DecodeLimit(w, r, v, MaxBody)
}

// DecodeLimit is Decode with an explicit size limit.
func DecodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	body, err := ReadBody(w, r, limit)
	if err != nil {
		return err
	}
	return DecodeBytes(body, v)
}

// ReadBody reads the request body up to limit.
func ReadBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return nil, apierr.New("payload_too_large", "request body exceeds %d bytes", limit)
	}
	if err != nil {
		return nil, apierr.New("invalid_request", "could not read the request body")
	}
	return b, nil
}

// DecodeBytes decodes a strict JSON document.
func DecodeBytes(body []byte, v any) error {
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}")
	}
	if err := checkText(body); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return jsonError(err)
	}
	if dec.More() {
		return apierr.New("invalid_request", "request body must be a single JSON object")
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return apierr.New("invalid_request", "request body must be a single JSON object")
	}
	return nil
}

// DecodeField decodes the raw value of one field (json.RawMessage, kept to tell null from absent) as strictly as
// the rest of the body: an unknown field inside it is refused, not dropped. param names the field in the error.
func DecodeField(raw json.RawMessage, param string, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		return nil
	}
	if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return apierr.Param("unknown_field", param, "unknown field %s in %s", name, param)
	}
	return apierr.Invalid(param, "%s has the wrong type", param)
}

// checkText applies the allowed-character rule of API strings (ASVS V5.1.3, V5.1.4, V5.2.2) to a
// JSON text: valid UTF-8 without control characters (tab, line feed and carriage return are
// fine), Unicode noncharacters or bidirectional embeddings and overrides, which can make a
// description read differently from what it says. Joiners, marks and isolates stay allowed:
// Indic, Arabic and Hebrew text and emoji need them. NUL would also fail at the database.
// Malformed JSON is left to the decoder.
func checkText(b []byte) error {
	for i := 0; i < len(b); {
		r, n := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && n == 1 {
			return apierr.New("invalid_request", "the request body must be valid UTF-8")
		}
		if r == '\\' && i+1 < len(b) {
			n = 2
			switch b[i+1] {
			case 'b', 'f':
				return errCharacter(map[byte]rune{'b': '\b', 'f': '\f'}[b[i+1]])
			case 'u':
				if i+6 <= len(b) {
					if v, err := strconv.ParseUint(string(b[i+2:i+6]), 16, 16); err == nil {
						r, n = rune(v), 6
					}
				}
			}
		}
		if refusedRune(r) {
			return errCharacter(r)
		}
		i += n
	}
	return nil
}

func errCharacter(r rune) error {
	return apierr.New("invalid_request", "strings must not contain control or text-direction override characters (found U+%04X)", r)
}

func refusedRune(r rune) bool {
	switch {
	case r == '\t', r == '\n', r == '\r':
		return false
	case r < 0x20, r >= 0x7F && r <= 0x9F: // C0, DEL, C1
		return true
	case r >= 0x202A && r <= 0x202E: // LRE, RLE, PDF, LRO, RLO
		return true
	case r >= 0xFDD0 && r <= 0xFDEF, r&0xFFFE == 0xFFFE: // noncharacters
		return true
	}
	return false
}

func jsonError(err error) error {
	var se *json.SyntaxError
	var te *json.UnmarshalTypeError
	msg := err.Error()
	switch {
	case errors.As(err, &se):
		return apierr.New("invalid_request", "malformed JSON at byte %d", se.Offset)
	case errors.As(err, &te):
		field := te.Field
		if field == "" {
			field = "body"
		}
		return apierr.Invalid(field, "%s must be %s", field, jsonKind(te.Type.Kind().String()))
	case strings.HasPrefix(msg, "json: unknown field "):
		f := strings.Trim(strings.TrimPrefix(msg, "json: unknown field "), `"`)
		return apierr.Param("unknown_field", f, "unknown field %q", f)
	case errors.Is(err, io.ErrUnexpectedEOF):
		return apierr.New("invalid_request", "truncated JSON body")
	}
	var ae *apierr.Error
	if errors.As(err, &ae) {
		return ae
	}
	return apierr.New("invalid_request", "invalid JSON body")
}

func jsonKind(k string) string {
	switch k {
	case "int", "int64", "int32", "uint", "uint64", "float64":
		return "a number"
	case "string":
		return "a string"
	case "bool":
		return "a boolean"
	case "slice":
		return "an array"
	case "map", "struct", "ptr":
		return "an object"
	}
	return "of the documented type"
}

// JSON writes v with status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// OK writes v with 200.
func OK(w http.ResponseWriter, v any) { JSON(w, http.StatusOK, v) }

// Created writes v with 201 (creates, as in api/openapi.yaml).
func Created(w http.ResponseWriter, v any) { JSON(w, http.StatusCreated, v) }

// NoContent writes 204.
func NoContent(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) }

// ListEnvelope is the list response (04 §4.1.4).
type ListEnvelope struct {
	Object     string  `json:"object"`
	Data       any     `json:"data"`
	HasMore    bool    `json:"has_more"`
	NextCursor *string `json:"next_cursor"`
}

// List writes a list. next is the id of the last element when hasMore.
func List(w http.ResponseWriter, data any, hasMore bool, next string) {
	env := ListEnvelope{Object: "list", Data: data, HasMore: hasMore}
	if hasMore && next != "" {
		env.NextCursor = &next
	}
	OK(w, env)
}

// ListShort writes a list that is short by nature (saved methods of one customer, versions of
// one policy) and held in memory. Without limit the rest of the list is returned whole.
func ListShort[T any](w http.ResponseWriter, r *http.Request, all []T, id func(T) string) error {
	pg, err := Pagination(r)
	if err != nil {
		return err
	}
	if pg.StartingAfter != "" {
		i := slices.IndexFunc(all, func(v T) bool { return id(v) == pg.StartingAfter })
		if i < 0 {
			return apierr.Invalid("starting_after", "starting_after is not in this list")
		}
		all = all[i+1:]
	}
	if !r.URL.Query().Has("limit") || len(all) <= pg.Limit {
		List(w, append([]T{}, all...), false, "")
		return nil
	}
	List(w, all[:pg.Limit], true, id(all[pg.Limit-1]))
	return nil
}

// Page holds pagination parameters.
type Page struct {
	Limit         int
	StartingAfter string
}

// Pagination reads limit (1–100, default 20) and starting_after.
func Pagination(r *http.Request) (Page, error) {
	q := r.URL.Query()
	p := Page{Limit: 20, StartingAfter: q.Get("starting_after")}
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 100 {
			return p, apierr.Invalid("limit", "limit must be between 1 and 100")
		}
		p.Limit = n
	}
	if len(p.StartingAfter) > 64 {
		return p, apierr.Invalid("starting_after", "starting_after must be an object id")
	}
	return p, nil
}

// TimeRange reads created[gte|gt] and created[lt|lte] (and the from/to aliases) as RFC 3339 or
// unix seconds. Both ends are inclusive: stored times have microseconds, so gt and lt move the
// end by one.
func TimeRange(r *http.Request, prefix string) (from, to *time.Time, err error) {
	q := r.URL.Query()
	parse := func(name string) (*time.Time, error) {
		s := q.Get(name)
		if s == "" {
			return nil, nil
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			t := time.Unix(n, 0).UTC()
			return &t, nil
		}
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return nil, apierr.Invalid(name, "%s must be an RFC 3339 time or unix seconds", name)
		}
		t = t.UTC()
		return &t, nil
	}
	if from, err = parse(prefix + "[gte]"); err != nil {
		return
	}
	if to, err = parse(prefix + "[lte]"); err != nil {
		return
	}
	for _, x := range []struct {
		name string
		dst  **time.Time
		d    time.Duration
	}{{"[gt]", &from, time.Microsecond}, {"[lt]", &to, -time.Microsecond}} {
		if *x.dst == nil {
			t, err := parse(prefix + x.name)
			if err != nil {
				return nil, nil, err
			}
			if t != nil {
				at := t.Add(x.d)
				*x.dst = &at
			}
		}
	}
	if from == nil {
		if from, err = parse("from"); err != nil {
			return
		}
	}
	if to == nil {
		if to, err = parse("to"); err != nil {
			return
		}
	}
	if from != nil && to != nil && to.Before(*from) {
		return nil, nil, apierr.Invalid(prefix, "the range end is before its start")
	}
	return
}

// Expand returns the expand[] values.
func Expand(r *http.Request) map[string]bool {
	out := map[string]bool{}
	q := r.URL.Query()
	for _, k := range []string{"expand[]", "expand"} {
		for _, v := range q[k] {
			for _, s := range strings.Split(v, ",") {
				if s = strings.TrimSpace(s); s != "" {
					out[s] = true
				}
			}
		}
	}
	return out
}

// errorBody is the error envelope (04 §4.2).
type errorBody struct {
	Error errorObject `json:"error"`
}

type errorObject struct {
	Type      string               `json:"type"`
	Code      string               `json:"code"`
	Message   string               `json:"message"`
	Param     string               `json:"param,omitempty"`
	RequestID string               `json:"request_id,omitempty"`
	Retryable bool                 `json:"retryable"`
	DocURL    string               `json:"doc_url"`
	Provider  *apierr.ProviderInfo `json:"provider"`
	Details   map[string]any       `json:"details,omitempty"`
}

// Error writes err as the error envelope. Non-API errors become internal_error and are logged
// with their cause; their text is never rendered.
func Error(w http.ResponseWriter, r *http.Request, err error) {
	ae, ok := apierr.As(err)
	switch {
	case ok:
	case errors.Is(err, context.Canceled):
		ae = apierr.New("request_cancelled", "the client closed the request")
	case errors.Is(err, context.DeadlineExceeded):
		ae = apierr.Internal(err)
	case errors.Is(err, db.ErrNotFound):
		ae = apierr.New("resource_missing", "no such object")
	default:
		ae = apierr.Internal(err)
	}
	if ae.Spec().Status >= 500 && db.IsUnstorableText(err) {
		// Input the database cannot store (a NUL in a form value or query parameter) is the
		// caller's error, not a server fault to retry.
		ae = apierr.New("invalid_request", "the request contains characters that cannot be stored (such as NUL)").Wrap(err)
	}
	spec := ae.Spec()
	ctx := r.Context()
	if spec.Status >= 500 {
		Logger(ctx).Error("request failed", "code", ae.Code, "error", err)
	}
	if ae.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(ae.RetryAfter))
	}
	prov := ae.Provider
	if prov != nil {
		if on, _ := ctx.Value(keyExposeCodes).(bool); !on {
			c := *prov
			c.RawCode = ""
			prov = &c
		}
	}
	JSON(w, spec.Status, errorBody{Error: errorObject{Type: spec.Type, Code: ae.Code, Message: ae.Message, Param: ae.Param,
		RequestID: RequestID(ctx), Retryable: spec.Retryable, DocURL: DocsBase + ae.Code, Provider: prov, Details: ae.Details}})
}

// Handler adapts a handler that returns an error.
type Handler func(w http.ResponseWriter, r *http.Request) error

// ServeHTTP implements http.Handler.
func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := h(w, r); err != nil {
		Error(w, r, err)
	}
}

// Mux is the subset of http.ServeMux handler packages register on.
type Mux interface {
	Handle(pattern string, h http.Handler)
}

// Route registers h for pattern ("METHOD /path/{param}").
func Route(m Mux, pattern string, h Handler) { m.Handle(pattern, h) }

// IDParam returns a path parameter checked against an id prefix ("" skips the check).
func IDParam(r *http.Request, name, prefix string) (string, error) {
	v := r.PathValue(name)
	if v == "" || len(v) > 80 || (prefix != "" && !strings.HasPrefix(v, prefix)) {
		return "", apierr.Missing(strings.TrimSuffix(prefix, "_"), v)
	}
	return v, nil
}

// Bool parses an optional boolean query parameter.
func Bool(r *http.Request, name string) (*bool, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return nil, nil
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		return nil, apierr.Invalid(name, "%s must be true or false", name)
	}
	return &b, nil
}

// Int64 parses an optional integer query parameter.
func Int64(r *http.Request, name string) (*int64, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil, apierr.Invalid(name, "%s must be an integer", name)
	}
	return &n, nil
}

// MustJSON marshals v (for audit details and stored bodies).
func MustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("httpx: marshal %T: %v", v, err))
	}
	return b
}
