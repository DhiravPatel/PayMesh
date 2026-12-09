package notify

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Transport delivers one rendered message. Errors wrapping ErrPermanent are not retried.
type Transport interface {
	Send(ctx context.Context, envelopeFrom, to string, msg []byte) error
}

// ErrPermanent marks a refusal that retrying cannot fix (an SMTP 5xx reply).
var ErrPermanent = errors.New("notify: permanent delivery failure")

// SMTP delivers through a relay with the standard library client.
//
// TLS is "starttls" (the session must be upgraded with STARTTLS before anything else is sent;
// a relay that does not offer it is refused, so a downgrade cannot strip TLS), "implicit" (TLS
// from the first byte, usually port 465) or "none" (a relay on localhost only; config refuses
// other hosts). Certificates are verified against the system roots with TLS 1.2 or later.
// PLAIN authentication is used when a username is set; net/smtp refuses to send it without TLS
// except to localhost.
type SMTP struct {
	Addr     string // host:port
	Username string
	Password string
	TLS      string // starttls | implicit | none
	// HelloName is sent in EHLO (default "localhost", which relays accept from authenticated
	// clients; set it to the machine's name if the relay checks).
	HelloName string
	Timeout   time.Duration // whole conversation; default 30 s
	// TLSConfig overrides the TLS settings (tests use it to trust their own certificate).
	TLSConfig *tls.Config
}

func (s *SMTP) tlsConfig(host string) *tls.Config {
	if s.TLSConfig != nil {
		c := s.TLSConfig.Clone()
		if c.ServerName == "" {
			c.ServerName = host
		}
		return c
	}
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
}

// Send delivers msg to one recipient.
func (s *SMTP) Send(ctx context.Context, from, to string, msg []byte) (err error) {
	host, _, err := net.SplitHostPort(s.Addr)
	if err != nil {
		return fmt.Errorf("notify: smtp address %q: %w", s.Addr, err)
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	dialer := &net.Dialer{Deadline: deadline}
	var conn net.Conn
	if s.TLS == "implicit" {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: s.tlsConfig(host)}).DialContext(ctx, "tcp", s.Addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", s.Addr)
	}
	if err != nil {
		return fmt.Errorf("notify: connect to %s: %w", s.Addr, err)
	}
	_ = conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return classify("greeting", err)
	}
	defer func() { _ = c.Close() }()
	helo := s.HelloName
	if helo == "" {
		helo = "localhost"
	}
	if err := c.Hello(helo); err != nil {
		return classify("EHLO", err)
	}
	if s.TLS == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fmt.Errorf("notify: the relay %s does not offer STARTTLS (PAYMESH_SMTP_TLS=starttls requires it)", s.Addr)
		}
		if err := c.StartTLS(s.tlsConfig(host)); err != nil {
			return fmt.Errorf("notify: STARTTLS with %s: %w", s.Addr, err)
		}
	}
	if s.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, host)); err != nil {
			return classify("AUTH", err)
		}
	}
	if err := c.Mail(from); err != nil {
		return classify("MAIL FROM", err)
	}
	if err := c.Rcpt(to); err != nil {
		return classify("RCPT TO", err)
	}
	w, err := c.Data()
	if err != nil {
		return classify("DATA", err)
	}
	if _, err := w.Write(msg); err != nil {
		_ = w.Close()
		return classify("DATA", err)
	}
	if err := w.Close(); err != nil {
		return classify("end of DATA", err)
	}
	if err := c.Quit(); err != nil {
		// The message was accepted at the end of DATA; a failed QUIT does not undo that.
		return nil
	}
	return nil
}

// classify marks 5xx replies about the recipient or the message as permanent. Earlier ones are about
// the relay's settings (a wrong password, say), which the operator can fix: the mail is kept.
func classify(step string, err error) error {
	var te *textproto.Error
	if errors.As(err, &te) && te.Code >= 500 && te.Code < 600 && (step == "RCPT TO" || strings.HasSuffix(step, "DATA")) {
		return fmt.Errorf("%w: %s refused: %d %s", ErrPermanent, step, te.Code, te.Msg)
	}
	return fmt.Errorf("notify: %s: %w", step, err)
}

// Dir writes each message to Dir as <unix-nanoseconds>-<8 hex>.eml (development: read the
// messages, reset links included, from disk). Files are written atomically (temporary name,
// then rename) with mode 0600.
type Dir struct{ Path string }

// Send writes the message.
func (d Dir) Send(_ context.Context, _, _ string, msg []byte) error {
	if err := os.MkdirAll(d.Path, 0o700); err != nil {
		return err
	}
	r := make([]byte, 4)
	_, _ = rand.Read(r)
	name := strconv.FormatInt(time.Now().UnixNano(), 10) + "-" + hex.EncodeToString(r) + ".eml"
	tmp := filepath.Join(d.Path, "."+name+".tmp")
	if err := os.WriteFile(tmp, msg, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(d.Path, name))
}
