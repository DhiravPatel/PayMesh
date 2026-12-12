package vault

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// AAD fields bound into every ciphertext (09 §9.1.2).
type AAD struct {
	TenantID    string
	Environment string
	ObjectType  string
	ObjectID    string
	Field       string
	KeyVersion  int
}

func (a AAD) bytes() []byte {
	// Length-prefixed so that no two distinct AADs serialise identically.
	var b []byte
	for _, s := range []string{"paymesh-aad-v1", a.TenantID, a.Environment, a.ObjectType, a.ObjectID, a.Field, strconv.Itoa(a.KeyVersion)} {
		b = binary.BigEndian.AppendUint32(b, uint32(len(s)))
		b = append(b, s...)
	}
	return b
}

type dekEntry struct {
	key     []byte
	expires time.Time
}

// Vault performs envelope encryption with per-tenant DEKs.
type Vault struct {
	db      *db.DB
	primary KEK
	keks    map[string]KEK // by ID, for unwrapping DEKs wrapped by older KEKs
	ttl     time.Duration
	maxSize int
	mu      sync.Mutex
	cache   map[string]dekEntry // tenant|version
	now     func() time.Time

	// Decrypts counts decryptions (exported as a metric by the caller).
	Decrypts atomic.Int64
}

// New creates a vault. Extra KEKs are used only to unwrap DEKs wrapped before a KEK rotation.
func New(d *db.DB, primary KEK, extra ...KEK) *Vault {
	v := &Vault{db: d, primary: primary, keks: map[string]KEK{primary.ID(): primary}, ttl: 5 * time.Minute,
		maxSize: 10000, cache: map[string]dekEntry{}, now: time.Now}
	for _, k := range extra {
		v.keks[k.ID()] = k
	}
	return v
}

// KEKID returns the primary KEK id.
func (v *Vault) KEKID() string { return v.primary.ID() }

func cacheKey(tenant string, version int) string { return tenant + "|" + strconv.Itoa(version) }

func (v *Vault) cached(tenant string, version int) []byte {
	v.mu.Lock()
	defer v.mu.Unlock()
	e, ok := v.cache[cacheKey(tenant, version)]
	if !ok || v.now().After(e.expires) {
		return nil
	}
	return e.key
}

func (v *Vault) store(tenant string, version int, key []byte) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.cache) >= v.maxSize {
		now := v.now()
		for k, e := range v.cache {
			if now.After(e.expires) {
				delete(v.cache, k)
			}
		}
		if len(v.cache) >= v.maxSize { // still full: drop an arbitrary entry
			for k := range v.cache {
				delete(v.cache, k)
				break
			}
		}
	}
	v.cache[cacheKey(tenant, version)] = dekEntry{key: key, expires: v.now().Add(v.ttl)}
}

// Purge drops cached DEKs (after DEK destruction or in tests).
func (v *Vault) Purge() {
	v.mu.Lock()
	v.cache = map[string]dekEntry{}
	v.mu.Unlock()
}

func (v *Vault) unwrap(ctx context.Context, kekID string, wrapped []byte) ([]byte, error) {
	k, ok := v.keks[kekID]
	if !ok {
		return nil, fmt.Errorf("data key wrapped by unknown KEK %q (configure the previous master key to rotate)", kekID)
	}
	return k.Unwrap(ctx, wrapped)
}

// dek loads a specific DEK version.
func (v *Vault) dek(ctx context.Context, tx db.Tx, tenant string, version int) ([]byte, error) {
	if k := v.cached(tenant, version); k != nil {
		return k, nil
	}
	var wrapped []byte
	var kekID, status string
	err := tx.QueryRow(ctx, `SELECT wrapped_dek, kek_id, status FROM data_keys WHERE tenant_id = $1 AND version = $2`,
		tenant, version).Scan(&wrapped, &kekID, &status)
	if err != nil {
		return nil, fmt.Errorf("load data key v%d: %w", version, db.NotFound(err))
	}
	if status == "destroyed" {
		return nil, fmt.Errorf("data key v%d was destroyed", version)
	}
	k, err := v.unwrap(ctx, kekID, wrapped)
	if err != nil {
		return nil, err
	}
	v.store(tenant, version, k)
	return k, nil
}

// dekLockClass is the first key of the per-tenant DEK advisory lock ("PMDK"); the second key is
// hashtext(tenant_id). A hash collision only makes a rotation wait for another tenant's writers.
const dekLockClass int32 = 0x504d444b

// lockDEKShared takes the tenant's DEK lock in shared mode until the transaction ends. Every
// transaction that encrypts under the active DEK holds it, so RotateDEK (exclusive) waits for
// writers that already chose the outgoing version to commit, and writers that arrive during a
// rotation wait for it and then see the new version. Without it, a value written under the old
// version could commit after ReencryptFields and DestroyRetired had run, under a destroyed key
// (09 §9.1.4). It must be its own statement, before the data_keys read: under READ COMMITTED
// (all PayMesh transactions) the next statement's snapshot then includes the rotation's commit.
// An advisory lock, unlike SELECT ... FOR SHARE, writes nothing to the hot data_keys row (no
// WAL or multixact per encrypted write) and is allowed in read-only transactions.
func lockDEKShared(ctx context.Context, tx db.Tx, tenant string) error {
	if err := db.Later(ctx, tx, `SELECT pg_advisory_xact_lock_shared($1, hashtext($2))`, dekLockClass, tenant); err != nil {
		return fmt.Errorf("lock data keys: %w", err)
	}
	return nil
}

// lockDEKExclusive takes the tenant's DEK lock exclusively until the transaction ends (rotation).
func lockDEKExclusive(ctx context.Context, tx db.Tx, tenant string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`, dekLockClass, tenant); err != nil {
		return fmt.Errorf("lock data keys: %w", err)
	}
	return nil
}

// activeDEK returns the tenant's active DEK, creating version 1 when none exists. It holds the
// tenant's DEK lock in shared mode until the transaction ends (lockDEKShared): callers write
// what they encrypt in the same transaction.
func (v *Vault) activeDEK(ctx context.Context, tx db.Tx, tenant string) (int, []byte, error) {
	if err := lockDEKShared(ctx, tx, tenant); err != nil {
		return 0, nil, err
	}
	var version int
	var wrapped []byte
	var kekID string
	err := tx.QueryRow(ctx, `SELECT version, wrapped_dek, kek_id FROM data_keys WHERE tenant_id = $1 AND status = 'active'`,
		tenant).Scan(&version, &wrapped, &kekID)
	if errors.Is(err, pgx.ErrNoRows) {
		key, gerr := GenerateKey()
		if gerr != nil {
			return 0, nil, gerr
		}
		w, werr := v.primary.Wrap(ctx, key)
		if werr != nil {
			return 0, nil, werr
		}
		// ON CONFLICT: a concurrent transaction may have created it first.
		tag, ierr := tx.Exec(ctx, `INSERT INTO data_keys (tenant_id, version, wrapped_dek, kek_id, status)
			SELECT $1, 1, $2, $3, 'active' WHERE NOT EXISTS (SELECT 1 FROM data_keys WHERE tenant_id = $1)
			ON CONFLICT DO NOTHING`, tenant, w, v.primary.ID())
		if ierr != nil {
			return 0, nil, ierr
		}
		if tag.RowsAffected() == 1 {
			v.store(tenant, 1, key)
			return 1, key, nil
		}
		return v.activeDEK(ctx, tx, tenant)
	}
	if err != nil {
		return 0, nil, err
	}
	if k := v.cached(tenant, version); k != nil {
		return version, k, nil
	}
	k, err := v.unwrap(ctx, kekID, wrapped)
	if err != nil {
		return 0, nil, err
	}
	v.store(tenant, version, k)
	return version, k, nil
}

func seal(key []byte, plaintext, aad []byte) (nonce, ct []byte, err error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, nil, err
	}
	return nonce, aead.Seal(nil, nonce, plaintext, aad), nil
}

func open(key, nonce, ct, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	pt, err := aead.Open(nil, nonce, ct, aad)
	if err != nil {
		return nil, errors.New("decryption failed: ciphertext does not belong to this object/field or was tampered with")
	}
	return pt, nil
}

// ---------------------------------------------------------------- field encryption

const fieldFormat byte = 1

// EncryptField encrypts a PII/payload column value. The blob is self-describing:
// 0x01 | dek_version (uint32) | nonce (12) | ciphertext. AAD binds table, row id and column.
func (v *Vault) EncryptField(ctx context.Context, tx db.Tx, s db.Scope, table, id, column string, plaintext []byte) ([]byte, error) {
	if plaintext == nil {
		return nil, nil
	}
	version, key, err := v.activeDEK(ctx, tx, s.TenantID)
	if err != nil {
		return nil, err
	}
	aad := AAD{TenantID: s.TenantID, Environment: s.Environment, ObjectType: table, ObjectID: id, Field: column, KeyVersion: version}
	nonce, ct, err := seal(key, plaintext, aad.bytes())
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, 1+4+len(nonce)+len(ct))
	out = append(out, fieldFormat)
	out = binary.BigEndian.AppendUint32(out, uint32(version))
	out = append(out, nonce...)
	return append(out, ct...), nil
}

// DecryptField reverses EncryptField. A nil blob returns nil.
func (v *Vault) DecryptField(ctx context.Context, tx db.Tx, s db.Scope, table, id, column string, blob []byte) ([]byte, error) {
	if blob == nil {
		return nil, nil
	}
	if len(blob) < 1+4+12+16 || blob[0] != fieldFormat {
		return nil, errors.New("encrypted field: unknown format")
	}
	version := int(binary.BigEndian.Uint32(blob[1:5]))
	key, err := v.dek(ctx, tx, s.TenantID, version)
	if err != nil {
		return nil, err
	}
	aad := AAD{TenantID: s.TenantID, Environment: s.Environment, ObjectType: table, ObjectID: id, Field: column, KeyVersion: version}
	v.Decrypts.Add(1)
	return open(key, blob[5:17], blob[17:], aad.bytes())
}

// FieldDEKVersion returns the DEK version of an encrypted field blob.
func FieldDEKVersion(blob []byte) int {
	if len(blob) < 5 {
		return 0
	}
	return int(binary.BigEndian.Uint32(blob[1:5]))
}

// blobVersionSQL is the SQL expression for the DEK version of a field blob column.
func blobVersionSQL(col string) string {
	return fmt.Sprintf(`(get_byte(%[1]s, 1) * 16777216 + get_byte(%[1]s, 2) * 65536 + get_byte(%[1]s, 3) * 256 + get_byte(%[1]s, 4))`, col)
}

// ---------------------------------------------------------------- secrets

// SecretRef identifies a secret owner.
type SecretRef struct {
	Scope     db.Scope
	OwnerType string // connection | webhook_endpoint | tenant
	OwnerID   string
}

func secretAAD(r SecretRef, field string, secretVersion, dekVersion int) AAD {
	return AAD{TenantID: r.Scope.TenantID, Environment: r.Scope.Environment, ObjectType: r.OwnerType, ObjectID: r.OwnerID,
		Field: field + "#v" + strconv.Itoa(secretVersion), KeyVersion: dekVersion}
}

// PutSecrets stores a new version of each field. Existing active versions become 'previous',
// valid for overlap (0 = destroyed immediately). Fields not mentioned are carried forward
// unchanged (still active). There is no API to read a secret back (09 §9.1.3).
func (v *Vault) PutSecrets(ctx context.Context, tx db.Tx, r SecretRef, values map[string][]byte, overlap time.Duration) error {
	dekVersion, key, err := v.activeDEK(ctx, tx, r.Scope.TenantID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for field, val := range values {
		var next int
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(version), 0) + 1 FROM secrets WHERE owner_type = $1 AND owner_id = $2 AND field_name = $3
			AND tenant_id = $4 AND environment = $5`, r.OwnerType, r.OwnerID, field, r.Scope.TenantID, r.Scope.Environment).Scan(&next); err != nil {
			return err
		}
		if overlap > 0 {
			if _, err := tx.Exec(ctx, `UPDATE secrets SET status = 'previous', valid_until = $4
				WHERE owner_type = $1 AND owner_id = $2 AND field_name = $3 AND status = 'active' AND tenant_id = $5 AND environment = $6`,
				r.OwnerType, r.OwnerID, field, now.Add(overlap), r.Scope.TenantID, r.Scope.Environment); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(ctx, `UPDATE secrets SET status = 'destroyed', valid_until = $4, ciphertext = '\x'::bytea, nonce = '\x'::bytea
				WHERE owner_type = $1 AND owner_id = $2 AND field_name = $3 AND status IN ('active','previous') AND tenant_id = $5 AND environment = $6`,
				r.OwnerType, r.OwnerID, field, now, r.Scope.TenantID, r.Scope.Environment); err != nil {
				return err
			}
		}
		nonce, ct, err := seal(key, val, secretAAD(r, field, next, dekVersion).bytes())
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, environment, owner_type, owner_id, field_name, version, dek_version, nonce, ciphertext, status)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'active')`,
			ids.New(ids.Secret), r.Scope.TenantID, r.Scope.Environment, r.OwnerType, r.OwnerID, field, next, dekVersion, nonce, ct); err != nil {
			return err
		}
	}
	return nil
}

// DestroySecrets destroys every version of an owner's secrets (connection deletion).
func (v *Vault) DestroySecrets(ctx context.Context, tx db.Tx, r SecretRef) error {
	_, err := tx.Exec(ctx, `UPDATE secrets SET status = 'destroyed', ciphertext = '\x'::bytea, nonce = '\x'::bytea, valid_until = now()
		WHERE owner_type = $1 AND owner_id = $2 AND status <> 'destroyed' AND tenant_id = $3 AND environment = $4`,
		r.OwnerType, r.OwnerID, r.Scope.TenantID, r.Scope.Environment)
	return err
}

// ErrNoSecret means the field has no active version.
var ErrNoSecret = errors.New("secret not configured")

type secretRow struct {
	version, dekVersion int
	nonce, ct           []byte
}

func (v *Vault) decryptRow(ctx context.Context, tx db.Tx, r SecretRef, field string, row secretRow) (*sdk.Secret, error) {
	key, err := v.dek(ctx, tx, r.Scope.TenantID, row.dekVersion)
	if err != nil {
		return nil, err
	}
	pt, err := open(key, row.nonce, row.ct, secretAAD(r, field, row.version, row.dekVersion).bytes())
	if err != nil {
		return nil, err
	}
	v.Decrypts.Add(1)
	s := sdk.NewSecret(pt)
	for i := range pt {
		pt[i] = 0
	}
	return s, nil
}

// GetSecret decrypts the active version of a field.
func (v *Vault) GetSecret(ctx context.Context, tx db.Tx, r SecretRef, field string) (*sdk.Secret, error) {
	var row secretRow
	err := tx.QueryRow(ctx, `SELECT version, dek_version, nonce, ciphertext FROM secrets
		WHERE owner_type = $1 AND owner_id = $2 AND field_name = $3 AND status = 'active' AND tenant_id = $4`,
		r.OwnerType, r.OwnerID, field, r.Scope.TenantID).Scan(&row.version, &row.dekVersion, &row.nonce, &row.ct)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s", ErrNoSecret, field)
	}
	if err != nil {
		return nil, err
	}
	return v.decryptRow(ctx, tx, r, field, row)
}

// GetSecretVersions returns the active version followed by previous versions still inside their
// overlap window (webhook verification during rotation). Callers close every Secret.
func (v *Vault) GetSecretVersions(ctx context.Context, tx db.Tx, r SecretRef, field string) ([]*sdk.Secret, error) {
	rows, err := tx.Query(ctx, `SELECT version, dek_version, nonce, ciphertext FROM secrets
		WHERE owner_type = $1 AND owner_id = $2 AND field_name = $3 AND tenant_id = $4
		  AND (status = 'active' OR (status = 'previous' AND valid_until > now()))
		ORDER BY (status = 'active') DESC, version DESC`, r.OwnerType, r.OwnerID, field, r.Scope.TenantID)
	if err != nil {
		return nil, err
	}
	var list []secretRow
	for rows.Next() {
		var row secretRow
		if err := rows.Scan(&row.version, &row.dekVersion, &row.nonce, &row.ct); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []*sdk.Secret
	for _, row := range list {
		s, err := v.decryptRow(ctx, tx, r, field, row)
		if err != nil {
			for _, o := range out {
				o.Close()
			}
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// SecretFields lists configured (active) field names for an owner — never values.
func (v *Vault) SecretFields(ctx context.Context, tx db.Tx, r SecretRef) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT field_name FROM secrets WHERE owner_type = $1 AND owner_id = $2 AND status = 'active' AND tenant_id = $3 ORDER BY field_name`,
		r.OwnerType, r.OwnerID, r.Scope.TenantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ExpirePrevious destroys 'previous' secret versions whose overlap ended (maintenance job).
func (v *Vault) ExpirePrevious(ctx context.Context) (int64, error) {
	var n int64
	err := v.db.System(ctx, func(tx db.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE secrets SET status = 'destroyed', ciphertext = '\x'::bytea, nonce = '\x'::bytea
			WHERE status = 'previous' AND valid_until <= now()`)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// ---------------------------------------------------------------- credential accessor

// Credentials returns a CredentialAccessor that decrypts lazily, each call in its own short
// transaction, so plaintext exists only while the adapter uses it (09 §9.1.3).
func (v *Vault) Credentials(r SecretRef) sdk.CredentialAccessor {
	return &accessor{v: v, ref: r}
}

type accessor struct {
	v   *Vault
	ref SecretRef
}

func (a *accessor) Get(ctx context.Context, name string) (*sdk.Secret, error) {
	var s *sdk.Secret
	err := a.v.db.Tenant(ctx, a.ref.Scope, func(tx db.Tx) error {
		var err error
		s, err = a.v.GetSecret(ctx, tx, a.ref, name)
		return err
	})
	return s, err
}

// ---------------------------------------------------------------- rotation

// RotateDEK creates a new active DEK version for a tenant, re-encrypts every live secret under
// it and marks the old version 'retiring'. Field blobs keep working because retiring keys still
// decrypt; ReencryptFields migrates them, after which DestroyRetired can destroy the old key.
func (v *Vault) RotateDEK(ctx context.Context, tenant string) (int, error) {
	var newVersion int
	var newKey []byte
	err := v.db.System(ctx, func(tx db.Tx) error {
		// First statement: wait for in-flight writers under the outgoing version to commit
		// (lockDEKShared), and serialise concurrent rotations of the same tenant.
		if err := lockDEKExclusive(ctx, tx, tenant); err != nil {
			return err
		}
		var cur int
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM data_keys WHERE tenant_id = $1`, tenant).Scan(&cur); err != nil {
			return err
		}
		key, err := GenerateKey()
		if err != nil {
			return err
		}
		w, err := v.primary.Wrap(ctx, key)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE data_keys SET status = 'retiring' WHERE tenant_id = $1 AND status = 'active'`, tenant); err != nil {
			return err
		}
		newVersion = cur + 1
		if _, err := tx.Exec(ctx, `INSERT INTO data_keys (tenant_id, version, wrapped_dek, kek_id, status) VALUES ($1,$2,$3,$4,'active')`,
			tenant, newVersion, w, v.primary.ID()); err != nil {
			return err
		}
		newKey = key
		rows, err := tx.Query(ctx, `SELECT id, environment, owner_type, owner_id, field_name, version, dek_version, nonce, ciphertext
			FROM secrets WHERE tenant_id = $1 AND status IN ('active','previous') AND dek_version <> $2 FOR UPDATE`, tenant, newVersion)
		if err != nil {
			return err
		}
		type rec struct {
			id, env, ot, oid, field string
			row                     secretRow
		}
		var recs []rec
		for rows.Next() {
			var r rec
			if err := rows.Scan(&r.id, &r.env, &r.ot, &r.oid, &r.field, &r.row.version, &r.row.dekVersion, &r.row.nonce, &r.row.ct); err != nil {
				rows.Close()
				return err
			}
			recs = append(recs, r)
		}
		rows.Close()
		for _, r := range recs {
			ref := SecretRef{Scope: db.Scope{TenantID: tenant, Environment: r.env}, OwnerType: r.ot, OwnerID: r.oid}
			s, err := v.decryptRow(ctx, tx, ref, r.field, r.row)
			if err != nil {
				return fmt.Errorf("re-encrypt secret %s: %w", r.id, err)
			}
			nonce, ct, err := seal(key, s.Bytes(), secretAAD(ref, r.field, r.row.version, newVersion).bytes())
			s.Close()
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE secrets SET dek_version = $2, nonce = $3, ciphertext = $4 WHERE id = $1`, r.id, newVersion, nonce, ct); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil { // cached only once committed: a failed attempt's key must not shadow a retry's
		v.store(tenant, newVersion, newKey)
	}
	return newVersion, err
}

// EncryptedColumns lists every encrypted field column: (table, id column, column). File
// contents (file_chunks) are encrypted too, with their own AAD shape (see fileChunkField).
var EncryptedColumns = [][3]string{
	{"customers", "id", "name_enc"}, {"customers", "id", "email_enc"}, {"customers", "id", "phone_enc"},
	{"customers", "id", "billing_enc"}, {"invoices", "id", "buyer_name_enc"}, {"invoices", "id", "buyer_tax_id_enc"}, {"invoices", "id", "buyer_address_enc"},
	{"payment_method_tokens", "id", "provider_token_enc"},
	{"payments", "id", "method_pii_enc"}, {"payments", "id", "details_enc"},
	{"checkout_sessions", "id", "customer_enc"},
	{"payment_links", "id", "customer_notify_enc"},
	{"payment_page_orders", "id", "details_enc"},
	{"batch_rows", "id", "input_enc"},
	{"customer_messages", "id", "payload_enc"},
	{"operations", "id", "payload_enc"},
	{"inbound_webhooks", "id", "payload_enc"}, {"inbound_webhooks", "id", "headers_enc"},
	{"users", "id", "mfa_secret_enc"},
	{"users", "id", "mfa_pending_enc"},
	// Stored idempotent responses: the key is unique per tenant and environment only, which the
	// re-encryption UPDATE includes for every table.
	{"idempotency_records", "key", "response_enc"},
}

// fileChunkField is the AAD field of a file_chunks row (internal/files chunkColumn); the AAD
// object is ("files", file_id).
func fileChunkField(seq int) string { return "chunk:" + strconv.Itoa(seq) }

// ReencryptFields moves field blobs of a tenant from retiring DEK versions to the active one,
// and re-hashes lookup hashes still derived from DEK v1 (ReindexLookups), so that DestroyRetired
// can then destroy every retiring version. Returns the number of values rewritten. Tables
// without tenant columns (users) are skipped.
func (v *Vault) ReencryptFields(ctx context.Context, tenant string) (int, error) {
	total, err := v.reencryptFileChunks(ctx, tenant)
	if err != nil {
		return total, err
	}
	n, err := v.ReindexLookups(ctx, tenant, false)
	total += n
	if err != nil {
		return total, err
	}
	for _, c := range EncryptedColumns {
		if c[0] == "users" {
			continue
		}
		table, idCol, col := c[0], c[1], c[2]
		for {
			n := 0
			err := v.db.System(ctx, func(tx db.Tx) error {
				if err := lockDEKShared(ctx, tx, tenant); err != nil {
					return err
				}
				if err := db.KeepUpdatedAt(ctx, tx); err != nil {
					return err
				}
				var active int
				if err := tx.QueryRow(ctx, `SELECT version FROM data_keys WHERE tenant_id = $1 AND status = 'active'`, tenant).Scan(&active); err != nil {
					return db.NotFound(err)
				}
				q := fmt.Sprintf(`SELECT %s::text, environment, %s FROM %s WHERE tenant_id = $1 AND %s IS NOT NULL
					AND get_byte(%s, 1) * 16777216 + get_byte(%s, 2) * 65536 + get_byte(%s, 3) * 256 + get_byte(%s, 4) <> $2 LIMIT 500`,
					idCol, col, table, col, col, col, col, col)
				rows, err := tx.Query(ctx, q, tenant, active)
				if err != nil {
					return err
				}
				type rec struct {
					id, env string
					blob    []byte
				}
				var recs []rec
				for rows.Next() {
					var r rec
					if err := rows.Scan(&r.id, &r.env, &r.blob); err != nil {
						rows.Close()
						return err
					}
					recs = append(recs, r)
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					return err
				}
				for _, r := range recs {
					s := db.Scope{TenantID: tenant, Environment: r.env}
					pt, err := v.DecryptField(ctx, tx, s, table, r.id, col, r.blob)
					if err != nil {
						return fmt.Errorf("%s.%s %s: %w", table, col, r.id, err)
					}
					nb, err := v.EncryptField(ctx, tx, s, table, r.id, col, pt)
					if err != nil {
						return err
					}
					// Compare-and-set on the old value: data erased or changed meanwhile must not come back.
					if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = $2 WHERE %s::text = $1 AND tenant_id = $3 AND environment = $4 AND %s = $5`,
						table, col, idCol, col), r.id, nb, tenant, r.env, r.blob); err != nil {
						return err
					}
				}
				n = len(recs)
				return nil
			})
			if err != nil {
				return total, err
			}
			total += n
			if n < 500 {
				break
			}
		}
	}
	return total, nil
}

// reencryptFileChunks moves a tenant's file chunks to the active DEK, in small batches (a chunk
// is up to 256 KiB).
func (v *Vault) reencryptFileChunks(ctx context.Context, tenant string) (int, error) {
	const batch = 32
	total := 0
	for {
		n := 0
		err := v.db.System(ctx, func(tx db.Tx) error {
			if err := lockDEKShared(ctx, tx, tenant); err != nil {
				return err
			}
			var active int
			if err := tx.QueryRow(ctx, `SELECT version FROM data_keys WHERE tenant_id = $1 AND status = 'active'`, tenant).Scan(&active); err != nil {
				return db.NotFound(err)
			}
			rows, err := tx.Query(ctx, `SELECT file_id, seq, environment, data FROM file_chunks WHERE tenant_id = $1 AND `+blobVersionSQL("data")+` <> $2
				ORDER BY file_id, seq LIMIT `+strconv.Itoa(batch), tenant, active)
			if err != nil {
				return err
			}
			type rec struct {
				file, env string
				seq       int
				blob      []byte
			}
			var recs []rec
			for rows.Next() {
				var r rec
				if err := rows.Scan(&r.file, &r.seq, &r.env, &r.blob); err != nil {
					rows.Close()
					return err
				}
				recs = append(recs, r)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, r := range recs {
				s := db.Scope{TenantID: tenant, Environment: r.env}
				pt, err := v.DecryptField(ctx, tx, s, "files", r.file, fileChunkField(r.seq), r.blob)
				if err != nil {
					return fmt.Errorf("file_chunks %s/%d: %w", r.file, r.seq, err)
				}
				nb, err := v.EncryptField(ctx, tx, s, "files", r.file, fileChunkField(r.seq), pt)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE file_chunks SET data = $3 WHERE file_id = $1 AND seq = $2 AND tenant_id = $4`,
					r.file, r.seq, nb, tenant); err != nil {
					return err
				}
			}
			n = len(recs)
			return nil
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < batch {
			return total, nil
		}
	}
}

// dekRefs counts what still needs DEK version ver of a tenant: live secrets, field blobs, file
// chunks and, for version 1, legacy lookup hashes.
func dekRefs(ctx context.Context, tx db.Tx, tenant string, ver int) (int, error) {
	var refs int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM secrets WHERE tenant_id = $1 AND dek_version = $2 AND status <> 'destroyed'`, tenant, ver).Scan(&refs); err != nil {
		return 0, err
	}
	queries := []string{`SELECT count(*) FROM file_chunks WHERE tenant_id = $1 AND ` + blobVersionSQL("data") + ` = $2`}
	for _, c := range EncryptedColumns {
		if c[0] != "users" {
			queries = append(queries, fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id = $1 AND %s IS NOT NULL AND %s = $2`, c[0], c[2], blobVersionSQL(c[2])))
		}
	}
	for _, q := range queries {
		if refs > 0 {
			return refs, nil
		}
		var n int
		if err := tx.QueryRow(ctx, q, tenant, ver).Scan(&n); err != nil {
			return 0, err
		}
		refs += n
	}
	if refs == 0 && ver == 1 {
		return legacyLookupRefs(ctx, tx, tenant)
	}
	return refs, nil
}

// DestroyRetired destroys retiring DEKs of a tenant that nothing references any more (dekRefs),
// version 1 included: lookup hashes use the separate lookup key.
func (v *Vault) DestroyRetired(ctx context.Context, tenant string) ([]int, error) {
	var destroyed []int
	err := v.db.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT version FROM data_keys WHERE tenant_id = $1 AND status = 'retiring'`, tenant)
		if err != nil {
			return err
		}
		versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return err
		}
		for _, ver := range versions {
			refs, err := dekRefs(ctx, tx, tenant, ver)
			if err != nil {
				return err
			}
			if refs > 0 {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE data_keys SET status = 'destroyed', wrapped_dek = '\x'::bytea WHERE tenant_id = $1 AND version = $2`, tenant, ver); err != nil {
				return err
			}
			destroyed = append(destroyed, ver)
		}
		return nil
	})
	v.Purge()
	return destroyed, err
}

// RewrapAll re-wraps every DEK, lookup key and audit key with the primary KEK (KEK rotation)
// and returns how many keys it re-wrapped. The previous KEK must be configured as an extra KEK
// so the keys can be unwrapped.
func (v *Vault) RewrapAll(ctx context.Context) (int, error) {
	n := 0
	err := v.db.System(ctx, func(tx db.Tx) error {
		for _, t := range [][2]string{{"data_keys", "wrapped_dek"}, {"lookup_keys", "wrapped_key"}} {
			table, col := t[0], t[1]
			rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT tenant_id, version, %s, kek_id FROM %s WHERE status <> 'destroyed' AND kek_id <> $1 FOR UPDATE`,
				col, table), v.primary.ID())
			if err != nil {
				return err
			}
			type rec struct {
				tenant  string
				version int
				wrapped []byte
				kek     string
			}
			var recs []rec
			for rows.Next() {
				var r rec
				if err := rows.Scan(&r.tenant, &r.version, &r.wrapped, &r.kek); err != nil {
					rows.Close()
					return err
				}
				recs = append(recs, r)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, r := range recs {
				k, err := v.unwrap(ctx, r.kek, r.wrapped)
				if err != nil {
					return fmt.Errorf("%s tenant %s v%d: %w", table, r.tenant, r.version, err)
				}
				w, err := v.primary.Wrap(ctx, k)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = $3, kek_id = $4 WHERE tenant_id = $1 AND version = $2`, table, col),
					r.tenant, r.version, w, v.primary.ID()); err != nil {
					return err
				}
				n++
			}
		}
		// The audit MAC key (internal/audit/key.go) is wrapped by the KEK too.
		a, err := audit.RewrapKeys(ctx, tx, v.unwrap, v.primary)
		n += a
		return err
	})
	return n, err
}

// CheckDecryptable verifies that every non-destroyed DEK unwraps with the configured KEKs
// (readiness: "master key loaded" and doctor).
func (v *Vault) CheckDecryptable(ctx context.Context) error {
	return v.db.System(ctx, func(tx db.Tx) error {
		var wrapped []byte
		var kek string
		err := tx.QueryRow(ctx, `SELECT wrapped_dek, kek_id FROM data_keys WHERE status <> 'destroyed' ORDER BY created_at LIMIT 1`).Scan(&wrapped, &kek)
		if errors.Is(err, pgx.ErrNoRows) {
			return Probe(ctx, v.primary)
		}
		if err != nil {
			return err
		}
		_, err = v.unwrap(ctx, kek, wrapped)
		return err
	})
}
