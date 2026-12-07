package audit

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"sync"

	"github.com/paymesh/paymesh/internal/db"
)

// Keyed chain (09 §9.4). The SHA-256 chain alone convinces only someone who cannot recompute
// it: whoever can write audit_events (its owner can disable the append-only trigger) can
// rewrite a row and re-hash every later one. Each row therefore also stores
//
//	mac = 0x01 | key version (uint32) | HMAC-SHA256(audit key, "paymesh-audit-mac-v1" 0 version seq hash)
//
// The audit key is 256 random bits wrapped by the KEK (table audit_keys), like a DEK: it works
// with a file KEK and with Vault Transit (where the KEK never leaves Vault), and someone holding
// only the database cannot unwrap it, so cannot sign a rewritten row. A row's hash commits to
// every earlier row, so a valid MAC also authenticates all rows before it: rows without a MAC
// (written before this existed, or by a process without the KEK) are covered by the next
// signed row, and only an unsigned tail is unauthenticated (Verify fails on it). Deleting the
// newest rows leaves a valid shorter chain; anchors kept outside the database catch that
// (anchor.go).
//
// Key loss: when the audit_keys row is gone, Write creates a new key version so new events
// stay signed, and Verify fails on every row signed with the missing version: a missing key is
// indistinguishable from tampering, and those rows cannot be authenticated any more.

// KEK wraps and unwraps the audit key; vault.KEK satisfies it.
type KEK interface {
	ID() string
	Wrap(ctx context.Context, key []byte) ([]byte, error)
	Unwrap(ctx context.Context, wrapped []byte) ([]byte, error)
}

const (
	macFormat byte = 1
	macLen         = 1 + 4 + sha256.Size
)

// keyring holds the KEKs this process can use for audit keys and the keys it unwrapped.
type keyring struct {
	mu      sync.Mutex
	primary KEK            // wraps new audit keys; nil: this process writes unsigned rows
	keks    map[string]KEK // by ID, for unwrapping
	keys    map[string][]byte
}

func newKeyring() *keyring {
	return &keyring{keks: map[string]KEK{}, keys: map[string][]byte{}}
}

// processKeys is the keyring of Write and Verify: they are called from every package with
// only a transaction or pool at hand, so the KEK is process configuration (UseKEK).
var processKeys = newKeyring()

// UseKEK makes this process sign the audit events it writes and check row MACs in Verify.
// k wraps a new audit key; older KEKs (a restore with the previous master key) only unwrap.
// Every process that writes audit events calls it once its KEK is known (cmd/paymesh does in
// buildKEK). A process that never does writes unsigned rows: Verify accepts them only while a
// later signed row authenticates them.
func UseKEK(k KEK, older ...KEK) {
	processKeys.use(k, older...)
}

func (r *keyring) use(k KEK, older ...KEK) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if k != nil {
		r.primary = k
		r.keks[k.ID()] = k
	}
	for _, o := range older {
		if o != nil {
			r.keks[o.ID()] = o
		}
	}
}

func (r *keyring) signing() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.primary != nil
}

// unwrap opens a wrapped audit key once per process (Transit: one Vault call).
func (r *keyring) unwrap(ctx context.Context, version int, kekID string, wrapped []byte) ([]byte, error) {
	d := sha256.Sum256(wrapped)
	ck := kekID + "|" + string(d[:])
	r.mu.Lock()
	key, ok := r.keys[ck]
	k := r.keks[kekID]
	r.mu.Unlock()
	if ok {
		return key, nil
	}
	if k == nil {
		return nil, fmt.Errorf("audit key version %d is wrapped by key-encryption key %s, which is not configured ('paymesh keys rewrap' re-wraps it)", version, kekID)
	}
	key, err := k.Unwrap(ctx, wrapped)
	if err != nil {
		return nil, fmt.Errorf("audit key version %d: unwrap: %w", version, err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("audit key version %d: unwrapped key has %d bytes", version, len(key))
	}
	r.mu.Lock()
	r.keys[ck] = key
	r.mu.Unlock()
	return key, nil
}

// signingKey returns the key that signs a new row: the newest audit key, or a new one when
// none exists (first signed write, or the key was lost). Write calls it under the chain lock,
// so two writers never create a key at once. headMAC is the MAC of the current head row: after
// a key loss the new version follows the head's, so rows under the lost key stay attributable.
func (r *keyring) signingKey(ctx context.Context, tx db.Tx, version *int32, wrapped []byte, kekID *string, headMAC []byte) (uint32, []byte, error) {
	if version != nil && kekID != nil {
		key, err := r.unwrap(ctx, int(*version), *kekID, wrapped)
		return uint32(*version), key, err
	}
	r.mu.Lock()
	k := r.primary
	r.mu.Unlock()
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return 0, nil, err
	}
	w, err := k.Wrap(ctx, key)
	if err != nil {
		return 0, nil, fmt.Errorf("wrap audit key: %w", err)
	}
	v := uint32(1)
	if hv, ok := macVersion(headMAC); ok {
		v = hv + 1
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_keys (version, wrapped_key, kek_id) VALUES ($1, $2, $3)`, int64(v), w, k.ID()); err != nil {
		return 0, nil, fmt.Errorf("store audit key: %w", err)
	}
	d := sha256.Sum256(w)
	r.mu.Lock()
	r.keys[k.ID()+"|"+string(d[:])] = key
	r.mu.Unlock()
	return v, key, nil
}

// rowMAC signs a row's chain hash and position.
func rowMAC(version uint32, key []byte, seq int64, hash []byte) []byte {
	m := hmac.New(sha256.New, key)
	var b [12]byte
	binary.BigEndian.PutUint32(b[:4], version)
	binary.BigEndian.PutUint64(b[4:], uint64(seq))
	m.Write([]byte("paymesh-audit-mac-v1\x00"))
	m.Write(b[:])
	m.Write(hash)
	out := make([]byte, 0, macLen)
	out = append(out, macFormat)
	out = binary.BigEndian.AppendUint32(out, version)
	return append(out, m.Sum(nil)...)
}

// macVersion returns the key version of a stored MAC.
func macVersion(mac []byte) (uint32, bool) {
	if len(mac) != macLen || mac[0] != macFormat {
		return 0, false
	}
	return binary.BigEndian.Uint32(mac[1:5]), true
}

// verifyKey is an audit key as Verify sees it: usable, or the reason it is not.
type verifyKey struct {
	key []byte
	err error
}

// loadKeys unwraps every audit key for Verify. A key this process cannot unwrap is kept with
// its error: rows signed with it fail (fail closed: a database-only attacker could otherwise
// swap in a key nobody can open and forge rows "under" it).
func (r *keyring) loadKeys(ctx context.Context, tx db.Tx) (map[uint32]verifyKey, error) {
	rows, err := tx.Query(ctx, `SELECT version, wrapped_key, kek_id FROM audit_keys ORDER BY version`)
	if err != nil {
		return nil, err
	}
	type rec struct {
		version int32
		wrapped []byte
		kekID   string
	}
	var recs []rec
	for rows.Next() {
		var x rec
		if err := rows.Scan(&x.version, &x.wrapped, &x.kekID); err != nil {
			rows.Close()
			return nil, err
		}
		recs = append(recs, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[uint32]verifyKey, len(recs))
	for _, x := range recs {
		key, err := r.unwrap(ctx, int(x.version), x.kekID, x.wrapped)
		out[uint32(x.version)] = verifyKey{key: key, err: err}
	}
	return out, nil
}

// RewrapKeys re-wraps every audit key with primary after a KEK change (vault.RewrapAll, inside
// its transaction); unwrap opens keys wrapped by an earlier KEK. Returns how many it re-wrapped.
func RewrapKeys(ctx context.Context, tx db.Tx, unwrap func(ctx context.Context, kekID string, wrapped []byte) ([]byte, error), primary KEK) (int, error) {
	rows, err := tx.Query(ctx, `SELECT version, wrapped_key, kek_id FROM audit_keys WHERE kek_id <> $1 ORDER BY version FOR UPDATE`, primary.ID())
	if err != nil {
		return 0, err
	}
	type rec struct {
		version int32
		wrapped []byte
		kekID   string
	}
	var recs []rec
	for rows.Next() {
		var x rec
		if err := rows.Scan(&x.version, &x.wrapped, &x.kekID); err != nil {
			rows.Close()
			return 0, err
		}
		recs = append(recs, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, x := range recs {
		key, err := unwrap(ctx, x.kekID, x.wrapped)
		if err != nil {
			return 0, fmt.Errorf("audit key version %d: %w", x.version, err)
		}
		w, err := primary.Wrap(ctx, key)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE audit_keys SET wrapped_key = $2, kek_id = $3 WHERE version = $1`, x.version, w, primary.ID()); err != nil {
			return 0, err
		}
	}
	return len(recs), nil
}
