package webhooks

import (
	"net/http"
	"slices"
	"strings"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/httpx"
)

// eventReadScopes maps the resource of an event type (its first segment) to the scope that
// reads that resource through the API (x-paymesh-scopes of its GET operations). Events carry
// the object, so receiving or listing them is reading it: a restricted key with webhooks:write
// or events:read alone must not get every resource that way. A resource missing here is
// readable by nobody restricted (TestEventReadScopesCoverCatalogue keeps the map complete).
var eventReadScopes = map[string]string{
	"payment":                  auth.ScopePaymentsRead,
	"checkout_session":         auth.ScopePaymentsRead,
	"payment_link":             auth.ScopePaymentsRead,
	"payment_page_order":       auth.ScopePaymentsRead,
	"batch":                    auth.ScopePaymentsRead,
	"qr_code":                  auth.ScopePaymentsRead,
	"virtual_account":          auth.ScopePaymentsRead,
	"transfer":                 auth.ScopePaymentsRead,
	"transfer_plan":            auth.ScopePaymentsRead,
	"refund_transfer_reversal": auth.ScopePaymentsRead,
	"invoice":                  auth.ScopePaymentsRead,
	"credit_note":              auth.ScopePaymentsRead,
	"refund":                   auth.ScopeRefundsRead,
	"mandate":                  auth.ScopeMandatesRead,
	"subscription":             auth.ScopeMandatesRead,
	"subscription_charge":      auth.ScopeMandatesRead,
	"dispute":                  auth.ScopeDisputesRead,
	"customer":                 auth.ScopeCustomersRead,
	"payment_method":           auth.ScopeCustomersRead,
	"connection":               auth.ScopeConnectionsRead,
	"reconciliation":           auth.ScopeReconRead,
	"settlement":               auth.ScopeReconRead,
}

// eventReadScope returns the scope that reads events of type t ("" when none is known).
func eventReadScope(t string) string {
	res, _, _ := strings.Cut(t, ".")
	return eventReadScopes[res]
}

// canReadEventType reports whether p may read events of type t.
func canReadEventType(p *auth.Principal, t string) bool {
	sc := eventReadScope(t)
	return sc != "" && p.Can(sc)
}

// readableEventTypes returns the catalogue types p may read, or nil when p may read them all
// (no filter needed).
func readableEventTypes(p *auth.Principal) []string {
	var out []string
	all := true
	for _, t := range EventTypes {
		if canReadEventType(p, t) {
			out = append(out, t)
		} else {
			all = false
		}
	}
	if all {
		return nil
	}
	if out == nil {
		out = []string{}
	}
	return out
}

// readableClause renders the SQL restricting events to the types the caller may read ("" when
// it may read them all).
func readableClause(p *auth.Principal, args *[]any) string {
	allowed := readableEventTypes(p)
	if allowed == nil {
		return ""
	}
	*args = append(*args, allowed)
	return " AND type = ANY($" + itoa(len(*args)) + ")"
}

// requireReadablePatterns refuses a subscription list that matches an event type whose resource
// the caller cannot read: "*" needs every read scope, "payment.*" payments:read.
func requireReadablePatterns(r *http.Request, patterns []string) error {
	p := httpx.Principal(r)
	var missing []string
	for _, t := range EventTypes {
		if !MatchEvent(patterns, t) || canReadEventType(p, t) {
			continue
		}
		sc := eventReadScope(t)
		if sc == "" {
			sc = t
		}
		if !slices.Contains(missing, sc) {
			missing = append(missing, sc)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return apierr.New("permission_denied", "this key or role lacks the %s scope needed to receive these events; subscribe only to the events of resources it can read",
		strings.Join(missing, ", "))
}

// requireReadableEvent refuses an event whose resource the caller cannot read.
func requireReadableEvent(r *http.Request, t string) error {
	if canReadEventType(httpx.Principal(r), t) {
		return nil
	}
	sc := eventReadScope(t)
	if sc == "" {
		sc = "read"
	}
	return apierr.New("permission_denied", "this key or role lacks the %s scope needed to read %s events", sc, t)
}
