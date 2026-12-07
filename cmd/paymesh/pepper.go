package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	pepperids "github.com/paymesh/paymesh/internal/pepper"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/vault"
)

// Secret pepper rotation (ASVS V1.6.1, V1.6.3; docs/operations/pepper-rotation.md): while
// PAYMESH_SECRET_PEPPER_PREVIOUS is set, everything it keyed is still accepted and moves to
// PAYMESH_SECRET_PEPPER when used. `paymesh keys pepper-status` tells when nothing depends on
// the previous pepper any more.

// peppers returns the pepper (pepper) and, during a rotation, the previous one.
func peppers(c *config.Config, k vault.KEK) pepperids.Set {
	return pepperids.Set{Current: pepper(c, k), Previous: c.SecretPepperPrevious}
}

// passwordPeppers is the pepper set of dashboard password hashes: they are keyed by
// PAYMESH_SECRET_PEPPER only, never by the development fallback.
func passwordPeppers(c *config.Config) pepperids.Set {
	return pepperids.Set{Current: c.SecretPepper, Previous: c.SecretPepperPrevious}
}

// previousKey is deriveKey for the pepper being rotated away from (nil outside a rotation).
func previousKey(p pepperids.Set, purpose string) []byte {
	if !p.Rotating() {
		return nil
	}
	return deriveKey(p.Previous, purpose)
}

// newKeys builds the API key service with both peppers.
func newKeys(d *db.DB, p pepperids.Set, log *slog.Logger) *auth.Keys {
	k := auth.NewKeys(d, p.Current)
	k.Previous, k.Log = p.Previous, log
	return k
}

// backfillPepperIDs records the current pepper's fingerprint on values stored before
// fingerprints were kept, at startup. Only outside a rotation: during one, a value without a
// fingerprint may be keyed by either pepper, and `pepper-status` counts it as unknown instead.
// It is bookkeeping, so a failure is logged and does not stop the start.
func backfillPepperIDs(ctx context.Context, c *config.Config, d *db.DB, p pepperids.Set, log *slog.Logger) {
	if p.Rotating() {
		log.Info("secret pepper rotation in progress: values keyed by the previous pepper are re-keyed when used "+
			"(paymesh keys pepper-status)", "pepper_id", p.ID(), "previous_pepper_id", p.PreviousID())
		return
	}
	keys, passwords, err := auth.BackfillPepperIDs(ctx, d, p.ID(), passwordPeppers(c).ID())
	if err != nil {
		log.Warn("pepper fingerprints not recorded on API keys and passwords", "error", err)
	}
	entries, err := risk.BackfillPepperIDs(ctx, d, p.ID())
	if err != nil {
		log.Warn("pepper fingerprints not recorded on blocklist entries", "error", err)
	}
	if n := keys + passwords + entries; n > 0 {
		log.Info("pepper fingerprints recorded", "pepper_id", p.ID(), "api_keys", keys, "passwords", passwords, "blocklist_entries", entries)
	}
}

// pepperUsage is how many stored values of one kind each pepper keys.
type pepperUsage struct {
	kind                              string
	current, previous, unknown, other int64
	notApplicable                     int64 // -1: the kind has no unpeppered values
}

// dependent counts the values that may need the previous pepper during a rotation: keyed by it,
// or without a fingerprint (stored before fingerprints were kept, so most likely by it).
func (u pepperUsage) dependent() int64 { return u.previous + u.unknown }

// pepperUsages reads the pepper usage of every kind of stored value.
func pepperUsages(ctx context.Context, c *config.Config, d *db.DB, p pepperids.Set) ([]pepperUsage, error) {
	keys, err := auth.APIKeyPepperCounts(ctx, d)
	if err != nil {
		return nil, fmt.Errorf("API keys: %w", err)
	}
	passwords, err := auth.PasswordPepperCounts(ctx, d)
	if err != nil {
		return nil, fmt.Errorf("passwords: %w", err)
	}
	entries, err := risk.ListPepperCounts(ctx, d)
	if err != nil {
		return nil, fmt.Errorf("blocklist entries: %w", err)
	}
	usage := func(kind string, n pepperids.Counts, s pepperids.Set, unpeppered int64) pepperUsage {
		u := pepperUsage{kind: kind, unknown: n.Unknown, notApplicable: unpeppered}
		u.current, u.previous, u.other = n.Split(s)
		return u
	}
	return []pepperUsage{
		usage("active API keys", keys, p, -1),
		usage("dashboard passwords", passwords, passwordPeppers(c), passwords.Unpeppered),
		usage("hashed blocklist entries", entries, p, -1),
	}, nil
}

// pepperDependents describes what still needs the previous pepper ("active API keys (2), ...").
func pepperDependents(us []pepperUsage) (string, int64) {
	var parts []string
	var total int64
	for _, u := range us {
		if n := u.dependent(); n > 0 {
			total += n
			parts = append(parts, fmt.Sprintf("%s (%d)", u.kind, n))
		}
	}
	return strings.Join(parts, ", "), total
}

// pepperRotationProblem is the doctor warning while a previous pepper is configured: what still
// depends on it, or that it can be removed. Nil outside a rotation.
func pepperRotationProblem(ctx context.Context, c *config.Config, d *db.DB) error {
	p := passwordPeppers(c) // a previous pepper needs an explicit current one, so no fallback here
	if !p.Rotating() {
		return nil
	}
	us, err := pepperUsages(ctx, c, d, p)
	if err != nil {
		return err
	}
	if what, n := pepperDependents(us); n > 0 {
		return fmt.Errorf("PAYMESH_SECRET_PEPPER_PREVIOUS is set and still needed by: %s (paymesh keys pepper-status)", what)
	}
	return fmt.Errorf("PAYMESH_SECRET_PEPPER_PREVIOUS is set and no stored value depends on it any more: remove it once it has been "+
		"set for at least %s and payments created before the rotation are final", longestVelocityWindow())
}

// longestVelocityWindow is how long the previous pepper must stay configured for velocity rules.
func longestVelocityWindow() string {
	w := risk.MaxVelocityWindow()
	if w%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(w/time.Hour))
	}
	return w.String()
}

// keysPepperStatus prints which stored values each secret pepper keys. With --check it exits 1
// while a value still depends on the previous pepper, for scripts that remove it afterwards.
func keysPepperStatus(ctx context.Context, args []string) error {
	fs := newFlags("keys pepper-status", "[--check]")
	file := fs.String("config", "", "config file")
	check := fs.Bool("check", false, "exit 1 while a stored value still depends on the previous pepper")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return errUsage
	}
	c, err := loadConfig(*file, false)
	if err != nil {
		return err
	}
	var k vault.KEK
	fallback := len(c.SecretPepper) == 0 // development: the pepper is derived from the KEK id
	if fallback {
		if k, err = buildKEK(c); err != nil {
			return err
		}
	}
	d, err := openDB(ctx, c, "paymesh-keys")
	if err != nil {
		return err
	}
	defer d.Close()
	p := peppers(c, k)
	us, err := pepperUsages(ctx, c, d, p)
	if err != nil {
		return err
	}
	return printPepperStatus(p, fallback, us, *check)
}

func printPepperStatus(p pepperids.Set, fallback bool, us []pepperUsage, check bool) error {
	note := ""
	if fallback {
		note = "  (PAYMESH_SECRET_PEPPER is not set: development pepper derived from the KEK id)"
	}
	stdout("current pepper   %s%s\n", p.ID(), note)
	if p.Rotating() {
		stdout("previous pepper  %s\n\n", p.PreviousID())
	} else {
		stdout("previous pepper  none: no rotation in progress\n\n")
	}
	stdout("%-26s %9s %9s %9s %9s %9s\n", "values keyed by", "current", "previous", "unknown", "n/a", "other")
	for _, u := range us {
		na := "-"
		if u.notApplicable >= 0 {
			na = fmt.Sprint(u.notApplicable)
		}
		stdout("%-26s %9d %9d %9d %9s %9d\n", u.kind, u.current, u.previous, u.unknown, na, u.other)
	}
	stdout("\nunknown: stored before pepper fingerprints were kept. n/a: not keyed by a pepper (converted at the next sign-in).\n" +
		"other: keyed by a pepper that is no longer configured; these values no longer verify.\n")
	if !p.Rotating() {
		return nil
	}
	stdout("\nVelocity counters: rules count events under both peppers while the previous one is configured; keep it at least %s\n"+
		"(the longest velocity window), or counters restart without the events recorded before the rotation.\n"+
		"Payment page links (/checkout/pay/...) sent before the rotation stop working when the previous pepper is removed:\n"+
		"keep it until the payments created before the rotation are final.\n", longestVelocityWindow())
	what, n := pepperDependents(us)
	if n == 0 {
		stdout("\nNo stored value depends on the previous pepper.\n")
		return nil
	}
	stdout("\nStill depending on the previous pepper: %s.\n"+
		"API keys move when used: roll the ones that are not. Passwords move when their user signs in.\n"+
		"Blocklist entries move when matched, or when the value is added again.\n", what)
	if check {
		return &exitError{code: 1, msg: fmt.Sprintf("%d value(s) still depend on the previous pepper", n)}
	}
	return nil
}
