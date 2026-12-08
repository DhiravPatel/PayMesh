package payu

import (
	"math/big"
	"regexp"
	"strings"
)

// PayU field limits [Verified 2026-12-08: reference/addl_info-payment-apis,
// reference/refund_transaction_api].
const (
	txnidMaxLen       = 25 // txnid
	refundTokenMaxLen = 23 // cancel_refund_transaction var2
)

// Reference compaction.
//
// PayMesh references are `att_` / `rfd_` + a 26-character Crockford-base32 ULID (30 chars),
// longer than PayU's txnid (25) and refund token (23). A ULID is a 128-bit value, which fits in
// 22 base62 digits (62^22 > 2^128), so such a reference is encoded as one marker character
// ("A" = att, "R" = rfd) + 22 base62 digits = 23 characters. The encoding is reversible, so
// callbacks and status responses that only carry the txnid/token map back to our reference.
//
// Shorter references made of [A-Za-z0-9_-] pass through unchanged. A short reference that would
// itself decode as a compact value is rejected, so the mapping stays injective.

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var (
	plainRefRe   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	ulidRefRe    = regexp.MustCompile(`^(att|rfd)_([0-7][0-9A-HJKMNP-TV-Z]{25})$`)
	compactRefRe = regexp.MustCompile(`^[AR][0-9A-Za-z]{22}$`)
	max128       = new(big.Int).Lsh(big.NewInt(1), 128)
)

var markers = map[string]string{"att": "A", "rfd": "R"}
var prefixes = map[byte]string{'A': "att", 'R': "rfd"}

// compactRef maps a PayMesh reference to a PayU field value of at most limit characters.
func compactRef(ref string, limit int) (string, error) {
	if ref == "" {
		return "", badRequest("empty reference")
	}
	if expandRef(ref) != ref {
		return "", badRequest("reference collides with the compact reference encoding")
	}
	if len(ref) <= limit && plainRefRe.MatchString(ref) {
		return ref, nil
	}
	m := ulidRefRe.FindStringSubmatch(ref)
	if m == nil {
		return "", badRequest("reference must be ≤ %d characters of [A-Za-z0-9_-] or att_/rfd_ + ULID", limit)
	}
	n := new(big.Int)
	for i := 0; i < len(m[2]); i++ {
		n.Lsh(n, 5)
		n.Or(n, big.NewInt(int64(strings.IndexByte(crockford, m[2][i]))))
	}
	enc := n.Text(62)
	return markers[m[1]] + strings.Repeat("0", 22-len(enc)) + enc, nil
}

// expandRef reverses compactRef. Values that are not compact encodings are returned unchanged.
func expandRef(v string) string {
	if !compactRefRe.MatchString(v) {
		return v
	}
	n, ok := new(big.Int).SetString(v[1:], 62)
	if !ok || n.Cmp(max128) >= 0 {
		return v
	}
	var b [26]byte
	mask := big.NewInt(31)
	t := new(big.Int)
	for i := 25; i >= 0; i-- {
		b[i] = crockford[t.And(n, mask).Int64()]
		n.Rsh(n, 5)
	}
	return prefixes[v[0]] + "_" + string(b[:])
}
