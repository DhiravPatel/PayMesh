package checkout

import (
	"errors"
	"strconv"
	"strings"
)

// A minimal QR Code (ISO/IEC 18004, model 2) encoder for the hosted UPI QR flow (10 §10.2.3).
//
// Scope is deliberately narrow: byte mode only, error-correction level M only, versions 1–20
// (up to 666 bytes; dynamic upi://pay URIs are typically 150–350 bytes). The structure follows
// the reference algorithm by Project Nayuki (MIT): function patterns, zigzag codeword placement,
// Reed–Solomon over GF(2^8) with polynomial 0x11D, the eight masks and the four penalty rules.
// The QR is rendered server-side as SVG so the hosted page loads no third-party code.

// qrMaxVersion is the largest version supported.
const qrMaxVersion = 20

// errQRTooLong is returned when the payload does not fit version 20-M.
var errQRTooLong = errors.New("qr: payload too long")

// Error-correction parameters for level M, indexed by version (index 0 unused).
var (
	qrECCPerBlockM = [qrMaxVersion + 1]int{0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26}
	qrNumBlocksM   = [qrMaxVersion + 1]int{0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16}
)

// qrFormatECLevelM is the two-bit format indicator of level M.
const qrFormatECLevelM = 0

// qrCode is an encoded symbol. modules[y][x] is true for dark modules.
type qrCode struct {
	version int
	size    int
	mask    int
	modules [][]bool
	isFunc  [][]bool
}

// encodeQR encodes data in byte mode at level M using the smallest version that fits.
func encodeQR(data []byte) (*qrCode, error) {
	ver := 0
	for v := 1; v <= qrMaxVersion; v++ {
		if qrDataBits(len(data), v) <= qrDataCodewords(v)*8 {
			ver = v
			break
		}
	}
	if ver == 0 {
		return nil, errQRTooLong
	}
	// Bit stream: mode indicator 0100 (byte), character count, data, terminator, padding.
	var bb bitBuffer
	bb.append(0x4, 4)
	bb.append(uint32(len(data)), qrCountBits(ver))
	for _, b := range data {
		bb.append(uint32(b), 8)
	}
	capBits := qrDataCodewords(ver) * 8
	bb.append(0, min(4, capBits-len(bb)))
	bb.append(0, (8-len(bb)%8)%8)
	for pad := uint32(0xEC); len(bb) < capBits; pad ^= 0xEC ^ 0x11 {
		bb.append(pad, 8)
	}
	codewords := make([]byte, len(bb)/8)
	for i, bit := range bb {
		if bit {
			codewords[i>>3] |= 1 << (7 - uint(i&7))
		}
	}
	q := newQRCode(ver)
	q.drawFunctionPatterns()
	q.drawCodewords(qrAddECCAndInterleave(codewords, ver))
	best, bestPenalty := 0, -1
	for m := 0; m < 8; m++ {
		q.applyMask(m)
		q.drawFormatBits(m)
		if p := q.penalty(); bestPenalty < 0 || p < bestPenalty {
			best, bestPenalty = m, p
		}
		q.applyMask(m) // XOR again undoes the mask
	}
	q.mask = best
	q.applyMask(best)
	q.drawFormatBits(best)
	return q, nil
}

func newQRCode(ver int) *qrCode {
	size := ver*4 + 17
	q := &qrCode{version: ver, size: size, mask: -1, modules: make([][]bool, size), isFunc: make([][]bool, size)}
	for i := range q.modules {
		q.modules[i] = make([]bool, size)
		q.isFunc[i] = make([]bool, size)
	}
	return q
}

// qrCountBits is the width of the byte-mode character count field.
func qrCountBits(ver int) int {
	if ver <= 9 {
		return 8
	}
	return 16
}

func qrDataBits(n, ver int) int { return 4 + qrCountBits(ver) + 8*n }

// qrRawDataModules is the number of modules available for codewords and remainder bits.
func qrRawDataModules(ver int) int {
	result := (16*ver+128)*ver + 64
	if ver >= 2 {
		numAlign := ver/7 + 2
		result -= (25*numAlign-10)*numAlign - 55
		if ver >= 7 {
			result -= 36
		}
	}
	return result
}

func qrDataCodewords(ver int) int {
	return qrRawDataModules(ver)/8 - qrECCPerBlockM[ver]*qrNumBlocksM[ver]
}

// qrAlignmentPositions returns the alignment pattern centre coordinates.
func qrAlignmentPositions(ver int) []int {
	if ver == 1 {
		return nil
	}
	numAlign := ver/7 + 2
	step := (ver*8 + numAlign*3 + 5) / (numAlign*4 - 4) * 2
	out := make([]int, numAlign)
	out[0] = 6
	for i, pos := numAlign-1, ver*4+17-7; i >= 1; i, pos = i-1, pos-step {
		out[i] = pos
	}
	return out
}

func (q *qrCode) setFunc(x, y int, dark bool) {
	q.modules[y][x] = dark
	q.isFunc[y][x] = true
}

func (q *qrCode) drawFunctionPatterns() {
	for i := 0; i < q.size; i++ { // timing patterns
		q.setFunc(6, i, i%2 == 0)
		q.setFunc(i, 6, i%2 == 0)
	}
	q.drawFinder(3, 3)
	q.drawFinder(q.size-4, 3)
	q.drawFinder(3, q.size-4)
	pos := qrAlignmentPositions(q.version)
	n := len(pos)
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if (i == 0 && j == 0) || (i == 0 && j == n-1) || (i == n-1 && j == 0) {
				continue // overlaps a finder pattern
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					q.setFunc(pos[i]+dx, pos[j]+dy, max(abs(dx), abs(dy)) != 1)
				}
			}
		}
	}
	q.drawFormatBits(0) // reserves the format areas; redrawn after masking
	q.drawVersion()
}

func (q *qrCode) drawFinder(x, y int) {
	for dy := -4; dy <= 4; dy++ {
		for dx := -4; dx <= 4; dx++ {
			xx, yy := x+dx, y+dy
			if xx < 0 || xx >= q.size || yy < 0 || yy >= q.size {
				continue
			}
			d := max(abs(dx), abs(dy))
			q.setFunc(xx, yy, d != 2 && d != 4) // finder plus its light separator
		}
	}
}

// qrFormatBits returns the 15-bit format word (BCH(15,5), masked with 0x5412).
func qrFormatBits(mask int) int {
	data := qrFormatECLevelM<<3 | mask
	rem := data
	for i := 0; i < 10; i++ {
		rem = (rem << 1) ^ ((rem >> 9) * 0x537)
	}
	return (data<<10 | rem) ^ 0x5412
}

// qrVersionBits returns the 18-bit version word (BCH(18,6)), used from version 7.
func qrVersionBits(ver int) int {
	rem := ver
	for i := 0; i < 12; i++ {
		rem = (rem << 1) ^ ((rem >> 11) * 0x1F25)
	}
	return ver<<12 | rem
}

func bitAt(x, i int) bool { return (x>>uint(i))&1 != 0 }

func (q *qrCode) drawFormatBits(mask int) {
	bits := qrFormatBits(mask)
	for i := 0; i <= 5; i++ {
		q.setFunc(8, i, bitAt(bits, i))
	}
	q.setFunc(8, 7, bitAt(bits, 6))
	q.setFunc(8, 8, bitAt(bits, 7))
	q.setFunc(7, 8, bitAt(bits, 8))
	for i := 9; i < 15; i++ {
		q.setFunc(14-i, 8, bitAt(bits, i))
	}
	for i := 0; i < 8; i++ {
		q.setFunc(q.size-1-i, 8, bitAt(bits, i))
	}
	for i := 8; i < 15; i++ {
		q.setFunc(8, q.size-15+i, bitAt(bits, i))
	}
	q.setFunc(8, q.size-8, true) // the dark module
}

func (q *qrCode) drawVersion() {
	if q.version < 7 {
		return
	}
	bits := qrVersionBits(q.version)
	for i := 0; i < 18; i++ {
		a, b := q.size-11+i%3, i/3
		q.setFunc(a, b, bitAt(bits, i))
		q.setFunc(b, a, bitAt(bits, i))
	}
}

// drawCodewords places the final codeword sequence in the zigzag order.
func (q *qrCode) drawCodewords(data []byte) {
	i := 0
	for right := q.size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5 // skip the vertical timing column
		}
		for vert := 0; vert < q.size; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				y := vert
				if (right+1)&2 == 0 { // upward column pair
					y = q.size - 1 - vert
				}
				if !q.isFunc[y][x] && i < len(data)*8 {
					q.modules[y][x] = (data[i>>3]>>(7-uint(i&7)))&1 != 0
					i++
				}
				// Remaining modules are remainder bits and stay light (0).
			}
		}
	}
}

func qrMask(mask, x, y int) bool {
	switch mask {
	case 0:
		return (x+y)%2 == 0
	case 1:
		return y%2 == 0
	case 2:
		return x%3 == 0
	case 3:
		return (x+y)%3 == 0
	case 4:
		return (x/3+y/2)%2 == 0
	case 5:
		return x*y%2+x*y%3 == 0
	case 6:
		return (x*y%2+x*y%3)%2 == 0
	default:
		return ((x+y)%2+x*y%3)%2 == 0
	}
}

func (q *qrCode) applyMask(mask int) {
	for y := 0; y < q.size; y++ {
		for x := 0; x < q.size; x++ {
			if !q.isFunc[y][x] && qrMask(mask, x, y) {
				q.modules[y][x] = !q.modules[y][x]
			}
		}
	}
}

// penalty scores the symbol with the four ISO rules; the mask with the lowest score wins.
// Any mask yields a decodable symbol, so this only affects scan robustness.
func (q *qrCode) penalty() int {
	const n1, n2, n3, n4 = 3, 3, 40, 10
	result := 0
	line := make([]bool, q.size)
	for pass := 0; pass < 2; pass++ { // rows, then columns
		for a := 0; a < q.size; a++ {
			for b := 0; b < q.size; b++ {
				if pass == 0 {
					line[b] = q.modules[a][b]
				} else {
					line[b] = q.modules[b][a]
				}
			}
			run := 1
			for b := 1; b <= q.size; b++ {
				if b < q.size && line[b] == line[b-1] {
					run++
					continue
				}
				if run >= 5 {
					result += n1 + run - 5
				}
				run = 1
			}
			result += n3 * qrFinderLike(line)
		}
	}
	for y := 0; y < q.size-1; y++ {
		for x := 0; x < q.size-1; x++ {
			c := q.modules[y][x]
			if c == q.modules[y][x+1] && c == q.modules[y+1][x] && c == q.modules[y+1][x+1] {
				result += n2
			}
		}
	}
	dark := 0
	for _, row := range q.modules {
		for _, m := range row {
			if m {
				dark++
			}
		}
	}
	total := q.size * q.size
	k := (abs(dark*20-total*10)+total-1)/total - 1
	return result + k*n4
}

// qrFinderLike counts 1:1:3:1:1 patterns with four light modules on one side (modules outside
// the symbol count as light, as the quiet zone is).
func qrFinderLike(line []bool) int {
	at := func(i int) bool { return i >= 0 && i < len(line) && line[i] }
	core := []bool{true, false, true, true, true, false, true}
	count := 0
	for i := -4; i < len(line); i++ {
		match := true
		for k, want := range core {
			if at(i+k) != want {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		before, after := true, true
		for k := 1; k <= 4; k++ {
			if at(i - k) {
				before = false
			}
			if at(i + 6 + k) {
				after = false
			}
		}
		if before || after {
			count++
		}
	}
	return count
}

// ---------------- Reed–Solomon ----------------

func gfMul(x, y byte) byte {
	var z byte
	for i := 7; i >= 0; i-- {
		hi := z >> 7
		z <<= 1
		if hi != 0 {
			z ^= 0x1D
		}
		if (y>>uint(i))&1 != 0 {
			z ^= x
		}
	}
	return z
}

// rsDivisor returns the generator polynomial of the given degree (coefficients from the
// highest power down, the leading 1 omitted).
func rsDivisor(degree int) []byte {
	out := make([]byte, degree)
	out[degree-1] = 1
	root := byte(1)
	for i := 0; i < degree; i++ {
		for j := 0; j < degree; j++ {
			out[j] = gfMul(out[j], root)
			if j+1 < degree {
				out[j] ^= out[j+1]
			}
		}
		root = gfMul(root, 0x02)
	}
	return out
}

// rsRemainder computes the error-correction codewords of data.
func rsRemainder(data, divisor []byte) []byte {
	out := make([]byte, len(divisor))
	for _, b := range data {
		factor := b ^ out[0]
		copy(out, out[1:])
		out[len(out)-1] = 0
		for i := range out {
			out[i] ^= gfMul(divisor[i], factor)
		}
	}
	return out
}

// qrAddECCAndInterleave splits data into blocks, appends each block's ECC and interleaves.
func qrAddECCAndInterleave(data []byte, ver int) []byte {
	numBlocks, eccLen := qrNumBlocksM[ver], qrECCPerBlockM[ver]
	raw := qrRawDataModules(ver) / 8
	numShort := numBlocks - raw%numBlocks
	shortLen := raw / numBlocks
	div := rsDivisor(eccLen)
	blocks := make([][]byte, 0, numBlocks)
	k := 0
	for i := 0; i < numBlocks; i++ {
		datLen := shortLen - eccLen
		if i >= numShort {
			datLen++
		}
		dat := data[k : k+datLen]
		k += datLen
		block := append([]byte{}, dat...)
		if i < numShort {
			block = append(block, 0) // placeholder so all blocks have equal length
		}
		block = append(block, rsRemainder(dat, div)...)
		blocks = append(blocks, block)
	}
	out := make([]byte, 0, raw)
	for i := 0; i < len(blocks[0]); i++ {
		for j, b := range blocks {
			if i != shortLen-eccLen || j >= numShort {
				out = append(out, b[i])
			}
		}
	}
	return out
}

// ---------------- Rendering ----------------

// qrQuietZone is the light border in modules required by the standard.
const qrQuietZone = 4

// svgPath returns SVG path data drawing every dark module (one rectangle per horizontal run),
// offset by the quiet zone, and the total symbol size in modules including the quiet zone.
// The output contains only digits and path commands, so it is safe in any attribute.
func (q *qrCode) svgPath() (string, int) {
	var b strings.Builder
	for y := 0; y < q.size; y++ {
		for x := 0; x < q.size; {
			if !q.modules[y][x] {
				x++
				continue
			}
			start := x
			for x < q.size && q.modules[y][x] {
				x++
			}
			b.WriteByte('M')
			b.WriteString(strconv.Itoa(start + qrQuietZone))
			b.WriteByte(' ')
			b.WriteString(strconv.Itoa(y + qrQuietZone))
			b.WriteString("h")
			b.WriteString(strconv.Itoa(x - start))
			b.WriteString("v1h-")
			b.WriteString(strconv.Itoa(x - start))
			b.WriteString("z")
		}
	}
	return b.String(), q.size + 2*qrQuietZone
}

type bitBuffer []bool

func (bb *bitBuffer) append(v uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		*bb = append(*bb, (v>>uint(i))&1 != 0)
	}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
