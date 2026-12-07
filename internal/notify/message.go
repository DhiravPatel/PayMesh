package notify

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"time"
	"unicode"
)

// Message is one plain-text e-mail to one recipient.
type Message struct {
	To      string // a single address (no display name needed)
	Subject string
	Text    string // body, lines separated by \n
	// Kind names the template for logs (invitation, password_reset, security_notice,
	// webhook_endpoint_disabled, payment_link). It is not sent.
	Kind string
}

// Limits keep a message well inside what every relay accepts (RFC 5322 §2.1.1: 998 octets per
// line; most relays refuse messages of tens of megabytes, ours are a few KB).
const (
	maxSubject = 200
	maxBody    = 64 << 10
)

// ErrRecipient refuses a To address that is not one plain e-mail address.
var ErrRecipient = errors.New("notify: invalid recipient address")

// recipient validates and normalises the To address. Only a bare address is kept: no display
// name, no group syntax, no CR/LF (header injection).
func recipient(to string) (string, error) {
	if strings.ContainsAny(to, "\r\n") || len(to) > 254 {
		return "", ErrRecipient
	}
	a, err := mail.ParseAddress(to)
	if err != nil || !strings.Contains(a.Address, "@") {
		return "", ErrRecipient
	}
	return a.Address, nil
}

// cleanLine removes control characters (CR/LF included) so text from tenants or users can
// never start a new header line or fake a part of the message.
func cleanLine(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > limit {
		s = string(r[:limit-1]) + "…"
	}
	return s
}

// build renders m as an RFC 5322 message from `from`. The body is 7bit when it is ASCII with
// short lines (links stay verbatim), otherwise quoted-printable. now and msgID are parameters
// for tests.
func build(from string, m Message, now time.Time, msgID string) ([]byte, error) {
	to, err := recipient(m.To)
	if err != nil {
		return nil, err
	}
	if len(m.Text) > maxBody {
		return nil, fmt.Errorf("notify: body of %d bytes exceeds %d", len(m.Text), maxBody)
	}
	subject := cleanLine(m.Subject, maxSubject)
	body := strings.ReplaceAll(strings.ReplaceAll(m.Text, "\r\n", "\n"), "\r", "\n")
	var b bytes.Buffer
	h := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	h("From", from)
	h("To", to)
	h("Subject", mime.QEncoding.Encode("utf-8", subject))
	h("Date", now.UTC().Format(time.RFC1123Z))
	h("Message-ID", "<"+msgID+">")
	h("MIME-Version", "1.0")
	h("Content-Type", "text/plain; charset=utf-8")
	// RFC 3834: automatic messages; asks auto-responders not to answer.
	h("Auto-Submitted", "auto-generated")
	h("X-Auto-Response-Suppress", "All")
	if sevenBit(body) {
		h("Content-Transfer-Encoding", "7bit")
		b.WriteString("\r\n")
		for _, line := range strings.Split(body, "\n") {
			b.WriteString(line + "\r\n")
		}
		return b.Bytes(), nil
	}
	h("Content-Transfer-Encoding", "quoted-printable")
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&b)
	if _, err := qp.Write([]byte(strings.ReplaceAll(body, "\n", "\r\n"))); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	b.WriteString("\r\n")
	return b.Bytes(), nil
}

func sevenBit(s string) bool {
	for _, line := range strings.Split(s, "\n") {
		if len(line) > 900 {
			return false
		}
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 0x80 || (c < 0x20 && c != '\n' && c != '\t') {
			return false
		}
	}
	return true
}

// messageID returns a unique Message-ID in the sender's domain.
func messageID(from string, now time.Time) string {
	domain := "paymesh.invalid"
	if a, err := mail.ParseAddress(from); err == nil {
		if _, d, ok := strings.Cut(a.Address, "@"); ok && d != "" {
			domain = d
		}
	}
	r := make([]byte, 12)
	_, _ = rand.Read(r)
	return fmt.Sprintf("%d.%s@%s", now.UnixNano(), hex.EncodeToString(r), domain)
}

// envelopeFrom is the bare address of the From header (the SMTP MAIL FROM).
func envelopeFrom(from string) string {
	if a, err := mail.ParseAddress(from); err == nil {
		return a.Address
	}
	return from
}
