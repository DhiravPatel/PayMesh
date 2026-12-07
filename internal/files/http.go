package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

// multipartOverhead is the allowance for multipart envelopes (boundaries, part headers and the
// purpose field) on top of the largest permitted file.
const multipartOverhead = 16 << 10

// Routes registers the upload endpoint. The API middleware's 256 KiB body limit does not apply
// to this route; the handler enforces its own limit per purpose.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/admin/files", s.handleUpload)
}

func (s *Service) maxUpload(purpose string) int64 {
	if n, ok := s.MaxUpload[purpose]; ok && n > 0 {
		return n
	}
	return DefaultMaxUpload
}

func (s *Service) maxAnyUpload() int64 {
	return max(s.maxUpload(PurposeReconciliation), s.maxUpload(PurposeDisputeEvidence))
}

// scopeFor returns the scope required to upload a file of a purpose.
func scopeFor(purpose string) string {
	if purpose == PurposeDisputeEvidence {
		return auth.ScopeDisputesWrite
	}
	return auth.ScopeReconWrite
}

type uploadForm struct {
	purpose     string
	filename    string
	contentType string
	data        []byte
	hasFile     bool
}

func (s *Service) handleUpload(w http.ResponseWriter, r *http.Request) error {
	p := httpx.Principal(r)
	if p == nil {
		return apierr.New("authentication_required", "authentication required")
	}
	// Reject callers that could not upload any purpose before reading megabytes of body.
	if !p.Can(auth.ScopeReconWrite) && !p.Can(auth.ScopeDisputesWrite) {
		return httpx.Require(r, auth.ScopeReconWrite)
	}
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" || params["boundary"] == "" {
		return apierr.New("unsupported_media_type", "file uploads must be sent as multipart/form-data with fields file and purpose")
	}
	limit := s.maxAnyUpload()
	body, err := httpx.ReadBody(w, r, limit+multipartOverhead)
	if err != nil {
		return err
	}
	form, err := parseForm(body, params["boundary"], limit)
	if err != nil {
		return err
	}
	if form.purpose == "" {
		return apierr.Invalid("purpose", "purpose is required")
	}
	purpose, ok := ParsePurpose(form.purpose)
	if !ok {
		return apierr.Invalid("purpose", "purpose must be reconciliation_report or dispute_evidence")
	}
	if err := httpx.Require(r, scopeFor(purpose)); err != nil {
		return err
	}
	if !form.hasFile {
		return apierr.Invalid("file", "file is required")
	}
	if len(form.data) == 0 {
		return apierr.Invalid("file", "file is empty")
	}
	if int64(len(form.data)) > s.maxUpload(purpose) {
		return apierr.New("payload_too_large", "%s files are limited to %d bytes", APIPurpose(purpose), s.maxUpload(purpose))
	}
	ct, err := contentTypeFor(purpose, form.data)
	if err != nil {
		return err
	}
	if err := s.scan(r, purpose, ct, form); err != nil {
		return err
	}
	sc := httpx.Scope(r)
	if err := s.checkQuota(r.Context(), sc, int64(len(form.data))); err != nil {
		return err
	}
	pp := PutParams{Purpose: purpose, Filename: sanitizeFilename(form.filename), ContentType: ct, UploadedBy: p.ActorID()}
	if purpose == PurposeReconciliation && s.ReconciliationRetention > 0 {
		exp := s.now().Add(s.ReconciliationRetention).UTC()
		pp.ExpiresAt = &exp
	}
	pp.OnStore = func(ctx context.Context, tx db.Tx, f *File, created bool) error {
		return auditFile(ctx, tx, r, "file.uploaded", f.ID, map[string]any{"purpose": APIPurpose(f.Purpose), "size": f.Size,
			"sha256": hex.EncodeToString(f.SHA256), "filename": f.Filename, "deduplicated": !created})
	}
	f, _, err := s.Put(r.Context(), sc, pp, form.data)
	if err != nil {
		return err
	}
	httpx.Created(w, f.Render())
	return nil
}

// auditFile writes an audit event about a file, attributed to the request's principal.
func auditFile(ctx context.Context, tx db.Tx, r *http.Request, action, id string, details map[string]any) error {
	p, sc := httpx.Principal(r), httpx.Scope(r)
	e := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(),
		Action: action, ObjectType: "file", ObjectID: id, RequestID: httpx.RequestID(ctx), Details: details}
	if a := httpx.ClientIP(r); a.IsValid() {
		e.IP = a.String()
	}
	_, err := audit.Write(ctx, tx, e)
	return err
}

// scan runs the Scan hook on an upload (ASVS V12.4.2). Nothing is stored unless it passes.
func (s *Service) scan(r *http.Request, purpose, contentType string, form *uploadForm) error {
	if s.Scan == nil {
		return nil
	}
	err := s.Scan(r.Context(), purpose, contentType, form.data)
	if err == nil {
		return nil
	}
	log := httpx.Logger(r.Context())
	var rej *RejectedError
	if !errors.As(err, &rej) {
		log.Error("upload refused: it could not be scanned", "purpose", purpose, "size", len(form.data), "error", err)
		return apierr.New("service_unavailable", "the file could not be scanned; try again later").Wrap(err)
	}
	log.Warn("upload refused by the scanner", "purpose", purpose, "signature", rej.Signature)
	sum := sha256.Sum256(form.data)
	// The client may already be gone; the event is written anyway.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	if err := s.DB.Tenant(ctx, httpx.Scope(r), func(tx db.Tx) error {
		return auditFile(ctx, tx, r, "file.rejected", "", map[string]any{"purpose": APIPurpose(purpose), "size": len(form.data),
			"sha256": hex.EncodeToString(sum[:]), "filename": sanitizeFilename(form.filename), "malware": rej.Signature})
	}); err != nil {
		log.Error("audit write failed", "action", "file.rejected", "error", err)
	}
	return apierr.Invalid("file", "the file was refused by the malware scanner")
}

// evidenceTypes are the dispute evidence formats payment providers accept.
var evidenceTypes = map[string]bool{"application/pdf": true, "image/png": true, "image/jpeg": true}

// contentTypeFor checks an upload's bytes against its purpose and returns the type to store.
// The type is decided by the contents (http.DetectContentType), never by the declared type or
// the file name: dispute evidence is forwarded to payment providers and must be a PDF or an
// image, and reconciliation reports are parsed as CSV text.
func contentTypeFor(purpose string, data []byte) (string, error) {
	sniffed, _, err := mime.ParseMediaType(http.DetectContentType(data))
	if err != nil {
		sniffed = "application/octet-stream"
	}
	if purpose == PurposeDisputeEvidence {
		if !evidenceTypes[sniffed] {
			return "", apierr.Invalid("file", "dispute evidence must be a PDF, PNG or JPEG file")
		}
		return sniffed, nil
	}
	if sniffed != "text/plain" {
		return "", apierr.Invalid("file", "reconciliation reports must be CSV text")
	}
	return "text/csv", nil
}

// checkQuota refuses an upload that would take the environment's stored uploads (unexpired,
// exports excluded) past QuotaFiles or QuotaBytes. Concurrent uploads may overshoot by the
// files in flight; the quota bounds abuse of shared storage, it is not an accounting limit.
func (s *Service) checkQuota(ctx context.Context, sc db.Scope, size int64) error {
	maxFiles, maxBytes := s.QuotaFiles, s.QuotaBytes
	if maxFiles <= 0 {
		maxFiles = DefaultQuotaFiles
	}
	if maxBytes <= 0 {
		maxBytes = DefaultQuotaBytes
	}
	var n, total int64
	if err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*), coalesce(sum(size_bytes),0)::bigint FROM files
			WHERE tenant_id=$1 AND environment=$2 AND purpose <> 'export' AND (expires_at IS NULL OR expires_at > now())`,
			sc.TenantID, sc.Environment).Scan(&n, &total)
	}); err != nil {
		return err
	}
	if n+1 > maxFiles || total+size > maxBytes {
		return apierr.New("payload_too_large", "the file storage quota of this environment (%d files, %d bytes) is used up", maxFiles, maxBytes)
	}
	return nil
}

// parseForm reads the multipart fields file and purpose. Any other field is rejected like an
// unknown JSON field (04 §4.1).
func parseForm(body []byte, boundary string, maxFile int64) (*uploadForm, error) {
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	f := &uploadForm{}
	seenPurpose := false
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, apierr.New("invalid_request", "malformed multipart body")
		}
		name := part.FormName()
		switch name {
		case "file":
			if f.hasFile {
				return nil, apierr.Invalid("file", "only one file may be uploaded per request")
			}
			b, err := io.ReadAll(io.LimitReader(part, maxFile+1))
			if err != nil {
				return nil, apierr.New("invalid_request", "malformed multipart body")
			}
			if int64(len(b)) > maxFile {
				return nil, apierr.New("payload_too_large", "files are limited to %d bytes", maxFile)
			}
			f.hasFile, f.data, f.filename, f.contentType = true, b, part.FileName(), part.Header.Get("Content-Type")
		case "purpose":
			if seenPurpose {
				return nil, apierr.Invalid("purpose", "purpose was sent twice")
			}
			b, err := io.ReadAll(io.LimitReader(part, 65))
			if err != nil || len(b) > 64 {
				return nil, apierr.Invalid("purpose", "purpose must be reconciliation_report or dispute_evidence")
			}
			seenPurpose, f.purpose = true, strings.TrimSpace(string(b))
		default:
			_ = part.Close()
			return nil, apierr.Param("unknown_field", name, "unknown field %q", name)
		}
		_ = part.Close()
	}
	return f, nil
}

// sanitizeFilename keeps the base name, drops control characters and bounds the length; the
// name is informational only (never used as a path).
func sanitizeFilename(name string) string {
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == "/" {
		return "upload"
	}
	for len(name) > 255 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name
}
