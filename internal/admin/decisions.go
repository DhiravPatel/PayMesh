package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/policies"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Decision is a stored routing decision as served by the API: the stored record
// (payments.DecisionRecord, 06 §6.11) and, with expand[]=inputs, the stored replay inputs.
type Decision struct {
	payments.DecisionRecord
	Inputs *payments.DecisionInputs `json:"inputs,omitempty"`
}

// ReplayResult is the response of a replay: the re-evaluated decision and how it differs
// from the stored one.
type ReplayResult struct {
	payments.DecisionRecord
	DecisionID string `json:"decision_id"`
	// Reproduced repeats Replay.Identical.
	Reproduced bool       `json:"reproduced"`
	Replay     ReplayInfo `json:"replay"`
}

// ReplayInfo describes a replay.
type ReplayInfo struct {
	DecisionID string `json:"decision_id"`
	// Identical is true when the routing outcome (policy, rule, strategy, candidates and their
	// order, exclusions, draw, attempt budget) equals the stored one (REQ-RTE-001).
	Identical bool `json:"identical"`
	// DocumentOverride is true when the caller replayed against a different document.
	DocumentOverride bool         `json:"document_override,omitempty"`
	Differences      []Difference `json:"differences"`
}

// Difference is one differing top-level field of the decision.
type Difference struct {
	Field    string          `json:"field"`
	Recorded json.RawMessage `json:"recorded"`
	Replayed json.RawMessage `json:"replayed"`
}

type storedDecision struct {
	rec       payments.DecisionRecord
	inputs    payments.DecisionInputs
	createdAt time.Time
}

const decisionCols = `id, result, inputs, created_at`

func scanDecision(row pgx.Row) (*storedDecision, error) {
	var id string
	var result, inputs []byte
	d := &storedDecision{}
	if err := row.Scan(&id, &result, &inputs, &d.createdAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(result, &d.rec); err != nil {
		return nil, fmt.Errorf("routing decision %s: result: %w", id, err)
	}
	if err := json.Unmarshal(inputs, &d.inputs); err != nil {
		return nil, fmt.Errorf("routing decision %s: inputs: %w", id, err)
	}
	d.rec.ID = id
	if d.rec.Object == "" {
		d.rec.Object = "routing_decision"
	}
	return d, nil
}

func (s *Service) loadDecision(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*storedDecision, error) {
	d, err := scanDecision(tx.QueryRow(ctx, `SELECT `+decisionCols+` FROM routing_decisions WHERE tenant_id=$1 AND environment=$2 AND id=$3`,
		sc.TenantID, sc.Environment, id))
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, apierr.Missing("routing_decision", id)
	}
	return d, err
}

func (d *storedDecision) out(withInputs bool) Decision {
	o := Decision{DecisionRecord: d.rec}
	if withInputs {
		in := d.inputs
		o.Inputs = &in
	}
	return o
}

// listDecisions lists decisions newest first, optionally for one payment (a payment has one
// decision per routed attempt, failovers included).
func (s *Service) listDecisions(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	paymentID := q.Get("payment_id")
	if paymentID != "" && (!strings.HasPrefix(paymentID, ids.Payment) || len(paymentID) > 80) {
		return apierr.Invalid("payment_id", "payment_id must be a %s id", ids.Payment)
	}
	from, to, err := httpx.TimeRange(r, "created")
	if err != nil {
		return err
	}
	withInputs := httpx.Expand(r)["inputs"] || httpx.Expand(r)["data.inputs"]
	sc := httpx.Scope(r)
	sql := `SELECT ` + decisionCols + ` FROM routing_decisions WHERE tenant_id=$1 AND environment=$2`
	args := []any{sc.TenantID, sc.Environment}
	add := func(cond string, v any) {
		args = append(args, v)
		sql += fmt.Sprintf(" AND "+cond, len(args))
	}
	if paymentID != "" {
		add("payment_id=$%d", paymentID)
	}
	if from != nil {
		add("created_at >= $%d", *from)
	}
	if to != nil {
		add("created_at <= $%d", *to)
	}
	var list []Decision
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		if pg.StartingAfter != "" {
			var at time.Time
			err := tx.QueryRow(r.Context(), `SELECT created_at FROM routing_decisions WHERE tenant_id=$1 AND environment=$2 AND id=$3`,
				sc.TenantID, sc.Environment, pg.StartingAfter).Scan(&at)
			if errors.Is(db.NotFound(err), db.ErrNotFound) {
				return apierr.Invalid("starting_after", "no such routing decision: '%s'", pg.StartingAfter)
			}
			if err != nil {
				return err
			}
			args = append(args, at, pg.StartingAfter)
			sql += fmt.Sprintf(" AND (created_at, id) < ($%d, $%d)", len(args)-1, len(args))
		}
		args = append(args, pg.Limit+1)
		rows, err := tx.Query(r.Context(), sql+fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT $%d", len(args)), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, err := scanDecision(rows)
			if err != nil {
				return err
			}
			list = append(list, d.out(withInputs))
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	hasMore := len(list) > pg.Limit
	if hasMore {
		list = list[:pg.Limit]
	}
	next := ""
	if len(list) > 0 {
		next = list[len(list)-1].ID
	}
	if list == nil {
		list = []Decision{}
	}
	httpx.List(w, list, hasMore, next)
	return nil
}

func (s *Service) getDecision(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.RoutingDecision)
	if err != nil {
		return err
	}
	var d *storedDecision
	sc := httpx.Scope(r)
	if err := s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		d, err = s.loadDecision(r.Context(), tx, sc, id)
		return err
	}); err != nil {
		return err
	}
	httpx.OK(w, d.out(httpx.Expand(r)["inputs"]))
	return nil
}

// replayDecision re-evaluates a stored decision from its stored inputs against the policy
// version it used (REQ-RTE-001). Personal-field conditions take their stored matched/not
// matched results, since the values were never stored (REQ-RTE-003). With {"document": ...}
// the same inputs are evaluated against another document ("what would this draft have
// done?"); the result then naturally differs where the documents do.
func (s *Service) replayDecision(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.RoutingDecision)
	if err != nil {
		return err
	}
	var req struct {
		Document json.RawMessage `json:"document"`
	}
	if err := httpx.DecodeLimit(w, r, &req, maxPolicyBody); err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var stored *storedDecision
	var pol *routing.Policy
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		if stored, err = s.loadDecision(r.Context(), tx, sc, id); err != nil {
			return err
		}
		if !isNull(req.Document) {
			if pol, err = routing.ParsePolicy(req.Document); err != nil {
				return apierr.Invalid("document", "%s", err.Error())
			}
			return nil
		}
		if stored.rec.PolicyID == "" {
			return nil // decided without a policy: replay without one
		}
		loaded, err := policies.LoadVersion(r.Context(), tx, sc, stored.rec.PolicyID, stored.rec.PolicyVersion)
		if errors.Is(err, policies.ErrNotFound) {
			return apierr.New("resource_missing", "routing policy %s version %d is no longer available",
				stored.rec.PolicyID, stored.rec.PolicyVersion)
		}
		if err != nil {
			return err
		}
		pol = loaded.Policy
		return nil
	})
	if err != nil {
		return err
	}
	res := replay(stored, pol, !isNull(req.Document))
	httpx.OK(w, res)
	return nil
}

// replay re-runs routing.Evaluate on stored inputs and diffs the outcome.
func replay(stored *storedDecision, pol *routing.Policy, override bool) ReplayResult {
	start := time.Now()
	recorded := stored.rec.ConditionResults
	if recorded == nil {
		recorded = map[string]bool{}
	}
	d := routing.Evaluate(stored.inputs.Context, pol, stored.rec.PolicyID, stored.rec.PolicyVersion, stored.inputs.Snapshot, recorded)
	// Leaves answered from the stored results are not re-recorded by Evaluate; carry them so
	// the replayed record is complete.
	merged := maps.Clone(stored.rec.ConditionResults)
	if merged == nil {
		merged = map[string]bool{}
	}
	maps.Copy(merged, d.ConditionResults)
	if len(merged) > 0 {
		d.ConditionResults = merged
	} else {
		d.ConditionResults = nil
	}
	out := ReplayResult{DecisionRecord: payments.DecisionRecord{ID: stored.rec.ID, Object: "routing_decision",
		PaymentID: stored.rec.PaymentID, Decision: d, Risk: stored.rec.Risk, EvaluatedAt: stamp.At(time.Now().UTC()),
		EvaluationMS: float64(time.Since(start).Microseconds()) / 1000, Livemode: stored.rec.Livemode}}
	if len(d.Candidates) > 0 {
		// The engine may have skipped a half-open candidate that had no admission slot; that
		// admission is live state, not an input, so the replay reports the top candidate.
		out.Selected = d.Candidates[0].ConnectionID
	}
	out.Replay = ReplayInfo{DecisionID: stored.rec.ID, DocumentOverride: override, Differences: diffDecisions(stored.rec.Decision, d)}
	out.Replay.Identical = len(out.Replay.Differences) == 0
	out.DecisionID, out.Reproduced = stored.rec.ID, out.Replay.Identical
	return out
}

// diffDecisions compares the routing outcome field by field (JSON encodings, so the
// comparison is exactly what API clients would see).
func diffDecisions(a, b routing.Decision) []Difference {
	fields := []struct {
		name string
		a, b any
	}{
		{"policy_id", a.PolicyID, b.PolicyID},
		{"policy_version", a.PolicyVersion, b.PolicyVersion},
		{"matched_rule", a.MatchedRule, b.MatchedRule},
		{"strategy", a.Strategy, b.Strategy},
		{"candidates", nonNil(a.Candidates), nonNil(b.Candidates)},
		{"excluded", nonNilEx(a.Excluded), nonNilEx(b.Excluded)},
		{"random_draw", a.RandomDraw, b.RandomDraw},
		{"forced_by_request", a.ForcedByRequest, b.ForcedByRequest},
		{"max_attempts", a.MaxAttempts, b.MaxAttempts},
	}
	out := []Difference{}
	for _, f := range fields {
		x, y := httpx.MustJSON(f.a), httpx.MustJSON(f.b)
		if !bytes.Equal(x, y) {
			out = append(out, Difference{Field: f.name, Recorded: x, Replayed: y})
		}
	}
	return out
}

func nonNil(c []routing.CandidateOut) []routing.CandidateOut {
	if c == nil {
		return []routing.CandidateOut{}
	}
	return c
}

func nonNilEx(c []routing.Exclusion) []routing.Exclusion {
	if c == nil {
		return []routing.Exclusion{}
	}
	return c
}
