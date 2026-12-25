// Package audit writes the append-only, hash-chained audit log (spec 09 §9.3): each row stores
// SHA-256(prev_hash || canonical(row)) and, in processes with the KEK, an HMAC of that hash
// under a KEK-wrapped audit key (key.go), so a rewritten chain cannot be re-signed from the
// database alone. Writes are serialised with a transaction-level advisory lock so the chain is
// linear across replicas.
package audit

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/stamp"
)

const chainLock int64 = 0x617564697400 // "audit"

// Actor types.
const (
	ActorUser   = "user"
	ActorAPIKey = "api_key"
	ActorSystem = "system"
)

// Event is one audit entry.
type Event struct {
	TenantID    string
	Environment string
	ActorType   string
	ActorID     string
	Action      string
	ObjectType  string
	ObjectID    string
	Details     map[string]any
	IP          string
	RequestID   string
}

// Record is a stored audit row.
type Record struct {
	Seq         int64          `json:"-"`
	ID          string         `json:"id"`
	Object      string         `json:"object"`
	TenantID    string         `json:"tenant_id,omitempty"`
	Environment string         `json:"environment,omitempty"`
	ActorType   string         `json:"actor_type"`
	ActorID     string         `json:"actor_id,omitempty"`
	Action      string         `json:"action"`
	ObjectType  string         `json:"object_type,omitempty"`
	ObjectID    string         `json:"object_id,omitempty"`
	Details     map[string]any `json:"details"`
	IP          string         `json:"ip,omitempty"`
	RequestID   string         `json:"request_id,omitempty"`
	Hash        string         `json:"hash"`
	CreatedAt   stamp.Time     `json:"created_at"`
}

// canonical renders the hashed fields deterministically.
func canonical(id, tenant, env, actorType, actorID, action, objType, objID string, details []byte, ip, reqID string, at time.Time) []byte {
	m := map[string]any{
		"id": id, "tenant_id": tenant, "environment": env, "actor_type": actorType, "actor_id": actorID,
		"action": action, "object_type": objType, "object_id": objID, "details": json.RawMessage(details),
		"ip": ip, "request_id": reqID, "created_at": at.UTC().Format(time.RFC3339Nano),
	}
	b, _ := json.Marshal(m) // map keys sorted
	return b
}

func normDetails(d map[string]any) ([]byte, error) {
	if d == nil {
		d = map[string]any{}
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	// Redact secrets and PANs defensively, then canonicalise via a round trip.
	raw = []byte(sdk.RedactJSON(raw))
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// Write appends an event inside the caller's transaction, so the audit entry commits atomically
// with the change it describes. In a process with a KEK (UseKEK) the row is also signed with
// the audit key (key.go).
func Write(ctx context.Context, tx db.Tx, e Event) (string, error) {
	return processKeys.write(ctx, tx, e)
}

func (r *keyring) write(ctx context.Context, tx db.Tx, e Event) (string, error) {
	if e.ActorType == "" {
		e.ActorType = ActorSystem
	}
	if e.Action == "" {
		return "", fmt.Errorf("audit: action required")
	}
	details, err := normDetails(e.Details)
	if err != nil {
		return "", fmt.Errorf("audit details: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, chainLock); err != nil {
		return "", err
	}
	// The chain is global (not per tenant): audit rows are read with RLS bypassed only. One round
	// trip under the lock: the row's seq (allocated under the lock, so seq order is chain order;
	// a rolled-back writer still consumes its number, so seq may skip and Verify looks at the
	// prev_hash links instead), the head row and the newest audit key.
	var (
		seq           int64
		last, lastMAC []byte
		keyVersion    *int32
		wrapped       []byte
		kekID         *string
	)
	err = tx.QueryRow(ctx, `SELECT nextval(pg_get_serial_sequence('audit_events', 'seq')), h.hash, h.mac, k.version, k.wrapped_key, k.kek_id
		FROM (SELECT 1) one
		LEFT JOIN LATERAL (SELECT hash, mac FROM audit_events ORDER BY seq DESC LIMIT 1) h ON true
		LEFT JOIN LATERAL (SELECT version, wrapped_key, kek_id FROM audit_keys ORDER BY version DESC LIMIT 1) k ON true`).
		Scan(&seq, &last, &lastMAC, &keyVersion, &wrapped, &kekID)
	if err != nil {
		return "", err
	}
	prev := make([]byte, 32)
	if last != nil {
		prev = last
	}
	id := ids.New("aud_")
	at := time.Now().UTC().Truncate(time.Microsecond)
	var ip *netip.Addr
	ipStr := ""
	if a, perr := netip.ParseAddr(e.IP); perr == nil {
		a = a.WithZone("") // the column has no zones, and the hash covers what it holds
		ip = &a
		ipStr = a.String()
	}
	h := sha256.New()
	h.Write(prev)
	h.Write(canonical(id, e.TenantID, e.Environment, e.ActorType, e.ActorID, e.Action, e.ObjectType, e.ObjectID, details, ipStr, e.RequestID, at))
	sum := h.Sum(nil)
	var mac []byte
	if r.signing() {
		// Fail closed: a process that should sign never writes an unsigned row silently.
		v, key, err := r.signingKey(ctx, tx, keyVersion, wrapped, kekID, lastMAC)
		if err != nil {
			return "", fmt.Errorf("audit: %w", err)
		}
		mac = rowMAC(v, key, seq, sum)
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_events (seq, id, tenant_id, environment, actor_type, actor_id, action, object_type, object_id, details, ip, request_id, prev_hash, hash, mac, created_at)
		VALUES ($1, $2, NULLIF($3,''), NULLIF($4,''), $5, NULLIF($6,''), $7, NULLIF($8,''), NULLIF($9,''), $10, $11, NULLIF($12,''), $13, $14, $15, $16)`,
		seq, id, e.TenantID, e.Environment, e.ActorType, e.ActorID, e.Action, e.ObjectType, e.ObjectID, details, ip, e.RequestID, prev, sum, mac, at)
	return id, err
}

// Counts are row counts by how each row is authenticated.
type Counts struct {
	Rows int64 `json:"rows"`
	// MACChecked: signed rows whose MAC verified.
	MACChecked int64 `json:"mac_checked"`
	// MACUnchecked: signed rows whose key is missing or cannot be unwrapped (a failure).
	MACUnchecked int64 `json:"mac_unchecked"`
	// LegacyRows: unsigned rows before the first signed row (written before audit MACs).
	LegacyRows int64 `json:"legacy_rows"`
	// UnsignedRows: unsigned rows after it (written by a process without the KEK), each
	// authenticated by the next signed row.
	UnsignedRows int64 `json:"unsigned_rows"`
}

// Gap is a place where rows are missing: the row at BeforeSeq does not link to the row at
// AfterSeq (0: the start of the chain). seq alone also skips after rolled-back writes, so only a
// jump together with a broken prev_hash link is a gap.
type Gap struct {
	AfterSeq  int64 `json:"after_seq"`
	BeforeSeq int64 `json:"before_seq"`
}

// Problem is one failed check.
type Problem struct {
	Seq    int64  `json:"seq"`
	Reason string `json:"reason"`
}

// AnchorCheck reports the check of VerifyOptions.Anchor.
type AnchorCheck struct {
	Seq    int64  `json:"seq"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// VerifyResult reports a chain verification. BrokenAt and Reason are the first problem by seq.
type VerifyResult struct {
	Counts
	OK       bool   `json:"ok"`
	BrokenAt int64  `json:"broken_at_seq,omitempty"`
	Reason   string `json:"reason,omitempty"`
	HeadSeq  int64  `json:"head_seq,omitempty"`
	HeadHash string `json:"head_hash,omitempty"`
	Gaps     []Gap  `json:"gaps,omitempty"`
	// Problems lists the failed checks in seq order (at most maxProblems found while scanning;
	// ProblemsOmitted counts the rest).
	Problems        []Problem    `json:"problems,omitempty"`
	ProblemsOmitted int64        `json:"problems_omitted,omitempty"`
	Anchor          *AnchorCheck `json:"anchor,omitempty"`
	// Tenant counts VerifyOptions.TenantID's rows only.
	Tenant *Counts `json:"tenant,omitempty"`
}

const maxProblems = 100

// verifyPage is the number of rows verify reads at a time (a variable for tests).
var verifyPage = 10000

func (res *VerifyResult) problem(seq int64, reason string) {
	if len(res.Problems) >= maxProblems {
		res.ProblemsOmitted++
		return
	}
	res.Problems = append(res.Problems, Problem{Seq: seq, Reason: reason})
}

// VerifyOptions tunes VerifyWith.
type VerifyOptions struct {
	// Anchor is an earlier head of the chain kept outside the database (paymesh audit anchor,
	// the worker's hourly "audit anchor" log line). Its row must still be in the chain,
	// unchanged: that catches deleted newest rows, which leave a valid shorter chain, and a
	// chain rewritten up to the anchor.
	Anchor *Anchor
	// TenantID also counts that tenant's rows (VerifyResult.Tenant): the API must not disclose
	// other tenants' volume.
	TenantID string
}

// Verify recomputes the whole chain (paymesh audit verify): prev_hash links, row hashes and
// the MAC of every signed row.
func Verify(ctx context.Context, d *db.DB) (VerifyResult, error) {
	return VerifyWith(ctx, d, VerifyOptions{})
}

// VerifyWith is Verify with an anchor and per-tenant counts. It reports every problem rather
// than stopping at the first, so one deletion and one rewrite are told apart.
func VerifyWith(ctx context.Context, d *db.DB, o VerifyOptions) (VerifyResult, error) {
	return processKeys.verify(ctx, d, o)
}

func (r *keyring) verify(ctx context.Context, d *db.DB, o VerifyOptions) (VerifyResult, error) {
	var res VerifyResult
	var anchorReason string
	if o.TenantID != "" {
		res.Tenant = &Counts{}
	}
	// One read-only snapshot for the keys and the rows: a key created by a concurrent first
	// signed write is seen together with its row or not at all.
	err := pgx.BeginTxFunc(ctx, d.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		keys, err := r.loadKeys(ctx, tx)
		if err != nil {
			return err
		}
		// The scan must not end with the API's statement timeout: pages are short whatever the size
		// of the log.
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '2min'`); err != nil {
			return err
		}
		var (
			prev       = make([]byte, 32)
			prevSeq    int64
			signedSeen bool
			tailFrom   int64 // first unsigned row after the newest signed row
			anchorSeen bool
			badKey     = map[uint32]bool{}
			zones      zoneFinder
		)
		row := func(rows pgx.Rows) error {
			var seq int64
			var id, tenant, env, at, aid, action, ot, oid, details, ip, rid string
			var ph, hh, mac []byte
			var created time.Time
			if err := rows.Scan(&seq, &id, &tenant, &env, &at, &aid, &action, &ot, &oid, &details, &ip, &rid, &ph, &hh, &mac, &created); err != nil {
				return err
			}
			tc := res.Tenant
			if tc != nil && tenant != o.TenantID {
				tc = nil
			}
			count := func(f func(c *Counts)) {
				f(&res.Counts)
				if tc != nil {
					f(tc)
				}
			}
			count(func(c *Counts) { c.Rows++ })
			if !bytes.Equal(ph, prev) {
				if seq > prevSeq+1 {
					res.Gaps = append(res.Gaps, Gap{AfterSeq: prevSeq, BeforeSeq: seq})
					res.problem(seq, fmt.Sprintf("prev_hash does not match the previous row (seq %d): rows deleted in between or the chain rewritten", prevSeq))
				} else {
					res.problem(seq, "prev_hash does not match the previous row")
				}
			}
			var dv any
			if err := json.Unmarshal([]byte(details), &dv); err != nil {
				res.problem(seq, "details not JSON")
			} else {
				canon, _ := json.Marshal(dv)
				matches := func(ip string) bool {
					h := sha256.New()
					h.Write(ph)
					h.Write(canonical(id, tenant, env, at, aid, action, ot, oid, canon, ip, rid, created))
					return bytes.Equal(h.Sum(nil), hh)
				}
				switch {
				case matches(ip):
				case !linkLocal(ip):
					res.problem(seq, "row hash mismatch (row modified)")
				case !zones.find(ip, matches):
					res.problem(seq, "row hash mismatch: written by an older version over a network interface this machine does not know (check again on the server that wrote it), or row modified")
				}
			}
			switch {
			case mac == nil && !signedSeen:
				count(func(c *Counts) { c.LegacyRows++ })
			case mac == nil:
				count(func(c *Counts) { c.UnsignedRows++ })
				if tailFrom == 0 {
					tailFrom = seq
				}
			default:
				signedSeen, tailFrom = true, 0
				v, ok := macVersion(mac)
				k, have := keys[v]
				switch {
				case !ok:
					res.problem(seq, "malformed MAC")
				case !have || k.err != nil:
					count(func(c *Counts) { c.MACUnchecked++ })
					if !badKey[v] {
						badKey[v] = true
						if !have {
							res.problem(seq, fmt.Sprintf("signed with audit key version %d, which is missing (lost or deleted): rows signed with it cannot be authenticated", v))
						} else {
							res.problem(seq, "MAC not checked: "+k.err.Error())
						}
					}
				case !hmac.Equal(rowMAC(v, k.key, seq, hh), mac):
					res.problem(seq, "row MAC mismatch (row or chain rewritten)")
				default:
					count(func(c *Counts) { c.MACChecked++ })
				}
			}
			if a := o.Anchor; a != nil && seq == a.Seq {
				anchorSeen = true
				anchorReason = a.mismatch(hh, mac, created)
			}
			prev, prevSeq = hh, seq
			return nil
		}
		for after, n := int64(math.MinInt64), verifyPage; n == verifyPage; after = prevSeq {
			rows, err := tx.Query(ctx, `SELECT seq, id, coalesce(tenant_id,''), coalesce(environment,''), actor_type, coalesce(actor_id,''), action,
				coalesce(object_type,''), coalesce(object_id,''), details::text, coalesce(host(ip),''), coalesce(request_id,''), prev_hash, hash, mac, created_at
				FROM audit_events WHERE seq > $1 ORDER BY seq LIMIT $2`, after, verifyPage)
			if err != nil {
				return err
			}
			for n = 0; rows.Next(); n++ {
				if err := row(rows); err != nil {
					rows.Close()
					return err
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		res.HeadSeq = prevSeq
		if prevSeq > 0 {
			res.HeadHash = hex.EncodeToString(prev)
		}
		// Found after the scan; recorded even past maxProblems.
		var late []Problem
		if tailFrom != 0 {
			late = append(late, Problem{tailFrom, "no MAC, and no later signed row authenticates it (written by a process without the key-encryption key, or the MACs of the newest rows were removed)"})
		}
		if !signedSeen && len(keys) > 0 {
			late = append(late, Problem{prevSeq, "an audit key exists but no row is signed (MACs removed?)"})
		}
		if a := o.Anchor; a != nil {
			switch {
			case anchorSeen && anchorReason != "":
				anchorReason = "anchor mismatch: " + anchorReason
			case !anchorSeen && a.Seq > prevSeq:
				anchorReason = fmt.Sprintf("anchored row is beyond the head (seq %d): the newest rows were deleted", prevSeq)
			case !anchorSeen:
				anchorReason = "anchored row is missing (deleted)"
			}
			if anchorReason != "" {
				late = append(late, Problem{a.Seq, anchorReason})
			}
		}
		res.Problems = append(res.Problems, late...)
		return nil
	})
	if err != nil {
		return res, err
	}
	sort.SliceStable(res.Problems, func(i, j int) bool { return res.Problems[i].Seq < res.Problems[j].Seq })
	res.OK = len(res.Problems) == 0
	if !res.OK {
		res.BrokenAt, res.Reason = res.Problems[0].Seq, res.Problems[0].Reason
	}
	if a := o.Anchor; a != nil {
		res.Anchor = &AnchorCheck{Seq: a.Seq, OK: anchorReason == "", Reason: anchorReason}
	}
	return res, nil
}

// Filter for listing.
type Filter struct {
	TenantID string
	// Environment keeps the events of that environment and the tenant-level ones that belong
	// to none (users, tenant settings). Empty: every environment (dashboard sessions).
	Environment   string
	Actor         string
	Action        string
	ObjectID      string
	From, To      time.Time
	StartingAfter string
	Limit         int
}

// List returns audit events of one tenant, newest first.
func List(ctx context.Context, d *db.DB, f Filter) ([]Record, bool, error) {
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 20
	}
	var out []Record
	err := d.System(ctx, func(tx db.Tx) error {
		q := `SELECT seq, id, coalesce(tenant_id,''), coalesce(environment,''), actor_type, coalesce(actor_id,''), action,
			coalesce(object_type,''), coalesce(object_id,''), details, coalesce(host(ip),''), coalesce(request_id,''), hash, created_at
			FROM audit_events WHERE tenant_id = $1`
		args := []any{f.TenantID}
		add := func(cond string, v any) {
			args = append(args, v)
			q += fmt.Sprintf(" AND "+cond, len(args))
		}
		if f.Environment != "" {
			add("(environment = $%d OR environment IS NULL)", f.Environment)
		}
		if f.Actor != "" {
			add("actor_id = $%d", f.Actor)
		}
		if f.Action != "" {
			add("action LIKE $%d", likePrefix(f.Action))
		}
		if f.ObjectID != "" {
			add("object_id = $%d", f.ObjectID)
		}
		if !f.From.IsZero() {
			add("created_at >= $%d", f.From)
		}
		if !f.To.IsZero() {
			add("created_at < $%d", f.To)
		}
		if f.StartingAfter != "" {
			// The cursor must be one of the tenant's own events: another tenant's id is no position.
			add("seq < (SELECT seq FROM audit_events WHERE id = $%d AND tenant_id = $1)", f.StartingAfter)
		}
		q += fmt.Sprintf(" ORDER BY seq DESC LIMIT %d", f.Limit+1)
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r Record
			var hh []byte
			if err := rows.Scan(&r.Seq, &r.ID, &r.TenantID, &r.Environment, &r.ActorType, &r.ActorID, &r.Action, &r.ObjectType,
				&r.ObjectID, &r.Details, &r.IP, &r.RequestID, &hh, &r.CreatedAt); err != nil {
				return err
			}
			r.Object = "audit_event"
			r.Hash = hex.EncodeToString(hh)
			out = append(out, r)
		}
		return rows.Err()
	})
	more := len(out) > f.Limit
	if more {
		out = out[:f.Limit]
	}
	return out, more, err
}

// likePrefix turns "connection.*" into "connection.%" and escapes LIKE metacharacters.
func likePrefix(a string) string {
	var b bytes.Buffer
	for _, r := range a {
		switch r {
		case '%', '_', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '*':
			b.WriteByte('%')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
