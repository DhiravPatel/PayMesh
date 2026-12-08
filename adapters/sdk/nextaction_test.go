package adaptersdk

import (
	"encoding/json"
	"testing"
	"time"
)

// The expiry of a next action has the format of every API timestamp, and is absent when the
// provider gave none.
func TestNextActionExpiryFormat(t *testing.T) {
	at := time.Date(2026, 12, 1, 15, 30, 0, 123456789, time.FixedZone("IST", 19800))
	for _, c := range []struct {
		v    any
		want any
	}{
		{UPIQRAction{ExpiresAt: at}, "2026-12-01T10:00:00.123Z"},
		{&UPICollectAction{ExpiresAt: at}, "2026-12-01T10:00:00.123Z"},
		{BankTransferAction{ExpiresAt: at}, "2026-12-01T10:00:00.123Z"},
		{UPIQRAction{}, nil}, {UPICollectAction{}, nil}, {BankTransferAction{}, nil},
	} {
		b, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil || m["expires_at"] != c.want {
			t.Errorf("%T: %s, want expires_at %v", c.v, b, c.want)
		}
	}
}
