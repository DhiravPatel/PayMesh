package files

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

const malwareMarker = "PAYMESH-FAKE-MALWARE"

// fakeClamd speaks the clamd protocol: it answers PING, and INSTREAM with FOUND for a stream
// that contains malwareMarker. Streams over maxStream are refused before they end, like
// StreamMaxLength does. A non-empty reply replaces every INSTREAM answer.
func fakeClamd(t *testing.T, network, addr string, maxStream int, reply string) string {
	t.Helper()
	ln, err := net.Listen(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				cmd, err := r.ReadString(0)
				if err != nil {
					return
				}
				switch cmd {
				case "zPING\x00":
					_, _ = io.WriteString(c, "PONG\x00")
					return
				case "zINSTREAM\x00":
				default:
					_, _ = io.WriteString(c, "UNKNOWN COMMAND\x00")
					return
				}
				var got bytes.Buffer
				for {
					var n uint32
					if err := binary.Read(r, binary.BigEndian, &n); err != nil {
						return
					}
					if n == 0 {
						break
					}
					if got.Len()+int(n) > maxStream {
						_, _ = io.WriteString(c, "INSTREAM size limit exceeded. ERROR\x00")
						_, _ = io.Copy(io.Discard, io.LimitReader(r, 1<<20)) // let the answer arrive before the reset
						return
					}
					if _, err := io.CopyN(&got, r, int64(n)); err != nil {
						return
					}
				}
				switch {
				case reply != "":
					_, _ = io.WriteString(c, reply)
				case bytes.Contains(got.Bytes(), []byte(malwareMarker)):
					_, _ = io.WriteString(c, "stream: Test.Fake-Malware FOUND\x00")
				default:
					_, _ = io.WriteString(c, "stream: OK\x00")
				}
			}()
		}
	}()
	return ln.Addr().String()
}

func TestClamAVScan(t *testing.T) {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "clam") // t.TempDir is too long for a socket path on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "clamd.sock")
	fakeClamd(t, "unix", sock, 25<<20, "")
	for _, addr := range []string{fakeClamd(t, "tcp", "127.0.0.1:0", 25<<20, ""), "unix:" + sock} {
		c := &ClamAV{Addr: addr}
		if err := c.Ping(ctx); err != nil {
			t.Fatalf("%s: ping: %v", addr, err)
		}
		// The marker sits across two chunks.
		big := bytes.Repeat([]byte("a"), 3*clamChunk)
		if err := c.Scan(ctx, "", "", big); err != nil {
			t.Fatalf("%s: clean file: %v", addr, err)
		}
		copy(big[clamChunk-5:], malwareMarker)
		var rej *RejectedError
		if err := c.Scan(ctx, "", "", big); !errors.As(err, &rej) || rej.Signature != "Test.Fake-Malware" {
			t.Fatalf("%s: infected file: %v", addr, err)
		}
	}
}

// Anything but a clean answer is an error, and only FOUND is a rejection.
func TestClamAVFailsClosed(t *testing.T) {
	ctx := context.Background()
	check := func(name string, c *ClamAV, data []byte) error {
		t.Helper()
		err := c.Scan(ctx, "", "", data)
		var rej *RejectedError
		if err == nil || errors.As(err, &rej) {
			t.Fatalf("%s: got %v, want a scan failure", name, err)
		}
		return err
	}
	for name, reply := range map[string]string{
		"error":     "Can't allocate memory ERROR\x00",
		"garbage":   "hello\x00",
		"empty":     "\x00",
		"truncated": "stream: OK",
		"endless":   strings.Repeat("x", 2*clamMaxReply),
	} {
		check(name, &ClamAV{Addr: fakeClamd(t, "tcp", "127.0.0.1:0", 25<<20, reply)}, []byte("x"))
	}
	if err := check("stream limit", &ClamAV{Addr: fakeClamd(t, "tcp", "127.0.0.1:0", clamChunk, "")}, make([]byte, 4*clamChunk)); !errors.Is(err, ErrScanTooLarge) {
		t.Fatalf("stream limit: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0") // accepts in the backlog, never answers
	if err != nil {
		t.Fatal(err)
	}
	check("silent daemon", &ClamAV{Addr: ln.Addr().String(), Timeout: 100 * time.Millisecond}, []byte("x"))
	cctx, cancel := context.WithCancel(ctx)
	time.AfterFunc(50*time.Millisecond, cancel)
	if err := (&ClamAV{Addr: ln.Addr().String()}).Scan(cctx, "", "", []byte("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller: %v", err)
	}
	_ = ln.Close()
	check("nothing listening", &ClamAV{Addr: ln.Addr().String()}, []byte("x"))
}

// An infected upload is a 400 and audited; when clamd is down uploads are a 503. Neither is
// stored, and the event holds no file contents.
func TestUploadScannedByClamAV(t *testing.T) {
	e := newEnv(t)
	mux := http.NewServeMux()
	e.s.Routes(mux)
	p := &auth.Principal{Kind: auth.KindUser, TenantID: e.sc.TenantID, Environment: "test", UserID: "usr_fin", Role: "finance"}
	upload := func(purpose string, data []byte) (int, string) {
		t.Helper()
		bd, body := multipartBody(t, map[string]string{"purpose": purpose}, "f.bin", data)
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/files", bytes.NewReader(body))
		req.Header.Set("Content-Type", "multipart/form-data; boundary="+bd)
		req = req.WithContext(httpx.WithPrincipal(req.Context(), p))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	count := func(q string) (n int) {
		t.Helper()
		if err := e.d.System(e.ctx, func(tx db.Tx) error { return tx.QueryRow(e.ctx, q).Scan(&n) }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	e.s.Scan = (&ClamAV{Addr: fakeClamd(t, "tcp", "127.0.0.1:0", 25<<20, "")}).Scan
	for purpose, data := range map[string]string{
		"reconciliation_report": "reference," + malwareMarker + "\n",
		"dispute_evidence":      "%PDF-1.4\n" + malwareMarker,
	} {
		if code, body := upload(purpose, []byte(data)); code != 400 || !strings.Contains(body, `"param":"file"`) || !strings.Contains(body, "invalid_request") {
			t.Fatalf("infected %s: %d %s", purpose, code, body)
		}
	}
	if n := count(`SELECT count(*) FROM audit_events WHERE action='file.rejected' AND actor_id='usr_fin' AND details->>'malware'='Test.Fake-Malware'
		AND details->>'sha256' <> '' AND details::text NOT LIKE '%` + malwareMarker + `%'`); n != 2 {
		t.Fatalf("file.rejected events: %d, want 2", n)
	}
	e.s.Scan = (&ClamAV{Addr: "127.0.0.1:1"}).Scan
	code, body := upload("reconciliation_report", []byte("reference,amount\nA,1\n"))
	var out struct {
		Error struct{ Code string } `json:"error"`
	}
	if _ = json.Unmarshal([]byte(body), &out); code != 503 || out.Error.Code != "service_unavailable" {
		t.Fatalf("scanner down: %d %s", code, body)
	}
	if n := count(`SELECT (SELECT count(*) FROM files) + (SELECT count(*) FROM file_chunks)`); n != 0 {
		t.Fatalf("%d rows of refused files stored", n)
	}
	e.s.Scan = (&ClamAV{Addr: fakeClamd(t, "tcp", "127.0.0.1:0", 25<<20, "")}).Scan
	if code, body := upload("reconciliation_report", []byte("reference,amount\nA,1\n")); code != 201 {
		t.Fatalf("clean upload: %d %s", code, body)
	}
}
