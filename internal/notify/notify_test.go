package notify

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

func TestBuildMessage(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	link := "https://pay.example.com/dashboard/reset-password#token=" + strings.Repeat("A", 43)
	b, err := build("PayMesh <no-reply@example.com>", Message{To: "user@example.com", Subject: "Reset\r\nBcc: victim@example.com",
		Text: "Hello,\n\nChoose a new password:\n" + link + "\n"}, now, "1.ab@example.com")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	head, body, ok := strings.Cut(s, "\r\n\r\n")
	if !ok {
		t.Fatal("no header/body separator")
	}
	for _, want := range []string{"From: PayMesh <no-reply@example.com>", "To: user@example.com", "Subject: Reset Bcc: victim@example.com",
		"Date: Mon, 07 Dec 2026 10:00:00 +0000", "Message-ID: <1.ab@example.com>", "Content-Transfer-Encoding: 7bit",
		"Auto-Submitted: auto-generated", "Content-Type: text/plain; charset=utf-8"} {
		if !strings.Contains(head+"\r\n", want+"\r\n") {
			t.Errorf("header %q missing in\n%s", want, head)
		}
	}
	if strings.Contains(head, "\r\nBcc:") {
		t.Fatal("subject injected a header")
	}
	if !strings.Contains(body, link+"\r\n") {
		t.Fatal("link not verbatim in a 7bit body")
	}
	// Non-ASCII: quoted-printable body and an encoded subject.
	b, err = build("no-reply@example.com", Message{To: "a@example.com", Subject: "Zahlung für Café", Text: "Café ☕\n"}, now, "x@y")
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, "Content-Transfer-Encoding: quoted-printable") || !strings.Contains(s, "Subject: =?utf-8?q?") ||
		!strings.Contains(s, "Caf=C3=A9") {
		t.Fatalf("non-ASCII message:\n%s", s)
	}
	// Recipient injection and malformed addresses are refused.
	for _, to := range []string{"a@example.com\r\nBcc: b@example.com", "not an address", "", "a@example.com, b@example.com"} {
		if _, err := build("x@example.com", Message{To: to, Subject: "s", Text: "t"}, now, "x@y"); err == nil {
			t.Errorf("recipient %q accepted", to)
		}
	}
	if _, err := build("x@example.com", Message{To: "a@example.com", Text: strings.Repeat("x", maxBody+1)}, now, "x@y"); err == nil {
		t.Fatal("oversized body accepted")
	}
}

// ---------------------------------------------------------------- fake SMTP relay

type relay struct {
	t         *testing.T
	ln        net.Listener
	tlsConf   *tls.Config
	starttls  bool // offer STARTTLS
	implicit  bool // TLS from the first byte
	rcptReply string
	mu        sync.Mutex
	got       []string // DATA bodies
	auth      []string // AUTH lines (decoded) and whether TLS was on
	from, to  []string
}

func newRelay(t *testing.T, starttls, implicit bool) (*relay, *x509.CertPool) {
	t.Helper()
	cert, pool := selfSigned(t)
	r := &relay{t: t, tlsConf: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, starttls: starttls,
		implicit: implicit, rcptReply: "250 OK"}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.ln = ln
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go r.serve(c)
		}
	}()
	return r, pool
}

func (r *relay) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	secure := false
	if r.implicit {
		tc := tls.Server(c, r.tlsConf)
		if tc.Handshake() != nil {
			return
		}
		c, secure = tc, true
	}
	tp := textproto.NewConn(c)
	_ = tp.PrintfLine("220 relay.test ESMTP")
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		cmd := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(cmd, "EHLO"):
			ext := []string{"250-relay.test", "250-8BITMIME"}
			if r.starttls && !secure {
				ext = append(ext, "250-STARTTLS")
			}
			ext = append(ext, "250 AUTH PLAIN")
			for _, e := range ext {
				_ = tp.PrintfLine("%s", e)
			}
		case cmd == "STARTTLS":
			_ = tp.PrintfLine("220 go ahead")
			tc := tls.Server(c, r.tlsConf)
			if tc.Handshake() != nil {
				return
			}
			c, secure = tc, true
			tp = textproto.NewConn(c)
		case strings.HasPrefix(cmd, "AUTH PLAIN"):
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(line[len("AUTH PLAIN"):]))
			r.mu.Lock()
			r.auth = append(r.auth, fmt.Sprintf("%s|tls=%v", bytes.ReplaceAll(raw, []byte{0}, []byte{'|'}), secure))
			r.mu.Unlock()
			_ = tp.PrintfLine("235 2.7.0 Authentication successful")
		case strings.HasPrefix(cmd, "MAIL FROM:"):
			r.mu.Lock()
			r.from = append(r.from, line[len("MAIL FROM:"):])
			r.mu.Unlock()
			_ = tp.PrintfLine("250 OK")
		case strings.HasPrefix(cmd, "RCPT TO:"):
			r.mu.Lock()
			r.to = append(r.to, line[len("RCPT TO:"):])
			r.mu.Unlock()
			_ = tp.PrintfLine("%s", r.rcptReply)
		case cmd == "DATA":
			_ = tp.PrintfLine("354 send it")
			body, err := tp.ReadDotBytes()
			if err != nil {
				return
			}
			r.mu.Lock()
			r.got = append(r.got, string(body))
			r.mu.Unlock()
			_ = tp.PrintfLine("250 queued")
		case cmd == "QUIT":
			_ = tp.PrintfLine("221 bye")
			return
		case cmd == "RSET" || cmd == "NOOP":
			_ = tp.PrintfLine("250 OK")
		default:
			_ = tp.PrintfLine("502 unknown")
		}
	}
}

func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

func TestSMTPStartTLSAuthAndDelivery(t *testing.T) {
	r, pool := newRelay(t, true, false)
	s := &SMTP{Addr: r.ln.Addr().String(), Username: "mailer", Password: "s3cret", TLS: "starttls",
		TLSConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	msg := []byte("From: x@example.com\r\nTo: a@example.com\r\nSubject: hi\r\n\r\n.leading dot\r\nbody\r\n")
	if err := s.Send(context.Background(), "x@example.com", "a@example.com", msg); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.auth) != 1 || r.auth[0] != "|mailer|s3cret|tls=true" {
		t.Fatalf("auth %v: credentials must be sent only after STARTTLS", r.auth)
	}
	if len(r.got) != 1 || !strings.Contains(r.got[0], "\n.leading dot\n") || r.to[0] != "<a@example.com>" || !strings.HasPrefix(r.from[0], "<x@example.com>") {
		t.Fatalf("delivered %q to %v from %v", r.got, r.to, r.from)
	}
}

// A relay that does not offer STARTTLS is refused before any credential or message is sent:
// a network attacker cannot downgrade the session by stripping the extension.
func TestSMTPRefusesMissingSTARTTLS(t *testing.T) {
	r, pool := newRelay(t, false, false)
	s := &SMTP{Addr: r.ln.Addr().String(), Username: "mailer", Password: "s3cret", TLS: "starttls",
		TLSConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	err := s.Send(context.Background(), "x@example.com", "a@example.com", []byte("x"))
	if err == nil || errors.Is(err, ErrPermanent) || !strings.Contains(err.Error(), "STARTTLS") { // a setting the operator can fix: retried
		t.Fatalf("err %v", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.auth) != 0 || len(r.got) != 0 {
		t.Fatal("credentials or message sent without TLS")
	}
}

func TestSMTPUntrustedCertificateRefused(t *testing.T) {
	r, _ := newRelay(t, true, false)
	s := &SMTP{Addr: r.ln.Addr().String(), TLS: "starttls"} // system roots: the test certificate is not trusted
	if err := s.Send(context.Background(), "x@example.com", "a@example.com", []byte("x")); err == nil || errors.Is(err, ErrPermanent) {
		t.Fatalf("err %v: an untrusted certificate must fail (and be retried)", err)
	}
}

func TestSMTPImplicitTLSAndReplyClasses(t *testing.T) {
	r, pool := newRelay(t, false, true)
	s := &SMTP{Addr: r.ln.Addr().String(), TLS: "implicit", TLSConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	if err := s.Send(context.Background(), "x@example.com", "a@example.com", []byte("Subject: x\r\n\r\nok\r\n")); err != nil {
		t.Fatal(err)
	}
	r.rcptReply = "550 5.1.1 no such user"
	if err := s.Send(context.Background(), "x@example.com", "b@example.com", []byte("x")); !errors.Is(err, ErrPermanent) {
		t.Fatalf("550: %v", err)
	}
	r.rcptReply = "451 4.3.0 try later"
	if err := s.Send(context.Background(), "x@example.com", "c@example.com", []byte("x")); err == nil || errors.Is(err, ErrPermanent) {
		t.Fatalf("451 must be retried: %v", err)
	}
}

func TestDirTransport(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mail")
	if err := (Dir{Path: dir}).Send(context.Background(), "x@example.com", "a@example.com", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 1 || !strings.HasSuffix(ents[0].Name(), ".eml") {
		t.Fatalf("%v %v", ents, err)
	}
	info, _ := ents[0].Info()
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
}

// ---------------------------------------------------------------- queue

type captured struct {
	mu   sync.Mutex
	msgs []string
	fail error
}

func (c *captured) Send(_ context.Context, _, _ string, msg []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fail != nil {
		return c.fail
	}
	c.msgs = append(c.msgs, string(msg))
	return nil
}

func TestQueuedMessagesAreSealedAndDelivered(t *testing.T) {
	d := testdb.New(t)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	tr := &captured{}
	m := &Mailer{From: "PayMesh <no-reply@example.com>", Transport: tr, Sealer: v, BaseURL: "https://pay.example.com"}
	ctx := context.Background()
	link := m.Link("/dashboard/reset-password#token=secret-reset-token-1234567890")
	err = d.System(ctx, func(tx db.Tx) error {
		return m.PasswordReset(ctx, tx, PasswordReset{To: "user@example.com", Link: link, ExpiresAt: time.Now().Add(30 * time.Minute), IP: "203.0.113.9"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var j jobs.Job
	err = d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT id, kind, payload, attempts, max_attempts FROM jobs WHERE kind = $1`, JobKind).
			Scan(&j.ID, &j.Kind, &j.Payload, &j.Attempts, &j.MaxAttempts)
	})
	if err != nil {
		t.Fatal(err)
	}
	// The stored job reveals neither the recipient nor the reset link.
	if p := string(j.Payload); strings.Contains(p, "user@example.com") || strings.Contains(p, "secret-reset-token") || !strings.Contains(p, `"password_reset"`) {
		t.Fatalf("payload not sealed: %s", p)
	}
	if err := m.deliver(ctx, &j); err != nil {
		t.Fatal(err)
	}
	if len(tr.msgs) != 1 || !strings.Contains(tr.msgs[0], "To: user@example.com") || !strings.Contains(tr.msgs[0], link+"\r\n") ||
		!strings.Contains(tr.msgs[0], "Subject: Reset your PayMesh password") {
		t.Fatalf("delivered %q", tr.msgs)
	}
	// A refusal is permanent; anything else is retried by the queue.
	tr.fail = fmt.Errorf("%w: RCPT TO refused: 550", ErrPermanent)
	var perm *jobs.Permanent
	if err := m.deliver(ctx, &j); !errors.As(err, &perm) {
		t.Fatalf("550 must be permanent: %v", err)
	}
	tr.fail = errors.New("connection refused")
	if err := m.deliver(ctx, &j); err == nil || errors.As(err, &perm) {
		t.Fatalf("transient: %v", err)
	}
	// A tampered payload does not open.
	var p jobPayload
	if err := json.Unmarshal(j.Payload, &p); err != nil {
		t.Fatal(err)
	}
	p.ID = strings.Repeat("0", 32)
	bad := j
	bad.Payload, _ = json.Marshal(p)
	tr.fail = nil
	if err := m.deliver(ctx, &bad); err == nil {
		t.Fatal("a message sealed for another id opened")
	}
	// Disabled: nothing is queued, and queued messages are dropped.
	var off *Mailer
	if err := d.System(ctx, func(tx db.Tx) error {
		return off.Security(ctx, tx, SecurityNotice{To: "user@example.com", Event: EventPasswordChanged, At: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	if err := (&Mailer{}).deliver(ctx, &j); err != nil {
		t.Fatal(err)
	}
	// An invalid recipient fails the caller, not a background job.
	err = d.System(ctx, func(tx db.Tx) error {
		return m.Security(ctx, tx, SecurityNotice{To: "x@example.com\r\nBcc: y@example.com", Event: EventPasswordChanged, At: time.Now()})
	})
	if err == nil {
		t.Fatal("invalid recipient queued")
	}
}

func TestTemplates(t *testing.T) {
	m := &Mailer{BaseURL: "https://pay.example.com/"}
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for _, ev := range []string{EventPasswordChanged, EventPasswordReset, EventTOTPEnabled, EventTOTPDisabled, EventSecurityKeyAdded, EventPasskeyAdded,
		EventSecurityKeyRemoved, EventRecoveryCodesGenerated, EventRecoveryCodeUsed, EventAccountLocked, EventNewDevice, EventMFAReset} {
		subject, text := SecurityNotice{Event: ev, Detail: "YubiKey\r\nBcc: x"}.sentence()
		if subject == "Security change" || text == "" || strings.ContainsAny(subject+text, "\r\n") {
			t.Errorf("%s: %q %q", ev, subject, text)
		}
	}
	if got := m.Link("/dashboard/forgot-password"); got != "https://pay.example.com/dashboard/forgot-password" {
		t.Fatal(got)
	}
	if s := stamp(now); s != "7 Dec 2026 10:00 UTC" {
		t.Fatal(s)
	}
}
