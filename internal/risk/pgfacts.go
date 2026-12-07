package risk

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/routing"
)

// PGFacts stores velocity counters and lists in PostgreSQL (06 §6.10). Velocity keys are
// peppered hashes: raw personal values never reach the counters table.
type PGFacts struct {
	DB     *db.DB
	Pepper []byte
	Now    func() time.Time
}

func (p *PGFacts) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Velocity counts attempts or sums amounts for a dimension value over the window.
func (p *PGFacts) Velocity(ctx context.Context, tenantID string, env sdk.Environment, f VelocityField, value, currency string) (int64, error) {
	key := KeyHash(p.Pepper, f.Dimension, value)
	since := p.now().Add(-f.Window)
	var n int64
	err := p.DB.TenantRead(ctx, db.Scope{TenantID: tenantID, Environment: string(env)}, func(tx db.Tx) error {
		q := `SELECT count(*) FROM velocity_events WHERE tenant_id=$1 AND environment=$2 AND dimension=$3 AND key_hash=$4 AND at >= $5`
		args := []any{tenantID, string(env), f.Dimension, key, since}
		if f.Metric == "amount" {
			q = `SELECT coalesce(sum(amount),0) FROM velocity_events WHERE tenant_id=$1 AND environment=$2 AND dimension=$3 AND key_hash=$4 AND at >= $5 AND currency=$6`
			args = append(args, currency)
		}
		return tx.QueryRow(ctx, q, args...).Scan(&n)
	})
	return n, err
}

// InList reports list membership. Lists are referenced by name; the list kind decides the
// match semantics (CIDR for IPs, prefix for BINs, domain suffix for email domains, lookup hash
// for emails, phones and VPAs). Prefix and suffix matches compare substrings rather than use
// LIKE, so a '%' or '_' in a stored entry is not a wildcard.
func (p *PGFacts) InList(ctx context.Context, tenantID string, env sdk.Environment, list, field, value string) (bool, bool, error) {
	var member, ok bool
	err := p.DB.TenantRead(ctx, db.Scope{TenantID: tenantID, Environment: string(env)}, func(tx db.Tx) error {
		var id, kind string
		err := tx.QueryRow(ctx, `SELECT id, kind FROM blocklists WHERE tenant_id=$1 AND environment=$2 AND name=$3`,
			tenantID, string(env), list).Scan(&id, &kind)
		if errors.Is(db.NotFound(err), db.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		ok = true
		now := p.now()
		switch kind {
		case KindIP:
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blocklist_entries WHERE list_id=$1 AND value_cidr >>= $2::inet
				AND tenant_id=$4 AND environment=$5 AND (expires_at IS NULL OR expires_at > $3))`,
				id, strings.TrimSpace(value), now, tenantID, string(env)).Scan(&member)
		case KindBIN:
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blocklist_entries WHERE list_id=$1 AND left($2, length(value)) = value
				AND tenant_id=$4 AND environment=$5 AND (expires_at IS NULL OR expires_at > $3))`,
				id, value, now, tenantID, string(env)).Scan(&member)
		case KindEmailDomain:
			v := strings.ToLower(value)
			if _, d, ok := strings.Cut(v, "@"); ok {
				v = d
			}
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blocklist_entries WHERE list_id=$1
				AND ($2 = value OR right($2, length(value) + 1) = '.' || value) AND tenant_id=$4 AND environment=$5
				AND (expires_at IS NULL OR expires_at > $3))`,
				id, v, now, tenantID, string(env)).Scan(&member)
		case KindEmail, KindPhone, KindVPA:
			norm, nerr := NormalizeEntry(kind, value)
			if nerr != nil {
				return nil
			}
			// Entries written before value hashes (value_hash NULL) still match on the plaintext
			// until the backfill converts them.
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blocklist_entries WHERE list_id=$1
				AND (value_hash = $6 OR (value_hash IS NULL AND value = $2))
				AND tenant_id=$4 AND environment=$5 AND (expires_at IS NULL OR expires_at > $3))`,
				id, norm, now, tenantID, string(env), p.ListValueHash(tenantID, string(env), kind, norm)).Scan(&member)
		default:
			norm, nerr := NormalizeEntry(kind, value)
			if nerr != nil {
				return nil // a value that cannot be normalised cannot be on the list
			}
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blocklist_entries WHERE list_id=$1 AND value=$2
				AND tenant_id=$4 AND environment=$5 AND (expires_at IS NULL OR expires_at > $3))`,
				id, norm, now, tenantID, string(env)).Scan(&member)
		}
	})
	return member, ok, err
}

// RecordAttempt stores a velocity event for every dimension present in the input, inside the
// caller's transaction (the attempt-creating transaction).
func (p *PGFacts) RecordAttempt(ctx context.Context, tx db.Tx, in Input) error {
	for dim := range velocityDimensions {
		v := in.DimensionValue(dim)
		if v == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO velocity_events (tenant_id, environment, dimension, key_hash, amount, currency, at)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, in.TenantID, string(in.Environment), dim, KeyHash(p.Pepper, dim, v),
			in.Routing.Amount, in.Routing.Currency, p.now()); err != nil {
			return err
		}
	}
	return nil
}

// PurgeVelocity deletes events older than the longest window (retention job).
func PurgeVelocity(ctx context.Context, d *db.DB, before time.Time) (int64, error) {
	var n int64
	err := d.System(ctx, func(tx db.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM velocity_events WHERE at < $1`, before)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// StoredRuleSet is a versioned rule set.
type StoredRuleSet struct {
	Version   int             `json:"version"`
	Document  json.RawMessage `json:"document"`
	UpdatedBy string          `json:"updated_by,omitempty"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// LoadRuleSet returns the latest rule set of the transaction's scope (nil when none).
func LoadRuleSet(ctx context.Context, tx db.Tx, s db.Scope) (*RuleSet, *StoredRuleSet, error) {
	st := &StoredRuleSet{}
	var by *string
	err := tx.QueryRow(ctx, `SELECT version, document, updated_by, updated_at FROM risk_rule_sets WHERE tenant_id=$1 AND environment=$2
		ORDER BY version DESC LIMIT 1`, s.TenantID, s.Environment).Scan(&st.Version, &st.Document, &by, &st.UpdatedAt)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if by != nil {
		st.UpdatedBy = *by
	}
	rs, err := Parse(st.Document)
	if err != nil {
		return nil, nil, err
	}
	return rs, st, nil
}

// SaveRuleSet validates and stores a new rule set version.
func SaveRuleSet(ctx context.Context, tx db.Tx, s db.Scope, doc []byte, by string) (*StoredRuleSet, []routing.Issue, error) {
	rs, err := Parse(doc)
	if err != nil {
		return nil, []routing.Issue{{Code: "invalid_document", Message: err.Error()}}, nil
	}
	if issues := Validate(rs); len(issues) > 0 {
		return nil, issues, nil
	}
	canon, err := json.Marshal(rs)
	if err != nil {
		return nil, nil, err
	}
	st := &StoredRuleSet{Document: canon, UpdatedBy: by}
	err = tx.QueryRow(ctx, `INSERT INTO risk_rule_sets (tenant_id, environment, version, document, updated_by)
		SELECT $1, $2, coalesce(max(version),0)+1, $3, $4 FROM risk_rule_sets WHERE tenant_id=$1 AND environment=$2
		RETURNING version, updated_at`, s.TenantID, s.Environment, canon, by).Scan(&st.Version, &st.UpdatedAt)
	return st, nil, err
}
