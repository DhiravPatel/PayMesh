package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/pepper"
	"github.com/paymesh/paymesh/internal/stamp"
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
	// ErrKeyRolled: a key is rolled once; its replacement is rolled next (REQ-AUTH-003).
	ErrKeyRolled = errors.New("API key was already rolled")
)

// IPNotAllowedError is ErrIPNotAllowed with the key it is about: a valid key used from an address
// its allowlist refuses may have leaked, so the refusal is recorded under that key.
type IPNotAllowedError struct{ Key *Principal }

func (*IPNotAllowedError) Error() string { return ErrIPNotAllowed.Error() }
func (*IPNotAllowedError) Unwrap() error { return ErrIPNotAllowed }

// Keys manages API keys.
type Keys struct {
	DB     *db.DB
	Pepper []byte
	// Previous is the pepper being rotated away from (PAYMESH_SECRET_PEPPER_PREVIOUS). A key whose
	// verifier it keyed still authenticates, and its verifier is then rewritten under Pepper
	// (lazy re-keying, ASVS V1.6.3), so `paymesh keys pepper-status` can tell when no active
	// key depends on it any more.
	Previous []byte
	// Log receives re-keying failures (nil: slog.Default()).
	Log *slog.Logger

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

func (k *Keys) verifier(raw string) []byte { return keyVerifier(k.Pepper, raw) }

func keyVerifier(pep []byte, raw string) []byte {
	m := hmac.New(sha256.New, pep)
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
	// DailyRefundLimit caps the refunds the key may create over any 24 hours, per currency, in
	// minor units (09 §9.3 "refund limits per day per key"); nil means no limit.
	DailyRefundLimit *int64
}

// APIKey is the stored key (never the secret).
type APIKey struct {
	ID          string      `json:"id"`
	Object      string      `json:"object"`
	Name        string      `json:"name"`
	Kind        string      `json:"kind"`
	Environment string      `json:"environment"`
	Livemode    bool        `json:"livemode"`
	Display     string      `json:"display"`
	Scopes      []string    `json:"scopes"`
	IPAllowlist []string    `json:"ip_allowlist,omitempty"`
	ExpiresAt   *stamp.Time `json:"expires_at,omitempty"`
	RevokedAt   *stamp.Time `json:"revoked_at,omitempty"`
	LastUsedAt  *stamp.Time `json:"last_used_at,omitempty"`
	CreatedBy   string      `json:"created_by,omitempty"`
	CreatedAt   stamp.Time  `json:"created_at"`
	// DailyRefundLimit: see NewKeySpec.
	DailyRefundLimit *int64 `json:"daily_refund_limit"`
	// RolledTo is the replacement key's id once the key was rolled.
	RolledTo string `json:"-"`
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
	if s.DailyRefundLimit != nil && (*s.DailyRefundLimit < 0 || s.Kind == "publishable") {
		return nil, errors.New("daily refund limit must be at least 0, on a secret or restricted key")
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
	err := tx.QueryRow(ctx, `INSERT INTO api_keys (id, lookup_id, tenant_id, environment, kind, name, display, verifier, scopes, ip_allowlist,
			expires_at, created_by, daily_refund_limit, pepper_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,NULLIF($12,''),$13,$14) RETURNING created_at`,
		id, lookup, s.TenantID, s.Environment, s.Kind, s.Name, display, k.verifier(raw), s.Scopes, nilIfEmpty(cidrs), s.ExpiresAt, s.CreatedBy,
		s.DailyRefundLimit, pepper.ID(k.Pepper)).Scan(&createdAt)
	if err != nil {
		return nil, err
	}
	out := &APIKey{ID: id, Object: "api_key", Name: s.Name, Kind: s.Kind, Environment: s.Environment, Livemode: s.Environment == "live",
		Display: display, Scopes: s.Scopes, ExpiresAt: stamp.Ptr(s.ExpiresAt), CreatedBy: s.CreatedBy, CreatedAt: stamp.At(createdAt), Secret: raw,
		DailyRefundLimit: s.DailyRefundLimit}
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
	// Both verifiers are computed and compared whenever a previous pepper is set, found or not,
	// so the response time does not tell which pepper keyed a key.
	want := k.verifier(raw)
	var wantPrev []byte
	if len(k.Previous) > 0 {
		wantPrev = keyVerifier(k.Previous, raw)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		hmac.Equal(want, want) // constant work on miss
		if wantPrev != nil {
			hmac.Equal(wantPrev, wantPrev)
		}
		return nil, ErrInvalidKey
	}
	if err != nil {
		return nil, err
	}
	current := hmac.Equal(want, verifier)
	previous := wantPrev != nil && hmac.Equal(wantPrev, verifier)
	if !current && !previous || kind != pk.Kind || env != pk.Environment {
		return nil, ErrInvalidKey
	}
	if previous && !current {
		k.rekey(ctx, id, verifier, want)
	}
	now := time.Now()
	if revoked != nil && !revoked.After(now) || expires != nil && !expires.After(now) || tenantStatus != "active" {
		return nil, ErrKeyExpired
	}
	p := &Principal{Kind: KindAPIKey, TenantID: tenant, Environment: env, KeyID: id, KeyKind: kind, Scopes: scopes}
	if len(allow) > 0 {
		okIP := false
		for _, n := range allow {
			if ip.IsValid() && n.Contains(ip.Unmap()) {
				okIP = true
				break
			}
		}
		if !okIP {
			return nil, &IPNotAllowedError{Key: p}
		}
	}
	k.touch(ctx, id)
	return p, nil
}

// rekey rewrites a verifier keyed by the previous pepper under the current one. The caller
// proved the key, so the new verifier is computed from it; nothing else changes. The guard on
// the old verifier makes concurrent requests with the same key harmless. A failure leaves the
// old verifier, which keeps working while the previous pepper is configured: it is logged and
// never fails the request.
func (k *Keys) rekey(ctx context.Context, id string, old, verifier []byte) {
	err := k.DB.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE api_keys SET verifier = $2, pepper_id = $3 WHERE id = $1 AND verifier = $4`,
			id, verifier, pepper.ID(k.Pepper), old)
		return err
	})
	if err != nil {
		log := k.Log
		if log == nil {
			log = slog.Default()
		}
		log.Warn("API key verifier not re-keyed to the current pepper", "component", "auth", "key_id", id, "error", err)
	}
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

const keyColumns = `id, name, kind, environment, display, scopes, ip_allowlist, expires_at, revoked_at, last_used_at, coalesce(created_by,''), created_at,
	daily_refund_limit, coalesce(rolled_to,'')`

func scanKey(row pgx.Row) (*APIKey, error) {
	var a APIKey
	var allow []netip.Prefix
	if err := row.Scan(&a.ID, &a.Name, &a.Kind, &a.Environment, &a.Display, &a.Scopes, &allow, &a.ExpiresAt, &a.RevokedAt,
		&a.LastUsedAt, &a.CreatedBy, &a.CreatedAt, &a.DailyRefundLimit, &a.RolledTo); err != nil {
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

// The statements below filter on environment as well as tenant_id: row-level security does
// the same, but it does not apply to a superuser or BYPASSRLS connection, and a key of the
// other environment must then still be a plain resource_missing (REQ-AUTH-002).

// ListKeys returns the tenant's keys in env (tenant-scoped transaction).
func ListKeys(ctx context.Context, tx db.Tx, tenantID, env string) ([]*APIKey, error) {
	rows, err := tx.Query(ctx, `SELECT `+keyColumns+` FROM api_keys WHERE tenant_id = $1 AND environment = $2 ORDER BY created_at DESC`,
		tenantID, env)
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

// GetKey returns one key of a tenant in env.
func GetKey(ctx context.Context, tx db.Tx, tenantID, env, id string) (*APIKey, error) {
	return scanKey(tx.QueryRow(ctx, `SELECT `+keyColumns+` FROM api_keys WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
		id, tenantID, env))
}

// lockKey returns one key of a tenant in env, locked until the end of tx.
func lockKey(ctx context.Context, tx db.Tx, tenantID, env, id string) (*APIKey, error) {
	return scanKey(tx.QueryRow(ctx, `SELECT `+keyColumns+` FROM api_keys WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR UPDATE`,
		id, tenantID, env))
}

// Revoke revokes a key of a tenant in env now (or at `at`). It never extends a key's life. A rolled
// key that is revoked no longer hands its batches over to its replacement.
func Revoke(ctx context.Context, tx db.Tx, tenantID, env, id string, at time.Time) (*APIKey, error) {
	return scanKey(tx.QueryRow(ctx, `UPDATE api_keys SET revoked_at = LEAST(coalesce(revoked_at, $2), $2), roll_handover = false
		WHERE id = $1 AND tenant_id = $3 AND environment = $4 RETURNING `+keyColumns,
		id, at, tenantID, env))
}

// Roll creates a replacement key with the same properties; the old key expires after overlap
// (0–7 days, REQ-AUTH-003). A key is rolled once (ErrKeyRolled): rolling it again would
// otherwise move its expiry and keep a superseded, possibly leaked, key alive indefinitely.
// For the same reason the old key's expiry only ever moves earlier.
func (k *Keys) Roll(ctx context.Context, tx db.Tx, tenantID, env, id string, overlap time.Duration, by string) (*APIKey, error) {
	if overlap < 0 || overlap > 7*24*time.Hour {
		return nil, errors.New("old key expiry must be between 0 and 168 hours")
	}
	// Locked, so a concurrent Update either waits for the roll (and then sees it) or is seen by it.
	old, err := lockKey(ctx, tx, tenantID, env, id)
	if err != nil {
		return nil, err
	}
	if old.RevokedAt != nil && !old.RevokedAt.After(time.Now()) {
		return nil, ErrKeyExpired
	}
	if old.RolledTo != "" {
		return nil, ErrKeyRolled
	}
	var allow []netip.Prefix
	for _, s := range old.IPAllowlist {
		if p, err := netip.ParsePrefix(s); err == nil {
			allow = append(allow, p)
		}
	}
	nk, err := k.Create(ctx, tx, NewKeySpec{TenantID: tenantID, Environment: old.Environment, Kind: old.Kind, Name: old.Name,
		Scopes: old.Scopes, IPAllowlist: allow, ExpiresAt: old.ExpiresAt.Std(), CreatedBy: by, DailyRefundLimit: old.DailyRefundLimit})
	if err != nil {
		return nil, err
	}
	// rolled_to IS NULL also settles two concurrent rolls: the second updates no row and its
	// transaction (with its new key) is rolled back.
	// roll_handover: work the old key started (batches) goes on with the new key, unless the old key
	// stops at once, which is how a leaked key is rolled.
	tag, err := tx.Exec(ctx, `UPDATE api_keys SET revoked_at = LEAST(coalesce(revoked_at, $2), $2), rolled_to = $3, roll_handover = $6
		WHERE id = $1 AND tenant_id = $4 AND environment = $5 AND rolled_to IS NULL`,
		id, time.Now().Add(overlap), nk.ID, tenantID, env, overlap > 0)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() != 1 {
		return nil, ErrKeyRolled
	}
	return nk, nil
}

// maxRolls bounds the walk along rolled_to: a key is rolled once, so a chain grows by one key per roll.
const maxRolls = 1000

// KeyFamily returns the ids of the keys linked to id by rolls, oldest first, and the newest of them
// (the one never rolled). A key and the keys it replaced share one refund budget, and work that a
// key started (a batch) carries on with its replacement. It reads by id like Authenticate (a
// platform key acting on a sub-tenant belongs to the platform's tenant): run it in a System
// transaction, or a tenant one of the key's own tenant. Rolls keep a key's tenant and environment:
// tenantID and env are the key's. db.ErrNotFound: no such key.
func KeyFamily(ctx context.Context, tx db.Tx, tenantID, env, id string) (ids []string, newest string, err error) {
	rows, err := tx.Query(ctx, `WITH RECURSIVE
		later(id, rolled_to, n) AS (
			SELECT id, rolled_to, 0 FROM api_keys WHERE id = $1 AND tenant_id = $3 AND environment = $4
			UNION ALL SELECT k.id, k.rolled_to, l.n + 1 FROM api_keys k JOIN later l ON k.id = l.rolled_to
				WHERE k.tenant_id = $3 AND k.environment = $4 AND l.n < $2),
		earlier(id, n) AS (
			SELECT id, 0 FROM api_keys WHERE id = $1 AND tenant_id = $3 AND environment = $4
			UNION ALL SELECT k.id, e.n - 1 FROM api_keys k JOIN earlier e ON k.rolled_to = e.id
				WHERE k.tenant_id = $3 AND k.environment = $4 AND e.n > -$2)
		SELECT id, n, rolled_to IS NULL FROM later
		UNION ALL SELECT id, n, false FROM earlier WHERE n < 0
		ORDER BY 2`, id, maxRolls, tenantID, env)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var kid string
		var n int
		var last bool
		if err := rows.Scan(&kid, &n, &last); err != nil {
			return nil, "", err
		}
		ids = append(ids, kid)
		if last {
			newest = kid
		}
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	if len(ids) == 0 {
		return nil, "", db.ErrNotFound
	}
	if newest == "" { // the walk stopped at maxRolls
		newest = ids[len(ids)-1]
	}
	return ids, newest, nil
}

// HandedOver returns the key that carries on the work id started: id itself, or the key it was rolled
// to when the roll handed over (an overlap, and no revocation since), and so on. Whether that key
// still works is the caller's to check. Same transactions and arguments as KeyFamily.
func HandedOver(ctx context.Context, tx db.Tx, tenantID, env, id string) (string, error) {
	var to string
	err := tx.QueryRow(ctx, `WITH RECURSIVE later(id, rolled_to, handover, n) AS (
			SELECT id, rolled_to, roll_handover, 0 FROM api_keys WHERE id = $1 AND tenant_id = $3 AND environment = $4
			UNION ALL SELECT k.id, k.rolled_to, k.roll_handover, l.n + 1 FROM api_keys k JOIN later l ON k.id = l.rolled_to
				WHERE l.handover AND k.tenant_id = $3 AND k.environment = $4 AND l.n < $2)
		SELECT id FROM later ORDER BY n DESC LIMIT 1`, id, maxRolls, tenantID, env).Scan(&to)
	return to, db.NotFound(err)
}

// RefundBudget is what an API key may refund: its daily_refund_limit (nil: none), counted over the
// refunds of every key in Keys (KeyFamily, oldest first), so rolling a key does not start a new budget.
type RefundBudget struct {
	Limit *int64
	Keys  []string
}

// RefundBudget returns the refund budget of the key with id. It reads by id outside the tenant
// scope, as Authenticate does.
func (k *Keys) RefundBudget(ctx context.Context, id string) (RefundBudget, error) {
	var b RefundBudget
	err := k.DB.System(ctx, func(tx db.Tx) error {
		var tenantID, env string
		if err := tx.QueryRow(ctx, `SELECT tenant_id, environment, daily_refund_limit FROM api_keys WHERE id = $1`, id).Scan(&tenantID, &env, &b.Limit); err != nil {
			return db.NotFound(err)
		}
		var err error
		b.Keys, _, err = KeyFamily(ctx, tx, tenantID, env, id)
		return err
	})
	return b, err
}

// KeyUpdate is a change to a key; nil fields are left alone.
type KeyUpdate struct {
	Name *string
	// SetRefundLimit replaces daily_refund_limit with RefundLimit (nil: no limit).
	SetRefundLimit bool
	RefundLimit    *int64
	// IPAllowlist replaces the allowlist; an empty, non-nil slice removes it.
	IPAllowlist *[]netip.Prefix
}

// Update changes a key of a tenant in env. The refund limit and the IP allowlist are written to the
// keys it was rolled from too, so an old key that still works during its overlap follows them.
// Only a key that works and was not rolled can be changed: ErrKeyRolled, ErrKeyExpired otherwise.
func Update(ctx context.Context, tx db.Tx, tenantID, env, id string, u KeyUpdate) (*APIKey, error) {
	// Locked like Roll, so a roll does not copy the values this changes from before the change.
	cur, err := lockKey(ctx, tx, tenantID, env, id)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if cur.RolledTo != "" {
		return nil, ErrKeyRolled
	}
	if cur.RevokedAt != nil && !cur.RevokedAt.After(now) || cur.ExpiresAt != nil && !cur.ExpiresAt.After(now) {
		return nil, ErrKeyExpired
	}
	if u.SetRefundLimit && u.RefundLimit != nil && (*u.RefundLimit < 0 || cur.Kind == "publishable") {
		return nil, errors.New("daily refund limit must be at least 0, on a secret or restricted key")
	}
	family, _, err := KeyFamily(ctx, tx, tenantID, env, id)
	if err != nil {
		return nil, err
	}
	if u.Name != nil {
		if _, err := tx.Exec(ctx, `UPDATE api_keys SET name = $2 WHERE id = $1 AND tenant_id = $3 AND environment = $4`,
			id, *u.Name, tenantID, env); err != nil {
			return nil, err
		}
	}
	if u.SetRefundLimit {
		if _, err := tx.Exec(ctx, `UPDATE api_keys SET daily_refund_limit = $2 WHERE id = ANY($1) AND tenant_id = $3 AND environment = $4`,
			family, u.RefundLimit, tenantID, env); err != nil {
			return nil, err
		}
	}
	if u.IPAllowlist != nil {
		var cidrs []netip.Prefix
		for _, p := range *u.IPAllowlist {
			cidrs = append(cidrs, p.Masked())
		}
		if _, err := tx.Exec(ctx, `UPDATE api_keys SET ip_allowlist = $2 WHERE id = ANY($1) AND tenant_id = $3 AND environment = $4`,
			family, nilIfEmpty(cidrs), tenantID, env); err != nil {
			return nil, err
		}
	}
	return GetKey(ctx, tx, tenantID, env, id)
}
