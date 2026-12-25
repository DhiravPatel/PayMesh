package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
)

// maxStoredResponse bounds the response body kept for replay.
const maxStoredResponse = 4 << 20

// checkoutKeyPrefix namespaces the Idempotency-Keys of checkout client-secret callers. A
// merchant's own key cannot collide: API keys are stored as sent, and this prefix contains ":"
// after a session id, which no merchant key can produce for another session's id by accident
// and which only matters within the tenant's own namespace anyway.
const checkoutKeyPrefix = "cs:"

// releasable lists 4xx statuses that mean "the request was refused before doing anything":
// the key is released so the client may correct the request and reuse it. Other 4xx results
// (409 state conflicts, 422 business errors, 402 declines) are deterministic outcomes and are
// stored like successes.
var releasable = map[int]bool{
	http.StatusBadRequest: true, http.StatusUnauthorized: true, http.StatusForbidden: true, http.StatusNotFound: true,
	http.StatusMethodNotAllowed: true, http.StatusRequestTimeout: true, http.StatusRequestEntityTooLarge: true,
	http.StatusUnsupportedMediaType: true, http.StatusTooManyRequests: true,
}

// idempotent implements REQ-IDM-001 around h.
func (s *Server) idempotent(w http.ResponseWriter, r *http.Request, st *reqState, p *auth.Principal, mode IdempotencyMode, body []byte, h http.Handler) {
	key := r.Header.Get(HeaderIdempotencyKey)
	if key == "" {
		if mode == IdemRequired {
			httpx.Error(w, r, apierr.Param("idempotency_key_required", HeaderIdempotencyKey,
				"this request requires an Idempotency-Key header (a UUID v4 is recommended)"))
			return
		}
		h.ServeHTTP(w, r)
		return
	}
	if len(key) > idempotency.MaxKeyLength || strings.TrimFunc(key, func(c rune) bool { return c >= 0x21 && c <= 0x7e }) != "" {
		httpx.Error(w, r, apierr.Param("invalid_request", HeaderIdempotencyKey,
			"Idempotency-Key must be 1–%d printable ASCII characters", idempotency.MaxKeyLength))
		return
	}
	if s.cfg.Idempotency == nil {
		h.ServeHTTP(w, r)
		return
	}
	sc := db.Scope{TenantID: p.TenantID, Environment: p.Environment}
	if p.Kind == auth.KindCheckout {
		// A checkout client secret is held by an anonymous browser: its keys live in their own
		// namespace per session, so it can neither take a merchant's key before the merchant
		// uses it nor learn from the replies which keys the merchant has used (B-1).
		key = checkoutKeyPrefix + p.CheckoutSessionID + ":" + key
	}
	ctx := r.Context()
	path := r.URL.Path
	hash := idempotency.RequestHash(r.Method, hashTarget(r, p), body)
	// The stored response goes back only to the caller that sent the request, or to a key rolled
	// from the same key: another key or user of the tenant may hold fewer scopes, and a replay
	// runs before the handler checks them.
	res, err := s.cfg.Idempotency.Begin(ctx, sc, key, r.Method, path, hash, p.ActorID())
	if err == nil && res.Outcome == idempotency.OtherCaller && p.Kind == auth.KindAPIKey && s.cfg.Keys != nil {
		var family auth.RefundBudget
		if family, err = s.cfg.Keys.RefundBudget(ctx, p.KeyID); err == nil {
			res, err = s.cfg.Idempotency.Begin(ctx, sc, key, r.Method, path, hash, append([]string{p.ActorID()}, family.Keys...)...)
		}
	}
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	st.idemKey = key
	switch res.Outcome {
	case idempotency.Replay:
		st.replayed = true
		writeStored(w, res.Status, res.Body)
		return
	case idempotency.InProgress:
		e := apierr.New("idempotency_request_in_progress", "a request with this Idempotency-Key is still in progress; retry shortly")
		e.RetryAfter = 1
		httpx.Error(w, r, e)
		return
	case idempotency.Mismatch:
		httpx.Error(w, r, apierr.Param("idempotency_key_reused", HeaderIdempotencyKey,
			"this Idempotency-Key was used with a different request; use a new key"))
		return
	case idempotency.OtherCaller:
		httpx.Error(w, r, apierr.Param("idempotency_key_reused", HeaderIdempotencyKey,
			"this Idempotency-Key was used by another API key or user; use a new key"))
		return
	case idempotency.Resume:
		s.resume(w, r, st, sc, key, res.ResourceID, body)
		return
	}

	// Proceed: run the handler, then store or release the key. Bookkeeping uses a context
	// that survives a client disconnect so records are never left locked by a cancelled request.
	bg := context.WithoutCancel(ctx)
	cw := &captureWriter{ResponseWriter: w}
	finished := false
	defer func() {
		if !finished { // panic in the handler: nothing is known, let the next request decide
			s.releaseKey(bg, sc, key)
		}
	}()
	h.ServeHTTP(cw, r.WithContext(idempotency.WithKey(ctx, key)))
	finished = true
	status := cw.status
	if status == 0 {
		status = http.StatusOK
	}
	switch {
	case status >= 500 || releasable[status] || status == http.StatusConflict && (errorCode(cw.buf.Bytes()) == "idempotency_request_in_progress" ||
		cw.Header().Get("Retry-After") != ""): // a conflict that passes (a provider's delay): nothing was done
		// 5xx: release when no side effect was recorded (no resource attached); otherwise the
		// record stays in progress but unlocked, and the next request with this key resumes
		// with the resource's current state (04 §4.1.3).
		s.releaseKey(bg, sc, key)
	default:
		stored := cw.buf.Bytes()
		if cw.overflow || !json.Valid(stored) {
			stored = nil
		}
		resource := ""
		if status < 300 {
			resource = topLevelID(stored)
			stored = scrubStored(stored)
		}
		if err := s.cfg.Idempotency.Complete(bg, sc, key, status, stored, resource); err != nil {
			httpx.Logger(ctx).Error("idempotency: storing response failed", "error", err)
		}
	}
}

// hashTarget is the request target the idempotency hash covers. It is the path, plus, when
// the request has a query, the query and whether the caller may see unmasked customer data: a
// response can depend on both (expand[]=customer_pii), and a replay must only go to a caller who
// would have received the same response (a key without customers:read_pii replaying another
// caller's expanded customer gets idempotency_key_reused, not the personal data). Requests
// without a query hash as before, so records stored by older versions still replay.
func hashTarget(r *http.Request, p *auth.Principal) string {
	if r.URL.RawQuery == "" {
		return r.URL.Path
	}
	pii := "0"
	if p.Can(auth.ScopeCustomersPII) {
		pii = "1"
	}
	return r.URL.Path + "?" + r.URL.RawQuery + "\x00pii=" + pii
}

func (s *Server) releaseKey(ctx context.Context, sc db.Scope, key string) {
	if err := s.cfg.Idempotency.Release(ctx, sc, key); err != nil {
		s.log.Error("idempotency: release failed", "error", err)
	}
	if err := s.cfg.Idempotency.Unlock(ctx, sc, key); err != nil {
		s.log.Error("idempotency: unlock failed", "error", err)
	}
}

// writeStored replays a stored response.
func writeStored(w http.ResponseWriter, status int, body []byte) {
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set(HeaderReplayed, "true")
	if len(body) == 0 {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
	if body[len(body)-1] != '\n' {
		_, _ = w.Write([]byte("\n"))
	}
}

// resume answers a retry whose earlier request created resourceID but never stored its
// response (crash, or 5xx after a side effect). The resource's current state is returned;
// once its outcome is final it becomes the key's stored result.
func (s *Server) resume(w http.ResponseWriter, r *http.Request, st *reqState, sc db.Scope, key, resourceID string, body []byte) {
	ctx := r.Context()
	if s.cfg.Payments != nil && strings.HasPrefix(resourceID, "pay_") && createConfirms(r, body) {
		// 03 §3.9: a create-and-confirm that stopped after committing the payment but before
		// routing is reprocessed by the retry. The request hash matched, so body is the
		// original request.
		if _, err := s.cfg.Payments.ResumeCreate(ctx, sc, resourceID); err != nil {
			httpx.Error(w, r, err)
			return
		}
	}
	obj, final, err := s.resolveResource(ctx, sc, resourceID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if obj == nil {
		e := apierr.New("idempotency_request_in_progress", "the outcome of the request with this Idempotency-Key is not known yet; retry shortly")
		e.RetryAfter = 1
		httpx.Error(w, r, e)
		return
	}
	out, err := json.Marshal(obj)
	if err != nil {
		httpx.Error(w, r, apierr.Internal(err))
		return
	}
	if final {
		if err := s.cfg.Idempotency.Complete(context.WithoutCancel(ctx), sc, key, http.StatusOK, out, resourceID); err != nil {
			httpx.Logger(ctx).Error("idempotency: storing resumed response failed", "error", err)
		}
	}
	st.replayed = true
	writeStored(w, http.StatusOK, out)
}

// createConfirms reports whether r is a payment create that asked for confirmation (confirm
// defaults to true).
func createConfirms(r *http.Request, body []byte) bool {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/payments" {
		return false
	}
	var v struct {
		Confirm *bool `json:"confirm"`
	}
	if json.Unmarshal(body, &v) != nil {
		return false
	}
	return v.Confirm == nil || *v.Confirm
}

// resolveResource renders a resource for resume. nil means "unknown resource type".
func (s *Server) resolveResource(ctx context.Context, sc db.Scope, id string) (any, bool, error) {
	prefix := id
	if i := strings.Index(id, "_"); i > 0 {
		prefix = id[:i+1]
	}
	if fn := s.cfg.ResumeResolvers[prefix]; fn != nil {
		return fn(ctx, sc, id)
	}
	if s.cfg.Payments == nil {
		return nil, false, nil
	}
	switch prefix {
	case "pay_":
		o, err := s.cfg.Payments.Get(ctx, sc, id, paymentsExpandNone)
		if err != nil {
			return nil, false, err
		}
		if o.Status == "created" || o.Status == "processing" || o.OutcomeUncertain {
			// While the outcome is unknown the replay shows the payment as processing with an
			// uncertain outcome (04 §4.1.3) and nothing is stored yet.
			c := *o
			if c.Status == "created" {
				c.Status = "processing"
			}
			c.OutcomeUncertain = true
			return c, false, nil
		}
		return o, true, nil
	case "rfd_":
		o, err := s.cfg.Payments.GetRefund(ctx, sc, id)
		if err != nil {
			return nil, false, err
		}
		final := o.Status != "pending" && o.Status != "processing" && o.Status != "unknown"
		return o, final, nil
	case "mdt_":
		o, err := s.cfg.Payments.GetMandate(ctx, sc, id)
		if err != nil {
			return nil, false, err
		}
		return o, true, nil
	}
	return nil, false, nil
}

// errorCode extracts error.code of an error response.
func errorCode(b []byte) string {
	var v struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(b, &v)
	return v.Error.Code
}

// topLevelID extracts the "id" of a JSON object response.
func topLevelID(b []byte) string {
	if len(b) == 0 || b[0] != '{' {
		return ""
	}
	var v struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(b, &v) != nil || len(v.ID) > 80 {
		return ""
	}
	return v.ID
}

// captureWriter tees the response to the client and a bounded buffer.
type captureWriter struct {
	http.ResponseWriter
	status   int
	buf      bytes.Buffer
	overflow bool
}

func (c *captureWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *captureWriter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	if !c.overflow {
		if c.buf.Len()+len(p) > maxStoredResponse {
			c.overflow = true
			c.buf.Reset()
		} else {
			c.buf.Write(p)
		}
	}
	return c.ResponseWriter.Write(p)
}

func (c *captureWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (c *captureWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// unreplayableFields are top-level response fields that are shown once and never stored for
// replay: API key secrets (REQ-AUTH-001 "shown once"), invitation links and checkout session
// client secrets (the session stores only a hash of its secret; a stored response would keep a
// usable one in plaintext). A replay returns the object without them, and a "url" that embeds
// the client secret loses its query; the client that lost the original response rolls the
// key, re-sends the invitation or creates a new checkout session instead.
var unreplayableFields = []string{"secret", "invite_url", "client_secret"}

// secretQuery marks a URL that carries a checkout client secret.
const secretQuery = "client_secret="

// secretURLObjects are objects whose "url" carries a secret in its query under another name (a
// customer portal session's ?token=, of which only a hash is stored).
var secretURLObjects = []string{"customer_portal_session"}

// scrubStored removes unreplayableFields from a stored JSON object response.
func scrubStored(b []byte) []byte {
	if len(b) == 0 || b[0] != '{' {
		return b
	}
	found := bytes.Contains(b, []byte(secretQuery))
	for _, o := range secretURLObjects {
		if bytes.Contains(b, []byte(`"`+o+`"`)) {
			found = true
		}
	}
	for _, f := range unreplayableFields {
		if bytes.Contains(b, []byte(`"`+f+`"`)) {
			found = true
		}
	}
	if !found {
		return b
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return b
	}
	changed := false
	for _, f := range unreplayableFields {
		if _, ok := m[f]; ok {
			delete(m, f)
			changed = true
		}
	}
	var u, object string
	if raw, ok := m["object"]; ok {
		_ = json.Unmarshal(raw, &object)
	}
	if raw, ok := m["url"]; ok && json.Unmarshal(raw, &u) == nil && (strings.Contains(u, secretQuery) || slices.Contains(secretURLObjects, object)) {
		if i := strings.IndexByte(u, '?'); i >= 0 {
			u = u[:i]
		}
		m["url"], _ = json.Marshal(u)
		changed = true
	}
	if !changed {
		return b
	}
	out, err := json.Marshal(m)
	if err != nil {
		return b
	}
	return out
}
