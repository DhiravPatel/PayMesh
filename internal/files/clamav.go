package files

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// RejectedError is returned by Service.Scan for a file that must not be stored. Every other
// error means that the file could not be checked: the upload is refused too, as temporary.
type RejectedError struct {
	// Signature names what the scanner found, e.g. Win.Test.EICAR_HDB-1.
	Signature string
}

func (e *RejectedError) Error() string { return "the scanner found " + e.Signature }

// ErrScanTooLarge is returned when clamd refuses a stream longer than its StreamMaxLength.
var ErrScanTooLarge = errors.New("clamd refused the file as too large: raise StreamMaxLength in clamd.conf above the upload limit")

const (
	clamDialTimeout = 5 * time.Second
	// clamScanTimeout bounds one scan, plus clamPerMiB for every MiB sent.
	clamScanTimeout = 30 * time.Second
	clamPerMiB      = 2 * time.Second
	clamChunk       = 64 << 10
	// clamMaxReply bounds an answer: a signature name, or the error text.
	clamMaxReply = 4 << 10
)

// ClamAV scans uploads with a clamd daemon (ASVS V12.4.2). clamd has no authentication or
// encryption: use a Unix socket or a private network.
type ClamAV struct {
	// Addr is host:port or unix:/path/to/socket.
	Addr string
	// Timeout bounds one scan (default clamScanTimeout, plus time for the size).
	Timeout time.Duration
}

// Scan implements Service.Scan. It returns nil only when clamd answered that the data is clean.
func (c *ClamAV) Scan(ctx context.Context, _, _ string, data []byte) error {
	reply, err := c.command(ctx, "INSTREAM", data)
	if err != nil {
		return err
	}
	// "stream: OK", "stream: <signature> FOUND" or "<text> ERROR".
	result := strings.TrimPrefix(reply, "stream: ")
	if result == "OK" {
		return nil
	}
	if sig, ok := strings.CutSuffix(result, " FOUND"); ok {
		return &RejectedError{Signature: printable(sig, 200)}
	}
	if strings.Contains(result, "size limit exceeded") {
		return ErrScanTooLarge
	}
	return fmt.Errorf("clamd: unexpected answer %q", printable(reply, 200))
}

// Ping checks that clamd answers and accepts streamed files.
func (c *ClamAV) Ping(ctx context.Context) error {
	reply, err := c.command(ctx, "PING", nil)
	if err != nil {
		return err
	}
	if reply != "PONG" {
		return fmt.Errorf("clamd: unexpected answer to PING: %q", printable(reply, 200))
	}
	return c.Scan(ctx, "", "", []byte("PayMesh connection check\n"))
}

// command sends one command, with data as an INSTREAM body when it is not nil, and returns the
// answer. Commands and answers end with NUL (the z prefix).
func (c *ClamAV) command(ctx context.Context, name string, data []byte) (string, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = clamScanTimeout + time.Duration(len(data)>>20)*clamPerMiB
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	network, addr := "tcp", c.Addr
	if path, ok := strings.CutPrefix(c.Addr, "unix:"); ok {
		network, addr = "unix", path
	}
	conn, err := (&net.Dialer{Timeout: clamDialTimeout}).DialContext(ctx, network, addr)
	if err != nil {
		return "", fmt.Errorf("clamd: %w", err)
	}
	defer conn.Close()
	// Also ends a read or write in progress when the caller goes away.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	sendErr := send(conn, name, data)
	// clamd answers and closes before the end of a stream it refuses, which makes the write
	// fail: its answer says why.
	reply, err := bufio.NewReader(io.LimitReader(conn, clamMaxReply)).ReadString(0)
	switch {
	case err == nil:
		return strings.TrimSpace(strings.TrimSuffix(reply, "\x00")), nil
	case ctx.Err() != nil:
		return "", fmt.Errorf("clamd did not answer in time: %w", ctx.Err())
	case sendErr != nil:
		return "", fmt.Errorf("clamd: %w", sendErr)
	}
	return "", fmt.Errorf("clamd: reading the answer: %w", err)
}

func send(w io.Writer, name string, data []byte) error {
	if _, err := io.WriteString(w, "z"+name+"\x00"); err != nil || data == nil {
		return err
	}
	// Chunks of a 4-byte big-endian length and that many bytes; length 0 ends the stream.
	buf := make([]byte, 4, 4+clamChunk)
	for len(data) > 0 {
		n := min(len(data), clamChunk)
		binary.BigEndian.PutUint32(buf[:4], uint32(n))
		if _, err := w.Write(append(buf[:4], data[:n]...)); err != nil {
			return err
		}
		data = data[n:]
	}
	_, err := w.Write([]byte{0, 0, 0, 0})
	return err
}

// printable makes clamd's text safe for logs and the audit log.
func printable(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7E {
			return '?'
		}
		return r
	}, s)
	return s[:min(len(s), limit)]
}
