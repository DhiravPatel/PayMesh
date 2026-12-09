package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/policies"
	"github.com/paymesh/paymesh/internal/routing"
)

const maxPolicyBody = 1 << 20 // policies of ≤ 200 rules fit comfortably (REQ-RTE-002)

// policyInput is a create/update body after normalisation.
type policyInput struct {
	Name        *string
	Description *string
	Draft       json.RawMessage
}

// parsePolicyBody accepts both body shapes in use:
//   - the SDK shape {name, description, draft} (draft is the policy document);
//   - the dashboard shape, which sends the policy document itself (its own name and
//     description fields name the policy).
//
// A body is the SDK shape when it has a "draft" key or only name/description keys.
func parsePolicyBody(body []byte) (policyInput, error) {
	var in policyInput
	if len(bytes.TrimSpace(body)) == 0 {
		return in, nil
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(body, &keys); err != nil {
		return in, httpx.DecodeBytes(body, &struct{}{}) // renders the JSON error
	}
	sdkShape := true
	for k := range keys {
		if k != "name" && k != "description" && k != "draft" {
			sdkShape = false
		}
	}
	if sdkShape {
		var p struct {
			Name        *string         `json:"name"`
			Description *string         `json:"description"`
			Draft       json.RawMessage `json:"draft"`
		}
		if err := httpx.DecodeBytes(body, &p); err != nil {
			return in, err
		}
		in.Name, in.Description = p.Name, p.Description
		if !isNull(p.Draft) {
			if _, err := routing.ParsePolicy(p.Draft); err != nil {
				return in, apierr.Invalid("draft", "%s", err.Error())
			}
			in.Draft = p.Draft
		}
		return in, nil
	}
	pol, err := routing.ParsePolicy(body)
	if err != nil {
		return in, apierr.Invalid("draft", "%s", err.Error())
	}
	in.Draft = body
	if pol.Name != "" {
		in.Name = &pol.Name
	}
	if _, ok := keys["description"]; ok {
		in.Description = &pol.Description
	}
	return in, nil
}

// takeDraftVersion removes the optional draft_version from a body: the version the caller edited.
func takeDraftVersion(body []byte) ([]byte, *int, error) {
	var keys map[string]json.RawMessage
	if json.Unmarshal(body, &keys) != nil || keys["draft_version"] == nil {
		return body, nil, nil // what is wrong with the body is reported later
	}
	var n *int
	if err := json.Unmarshal(keys["draft_version"], &n); err != nil {
		return nil, nil, apierr.Invalid("draft_version", "draft_version must be the version of the draft that was read")
	}
	delete(keys, "draft_version")
	body, err := json.Marshal(keys)
	return body, n, err
}

// checkDraftVersion locks the policy and refuses a change that is based on an older draft.
func checkDraftVersion(ctx context.Context, tx db.Tx, sc db.Scope, id string, base *int) error {
	if base == nil {
		return nil
	}
	if err := policies.Lock(ctx, tx, sc, id); err != nil {
		return err
	}
	cur, err := policies.Get(ctx, tx, sc, id)
	if err == nil && cur.DraftVersion != *base {
		return apierr.Transition("the draft changed since version %d (now version %d); reload and reapply your change", *base, cur.DraftVersion).
			WithDetails(map[string]any{"current_version": cur.DraftVersion})
	}
	return err
}

func checkName(name *string) error {
	if name == nil {
		return nil
	}
	*name = strings.TrimSpace(*name)
	if *name == "" || len(*name) > 200 {
		return apierr.Invalid("name", "name must be 1–200 characters")
	}
	return nil
}

func policyErr(err error, id string) error {
	if errors.Is(err, policies.ErrNotFound) {
		return apierr.Missing("routing_policy", id)
	}
	return err
}

func (s *Service) createPolicy(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingWrite); err != nil {
		return err
	}
	body, err := httpx.ReadBody(w, r, maxPolicyBody)
	if err != nil {
		return err
	}
	in, err := parsePolicyBody(body)
	if err != nil {
		return err
	}
	if in.Name == nil {
		return apierr.Invalid("name", "name is required")
	}
	if err := checkName(in.Name); err != nil {
		return err
	}
	desc := ""
	if in.Description != nil {
		desc = *in.Description
	}
	if in.Draft == nil {
		// A policy may be created empty and drafted later; an empty document routes like "no
		// policy" (all eligible connections in creation order) once activated.
		in.Draft, _ = json.Marshal(routing.Policy{Name: *in.Name, Rules: []routing.Rule{}})
	}
	sc := httpx.Scope(r)
	var rec *policies.Record
	err = s.db.Tenant(r.Context(), sc, func(tx db.Tx) error {
		var err error
		if rec, err = policies.Create(r.Context(), tx, sc, *in.Name, desc, in.Draft); err != nil {
			return err
		}
		return writeAudit(r.Context(), tx, auditEvent(r, "routing_policy.created", "routing_policy", rec.ID,
			map[string]any{"name": rec.Name, "is_default": rec.IsDefault}))
	})
	if err != nil {
		return err
	}
	httpx.Created(w, rec)
	return nil
}

func (s *Service) listPolicies(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	var list []*policies.Record
	if err := s.db.TenantRead(r.Context(), httpx.Scope(r), func(tx db.Tx) error {
		list, err = policies.List(r.Context(), tx, httpx.Scope(r))
		return err
	}); err != nil {
		return err
	}
	// Policies per tenant are few (a handful to dozens); policies.List orders them newest
	// first and the cursor is the last id of the previous page.
	start := 0
	if pg.StartingAfter != "" {
		start = -1
		for i, p := range list {
			if p.ID == pg.StartingAfter {
				start = i + 1
				break
			}
		}
		if start < 0 {
			return apierr.Invalid("starting_after", "no such routing policy: '%s'", pg.StartingAfter)
		}
	}
	page := list[start:]
	hasMore := len(page) > pg.Limit
	if hasMore {
		page = page[:pg.Limit]
	}
	next := ""
	if len(page) > 0 {
		next = page[len(page)-1].ID
	}
	httpx.List(w, page, hasMore, next)
	return nil
}

func (s *Service) getPolicy(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.RoutingPolicy)
	if err != nil {
		return err
	}
	var rec *policies.Record
	err = s.db.TenantRead(r.Context(), httpx.Scope(r), func(tx db.Tx) error {
		rec, err = policies.Get(r.Context(), tx, httpx.Scope(r), id)
		return err
	})
	if err != nil {
		return policyErr(err, id)
	}
	httpx.OK(w, rec)
	return nil
}

// updatePolicy saves name, description and/or the draft. The active version is untouched:
// drafts take effect only through activate.
func (s *Service) updatePolicy(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.RoutingPolicy)
	if err != nil {
		return err
	}
	body, err := httpx.ReadBody(w, r, maxPolicyBody)
	if err != nil {
		return err
	}
	body, base, err := takeDraftVersion(body)
	if err != nil {
		return err
	}
	in, err := parsePolicyBody(body)
	if err != nil {
		return err
	}
	if err := checkName(in.Name); err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var rec *policies.Record
	err = s.db.Tenant(r.Context(), sc, func(tx db.Tx) error {
		err := checkDraftVersion(r.Context(), tx, sc, id, base)
		if err != nil {
			return err
		}
		if rec, err = policies.Update(r.Context(), tx, sc, id, in.Name, in.Description, in.Draft); err != nil {
			return err
		}
		changed := []string{}
		if in.Name != nil {
			changed = append(changed, "name")
		}
		if in.Description != nil {
			changed = append(changed, "description")
		}
		if in.Draft != nil {
			changed = append(changed, "draft")
		}
		return writeAudit(r.Context(), tx, auditEvent(r, "routing_policy.updated", "routing_policy", id,
			map[string]any{"fields": changed}))
	})
	if err != nil {
		return policyErr(err, id)
	}
	httpx.OK(w, rec)
	return nil
}

// documentBody reads an optional policy document from a validate/activate body: empty or {}
// means "the stored draft", {"document": {...}} or a bare document means that document.
func documentBody(w http.ResponseWriter, r *http.Request) (doc json.RawMessage, base *int, err error) {
	body, err := httpx.ReadBody(w, r, maxPolicyBody)
	if err != nil {
		return nil, nil, err
	}
	if body, base, err = takeDraftVersion(body); err != nil {
		return nil, nil, err
	}
	var keys map[string]json.RawMessage
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, base, nil
	}
	if err := json.Unmarshal(body, &keys); err != nil {
		return nil, nil, httpx.DecodeBytes(body, &struct{}{})
	}
	if len(keys) == 0 {
		return nil, base, nil
	}
	if doc, ok := keys["document"]; ok && len(keys) == 1 {
		if isNull(doc) {
			return nil, base, nil
		}
		return doc, base, nil
	}
	return body, base, nil
}

func (s *Service) validatePolicy(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.RoutingPolicy)
	if err != nil {
		return err
	}
	doc, _, err := documentBody(w, r)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	res := ValidationResult{Issues: []routing.Issue{}}
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		rec, err := policies.Get(r.Context(), tx, sc, id)
		if err != nil {
			return err
		}
		if doc == nil {
			doc = rec.Draft
		}
		vin, err := s.validationInput(r.Context(), tx, sc)
		if err != nil {
			return err
		}
		res.Issues = validateDocument(doc, vin)
		return nil
	})
	if err != nil {
		return policyErr(err, id)
	}
	res.Valid = len(res.Issues) == 0
	httpx.OK(w, res)
	return nil
}

// validateDocument parses and validates a document; a parse failure is one issue.
func validateDocument(doc json.RawMessage, vin routing.ValidationInput) []routing.Issue {
	p, err := routing.ParsePolicy(doc)
	if err != nil {
		return []routing.Issue{{Path: "", Code: "invalid_document", Message: err.Error()}}
	}
	if issues := routing.Validate(p, vin); len(issues) > 0 {
		return issues
	}
	return []routing.Issue{}
}

// activatePolicy validates the draft (or the given document) against the current connections
// and snapshots it as a new immutable version. An invalid document is refused with every
// issue and the previous version stays active (TST-RTE-006).
func (s *Service) activatePolicy(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingWrite); err != nil {
		return err
	}
	if err := s.requireLiveReauth(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.RoutingPolicy)
	if err != nil {
		return err
	}
	doc, base, err := documentBody(w, r)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	by := httpx.Principal(r).ActorID()
	var rec *policies.Record
	err = s.db.Tenant(r.Context(), sc, func(tx db.Tx) error {
		if err := checkDraftVersion(r.Context(), tx, sc, id, base); err != nil {
			return err
		}
		cur, err := policies.Get(r.Context(), tx, sc, id)
		if err != nil {
			return err
		}
		vin, err := s.validationInput(r.Context(), tx, sc)
		if err != nil {
			return err
		}
		if rec, err = policies.Activate(r.Context(), tx, sc, id, doc, by, vin); err != nil {
			return err
		}
		details := map[string]any{"version": rec.ActiveVersion}
		if len(rec.Versions) > 0 {
			details["document_sha256"] = rec.Versions[0].DocumentSHA256
		}
		if err := s.guardParallelOnUnknown(r, tx, sc, id, cur.ActiveVersion, rec.ActiveVersion, details); err != nil {
			return err
		}
		return writeAudit(r.Context(), tx, auditEvent(r, "routing_policy.activated", "routing_policy", id, details))
	})
	var ve *policies.ValidationError
	if errors.As(err, &ve) {
		return issuesError("routing_policy_invalid", ve.Issues)
	}
	if err != nil {
		return policyErr(err, id)
	}
	httpx.OK(w, rec)
	return nil
}

// guardParallelOnUnknown enforces 06 §6.9.4 when a version becomes active: turning on
// allow_parallel_on_unknown (off in the previous active version) needs the owner-only
// tenant:dangerous permission and is audited separately. Returning an error rolls the
// activation back. Whether a payment may actually run a parallel attempt is decided per
// payment at runtime (manual capture, or the tenant's auto_refund_duplicates).
func (s *Service) guardParallelOnUnknown(r *http.Request, tx db.Tx, sc db.Scope, id string, from, to *int, details map[string]any) error {
	on := func(v *int) (bool, error) {
		if v == nil {
			return false, nil
		}
		l, err := policies.LoadVersion(r.Context(), tx, sc, id, *v)
		if err != nil {
			return false, err
		}
		return l.Policy.Defaults.Failover.AllowParallelOnUnknown, nil
	}
	was, err := on(from)
	if err != nil {
		return err
	}
	now, err := on(to)
	if err != nil {
		return err
	}
	details["allow_parallel_on_unknown"] = now
	if !now || was {
		return nil
	}
	if !httpx.Principal(r).Can(auth.ScopeTenantDangerous) {
		return apierr.Param("permission_denied", "defaults.failover.allow_parallel_on_unknown",
			"only the account owner can enable allow_parallel_on_unknown: customers may be charged twice and refunded")
	}
	return writeAudit(r.Context(), tx, auditEvent(r, "routing_policy.parallel_on_unknown_enabled", "routing_policy", id,
		map[string]any{"version": *to, "previous_version": from}))
}

// rollbackPolicy re-activates an earlier version; no new version is created.
func (s *Service) rollbackPolicy(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingWrite); err != nil {
		return err
	}
	if err := s.requireLiveReauth(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.RoutingPolicy)
	if err != nil {
		return err
	}
	var req struct {
		Version *int `json:"version"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Version == nil || *req.Version < 1 {
		return apierr.Invalid("version", "version must be a positive version number")
	}
	sc := httpx.Scope(r)
	var rec *policies.Record
	err = s.db.Tenant(r.Context(), sc, func(tx db.Tx) error {
		cur, err := policies.Get(r.Context(), tx, sc, id)
		if err != nil {
			return err
		}
		if rec, err = policies.Rollback(r.Context(), tx, sc, id, *req.Version); errors.Is(err, policies.ErrNotFound) {
			return apierr.Invalid("version", "routing policy %s has no version %d", id, *req.Version)
		} else if err != nil {
			return err
		}
		details := map[string]any{"version": *req.Version, "previous_version": cur.ActiveVersion}
		if err := s.guardParallelOnUnknown(r, tx, sc, id, cur.ActiveVersion, req.Version, details); err != nil {
			return err
		}
		return writeAudit(r.Context(), tx, auditEvent(r, "routing_policy.rolled_back", "routing_policy", id, details))
	})
	if err != nil {
		return policyErr(err, id)
	}
	httpx.OK(w, rec)
	return nil
}

// policyVersions lists every version newest first, with documents. Versions are few and
// immutable, so the list is returned whole (has_more is always false).
func (s *Service) policyVersions(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.RoutingPolicy)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var vs []policies.Version
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		if _, err := policies.Get(r.Context(), tx, sc, id); err != nil {
			return err
		}
		vs, err = policies.Versions(r.Context(), tx, sc, id, true)
		return err
	})
	if err != nil {
		return policyErr(err, id)
	}
	return httpx.ListShort(w, r, vs, func(v policies.Version) string { return strconv.Itoa(v.Version) })
}
