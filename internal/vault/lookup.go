package vault

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
)

// Lookup hashes are deterministic, tenant-keyed HMACs of values that are stored encrypted
// (customer email and phone), so equality search works without decrypting every row.
//
// The HMAC key is the tenant's lookup key (table lookup_keys): 256 random bits wrapped by the
// KEK like a DEK, but independent of every DEK version, so DEK rotation changes no hash and
// every retired DEK can be destroyed. A lookup key is created on first use and replaced only by
// an explicit re-index (ReindexLookups with rotate, `paymesh keys reindex-lookups --rotate`),
// which re-hashes every value under the new key and then destroys the old one.
//
// Hash format: 0x01 | lookup key version (uint32) | HMAC-SHA256(key, "lookup" 0 purpose 0 value),
// 37 bytes. Installations from before lookup keys stored the bare 32-byte HMAC keyed with DEK
// v1 ("legacy" hashes): searches also try that form while DEK v1 exists, ReencryptFields
// (`paymesh keys rotate-dek`) re-hashes legacy values, and DestroyRetired keeps DEK v1 until
// none is left.

const (
	lookupFormat  byte = 1
	lookupHashLen      = 1 + 4 + sha256.Size
)

// LookupColumns lists every lookup-hash column: table, hash column, the encrypted column holding
// exactly the hashed (normalised) value, and the hash purpose. Each table has id, tenant_id and
// environment columns, and the encrypted column's AAD is (table, id, column).
var LookupColumns = [][4]string{
	{"customers", "email_hash", "email_enc", "email"},
	{"customers", "phone_hash", "phone_enc", "phone"},
}

func lookupMAC(key []byte, purpose, value string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("lookup\x00" + purpose + "\x00"))
	m.Write([]byte(value))
	return m.Sum(nil)
}

func lookupHash(version int, key []byte, purpose, value string) []byte {
	out := make([]byte, 0, lookupHashLen)
	out = append(out, lookupFormat)
	out = binary.BigEndian.AppendUint32(out, uint32(version))
	return append(out, lookupMAC(key, purpose, value)...)
}

// lookupVersionSQL is the SQL expression for the lookup key version of a hash column's value
// (0 for a legacy hash).
func lookupVersionSQL(col string) string {
	return fmt.Sprintf(`(CASE WHEN octet_length(%[1]s) = %[2]d
		THEN get_byte(%[1]s, 1) * 16777216 + get_byte(%[1]s, 2) * 65536 + get_byte(%[1]s, 3) * 256 + get_byte(%[1]s, 4) ELSE 0 END)`,
		col, lookupHashLen)
}

// Lookup keys share the DEK cache under their own namespace.
func lookupCacheID(tenant string) string { return "lookup:" + tenant }

func (v *Vault) unwrapCached(ctx context.Context, cacheID string, version int, kekID string, wrapped []byte) ([]byte, error) {
	if k := v.cached(cacheID, version); k != nil {
		return k, nil
	}
	k, err := v.unwrap(ctx, kekID, wrapped)
	if err != nil {
		return nil, err
	}
	v.store(cacheID, version, k)
	return k, nil
}

// activeLookupKey returns the tenant's active lookup key, creating version 1 on first use.
func (v *Vault) activeLookupKey(ctx context.Context, tx db.Tx, tenant string) (int, []byte, error) {
	const q = `SELECT version, wrapped_key, kek_id FROM lookup_keys WHERE tenant_id = $1 AND status = 'active'`
	var version int
	var wrapped []byte
	var kekID string
	err := tx.QueryRow(ctx, q, tenant).Scan(&version, &wrapped, &kekID)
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
		tag, ierr := tx.Exec(ctx, `INSERT INTO lookup_keys (tenant_id, version, wrapped_key, kek_id, status)
			SELECT $1, 1, $2, $3, 'active' WHERE NOT EXISTS (SELECT 1 FROM lookup_keys WHERE tenant_id = $1)
			ON CONFLICT DO NOTHING`, tenant, w, v.primary.ID())
		if ierr != nil {
			return 0, nil, ierr
		}
		if tag.RowsAffected() == 1 {
			v.store(lookupCacheID(tenant), 1, key)
			return 1, key, nil
		}
		err = tx.QueryRow(ctx, q, tenant).Scan(&version, &wrapped, &kekID)
	}
	if err != nil {
		return 0, nil, fmt.Errorf("load lookup key: %w", db.NotFound(err))
	}
	key, err := v.unwrapCached(ctx, lookupCacheID(tenant), version, kekID, wrapped)
	if err != nil {
		return 0, nil, err
	}
	return version, key, nil
}

// LookupHash returns the lookup hash to store for a normalised value (customer email/phone),
// under the tenant's active lookup key (created on first use, so tx must be read-write).
func (v *Vault) LookupHash(ctx context.Context, tx db.Tx, tenant, purpose, value string) ([]byte, error) {
	version, key, err := v.activeLookupKey(ctx, tx, tenant)
	if err != nil {
		return nil, err
	}
	return lookupHash(version, key, purpose, value), nil
}

// LookupHashes returns every hash a stored value may currently have, for equality search
// (`hash = ANY(...)`): under the active lookup key, under a lookup key still being replaced by
// a re-index, and the legacy DEK v1 form while DEK v1 exists. It never creates a key; no keys
// means no stored hashes, and the result is empty.
func (v *Vault) LookupHashes(ctx context.Context, tx db.Tx, tenant, purpose, value string) ([][]byte, error) {
	rows, err := tx.Query(ctx, `SELECT true, version, wrapped_key, kek_id FROM lookup_keys WHERE tenant_id = $1 AND status <> 'destroyed'
		UNION ALL
		SELECT false, version, wrapped_dek, kek_id FROM data_keys WHERE tenant_id = $1 AND version = 1 AND status <> 'destroyed'`, tenant)
	if err != nil {
		return nil, err
	}
	type rec struct {
		lookup  bool
		version int
		wrapped []byte
		kekID   string
	}
	var recs []rec
	for rows.Next() {
		var r rec
		if err := rows.Scan(&r.lookup, &r.version, &r.wrapped, &r.kekID); err != nil {
			rows.Close()
			return nil, err
		}
		recs = append(recs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([][]byte, 0, len(recs))
	for _, r := range recs {
		if r.lookup {
			key, err := v.unwrapCached(ctx, lookupCacheID(tenant), r.version, r.kekID, r.wrapped)
			if err != nil {
				return nil, err
			}
			out = append(out, lookupHash(r.version, key, purpose, value))
			continue
		}
		key, err := v.unwrapCached(ctx, tenant, r.version, r.kekID, r.wrapped)
		if err != nil {
			return nil, err
		}
		out = append(out, lookupMAC(key, purpose, value))
	}
	return out, nil
}

// legacyLookupRefs counts a tenant's lookup hashes still derived from DEK v1.
func legacyLookupRefs(ctx context.Context, tx db.Tx, tenant string) (int, error) {
	total := 0
	for _, c := range LookupColumns {
		var n int
		q := fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id = $1 AND %s IS NOT NULL AND %s = 0`, c[0], c[1], lookupVersionSQL(c[1]))
		if err := tx.QueryRow(ctx, q, tenant).Scan(&n); err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// ReindexLookups re-hashes, from the decrypted values, every lookup hash of a tenant that is
// not under its active lookup key (legacy DEK v1 hashes, and hashes under a lookup key being
// replaced), then destroys replaced lookup keys nothing references any more. With rotate, a
// new lookup key replaces the active one first, so every hash is recomputed. It is safe while
// the tenant is live: writers hash with the active key, searches try every live key, and a
// row changed meanwhile keeps the writer's hash. Returns the number of hashes rewritten.
func (v *Vault) ReindexLookups(ctx context.Context, tenant string, rotate bool) (int, error) {
	if rotate {
		var version int
		var key []byte
		err := v.db.System(ctx, func(tx db.Tx) error {
			var cur int
			if err := tx.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM lookup_keys WHERE tenant_id = $1`, tenant).Scan(&cur); err != nil {
				return err
			}
			k, err := GenerateKey()
			if err != nil {
				return err
			}
			w, err := v.primary.Wrap(ctx, k)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE lookup_keys SET status = 'retiring' WHERE tenant_id = $1 AND status = 'active'`, tenant); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO lookup_keys (tenant_id, version, wrapped_key, kek_id, status) VALUES ($1,$2,$3,$4,'active')`,
				tenant, cur+1, w, v.primary.ID()); err != nil {
				return err
			}
			version, key = cur+1, k
			return nil
		})
		if err != nil {
			return 0, err
		}
		v.store(lookupCacheID(tenant), version, key)
	}
	const batch = 500
	total := 0
	for _, c := range LookupColumns {
		for {
			selected, rewritten, err := v.reindexBatch(ctx, tenant, c, batch)
			total += rewritten
			if err != nil {
				return total, err
			}
			if selected < batch {
				break
			}
		}
	}
	var destroyed []int
	err := v.db.System(ctx, func(tx db.Tx) error {
		destroyed = nil
		rows, err := tx.Query(ctx, `SELECT version FROM lookup_keys WHERE tenant_id = $1 AND status = 'retiring'`, tenant)
		if err != nil {
			return err
		}
		versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return err
		}
		for _, ver := range versions {
			refs := 0
			for _, c := range LookupColumns {
				var n int
				q := fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id = $1 AND %s IS NOT NULL AND %s = $2`, c[0], c[1], lookupVersionSQL(c[1]))
				if err := tx.QueryRow(ctx, q, tenant, ver).Scan(&n); err != nil {
					return err
				}
				refs += n
			}
			if refs > 0 {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE lookup_keys SET status = 'destroyed', wrapped_key = '\x'::bytea WHERE tenant_id = $1 AND version = $2`,
				tenant, ver); err != nil {
				return err
			}
			destroyed = append(destroyed, ver)
		}
		return nil
	})
	if err == nil {
		v.mu.Lock()
		for _, ver := range destroyed {
			delete(v.cache, cacheKey(lookupCacheID(tenant), ver))
		}
		v.mu.Unlock()
	}
	return total, err
}

// reindexBatch re-hashes up to limit stale values of one lookup column. It returns how many
// rows it selected and how many hashes it rewrote.
func (v *Vault) reindexBatch(ctx context.Context, tenant string, c [4]string, limit int) (int, int, error) {
	table, hashCol, encCol, purpose := c[0], c[1], c[2], c[3]
	selected, rewritten := 0, 0
	err := v.db.System(ctx, func(tx db.Tx) error {
		if err := db.KeepUpdatedAt(ctx, tx); err != nil {
			return err
		}
		var active int
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(version) FILTER (WHERE status = 'active'), 0) FROM lookup_keys WHERE tenant_id = $1`,
			tenant).Scan(&active); err != nil {
			return err
		}
		// Without a lookup key every stored hash is stale (legacy).
		q := fmt.Sprintf(`SELECT id::text, environment, %s, %s FROM %s WHERE tenant_id = $1 AND %s IS NOT NULL AND ($2 = 0 OR %s <> $2) LIMIT %d`,
			encCol, hashCol, table, hashCol, lookupVersionSQL(hashCol), limit)
		rows, err := tx.Query(ctx, q, tenant, active)
		if err != nil {
			return err
		}
		type rec struct {
			id, env   string
			enc, hash []byte
		}
		var recs []rec
		for rows.Next() {
			var r rec
			if err := rows.Scan(&r.id, &r.env, &r.enc, &r.hash); err != nil {
				rows.Close()
				return err
			}
			recs = append(recs, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		selected = len(recs)
		if selected == 0 {
			return nil
		}
		version, key, err := v.activeLookupKey(ctx, tx, tenant)
		if err != nil {
			return err
		}
		upd := fmt.Sprintf(`UPDATE %s SET %s = $2 WHERE id = $1 AND tenant_id = $3 AND %s = $4`, table, hashCol, hashCol)
		for _, r := range recs {
			var h []byte // a hash without a stored value has nothing to find: cleared
			if r.enc != nil {
				pt, err := v.DecryptField(ctx, tx, db.Scope{TenantID: tenant, Environment: r.env}, table, r.id, encCol, r.enc)
				if err != nil {
					return fmt.Errorf("%s.%s %s: %w", table, encCol, r.id, err)
				}
				h = lookupHash(version, key, purpose, string(pt))
			}
			// Compare-and-set on the old hash: a row updated or anonymised meanwhile keeps the
			// concurrent writer's value.
			tag, err := tx.Exec(ctx, upd, r.id, h, tenant, r.hash)
			if err != nil {
				return err
			}
			rewritten += int(tag.RowsAffected())
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return selected, rewritten, nil
}
