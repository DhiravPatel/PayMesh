package routing

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"

	"github.com/paymesh/paymesh/internal/stamp"
)

// Context is the payment context routed (06 §6.3.1 fields). It must not contain secrets.
type Context struct {
	PaymentID       string            `json:"payment_id"`
	Environment     sdk.Environment   `json:"environment"`
	Amount          int64             `json:"amount"`
	Currency        string            `json:"currency"`
	MethodType      sdk.MethodType    `json:"method_type"`
	Flow            string            `json:"flow,omitempty"`
	CardNetwork     string            `json:"card_network,omitempty"`
	CardCountry     string            `json:"card_issuer_country,omitempty"`
	CardType        string            `json:"card_type,omitempty"`
	CardBIN         string            `json:"card_bin,omitempty"`
	BankCode        string            `json:"bank_code,omitempty"`
	WalletProvider  string            `json:"wallet_provider,omitempty"`
	CustomerID      string            `json:"-"` // personal: never stored
	CustomerSegment string            `json:"-"`
	Metadata        map[string]string `json:"-"`
	Now             time.Time         `json:"now"`
	TimeZone        string            `json:"time_zone,omitempty"`
	IsRecurring     bool              `json:"is_recurring,omitempty"`
	IsMandateExec   bool              `json:"is_mandate_execution,omitempty"`
	Channel         string            `json:"channel,omitempty"`
	CaptureManual   bool              `json:"capture_manual,omitempty"`
	NeedsMandate    bool              `json:"needs_mandate,omitempty"`
	NeedsSaveMethod bool              `json:"needs_save_method,omitempty"`
	// TokenConnectionID constrains routing to the connection of a non-portable saved token.
	TokenConnectionID string `json:"token_connection_id,omitempty"`
	// MandateConnectionID binds mandate executions to the mandate's connection.
	MandateConnectionID string   `json:"mandate_connection_id,omitempty"`
	ForcedConnectionID  string   `json:"forced_connection_id,omitempty"`
	Exclude             []string `json:"exclude,omitempty"`
	// PreviouslyFailed: connections of failed attempts of this payment (rule 11).
	PreviouslyFailed []string `json:"previously_failed,omitempty"`
}

// Field implements Resolver for routing conditions.
func (c Context) Field(name string) (any, bool, bool) {
	str := func(s string) (any, bool, bool) { return s, s != "", false }
	switch name {
	case "amount":
		return c.Amount, true, false
	case "currency":
		return str(c.Currency)
	case "payment_method.type":
		return str(string(c.MethodType))
	case "payment_method.flow":
		return str(c.Flow)
	case "card.network":
		return str(c.CardNetwork)
	case "card.issuer_country":
		return str(c.CardCountry)
	case "card.type":
		return str(c.CardType)
	case "card.bin":
		return str(c.CardBIN)
	case "netbanking.bank_code":
		return str(c.BankCode)
	case "wallet.provider":
		return str(c.WalletProvider)
	case "customer.id":
		return str(c.CustomerID)
	case "customer.segment":
		return str(c.CustomerSegment)
	case "time.hour_local", "time.weekday":
		loc := time.UTC
		if c.TimeZone != "" {
			if l, err := time.LoadLocation(c.TimeZone); err == nil {
				loc = l
			}
		}
		t := c.Now.In(loc)
		if name == "time.hour_local" {
			return int64(t.Hour()), true, false
		}
		return int64(t.Weekday()), true, false
	case "is_recurring":
		return c.IsRecurring, true, false
	case "is_mandate_execution":
		return c.IsMandateExec, true, false
	case "channel":
		return str(c.Channel)
	}
	if k, ok := strings.CutPrefix(name, "metadata."); ok {
		v, present := c.Metadata[k]
		return v, present, false
	}
	return nil, false, false
}

// InList is not used by routing conditions.
func (Context) InList(string, any) (bool, bool) { return false, false }

// FeeRule is a merchant-entered fee schedule row (06 §6.6).
type FeeRule struct {
	Method     sdk.MethodType `json:"method"`
	Network    string         `json:"network,omitempty"`
	CardType   string         `json:"card_type,omitempty"`
	Country    string         `json:"issuer_country,omitempty"`
	MinAmount  int64          `json:"min_amount,omitempty"`
	MaxAmount  int64          `json:"max_amount,omitempty"`
	PercentBPS int64          `json:"percent_bps"`
	Fixed      int64          `json:"fixed"`
	TaxBPS     int64          `json:"tax_bps,omitempty"`
	Currency   string         `json:"currency,omitempty"`
}

// EstimateFee computes floor(amount×bps/10000)+fixed plus floor(fee×tax_bps/10000) using
// integer arithmetic (06 §6.6). The most specific matching rule wins. ok=false when no rule
// matches (cost unknown).
func EstimateFee(rules []FeeRule, c Context) (fee int64, ok bool) {
	best, bestScore := -1, -1
	for i, r := range rules {
		if r.Method != "" && r.Method != c.MethodType {
			continue
		}
		if r.Currency != "" && !strings.EqualFold(r.Currency, c.Currency) {
			continue
		}
		if r.Network != "" && !strings.EqualFold(r.Network, c.CardNetwork) {
			continue
		}
		if r.CardType != "" && !strings.EqualFold(r.CardType, c.CardType) {
			continue
		}
		if r.Country != "" && !strings.EqualFold(r.Country, c.CardCountry) {
			continue
		}
		if (r.MinAmount > 0 && c.Amount < r.MinAmount) || (r.MaxAmount > 0 && c.Amount > r.MaxAmount) {
			continue
		}
		score := 0
		for _, set := range []bool{r.Method != "", r.Network != "", r.CardType != "", r.Country != "", r.Currency != "", r.MinAmount > 0 || r.MaxAmount > 0} {
			if set {
				score++
			}
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return 0, false
	}
	r := rules[best]
	base := mulDivFloor(c.Amount, r.PercentBPS, 10000) + r.Fixed
	return base + mulDivFloor(base, r.TaxBPS, 10000), true
}

// mulDivFloor computes floor(a*b/d) without overflow for the value ranges used (≤ 10^15 × 10^4).
func mulDivFloor(a, b, d int64) int64 {
	hi, lo := bitsMul(uint64(a), uint64(b))
	q, _ := bitsDiv(hi, lo, uint64(d))
	return int64(q)
}

// ConnectionInfo is the routing view of a provider connection (registry snapshot).
type ConnectionInfo struct {
	ID                string                         `json:"id"`
	AdapterCode       string                         `json:"adapter_code"`
	Environment       sdk.Environment                `json:"environment"`
	Status            string                         `json:"status"`          // active|disabled_for_new_payments|disabled
	EnabledMethods    map[sdk.MethodType][]string    `json:"enabled_methods"` // merchant-enabled methods → flows (empty = all declared flows)
	Currencies        []string                       `json:"currencies"`
	Limits            map[sdk.MethodType]AmountLimit `json:"limits,omitempty"`
	Fees              []FeeRule                      `json:"fees,omitempty"`
	AllowExperimental bool                           `json:"allow_experimental,omitempty"`
	Caps              sdk.Capabilities               `json:"capabilities"`
	Maintenance       []Window                       `json:"maintenance,omitempty"`
	Order             int                            `json:"order"` // creation order for all_eligible
}

// AmountLimit bounds amounts per method on a connection.
type AmountLimit struct {
	MinAmount int64 `json:"min_amount,omitempty"`
	MaxAmount int64 `json:"max_amount,omitempty"`
}

// Window is a merchant-defined maintenance window.
type Window struct {
	Start stamp.Time `json:"start"`
	End   stamp.Time `json:"end"`
}

// Health states (06 §6.7).
const (
	HealthClosed       = "closed"
	HealthHalfOpen     = "half_open"
	HealthOpen         = "open"
	HealthForcedOpen   = "forced_open"
	HealthForcedClosed = "forced_closed"
	HealthDegraded     = "degraded"
)

// HealthEntry is the breaker state of one (connection, method).
type HealthEntry struct {
	State string    `json:"state"`
	Since time.Time `json:"since,omitempty"`
	// Probe: this payment tries a half-open or degraded connection in its normal place.
	Probe bool `json:"probe,omitempty"`
}

// SegmentStats feed success-rate routing.
type SegmentStats struct {
	Successes  float64 `json:"successes"`
	Failures   float64 `json:"failures"`
	LatencyP95 float64 `json:"latency_p95_ms,omitempty"`
}

// Counter is today's routed volume on a connection (caps): the attempts, and their amount in the
// payment's currency.
type Counter struct {
	Count  int64 `json:"count"`
	Amount int64 `json:"amount"`
}

// Snapshot is everything external the evaluation depends on. Stored with each decision so
// `paymesh routing replay` reproduces it (REQ-RTE-001).
type Snapshot struct {
	Connections []ConnectionInfo                          `json:"connections"`
	Health      map[string]map[sdk.MethodType]HealthEntry `json:"health,omitempty"`
	Stats       map[string]SegmentStats                   `json:"stats,omitempty"` // key: connection|method
	Counters    map[string]Counter                        `json:"counters,omitempty"`
	// StickyConnection is the connection of the customer's last successful payment within TTL.
	StickyConnection string `json:"sticky_connection,omitempty"`
	// StickyAt is when that payment succeeded (absent in records of older versions).
	StickyAt time.Time `json:"sticky_at,omitzero"`
	// Enterprise features enabled (hybrid, adaptive).
	Enterprise bool `json:"enterprise,omitempty"`
}

// CandidateOut is one ranked candidate in a decision.
type CandidateOut struct {
	ConnectionID string   `json:"connection_id"`
	Provider     string   `json:"provider"`
	Rank         int      `json:"rank"`
	Health       string   `json:"health"`
	EstimatedFee *int64   `json:"estimated_fee,omitempty"`
	Score        *float64 `json:"score,omitempty"`
}

// Exclusion is an excluded connection with reason code (06 §6.4).
type Exclusion struct {
	ConnectionID string      `json:"connection_id"`
	Reason       string      `json:"reason"`
	Since        *stamp.Time `json:"since,omitempty"`
}

// Decision is the routing decision record (06 §6.11), without storage IDs.
type Decision struct {
	PolicyID        string         `json:"policy_id,omitempty"`
	PolicyVersion   int            `json:"policy_version,omitempty"`
	MatchedRule     string         `json:"matched_rule,omitempty"`
	Strategy        string         `json:"strategy"`
	Candidates      []CandidateOut `json:"candidates"`
	Excluded        []Exclusion    `json:"excluded"`
	RandomDraw      *float64       `json:"random_draw"`
	ForcedByRequest bool           `json:"forced_by_request,omitempty"`
	MaxAttempts     int            `json:"max_attempts"`
	Notes           []string       `json:"notes,omitempty"`
	// ConditionResults records matched/not-matched for leaves on personal fields (REQ-RTE-003).
	ConditionResults map[string]bool `json:"condition_results,omitempty"`
}

// Exclusion reason codes.
const (
	ReasonEnvironmentMismatch  = "environment_mismatch"
	ReasonConnectionDisabled   = "connection_disabled"
	ReasonMethodNotSupported   = "method_not_supported"
	ReasonCurrencyUnsupported  = "currency_not_supported"
	ReasonAmountOutOfRange     = "amount_out_of_range"
	ReasonCapabilityUnverified = "capability_unverified"
	ReasonCapabilityMissing    = "capability_missing"
	ReasonTokenNotPortable     = "token_not_portable"
	ReasonMandateBound         = "mandate_bound"
	ReasonExcludedByRequest    = "excluded_by_request"
	ReasonPreviouslyFailed     = "previously_failed"
	ReasonCapReached           = "cap_reached"
	ReasonMaintenanceWindow    = "maintenance_window"
	ReasonBreakerOpen          = "breaker_open"
	ReasonNotInStrategy        = "not_in_strategy"
	ReasonNotForced            = "not_forced_by_request"
)

// Eligible applies the hard eligibility filter (06 §6.4) to one connection. It returns "" if
// eligible, else the exclusion reason. sameConnectionRetry allows rule 11 to pass.
func Eligible(c ConnectionInfo, ctx Context, strat *Strategy, counters map[string]Counter, sameConnectionRetry bool) string {
	if c.Environment != ctx.Environment {
		return ReasonEnvironmentMismatch
	}
	if c.Status != "active" {
		return ReasonConnectionDisabled
	}
	mc, ok := c.Caps.SupportsMethod(ctx.MethodType, ctx.Flow)
	if !ok {
		return ReasonMethodNotSupported
	}
	if flows, enabled := c.EnabledMethods[ctx.MethodType]; !enabled {
		return ReasonMethodNotSupported
	} else if len(flows) > 0 && ctx.Flow != "" && !slices.Contains(flows, ctx.Flow) {
		return ReasonMethodNotSupported
	}
	if !c.Caps.SupportsCurrency(ctx.Currency) || (len(c.Currencies) > 0 && !slices.Contains(c.Currencies, ctx.Currency)) {
		return ReasonCurrencyUnsupported
	}
	if l, ok := c.Limits[ctx.MethodType]; ok {
		if (l.MinAmount > 0 && ctx.Amount < l.MinAmount) || (l.MaxAmount > 0 && ctx.Amount > l.MaxAmount) {
			return ReasonAmountOutOfRange
		}
	}
	if l, ok := c.Caps.LimitFor(ctx.MethodType, ctx.Currency); ok {
		if (l.Min > 0 && ctx.Amount < l.Min) || (l.Max > 0 && ctx.Amount > l.Max) {
			return ReasonAmountOutOfRange
		}
	}
	if ctx.Environment == sdk.EnvLive && !c.AllowExperimental {
		m := mc.Verified
		if m == "" {
			m = sdk.MaturityExperimental
		}
		if !m.AtLeast(sdk.MaturityTestAccountVerified) {
			return ReasonCapabilityUnverified
		}
	}
	if ctx.CaptureManual && !c.Caps.Payment.ManualCapture {
		return ReasonCapabilityMissing
	}
	if ctx.NeedsMandate && (c.Caps.Mandates == nil || !c.Caps.Mandates.SetupWithPayment || !slices.Contains(c.Caps.Mandates.Methods, ctx.MethodType)) {
		return ReasonCapabilityMissing
	}
	if ctx.NeedsSaveMethod && !c.Caps.Payment.SaveMethod {
		return ReasonCapabilityMissing
	}
	if ctx.TokenConnectionID != "" && ctx.TokenConnectionID != c.ID {
		return ReasonTokenNotPortable
	}
	if ctx.MandateConnectionID != "" && ctx.MandateConnectionID != c.ID {
		return ReasonMandateBound
	}
	if slices.Contains(ctx.Exclude, c.ID) {
		return ReasonExcludedByRequest
	}
	if !sameConnectionRetry && slices.Contains(ctx.PreviouslyFailed, c.ID) {
		return ReasonPreviouslyFailed
	}
	if cp := strat.CapFor(c.ID); cp != (Cap{}) {
		cnt := counters[c.ID]
		if (cp.DailyCount > 0 && cnt.Count >= cp.DailyCount) || (cp.DailyAmount > 0 && cnt.Amount+ctx.Amount > cp.DailyAmount) {
			return ReasonCapReached
		}
	}
	for _, w := range c.Maintenance {
		if !ctx.Now.Before(w.Start.Time) && ctx.Now.Before(w.End.Time) {
			return ReasonMaintenanceWindow
		}
	}
	return ""
}

// Evaluate runs the routing pipeline (06 §6.2) except risk (stage 2 runs in the payment
// engine before routing). recorded is nil for live evaluation or the stored condition results
// for replay.
func Evaluate(ctx Context, pol *Policy, policyID string, policyVersion int, snap Snapshot, recorded map[string]bool) Decision {
	d := Decision{PolicyID: policyID, PolicyVersion: policyVersion, Excluded: []Exclusion{}, Candidates: []CandidateOut{}}
	conns := append([]ConnectionInfo(nil), snap.Connections...)
	sort.SliceStable(conns, func(i, j int) bool { return conns[i].Order < conns[j].Order })
	byID := map[string]ConnectionInfo{}
	for _, c := range conns {
		byID[c.ID] = c
	}

	// [3] Policy rules: first matching rule → strategy.
	ec := &evalCtx{r: ctx, recorded: recorded, record: map[string]bool{}}
	var strat *Strategy
	if pol != nil {
		for i := range pol.Rules {
			r := &pol.Rules[i]
			if r.When == nil || r.When.eval(ec, fmt.Sprintf("rules[%d].when", i)) == triTrue {
				strat, d.MatchedRule = &r.Strategy, r.ID
				break
			}
		}
		if strat == nil && pol.Fallback != nil {
			strat, d.MatchedRule = pol.Fallback, "fallback"
		}
	}
	if strat == nil { // no policy: all eligible by creation order
		strat = &Strategy{Type: StrategyPriority, Connections: ConnectionSet{All: true}}
		if d.MatchedRule == "" {
			d.MatchedRule = "default"
		}
	}
	if len(ec.record) > 0 {
		d.ConditionResults = ec.record
	}
	d.Strategy = strat.Type
	d.MaxAttempts = pol.MaxAttempts(strat.Type)
	sameConn := pol != nil && pol.Defaults.Failover.SameConnectionRetry

	// Candidate set from the strategy.
	var set []string
	if ctx.ForcedConnectionID != "" {
		d.ForcedByRequest = true
		set = []string{ctx.ForcedConnectionID}
	} else if strat.Connections.All || (len(strat.Connections.IDs) == 0 && len(strat.ConnectionIDs()) == 0) {
		for _, c := range conns {
			set = append(set, c.ID)
		}
	} else {
		set = strat.ConnectionIDs()
	}
	inSet := map[string]bool{}
	for _, id := range set {
		inSet[id] = true
	}
	// A mandate debit, or a saved card that only its own connection can charge, has exactly one
	// possible connection, and eligibility excludes every other (mandate_bound, token_not_portable).
	// The strategy therefore does not exclude that one either: a rule written after the customer
	// subscribed or saved the card would otherwise fail every later debit with no provider left.
	if b := cmp.Or(ctx.MandateConnectionID, ctx.TokenConnectionID); b != "" && ctx.ForcedConnectionID == "" && !inSet[b] {
		set = append(set, b)
		inSet[b] = true
	}

	// [1] Hard eligibility + [4] health filter.
	type cand struct {
		info   ConnectionInfo
		health string
		demote bool
	}
	var eligible []cand
	for _, c := range conns {
		if !inSet[c.ID] {
			if ctx.ForcedConnectionID != "" {
				d.Excluded = append(d.Excluded, Exclusion{ConnectionID: c.ID, Reason: ReasonNotForced})
			} else {
				d.Excluded = append(d.Excluded, Exclusion{ConnectionID: c.ID, Reason: ReasonNotInStrategy})
			}
			continue
		}
		if reason := Eligible(c, ctx, strat, snap.Counters, sameConn); reason != "" {
			d.Excluded = append(d.Excluded, Exclusion{ConnectionID: c.ID, Reason: reason})
			continue
		}
		h := HealthEntry{State: HealthClosed}
		if m, ok := snap.Health[c.ID]; ok {
			if e, ok := m[ctx.MethodType]; ok {
				h = e
			}
		}
		switch h.State {
		case HealthOpen, HealthForcedOpen:
			since := h.Since
			ex := Exclusion{ConnectionID: c.ID, Reason: ReasonBreakerOpen}
			if !since.IsZero() {
				ex.Since = stamp.Ptr(&since)
			}
			d.Excluded = append(d.Excluded, ex)
			continue
		case HealthHalfOpen:
			share := 0.05
			if pol != nil && pol.Defaults.HalfOpenShare > 0 {
				share = pol.Defaults.HalfOpenShare
			}
			// Deterministic admission: a limited share of traffic tries the half-open connection
			// first; the rest keeps it only as a late failover candidate.
			eligible = append(eligible, cand{c, h.State, !h.Probe && draw(ctx.PaymentID, "half_open:"+c.ID) >= share})
		case HealthDegraded:
			eligible = append(eligible, cand{c, h.State, !h.Probe})
		default:
			eligible = append(eligible, cand{c, h.State, false})
		}
	}
	for _, id := range set { // referenced but unknown connections
		if _, ok := byID[id]; !ok {
			d.Excluded = append(d.Excluded, Exclusion{ConnectionID: id, Reason: ReasonConnectionDisabled})
		}
	}

	// [5] Strategy ordering.
	ids := make([]string, len(eligible))
	for i, e := range eligible {
		ids[i] = e.info.ID
	}
	pos := func(id string) int {
		if i := slices.Index(set, id); i >= 0 {
			return i
		}
		return len(set) + byID[id].Order
	}
	fees := map[string]*int64{}
	for _, e := range eligible {
		if f, ok := EstimateFee(e.info.Fees, ctx); ok {
			fees[e.info.ID] = &f
		}
	}
	scores := map[string]*float64{}
	switch strat.Type {
	case StrategyWeighted:
		weights := strat.WeightsAt(ctx.Now)
		u := draw(ctx.PaymentID, "weighted:"+strconv.Itoa(policyVersion))
		d.RandomDraw = &u
		ids = weightedOrder(ids, weights, u)
	case StrategyLowestCost:
		sort.SliceStable(ids, func(i, j int) bool {
			fi, fj := fees[ids[i]], fees[ids[j]]
			switch {
			case fi != nil && fj != nil && *fi != *fj:
				return *fi < *fj
			case fi != nil && fj == nil:
				return true
			case fi == nil && fj != nil:
				return false
			}
			return pos(ids[i]) < pos(ids[j])
		})
	case StrategyBestSuccessRate:
		enough := true
		for _, id := range ids {
			s := snap.Stats[id+"|"+string(ctx.MethodType)]
			if s.Successes+s.Failures < 1000 { // REQ-RTE-020
				enough = false
			}
		}
		if !enough {
			d.Notes = append(d.Notes, "success_rate_insufficient_data_priority_order_used")
			sort.SliceStable(ids, func(i, j int) bool { return pos(ids[i]) < pos(ids[j]) })
		} else {
			for _, id := range ids {
				s := snap.Stats[id+"|"+string(ctx.MethodType)]
				lb := WilsonLowerBound(s.Successes, s.Successes+s.Failures)
				scores[id] = &lb
			}
			sort.SliceStable(ids, func(i, j int) bool {
				if *scores[ids[i]] != *scores[ids[j]] {
					return *scores[ids[i]] > *scores[ids[j]]
				}
				return pos(ids[i]) < pos(ids[j])
			})
		}
	case StrategyHybrid:
		hw := HybridWeights{Success: 1, Cost: 0.5, Latency: 0.25}
		if strat.HybridWeights != nil {
			hw = *strat.HybridWeights
		}
		var maxFee, maxLat float64 = 1, 1
		for _, id := range ids {
			if f := fees[id]; f != nil && float64(*f) > maxFee {
				maxFee = float64(*f)
			}
			if l := snap.Stats[id+"|"+string(ctx.MethodType)].LatencyP95; l > maxLat {
				maxLat = l
			}
		}
		for _, id := range ids {
			s := snap.Stats[id+"|"+string(ctx.MethodType)]
			sr := WilsonLowerBound(s.Successes, s.Successes+s.Failures)
			cost := 0.0
			if f := fees[id]; f != nil {
				cost = float64(*f) / maxFee
			}
			score := hw.Success*sr - hw.Cost*cost - hw.Latency*(s.LatencyP95/maxLat)
			score = math.Round(score*1e6) / 1e6
			scores[id] = &score
		}
		sort.SliceStable(ids, func(i, j int) bool {
			if *scores[ids[i]] != *scores[ids[j]] {
				return *scores[ids[i]] > *scores[ids[j]]
			}
			return pos(ids[i]) < pos(ids[j])
		})
	case StrategyFixed:
		sort.SliceStable(ids, func(i, j int) bool { return pos(ids[i]) < pos(ids[j]) })
		if len(ids) > 1 {
			ids = ids[:1]
		}
	default: // priority
		sort.SliceStable(ids, func(i, j int) bool { return pos(ids[i]) < pos(ids[j]) })
	}

	// Demote half-open (not admitted) and degraded connections after healthy ones.
	demoted := map[string]bool{}
	health := map[string]string{}
	for _, e := range eligible {
		demoted[e.info.ID] = e.demote
		health[e.info.ID] = e.health
	}
	sort.SliceStable(ids, func(i, j int) bool { return !demoted[ids[i]] && demoted[ids[j]] })

	// [6] Stickiness: keep the customer on their last successful connection.
	sticky, ttl := pol.sticky(strat)
	if sticky && (snap.StickyAt.IsZero() || snap.StickyAt.After(ctx.Now.Add(-ttl))) && snap.StickyConnection != "" && ctx.ForcedConnectionID == "" {
		if i := slices.Index(ids, snap.StickyConnection); i > 0 && !demoted[ids[i]] {
			id := ids[i]
			ids = append([]string{id}, slices.Delete(ids, i, i+1)...)
			d.Notes = append(d.Notes, "sticky_customer_connection")
		}
	}

	for rank, id := range ids {
		d.Candidates = append(d.Candidates, CandidateOut{ConnectionID: id, Provider: byID[id].AdapterCode,
			Rank: rank + 1, Health: health[id], EstimatedFee: fees[id], Score: scores[id]})
	}
	return d
}

// weightedOrder picks the first connection by weighted draw u ∈ [0,1) and orders the
// remainder by weight descending (06 §6.3.2).
func weightedOrder(ids []string, weights map[string]int, u float64) []string {
	var pool []string
	total := 0
	for _, id := range ids {
		if w := weights[id]; w > 0 {
			pool = append(pool, id)
			total += w
		}
	}
	if total == 0 {
		return ids
	}
	sort.Strings(pool) // deterministic cumulative order
	target := u * float64(total)
	first := pool[len(pool)-1]
	acc := 0.0
	for _, id := range pool {
		acc += float64(weights[id])
		if target < acc {
			first = id
			break
		}
	}
	rest := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != first {
			rest = append(rest, id)
		}
	}
	sort.SliceStable(rest, func(i, j int) bool { return weights[rest[i]] > weights[rest[j]] })
	return append([]string{first}, rest...)
}

// draw returns a deterministic pseudo-random value in [0,1): H(payment_id ‖ salt) / 2^64
// (06 §6.5), so re-evaluation picks the same connection and simulations are reproducible.
func draw(paymentID, salt string) float64 {
	h := sha256.Sum256([]byte(paymentID + "\x1f" + salt))
	return float64(binary.BigEndian.Uint64(h[:8])>>11) / float64(1<<53)
}

// WilsonLowerBound returns the 95% Wilson score interval lower bound.
func WilsonLowerBound(successes, n float64) float64 {
	lo, _ := WilsonInterval(successes, n)
	return lo
}

// WilsonInterval returns the 95% Wilson score interval (14 §14.3.2).
func WilsonInterval(successes, n float64) (float64, float64) {
	if n <= 0 {
		return 0, 1
	}
	const z = 1.959963984540054
	p := successes / n
	den := 1 + z*z/n
	centre := (p + z*z/(2*n)) / den
	half := z * math.Sqrt(p*(1-p)/n+z*z/(4*n*n)) / den
	return math.Max(0, centre-half), math.Min(1, centre+half)
}

func bitsMul(a, b uint64) (uint64, uint64) { return bits.Mul64(a, b) }

func bitsDiv(hi, lo, d uint64) (uint64, uint64) {
	if d == 0 || hi >= d { // out of range: saturate (inputs are validated to prevent this)
		return math.MaxInt64, 0
	}
	return bits.Div64(hi, lo, d)
}
