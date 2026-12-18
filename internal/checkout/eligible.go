package checkout

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/routing"
)

// Bank is a net banking bank in eligible_methods.
type Bank struct {
	Code string `json:"code"`
	Name string `json:"name"`
	// Available is false when every connection offering the bank has an open breaker: the bank
	// is shown as temporarily unavailable rather than hidden (10 §10.9).
	Available bool `json:"available"`
}

// EligibleMethod is one entry of eligible_methods (IMPLEMENTATION_NOTES §6, §9).
type EligibleMethod struct {
	Type  string   `json:"type"`
	Flows []string `json:"flows"`
	Banks []Bank   `json:"banks,omitempty"`
	// Providers lists wallet / BNPL providers the eligible connections declare.
	Providers []string `json:"providers,omitempty"`
}

// bankNames maps PayMesh bank codes (IFSC bank prefix, 10 §10.4) to display names. Unknown
// codes are shown as the code.
var bankNames = map[string]string{
	"AUBL": "AU Small Finance Bank", "BARB": "Bank of Baroda", "BKID": "Bank of India", "CBIN": "Central Bank of India",
	"CIUB": "City Union Bank", "CNRB": "Canara Bank", "CSBK": "CSB Bank", "DBSS": "DBS Bank India", "DCBL": "DCB Bank",
	"FDRL": "Federal Bank", "HDFC": "HDFC Bank", "ICIC": "ICICI Bank", "IDFB": "IDFC FIRST Bank", "IDIB": "Indian Bank",
	"INDB": "IndusInd Bank", "IOBA": "Indian Overseas Bank", "JAKA": "Jammu & Kashmir Bank", "KARB": "Karnataka Bank",
	"KKBK": "Kotak Mahindra Bank", "KVBL": "Karur Vysya Bank", "MAHB": "Bank of Maharashtra", "PSIB": "Punjab & Sind Bank",
	"PUNB": "Punjab National Bank", "RATN": "RBL Bank", "SBIN": "State Bank of India", "SIBL": "South Indian Bank",
	"TMBL": "Tamilnad Mercantile Bank", "UBIN": "Union Bank of India", "UCBA": "UCO Bank", "UTIB": "Axis Bank",
	"YESB": "Yes Bank",
}

// commonBanks is offered when no eligible connection declares a bank list.
var commonBanks = []string{"SBIN", "HDFC", "ICIC", "UTIB", "KKBK", "PUNB", "BARB", "YESB", "IDFB", "INDB", "UBIN", "CNRB"}

func bankName(code string) string {
	if n, ok := bankNames[code]; ok {
		return n
	}
	return code
}

// eligQuery selects eligible methods. Amount 0 means "any amount" (amount limits ignored).
type eligQuery struct {
	// AllowCollect is the tenant's upi_collect_enabled setting (10 §10.2.4).
	AllowCollect bool
	Amount       int64
	Currency     string
	ConnectionID string // only this connection (test payment)
	// Pinned: only this connection, as it takes customers' payments (a split payment, captured at its
	// recipients' connection).
	Pinned string
}

type eligEntry struct {
	methods []EligibleMethod
	expires time.Time
}

// eligibleMethods returns the methods for which at least one eligible, healthy connection
// exists for the amount and currency (10 §10.9), using the routing hard-eligibility filter
// (06 §6.4) and the breaker states. The result is in DefaultMethodOrder and cached briefly
// because the public session endpoint is polled.
func (s *Service) eligibleMethods(ctx context.Context, sc db.Scope, q eligQuery) ([]EligibleMethod, error) {
	if t, err := s.tenants.Get(ctx, sc.TenantID); err == nil {
		q.AllowCollect = t.Settings.UPICollectEnabled
	} else {
		return nil, err
	}
	key := fmt.Sprintf("%s|%s|%d|%s|%t|%s|%s", sc.TenantID, sc.Environment, q.Amount, q.Currency, q.AllowCollect, q.ConnectionID, q.Pinned)
	now := s.now()
	if s.eligTTL > 0 {
		s.eligMu.Lock()
		e, ok := s.elig[key]
		s.eligMu.Unlock()
		if ok && now.Before(e.expires) {
			return e.methods, nil
		}
	}
	var conns []*registry.Conn
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		conns, err = s.registry.ListScope(ctx, tx, sc)
		return err
	})
	if err != nil {
		return nil, err
	}
	if q.ConnectionID != "" {
		conns = slices.DeleteFunc(conns, func(c *registry.Conn) bool { return c.ID != q.ConnectionID })
	}
	if q.Pinned != "" {
		conns = slices.DeleteFunc(conns, func(c *registry.Conn) bool { return c.ID != q.Pinned })
	}
	infos := s.registry.RoutingInfo(ctx, conns)
	if q.ConnectionID != "" {
		payments.AllowTest(infos, q.ConnectionID)
	}
	var health map[string]map[sdk.MethodType]routing.HealthEntry
	if s.health != nil {
		health, _ = s.health.RoutingSnapshot()
	}
	out := computeEligible(conns, infos, health, sc.Environment, q, now)
	if s.eligTTL > 0 {
		s.eligMu.Lock()
		if len(s.elig) > 10000 {
			s.elig = map[string]eligEntry{}
		}
		s.elig[key] = eligEntry{methods: out, expires: now.Add(s.eligTTL)}
		s.eligMu.Unlock()
	}
	return out, nil
}

// computeEligible is the pure part of eligibleMethods.
func computeEligible(conns []*registry.Conn, infos []routing.ConnectionInfo, health map[string]map[sdk.MethodType]routing.HealthEntry,
	env string, q eligQuery, now time.Time) []EligibleMethod {
	types := make([]sdk.MethodType, 0, len(sdk.AllMethodTypes))
	for _, t := range DefaultMethodOrder {
		types = append(types, sdk.MethodType(t))
	}
	for _, t := range sdk.AllMethodTypes {
		if !slices.Contains(types, t) {
			types = append(types, t)
		}
	}
	var out []EligibleMethod
	for _, t := range types {
		var flows, providers []string
		banks := map[string]bool{}
		var bankOrder []string
		healthyAny := false
		for i, ci := range infos {
			if q.Amount == 0 { // "any amount": ignore amount limits
				ci.Limits = nil
				ci.Caps.Limits = nil
			}
			rc := routing.Context{Environment: sdk.Environment(env), Amount: q.Amount, Currency: q.Currency, MethodType: t, Now: now}
			if routing.Eligible(ci, rc, nil, nil, false) != "" {
				continue
			}
			healthy := breakerAllows(health[ci.ID][t])
			if healthy {
				healthyAny = true
			}
			enabled := ci.EnabledMethods[t]
			for _, mc := range ci.Caps.Methods {
				if mc.Type != t {
					continue
				}
				if healthy {
					for _, f := range mc.Flows {
						if len(enabled) > 0 && !slices.Contains(enabled, f) {
							continue
						}
						// UPI collect is restricted (10 §10.2.4): offered only when the tenant
						// enabled it (upi_collect_enabled) and the connection enables the flow
						// explicitly.
						if t == sdk.MethodUPI && f == "collect" && (!q.AllowCollect || !slices.Contains(enabled, "collect")) {
							continue
						}
						rc.Flow = f
						if routing.Eligible(ci, rc, nil, nil, false) == "" && !slices.Contains(flows, f) {
							flows = append(flows, f)
						}
					}
				}
				if t == sdk.MethodNetbanking {
					for _, b := range mc.Banks {
						if _, seen := banks[b]; !seen {
							bankOrder = append(bankOrder, b)
						}
						banks[b] = banks[b] || healthy
					}
				}
				if healthy && t == sdk.MethodWallet {
					providers = appendNew(providers, mc.Wallets...)
				}
			}
			if healthy && i < len(conns) {
				switch t {
				case sdk.MethodWallet:
					providers = appendNew(providers, settingList(conns[i], "wallets")...)
				case sdk.MethodBNPL:
					providers = appendNew(providers, settingList(conns[i], "bnpl_providers")...)
				}
			}
		}
		if !healthyAny {
			continue
		}
		if t == sdk.MethodUPI {
			flows = orderedFlows(flows, []string{"intent", "qr", "collect"})
		}
		if flows == nil {
			flows = []string{}
		}
		if t == sdk.MethodNetbanking && len(bankOrder) == 0 {
			// The connections accept any normalized bank code but declare no list: offer the
			// common retail banks (the adapter maps PayMesh codes to its own, 10 §10.4).
			for _, code := range commonBanks {
				bankOrder, banks[code] = append(bankOrder, code), true
			}
		}
		em := EligibleMethod{Type: string(t), Flows: flows, Providers: providers}
		for _, code := range bankOrder {
			em.Banks = append(em.Banks, Bank{Code: code, Name: bankName(code), Available: banks[code]})
		}
		if t == sdk.MethodNetbanking && len(em.Banks) > 0 {
			slices.SortStableFunc(em.Banks, func(a, b Bank) int { return strings.Compare(a.Name, b.Name) })
		}
		out = append(out, em)
	}
	if out == nil {
		out = []EligibleMethod{}
	}
	return out
}

// breakerAllows reports whether a breaker state admits new payments (06 §6.7).
func breakerAllows(h routing.HealthEntry) bool {
	return h.State != routing.HealthOpen && h.State != routing.HealthForcedOpen
}

func orderedFlows(flows, pref []string) []string {
	out := make([]string, 0, len(flows))
	for _, f := range pref {
		if slices.Contains(flows, f) {
			out = append(out, f)
		}
	}
	for _, f := range flows {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

func appendNew(xs []string, add ...string) []string {
	for _, a := range add {
		a = strings.TrimSpace(a)
		if a != "" && !slices.Contains(xs, a) {
			xs = append(xs, a)
		}
	}
	return xs
}

// settingList reads a connection setting holding a list: a JSON array, a JSON-encoded array
// string or a comma-separated string.
func settingList(c *registry.Conn, key string) []string {
	v, ok := c.Settings[key]
	if !ok || v == nil {
		return nil
	}
	switch t := v.(type) {
	case []any:
		var out []string
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		var arr []string
		if json.Unmarshal([]byte(t), &arr) == nil {
			return arr
		}
		return strings.Split(t, ",")
	}
	return nil
}

// filterAllowed keeps the eligible methods the session allows, in the session's method order.
func filterAllowed(all []EligibleMethod, allowed, order []string) []EligibleMethod {
	out := make([]EligibleMethod, 0, len(all))
	rank := func(t string) int {
		if i := slices.Index(order, t); i >= 0 {
			return i
		}
		if i := slices.Index(DefaultMethodOrder, t); i >= 0 {
			return len(order) + i
		}
		return len(order) + len(DefaultMethodOrder)
	}
	for _, m := range all {
		if len(allowed) == 0 || slices.Contains(allowed, m.Type) {
			out = append(out, m)
		}
	}
	slices.SortStableFunc(out, func(a, b EligibleMethod) int { return rank(a.Type) - rank(b.Type) })
	return out
}

func findMethod(ms []EligibleMethod, t string) *EligibleMethod {
	for i := range ms {
		if ms[i].Type == t {
			return &ms[i]
		}
	}
	return nil
}
