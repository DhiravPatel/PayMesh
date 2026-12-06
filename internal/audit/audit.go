// Package audit writes the append-only, hash-chained audit log (spec 09 §9.3): each row stores
// SHA-256(prev_hash || canonical(row)). Writes are serialised with a transaction-level advisory
// lock so the chain is linear across replicas.
package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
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
	CreatedAt   time.Time      `json:"created_at"`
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
// with the change it describes.
func Write(ctx context.Context, tx db.Tx, e Event) (string, error) {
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
	// The chain is global (not per tenant): audit rows are read with RLS bypassed only.
	prev := make([]byte, 32)
	var last []byte
	err = tx.QueryRow(ctx, `SELECT hash FROM audit_events ORDER BY seq DESC LIMIT 1`).Scan(&last)
	if err == nil {
		prev = last
	} else if !errors.Is(db.NotFound(err), db.ErrNotFound) {
		return "", err
	}
	id := ids.New("aud_")
	at := time.Now().UTC().Truncate(time.Microsecond)
	var ip *netip.Addr
	ipStr := ""
	if a, perr := netip.ParseAddr(e.IP); perr == nil {
		ip = &a
		ipStr = a.String()
	}
	h := sha256.New()
	h.Write(prev)
	h.Write(canonical(id, e.TenantID, e.Environment, e.ActorType, e.ActorID, e.Action, e.ObjectType, e.ObjectID, details, ipStr, e.RequestID, at))
	sum := h.Sum(nil)
	_, err = tx.Exec(ctx, `INSERT INTO audit_events (id, tenant_id, environment, actor_type, actor_id, action, object_type, object_id, details, ip, request_id, prev_hash, hash, created_at)
		VALUES ($1, NULLIF($2,''), NULLIF($3,''), $4, NULLIF($5,''), $6, NULLIF($7,''), NULLIF($8,''), $9, $10, NULLIF($11,''), $12, $13, $14)`,
		id, e.TenantID, e.Environment, e.ActorType, e.ActorID, e.Action, e.ObjectType, e.ObjectID, details, ip, e.RequestID, prev, sum, at)
	return id, err
}

// VerifyResult reports a chain verification.
type VerifyResult struct {
	Rows     int64  `json:"rows"`
	OK       bool   `json:"ok"`
	BrokenAt int64  `json:"broken_at_seq,omitempty"`
	Reason   string `json:"reason,omitempty"`
	HeadHash string `json:"head_hash,omitempty"`
}

// Verify recomputes the whole chain (paymesh audit verify).
func Verify(ctx context.Context, d *db.DB) (VerifyResult, error) {
	var res VerifyResult
	err := d.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT seq, id, coalesce(tenant_id,''), coalesce(environment,''), actor_type, coalesce(actor_id,''), action,
			coalesce(object_type,''), coalesce(object_id,''), details::text, coalesce(host(ip),''), coalesce(request_id,''), prev_hash, hash, created_at
			FROM audit_events ORDER BY seq`)
		if err != nil {
			return err
		}
		defer rows.Close()
		prev := make([]byte, 32)
		for rows.Next() {
			var seq int64
			var id, tenant, env, at, aid, action, ot, oid, details, ip, rid string
			var ph, hh []byte
			var created time.Time
			if err := rows.Scan(&seq, &id, &tenant, &env, &at, &aid, &action, &ot, &oid, &details, &ip, &rid, &ph, &hh, &created); err != nil {
				return err
			}
			res.Rows++
			if !bytes.Equal(ph, prev) {
				res.BrokenAt, res.Reason = seq, "prev_hash does not match previous row"
				return nil
			}
			var dv any
			if err := json.Unmarshal([]byte(details), &dv); err != nil {
				res.BrokenAt, res.Reason = seq, "details not JSON"
				return nil
			}
			canon, _ := json.Marshal(dv)
			h := sha256.New()
			h.Write(prev)
			h.Write(canonical(id, tenant, env, at, aid, action, ot, oid, canon, ip, rid, created))
			sum := h.Sum(nil)
			if !bytes.Equal(sum, hh) {
				res.BrokenAt, res.Reason = seq, "row hash mismatch (row modified)"
				return nil
			}
			prev = hh
		}
		if err := rows.Err(); err != nil {
			return err
		}
		res.OK = true
		res.HeadHash = hex.EncodeToString(prev)
		return nil
	})
	return res, err
}

// Filter for listing.
type Filter struct {
	TenantID      string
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
			add("seq < (SELECT seq FROM audit_events WHERE id = $%d)", f.StartingAfter)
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
