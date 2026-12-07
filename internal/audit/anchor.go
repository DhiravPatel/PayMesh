package audit

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
)

// Anchors (09 §9.4, threat model T23). Whoever controls the database can delete the newest
// rows: the rest is still a valid chain, every row correctly signed. An anchor is the head of
// the chain written down outside the database: `paymesh audit anchor` prints one, and the
// worker logs one every hour (JobAnchor), so log shipping keeps an off-database copy.
// `paymesh audit verify --anchor <file>` then requires the anchored row to still be in the
// chain unchanged, which detects deleted newest rows and a chain rewritten up to the anchor.

// Anchor is one head of the chain. Hash and MAC are hex, whole or a prefix of at least
// anchorPrefix digits (the hourly log line carries prefixes).
type Anchor struct {
	Seq       int64     `json:"seq"`
	Hash      string    `json:"hash"`
	MAC       string    `json:"mac,omitempty"` // empty: the row is not signed
	CreatedAt time.Time `json:"created_at"`
}

// anchorPrefix is the shortest hash or MAC prefix an anchor may carry (64 bits).
const anchorPrefix = 16

// Validate checks an anchor read from a file.
func (a Anchor) Validate() error {
	if a.Seq < 1 {
		return errors.New("anchor: seq must be at least 1")
	}
	check := func(name, v string, maxLen int) error {
		if len(v) < anchorPrefix || len(v) > maxLen {
			return fmt.Errorf("anchor: %s must have %d to %d hex digits", name, anchorPrefix, maxLen)
		}
		if _, err := hex.DecodeString(v[:len(v)&^1]); err != nil {
			return fmt.Errorf("anchor: %s is not hex", name)
		}
		return nil
	}
	if err := check("hash", a.Hash, 2*32); err != nil {
		return err
	}
	if a.MAC == "" {
		return nil
	}
	return check("mac", a.MAC, 2*macLen)
}

// mismatch compares the anchored row as stored now with the anchor ("" when it matches).
func (a Anchor) mismatch(hash, mac []byte, created time.Time) string {
	if !strings.HasPrefix(hex.EncodeToString(hash), strings.ToLower(a.Hash)) {
		return "the row's hash differs from the anchor's (the chain was rewritten)"
	}
	if a.MAC != "" && !strings.HasPrefix(hex.EncodeToString(mac), strings.ToLower(a.MAC)) {
		return "the row's MAC differs from the anchor's"
	}
	if !a.CreatedAt.IsZero() && !a.CreatedAt.Equal(created) {
		return "the row's created_at differs from the anchor's"
	}
	return ""
}

// Head returns the current head of the chain (db.ErrNotFound when the log is empty).
func Head(ctx context.Context, d *db.DB) (Anchor, error) {
	var a Anchor
	var hash, mac []byte
	err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT seq, hash, mac, created_at FROM audit_events ORDER BY seq DESC LIMIT 1`).
			Scan(&a.Seq, &hash, &mac, &a.CreatedAt)
	})
	if err != nil {
		return a, db.NotFound(err)
	}
	a.Hash, a.MAC, a.CreatedAt = hex.EncodeToString(hash), hex.EncodeToString(mac), a.CreatedAt.UTC()
	return a, nil
}

// JobAnchor logs the head of the chain every AnchorInterval.
const (
	JobAnchor      = "audit.anchor"
	AnchorInterval = time.Hour
)

// Register adds the hourly anchor job to a worker. Shipped logs then hold an off-database
// anchor at most an hour old (the hash and MAC prefixes are enough for verify --anchor).
func Register(r *jobs.Runner, d *db.DB, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	r.Handle(JobAnchor, time.Minute, func(ctx context.Context, _ *jobs.Job) error { return logAnchor(ctx, d, log) })
	r.Every(jobs.Cron{Kind: JobAnchor, Interval: AnchorInterval})
}

// logAnchor logs the head of the chain at INFO (nothing while the log is empty).
func logAnchor(ctx context.Context, d *db.DB, log *slog.Logger) error {
	a, err := Head(ctx, d)
	if errors.Is(err, db.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	log.Info("audit anchor", "component", "audit", "seq", a.Seq, "hash_prefix", prefix(a.Hash),
		"mac_prefix", prefix(a.MAC), "created_at", a.CreatedAt.Format(time.RFC3339Nano))
	return nil
}

func prefix(s string) string {
	if len(s) > anchorPrefix {
		return s[:anchorPrefix]
	}
	return s
}
