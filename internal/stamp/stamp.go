// Package stamp holds the timestamp type of API responses and event payloads: RFC 3339, UTC,
// always three fractional digits (04 §4.1). A plain time.Time renders in the server's local
// zone with anything from zero to nine fractional digits.
package stamp

import (
	"database/sql/driver"
	"fmt"
	"time"
)

// Layout is the wire format.
const Layout = "2006-01-02T15:04:05.000Z07:00"

// Time is a time.Time that renders in the wire format. It reads any RFC 3339 value and can be
// scanned from and written to a timestamptz column.
type Time struct{ time.Time }

// At wraps t.
func At(t time.Time) Time { return Time{t} }

// Ptr wraps an optional time.
func Ptr(t *time.Time) *Time {
	if t == nil {
		return nil
	}
	return &Time{*t}
}

// Std returns the optional time as the standard type.
func (t *Time) Std() *time.Time {
	if t == nil {
		return nil
	}
	return &t.Time
}

// Format renders t in the wire format.
func Format(t time.Time) string { return t.UTC().Format(Layout) }

// MarshalJSON implements json.Marshaler.
func (t Time) MarshalJSON() ([]byte, error) { return []byte(`"` + Format(t.Time) + `"`), nil }

// MarshalText implements encoding.TextMarshaler.
func (t Time) MarshalText() ([]byte, error) { return []byte(Format(t.Time)), nil }

// Scan implements sql.Scanner.
func (t *Time) Scan(src any) error {
	switch v := src.(type) {
	case time.Time:
		t.Time = v
		return nil
	case nil:
		t.Time = time.Time{}
		return nil
	}
	return fmt.Errorf("stamp: cannot scan %T", src)
}

// Value implements driver.Valuer.
func (t Time) Value() (driver.Value, error) { return t.Time, nil }
