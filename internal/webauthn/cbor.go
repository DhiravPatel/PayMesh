package webauthn

import (
	"errors"
	"math"
	"unicode/utf8"
)

// A minimal, strict CBOR decoder (RFC 8949) for attestation objects, COSE keys and
// authenticator extension outputs. It decodes only what WebAuthn needs: unsigned and negative
// integers that fit in an int64 (major types 0 and 1), byte and text strings (2 and 3), arrays
// (4), maps with integer or text keys (5), and the simple values false, true and null (7).
// Tags, floating-point numbers, undefined and other simple values are refused, and so are
// indefinite-length items (RFC 8949 §3.2), which WebAuthn's CTAP2 canonical encoding never
// uses. Every decode is bounded in size, nesting depth and item count, so a hostile input costs
// at most a few allocations of its own size.
//
// Decoded values are int64, []byte, string, bool, nil (null), []any and cborMap. Byte strings
// share the input's backing array; callers copy what they keep. Head arguments that are not
// minimally encoded are accepted: nothing in WebAuthn signs a re-encoding of a CBOR value (only
// raw authenticator data bytes are signed), so non-canonical heads cannot change what is
// verified.

const (
	// maxCBORSize bounds any CBOR input. Attestation objects are a few KB even with a
	// certificate chain.
	maxCBORSize = 64 << 10
	// maxCBORDepth bounds the nesting of arrays and maps. Attestation objects nest three deep.
	maxCBORDepth = 16
	// maxCBORItems bounds the number of data items (map keys and values count separately) in
	// one decode.
	maxCBORItems = 2048
)

// cborMap is a decoded CBOR map. Keys are int64 or string; duplicates are refused.
type cborMap map[any]any

var (
	errCBORTruncated  = errors.New("cbor: truncated input")
	errCBORTrailing   = errors.New("cbor: trailing bytes")
	errCBORTooLarge   = errors.New("cbor: input too large")
	errCBORTooDeep    = errors.New("cbor: nesting too deep")
	errCBORTooMany    = errors.New("cbor: too many items")
	errCBORIndefinite = errors.New("cbor: indefinite length is not supported")
	errCBORReserved   = errors.New("cbor: reserved additional information")
	errCBORRange      = errors.New("cbor: integer out of range")
	errCBORUTF8       = errors.New("cbor: text string is not valid UTF-8")
	errCBORTag        = errors.New("cbor: tags are not supported")
	errCBORSimple     = errors.New("cbor: unsupported simple value or float")
	errCBORMapKey     = errors.New("cbor: map key is neither an integer nor a text string")
	errCBORDuplicate  = errors.New("cbor: duplicate map key")
)

// cborDecode decodes exactly one data item: bytes after it are an error.
func cborDecode(data []byte) (any, error) {
	v, n, err := cborDecodeFirst(data)
	if err != nil {
		return nil, err
	}
	if n != len(data) {
		return nil, errCBORTrailing
	}
	return v, nil
}

// cborDecodeFirst decodes the first data item of data and returns it with the number of bytes it
// used. Attested credential data needs this: the COSE key is followed by extensions or nothing,
// and its length is known only by decoding it.
func cborDecodeFirst(data []byte) (any, int, error) {
	if len(data) > maxCBORSize {
		return nil, 0, errCBORTooLarge
	}
	d := cborDecoder{data: data}
	v, err := d.item(0)
	if err != nil {
		return nil, 0, err
	}
	return v, d.off, nil
}

type cborDecoder struct {
	data  []byte
	off   int
	items int
}

func (d *cborDecoder) remaining() int { return len(d.data) - d.off }

// head reads an initial byte and its argument (RFC 8949 §3). ai is the 5-bit additional
// information, which major type 7 needs to tell simple values from floats.
func (d *cborDecoder) head() (major, ai byte, arg uint64, err error) {
	if d.remaining() < 1 {
		return 0, 0, 0, errCBORTruncated
	}
	b := d.data[d.off]
	d.off++
	major, ai = b>>5, b&0x1f
	switch {
	case ai < 24:
		return major, ai, uint64(ai), nil
	case ai <= 27:
		n := 1 << (ai - 24) // 1, 2, 4 or 8 bytes
		if d.remaining() < n {
			return 0, 0, 0, errCBORTruncated
		}
		for _, c := range d.data[d.off : d.off+n] {
			arg = arg<<8 | uint64(c)
		}
		d.off += n
		return major, ai, arg, nil
	case ai == 31:
		return 0, 0, 0, errCBORIndefinite
	default:
		return 0, 0, 0, errCBORReserved
	}
}

func (d *cborDecoder) item(depth int) (any, error) {
	d.items++
	if d.items > maxCBORItems {
		return nil, errCBORTooMany
	}
	major, ai, arg, err := d.head()
	if err != nil {
		return nil, err
	}
	switch major {
	case 0:
		if arg > math.MaxInt64 {
			return nil, errCBORRange
		}
		return int64(arg), nil
	case 1:
		if arg > math.MaxInt64 {
			return nil, errCBORRange
		}
		return -1 - int64(arg), nil
	case 2, 3:
		if arg > uint64(d.remaining()) {
			return nil, errCBORTruncated
		}
		n := int(arg)
		b := d.data[d.off : d.off+n : d.off+n]
		d.off += n
		if major == 3 {
			if !utf8.Valid(b) {
				return nil, errCBORUTF8
			}
			return string(b), nil
		}
		return b, nil
	case 4:
		if depth >= maxCBORDepth {
			return nil, errCBORTooDeep
		}
		// Every element takes at least one byte and counts as an item, so a length beyond
		// either bound cannot be satisfied; checking first keeps the allocation honest.
		if arg > uint64(d.remaining()) {
			return nil, errCBORTruncated
		}
		if arg > uint64(maxCBORItems-d.items) {
			return nil, errCBORTooMany
		}
		arr := make([]any, 0, int(arg))
		for range int(arg) {
			v, err := d.item(depth + 1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		return arr, nil
	case 5:
		if depth >= maxCBORDepth {
			return nil, errCBORTooDeep
		}
		if arg > uint64(d.remaining())/2 {
			return nil, errCBORTruncated
		}
		if arg > uint64(maxCBORItems-d.items)/2 {
			return nil, errCBORTooMany
		}
		m := make(cborMap, int(arg))
		for range int(arg) {
			k, err := d.item(depth + 1)
			if err != nil {
				return nil, err
			}
			switch k.(type) {
			case int64, string:
			default:
				return nil, errCBORMapKey
			}
			if _, dup := m[k]; dup {
				return nil, errCBORDuplicate
			}
			v, err := d.item(depth + 1)
			if err != nil {
				return nil, err
			}
			m[k] = v
		}
		return m, nil
	case 6:
		return nil, errCBORTag
	default: // 7
		// Only the one-byte forms of false (20), true (21) and null (22). The two-byte form of
		// these values is not well-formed (RFC 8949 §3.3), and floats are not used by WebAuthn.
		switch ai {
		case 20:
			return false, nil
		case 21:
			return true, nil
		case 22:
			return nil, nil
		default:
			return nil, errCBORSimple
		}
	}
}

// Typed accessors for decoded maps. They report whether the key was present with the wanted type.

func (m cborMap) int(key any) (int64, bool) {
	v, ok := m[key].(int64)
	return v, ok
}

func (m cborMap) bytes(key any) ([]byte, bool) {
	v, ok := m[key].([]byte)
	return v, ok
}

func (m cborMap) text(key any) (string, bool) {
	v, ok := m[key].(string)
	return v, ok
}

func (m cborMap) cmap(key any) (cborMap, bool) {
	v, ok := m[key].(cborMap)
	return v, ok
}
