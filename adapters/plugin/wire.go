package adapterplugin

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode"
)

// The wire encoding of the adapter SDK types (docs/reference/plugin-protocol.md).
//
// Every exported field of an SDK struct is sent, whatever its Go JSON tag says: a plugin must
// see fields such as SavedToken.Token that the public API never shows. A field's wire name is
// its JSON tag name when it has one, otherwise its Go name in snake_case; a time.Duration is an
// integer number of milliseconds whose name ends in _ms. Times are RFC 3339 strings, byte slices
// base64. Zero values are left out and a missing field decodes to its zero value, so a peer
// built against an older contract minor simply does not see newer fields; unknown fields are
// ignored.

// maxDurationMS is the largest duration in milliseconds a time.Duration holds.
const maxDurationMS = int64(1<<63-1) / int64(time.Millisecond)

var (
	timeType     = reflect.TypeFor[time.Time]()
	durationType = reflect.TypeFor[time.Duration]()
)

type wireField struct {
	index    int
	name     string
	duration bool
}

var fieldCache sync.Map // reflect.Type → []wireField

// wireFields lists the fields of a struct type as they are sent. It panics on two fields with
// the same wire name, which TestWireNamesAreUnique rules out for every protocol type.
func wireFields(t reflect.Type) []wireField {
	if f, ok := fieldCache.Load(t); ok {
		fields, _ := f.([]wireField)
		return fields
	}
	var out []wireField
	seen := map[string]string{}
	for i := range t.NumField() {
		sf := t.Field(i)
		if !sf.IsExported() || !wireable(sf.Type) {
			continue
		}
		name := ""
		if tag, _, _ := strings.Cut(sf.Tag.Get("json"), ","); tag != "" && tag != "-" {
			name = tag
		} else {
			name = snake(sf.Name)
		}
		dur := sf.Type == durationType
		if dur {
			name += "_ms"
		}
		if other, dup := seen[name]; dup {
			panic(fmt.Sprintf("plugin wire: %s.%s and %s.%s both encode as %q", t, sf.Name, t, other, name))
		}
		seen[name] = sf.Name
		out = append(out, wireField{index: i, name: name, duration: dur})
	}
	fieldCache.Store(t, out)
	return out
}

// wireable leaves out what cannot cross a process boundary: functions, channels and interfaces
// other than any (a Connection's HTTP client, clock, logger and credential accessor are rebuilt
// by the receiving side).
func wireable(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return false
	case reflect.Interface:
		return t.NumMethod() == 0
	}
	return true
}

// snake converts a Go name to snake_case, keeping initialisms together: ProviderPaymentID →
// provider_payment_id, RRN → rrn, ThreeDS → three_ds.
func snake(name string) string {
	r := []rune(name)
	var b strings.Builder
	for i, c := range r {
		if unicode.IsUpper(c) && i > 0 {
			prevLower := unicode.IsLower(r[i-1]) || unicode.IsDigit(r[i-1])
			nextLower := i+1 < len(r) && unicode.IsLower(r[i+1])
			if prevLower || (unicode.IsUpper(r[i-1]) && nextLower) {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToLower(c))
	}
	return b.String()
}

// Marshal encodes v in the wire format.
func Marshal(v any) ([]byte, error) {
	tree, _ := encode(reflect.ValueOf(v))
	if tree == nil {
		return []byte("null"), nil
	}
	return json.Marshal(tree)
}

// encode turns v into a JSON-ready tree. ok is false for a zero value a struct field leaves out.
func encode(v reflect.Value) (any, bool) {
	if !v.IsValid() {
		return nil, false
	}
	t := v.Type()
	switch t {
	case timeType:
		tm, _ := v.Interface().(time.Time)
		if tm.IsZero() {
			return nil, false
		}
		return tm.UTC().Format(time.RFC3339Nano), true
	case durationType:
		d := time.Duration(v.Int())
		return d.Milliseconds(), d != 0
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return nil, false
		}
		out, _ := encode(v.Elem())
		if out == nil { // a pointer to a zero struct still says "present"
			out = map[string]any{}
		}
		return out, true
	case reflect.Interface:
		if v.IsNil() {
			return nil, false
		}
		return v.Interface(), true
	case reflect.Struct:
		obj := map[string]any{}
		for _, f := range wireFields(t) {
			if val, ok := encode(v.Field(f.index)); ok {
				obj[f.name] = val
			}
		}
		return obj, len(obj) > 0
	case reflect.Slice:
		if v.IsNil() {
			return nil, false
		}
		if t.Elem().Kind() == reflect.Uint8 {
			return base64.StdEncoding.EncodeToString(v.Bytes()), true
		}
		arr := make([]any, v.Len())
		for i := range v.Len() {
			arr[i], _ = encode(v.Index(i))
			if arr[i] == nil && v.Index(i).Kind() == reflect.Struct {
				arr[i] = map[string]any{}
			}
		}
		return arr, true
	case reflect.Map:
		if v.IsNil() {
			return nil, false
		}
		obj := make(map[string]any, v.Len())
		it := v.MapRange()
		for it.Next() {
			val, _ := encode(it.Value())
			if val == nil && it.Value().Kind() == reflect.Struct {
				val = map[string]any{}
			}
			obj[it.Key().String()] = val
		}
		return obj, true
	case reflect.String:
		return v.String(), v.Len() > 0
	case reflect.Bool:
		return v.Bool(), v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), v.Int() != 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint(), v.Uint() != 0
	case reflect.Float32, reflect.Float64:
		return v.Float(), v.Float() != 0
	}
	return nil, false
}

// maxValues bounds the objects, arrays and members of one message. A page of thousands of
// records is far below it; without it, MaxBody of empty objects ("{},{},…") would decode into
// gigabytes of structs.
const maxValues = 200_000

// Unmarshal decodes wire data into v, a non-nil pointer.
func Unmarshal(data []byte, v any) error {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("plugin wire: Unmarshal needs a non-nil pointer, not %T", v)
	}
	if !withinValues(data, maxValues) {
		return fmt.Errorf("plugin wire: the message has more than %d values", maxValues)
	}
	return decode(json.RawMessage(data), rv.Elem(), "")
}

// withinValues reports whether data holds at most limit values: it counts the brackets and commas
// outside strings, which is at least the number of objects, arrays and members.
func withinValues(data []byte, limit int) bool {
	n, inString, escaped := 0, false, false
	for _, c := range data {
		switch {
		case inString:
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == '{' || c == '[' || c == ',':
			if n++; n > limit {
				return false
			}
		}
	}
	return true
}

func decode(raw json.RawMessage, v reflect.Value, path string) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	t := v.Type()
	fail := func(err error) error {
		if path == "" {
			path = "(top)"
		}
		return fmt.Errorf("plugin wire: %s: %w", path, err)
	}
	switch t {
	case timeType:
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return fail(err)
		}
		tm, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return fail(err)
		}
		v.Set(reflect.ValueOf(tm))
		return nil
	case durationType:
		var ms int64
		if err := json.Unmarshal(raw, &ms); err != nil {
			return fail(err)
		}
		if ms > maxDurationMS || ms < -maxDurationMS { // would wrap around (a huge delay turning negative)
			return fail(fmt.Errorf("%d ms is out of range", ms))
		}
		v.SetInt(int64(time.Duration(ms) * time.Millisecond))
		return nil
	}
	switch v.Kind() {
	case reflect.Pointer:
		p := reflect.New(t.Elem())
		if err := decode(raw, p.Elem(), path); err != nil {
			return err
		}
		v.Set(p)
		return nil
	case reflect.Struct:
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return fail(err)
		}
		for _, f := range wireFields(t) {
			if r, ok := obj[f.name]; ok {
				if err := decode(r, v.Field(f.index), join(path, f.name)); err != nil {
					return err
				}
			}
		}
		return nil
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return fail(err)
			}
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				return fail(err)
			}
			v.SetBytes(b)
			return nil
		}
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err != nil {
			return fail(err)
		}
		s := reflect.MakeSlice(t, len(arr), len(arr))
		for i, r := range arr {
			if err := decode(r, s.Index(i), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
		v.Set(s)
		return nil
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return fail(fmt.Errorf("map key %s is not a string", t.Key()))
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return fail(err)
		}
		m := reflect.MakeMapWithSize(t, len(obj))
		for k, r := range obj {
			e := reflect.New(t.Elem()).Elem()
			if err := decode(r, e, join(path, k)); err != nil {
				return err
			}
			m.SetMapIndex(reflect.ValueOf(k).Convert(t.Key()), e)
		}
		v.Set(m)
		return nil
	}
	// Strings, numbers, booleans and any: the standard decoder, which refuses a wrong JSON type.
	p := reflect.New(t)
	if err := json.Unmarshal(raw, p.Interface()); err != nil {
		return fail(err)
	}
	v.Set(p.Elem())
	return nil
}

func join(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}
