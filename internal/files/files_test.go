package files

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

func TestSanitizeFilename(t *testing.T) {
	cases := map[string]string{
		"report.csv":               "report.csv",
		"../../etc/passwd":         "passwd",
		`C:\Users\me\settle.csv`:   "settle.csv",
		"a\x00b\nc.csv":            "abc.csv",
		"":                         "upload",
		"   ":                      "upload",
		"/":                        "upload",
		strings.Repeat("é", 200):   strings.Repeat("é", 127),
		"  spaced name.csv  ":      "spaced name.csv",
		"dir/sub/évidence (1).pdf": "évidence (1).pdf",
	}
	for in, want := range cases {
		if got := sanitizeFilename(in); got != want {
			t.Errorf("sanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func multipartBody(t *testing.T, fields map[string]string, filename string, data []byte) (string, []byte) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if data != nil {
		fw, err := w.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(data)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return w.Boundary(), b.Bytes()
}

func apiCode(err error) string {
	if e, ok := apierr.As(err); ok {
		return e.Code
	}
	return ""
}

func TestParseForm(t *testing.T) {
	bd, body := multipartBody(t, map[string]string{"purpose": " reconciliation_report "}, "a.csv", []byte("x,y\n"))
	f, err := parseForm(body, bd, 100)
	if err != nil {
		t.Fatal(err)
	}
	if f.purpose != "reconciliation_report" || !f.hasFile || string(f.data) != "x,y\n" || f.filename != "a.csv" {
		t.Fatalf("unexpected form %+v", f)
	}

	bd, body = multipartBody(t, map[string]string{"purpose": "dispute_evidence", "extra": "1"}, "a.pdf", []byte("%PDF"))
	if _, err := parseForm(body, bd, 100); apiCode(err) != "unknown_field" {
		t.Fatalf("unknown field: got %v", err)
	}

	bd, body = multipartBody(t, map[string]string{"purpose": "dispute_evidence"}, "a.pdf", bytes.Repeat([]byte("a"), 101))
	if _, err := parseForm(body, bd, 100); apiCode(err) != "payload_too_large" {
		t.Fatalf("too large: got %v", err)
	}

	// A body without the boundary yields no fields; the handler then reports purpose missing.
	if f, err := parseForm([]byte("garbage"), "bnd", 100); err != nil || f.hasFile || f.purpose != "" {
		t.Fatalf("garbage: got %+v %v", f, err)
	}
	if _, err := parseForm([]byte("--bnd\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\nabc"), "bnd", 100); apiCode(err) != "invalid_request" {
		t.Fatalf("truncated: got %v", err)
	}
}

func TestParsePurpose(t *testing.T) {
	for in, want := range map[string]string{"reconciliation": PurposeReconciliation, "reconciliation_report": PurposeReconciliation,
		"dispute_evidence": PurposeDisputeEvidence} {
		if got, ok := ParsePurpose(in); !ok || got != want {
			t.Errorf("ParsePurpose(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "export", "identity_document"} {
		if _, ok := ParsePurpose(in); ok {
			t.Errorf("ParsePurpose(%q) accepted", in)
		}
	}
	if APIPurpose(PurposeReconciliation) != "reconciliation_report" {
		t.Fatal("reconciliation must render as reconciliation_report")
	}
}

type env struct {
	ctx context.Context
	d   *db.DB
	s   *Service
	sc  db.Scope
}

func newEnv(t *testing.T) *env {
	t.Helper()
	d := testdb.New(t)
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	return &env{ctx: context.Background(), d: d, s: New(d, vault.New(d, kek)),
		sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_files"), Environment: "test"}}
}

func randBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPutOpenDedupe(t *testing.T) {
	e := newEnv(t)
	data := randBytes(t, ChunkSize*2+123) // three chunks
	f, created, err := e.s.Put(e.ctx, e.sc, PutParams{Purpose: PurposeReconciliation, Filename: "s.csv", ContentType: "text/csv"}, data)
	if err != nil || !created {
		t.Fatalf("put: %v created=%v", err, created)
	}
	sum := sha256.Sum256(data)
	if f.Size != int64(len(data)) || !bytes.Equal(f.SHA256, sum[:]) {
		t.Fatalf("metadata %+v", f)
	}
	got, _, err := e.s.ReadAll(e.ctx, e.sc, f.ID, 1<<30)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read back: err=%v equal=%v", err, bytes.Equal(got, data))
	}
	// Same contents and purpose: the existing file is returned.
	f2, created, err := e.s.Put(e.ctx, e.sc, PutParams{Purpose: PurposeReconciliation, Filename: "again.csv"}, data)
	if err != nil || created || f2.ID != f.ID {
		t.Fatalf("dedupe: %v created=%v id=%s want %s", err, created, f2.ID, f.ID)
	}
	// Another purpose is a separate file.
	f3, created, err := e.s.Put(e.ctx, e.sc, PutParams{Purpose: PurposeDisputeEvidence, Filename: "e.bin"}, data)
	if err != nil || !created || f3.ID == f.ID {
		t.Fatalf("other purpose: %v created=%v", err, created)
	}
	// Plaintext never reaches the database.
	var stored []byte
	if err := e.d.System(e.ctx, func(tx db.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT data FROM file_chunks WHERE file_id=$1 AND seq=0`, f.ID).Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, data[:64]) {
		t.Fatal("chunk stored in clear")
	}
	// Another tenant cannot see the file.
	other := db.Scope{TenantID: testdb.SeedTenant(t, e.d, "ten_other"), Environment: "test"}
	if _, err := e.s.Get(e.ctx, other, f.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-tenant get: %v", err)
	}
	// Tampering is detected.
	if err := e.d.System(e.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(e.ctx, `UPDATE files SET sha256 = $2 WHERE id = $1`, f3.ID, make([]byte, 32))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.ReadAll(e.ctx, e.sc, f3.ID, 1<<30); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("tampered: %v", err)
	}
}

func TestWriterAndPurge(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	exp := now.Add(time.Hour)
	w := e.s.NewWriter(e.ctx, e.sc, PutParams{Purpose: PurposeExport, Filename: "x.csv", ContentType: "text/csv", ExpiresAt: &exp})
	var want bytes.Buffer
	for range 3000 {
		line := []byte("0123456789abcdefghijklmnopqrstuvwxyz0123456789abcdefghijklmnopqrstuvwxyz,0123456789abcdefghijklmnopqrstuvwxyz\n")
		want.Write(line)
		if _, err := w.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	f, err := w.Commit()
	if err != nil {
		t.Fatal(err)
	}
	_, rc, err := e.s.Open(e.ctx, e.sc, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("writer round trip: err=%v len=%d want %d", err, len(got), want.Len())
	}

	// An aborted writer leaves nothing behind; an abandoned one leaves orphan chunks.
	w2 := e.s.NewWriter(e.ctx, e.sc, PutParams{Purpose: PurposeExport, Filename: "y.csv"})
	_, _ = w2.Write(randBytes(t, ChunkSize+1))
	w2.Abort()
	w3 := e.s.NewWriter(e.ctx, e.sc, PutParams{Purpose: PurposeExport, Filename: "z.csv"})
	_, _ = w3.Write(randBytes(t, ChunkSize*2+1))
	n, err := PurgeOrphanChunks(e.ctx, e.d, time.Now().Add(time.Minute), 100)
	if err != nil || n != 2 {
		t.Fatalf("orphan chunks purged = %d, %v; want 2", n, err)
	}

	// Expired files disappear from reads at once and are purged by retention.
	if n, err := PurgeExpired(e.ctx, e.d, now, 10); err != nil || n != 0 {
		t.Fatalf("premature purge %d %v", n, err)
	}
	e.s.Now = func() time.Time { return now.Add(2 * time.Hour) }
	if _, err := e.s.Get(e.ctx, e.sc, f.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired get: %v", err)
	}
	if n, err := PurgeExpired(e.ctx, e.d, now.Add(2*time.Hour), 10); err != nil || n != 1 {
		t.Fatalf("purge expired %d %v", n, err)
	}
	var chunks int
	if err := e.d.System(e.ctx, func(tx db.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT count(*) FROM file_chunks`).Scan(&chunks)
	}); err != nil || chunks != 0 {
		t.Fatalf("chunks left %d %v", chunks, err)
	}
}

func TestUploadHandler(t *testing.T) {
	e := newEnv(t)
	mux := http.NewServeMux()
	e.s.Routes(mux)
	call := func(p *auth.Principal, ct string, body []byte) (*httptest.ResponseRecorder, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/files", bytes.NewReader(body))
		req.Header.Set("Content-Type", ct)
		req = req.WithContext(httpx.WithPrincipal(req.Context(), p))
		rec := httptest.NewRecorder()
		contract.Handler(t, mux).ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec, m
	}
	finance := &auth.Principal{Kind: auth.KindUser, TenantID: e.sc.TenantID, Environment: "test", UserID: "usr_fin", Role: "finance"}
	bd, body := multipartBody(t, map[string]string{"purpose": "reconciliation_report"}, "settle.csv", []byte("reference,amount\nA,1\n"))
	rec, m := call(finance, "multipart/form-data; boundary="+bd, body)
	if rec.Code != http.StatusCreated || m["object"] != "file" || m["purpose"] != "reconciliation_report" || m["filename"] != "settle.csv" {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	if m["expires_at"] == nil {
		t.Fatal("reconciliation files carry an expiry")
	}
	var audits int
	if err := e.d.System(e.ctx, func(tx db.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT count(*) FROM audit_events WHERE action='file.uploaded' AND object_id=$1`, m["id"]).Scan(&audits)
	}); err != nil || audits != 1 {
		t.Fatalf("audit rows %d %v", audits, err)
	}

	if rec, _ := call(finance, "application/json", []byte(`{}`)); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("json body: %d", rec.Code)
	}
	bd, body = multipartBody(t, map[string]string{"purpose": "identity"}, "a.csv", []byte("x"))
	if rec, _ := call(finance, "multipart/form-data; boundary="+bd, body); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad purpose: %d", rec.Code)
	}
	bd, body = multipartBody(t, map[string]string{"purpose": "reconciliation_report"}, "a.csv", bytes.Repeat([]byte("x"), int(DefaultMaxUpload)+1))
	if rec, _ := call(finance, "multipart/form-data; boundary="+bd, body); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too large: %d %s", rec.Code, rec.Body)
	}
	// The stored type comes from the bytes, and each purpose accepts only its formats (B-7):
	// evidence is forwarded to providers, reports are parsed as CSV.
	pdf := []byte("%PDF-1.4\n1 0 obj<<>>endobj\n")
	bd, body = multipartBody(t, map[string]string{"purpose": "dispute_evidence"}, "receipt.html", pdf)
	if rec, m := call(finance, "multipart/form-data; boundary="+bd, body); rec.Code != http.StatusCreated || m["content_type"] != "application/pdf" {
		t.Fatalf("pdf evidence: %d %s", rec.Code, rec.Body)
	}
	for name, data := range map[string][]byte{
		"html":  []byte("<html><script>alert(1)</script></html>"),
		"text":  []byte("plain words"),
		"zip":   []byte("PK\x03\x04 archive"),
		"empty": {0, 0, 0, 1},
	} {
		bd, body = multipartBody(t, map[string]string{"purpose": "dispute_evidence"}, "e.pdf", data)
		if rec, _ := call(finance, "multipart/form-data; boundary="+bd, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s evidence: %d %s", name, rec.Code, rec.Body)
		}
	}
	bd, body = multipartBody(t, map[string]string{"purpose": "reconciliation_report"}, "r.csv", []byte("\x89PNG\r\n\x1a\n...."))
	if rec, _ := call(finance, "multipart/form-data; boundary="+bd, body); rec.Code != http.StatusBadRequest {
		t.Fatalf("binary report: %d %s", rec.Code, rec.Body)
	}
	// The scan hook can refuse a file.
	e.s.Scan = func(_ context.Context, purpose, ct string, data []byte) error {
		if bytes.Contains(data, []byte("EICAR")) {
			return &RejectedError{Signature: "test"}
		}
		return nil
	}
	bd, body = multipartBody(t, map[string]string{"purpose": "reconciliation_report"}, "r.csv", []byte("reference,EICAR\n"))
	if rec, _ := call(finance, "multipart/form-data; boundary="+bd, body); rec.Code != http.StatusBadRequest {
		t.Fatalf("scanner: %d %s", rec.Code, rec.Body)
	}
	e.s.Scan = nil
	// The per-environment quota: two files are stored so far.
	e.s.QuotaFiles = 3
	bd, body = multipartBody(t, map[string]string{"purpose": "reconciliation_report"}, "r2.csv", []byte("reference,amount\nB,2\n"))
	if rec, _ := call(finance, "multipart/form-data; boundary="+bd, body); rec.Code != http.StatusCreated {
		t.Fatalf("within quota: %d %s", rec.Code, rec.Body)
	}
	bd, body = multipartBody(t, map[string]string{"purpose": "reconciliation_report"}, "r3.csv", []byte("reference,amount\nC,3\n"))
	if rec, _ := call(finance, "multipart/form-data; boundary="+bd, body); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over quota: %d %s", rec.Code, rec.Body)
	}
	e.s.QuotaFiles = 0

	// A developer holds neither reconciliation:write nor disputes:write.
	dev := &auth.Principal{Kind: auth.KindUser, TenantID: e.sc.TenantID, Environment: "test", UserID: "usr_dev", Role: "developer"}
	bd, body = multipartBody(t, map[string]string{"purpose": "reconciliation_report"}, "a.csv", []byte("x"))
	if rec, _ := call(dev, "multipart/form-data; boundary="+bd, body); rec.Code != http.StatusForbidden {
		t.Fatalf("developer: %d %s", rec.Code, rec.Body)
	}
}
