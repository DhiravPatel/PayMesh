package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/vault"
)

// Stored purposes (files.purpose CHECK constraint).
const (
	PurposeReconciliation  = "reconciliation"
	PurposeDisputeEvidence = "dispute_evidence"
	PurposeExport          = "export"
)

// ParsePurpose maps an API purpose to the stored one. The public enum (OpenAPI) spells the
// reconciliation purpose "reconciliation_report"; the shorter stored name is accepted too.
// Exports are generated internally and cannot be uploaded.
func ParsePurpose(s string) (string, bool) {
	switch s {
	case "reconciliation_report", PurposeReconciliation:
		return PurposeReconciliation, true
	case PurposeDisputeEvidence:
		return PurposeDisputeEvidence, true
	}
	return "", false
}

// APIPurpose renders a stored purpose with the public enum.
func APIPurpose(p string) string {
	if p == PurposeReconciliation {
		return "reconciliation_report"
	}
	return p
}

// ChunkSize is the plaintext size of one stored chunk.
const ChunkSize = 256 << 10

// DefaultMaxUpload is the upload limit (04 §4.1: 1 MiB for reconciliation uploads).
const DefaultMaxUpload int64 = 1 << 20

// MaxEvidenceUpload is the upload limit for dispute evidence: scans and photos are larger, and
// Stripe takes 4.5 MB for all files of a dispute together.
const MaxEvidenceUpload int64 = 4 << 20

// Default per-environment upload quota (Service.QuotaFiles, QuotaBytes): far above normal use
// (one evidence bundle per dispute, one report per provider and day), it bounds what one
// tenant's credentials can put into the shared database.
const (
	DefaultQuotaFiles int64 = 50000
	DefaultQuotaBytes int64 = 5 << 30
)

// DefaultReconciliationRetention is how long reconciliation files are kept (15 §15.8).
const DefaultReconciliationRetention = 2 * 365 * 24 * time.Hour

const storageRef = "pg:file_chunks"

// ErrNotFound is returned for unknown, foreign or expired files.
var ErrNotFound = errors.New("file not found")

// ErrCorrupt is returned when stored contents do not match the recorded size or checksum.
var ErrCorrupt = errors.New("file contents do not match the recorded checksum")

// File is a stored file's metadata.
type File struct {
	ID          string
	TenantID    string
	Environment string
	Purpose     string
	Filename    string
	ContentType string
	Size        int64
	SHA256      []byte
	UploadedBy  string
	CreatedAt   time.Time
	ExpiresAt   *time.Time
}

// Object is the API representation of a file.
type Object struct {
	ID          string      `json:"id"`
	Object      string      `json:"object"`
	Purpose     string      `json:"purpose"`
	Filename    string      `json:"filename"`
	Size        int64       `json:"size"`
	ContentType string      `json:"content_type,omitempty"`
	SHA256      string      `json:"sha256"`
	Livemode    bool        `json:"livemode"`
	CreatedAt   stamp.Time  `json:"created_at"`
	ExpiresAt   *stamp.Time `json:"expires_at,omitempty"`
}

// Render returns the API object.
func (f *File) Render() Object {
	return Object{ID: f.ID, Object: "file", Purpose: APIPurpose(f.Purpose), Filename: f.Filename, Size: f.Size,
		ContentType: f.ContentType, SHA256: hex.EncodeToString(f.SHA256), Livemode: f.Environment == "live",
		CreatedAt: stamp.At(f.CreatedAt), ExpiresAt: stamp.Ptr(f.ExpiresAt)}
}

// Service stores and reads files.
type Service struct {
	DB    *db.DB
	Vault *vault.Vault
	// MaxUpload bounds uploads per stored purpose (default DefaultMaxUpload).
	MaxUpload map[string]int64
	// ReconciliationRetention sets expires_at of reconciliation uploads (default 2 years).
	ReconciliationRetention time.Duration
	// QuotaFiles and QuotaBytes bound the unexpired uploads of one tenant environment
	// (defaults DefaultQuotaFiles, DefaultQuotaBytes).
	QuotaFiles, QuotaBytes int64
	// Scan, when set, inspects every upload before it is stored (ClamAV.Scan, or another
	// content check). A *RejectedError refuses the file with 400 and is audited; any other
	// error means the file could not be checked and refuses it with 503 (fail closed).
	Scan func(ctx context.Context, purpose, contentType string, data []byte) error
	// Now is the clock (tests).
	Now func() time.Time
}

// New returns a file service.
func New(d *db.DB, v *vault.Vault) *Service {
	return &Service{DB: d, Vault: v, MaxUpload: map[string]int64{PurposeDisputeEvidence: MaxEvidenceUpload}, ReconciliationRetention: DefaultReconciliationRetention}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// PutParams describes a file to store.
type PutParams struct {
	Purpose     string
	Filename    string
	ContentType string
	UploadedBy  string
	ExpiresAt   *time.Time
	// OnStore runs inside the storing transaction (audit entries). created is false when an
	// identical file already existed and was returned instead.
	OnStore func(ctx context.Context, tx db.Tx, f *File, created bool) error
}

func validPurpose(p string) bool {
	return p == PurposeReconciliation || p == PurposeDisputeEvidence || p == PurposeExport
}

const fileCols = `id, tenant_id, environment, sha256, size_bytes, purpose, coalesce(filename,''), coalesce(content_type,''),
	coalesce(uploaded_by,''), created_at, expires_at`

func scanFile(row pgx.Row) (*File, error) {
	var f File
	if err := row.Scan(&f.ID, &f.TenantID, &f.Environment, &f.SHA256, &f.Size, &f.Purpose, &f.Filename, &f.ContentType,
		&f.UploadedBy, &f.CreatedAt, &f.ExpiresAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &f, nil
}

func chunkColumn(seq int) string { return "chunk:" + strconv.Itoa(seq) }

// Put stores data in one transaction. Files of the same purpose with identical contents are
// deduplicated (except exports): the existing file is returned with created=false.
func (s *Service) Put(ctx context.Context, sc db.Scope, p PutParams, data []byte) (*File, bool, error) {
	if !validPurpose(p.Purpose) {
		return nil, false, fmt.Errorf("files: invalid purpose %q", p.Purpose)
	}
	sum := sha256.Sum256(data)
	id := ids.New(ids.File)
	var out *File
	var created bool
	err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		f, err := scanFile(tx.QueryRow(ctx, `INSERT INTO files (id, tenant_id, environment, sha256, size_bytes, purpose, filename,
			content_type, storage_ref, encrypted, uploaded_by, expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,''),$9,true,NULLIF($10,''),$11)
			ON CONFLICT (tenant_id, environment, sha256, purpose) WHERE purpose <> 'export' DO NOTHING
			RETURNING `+fileCols, id, sc.TenantID, sc.Environment, sum[:], int64(len(data)), p.Purpose, p.Filename, p.ContentType,
			storageRef, p.UploadedBy, p.ExpiresAt))
		switch {
		case errors.Is(err, ErrNotFound):
			// Same checksum already stored for this purpose: idempotent re-upload.
			f, err = scanFile(tx.QueryRow(ctx, `SELECT `+fileCols+` FROM files WHERE tenant_id=$1 AND environment=$2 AND sha256=$3 AND purpose=$4`,
				sc.TenantID, sc.Environment, sum[:], p.Purpose))
			if err != nil {
				return err
			}
			if f.ExpiresAt != nil && p.ExpiresAt != nil && p.ExpiresAt.After(*f.ExpiresAt) {
				// Re-uploading refreshes the retention clock of the stored copy.
				if _, err := tx.Exec(ctx, `UPDATE files SET expires_at=$2 WHERE id=$1 AND tenant_id=$3`, f.ID, p.ExpiresAt, sc.TenantID); err != nil {
					return err
				}
				f.ExpiresAt = p.ExpiresAt
			}
			out, created = f, false
		case err != nil:
			return err
		default:
			for seq := 0; seq*ChunkSize < len(data); seq++ {
				end := min((seq+1)*ChunkSize, len(data))
				if err := s.insertChunk(ctx, tx, sc, f.ID, seq, data[seq*ChunkSize:end]); err != nil {
					return err
				}
			}
			out, created = f, true
		}
		if p.OnStore != nil {
			return p.OnStore(ctx, tx, out, created)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return out, created, nil
}

func (s *Service) insertChunk(ctx context.Context, tx db.Tx, sc db.Scope, fileID string, seq int, plain []byte) error {
	enc, err := s.Vault.EncryptField(ctx, tx, sc, "files", fileID, chunkColumn(seq), plain)
	if err != nil {
		return fmt.Errorf("files: encrypt chunk: %w", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO file_chunks (file_id, seq, tenant_id, environment, data) VALUES ($1,$2,$3,$4,$5)`,
		fileID, seq, sc.TenantID, sc.Environment, enc)
	return err
}

// GetTx reads a file's metadata inside the caller's transaction. Expired files are not found.
func GetTx(ctx context.Context, tx db.Tx, sc db.Scope, id string, now time.Time) (*File, error) {
	f, err := scanFile(tx.QueryRow(ctx, `SELECT `+fileCols+` FROM files WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
		id, sc.TenantID, sc.Environment))
	if err != nil {
		return nil, err
	}
	if f.ExpiresAt != nil && !f.ExpiresAt.After(now) {
		return nil, ErrNotFound
	}
	return f, nil
}

// Get reads a file's metadata.
func (s *Service) Get(ctx context.Context, sc db.Scope, id string) (*File, error) {
	var f *File
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		f, err = GetTx(ctx, tx, sc, id, s.now())
		return err
	})
	return f, err
}

// Open returns the file's metadata and a reader of its decrypted contents. Chunks are fetched
// one at a time (each in its own short read transaction), so large files stream with bounded
// memory. The reader reports ErrCorrupt instead of io.EOF when the contents do not match the
// recorded size and SHA-256.
func (s *Service) Open(ctx context.Context, sc db.Scope, id string) (*File, io.ReadCloser, error) {
	f, err := s.Get(ctx, sc, id)
	if err != nil {
		return nil, nil, err
	}
	return f, &reader{ctx: ctx, s: s, sc: sc, f: f, h: sha256.New()}, nil
}

// ReadAll returns the whole decrypted file; files larger than limit (when > 0) are rejected.
func (s *Service) ReadAll(ctx context.Context, sc db.Scope, id string, limit int64) ([]byte, *File, error) {
	f, rc, err := s.Open(ctx, sc, id)
	if err != nil {
		return nil, nil, err
	}
	defer rc.Close()
	if limit > 0 && f.Size > limit {
		return nil, f, fmt.Errorf("files: %s is %d bytes, limit %d", id, f.Size, limit)
	}
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, f, err
	}
	return b, f, nil
}

type reader struct {
	ctx context.Context
	s   *Service
	sc  db.Scope
	f   *File
	seq int
	n   int64
	buf []byte
	h   hash.Hash
	err error
}

func (r *reader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		if r.n >= r.f.Size {
			// All bytes read: verify the checksum before reporting EOF.
			r.err = io.EOF
			if !bytes.Equal(r.h.Sum(nil), r.f.SHA256) {
				r.err = ErrCorrupt
			}
			continue
		}
		var blob []byte
		err := r.s.DB.TenantRead(r.ctx, r.sc, func(tx db.Tx) error {
			if err := tx.QueryRow(r.ctx, `SELECT data FROM file_chunks WHERE file_id=$1 AND seq=$2 AND tenant_id=$3`, r.f.ID, r.seq, r.sc.TenantID).Scan(&blob); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrCorrupt
				}
				return err
			}
			pt, err := r.s.Vault.DecryptField(r.ctx, tx, r.sc, "files", r.f.ID, chunkColumn(r.seq), blob)
			if err != nil {
				return fmt.Errorf("files: decrypt chunk %d of %s: %w", r.seq, r.f.ID, err)
			}
			blob = pt
			return nil
		})
		if err != nil {
			r.err = err
			continue
		}
		r.seq++
		r.n += int64(len(blob))
		if r.n > r.f.Size || len(blob) == 0 {
			r.err = ErrCorrupt
			continue
		}
		r.h.Write(blob)
		r.buf = blob
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

func (r *reader) Close() error {
	r.buf = nil
	if r.err == nil {
		r.err = errors.New("files: reader closed")
	}
	return nil
}

// Writer streams a generated file into storage chunk by chunk (exports). Nothing is visible
// until Commit inserts the files row; Abort (or a crash) leaves only orphaned chunks, which the
// retention job removes.
type Writer struct {
	ctx  context.Context
	s    *Service
	sc   db.Scope
	p    PutParams
	id   string
	buf  []byte
	seq  int
	size int64
	h    hash.Hash
	err  error
	done bool
}

// NewWriter starts a streamed file. ctx bounds every chunk write.
func (s *Service) NewWriter(ctx context.Context, sc db.Scope, p PutParams) *Writer {
	return &Writer{ctx: ctx, s: s, sc: sc, p: p, id: ids.New(ids.File), h: sha256.New()}
}

// ID returns the file id the writer will commit.
func (w *Writer) ID() string { return w.id }

// Size returns the bytes written so far.
func (w *Writer) Size() int64 { return w.size + int64(len(w.buf)) }

// Write implements io.Writer.
func (w *Writer) Write(b []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.done {
		return 0, errors.New("files: write after commit")
	}
	w.buf = append(w.buf, b...)
	for len(w.buf) >= ChunkSize {
		if err := w.flush(w.buf[:ChunkSize]); err != nil {
			w.err = err
			return 0, err
		}
		w.buf = append(w.buf[:0], w.buf[ChunkSize:]...)
	}
	return len(b), nil
}

func (w *Writer) flush(chunk []byte) error {
	err := w.s.DB.Tenant(w.ctx, w.sc, func(tx db.Tx) error {
		return w.s.insertChunk(w.ctx, tx, w.sc, w.id, w.seq, chunk)
	})
	if err != nil {
		return err
	}
	w.h.Write(chunk)
	w.size += int64(len(chunk))
	w.seq++
	return nil
}

// Commit flushes the remaining bytes and records the file.
func (w *Writer) Commit() (*File, error) {
	if w.err != nil {
		return nil, w.err
	}
	if w.done {
		return nil, errors.New("files: commit twice")
	}
	if !validPurpose(w.p.Purpose) {
		return nil, fmt.Errorf("files: invalid purpose %q", w.p.Purpose)
	}
	if len(w.buf) > 0 {
		if err := w.flush(w.buf); err != nil {
			w.err = err
			return nil, err
		}
		w.buf = nil
	}
	var f *File
	err := w.s.DB.Tenant(w.ctx, w.sc, func(tx db.Tx) error {
		var err error
		f, err = scanFile(tx.QueryRow(w.ctx, `INSERT INTO files (id, tenant_id, environment, sha256, size_bytes, purpose, filename,
			content_type, storage_ref, encrypted, uploaded_by, expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,''),$9,true,NULLIF($10,''),$11)
			RETURNING `+fileCols, w.id, w.sc.TenantID, w.sc.Environment, w.h.Sum(nil), w.size, w.p.Purpose, w.p.Filename,
			w.p.ContentType, storageRef, w.p.UploadedBy, w.p.ExpiresAt))
		if err != nil {
			return err
		}
		if w.p.OnStore != nil {
			return w.p.OnStore(w.ctx, tx, f, true)
		}
		return nil
	})
	if err != nil {
		w.err = err
		return nil, err
	}
	w.done = true
	return f, nil
}

// Abort discards the chunks written so far (best effort).
func (w *Writer) Abort() {
	if w.done {
		return
	}
	w.done = true
	ctx := context.WithoutCancel(w.ctx)
	_ = w.s.DB.Tenant(ctx, w.sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM file_chunks WHERE file_id=$1 AND tenant_id=$2`, w.id, w.sc.TenantID)
		return err
	})
}

// PurgeExpired deletes up to limit files whose expires_at has passed, with their chunks, across
// all tenants (retention job). It returns the number of files deleted.
func PurgeExpired(ctx context.Context, d *db.DB, now time.Time, limit int) (int64, error) {
	var n int64
	err := d.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM files WHERE expires_at < $1 ORDER BY expires_at LIMIT $2 FOR UPDATE SKIP LOCKED`, now, limit)
		if err != nil {
			return err
		}
		var idList []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			idList = append(idList, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(idList) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM file_chunks WHERE file_id = ANY($1)`, idList); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM files WHERE id = ANY($1)`, idList)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// PurgeOrphanChunks deletes up to limit chunks older than before that belong to no file
// (abandoned streamed writes). It returns the number of chunks deleted.
func PurgeOrphanChunks(ctx context.Context, d *db.DB, before time.Time, limit int) (int64, error) {
	var n int64
	err := d.System(ctx, func(tx db.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM file_chunks WHERE (file_id, seq) IN (
			SELECT c.file_id, c.seq FROM file_chunks c
			WHERE c.created_at < $1 AND NOT EXISTS (SELECT 1 FROM files f WHERE f.id = c.file_id)
			LIMIT $2)`, before, limit)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}
