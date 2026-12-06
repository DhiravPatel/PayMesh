package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

// Time renders an RFC 3339 UTC timestamp with millisecond precision (04 §4.1).
type Time time.Time

// MarshalJSON implements json.Marshaler.
func (t Time) MarshalJSON() ([]byte, error) {
	return []byte(`"` + time.Time(t).UTC().Format("2006-01-02T15:04:05.000Z07:00") + `"`), nil
}

func tptr(t *time.Time) *Time {
	if t == nil {
		return nil
	}
	v := Time(*t)
	return &v
}

// principal returns the caller or an authentication error.
func principal(r *http.Request) (*auth.Principal, error) {
	p := httpx.Principal(r)
	if p == nil {
		return nil, apierr.New("authentication_required", "authentication required")
	}
	return p, nil
}

// requireAny passes when the caller holds any of the scopes.
func requireAny(r *http.Request, scopes ...string) error {
	p := httpx.Principal(r)
	for _, s := range scopes {
		if p != nil && p.Can(s) {
			return nil
		}
	}
	if p == nil {
		return apierr.New("authentication_required", "authentication required")
	}
	return apierr.New("permission_denied", "this key or role lacks the %s scope", strings.Join(scopes, " or "))
}

// requireMerchant rejects checkout-client and publishable principals on merchant routes.
func requireMerchant(r *http.Request) (*auth.Principal, error) {
	p, err := principal(r)
	if err != nil {
		return nil, err
	}
	if p.Kind == auth.KindCheckout || p.KeyKind == "publishable" {
		return nil, apierr.New("permission_denied", "this credential cannot access the merchant API")
	}
	return p, nil
}

// auditEvent builds an audit event attributed to the request's principal.
func auditEvent(r *http.Request, action, objType, objID string, details map[string]any) audit.Event {
	e := audit.Event{Action: action, ObjectType: objType, ObjectID: objID, Details: details,
		RequestID: httpx.RequestID(r.Context()), ActorType: audit.ActorSystem}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		e.IP = ip.String()
	}
	if p := httpx.Principal(r); p != nil {
		e.TenantID, e.Environment = p.TenantID, p.Environment
		e.ActorType, e.ActorID = p.ActorType(), p.ActorID()
	}
	return e
}

// audit writes an audit event in its own transaction after a change committed elsewhere (the
// engines own their transactions). A failure is logged, never surfaced: the change itself
// already happened. Changes made by this package write the event inside their own
// transaction instead (auditTx).
func (s *Server) audit(r *http.Request, action, objType, objID string, details map[string]any) {
	if s.cfg.DB == nil {
		return
	}
	e := auditEvent(r, action, objType, objID, details)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	err := s.cfg.DB.System(ctx, func(tx db.Tx) error {
		_, err := audit.Write(ctx, tx, e)
		return err
	})
	if err != nil {
		httpx.Logger(r.Context()).Error("audit write failed", "action", action, "error", err)
	}
}

// auditTx writes an audit event inside tx.
func auditTx(ctx context.Context, tx db.Tx, r *http.Request, action, objType, objID string, details map[string]any) error {
	_, err := audit.Write(ctx, tx, auditEvent(r, action, objType, objID, details))
	return err
}

// queryList returns a query parameter as a list (repeated or comma-separated).
func queryList(r *http.Request, name string) []string {
	var out []string
	for _, v := range r.URL.Query()[name] {
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

// parseTimeParam parses an RFC 3339 time or unix seconds query parameter.
func parseTimeParam(r *http.Request, name string) (*time.Time, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		t = t.UTC()
		return &t, nil
	}
	var n int64
	if err := json.Unmarshal([]byte(v), &n); err == nil && n > 0 {
		t := time.Unix(n, 0).UTC()
		return &t, nil
	}
	return nil, apierr.Invalid(name, "%s must be an RFC 3339 time or unix seconds", name)
}

// createdRange reads created[gte|gt|lt|lte] as a half-open [gte, lt) range.
func createdRange(r *http.Request) (gte, lt *time.Time, err error) {
	if gte, err = parseTimeParam(r, "created[gte]"); err != nil {
		return
	}
	if gte == nil {
		var gt *time.Time
		if gt, err = parseTimeParam(r, "created[gt]"); err != nil {
			return
		}
		if gt != nil {
			t := gt.Add(time.Microsecond)
			gte = &t
		}
	}
	if lt, err = parseTimeParam(r, "created[lt]"); err != nil {
		return
	}
	if lt == nil {
		var lte *time.Time
		if lte, err = parseTimeParam(r, "created[lte]"); err != nil {
			return
		}
		if lte != nil {
			t := lte.Add(time.Microsecond)
			lt = &t
		}
	}
	if gte != nil && lt != nil && !lt.After(*gte) {
		return nil, nil, apierr.Invalid("created", "the created range end is before its start")
	}
	return
}

// deleted is the response of DELETE endpoints that remove an object.
type deleted struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Deleted bool   `json:"deleted"`
}
