package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// Known browsers (ASVS V2.2.3). Sign-in sets a long-lived random cookie and remembers its hash
// per account; a sign-in without a remembered cookie is notified to the account owner. The
// cookie grants nothing: it never replaces a password or a second factor. On https its name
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
