// Package backupcrypt implements paymesh-backup/2, the encrypted file format of `paymesh backup`
// archives (spec 15 §15.6: backups encrypted at rest).
//
// Envelope encryption, as for tenant data keys (09 §9.1.2): every backup gets a fresh random
// 256-bit file key, wrapped by the deployment's key-encryption key (KEK) through the same KEK
// interface. Neither the KEK nor the file key is ever written in clear; opening a backup needs
// the KEK that was active when it was taken.
//
// File layout (integers big-endian):
//
//	magic        8    "PMBACKUP"
//	version      1    2
//	algorithm    1    1 = AES-256-GCM STREAM with an HKDF-SHA256 key schedule
//	chunk size   4    plaintext bytes per chunk (MinChunkSize..MaxChunkSize)
//	salt        32    random per file
//	KEK id     2+n    length-prefixed: KEK.ID() of the wrapping key (no key material)
//	wrapped    2+m    length-prefixed: KEK.Wrap(file key)
//	header MAC  32    HMAC-SHA256(header key, every preceding header byte)
//	chunks            AES-256-GCM(payload key, nonce_i, plaintext_i, AAD_i)
//
// Every chunk holds exactly chunk-size plaintext bytes except the last, which holds 1..chunk-size
// bytes (0 only when the whole input is empty), followed by its 16-byte tag.
//
//	header key  = HKDF-SHA256(file key, salt, "paymesh-backup/2 header")
//	payload key = HKDF-SHA256(file key, salt, "paymesh-backup/2 payload")
//	nonce_i     = 0x000000 ‖ uint64(i) ‖ final
//	AAD_i       = SHA-256(header incl. MAC) ‖ uint64(i) ‖ final
//
// final is 1 for the last chunk and 0 otherwise: the STREAM construction (Hoang, Reyhanitabar,
// Rogaway, Vizár 2015) used by age and Tink. It detects a changed header (MAC, checked before
// any chunk is read), a wrong KEK (ID mismatch or failed unwrap), changed, reordered or dropped
// chunks and chunks taken from another file (index in nonce and AAD; another file has another
// key and header hash), truncation (the last chunk present is not marked final) and appended
// data (the chunk marked final is not the last). Plaintext is released one authenticated chunk
// at a time, so memory use is bounded by the chunk size.
package backupcrypt

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

const (
	// Magic starts every encrypted backup.
	Magic = "PMBACKUP"
	// Version is the file format version in the header (paymesh-backup/2).
	Version = 2
	// Algorithm names the encryption in backup manifests.
	Algorithm = "AES-256-GCM-STREAM/HKDF-SHA256"

	// DefaultChunkSize is the plaintext chunk size NewWriter uses when given 0.
	DefaultChunkSize = 64 << 10
	// MinChunkSize and MaxChunkSize bound the chunk size accepted in a header.
	MinChunkSize = 1 << 10
	MaxChunkSize = 16 << 20

	algAES256GCMStream = 1
	keySize            = 32
	saltSize           = 32
	macSize            = sha256.Size
	tagSize            = 16
	maxKEKIDLen        = 1024
	maxWrappedLen      = math.MaxUint16
	infoHeader         = "paymesh-backup/2 header"
	infoPayload        = "paymesh-backup/2 payload"
)

// Errors. Every failure wraps one of these, so callers can classify with errors.Is.
var (
	// ErrNotEncrypted: the input does not start with Magic.
	ErrNotEncrypted = errors.New("not an encrypted PayMesh backup (paymesh-backup/2)")
	// ErrHeader: the header is truncated, uses an unsupported version or algorithm, or has
	// out-of-range fields.
	ErrHeader = errors.New("malformed backup header")
	// ErrKEKMismatch: the KEK offered is not the one named in the header.
	ErrKEKMismatch = errors.New("backup is encrypted under another KEK")
	// ErrUnwrap: the KEK could not unwrap the file key (wrong key or corrupted header).
	ErrUnwrap = errors.New("cannot unwrap the backup file key")
	// ErrHeaderAuth: the header MAC does not verify; the header was modified.
	ErrHeaderAuth = errors.New("backup header failed authentication (modified or corrupted)")
	// ErrChunkAuth: a chunk does not decrypt: modified, reordered, from another file, or the
	// file was cut or extended inside a chunk.
	ErrChunkAuth = errors.New("backup chunk failed authentication (the file was modified, cut short or extended, or chunks were reordered or taken from another backup)")
	// ErrTruncated: the stream ends after a chunk not marked final.
	ErrTruncated = errors.New("backup is truncated (the final chunk is missing)")
	// ErrTrailingData: bytes follow the chunk marked final.
	ErrTrailingData = errors.New("unexpected data after the final chunk of the backup")
)

// KEK wraps and unwraps the per-backup file key. vault.KEK satisfies it.
type KEK interface {
	ID() string
	Wrap(ctx context.Context, key []byte) ([]byte, error)
	Unwrap(ctx context.Context, wrapped []byte) ([]byte, error)
}

// Header is a parsed, not yet authenticated, backup header.
type Header struct {
	// ChunkSize is the plaintext chunk size.
	ChunkSize int
	// KEKID names the KEK that wrapped the file key.
	KEKID string

	salt    []byte
	wrapped []byte
	mac     []byte
	raw     []byte // the header as stored, MAC included
}

// Len is the header's size in bytes.
func (h *Header) Len() int { return len(h.raw) }

// ReadHeader reads exactly the header from r. It returns ErrNotEncrypted when r does not start
// with Magic. The header is authenticated only by Unlock.
func ReadHeader(r io.Reader) (*Header, error) {
	var raw []byte
	read := func(n int) ([]byte, error) {
		start := len(raw)
		raw = append(raw, make([]byte, n)...)
		if _, err := io.ReadFull(r, raw[start:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, fmt.Errorf("%w: truncated", ErrHeader)
			}
			return nil, err
		}
		return raw[start:], nil
	}
	m := make([]byte, len(Magic))
	if _, err := io.ReadFull(r, m); err != nil || string(m) != Magic {
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, err
		}
		return nil, ErrNotEncrypted
	}
	raw = append(raw, m...)
	b, err := read(1 + 1 + 4 + saltSize)
	if err != nil {
		return nil, err
	}
	if b[0] != Version {
		return nil, fmt.Errorf("%w: unsupported format version %d (this build reads version %d)", ErrHeader, b[0], Version)
	}
	if b[1] != algAES256GCMStream {
		return nil, fmt.Errorf("%w: unsupported algorithm %d", ErrHeader, b[1])
	}
	h := &Header{ChunkSize: int(binary.BigEndian.Uint32(b[2:6]))}
	if h.ChunkSize < MinChunkSize || h.ChunkSize > MaxChunkSize {
		return nil, fmt.Errorf("%w: chunk size %d outside %d..%d", ErrHeader, h.ChunkSize, MinChunkSize, MaxChunkSize)
	}
	h.salt = bytes.Clone(b[6:])
	field := func(name string, limit int) ([]byte, error) {
		l, err := read(2)
		if err != nil {
			return nil, err
		}
		n := int(binary.BigEndian.Uint16(l))
		if n == 0 || n > limit {
			return nil, fmt.Errorf("%w: %s length %d", ErrHeader, name, n)
		}
		v, err := read(n)
		if err != nil {
			return nil, err
		}
		return bytes.Clone(v), nil
	}
	id, err := field("KEK id", maxKEKIDLen)
	if err != nil {
		return nil, err
	}
	h.KEKID = string(id)
	if h.wrapped, err = field("wrapped key", maxWrappedLen); err != nil {
		return nil, err
	}
	mac, err := read(macSize)
	if err != nil {
		return nil, err
	}
	h.mac = bytes.Clone(mac)
	h.raw = raw
	return h, nil
}

// Key is an unlocked backup: the header authenticated and the payload key derived.
type Key struct {
	header []byte
	aead   cipher.AEAD
	hh     [sha256.Size]byte
	chunk  int
}

// Unlock unwraps the file key with kek, which must be the KEK named in the header, and
// authenticates the header. Nothing of the body is read.
func (h *Header) Unlock(ctx context.Context, kek KEK) (*Key, error) {
	if kek.ID() != h.KEKID {
		return nil, fmt.Errorf("%w: header names %s, offered %s", ErrKEKMismatch, h.KEKID, kek.ID())
	}
	fileKey, err := kek.Unwrap(ctx, h.wrapped)
	if err != nil {
		return nil, fmt.Errorf("%w with %s: %w", ErrUnwrap, h.KEKID, err)
	}
	defer clear(fileKey)
	if len(fileKey) != keySize {
		return nil, fmt.Errorf("%w with %s: unwrapped key has %d bytes", ErrUnwrap, h.KEKID, len(fileKey))
	}
	hk, pk, err := deriveKeys(fileKey, h.salt)
	if err != nil {
		return nil, err
	}
	defer clear(hk)
	defer clear(pk)
	if !hmac.Equal(headerMAC(hk, h.raw[:len(h.raw)-macSize]), h.mac) {
		return nil, ErrHeaderAuth
	}
	aead, err := newAEAD(pk)
	if err != nil {
		return nil, err
	}
	return &Key{header: h.raw, aead: aead, hh: sha256.Sum256(h.raw), chunk: h.ChunkSize}, nil
}

func deriveKeys(fileKey, salt []byte) (header, payload []byte, err error) {
	if header, err = hkdf.Key(sha256.New, fileKey, salt, infoHeader, keySize); err != nil {
		return nil, nil, err
	}
	if payload, err = hkdf.Key(sha256.New, fileKey, salt, infoPayload, keySize); err != nil {
		return nil, nil, err
	}
	return header, payload, nil
}

func headerMAC(key, b []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(b)
	return m.Sum(nil)
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func chunkNonce(i uint64, final bool) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[3:11], i)
	if final {
		n[11] = 1
	}
	return n
}

func chunkAAD(hh *[sha256.Size]byte, i uint64, final bool) []byte {
	a := make([]byte, 0, len(hh)+9)
	a = append(a, hh[:]...)
	a = binary.BigEndian.AppendUint64(a, i)
	if final {
		return append(a, 1)
	}
	return append(a, 0)
}

// ---------------------------------------------------------------- writing

// Writer encrypts a stream. Close seals the final chunk; without it the output is truncated
// and does not open.
type Writer struct {
	dst    io.Writer
	aead   cipher.AEAD
	hh     [sha256.Size]byte
	chunk  int
	buf    []byte // pending plaintext, at most chunk bytes
	out    []byte
	index  uint64
	err    error
	header *Header
}

// NewWriter generates a file key, wraps it with kek, writes the header to dst and returns the
// encrypting writer. chunkSize 0 means DefaultChunkSize. It checks that kek unwraps what it
// wrapped, so a backup that cannot be opened is never written.
func NewWriter(ctx context.Context, dst io.Writer, kek KEK, chunkSize int) (*Writer, error) {
	if chunkSize == 0 {
		chunkSize = DefaultChunkSize
	}
	if chunkSize < MinChunkSize || chunkSize > MaxChunkSize {
		return nil, fmt.Errorf("backupcrypt: chunk size %d outside %d..%d", chunkSize, MinChunkSize, MaxChunkSize)
	}
	id := kek.ID()
	if id == "" || len(id) > maxKEKIDLen {
		return nil, fmt.Errorf("backupcrypt: KEK id length %d outside 1..%d", len(id), maxKEKIDLen)
	}
	fileKey := make([]byte, keySize)
	if _, err := rand.Read(fileKey); err != nil {
		return nil, err
	}
	defer clear(fileKey)
	wrapped, err := kek.Wrap(ctx, fileKey)
	if err != nil {
		return nil, fmt.Errorf("backupcrypt: wrap the file key with %s: %w", id, err)
	}
	if len(wrapped) == 0 || len(wrapped) > maxWrappedLen {
		return nil, fmt.Errorf("backupcrypt: wrapped key length %d outside 1..%d", len(wrapped), maxWrappedLen)
	}
	back, err := kek.Unwrap(ctx, wrapped)
	if err != nil {
		return nil, fmt.Errorf("backupcrypt: KEK %s cannot unwrap the key it wrapped: %w", id, err)
	}
	ok := hmac.Equal(back, fileKey)
	clear(back)
	if !ok {
		return nil, fmt.Errorf("backupcrypt: KEK %s does not unwrap the key it wrapped", id)
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	hk, pk, err := deriveKeys(fileKey, salt)
	if err != nil {
		return nil, err
	}
	defer clear(hk)
	defer clear(pk)

	raw := make([]byte, 0, len(Magic)+6+saltSize+4+len(id)+len(wrapped)+macSize)
	raw = append(raw, Magic...)
	raw = append(raw, Version, algAES256GCMStream)
	raw = binary.BigEndian.AppendUint32(raw, uint32(chunkSize))
	raw = append(raw, salt...)
	raw = binary.BigEndian.AppendUint16(raw, uint16(len(id)))
	raw = append(raw, id...)
	raw = binary.BigEndian.AppendUint16(raw, uint16(len(wrapped)))
	raw = append(raw, wrapped...)
	mac := headerMAC(hk, raw)
	raw = append(raw, mac...)

	aead, err := newAEAD(pk)
	if err != nil {
		return nil, err
	}
	if _, err := dst.Write(raw); err != nil {
		return nil, err
	}
	return &Writer{dst: dst, aead: aead, hh: sha256.Sum256(raw), chunk: chunkSize,
		buf: make([]byte, 0, chunkSize), out: make([]byte, 0, chunkSize+tagSize),
		header: &Header{ChunkSize: chunkSize, KEKID: id, salt: salt, wrapped: wrapped, mac: mac, raw: raw}}, nil
}

// Header returns the header written.
func (w *Writer) Header() *Header { return w.header }

// Write encrypts p. A full chunk is sealed only once more data follows, so the last chunk can
// be marked final on Close.
func (w *Writer) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n := 0
	for len(p) > 0 {
		if len(w.buf) == w.chunk {
			if err := w.seal(false); err != nil {
				return n, err
			}
		}
		k := copy(w.buf[len(w.buf):w.chunk], p)
		w.buf = w.buf[:len(w.buf)+k]
		p = p[k:]
		n += k
	}
	return n, nil
}

// Close seals the final chunk. It does not close the underlying writer.
func (w *Writer) Close() error {
	if w.err != nil {
		return w.err
	}
	if err := w.seal(true); err != nil {
		return err
	}
	w.err = errors.New("backupcrypt: write after Close")
	return nil
}

func (w *Writer) seal(final bool) error {
	if w.index == math.MaxUint64 {
		w.err = errors.New("backupcrypt: chunk counter exhausted")
		return w.err
	}
	w.out = w.aead.Seal(w.out[:0], chunkNonce(w.index, final), w.buf, chunkAAD(&w.hh, w.index, final))
	if _, err := w.dst.Write(w.out); err != nil {
		w.err = err
		return err
	}
	w.index++
	w.buf = w.buf[:0]
	return nil
}

// ---------------------------------------------------------------- reading

// Reader decrypts a stream. It returns plaintext only from authenticated chunks and io.EOF only
// after the chunk marked final has been authenticated and nothing follows it.
type Reader struct {
	src   io.Reader
	k     *Key
	in    []byte // ciphertext; one byte more than a chunk to see whether another chunk follows
	carry int    // bytes of the next chunk already read into in[0:carry]
	out   []byte // plaintext of the current chunk
	pos   int    // read position in out
	index uint64
	done  bool
	err   error
}

// NewReader reads the header from r, checks it is the header this key was unlocked from, and
// returns a reader of the plaintext of the rest of r.
func (k *Key) NewReader(r io.Reader) (*Reader, error) {
	got := make([]byte, len(k.header))
	if _, err := io.ReadFull(r, got); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("%w: truncated", ErrHeader)
		}
		return nil, err
	}
	if !bytes.Equal(got, k.header) {
		return nil, ErrHeaderAuth
	}
	enc := k.chunk + tagSize
	return &Reader{src: r, k: k, in: make([]byte, enc+1), out: make([]byte, 0, k.chunk)}, nil
}

// Read implements io.Reader.
func (r *Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for r.pos == len(r.out) {
		if r.err != nil {
			return 0, r.err
		}
		if r.done {
			return 0, io.EOF
		}
		r.err = r.next()
	}
	n := copy(p, r.out[r.pos:])
	r.pos += n
	return n, nil
}

// next reads, classifies and authenticates one chunk.
func (r *Reader) next() error {
	enc := r.k.chunk + tagSize
	n, err := io.ReadFull(r.src, r.in[r.carry:enc+1])
	total := r.carry + n
	r.carry = 0
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	final := total <= enc // nothing follows this chunk
	ct := r.in[:min(total, enc)]
	if total == 0 {
		// Only reachable for chunk 0: a non-final chunk is classified as such only when a byte
		// of the next one was read.
		return fmt.Errorf("%w: no chunks after the header", ErrTruncated)
	}
	out, oerr := r.k.aead.Open(r.out[:0], chunkNonce(r.index, final), ct, chunkAAD(&r.k.hh, r.index, final))
	if oerr != nil {
		// Diagnose without releasing anything: would the chunk open with the other flag?
		if _, alt := r.k.aead.Open(nil, chunkNonce(r.index, !final), ct, chunkAAD(&r.k.hh, r.index, !final)); alt == nil {
			if final {
				return fmt.Errorf("%w: the stream ends after chunk %d", ErrTruncated, r.index)
			}
			return fmt.Errorf("%w (chunk %d)", ErrTrailingData, r.index)
		}
		return fmt.Errorf("%w: chunk %d", ErrChunkAuth, r.index)
	}
	if final && len(out) == 0 && r.index > 0 {
		return fmt.Errorf("%w: empty final chunk %d", ErrChunkAuth, r.index)
	}
	if !final {
		r.in[0] = r.in[enc]
		r.carry = 1
	}
	r.out, r.pos = out, 0
	r.index++
	r.done = final
	return nil
}
