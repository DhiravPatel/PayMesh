package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/argon2"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
)

// Peppered password hashes (ASVS V2.4.5). The stored value is
//
//	HMAC-SHA256(passwordKey, Argon2id(password, salt)),  passwordKey = HMAC-SHA256(pepper, "paymesh-password-v1")
//
// where the pepper is PAYMESH_SECRET_PEPPER, which never enters the database: a stolen dump
// alone cannot be used to test guesses offline. The keyed step comes after Argon2id, not before
// it, because then Argon2id still runs on the password itself with the REQ-SEC-004 parameters,
// a legacy hash can be converted from its stored value without the password (the lazy upgrade
// below needs no second Argon2id, and an operator could convert every account at once), and
// both formats cost one Argon2id plus one HMAC to verify.
//
// Encoding: $argon2id-hmac1$v=19$m=65536,t=3,p=2$<salt>$<mac>. "hmac1" versions the key
// derivation and fixes the Argon2id output at 32 bytes. Legacy $argon2id$ hashes still verify
// and are rewritten in the peppered format at the next successful sign-in; without a pepper
// (tests, tools) new hashes keep the legacy format.
//
// Pepper rotation (ASVS V1.6.1, V1.6.3): while PAYMESH_SECRET_PEPPER_PREVIOUS is set, a hash
// keyed by the previous pepper still verifies, and the same keyed step makes the re-keyed hash
// from the Argon2id output already computed: the user's next sign-in moves it to the current
// pepper without a second Argon2id run and without the password ever being stored.
const (
	pepperedID     = "argon2id-hmac1"
	pepperedKeyLen = 32
)

// passwordKey derives the password-hashing key from the pepper (nil without one).
func (u *Users) passwordKey() []byte { return passwordKeyFor(u.Pepper) }

// previousPasswordKey is the key of the pepper being rotated away from: nil outside a rotation,
// and nil without a current pepper (a hash it verified could not be re-keyed).
func (u *Users) previousPasswordKey() []byte {
	if len(u.Pepper) == 0 {
		return nil
	}
	return passwordKeyFor(u.PepperPrevious)
}

func passwordKeyFor(pepper []byte) []byte {
	if len(pepper) == 0 {
		return nil
	}
	m := hmac.New(sha256.New, pepper)
	m.Write([]byte("paymesh-password-v1"))
	return m.Sum(nil)
}

func pepperMAC(key, argonOut []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(argonOut)
	return m.Sum(nil)
}

func encodePHC(id string, m, t uint32, p uint8, salt, value []byte) string {
	return fmt.Sprintf("$%s$v=%d$m=%d,t=%d,p=%d$%s$%s", id, argon2.Version, m, t, p,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(value))
}

// phc is a parsed Argon2id hash of either format.
type phc struct {
	id     string
	m, t   uint32
	p      uint8
	salt   []byte
	value  []byte // Argon2id output (legacy) or its HMAC (peppered)
	keyLen uint32 // Argon2id output length to compute
}

func parsePHC(hash string) (phc, bool) {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || (parts[1] != "argon2id" && parts[1] != pepperedID) {
		return phc{}, false
	}
	h := phc{id: parts[1]}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &h.m, &h.t, &h.p); err != nil {
		return phc{}, false
	}
	var err1, err2 error
	h.salt, err1 = base64.RawStdEncoding.DecodeString(parts[4])
	h.value, err2 = base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || h.m > 1<<21 || h.t > 20 || h.t < 1 || h.p < 1 || len(h.value) == 0 {
		return phc{}, false
	}
	h.keyLen = uint32(len(h.value))
	if h.id == pepperedID {
		h.keyLen = pepperedKeyLen
	}
	return h, true
}

// HashPassword hashes a new password: peppered when the Users has a pepper, in the legacy format
// otherwise. Only the length is checked here; CheckNewPassword applies the rest of the policy.
func (u *Users) HashPassword(pw string) (string, error) {
	key := u.passwordKey()
	if key == nil {
		return HashPassword(pw)
	}
	if l := len([]rune(pw)); l < MinPasswordLength || l > MaxPasswordLength {
		return "", ErrWeakPassword
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	out := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, pepperedKeyLen)
	return encodePHC(pepperedID, argonMemory, argonTime, argonThreads, salt, pepperMAC(key, out)), nil
}

// verifyPassword checks pw against a stored hash of either format. When a legacy hash verifies
// while a pepper is configured, or a peppered hash verifies with the previous pepper during a
// rotation, upgraded is the same hash in the peppered format under the current pepper (same salt
// and parameters) for the caller to store, with password_pepper_id = pepper.ID(u.Pepper). A
// peppered hash never verifies without the right pepper.
func (u *Users) verifyPassword(stored, pw string) (ok bool, upgraded string) {
	key, prevKey := u.passwordKey(), u.previousPasswordKey()
	h, valid := parsePHC(stored)
	if !valid {
		h, _ = parsePHC(dummyHash)
	}
	out := argon2.IDKey([]byte(pw), h.salt, h.t, h.m, h.p, h.keyLen)
	var mac, prevMAC []byte
	if key != nil {
		mac = pepperMAC(key, out) // also for legacy hashes: both formats cost the same
	}
	if prevKey != nil {
		prevMAC = pepperMAC(prevKey, out) // whatever the hash: constant work while rotating
	}
	switch {
	case !valid:
		return false, ""
	case h.id == pepperedID:
		current := key != nil && hmac.Equal(mac, h.value)
		previous := prevKey != nil && hmac.Equal(prevMAC, h.value)
		if previous && !current {
			return true, encodePHC(pepperedID, h.m, h.t, h.p, h.salt, mac)
		}
		return current, ""
	case subtle.ConstantTimeCompare(out, h.value) != 1:
		return false, ""
	case key != nil && len(out) == pepperedKeyLen:
		return true, encodePHC(pepperedID, h.m, h.t, h.p, h.salt, mac)
	}
	return true, ""
}

// dummyVerify costs what a real verification does, for failure paths without a stored hash.
func (u *Users) dummyVerify(pw string) { u.verifyPassword(dummyHash, pw) }

// Argon2id takes tens of milliseconds and 64 MiB. It runs before the transaction that needs its
// result, never in it, and only a few times at once: a flood of sign-ins must not take the database
// connections, the memory and the processor that payments need.
var (
	hashing = make(chan struct{}, max(2, runtime.GOMAXPROCS(0)/int(argonThreads)))
	// knownHashing is one more place only a sign-in from a browser the account signed in from
	// before may take (devices.go): strangers who keep the others busy cannot lock its owner out.
	knownHashing = make(chan struct{}, 1)

	// ErrBusy: too many passwords are being checked.
	ErrBusy = &apierr.Error{Code: "service_unavailable", Message: "too many sign-ins at the moment; try again shortly", RetryAfter: 5}
	// errHashChanged: the stored hash is no longer the one that was checked.
	errHashChanged = errors.New("the password changed during the check")
)

const hashWait = 5 * time.Second

// limited runs an Argon2id computation when one of the places is free.
func limited(ctx context.Context, f func()) error { return limitedAs(ctx, false, f) }

// limitedAs is limited; a known browser may also take the reserved place.
func limitedAs(ctx context.Context, known bool, f func()) error {
	reserved := knownHashing
	if !known {
		reserved = nil // a nil channel is never ready
	}
	t := time.NewTimer(hashWait)
	defer t.Stop()
	var place chan struct{}
	select {
	case hashing <- struct{}{}:
		place = hashing
	case reserved <- struct{}{}:
		place = reserved
	case <-t.C:
		return ErrBusy
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-place }()
	f()
	return nil
}

// newHash is HashPassword within the limit.
func (u *Users) newHash(ctx context.Context, pw string) (hash string, err error) {
	if lerr := limited(ctx, func() { hash, err = u.HashPassword(pw) }); lerr != nil {
		return "", lerr
	}
	return hash, err
}

// passwordCheck is a password compared with the hash an account had before the transaction.
type passwordCheck struct {
	hash, upgraded string
	ok             bool
}

// checkPassword compares pw with the hash of the account where (a condition on $1). It always costs
// one Argon2id, so its time does not tell whether the account exists or has a password. A browser
// the account signed in from before may use the reserved place (limitedAs).
func (u *Users) checkPassword(ctx context.Context, where string, arg any, pw string) (c passwordCheck, err error) {
	var stored *string
	var known bool
	err = u.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT password_hash, EXISTS (SELECT 1 FROM user_known_devices d WHERE d.user_id = users.id AND d.device_hash = $2)
			FROM users WHERE `+where, arg, deviceHash(clientOf(ctx).Device)).Scan(&stored, &known)
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return c, err
	}
	known = known && clientOf(ctx).Device != ""
	err = limitedAs(ctx, known, func() {
		if stored == nil {
			u.dummyVerify(pw)
			return
		}
		c.hash = *stored
		c.ok, c.upgraded = u.verifyPassword(c.hash, pw)
	})
	return c, err
}

// result is the outcome for the hash read under the account's lock.
func (c passwordCheck) result(stored *string) (ok bool, upgraded string, err error) {
	switch {
	case stored == nil:
		return false, "", nil
	case *stored != c.hash:
		return false, "", errHashChanged
	}
	return c.ok, c.upgraded, nil
}

// again runs f once more when the hash changed in between (a sign-in at the same moment that moved
// it to a new pepper).
func again(f func() error) error {
	err := f()
	for i := 0; i < 3 && errors.Is(err, errHashChanged); i++ {
		err = f()
	}
	return err
}
