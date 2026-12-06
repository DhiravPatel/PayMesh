package checkout

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Known-answer test: the "HELLO WORLD" 1-M example of the QR specification tutorials (thonky.com
// "Error Correction Coding"): 16 data codewords and their 10 error-correction codewords.
func TestReedSolomonKnownAnswer(t *testing.T) {
	data := []byte{32, 91, 11, 120, 209, 114, 220, 77, 67, 64, 236, 17, 236, 17, 236, 17}
	want := []byte{196, 35, 39, 119, 235, 215, 231, 226, 93, 23}
	if got := rsRemainder(data, rsDivisor(10)); !bytes.Equal(got, want) {
		t.Fatalf("ecc = %v, want %v", got, want)
	}
}

// Format information for level M, masks 0–7 (ISO/IEC 18004 Table C.1).
func TestFormatBitsKnownAnswer(t *testing.T) {
	want := []int{0x5412, 0x5125, 0x5E7C, 0x5B4B, 0x45F9, 0x40CE, 0x4F97, 0x4AA0}
	for m, w := range want {
		if got := qrFormatBits(m); got != w {
			t.Errorf("mask %d: format %#x, want %#x", m, got, w)
		}
	}
}

// Version information (ISO/IEC 18004 Table D.1).
func TestVersionBitsKnownAnswer(t *testing.T) {
	for ver, w := range map[int]int{7: 0x07C94, 8: 0x085BC, 9: 0x09A99, 10: 0x0A4D3, 20: 0x149A6} {
		if got := qrVersionBits(ver); got != w {
			t.Errorf("version %d: %#x, want %#x", ver, got, w)
		}
	}
}

func TestAlignmentPositions(t *testing.T) {
	cases := map[int][]int{1: nil, 2: {6, 18}, 7: {6, 22, 38}, 10: {6, 28, 50}, 14: {6, 26, 46, 66}, 20: {6, 34, 62, 90}}
	for ver, want := range cases {
		if got := qrAlignmentPositions(ver); !slices.Equal(got, want) {
			t.Errorf("version %d: %v, want %v", ver, got, want)
		}
	}
}

// Byte-mode capacities at level M (ISO/IEC 18004 Table 7).
func TestCapacities(t *testing.T) {
	for ver, wantBytes := range map[int]int{1: 14, 2: 26, 5: 84, 10: 213, 13: 331, 20: 666} {
		got := (qrDataCodewords(ver)*8 - 4 - qrCountBits(ver)) / 8
		if got != wantBytes {
			t.Errorf("version %d: %d bytes, want %d", ver, got, wantBytes)
		}
	}
	q, err := encodeQR(bytes.Repeat([]byte("a"), 14))
	if err != nil || q.version != 1 {
		t.Fatalf("14 bytes: version %v err %v", q, err)
	}
	q, err = encodeQR(bytes.Repeat([]byte("a"), 15))
	if err != nil || q.version != 2 {
		t.Fatalf("15 bytes: version %d err %v", q.version, err)
	}
	if _, err := encodeQR(bytes.Repeat([]byte("a"), 666)); err != nil {
		t.Fatalf("666 bytes: %v", err)
	}
	if _, err := encodeQR(bytes.Repeat([]byte("a"), 667)); !errors.Is(err, errQRTooLong) {
		t.Fatalf("667 bytes: %v", err)
	}
}

// TestRoundTrip encodes payloads of many lengths and decodes them with an independent reader:
// both format copies must agree with the standard table, every block must pass the
// Reed–Solomon check and the byte-mode segment must reproduce the input.
func TestRoundTrip(t *testing.T) {
	upi := "upi://pay?pa=merchant.paymesh@okhdfcbank&pn=PayMesh%20Test%20Merchant&am=2500.00&cu=INR&tr=PM01JDX7Q2W3E4R5T6Y7U8I9O0P&tn=Order%20order_12345&mc=5411&mode=04&purpose=00&orgid=159761&sign=MEUCIQDx1f4p8VQ0b3n7k5m2l9j8h6g4f2d1s3a5q7w9e0r2t4y6uAIgZ3x5c7v9b1n3m5k7j9h1g3f5d7s9a1q3w5e7r9t1y3u5i7o="
	inputs := []string{"", "a", "HELLO WORLD", "upi://pay?pa=a@b&am=1.00", upi, strings.Repeat("0123456789", 30)}
	for n := 1; n <= 666; n += 37 {
		inputs = append(inputs, strings.Repeat("x", n))
	}
	for _, in := range inputs {
		q, err := encodeQR([]byte(in))
		if err != nil {
			t.Fatalf("encode %d bytes: %v", len(in), err)
		}
		got, err := decodeQR(q.modules)
		if err != nil {
			t.Fatalf("decode %d bytes (v%d mask %d): %v", len(in), q.version, q.mask, err)
		}
		if string(got) != in {
			t.Fatalf("round trip %d bytes: got %q", len(in), got)
		}
	}
	q, _ := encodeQR([]byte(upi))
	if q.version > 13 {
		t.Fatalf("UPI URI of %d bytes used version %d", len(upi), q.version)
	}
}

func TestFinderPatternsAndTiming(t *testing.T) {
	q, err := encodeQR([]byte("upi://pay?pa=x@y"))
	if err != nil {
		t.Fatal(err)
	}
	// Finder centres are dark, their 2nd ring light, the separator light.
	for _, c := range [][2]int{{3, 3}, {q.size - 4, 3}, {3, q.size - 4}} {
		if !q.modules[c[1]][c[0]] || q.modules[c[1]][c[0]+2] || q.modules[c[1]+4-1][c[0]] == q.modules[c[1]+2][c[0]] {
			t.Fatalf("finder at %v malformed", c)
		}
	}
	for i := 8; i < q.size-8; i++ {
		if q.modules[6][i] != (i%2 == 0) || q.modules[i][6] != (i%2 == 0) {
			t.Fatalf("timing pattern broken at %d", i)
		}
	}
	if !q.modules[q.size-8][8] {
		t.Fatal("dark module missing")
	}
}

func TestSVGPath(t *testing.T) {
	q, err := encodeQR([]byte("upi://pay?pa=x@y&am=1.00"))
	if err != nil {
		t.Fatal(err)
	}
	path, size := q.svgPath()
	if size != q.size+8 {
		t.Fatalf("size %d", size)
	}
	if strings.ContainsAny(path, "<>\"'&") || !strings.HasPrefix(path, "M4 4h7v1h-7z") {
		t.Fatalf("unexpected path prefix: %.40s", path)
	}
}

// ---------------- independent reader used by the tests ----------------

func decodeQR(m [][]bool) ([]byte, error) {
	size := len(m)
	if (size-17)%4 != 0 {
		return nil, fmt.Errorf("bad size %d", size)
	}
	ver := (size - 17) / 4
	// Format information, both copies.
	var f1, f2 int
	set := func(f *int, i int, dark bool) {
		if dark {
			*f |= 1 << i
		}
	}
	for i := 0; i <= 5; i++ {
		set(&f1, i, m[i][8])
	}
	set(&f1, 6, m[7][8])
	set(&f1, 7, m[8][8])
	set(&f1, 8, m[8][7])
	for i := 9; i < 15; i++ {
		set(&f1, i, m[8][14-i])
	}
	for i := 0; i < 8; i++ {
		set(&f2, i, m[8][size-1-i])
	}
	for i := 8; i < 15; i++ {
		set(&f2, i, m[size-15+i][8])
	}
	if f1 != f2 {
		return nil, fmt.Errorf("format copies differ: %#x vs %#x", f1, f2)
	}
	table := []int{0x5412, 0x5125, 0x5E7C, 0x5B4B, 0x45F9, 0x40CE, 0x4F97, 0x4AA0}
	mask := slices.Index(table, f1)
	if mask < 0 {
		return nil, fmt.Errorf("format %#x is not level M", f1)
	}
	if ver >= 7 {
		var v1, v2 int
		for i := 0; i < 18; i++ {
			a, b := size-11+i%3, i/3
			set(&v1, i, m[b][a])
			set(&v2, i, m[a][b])
		}
		if v1 != v2 || v1>>12 != ver {
			return nil, fmt.Errorf("version info %#x/%#x for v%d", v1, v2, ver)
		}
	}
	ref := newQRCode(ver)
	ref.drawFunctionPatterns()
	// Read the codewords in zigzag order, unmasking as we go.
	var bits []bool
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < size; vert++ {
			for j := 0; j < 2; j++ {
				x, y := right-j, vert
				if (right+1)&2 == 0 {
					y = size - 1 - vert
				}
				if ref.isFunc[y][x] {
					continue
				}
				bits = append(bits, m[y][x] != qrMask(mask, x, y))
			}
		}
	}
	raw := qrRawDataModules(ver) / 8
	cw := make([]byte, raw)
	for i := 0; i < raw*8; i++ {
		if bits[i] {
			cw[i>>3] |= 1 << (7 - uint(i&7))
		}
	}
	// De-interleave.
	nb, ecc := qrNumBlocksM[ver], qrECCPerBlockM[ver]
	numShort := nb - raw%nb
	shortData := raw/nb - ecc
	blocks := make([][]byte, nb)
	k := 0
	for i := 0; i <= shortData; i++ {
		for b := 0; b < nb; b++ {
			if i == shortData && b < numShort {
				continue
			}
			blocks[b] = append(blocks[b], cw[k])
			k++
		}
	}
	for i := 0; i < ecc; i++ {
		for b := 0; b < nb; b++ {
			blocks[b] = append(blocks[b], cw[k])
			k++
		}
	}
	var data []byte
	div := rsDivisor(ecc)
	for b, blk := range blocks {
		d, e := blk[:len(blk)-ecc], blk[len(blk)-ecc:]
		if !bytes.Equal(rsRemainder(d, div), e) {
			return nil, fmt.Errorf("block %d fails the RS check", b)
		}
		data = append(data, d...)
	}
	// Parse the byte-mode segment.
	rd := bitReader{b: data}
	if mode := rd.read(4); mode != 4 {
		return nil, fmt.Errorf("mode %d, want byte mode", mode)
	}
	n := rd.read(qrCountBits(ver))
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(rd.read(8))
	}
	return out, nil
}

type bitReader struct {
	b   []byte
	pos int
}

func (r *bitReader) read(n int) int {
	v := 0
	for i := 0; i < n; i++ {
		bit := (r.b[r.pos>>3] >> (7 - uint(r.pos&7))) & 1
		v = v<<1 | int(bit)
		r.pos++
	}
	return v
}
