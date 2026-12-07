package webauthn

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
)

func unhex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("bad test hex %q: %v", s, err)
	}
	return b
}

// cborValid are mostly the examples of RFC 8949 Appendix A that WebAuthn can use.
var cborValid = []struct {
	in   string
	want any
}{
	{"00", int64(0)},
	{"17", int64(23)},
	{"1818", int64(24)},
	{"1903e8", int64(1000)},
	{"1a000f4240", int64(1000000)},
	{"1b000000e8d4a51000", int64(1000000000000)},
	{"1b7fffffffffffffff", int64(math.MaxInt64)},
	{"20", int64(-1)},
	{"26", int64(-7)},
	{"390100", int64(-257)},
	{"3903e7", int64(-1000)},
	{"3b7fffffffffffffff", int64(math.MinInt64)},
	{"1800", int64(0)}, // a head that is not minimal is accepted
	{"40", []byte{}},
	{"4401020304", []byte{1, 2, 3, 4}},
	{"60", ""},
	{"6449455446", "IETF"},
	{"62c3bc", "ü"},
	{"80", []any{}},
	{"8301820203820405", []any{int64(1), []any{int64(2), int64(3)}, []any{int64(4), int64(5)}}},
	{"a0", cborMap{}},
	{"a201020304", cborMap{int64(1): int64(2), int64(3): int64(4)}},
	{"a26161016162820203", cborMap{"a": int64(1), "b": []any{int64(2), int64(3)}}},
	{"a2010061310a", cborMap{int64(1): int64(0), "1": int64(10)}}, // 1 and "1" are different keys
	{"f4", false},
	{"f5", true},
	{"f6", nil},
}

var cborInvalid = []struct {
	name, in string
	want     error
}{
	{"empty", "", errCBORTruncated},
	{"missing 1-byte argument", "18", errCBORTruncated},
	{"missing 2-byte argument", "1900", errCBORTruncated},
	{"missing 4-byte argument", "1a000000", errCBORTruncated},
	{"missing 8-byte argument", "1b00000000000000", errCBORTruncated},
	{"short byte string", "4201", errCBORTruncated},
	{"short text string", "6261", errCBORTruncated},
	{"byte string of 2^64-1 bytes", "5bffffffffffffffff", errCBORTruncated},
	{"text string of 2^63 bytes", "7b8000000000000000", errCBORTruncated},
	{"array of 2^64-1 items", "9bffffffffffffffff", errCBORTruncated},
	{"map of 2^64-1 pairs", "bbffffffffffffffff", errCBORTruncated},
	{"map of 2^63 pairs", "bb8000000000000000", errCBORTruncated},
	{"short array", "8201", errCBORTruncated},
	{"map without its value", "a101", errCBORTruncated},
	{"unsigned integer above int64", "1b8000000000000000", errCBORRange},
	{"negative integer below int64", "3b8000000000000000", errCBORRange},
	{"reserved 28", "1c", errCBORReserved},
	{"reserved 29", "5d", errCBORReserved},
	{"reserved 30", "fe", errCBORReserved},
	{"indefinite byte string", "5f42010243030405ff", errCBORIndefinite},
	{"indefinite text string", "7f657374726561646d696e67ff", errCBORIndefinite},
	{"indefinite array", "9f0102ff", errCBORIndefinite},
	{"indefinite map", "bf6161019fffff", errCBORIndefinite},
	{"lone break", "ff", errCBORIndefinite},
	{"invalid UTF-8", "61ff", errCBORUTF8},
	{"tag", "c11a514b67b0", errCBORTag},
	{"undefined", "f7", errCBORSimple},
	{"simple value", "f0", errCBORSimple},
	{"two-byte simple value", "f8ff", errCBORSimple},
	{"two-byte false", "f814", errCBORSimple},
	{"half float", "f93c00", errCBORSimple},
	{"single float", "fa47c35000", errCBORSimple},
	{"double float", "fb3ff199999999999a", errCBORSimple},
	{"byte string key", "a1410100", errCBORMapKey},
	{"array key", "a18000", errCBORMapKey},
	{"map key that is a map", "a1a000", errCBORMapKey},
	{"null key", "a1f600", errCBORMapKey},
	{"boolean key", "a1f500", errCBORMapKey},
	{"duplicate integer key", "a201000100", errCBORDuplicate},
	{"duplicate key in another encoding", "a20100180100", errCBORDuplicate},
	{"duplicate text key", "a2616100616101", errCBORDuplicate},
	{"duplicate key in a nested map", "81a220002000", errCBORDuplicate},
	{"trailing byte", "0000", errCBORTrailing},
}

func TestCBORDecode(t *testing.T) {
	for _, c := range cborValid {
		got, err := cborDecode(unhex(t, c.in))
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s = %#v, %v; want %#v", c.in, got, err, c.want)
		}
	}
	for _, c := range cborInvalid {
		if got, err := cborDecode(unhex(t, c.in)); !errors.Is(err, c.want) {
			t.Errorf("%s (%s) = %#v, %v; want %v", c.name, c.in, got, err, c.want)
		}
	}
}

func TestCBORDecodeFirst(t *testing.T) {
	v, n, err := cborDecodeFirst(unhex(t, "a10102f5ff"))
	if err != nil || n != 3 || !reflect.DeepEqual(v, cborMap{int64(1): int64(2)}) {
		t.Fatalf("first item = %#v, %d bytes, %v", v, n, err)
	}
}

func TestCBORLimits(t *testing.T) {
	nested := func(head string, n int, tail string) []byte {
		return append(bytes.Repeat(unhex(t, head), n), unhex(t, tail)...)
	}
	array := func(n int) []byte { // array of n zeros
		return append([]byte{0x99, byte(n >> 8), byte(n)}, make([]byte, n)...)
	}
	byteString := func(total int) []byte { // one byte string item of total encoded bytes
		n := total - 5
		return append([]byte{0x5a, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}, make([]byte, n)...)
	}
	for _, c := range []struct {
		name string
		in   []byte
		want error
	}{
		{"deepest arrays", nested("81", maxCBORDepth, "00"), nil},
		{"one array too deep", nested("81", maxCBORDepth+1, "00"), errCBORTooDeep},
		{"deepest maps", nested("a100", maxCBORDepth, "00"), nil},
		{"one map too deep", nested("a100", maxCBORDepth+1, "00"), errCBORTooDeep},
		{"nesting bomb of arrays", nested("81", maxCBORSize-1, "00"), errCBORTooDeep},
		{"nesting bomb of maps", nested("a100", maxCBORSize/2-1, "00"), errCBORTooDeep},
		{"most items", array(maxCBORItems - 1), nil},
		{"one item too many", array(maxCBORItems), errCBORTooMany},
		{"too many pairs", append([]byte{0xb9, 0x04, 0x00}, make([]byte, 2048)...), errCBORTooMany},
		// Each inner array passes its own length check; the running total stops the decode.
		{"too many items across arrays", append([]byte{0x82}, append(array(1500), array(1500)...)...), errCBORTooMany},
		{"largest input", byteString(maxCBORSize), nil},
		{"input too large", byteString(maxCBORSize + 1), errCBORTooLarge},
	} {
		if _, err := cborDecode(c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

func TestDecodeBase64(t *testing.T) {
	for in, want := range map[string]string{
		"":         "",
		"-_8":      "\xfb\xff",
		"-_8=":     "\xfb\xff",
		"+/8":      "\xfb\xff",
		"+/8=":     "\xfb\xff",
		"AA":       "\x00",
		"AA==":     "\x00",
		"cGF5":     "pay",
		"cGF5bWU=": "payme",
	} {
		if got, ok := decodeBase64(in, 8); !ok || string(got) != want {
			t.Errorf("decodeBase64(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{
		"A", "AAAAA", "=", "==", "====", "A===", "AA=", "AAA==", "AAAA=", "AAAA====", "AA==AA==", "A=A=", // length and padding
		"AB", "AAB", // bits past the last byte are not zero
		"-/8", "+_8", // mixed alphabets
		"AA\n", "\nAA", "A\nA", "A\rA", " AA", "AA ", "A A", "A.A", "A%3D", "AA\x00", "éAA",
		strings.Repeat("A", 12), // 9 bytes
		strings.Repeat("A", 1<<20),
	} {
		if got, ok := decodeBase64(in, 8); ok {
			t.Errorf("decodeBase64(%.20q) = %q, want a refusal", in, got)
		}
	}
}

// FuzzCBORDecode: the decoder never panics, never reads past its input, and enforces its limits
// whatever the bytes are.
func FuzzCBORDecode(f *testing.F) {
	for _, c := range cborValid {
		f.Add(unhex(f, c.in))
	}
	for _, c := range cborInvalid {
		f.Add(unhex(f, c.in))
	}
	f.Add(bytes.Repeat([]byte{0x81}, 64))
	f.Fuzz(func(t *testing.T, data []byte) {
		v, n, err := cborDecodeFirst(data)
		if err != nil {
			return
		}
		if n < 1 || n > len(data) {
			t.Fatalf("decoded %d of %d bytes", n, len(data))
		}
		items, depth := measure(v)
		if items > maxCBORItems || depth > maxCBORDepth {
			t.Fatalf("decoded %d items, %d deep", items, depth)
		}
		again, err := cborDecode(data[:n])
		if err != nil || !reflect.DeepEqual(v, again) {
			t.Fatalf("the consumed bytes alone decode to %#v, %v; want %#v", again, err, v)
		}
	})
}

func measure(v any) (items, depth int) {
	items = 1
	add := func(e any) {
		n, d := measure(e)
		items += n
		depth = max(depth, d)
	}
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			add(e)
		}
		depth++
	case cborMap:
		for k, e := range v {
			add(k)
			add(e)
		}
		depth++
	}
	return items, depth
}
