// Package policies stores routing policy documents and their immutable versions (06 §6.3).
// A policy has a mutable draft; activation validates the draft and snapshots it as a new
// version. The tenant's default policy routes payments that do not name a policy.
package policies

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Version is one activated version.
type Version struct {
	Version        int             `json:"version"`
	CreatedBy      string          `json:"created_by"`
	CreatedAt      stamp.Time      `json:"created_at"`
	DocumentSHA256 string          `json:"document_sha256"`
	Document       json.RawMessage `json:"document,omitempty"`
}

// Record is a routing policy.
type Record struct {
	ID            string          `json:"id"`
	Object        string          `json:"object"`
	Name          string          `json:"name"`
	Description   string          `json:"description,omitempty"`
	ActiveVersion *int            `json:"active_version,omitempty"`
	IsDefault     bool            `json:"is_default"`
	Draft         json.RawMessage `json:"draft"`
	// DraftVersion rises with every change of the draft.
	DraftVersion int        `json:"draft_version"`
	Versions     []Version  `json:"versions"`
	Livemode     bool       `json:"livemode"`
	CreatedAt    stamp.Time `json:"created_at"`
	UpdatedAt    stamp.Time `json:"updated_at"`
}

// Loaded is a parsed active policy version used for routing.
type Loaded struct {
	ID       string
	Version  int
	Policy   *routing.Policy
	Document json.RawMessage
}

// ErrNotFound is returned for unknown policies or versions.
var ErrNotFound = errors.New("routing policy not found")

// Active loads the active version of policyID, or of the default policy when policyID is "".
// It returns nil (no error) when no policy applies: routing then uses all eligible
// connections in creation order.
func Active(ctx context.Context, tx db.Tx, s db.Scope, policyID string) (*Loaded, error) {
	var id string
	var version *int
	var err error
	if policyID != "" {
		err = tx.QueryRow(ctx, `SELECT id, active_version FROM routing_policies WHERE tenant_id=$1 AND environment=$2 AND id=$3 AND archived_at IS NULL`,
			s.TenantID, s.Environment, policyID).Scan(&id, &version)
		if errors.Is(db.NotFound(err), db.ErrNotFound) {
			return nil, ErrNotFound
		}
	} else {
		err = tx.QueryRow(ctx, `SELECT id, active_version FROM routing_policies WHERE tenant_id=$1 AND environment=$2 AND is_default AND archived_at IS NULL`,
			s.TenantID, s.Environment).Scan(&id, &version)
		if errors.Is(db.NotFound(err), db.ErrNotFound) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if version == nil {
		if policyID != "" {
			return nil, fmt.Errorf("%w: policy %s has no active version", ErrNotFound, policyID)
		}
		return nil, nil
	}
	return LoadVersion(ctx, tx, s, id, *version)
}

// LoadVersion loads and parses one version (routing replay).
func LoadVersion(ctx context.Context, tx db.Tx, s db.Scope, id string, version int) (*Loaded, error) {
	var doc []byte
	err := tx.QueryRow(ctx, `SELECT document FROM routing_policy_versions WHERE tenant_id=$1 AND environment=$2 AND policy_id=$3 AND version=$4`,
		s.TenantID, s.Environment, id, version).Scan(&doc)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p, err := routing.ParsePolicy(doc)
	if err != nil {
		return nil, fmt.Errorf("stored policy %s v%d: %w", id, version, err)
	}
	return &Loaded{ID: id, Version: version, Policy: p, Document: doc}, nil
}

// Create inserts a policy with a draft. The first policy of a tenant/environment becomes the
// default.
func Create(ctx context.Context, tx db.Tx, s db.Scope, name, description string, draft json.RawMessage) (*Record, error) {
	if _, err := routing.ParsePolicy(draft); err != nil {
		return nil, err
	}
	id := ids.New(ids.RoutingPolicy)
	var hasDefault bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM routing_policies WHERE tenant_id=$1 AND environment=$2 AND is_default)`,
		s.TenantID, s.Environment).Scan(&hasDefault); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO routing_policies (id, tenant_id, environment, name, description, draft, is_default)
		VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,$7)`, id, s.TenantID, s.Environment, name, description, []byte(draft), !hasDefault); err != nil {
		return nil, err
	}
	return Get(ctx, tx, s, id)
}

// Get reads a policy with its version list.
func Get(ctx context.Context, tx db.Tx, s db.Scope, id string) (*Record, error) {
	r := &Record{Object: "routing_policy", Livemode: s.Environment == "live"}
	var desc *string
	err := tx.QueryRow(ctx, `SELECT id, name, description, active_version, is_default, coalesce(draft,'{}'::jsonb), draft_version, created_at, updated_at
		FROM routing_policies WHERE tenant_id=$1 AND environment=$2 AND id=$3 AND archived_at IS NULL`, s.TenantID, s.Environment, id).
		Scan(&r.ID, &r.Name, &desc, &r.ActiveVersion, &r.IsDefault, &r.Draft, &r.DraftVersion, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if desc != nil {
		r.Description = *desc
	}
	r.Versions, err = Versions(ctx, tx, s, id, false)
	return r, err
}

// Versions lists versions newest first.
func Versions(ctx context.Context, tx db.Tx, s db.Scope, id string, withDocs bool) ([]Version, error) {
	rows, err := tx.Query(ctx, `SELECT version, created_by, created_at, document_sha256, document FROM routing_policy_versions
		WHERE tenant_id=$1 AND environment=$2 AND policy_id=$3 ORDER BY version DESC`, s.TenantID, s.Environment, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Version{}
	for rows.Next() {
		var v Version
		var sum, doc []byte
		if err := rows.Scan(&v.Version, &v.CreatedBy, &v.CreatedAt, &sum, &doc); err != nil {
			return nil, err
		}
		v.DocumentSHA256 = hex.EncodeToString(sum)
		if withDocs {
			v.Document = doc
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// List lists policies.
func List(ctx context.Context, tx db.Tx, s db.Scope) ([]*Record, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM routing_policies WHERE tenant_id=$1 AND environment=$2 AND archived_at IS NULL ORDER BY created_at DESC`,
		s.TenantID, s.Environment)
	if err != nil {
		return nil, err
	}
	var idsList []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		idsList = append(idsList, id)
	}
	rows.Close()
	out := []*Record{}
	for _, id := range idsList {
		r, err := Get(ctx, tx, s, id)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Lock holds the policy's row until the transaction ends.
func Lock(ctx context.Context, tx db.Tx, s db.Scope, id string) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM routing_policies WHERE tenant_id=$1 AND environment=$2 AND id=$3 FOR UPDATE`, s.TenantID, s.Environment, id)
	return err
}

// Update changes name/description/draft (nil leaves a field unchanged).
func Update(ctx context.Context, tx db.Tx, s db.Scope, id string, name, description *string, draft json.RawMessage) (*Record, error) {
	if draft != nil {
		if _, err := routing.ParsePolicy(draft); err != nil {
			return nil, err
		}
	}
	var d any
	if draft != nil {
		d = []byte(draft)
	}
	tag, err := tx.Exec(ctx, `UPDATE routing_policies SET name = coalesce($4, name), description = coalesce($5, description),
		draft = coalesce($6::jsonb, draft), draft_version = draft_version + CASE WHEN $6::jsonb IS DISTINCT FROM draft AND $6 IS NOT NULL THEN 1 ELSE 0 END
		WHERE tenant_id=$1 AND environment=$2 AND id=$3 AND archived_at IS NULL`,
		s.TenantID, s.Environment, id, name, description, d)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return Get(ctx, tx, s, id)
}

// ValidationError carries validation issues; activation is refused and the previous version
// stays active (TST-RTE-006).
type ValidationError struct{ Issues []routing.Issue }

func (e *ValidationError) Error() string {
	return fmt.Sprintf("routing policy invalid: %d issue(s)", len(e.Issues))
}

// Activate validates the draft (or doc when non-nil) and snapshots it as a new version.
func Activate(ctx context.Context, tx db.Tx, s db.Scope, id string, doc json.RawMessage, by string, in routing.ValidationInput) (*Record, error) {
	// Before the draft is read: one saved meanwhile would be overwritten.
	if err := Lock(ctx, tx, s, id); err != nil {
		return nil, err
	}
	r, err := Get(ctx, tx, s, id)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		doc = r.Draft
	}
	p, err := routing.ParsePolicy(doc)
	if err != nil {
		return nil, &ValidationError{Issues: []routing.Issue{{Path: "", Code: "invalid_document", Message: err.Error()}}}
	}
	if issues := routing.Validate(p, in); len(issues) > 0 {
		return nil, &ValidationError{Issues: issues}
	}
	var next int
	if err := tx.QueryRow(ctx, `SELECT coalesce(max(version),0)+1 FROM routing_policy_versions WHERE policy_id=$1 AND tenant_id=$2`, id, s.TenantID).Scan(&next); err != nil {
		return nil, err
	}
	canon, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO routing_policy_versions (policy_id, tenant_id, environment, version, document, document_sha256, created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, id, s.TenantID, s.Environment, next, canon, routing.SHA256(canon), by); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE routing_policies SET active_version=$2, draft=$3::jsonb,
		draft_version = draft_version + CASE WHEN draft IS DISTINCT FROM $3::jsonb THEN 1 ELSE 0 END WHERE id=$1 AND tenant_id=$4`, id, next, canon, s.TenantID); err != nil {
		return nil, err
	}
	return Get(ctx, tx, s, id)
}

// Rollback makes an earlier version active again (no new version is created).
func Rollback(ctx context.Context, tx db.Tx, s db.Scope, id string, version int) (*Record, error) {
	if _, err := LoadVersion(ctx, tx, s, id, version); err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `UPDATE routing_policies SET active_version=$4 WHERE tenant_id=$1 AND environment=$2 AND id=$3 AND archived_at IS NULL`,
		s.TenantID, s.Environment, id, version)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return Get(ctx, tx, s, id)
}

// SetDefault makes a policy the tenant's default.
func SetDefault(ctx context.Context, tx db.Tx, s db.Scope, id string) (*Record, error) {
	if _, err := Get(ctx, tx, s, id); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE routing_policies SET is_default=false WHERE tenant_id=$1 AND environment=$2 AND is_default AND id<>$3`,
		s.TenantID, s.Environment, id); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE routing_policies SET is_default=true WHERE id=$1 AND tenant_id=$2`, id, s.TenantID); err != nil {
		return nil, err
	}
	return Get(ctx, tx, s, id)
}

// Archive hides a non-default policy.
func Archive(ctx context.Context, tx db.Tx, s db.Scope, id string) error {
	tag, err := tx.Exec(ctx, `UPDATE routing_policies SET archived_at=now(), is_default=false
		WHERE tenant_id=$1 AND environment=$2 AND id=$3 AND archived_at IS NULL`, s.TenantID, s.Environment, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
