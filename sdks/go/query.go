package paymesh

import (
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

// encodeQuery converts a params struct (fields tagged `query:"name"`) into URL
// values. Scalars encode as key=v, slices as key[]=v, maps and nested structs as
// key[sub]=v, time.Time as RFC 3339 UTC with milliseconds. Zero values and nil
// pointers are omitted. Anonymous (embedded) struct fields are flattened.
func encodeQuery(params any) url.Values {
	v := url.Values{}
	if params == nil {
		return v
	}
	rv := reflect.ValueOf(params)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return v
		}
		rv = rv.Elem()
	}
	if rv.Kind() == reflect.Struct {
		encodeStruct(v, "", rv)
	}
	return v
}

var timeType = reflect.TypeOf(time.Time{})

func encodeStruct(v url.Values, prefix string, rv reflect.Value) {
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		fv := rv.Field(i)
		if f.Anonymous {
			for fv.Kind() == reflect.Pointer {
				if fv.IsNil() {
					break
				}
				fv = fv.Elem()
			}
			if fv.Kind() == reflect.Struct {
				encodeStruct(v, prefix, fv)
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("query"), ",")
		if name == "" || name == "-" {
			continue
		}
		key := name
		if prefix != "" {
			key = prefix + "[" + name + "]"
		}
		encodeValue(v, key, fv)
	}
}

func encodeValue(v url.Values, key string, fv reflect.Value) {
	explicit := false // values reached through a pointer are sent even when zero
	for fv.Kind() == reflect.Pointer || fv.Kind() == reflect.Interface {
		if fv.IsNil() {
			return
		}
		explicit = true
		fv = fv.Elem()
	}
	if fv.Type() == timeType {
		t := fv.Interface().(time.Time)
		if !t.IsZero() {
			v.Add(key, t.UTC().Format("2006-01-02T15:04:05.000Z07:00"))
		}
		return
	}
	switch fv.Kind() {
	case reflect.String:
		if s := fv.String(); s != "" || explicit {
			v.Add(key, s)
		}
	case reflect.Bool:
		if fv.Bool() || explicit {
			v.Add(key, strconv.FormatBool(fv.Bool()))
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if fv.Int() != 0 || explicit {
			v.Add(key, strconv.FormatInt(fv.Int(), 10))
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if fv.Uint() != 0 || explicit {
			v.Add(key, strconv.FormatUint(fv.Uint(), 10))
		}
	case reflect.Float32, reflect.Float64:
		if fv.Float() != 0 || explicit {
			v.Add(key, strconv.FormatFloat(fv.Float(), 'f', -1, 64))
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < fv.Len(); i++ {
			encodeValue(v, key+"[]", fv.Index(i))
		}
	case reflect.Map:
		keys := fv.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
		for _, k := range keys {
			encodeValue(v, key+"["+k.String()+"]", fv.MapIndex(k))
		}
	case reflect.Struct:
		encodeStruct(v, key, fv)
	}
}

func isNilPtr(x any) bool {
	rv := reflect.ValueOf(x)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

func expandQuery(expand []string) url.Values {
	v := url.Values{}
	for _, e := range expand {
		v.Add("expand[]", e)
	}
	return v
}
