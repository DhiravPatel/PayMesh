package webauthntest

import (
	"encoding/binary"
	"fmt"
)

// Pair is one entry of a Map.
type Pair struct{ Key, Value any }

// Map is a CBOR map that keeps its order and may repeat keys, so tests can encode malformed maps.
type Map []Pair

// Raw is a CBOR item that is already encoded.
type Raw []byte

// CBOR encodes v (int, int64, uint64, bool, nil, []byte, string, []any, Map or Raw) with
// definite lengths and minimal heads. It panics on other Go types, a mistake in the test.
func CBOR(v any) []byte { return appendCBOR(nil, v) }

func appendCBOR(b []byte, v any) []byte {
	switch v := v.(type) {
	case nil:
		return append(b, 0xf6)
	case bool:
		if v {
			return append(b, 0xf5)
		}
		return append(b, 0xf4)
	case int:
		return appendCBOR(b, int64(v))
	case int64:
		if v < 0 {
			return Head(b, 1, uint64(-1-v))
		}
		return Head(b, 0, uint64(v))
	case uint64:
		return Head(b, 0, v)
	case []byte:
		return append(Head(b, 2, uint64(len(v))), v...)
	case string:
		return append(Head(b, 3, uint64(len(v))), v...)
	case []any:
		b = Head(b, 4, uint64(len(v)))
		for _, e := range v {
			b = appendCBOR(b, e)
		}
		return b
	case Map:
		b = Head(b, 5, uint64(len(v)))
		for _, p := range v {
			b = appendCBOR(appendCBOR(b, p.Key), p.Value)
		}
		return b
	case Raw:
		return append(b, v...)
	default:
		panic(fmt.Sprintf("webauthntest: cannot encode %T as CBOR", v))
	}
}

// Head appends a CBOR head (major type and argument) in its shortest form.
func Head(b []byte, major byte, arg uint64) []byte {
	m := major << 5
	switch {
	case arg < 24:
		return append(b, m|byte(arg))
	case arg <= 0xff:
		return append(b, m|24, byte(arg))
	case arg <= 0xffff:
		return binary.BigEndian.AppendUint16(append(b, m|25), uint16(arg))
	case arg <= 0xffffffff:
		return binary.BigEndian.AppendUint32(append(b, m|26), uint32(arg))
	default:
		return binary.BigEndian.AppendUint64(append(b, m|27), arg)
	}
}
