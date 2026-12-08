package stamp

import (
	"encoding/json"
	"testing"
	"time"
)

func TestWireFormat(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+1800)
	type doc struct {
		A Time  `json:"a"`
		B *Time `json:"b,omitempty"`
		C Time  `json:"c,omitzero"`
	}
	for in, want := range map[time.Time]string{
		time.Date(2026, 12, 1, 5, 30, 0, 0, ist):               `{"a":"2026-12-01T00:00:00.000Z"}`,
		time.Date(2026, 12, 1, 0, 0, 0, 123456789, time.UTC):   `{"a":"2026-12-01T00:00:00.123Z"}`,
		time.Date(2026, 12, 1, 0, 0, 0, 120_000_000, time.UTC): `{"a":"2026-12-01T00:00:00.120Z"}`,
	} {
		b, err := json.Marshal(doc{A: At(in)})
		if err != nil || string(b) != want {
			t.Errorf("%v: got %s (%v), want %s", in, b, err, want)
		}
	}
	var d doc
	if err := json.Unmarshal([]byte(`{"a":"2026-12-01T05:30:00.5+05:30"}`), &d); err != nil ||
		!d.A.Equal(time.Date(2026, 12, 1, 0, 0, 0, 500_000_000, time.UTC)) {
		t.Errorf("read back %v, %v", d.A, err)
	}
	if Ptr(nil) != nil || (*Time)(nil).Std() != nil {
		t.Error("nil must stay nil")
	}
}
