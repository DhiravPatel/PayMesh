package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/tenant"
)

// ruleSetMeta are the keys the API adds to a rule set document. A PUT may echo them back
// (the dashboard sends what it read); they are stripped before the document is parsed.
var ruleSetMeta = []string{"object", "version", "updated_by", "updated_at", "livemode", "effective_fail_mode"}

// ruleSetObject renders a stored rule set as the document plus metadata, so clients read and
// write the same shape ({rules, fail_mode, ...}). mode is the tenant's risk_fail_mode. fail_mode stays
// absent when the document has none: written back, it would replace the setting.
func ruleSetObject(st *risk.StoredRuleSet, rs *risk.RuleSet, mode, env string) (map[string]any, error) {
	out := map[string]any{}
	if st != nil {
		if err := json.Unmarshal(st.Document, &out); err != nil {
			return nil, err
		}
		out["version"], out["updated_at"] = st.Version, st.UpdatedAt
		if st.UpdatedBy != "" {
			out["updated_by"] = st.UpdatedBy
		}
	} else {
		out["version"] = 0
	}
	if _, ok := out["rules"]; !ok || out["rules"] == nil {
		out["rules"] = []any{}
	}
	out["effective_fail_mode"] = rs.WithDefaultMode(mode).Mode()
	out["object"], out["livemode"] = "risk_rule_set", env == "live"
	return out, nil
}

func (s *Service) getRiskRules(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRiskRead); err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var rs *risk.RuleSet
	var st *risk.StoredRuleSet
	var t *tenant.Tenant
	if err := s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		var err error
		if t, err = tenant.Get(r.Context(), tx, sc.TenantID); err != nil {
			return err
		}
		rs, st, err = risk.LoadRuleSet(r.Context(), tx, sc)
		return err
	}); err != nil {
		return err
	}
	out, err := ruleSetObject(st, rs, t.Settings.RiskFailMode, sc.Environment)
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

// putRiskRules stores a new rule set version. The body is the rule set document. When it
// carries "version" (as a read-modify-write client echoes it), the write is refused if the
// stored version moved on meanwhile, so one operator cannot silently drop another's rules.
func (s *Service) putRiskRules(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRiskWrite); err != nil {
		return err
	}
	if err := s.requireLiveReauth(r); err != nil {
		return err
	}
	body, err := httpx.ReadBody(w, r, maxPolicyBody)
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		if derr := httpx.DecodeBytes(body, &struct{}{}); derr != nil {
			return derr
		}
		return apierr.New("invalid_request", "the body must be a risk rule set object")
	}
	var base *int
	if v, ok := doc["version"]; ok && !isNull(v) {
		var n int
		if err := json.Unmarshal(v, &n); err != nil || n < 0 {
			return apierr.Invalid("version", "version must be the rule set version that was read")
		}
		base = &n
	}
	for _, k := range ruleSetMeta {
		delete(doc, k)
	}
	canon, _ := json.Marshal(doc)
	sc := httpx.Scope(r)
	by := httpx.Principal(r).ActorID()
	var st *risk.StoredRuleSet
	var rs *risk.RuleSet
	var t *tenant.Tenant
	err = s.db.Tenant(r.Context(), sc, func(tx db.Tx) (err error) {
		if t, err = tenant.Get(r.Context(), tx, sc.TenantID); err != nil {
			return err
		}
		// Serialise writers of this scope: versions are max+1 and must not collide.
		if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtext('risk_rule_sets:' || $1 || ':' || $2))`,
			sc.TenantID, sc.Environment); err != nil {
			return err
		}
		_, cur, err := risk.LoadRuleSet(r.Context(), tx, sc)
		if err != nil {
			return err
		}
		curVersion := 0
		if cur != nil {
			curVersion = cur.Version
		}
		if base != nil && *base != curVersion {
			return apierr.Transition("the risk rules changed since version %d (now version %d); reload and reapply your change", *base, curVersion).
				WithDetails(map[string]any{"current_version": curVersion})
		}
		var issues []routing.Issue
		if st, issues, err = risk.SaveRuleSet(r.Context(), tx, sc, canon, by); err != nil {
			return err
		}
		if len(issues) > 0 {
			return issuesError("invalid_request", issues)
		}
		if rs, err = risk.Parse(st.Document); err != nil {
			return err
		}
		ruleIDs := make([]string, 0, len(rs.Rules))
		for _, ru := range rs.Rules {
			ruleIDs = append(ruleIDs, ru.ID)
		}
		return writeAudit(r.Context(), tx, auditEvent(r, "risk_rules.updated", "risk_rule_set", sc.TenantID,
			map[string]any{"version": st.Version, "previous_version": curVersion, "rule_ids": ruleIDs, "fail_mode": rs.WithDefaultMode(t.Settings.RiskFailMode).Mode()}))
	})
	if err != nil {
		return err
	}
	out, err := ruleSetObject(st, rs, t.Settings.RiskFailMode, sc.Environment)
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

type riskSimulateRequest struct {
	Payment SamplePayment   `json:"payment"`
	Rules   json.RawMessage `json:"rules,omitempty"`
	// External also consults the configured external risk provider (off by default: a dry
	// run should not send customer data to a third party unless asked).
	External bool `json:"external,omitempty"`
}

// RiskSimulation is the result of a risk simulation.
type RiskSimulation struct {
	Object    string `json:"object"`
	Simulated bool   `json:"simulated"`
	risk.Decision
	MatchedRules []string `json:"matched_rules"` // also when none matched
	Reasons      []string `json:"reasons"`
	EvaluationMS float64  `json:"evaluation_ms"`
	// RuleSetVersion is the stored version evaluated (0 for inline rules or no rule set).
	RuleSetVersion int  `json:"rule_set_version"`
	Livemode       bool `json:"livemode"`
}

// simulateRisk evaluates the stored (or given) rule set for a sample payment against the
// live velocity counters and lists. Nothing is recorded: the sample does not count towards
// velocity.
func (s *Service) simulateRisk(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRiskRead); err != nil {
		return err
	}
	var req riskSimulateRequest
	if err := httpx.DecodeLimit(w, r, &req, maxPolicyBody); err != nil {
		return err
	}
	if err := req.Payment.check(); err != nil {
		return err
	}
	if req.External && s.provider == nil {
		return apierr.Invalid("external", "no external risk provider is configured")
	}
	sc := httpx.Scope(r)
	ctx := r.Context()
	var rs *risk.RuleSet
	out := RiskSimulation{Object: "risk_simulation", Simulated: true, Livemode: sc.Environment == "live"}
	tz, mode := "", ""
	var issues []routing.Issue
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		if t, err := tenant.Get(ctx, tx, sc.TenantID); err == nil {
			tz, mode = t.Timezone, t.Settings.RiskFailMode
		} else if !errors.Is(err, tenant.ErrNotFound) {
			return err
		}
		if !isNull(req.Rules) {
			var doc map[string]json.RawMessage
			if err := json.Unmarshal(req.Rules, &doc); err != nil || doc == nil {
				return apierr.Invalid("rules", "rules must be a risk rule set object")
			}
			for _, k := range ruleSetMeta {
				delete(doc, k)
			}
			b, _ := json.Marshal(doc)
			var err error
			if rs, err = risk.Parse(b); err != nil {
				return apierr.Invalid("rules", "%s", err.Error())
			}
			if issues = risk.Validate(rs); len(issues) == 0 {
				issues, err = risk.CheckLists(ctx, tx, sc, rs)
			}
			return err
		}
		var st *risk.StoredRuleSet
		var err error
		rs, st, err = risk.LoadRuleSet(ctx, tx, sc)
		if st != nil {
			out.RuleSetVersion = st.Version
		}
		return err
	})
	if err != nil {
		return err
	}
	// Issue paths are relative to the inline rule set (the "rules" body field).
	if len(issues) > 0 {
		return issuesError("invalid_request", issues)
	}
	p := &req.Payment
	rc := p.routingContext(sc.Environment, s.now(), tz)
	in := risk.Input{TenantID: sc.TenantID, Environment: sdk.Environment(sc.Environment), PaymentID: rc.PaymentID, Routing: rc,
		IP: p.IP, IPCountry: strings.ToUpper(p.IPCountry), Billing: strings.ToUpper(p.BillingCountry)}
	if m := p.PaymentMethod; m.UPI != nil {
		in.VPA = m.UPI.VPA
	}
	if c := p.Customer; c != nil {
		in.Email, in.Phone = c.Email, c.Phone
	}
	if c := p.Card; c != nil {
		in.CardFP = c.Fingerprint
	}
	eng := &risk.Engine{Facts: s.facts, Now: s.now}
	if req.External {
		eng.Provider = s.provider
	}
	out.Decision = eng.Assess(ctx, rs.WithDefaultMode(mode), in)
	if out.Error != "" {
		// Fact-store and provider errors can carry internal detail; the operator sees the
		// fail-mode outcome and a stable message, the log keeps the cause.
		s.log.Warn("risk simulation degraded", "tenant_id", sc.TenantID, "error", out.Error)
		if strings.Contains(out.Error, risk.ErrTimeout.Error()) {
			out.Error = "risk evaluation timed out"
		} else {
			out.Error = "risk facts or provider unavailable"
		}
	}
	out.MatchedRules, out.EvaluationMS = append([]string{}, out.Decision.MatchedRules...), out.DurationMS
	out.Reasons = []string{}
	if out.Reason != "" {
		out.Reasons = append(out.Reasons, out.Reason)
	}
	httpx.OK(w, out)
	return nil
}
