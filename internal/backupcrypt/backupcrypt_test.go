package backupcrypt

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"io"
	mrand "math/rand/v2"
	"testing"
	"testing/iotest"

	"github.com/paymesh/paymesh/internal/vault"
)

// vault.KEK (the KEK that wraps tenant data keys) is the KEK backups are wrapped with.
var _ KEK = vault.KEK(nil)

// testKEK is a KEK whose ID is chosen independently of its key, to build "same id, wrong key".
type testKEK struct {
	id   string
	aead cipher.AEAD
}

func newTestKEK(t *testing.T, id string) *testKEK {
	t.Helper()
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	b, err := aes.NewCipher(k)
	if err != nil {
		t.Fatal(err)
	}
	a, err := cipher.NewGCM(b)
	if err != nil {
		t.Fatal(err)
	}
	return &testKEK{id: id, aead: a}
}

func (k *testKEK) ID() string { return k.id }
func (k *testKEK) Wrap(_ context.Context, key []byte) ([]byte, error) {
	n := make([]byte, 12)
	_, _ = rand.Read(n)
	return k.aead.Seal(n, n, key, nil), nil
}
func (k *testKEK) Unwrap(_ context.Context, w []byte) ([]byte, error) {
	if len(w) < 12 {
		return nil, errors.New("short")
	}
	return k.aead.Open(nil, w[:12], w[12:], nil)
}

func localKEK(t *testing.T) *vault.LocalKEK {
	t.Helper()
	raw, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	k, err := vault.NewLocalKEK(raw)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// encrypt writes plain through a Writer in irregular pieces.
func encrypt(t *testing.T, kek KEK, chunk int, plain []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := NewWriter(context.Background(), &out, kek, chunk)
	if err != nil {
		t.Fatal(err)
	}
	rest := plain
	for len(rest) > 0 {
		n := min(len(rest), 1+mrand.IntN(3*max(chunk, DefaultChunkSize)/2))
		if k, err := w.Write(rest[:n]); err != nil || k != n {
			t.Fatalf("write: %d, %v", k, err)
		}
		rest = rest[n:]
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte{1}); err == nil {
		t.Fatal("write after Close accepted")
	}
	return out.Bytes()
}

// open reads the header and unlocks it (the steps before any chunk is read).
func open(kek KEK, file []byte) (*Key, error) {
	h, err := ReadHeader(bytes.NewReader(file))
	if err != nil {
		return nil, err
	}
	return h.Unlock(context.Background(), kek)
}

// decrypt returns the plaintext released before the first error, and that error.
func decrypt(kek KEK, file []byte, oneByte bool) ([]byte, error) {
	k, err := open(kek, file)
	if err != nil {
		return nil, err
	}
	r, err := k.NewReader(bytes.NewReader(file))
	if err != nil {
		return nil, err
	}
	var src io.Reader = r
	if oneByte {
		src = iotest.OneByteReader(r)
	}
	return io.ReadAll(src)
}

func TestRoundTrip(t *testing.T) {
	kek := localKEK(t)
	const c = MinChunkSize
	cases := []struct {
		name  string
		chunk int
		size  int
	}{
		{"empty", c, 0},
		{"one byte", c, 1},
		{"less than a chunk", c, c - 1},
		{"exactly one chunk", c, c},
		{"one chunk and a byte", c, c + 1},
		{"two chunks exactly", c, 2 * c},
		{"several chunks and a tail", c, 3*c + 5},
		{"default chunk size, exact multiple", 0, 4 * DefaultChunkSize},
		{"large, default chunk size", 0, 5<<20 + 123},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plain := randBytes(tc.size)
			file := encrypt(t, kek, tc.chunk, plain)
			chunk := tc.chunk
			if chunk == 0 {
				chunk = DefaultChunkSize
			}
			h, err := ReadHeader(bytes.NewReader(file))
			if err != nil {
				t.Fatal(err)
			}
			if h.ChunkSize != chunk || h.KEKID != kek.ID() {
				t.Fatalf("header: chunk %d kek %q", h.ChunkSize, h.KEKID)
			}
			chunks := max(1, (tc.size+chunk-1)/chunk)
			if want := h.Len() + tc.size + chunks*tagSize; len(file) != want {
				t.Fatalf("file is %d bytes, want %d (%d chunks)", len(file), want, chunks)
			}
			got, err := decrypt(kek, file, tc.size < 4*c)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, plain) {
				t.Fatalf("round trip differs: %d bytes back, %d in", len(got), len(plain))
			}
		})
	}
}

func TestDistinctFilesForSameInput(t *testing.T) {
	kek := localKEK(t)
	plain := bytes.Repeat([]byte("customer@example.com "), 200)
	a, b := encrypt(t, kek, MinChunkSize, plain), encrypt(t, kek, MinChunkSize, plain)
	if bytes.Equal(a, b) {
		t.Fatal("two backups of the same input are identical")
	}
	if bytes.Contains(a, []byte("customer@example.com")) {
		t.Fatal("plaintext visible in the encrypted file")
	}
}

// Every way of changing the body is detected, and no plaintext of the changed chunk or any
// later one is released.
func TestTamperDetected(t *testing.T) {
	kek := localKEK(t)
	const c = MinChunkSize
	plain := randBytes(4*c + 100) // chunks 0-3 full, chunk 4 final with 100 bytes
	file := encrypt(t, kek, c, plain)
	other := encrypt(t, kek, c, randBytes(len(plain))) // same KEK, same shape
	h, _ := ReadHeader(bytes.NewReader(file))
	hl, enc := h.Len(), c+tagSize
	chunk := func(f []byte, i int) []byte { return f[hl+i*enc : min(len(f), hl+(i+1)*enc)] }
	splice := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	hdr := file[:hl]

	cases := []struct {
		name     string
		file     []byte
		want     error
		released int // plaintext bytes released before the error
	}{
		{"drop the final chunk", file[:hl+4*enc], ErrTruncated, 3 * c},
		{"drop the last two chunks", file[:hl+3*enc], ErrTruncated, 2 * c},
		{"drop every chunk", file[:hl], ErrTruncated, 0},
		{"cut inside the final chunk", file[:len(file)-1], ErrChunkAuth, 4 * c},
		{"cut inside a middle chunk", file[:hl+2*enc+10], ErrChunkAuth, 2 * c},
		{"append a byte", splice(file, []byte{0}), ErrChunkAuth, 4 * c},
		{"append a copy of the final chunk", splice(file, chunk(file, 4)), ErrChunkAuth, 4 * c},
		{"swap chunks 1 and 2", splice(hdr, chunk(file, 0), chunk(file, 2), chunk(file, 1), chunk(file, 3), chunk(file, 4)), ErrChunkAuth, c},
		{"repeat chunk 1 as chunk 2", splice(hdr, chunk(file, 0), chunk(file, 1), chunk(file, 1), chunk(file, 3), chunk(file, 4)), ErrChunkAuth, 2 * c},
		{"drop chunk 2", splice(hdr, chunk(file, 0), chunk(file, 1), chunk(file, 3), chunk(file, 4)), ErrChunkAuth, 2 * c},
		{"chunk 1 from another backup", splice(hdr, chunk(file, 0), chunk(other, 1), chunk(file, 2), chunk(file, 3), chunk(file, 4)), ErrChunkAuth, c},
		{"final chunk from another backup", splice(file[:hl+4*enc], chunk(other, 4)), ErrChunkAuth, 4 * c},
		{"header of another backup", splice(other[:hl], file[hl:]), ErrChunkAuth, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			k, err := open(kek, tc.file)
			if err != nil {
				t.Fatalf("unlock: %v", err)
			}
			r, err := k.NewReader(bytes.NewReader(tc.file))
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(r)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error %v, want %v", err, tc.want)
			}
			if !bytes.Equal(got, plain[:tc.released]) {
				t.Fatalf("released %d plaintext bytes, want the first %d", len(got), tc.released)
			}
		})
	}

	t.Run("append to a full final chunk", func(t *testing.T) {
		exact := randBytes(2 * c)
		f := encrypt(t, kek, c, exact)
		got, err := decrypt(kek, splice(f, []byte{0}), false)
		if !errors.Is(err, ErrTrailingData) || !bytes.Equal(got, exact[:c]) {
			t.Fatalf("released %d bytes, error %v", len(got), err)
		}
	})

	t.Run("every body byte", func(t *testing.T) {
		for i := hl; i < len(file); i++ {
			bad := bytes.Clone(file)
			bad[i] ^= 0x01
			got, err := decrypt(kek, bad, false)
			if err == nil {
				t.Fatalf("flipped byte %d accepted", i)
			}
			if want := (i - hl) / enc * c; len(got) != want || !bytes.Equal(got, plain[:want]) {
				t.Fatalf("flipped byte %d: released %d bytes, want %d", i, len(got), want)
			}
		}
	})
}

// A changed header byte is rejected by ReadHeader or Unlock, before any chunk is read.
func TestHeaderTamperDetected(t *testing.T) {
	kek := localKEK(t)
	file := encrypt(t, kek, MinChunkSize, randBytes(3000))
	h, _ := ReadHeader(bytes.NewReader(file))
	for i := 0; i < h.Len(); i++ {
		for _, flip := range []byte{0x01, 0x80} {
			bad := bytes.Clone(file)
			bad[i] ^= flip
			_, err := open(kek, bad)
			if err == nil {
				t.Fatalf("header byte %d ^ %#x accepted by Unlock", i, flip)
			}
			if !errors.Is(err, ErrNotEncrypted) && !errors.Is(err, ErrHeader) && !errors.Is(err, ErrKEKMismatch) &&
				!errors.Is(err, ErrUnwrap) && !errors.Is(err, ErrHeaderAuth) {
				t.Fatalf("header byte %d: unclassified error %v", i, err)
			}
		}
	}
	// A header that parses but differs from the one unlocked is refused by NewReader.
	k, err := open(kek, file)
	if err != nil {
		t.Fatal(err)
	}
	bad := bytes.Clone(file)
	bad[len(Magic)+10] ^= 1 // salt
	if _, err := k.NewReader(bytes.NewReader(bad)); !errors.Is(err, ErrHeaderAuth) {
		t.Fatalf("NewReader with another header: %v", err)
	}
}

func TestWrongKey(t *testing.T) {
	kek := newTestKEK(t, "local:feedfacecafebeef")
	file := encrypt(t, kek, MinChunkSize, randBytes(5000))

	// Another key under the same id: the unwrap fails.
	if _, err := open(newTestKEK(t, kek.ID()), file); !errors.Is(err, ErrUnwrap) {
		t.Fatalf("same id, other key: %v", err)
	}
	// Another KEK: refused by id before unwrapping, naming the KEK needed.
	_, err := open(localKEK(t), file)
	if !errors.Is(err, ErrKEKMismatch) || !bytes.Contains([]byte(err.Error()), []byte(kek.ID())) {
		t.Fatalf("other KEK: %v", err)
	}
	if got, err := decrypt(kek, file, false); err != nil || len(got) != 5000 {
		t.Fatalf("right key: %d bytes, %v", len(got), err)
	}
}

// brokenKEK wraps, but does not give back what it wrapped.
type brokenKEK struct{ *testKEK }

func (b brokenKEK) Unwrap(context.Context, []byte) ([]byte, error) { return make([]byte, 32), nil }

func TestWriterRefusesKEKThatCannotUnwrap(t *testing.T) {
	var out bytes.Buffer
	if _, err := NewWriter(context.Background(), &out, brokenKEK{newTestKEK(t, "broken")}, 0); err == nil {
		t.Fatal("NewWriter accepted a KEK that does not round-trip")
	}
	if out.Len() != 0 {
		t.Fatalf("%d bytes written for a refused backup", out.Len())
	}
	if _, err := NewWriter(context.Background(), &out, localKEK(t), MinChunkSize-1); err == nil {
		t.Fatal("chunk size below the minimum accepted")
	}
}

// Legacy archives (paymesh-backup/1: a plain pg_dump custom archive) and other files are not
// mistaken for an encrypted backup.
func TestNotEncrypted(t *testing.T) {
	for _, in := range [][]byte{[]byte("PGDMP\x01\x10\x00\x04\x08\x01\x01"), nil, []byte("PMBACK")} {
		if _, err := ReadHeader(bytes.NewReader(in)); !errors.Is(err, ErrNotEncrypted) {
			t.Fatalf("%q: %v", in, err)
		}
	}
	if _, err := ReadHeader(bytes.NewReader([]byte(Magic + "\x02"))); !errors.Is(err, ErrHeader) {
		t.Fatalf("truncated header: %v", err)
	}
	if _, err := ReadHeader(bytes.NewReader([]byte(Magic + "\x03\x01"))); !errors.Is(err, ErrHeader) {
		t.Fatalf("future version: %v", err)
	}
}
