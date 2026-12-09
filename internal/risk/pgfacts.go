package risk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/pepper"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/stamp"
)

// PGFacts stores velocity counters and lists in PostgreSQL (06 §6.10). Velocity keys are
// peppered hashes: raw personal values never reach the counters table.
type PGFacts struct {
	DB     *db.DB
	Pepper []byte
	// PreviousPepper is the pepper being rotated away from (PAYMESH_SECRET_PEPPER_PREVIOUS). While
	// it is set, velocity counts include events recorded under it (new events use Pepper), and
	// blocklist entries hashed under it still match and are re-keyed when matched (ASVS V1.6.3).
	// Keep it for at least MaxVelocityWindow, or counters restart from zero at the rotation.
	PreviousPepper []byte
	Now            func() time.Time
	// Log receives lazy re-keying failures (nil: slog.Default()).
	Log *slog.Logger
}

// peppers returns the current pepper and, during a rotation, the previous one.
func (p *PGFacts) peppers() pepper.Set {
	return pepper.Set{Current: p.Pepper, Previous: p.PreviousPepper}
}

// PepperID is the fingerprint of the pepper new hashes are keyed with (blocklist_entries.pepper_id).
func (p *PGFacts) PepperID() string { return pepper.ID(p.Pepper) }

func (p *PGFacts) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

func (p *PGFacts) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Velocity counts attempts or sums amounts for a dimension value over the window. During a
// pepper rotation it counts the events keyed under either pepper, so a rotation does not reset
// the counters (events recorded before it carry the previous pepper's hash).
func (p *PGFacts) Velocity(ctx context.Context, tenantID string, env sdk.Environment, f VelocityField, value, currency string) (int64, error) {
	var keys []string
	for _, pep := range p.peppers().All() {
		keys = append(keys, KeyHash(pep, f.Dimension, value))
	}
	since := p.now().Add(-f.Window)
	var n int64
	err := p.DB.TenantRead(ctx, db.Scope{TenantID: tenantID, Environment: string(env)}, func(tx db.Tx) error {
		q := `SELECT count(*) FROM velocity_events WHERE tenant_id=$1 AND environment=$2 AND dimension=$3 AND key_hash = ANY($4) AND at >= $5`
		args := []any{tenantID, string(env), f.Dimension, keys, since}
		if f.Metric == "amount" {
			q = `SELECT coalesce(sum(amount),0) FROM velocity_events WHERE tenant_id=$1 AND environment=$2 AND dimension=$3 AND key_hash = ANY($4) AND at >= $5 AND currency=$6`
			args = append(args, currency)
		}
		return tx.QueryRow(ctx, q, args...).Scan(&n)
	})
	return n, err
}

// InList reports list membership. Lists are referenced by name; the list kind decides the
// match semantics (CIDR for IPs, prefix for BINs, domain suffix for email domains, lookup hash
// for emails, phones and VPAs). Prefix and suffix matches compare substrings rather than use
// LIKE, so a '%' or '_' in a stored entry is not a wildcard. During a pepper rotation a hashed
// entry matches under either pepper, and an entry still hashed under the previous one is
// re-keyed afterwards (the normalised value is at hand only now).
func (p *PGFacts) InList(ctx context.Context, tenantID string, env sdk.Environment, list, field, value string) (bool, bool, error) {
	var member, ok, stale bool
	var staleKind, staleNorm string
	sc := db.Scope{TenantID: tenantID, Environment: string(env)}
	err := p.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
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
			ip, perr := netip.ParseAddr(strings.TrimSpace(value))
			if perr != nil {
				return nil
			}
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blocklist_entries WHERE list_id=$1 AND value_cidr >>= $2::inet
				AND tenant_id=$4 AND environment=$5 AND (expires_at IS NULL OR expires_at > $3))`,
				id, ip.Unmap().WithZone(""), now, tenantID, string(env)).Scan(&member)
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
			hashes := p.ListValueHashes(tenantID, string(env), kind, norm)
			var prev []byte // NULL outside a rotation: the second EXISTS is then false
			if len(hashes) > 1 {
				prev = hashes[1]
			}
			staleKind, staleNorm = kind, norm
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blocklist_entries WHERE list_id=$1
				AND (value_hash = ANY($6) OR (value_hash IS NULL AND value = $2))
				AND tenant_id=$4 AND environment=$5 AND (expires_at IS NULL OR expires_at > $3)),
				$7::bytea IS NOT NULL AND EXISTS (SELECT 1 FROM blocklist_entries WHERE list_id=$1 AND value_hash = $7
				AND tenant_id=$4 AND environment=$5)`,
				id, norm, now, tenantID, string(env), hashes, prev).Scan(&member, &stale)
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
	if err == nil && stale {
		p.rekeyLater(ctx, sc, staleKind, staleNorm)
	}
	return member, ok, err
}

// rekeyLater re-keys the scope's entries of a value still hashed under the previous pepper, in
// its own transaction (InList reads in a read-only one). A failure only leaves the entries
// under the previous pepper, where they keep matching: it is logged, never returned.
func (p *PGFacts) rekeyLater(ctx context.Context, sc db.Scope, kind, norm string) {
	err := p.DB.Tenant(ctx, sc, func(tx db.Tx) error { return p.rekeyPrevious(ctx, tx, sc, kind, norm) })
	if err != nil {
		p.log().Warn("blocklist entry not re-keyed to the current pepper", "component", "risk", "tenant_id", sc.TenantID,
			"environment", sc.Environment, "kind", kind, "error", err)
	}
}

// RecordAttempt stores a velocity event for every dimension present in the input, inside the
// caller's transaction (the attempt-creating transaction).
func (p *PGFacts) RecordAttempt(ctx context.Context, tx db.Tx, in Input) error {
	for dim := range velocityDimensions {
		v := in.DimensionValue(dim)
		if v == "" {
			continue
		}
		// New events are keyed under the current pepper only.
		if err := db.Later(ctx, tx, `INSERT INTO velocity_events (tenant_id, environment, dimension, key_hash, amount, currency, at)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, in.TenantID, string(in.Environment), dim, KeyHash(p.Pepper, dim, v),
			in.Routing.Amount, in.Routing.Currency, p.now()); err != nil {
			return err
		}
	}
	return nil
}

// StoredRuleSet is a versioned rule set.
type StoredRuleSet struct {
	Version   int             `json:"version"`
	Document  json.RawMessage `json:"document"`
	UpdatedBy string          `json:"updated_by,omitempty"`
	UpdatedAt stamp.Time      `json:"updated_at"`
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

// listFields are the fields whose values a list of each kind can hold. Metadata can hold anything.
var listFields = map[string][]string{
	KindVPA: {"upi.vpa"}, KindEmail: {"customer.email"}, KindEmailDomain: {"customer.email", "customer.email_domain"},
	KindPhone: {"customer.phone"}, KindIP: {"ip"}, KindBIN: {"card.bin"}, KindCustomer: {"customer.id"},
	KindCountry: {"ip_country", "billing.country", "card.issuer_country"}, KindFingerprint: {"card.fingerprint"},
}

// CheckLists lists the in_list conditions whose list holds another kind of value. Stored rule sets
// may have some: they never match.
func CheckLists(ctx context.Context, tx db.Tx, s db.Scope, rs *RuleSet) ([]routing.Issue, error) {
	rows, err := tx.Query(ctx, `SELECT name, kind FROM blocklists WHERE tenant_id=$1 AND environment=$2`, s.TenantID, s.Environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	kinds := map[string]string{}
	for k := range listFields {
		kinds[k] = k // a list named after a kind gets that kind
	}
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return nil, err
		}
		kinds[name] = kind
	}
	var issues []routing.Issue
	for i, r := range rs.Rules {
		r.When.Walk(func(l *routing.Condition) {
			name, _ := l.Value.(string)
			kind, known := kinds[name]
			if l.Op == "in_list" && known && !slices.Contains(listFields[kind], l.Field) && !strings.HasPrefix(l.Field, "metadata.") {
				issues = append(issues, routing.Issue{Path: fmt.Sprintf("rules[%d].when", i), Code: "list_kind_mismatch",
					Message: fmt.Sprintf("list %q holds %s entries, which %s never is", name, kind, l.Field)})
			}
		})
	}
	return issues, rows.Err()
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
	if issues, err := CheckLists(ctx, tx, s, rs); err != nil || len(issues) > 0 {
		return nil, issues, err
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
