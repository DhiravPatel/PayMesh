package adaptersdk

import (
	"strings"
	"time"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// ReferenceTime returns the creation time in a PayMesh reference (prefix_ULID). Expiry times counted
// from it, not from now, make a resend send the same bytes.
func ReferenceTime(ref string) (time.Time, bool) {
	_, id, ok := strings.Cut(ref, "_")
	if !ok || len(id) != 26 {
		return time.Time{}, false
	}
	var ms int64
	for i := 0; i < 10; i++ {
		d := strings.IndexByte(crockford, id[i])
		if d < 0 || (i == 0 && d > 7) {
			return time.Time{}, false
		}
		ms = ms<<5 | int64(d)
	}
	return time.UnixMilli(ms), true
}
