package main

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// defaultCheckTimeout bounds each invariant query. The checks scan whole tables, so the API's
// statement timeout (15 s by default) does not apply: at 1M payments INV-02 and INV-06 exceed it
// on modest hardware. A bound remains because a check holds a snapshot, which delays vacuum.
const defaultCheckTimeout = 30 * time.Minute

// invariant is a read-only SQL check: the query returns the number of violating rows (03 §3.15).
type invariant struct {
	id, desc, query string
}

// invariants are checked after restores and in the weekly restore drill (15.6). Constraints
// enforce most of them on write; this catches data restored from a broken backup, manual SQL
// edits and bugs in enforcement.
var invariants = []invariant{
	{"INV-01", "amounts are positive", `SELECT
		(SELECT count(*) FROM payments WHERE amount <= 0) + (SELECT count(*) FROM refunds WHERE amount <= 0)`},
	{"INV-02", "refunded + pending refunds never exceed the captured amount", `SELECT count(*) FROM payments
		WHERE amount_refunded + amount_refund_pending > amount_captured`},
	// The payment's refund totals are bookkeeping over its refunds (08 §8.1.2): succeeded refunds
	// are refunded, pending/processing/unknown ones are reserved. Refunds of a duplicate capture
	// are outside the payment's totals.
	{"INV-02", "refund totals match the payment's refunds", `SELECT count(*) FROM payments p
		LEFT JOIN (SELECT r.payment_id,
				sum(r.amount) FILTER (WHERE r.status = 'succeeded') AS refunded,
				sum(r.amount) FILTER (WHERE r.status IN ('pending','processing','unknown')) AS pending
			FROM refunds r JOIN payment_attempts a ON a.id = r.attempt_id
			WHERE NOT a.duplicate_capture AND r.provider_payment_id IS NULL GROUP BY r.payment_id) s ON s.payment_id = p.id
		WHERE p.amount_refunded <> coalesce(s.refunded, 0) OR p.amount_refund_pending <> coalesce(s.pending, 0)`},
	{"INV-03", "at most one succeeded, non-duplicate attempt per payment", `SELECT count(*) FROM (
		SELECT payment_id FROM payment_attempts WHERE status = 'succeeded' AND NOT duplicate_capture
		GROUP BY payment_id HAVING count(*) > 1) x`},
	{"INV-04", "every attempt's connection belongs to the payment's tenant and environment", `SELECT count(*) FROM payment_attempts a
		JOIN payments p ON p.id = a.payment_id
		JOIN provider_connections c ON c.id = a.connection_id
		WHERE c.tenant_id <> p.tenant_id OR c.environment <> p.environment`},
	{"INV-06", "event ids are unique", `SELECT count(*) FROM (SELECT id FROM outbox_events GROUP BY id HAVING count(*) > 1) x`},
	{"INV-07", "the amount/currency immutability trigger is installed and enabled", `SELECT
		(SELECT count(*) FROM (SELECT 1) x WHERE NOT EXISTS (SELECT 1 FROM pg_trigger
			WHERE tgrelid = 'payments'::regclass AND tgname = 'trg_payments_immutable'))
		+ (SELECT count(*) FROM pg_trigger WHERE tgname = 'trg_payments_immutable' AND tgenabled = 'D')`},
	{"INV-09", "every attempt has a routing decision", `SELECT count(*) FROM payment_attempts a
		WHERE NOT EXISTS (SELECT 1 FROM routing_decisions d WHERE d.id = a.routing_decision_id)`},
	{"INV-10", "inbound webhook dedupe keys are unique per connection", `SELECT count(*) FROM (
		SELECT connection_id, dedupe_key FROM inbound_webhooks GROUP BY connection_id, dedupe_key HAVING count(*) > 1) x`},
}

func cmdVerify(ctx context.Context, args []string) error {
	return subcommand(ctx, "verify", args, map[string]func(context.Context, []string) error{
		"invariants": func(ctx context.Context, args []string) error {
			fs := newFlags("verify invariants", "[-config file] [-check-timeout 30m]")
			file := fs.String("config", "", "config file")
			timeout := fs.Duration("check-timeout", defaultCheckTimeout, "time limit for each check (0: none)")
			if err := parseOnlyFlags(fs, args); err != nil {
				return err
			}
			c, err := loadConfig(*file, true)
			if err != nil {
				return err
			}
			d, err := openDB(ctx, c, "paymesh-verify")
			if err != nil {
				return err
			}
			defer d.Close()
			if *timeout < 0 {
				return &exitError{code: 2, msg: "verify invariants: -check-timeout must not be negative"}
			}
			failed, err := checkInvariantsWithin(ctx, d, *timeout)
			if err != nil {
				return err
			}
			if failed > 0 {
				return &exitError{code: 1, msg: fmt.Sprintf("%d invariant(s) violated", failed)}
			}
			return nil
		},
	})
}

// checkInvariants runs every check with the default time limit (restore drills, backup verify).
func checkInvariants(ctx context.Context, d *db.DB) (int, error) {
	return checkInvariantsWithin(ctx, d, defaultCheckTimeout)
}

// checkInvariantsWithin runs every check in its own read-only transaction, each limited to
// timeout (0: no limit), and prints one line per check with its duration.
func checkInvariantsWithin(ctx context.Context, d *db.DB, timeout time.Duration) (int, error) {
	failed := 0
	for _, inv := range invariants {
		var n int64
		start := time.Now()
		err := d.System(ctx, func(tx db.Tx) error {
			if _, err := tx.Exec(ctx, `SET TRANSACTION READ ONLY`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`, strconv.FormatInt(timeout.Milliseconds(), 10)); err != nil {
				return err
			}
			return tx.QueryRow(ctx, inv.query).Scan(&n)
		})
		took := time.Since(start).Round(time.Millisecond)
		switch {
		case err != nil:
			failed++
			stdout("  ERROR %s %s: %v (%s)\n", inv.id, inv.desc, err, took)
		case n > 0:
			failed++
			stdout("  FAIL  %s %s: %d violating row(s) (%s)\n", inv.id, inv.desc, n, took)
		default:
			stdout("  ok    %s %s (%s)\n", inv.id, inv.desc, took)
		}
	}
	return failed, nil
}
