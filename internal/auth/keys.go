package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// Key kinds and their prefixes.
var kindPrefix = map[string]string{"secret": "sk", "restricted": "rk", "publishable": "pk"}

const (
	lookupLen = 14
	secretLen = 32
)

// Errors.
var (
	ErrInvalidKey     = errors.New("invalid API key")
	ErrKeyExpired     = errors.New("API key expired or revoked")
	ErrIPNotAllowed   = errors.New("request IP not in the key's allowlist")
	ErrEnvironmentKey = errors.New("key environment does not match")
)

// Keys manages API keys.
type Keys struct {
	DB     *db.DB
	Pepper []byte

	mu       sync.Mutex
	lastUsed map[string]time.Time
}

// NewKeys creates the key service.
func NewKeys(d *db.DB, pepper []byte) *Keys {
	return &Keys{DB: d, Pepper: pepper, lastUsed: map[string]time.Time{}}
}

// ParsedKey is the structure of a key string: <sk|rk|pk>_<test|live>_<lookup><secret>.
type ParsedKey struct {
	Kind        string
	Environment string
	LookupID    string
}

// ParseKey splits a key string. It does not verify it.
func ParseKey(raw string) (ParsedKey, bool) {
	parts := strings.SplitN(raw, "_", 3)
	if len(parts) != 3 {
		return ParsedKey{}, false
	}
	var kind string
	for k, p := range kindPrefix {
		if p == parts[0] {
			kind = k
		}
	}
	if kind == "" || (parts[1] != "test" && parts[1] != "live") || len(parts[2]) != lookupLen+secretLen {
		return ParsedKey{}, false
	}
	for _, r := range parts[2] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return ParsedKey{}, false
		}
	}
	return ParsedKey{Kind: kind, Environment: parts[1], LookupID: parts[2][:lookupLen]}, true
}

func (k *Keys) verifier(raw string) []byte {
	m := hmac.New(sha256.New, k.Pepper)
	m.Write([]byte("paymesh-api-key-v1\x00"))
	m.Write([]byte(raw))
	return m.Sum(nil)
}

// NewKeySpec describes a key to create.
type NewKeySpec struct {
	TenantID    string
	Environment string
	Kind        string
	Name        string
	Scopes      []string
	IPAllowlist []netip.Prefix
	ExpiresAt   *time.Time
	CreatedBy   string
}

// APIKey is the stored key (never the secret).
type APIKey struct {
	ID          string     `json:"id"`
	Object      string     `json:"object"`
	Name        string     `json:"name"`
	Kind        string     `json:"kind"`
	Environment string     `json:"environment"`
	Livemode    bool       `json:"livemode"`
	Display     string     `json:"display"`
	Scopes      []string   `json:"scopes"`
	IPAllowlist []string   `json:"ip_allowlist,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	CreatedBy   string     `json:"created_by,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	// Secret is set only in the create/roll response (shown once, REQ-AUTH-001).
	Secret string `json:"secret,omitempty"`
}

// Create inserts a key inside tx and returns it with the secret (shown once).
func (k *Keys) Create(ctx context.Context, tx db.Tx, s NewKeySpec) (*APIKey, error) {
	prefix, ok := kindPrefix[s.Kind]
	if !ok {
		return nil, fmt.Errorf("unknown key kind %q", s.Kind)
	}
	if s.Environment != "test" && s.Environment != "live" {
		return nil, fmt.Errorf("invalid environment %q", s.Environment)
	}
	if s.Kind == "restricted" && len(s.Scopes) == 0 {
		return nil, errors.New("restricted keys need at least one scope")
	}
	for _, sc := range s.Scopes {
		if !ValidScope(sc) {
			return nil, fmt.Errorf("unknown scope %q", sc)
		}
	}
	if s.Kind != "restricted" {
		s.Scopes = []string{}
	}
	if len(k.Pepper) == 0 {
		return nil, errors.New("server pepper not configured")
	}
	lookup := ids.Random(lookupLen)
	raw := prefix + "_" + s.Environment + "_" + lookup + ids.Random(secretLen)
	id := ids.New("key_")
	display := prefix + "_" + s.Environment + "_" + lookup[:4] + "…" + raw[len(raw)-4:]
	var cidrs []netip.Prefix
	for _, p := range s.IPAllowlist {
		cidrs = append(cidrs, p.Masked())
	}
	var createdAt time.Time
	err := tx.QueryRow(ctx, `INSERT INTO api_keys (id, lookup_id, tenant_id, environment, kind, name, display, verifier, scopes, ip_allowlist, expires_at, created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,NULLIF($12,'')) RETURNING created_at`,
		id, lookup, s.TenantID, s.Environment, s.Kind, s.Name, display, k.verifier(raw), s.Scopes, nilIfEmpty(cidrs), s.ExpiresAt, s.CreatedBy).Scan(&createdAt)
	if err != nil {
		return nil, err
	}
	out := &APIKey{ID: id, Object: "api_key", Name: s.Name, Kind: s.Kind, Environment: s.Environment, Livemode: s.Environment == "live",
		Display: display, Scopes: s.Scopes, ExpiresAt: s.ExpiresAt, CreatedBy: s.CreatedBy, CreatedAt: createdAt, Secret: raw}
	for _, p := range cidrs {
		out.IPAllowlist = append(out.IPAllowlist, p.String())
	}
	return out, nil
}

func nilIfEmpty(p []netip.Prefix) any {
	if len(p) == 0 {
		return nil
	}
	return p
}

// Authenticate verifies a key string. env, when non-empty, must match the key's environment.
func (k *Keys) Authenticate(ctx context.Context, raw string, ip netip.Addr) (*Principal, error) {
	pk, ok := ParseKey(raw)
	if !ok || len(k.Pepper) == 0 {
		return nil, ErrInvalidKey
	}
	var (
		id, tenant, env, kind string
		verifier              []byte
		scopes                []string
		allow                 []netip.Prefix
		expires, revoked      *time.Time
		tenantStatus          string
	)
	err := k.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT k.id, k.tenant_id, k.environment, k.kind, k.verifier, k.scopes, k.ip_allowlist, k.expires_at, k.revoked_at, t.status
			FROM api_keys k JOIN tenants t ON t.id = k.tenant_id WHERE k.lookup_id = $1`, pk.LookupID).
			Scan(&id, &tenant, &env, &kind, &verifier, &scopes, &allow, &expires, &revoked, &tenantStatus)
	})
	want := k.verifier(raw)
	if errors.Is(err, pgx.ErrNoRows) {
		hmac.Equal(want, want) // constant work on miss
		return nil, ErrInvalidKey
	}
	if err != nil {
		return nil, err
	}
	if !hmac.Equal(want, verifier) || kind != pk.Kind || env != pk.Environment {
		return nil, ErrInvalidKey
	}
	now := time.Now()
	if revoked != nil && !revoked.After(now) || expires != nil && !expires.After(now) || tenantStatus != "active" {
		return nil, ErrKeyExpired
	}
	if len(allow) > 0 {
		okIP := false
		for _, p := range allow {
			if ip.IsValid() && p.Contains(ip.Unmap()) {
				okIP = true
				break
			}
		}
		if !okIP {
			return nil, ErrIPNotAllowed
		}
	}
	k.touch(ctx, id)
	return &Principal{Kind: KindAPIKey, TenantID: tenant, Environment: env, KeyID: id, KeyKind: kind, Scopes: scopes}, nil
}

// touch updates last_used_at at most once a minute per key, asynchronously.
func (k *Keys) touch(ctx context.Context, id string) {
	k.mu.Lock()
	last, ok := k.lastUsed[id]
	now := time.Now()
	if ok && now.Sub(last) < time.Minute {
		k.mu.Unlock()
		return
	}
	k.lastUsed[id] = now
	if len(k.lastUsed) > 100000 {
		k.lastUsed = map[string]time.Time{}
	}
	k.mu.Unlock()
	go func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = k.DB.System(c, func(tx db.Tx) error {
			_, err := tx.Exec(c, `UPDATE api_keys SET last_used_at = now() WHERE id = $1`, id)
			return err
		})
	}()
}

const keyColumns = `id, name, kind, environment, display, scopes, ip_allowlist, expires_at, revoked_at, last_used_at, coalesce(created_by,''), created_at`

func scanKey(row pgx.Row) (*APIKey, error) {
	var a APIKey
	var allow []netip.Prefix
	if err := row.Scan(&a.ID, &a.Name, &a.Kind, &a.Environment, &a.Display, &a.Scopes, &allow, &a.ExpiresAt, &a.RevokedAt,
		&a.LastUsedAt, &a.CreatedBy, &a.CreatedAt); err != nil {
		return nil, db.NotFound(err)
	}
	a.Object = "api_key"
	a.Livemode = a.Environment == "live"
	for _, p := range allow {
		a.IPAllowlist = append(a.IPAllowlist, p.String())
	}
	if a.Scopes == nil {
		a.Scopes = []string{}
	}
	return &a, nil
}

// ListKeys returns the tenant's keys in the transaction's environment (tenant-scoped transaction).
func ListKeys(ctx context.Context, tx db.Tx, tenantID string) ([]*APIKey, error) {
	rows, err := tx.Query(ctx, `SELECT `+keyColumns+` FROM api_keys WHERE tenant_id = $1 ORDER BY created_at DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*APIKey
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// GetKey returns one key of a tenant.
func GetKey(ctx context.Context, tx db.Tx, tenantID, id string) (*APIKey, error) {
	return scanKey(tx.QueryRow(ctx, `SELECT `+keyColumns+` FROM api_keys WHERE id = $1 AND tenant_id = $2`, id, tenantID))
}

// Revoke revokes a key of a tenant now (or at `at`).
func Revoke(ctx context.Context, tx db.Tx, tenantID, id string, at time.Time) (*APIKey, error) {
	return scanKey(tx.QueryRow(ctx, `UPDATE api_keys SET revoked_at = LEAST(coalesce(revoked_at, $2), $2) WHERE id = $1 AND tenant_id = $3 RETURNING `+keyColumns,
		id, at, tenantID))
}

// Roll creates a replacement key with the same properties; the old key expires after overlap
// (0–7 days, REQ-AUTH-003).
func (k *Keys) Roll(ctx context.Context, tx db.Tx, tenantID, id string, overlap time.Duration, by string) (*APIKey, error) {
	if overlap < 0 || overlap > 7*24*time.Hour {
		return nil, errors.New("old key expiry must be between 0 and 168 hours")
	}
	old, err := GetKey(ctx, tx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if old.RevokedAt != nil && !old.RevokedAt.After(time.Now()) {
		return nil, ErrKeyExpired
	}
	var allow []netip.Prefix
	for _, s := range old.IPAllowlist {
		if p, err := netip.ParsePrefix(s); err == nil {
			allow = append(allow, p)
		}
	}
	nk, err := k.Create(ctx, tx, NewKeySpec{TenantID: tenantID, Environment: old.Environment, Kind: old.Kind, Name: old.Name,
		Scopes: old.Scopes, IPAllowlist: allow, ExpiresAt: old.ExpiresAt, CreatedBy: by})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE api_keys SET revoked_at = $2, rolled_to = $3 WHERE id = $1 AND tenant_id = $4`,
		id, time.Now().Add(overlap), nk.ID, tenantID); err != nil {
		return nil, err
	}
	return nk, nil
}
