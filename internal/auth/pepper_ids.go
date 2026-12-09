package auth

import (
	"context"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/pepper"
)

// Pepper fingerprints of stored values (migration 0016): api_keys.pepper_id and
// users.password_pepper_id name the secret pepper (pepper.ID) that keyed an API key verifier or
// a peppered password hash. They are bookkeeping for `paymesh keys pepper-status`: verification
// never trusts them and tries the current pepper, then the previous one.

// BackfillPepperIDs records a fingerprint on API keys and peppered password hashes stored before
// fingerprints were kept. Call it only outside a rotation (no previous pepper configured): every
// value that still verifies is then keyed by the current pepper, so NULL can only mean that one.
// keyPepperID is the fingerprint of the API key pepper; passwordPepperID that of
// PAYMESH_SECRET_PEPPER, empty when it is not set (password hashes are then not peppered, and
// none is touched). Idempotent: once every row has a fingerprint it changes nothing.
func BackfillPepperIDs(ctx context.Context, d *db.DB, keyPepperID, passwordPepperID string) (keys, passwords int64, err error) {
	err = d.System(ctx, func(tx db.Tx) error {
		if keyPepperID != "" {
			tag, err := tx.Exec(ctx, `UPDATE api_keys SET pepper_id = $1 WHERE pepper_id IS NULL`, keyPepperID)
			if err != nil {
				return err
			}
			keys = tag.RowsAffected()
		}
		if passwordPepperID != "" {
			tag, err := tx.Exec(ctx, `UPDATE users SET password_pepper_id = $1
				WHERE password_hash LIKE '$`+pepperedID+`$%' AND password_pepper_id IS NULL`, passwordPepperID)
			if err != nil {
				return err
			}
			passwords = tag.RowsAffected()
		}
		return nil
	})
	return keys, passwords, err
}

// APIKeyPepperCounts counts the API keys that can still authenticate (not revoked, not expired)
// by the pepper that keyed their verifier. Revoked and expired keys never authenticate again, so
// they do not hold a pepper in use.
func APIKeyPepperCounts(ctx context.Context, d *db.DB) (pepper.Counts, error) {
	return pepperCounts(ctx, d, `SELECT pepper_id, false, count(*) FROM api_keys
		WHERE (revoked_at IS NULL OR revoked_at > now()) AND (expires_at IS NULL OR expires_at > now())
		GROUP BY 1, 2`)
}

// PasswordPepperCounts counts dashboard password hashes by the pepper that keyed them; users
// without a password (invited, not yet accepted) and disabled ones, who cannot sign in, are not
// counted: one enabled again later resets the password.
func PasswordPepperCounts(ctx context.Context, d *db.DB) (pepper.Counts, error) {
	return pepperCounts(ctx, d, `SELECT password_pepper_id, password_hash NOT LIKE '$`+pepperedID+`$%', count(*) FROM users
		WHERE password_hash IS NOT NULL AND status = 'active' GROUP BY 1, 2`)
}

// pepperCounts runs q, which returns (pepper id or NULL, unpeppered, count) rows.
func pepperCounts(ctx context.Context, d *db.DB, q string) (pepper.Counts, error) {
	var out pepper.Counts
	err := d.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id *string
			var unpeppered bool
			var n int64
			if err := rows.Scan(&id, &unpeppered, &n); err != nil {
				return err
			}
			if unpeppered {
				out.Unpeppered += n
			} else {
				out.Add(id, n)
			}
		}
		return rows.Err()
	})
	return out, err
}
