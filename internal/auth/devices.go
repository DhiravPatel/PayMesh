package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
)

// Known browsers (ASVS V2.2.3). Sign-in sets a long-lived random cookie and remembers its hash
// per account; a sign-in without a remembered cookie is notified to the account owner. The
// cookie never replaces a password or a second factor. Its only privilege is a lockout of its
// own (lockedUntil), so strangers who know an address cannot lock its owner out (V2.2.1). On https its name
// carries the __Host- prefix like the session cookie.
const (
	DeviceCookieName       = "paymesh_device"
	SecureDeviceCookieName = "__Host-paymesh_device"
	DeviceCookieMaxAge     = 365 * 24 * time.Hour
	maxKnownDevices        = 20
)

func deviceHash(token string) []byte {
	h := sha256.Sum256([]byte("paymesh-device\x00" + token))
	return h[:]
}

// lockedUntil is the lockout that applies to the request's browser: its own when userID signed in
// from it before, else the account's. The caller holds the account row.
func lockedUntil(ctx context.Context, tx db.Tx, userID string, account *time.Time) (*time.Time, error) {
	cookie := clientOf(ctx).Device
	if cookie == "" {
		return account, nil
	}
	var device *time.Time
	err := tx.QueryRow(ctx, `SELECT locked_until FROM user_known_devices WHERE user_id = $1 AND device_hash = $2`, userID, deviceHash(cookie)).Scan(&device)
	if errors.Is(err, pgx.ErrNoRows) {
		return account, nil
	}
	return device, err
}

// KnownBrowser reports whether the account of email signed in from the browser with this cookie
// before.
func (u *Users) KnownBrowser(ctx context.Context, email, cookie string) (known bool, err error) {
	if cookie == "" {
		return false, nil
	}
	err = u.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_known_devices d JOIN users u ON u.id = d.user_id
			WHERE u.email = $1 AND d.device_hash = $2)`, strings.ToLower(strings.TrimSpace(email)), deviceHash(cookie)).Scan(&known)
	})
	return known, err
}

// clearFailures forgets the failures counted for the request's browser, or for the account when
// the browser is not a known one: a known browser's success must not give strangers more guesses.
func clearFailures(ctx context.Context, tx db.Tx, userID string) error {
	if cookie := clientOf(ctx).Device; cookie != "" {
		tag, err := tx.Exec(ctx, `UPDATE user_known_devices SET failed_logins = 0, locked_until = NULL WHERE user_id = $1 AND device_hash = $2`,
			userID, deviceHash(cookie))
		if err != nil || tag.RowsAffected() > 0 {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE users SET failed_logins = 0, locked_until = NULL WHERE id = $1`, userID)
	return err
}

// recordDevice remembers the browser userID signed in from. It returns the cookie to set (the
// one sent when it is well formed, else a new one) and whether the browser is new to an account
// that was used before. The very first sign-in of an account is not "new".
func recordDevice(ctx context.Context, tx db.Tx, userID, cookie string, usedBefore bool, now time.Time) (string, bool, error) {
	if b, err := base64.RawURLEncoding.DecodeString(cookie); err != nil || len(b) != 32 {
		cookie = newToken()
	}
	var inserted bool
	if err := tx.QueryRow(ctx, `INSERT INTO user_known_devices (user_id, device_hash, first_seen, last_seen) VALUES ($1,$2,$3,$3)
		ON CONFLICT (user_id, device_hash) DO UPDATE SET last_seen = EXCLUDED.last_seen RETURNING xmax = 0`,
		userID, deviceHash(cookie), now).Scan(&inserted); err != nil {
		return "", false, err
	}
	if inserted {
		if _, err := tx.Exec(ctx, `DELETE FROM user_known_devices WHERE user_id = $1 AND device_hash IN (
			SELECT device_hash FROM user_known_devices WHERE user_id = $1 ORDER BY last_seen DESC, device_hash OFFSET $2)`, userID, maxKnownDevices); err != nil {
			return "", false, err
		}
	}
	return cookie, inserted && usedBefore, nil
}
