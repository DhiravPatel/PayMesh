package risk

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"log/slog"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
)

// Blocklist entries of the personal kinds (email, phone, VPA) keep no plaintext (09 §9.6):
// blocklist_entries.value_hash holds a keyed HMAC of the normalised value, which list
// membership is matched on, and value only a masked display form. The key is the deployment
// secret pepper, like the velocity counters (KeyHash); tenant, environment and kind are bound
// into the MAC, so equal values of two tenants never share a hash. The other kinds stay in
// clear: IP ranges need CIDR containment, BINs a prefix, email domains a suffix, and none of
// them identifies a person on its own.

// HashedKind reports whether entries of a list kind are stored as a lookup hash.
func HashedKind(kind string) bool {
	return kind == KindEmail || kind == KindPhone || kind == KindVPA
}

// ListValueHash is the lookup hash of a normalised entry value (NormalizeEntry) of a hashed
// kind.
func ListValueHash(pepper []byte, tenantID, env, kind, norm string) []byte {
	m := hmac.New(sha256.New, pepper)
	for _, s := range []string{"blocklist", tenantID, env, kind} {
		m.Write([]byte(s))
		m.Write([]byte{0})
	}
	m.Write([]byte(norm))
	return m.Sum(nil)
}

// ListHasher hashes blocklist values for storage and lookup (*PGFacts).
type ListHasher interface {
	ListValueHash(tenantID, env, kind, norm string) []byte
}

// ListValueHash hashes a normalised value with the facts store's pepper.
func (p *PGFacts) ListValueHash(tenantID, env, kind, norm string) []byte {
	return ListValueHash(p.Pepper, tenantID, env, kind, norm)
}

// MaskEntry is the display form stored for a hashed entry: the masks the customers API and
// payments use (cu***@example.com, ******3210, ab****@okbank). Other kinds display as stored.
func MaskEntry(kind, norm string) string {
	switch kind {
	case KindEmail:
		u, d, ok := strings.Cut(norm, "@")
		if !ok {
			return "***"
		}
		if len(u) > 2 {
			u = u[:2]
		}
		return u + "***@" + d
	case KindPhone:
		if len(norm) <= 4 {
			return "****"
		}
		return strings.Repeat("*", len(norm)-4) + norm[len(norm)-4:]
	case KindVPA:
		return sdk.MaskVPA(norm)
	}
	return norm
}

// hashLegacy converts the plaintext entries of value norm in the scope's lists of kind
// (written before value hashes existed) to hash h with display form display. A plaintext
// entry whose list already holds the hash is a duplicate and is deleted.
func hashLegacy(ctx context.Context, tx db.Tx, sc db.Scope, kind, norm string, h []byte, display string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM blocklist_entries e USING blocklists b
		WHERE b.id = e.list_id AND b.kind = $3 AND e.tenant_id = $1 AND e.environment = $2 AND e.value_hash IS NULL AND e.value = $4
		AND EXISTS (SELECT 1 FROM blocklist_entries x WHERE x.list_id = e.list_id AND x.tenant_id = $1 AND x.value_hash = $5)`,
		sc.TenantID, sc.Environment, kind, norm, h); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE blocklist_entries e SET value_hash = $5, value = $6 FROM blocklists b
		WHERE b.id = e.list_id AND b.kind = $3 AND e.tenant_id = $1 AND e.environment = $2 AND e.value_hash IS NULL AND e.value = $4`,
		sc.TenantID, sc.Environment, kind, norm, h, display)
	return err
}

// PrepareEntry returns the hash and display value to store for a new entry of a hashed kind,
// converting a plaintext entry of the same value first so that the insert finds it as a
// conflict instead of adding a duplicate.
func (p *PGFacts) PrepareEntry(ctx context.Context, tx db.Tx, sc db.Scope, kind, norm string) ([]byte, string, error) {
	h := p.ListValueHash(sc.TenantID, sc.Environment, kind, norm)
	display := MaskEntry(kind, norm)
	return h, display, hashLegacy(ctx, tx, sc, kind, norm, h, display)
}

// Identifiers are a data subject's identifiers whose blocklist display values are erased.
type Identifiers struct {
	Emails []string
	Phones []string
	VPAs   []string
}

// Add appends non-empty, not yet present values.
func (ids *Identifiers) Add(email, phone, vpa string) {
	add := func(list *[]string, v string) {
		if v = strings.TrimSpace(v); v != "" && !contains(*list, v) {
			*list = append(*list, v)
		}
	}
	add(&ids.Emails, email)
	add(&ids.Phones, phone)
	add(&ids.VPAs, vpa)
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// EraseListValues removes the display value of the scope's blocklist entries that match a
// data subject's identifiers (09 §9.6 erasure). The lookup hash is kept on purpose: the merchant
// blocked the identifier for fraud prevention (legitimate interest), so the entry keeps
// matching, but nothing stored shows which identifier it is any more. Plaintext entries are
// converted to hashes first. Returns the number of entries changed; safe to repeat.
func (p *PGFacts) EraseListValues(ctx context.Context, tx db.Tx, sc db.Scope, ids Identifiers) (int64, error) {
	var n int64
	for _, k := range []struct {
		kind   string
		values []string
	}{{KindEmail, ids.Emails}, {KindPhone, ids.Phones}, {KindVPA, ids.VPAs}} {
		for _, v := range k.values {
			norm, err := NormalizeEntry(k.kind, v)
			if err != nil {
				continue // could never have been listed
			}
			h := p.ListValueHash(sc.TenantID, sc.Environment, k.kind, norm)
			if err := hashLegacy(ctx, tx, sc, k.kind, norm, h, ""); err != nil {
				return n, err
			}
			tag, err := tx.Exec(ctx, `UPDATE blocklist_entries e SET value = '' FROM blocklists b
				WHERE b.id = e.list_id AND b.kind = $3 AND e.tenant_id = $1 AND e.environment = $2 AND e.value_hash = $4 AND e.value <> ''`,
				sc.TenantID, sc.Environment, k.kind, h)
			if err != nil {
				return n, err
			}
			n += tag.RowsAffected()
		}
	}
	return n, nil
}

// JobListBackfill hashes and masks plaintext entries of the hashed kinds written before
// migration 0013.
const JobListBackfill = "risk.blocklist_backfill"

const backfillBatch = 500

// BackfillListHashes converts every plaintext entry of a hashed kind to its lookup hash and
// masked display value, in batches, across tenants. It is idempotent: once nothing is left it
// is one cheap query. Returns the number of entries converted (duplicates removed included).
func BackfillListHashes(ctx context.Context, d *db.DB, pepper []byte) (int, error) {
	total := 0
	for {
		n := 0
		err := d.System(ctx, func(tx db.Tx) error {
			rows, err := tx.Query(ctx, `SELECT e.id, e.list_id, e.tenant_id, e.environment, b.kind, e.value
				FROM blocklist_entries e JOIN blocklists b ON b.id = e.list_id
				WHERE e.value_hash IS NULL AND b.kind IN ('email','phone','vpa') ORDER BY e.id LIMIT $1 FOR UPDATE OF e SKIP LOCKED`, backfillBatch)
			if err != nil {
				return err
			}
			type rec struct {
				id                             int64
				list, tenant, env, kind, value string
			}
			var recs []rec
			for rows.Next() {
				var r rec
				if err := rows.Scan(&r.id, &r.list, &r.tenant, &r.env, &r.kind, &r.value); err != nil {
					rows.Close()
					return err
				}
				recs = append(recs, r)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			n = len(recs)
			for _, r := range recs {
				norm := r.value
				if v, err := NormalizeEntry(r.kind, r.value); err == nil {
					norm = v
				}
				h := ListValueHash(pepper, r.tenant, r.env, r.kind, norm)
				var dup bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blocklist_entries WHERE list_id = $1 AND value_hash = $2)`,
					r.list, h).Scan(&dup); err != nil {
					return err
				}
				if dup {
					_, err = tx.Exec(ctx, `DELETE FROM blocklist_entries WHERE id = $1 AND value_hash IS NULL`, r.id)
				} else {
					_, err = tx.Exec(ctx, `UPDATE blocklist_entries SET value_hash = $2, value = $3 WHERE id = $1 AND value_hash IS NULL`,
						r.id, h, MaskEntry(r.kind, norm))
				}
				if err != nil {
					return err
				}
			}
			return nil
		})
		total += n
		if err != nil || n < backfillBatch {
			return total, err
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
	}
}

// Register installs the blocklist backfill: an hourly cron that does nothing once every entry
// is hashed (one indexed query), so entries restored from an old backup are converted too.
func Register(r *jobs.Runner, d *db.DB, pepper []byte, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	r.Handle(JobListBackfill, 5*time.Minute, func(ctx context.Context, _ *jobs.Job) error {
		n, err := BackfillListHashes(ctx, d, pepper)
		if n > 0 {
			log.Info("blocklist entries hashed", "component", "risk", "count", n)
		}
		return err
	})
	r.Every(jobs.Cron{Kind: JobListBackfill, Interval: time.Hour})
}
