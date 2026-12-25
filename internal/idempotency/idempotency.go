// Package idempotency implements merchant-facing Idempotency-Key semantics (spec 04 §4.1.3).
package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
)

// MaxKeyLength is the longest accepted key.
const MaxKeyLength = 255

// Outcome of Begin.
type Outcome int

const (
	// Proceed: first use of the key; the caller performs the request and then calls Complete
	// (or Release when it failed before any side effect).
	Proceed Outcome = iota
	// Replay: a completed response exists; return it with PayMesh-Idempotent-Replayed: true.
	Replay
	// InProgress: another request with this key is running → 409 + Retry-After: 1.
	InProgress
	// Mismatch: same key, different request → 422 idempotency_key_reused.
	Mismatch
	// Resume: a previous request with this key crashed after creating a resource whose outcome
	// may not be final; the caller returns the resource's current state (04 §4.1.3).
	Resume
	// OtherCaller: the key was first used by another API key or user, which may hold scopes this
	// caller lacks → 422 idempotency_key_reused, and nothing of the stored request is shown.
	OtherCaller
)

// Result of Begin.
type Result struct {
	Outcome    Outcome
	Status     int
	Body       json.RawMessage
	ResourceID string
}

// Store manages records.
type Store struct {
	DB        *db.DB
	Retention time.Duration
	// Lock is how long an in-progress record blocks concurrent requests before it is considered
	// abandoned by a crashed process.
	Lock time.Duration
	// Sealer, when set (*vault.Vault in production), encrypts stored responses with the
	// tenant's data key: replays can hold customer data, which must not sit in the database in
	// plaintext (09 §9.2). Without one, bodies are stored as before (tests, tools).
	Sealer Sealer
}

// Sealer is field encryption bound to a tenant scope (*vault.Vault).
type Sealer interface {
	EncryptField(ctx context.Context, tx db.Tx, s db.Scope, table, id, column string, plaintext []byte) ([]byte, error)
	DecryptField(ctx context.Context, tx db.Tx, s db.Scope, table, id, column string, blob []byte) ([]byte, error)
}

// SealTable and SealColumn are the field encryption coordinates of a stored response (the AAD
// also binds tenant, environment and the key as row id). They name the real table and column,
// as vault.EncryptedColumns lists them, so DEK rotation re-encrypts stored responses and keeps
// their DEK version until none is left. Code that rewrites stored responses (customer erasure)
// must use the same ones.
const (
	SealTable  = "idempotency_records"
	SealColumn = "response_enc"
)

// RequestHash canonicalises method + path + body (object keys sorted, whitespace removed).
func RequestHash(method, path string, body []byte) []byte {
	canon := body
	if len(bytes.TrimSpace(body)) > 0 {
		var v any
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&v); err == nil {
			if b, err := json.Marshal(v); err == nil {
				canon = b
			}
		}
	}
	h := sha256.New()
	h.Write([]byte(method))
	h.Write([]byte{0})
	h.Write([]byte(path))
	h.Write([]byte{0})
	h.Write(canon)
	return h.Sum(nil)
}

// Begin claims a key for a request. callers are the ids of the API key or user sending it: the
// first is stored with a new record, and an existing record answers only a request from one
// of them (OtherCaller otherwise). Without callers, and for records stored without one, any
// caller of the tenant and environment matches.
func (s *Store) Begin(ctx context.Context, sc db.Scope, key, method, path string, hash []byte, callers ...string) (Result, error) {
	var caller *string
	if len(callers) > 0 && callers[0] != "" {
		caller = &callers[0]
	}
	lock := s.Lock
	if lock <= 0 {
		lock = 2 * time.Minute
	}
	ret := s.Retention
	if ret <= 0 {
		ret = 720 * time.Hour
	}
	var res Result
	err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO idempotency_records (tenant_id, environment, key, request_hash, method, path, state, locked_until, expires_at, caller)
			VALUES ($1,$2,$3,$4,$5,$6,'in_progress', now() + $7::interval, now() + $8::interval, $9)
			ON CONFLICT (tenant_id, environment, key) DO NOTHING`,
			sc.TenantID, sc.Environment, key, hash, method, path, interval(lock), interval(ret), caller)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			res = Result{Outcome: Proceed}
			return nil
		}
		var storedHash []byte
		var state string
		var status *int
		var body, sealed []byte
		var resource *string
		var lockedUntil *time.Time
		var expired bool
		var storedCaller *string
		err = tx.QueryRow(ctx, `SELECT request_hash, state, response_status, response_body, response_enc, resource_id, locked_until, expires_at < now(), caller
			FROM idempotency_records WHERE tenant_id = $1 AND environment = $2 AND key = $3 FOR UPDATE`,
			sc.TenantID, sc.Environment, key).Scan(&storedHash, &state, &status, &body, &sealed, &resource, &lockedUntil, &expired, &storedCaller)
		if err != nil {
			return err
		}
		if expired {
			// Past retention: treat as a fresh key.
			_, err := tx.Exec(ctx, `UPDATE idempotency_records SET request_hash = $4, method = $5, path = $6, state = 'in_progress',
				response_status = NULL, response_body = NULL, response_enc = NULL, resource_id = NULL, locked_until = now() + $7::interval,
				created_at = now(), expires_at = now() + $8::interval, caller = $9
				WHERE tenant_id = $1 AND environment = $2 AND key = $3`,
				sc.TenantID, sc.Environment, key, hash, method, path, interval(lock), interval(ret), caller)
			res = Result{Outcome: Proceed}
			return err
		}
		if storedCaller != nil && len(callers) > 0 && !slices.Contains(callers, *storedCaller) {
			res = Result{Outcome: OtherCaller}
			return nil
		}
		if !bytes.Equal(storedHash, hash) {
			res = Result{Outcome: Mismatch}
			return nil
		}
		if resource != nil {
			res.ResourceID = *resource
		}
		if state == "completed" {
			res.Outcome = Replay
			if status != nil {
				res.Status = *status
			}
			if sealed != nil {
				if s.Sealer == nil {
					return errors.New("idempotency: stored response is encrypted but no sealer is configured")
				}
				plain, err := s.Sealer.DecryptField(ctx, tx, sc, SealTable, key, SealColumn, sealed)
				if err != nil {
					return err
				}
				res.Body = plain
				return nil
			}
			res.Body = storedBody(body)
			return nil
		}
		if lockedUntil != nil && lockedUntil.After(time.Now()) {
			res.Outcome = InProgress
			return nil
		}
		// Abandoned by a crashed process: take it over.
		if _, err := tx.Exec(ctx, `UPDATE idempotency_records SET locked_until = now() + $4::interval
			WHERE tenant_id = $1 AND environment = $2 AND key = $3`, sc.TenantID, sc.Environment, key, interval(lock)); err != nil {
			return err
		}
		if res.ResourceID != "" {
			res.Outcome = Resume
		} else {
			res.Outcome = Proceed
		}
		return nil
	})
	return res, err
}

type keyCtx struct{}

// WithKey puts the request's idempotency key into the context, for AttachResource.
func WithKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, keyCtx{}, key)
}

// Key returns the request's idempotency key, or "".
func Key(ctx context.Context) string {
	k, _ := ctx.Value(keyCtx{}).(string)
	return k
}

// AttachResource records the created resource inside the transaction that creates it, so a
// crash afterwards resumes with the resource instead of creating a second one.
func AttachResource(ctx context.Context, tx db.Tx, sc db.Scope, key, resourceID string) error {
	if key == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE idempotency_records SET resource_id = $4 WHERE tenant_id = $1 AND environment = $2 AND key = $3 AND state = 'in_progress'`,
		sc.TenantID, sc.Environment, key, resourceID)
	return err
}

// Complete stores the final response.
func (s *Store) Complete(ctx context.Context, sc db.Scope, key string, status int, body []byte, resourceID string) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		plain, sealed := jsonOrNull(body), []byte(nil)
		if s.Sealer != nil && plain != nil {
			var err error
			if sealed, err = s.Sealer.EncryptField(ctx, tx, sc, SealTable, key, SealColumn, body); err != nil {
				return err
			}
			plain = nil
		}
		_, err := tx.Exec(ctx, `UPDATE idempotency_records SET state = 'completed', response_status = $4, response_body = $5,
			response_enc = $6, resource_id = COALESCE(NULLIF($7,''), resource_id), locked_until = NULL
			WHERE tenant_id = $1 AND environment = $2 AND key = $3`, sc.TenantID, sc.Environment, key, status, plain, sealed, resourceID)
		return err
	})
}

// Release deletes an in-progress record (failure before any side effect: the key may be reused).
func (s *Store) Release(ctx context.Context, sc db.Scope, key string) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM idempotency_records WHERE tenant_id = $1 AND environment = $2 AND key = $3 AND state = 'in_progress' AND resource_id IS NULL`,
			sc.TenantID, sc.Environment, key)
		return err
	})
}

// Unlock keeps the record in progress but lets the next request resume immediately (5xx after a
// side effect may have occurred: replays return the resource's current state).
func (s *Store) Unlock(ctx context.Context, sc db.Scope, key string) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE idempotency_records SET locked_until = now() WHERE tenant_id = $1 AND environment = $2 AND key = $3 AND state = 'in_progress'`,
			sc.TenantID, sc.Environment, key)
		return err
	})
}

// Purge deletes expired records (maintenance job).
func Purge(ctx context.Context, d *db.DB) (int64, error) {
	const batch = 5000
	for total := int64(0); ; {
		n, err := PurgeBatch(ctx, d, batch)
		total += n
		if err != nil || n < batch {
			return total, err
		}
	}
}

// PurgeBatch deletes at most limit expired records.
func PurgeBatch(ctx context.Context, d *db.DB, limit int) (int64, error) {
	var n int64
	err := d.System(ctx, func(tx db.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM idempotency_records WHERE expires_at < now() AND ctid = ANY(ARRAY(
			SELECT ctid FROM idempotency_records WHERE expires_at < now() ORDER BY expires_at LIMIT $1))`, limit)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// jsonOrNull wraps a response body for the jsonb column as a JSON string, so a replay returns
// the original bytes (jsonb would reorder object keys and drop whitespace). TST-IDM-001.
func jsonOrNull(b []byte) any {
	if len(b) == 0 || !json.Valid(b) {
		return nil
	}
	s, err := json.Marshal(string(b))
	if err != nil {
		return nil
	}
	return s
}

// storedBody returns the original response bytes: a JSON string holds them verbatim; records
// written before bodies were stored as strings hold the (key-reordered) document itself.
func storedBody(b []byte) json.RawMessage {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if json.Unmarshal(b, &s) == nil {
			return json.RawMessage(s)
		}
	}
	return b
}

func interval(d time.Duration) string { return time.Duration(d).String() }

// ErrNoRows re-export.
var ErrNoRows = errors.Join(pgx.ErrNoRows)
