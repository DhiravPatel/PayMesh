package adapterplugin

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// wireTypes are the values that cross the process boundary: every request and result of the
// protocol.
var wireTypes = []any{
	GetInfoResponse{}, Error{}, Empty{}, SettlementItemsRequest{}, Observations{},
	Call[Empty]{}, Call[sdk.CreatePaymentRequest]{}, Call[sdk.PaymentRef]{}, Call[sdk.CreateRefundRequest]{},
	Call[sdk.RefundRef]{}, Call[sdk.WebhookInput]{}, Call[sdk.VerifiedWebhook]{}, Call[sdk.CaptureRequest]{},
	Call[sdk.VoidRequest]{}, Call[sdk.CreateMandateRequest]{}, Call[sdk.MandateRef]{}, Call[sdk.ExecuteMandateRequest]{},
	Call[sdk.SettlementQuery]{}, Call[SettlementItemsRequest]{}, Call[sdk.TxnQuery]{}, Call[sdk.DisputeRef]{},
	Call[sdk.EvidenceRequest]{}, Call[sdk.DisputeQuery]{}, Call[sdk.SavedMethodRef]{}, Call[FetchReportRequest]{},
	Result[sdk.Capabilities]{}, Result[sdk.PaymentObservation]{}, Result[sdk.RefundObservation]{},
	Result[sdk.VerifiedWebhook]{}, Result[Observations]{}, Result[sdk.MandateObservation]{}, Result[sdk.SettlementPage]{},
	Result[sdk.SettlementItemPage]{}, Result[sdk.TxnPage]{}, Result[sdk.DisputeObservation]{}, Result[sdk.DisputePage]{},
	Result[GetInfoResponse]{}, Result[DefenseReasonsResponse]{}, Result[FetchReportResponse]{},
}

// fill sets every field reachable from v to a non-zero value, so that a field the codec drops
// shows up as a difference.
func fill(v reflect.Value, r *rand.Rand, depth int) {
	t := v.Type()
	switch t {
	case timeType:
		v.Set(reflect.ValueOf(time.Unix(r.Int64N(4e9)+1, r.Int64N(1e9)).UTC()))
		return
	case durationType:
		v.SetInt(int64(time.Duration(r.Int64N(1e6)+1) * time.Millisecond))
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if depth > 6 {
			return
		}
		p := reflect.New(t.Elem())
		fill(p.Elem(), r, depth+1)
		v.Set(p)
	case reflect.Struct:
		for _, f := range wireFields(t) {
			fill(v.Field(f.index), r, depth+1)
		}
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			v.SetBytes([]byte(fmt.Sprintf("bytes-%d\x00\xff", r.IntN(100))))
			return
		}
		if depth > 6 {
			return
		}
		s := reflect.MakeSlice(t, 2, 2)
		for i := range 2 {
			fill(s.Index(i), r, depth+1)
		}
		v.Set(s)
	case reflect.Map:
		if depth > 6 {
			return
		}
		m := reflect.MakeMap(t)
		for i := range 2 {
			k := reflect.New(t.Key()).Elem()
			k.SetString(fmt.Sprintf("key_%d_%d", i, r.IntN(1000)))
			e := reflect.New(t.Elem()).Elem()
			fill(e, r, depth+1)
			m.SetMapIndex(k, e)
		}
		v.Set(m)
	case reflect.Interface:
		v.Set(reflect.ValueOf(map[string]any{"k": fmt.Sprint("v", r.IntN(9)), "nested": []any{"a", true}}))
	case reflect.String:
		v.SetString(fmt.Sprintf("s-%d-é\"<>", r.IntN(1000)))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(r.Int64N(100) + 1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(r.Uint64N(100) + 1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(float64(r.IntN(1000)+1) / 4)
	}
}

func TestWireRoundTripKeepsEveryField(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, typ := range wireTypes {
		for range 5 {
			in := reflect.New(reflect.TypeOf(typ))
			fill(in.Elem(), r, 0)
			b, err := Marshal(in.Elem().Interface())
			if err != nil {
				t.Fatalf("%T: %v", typ, err)
			}
			out := reflect.New(reflect.TypeOf(typ))
			if err := Unmarshal(b, out.Interface()); err != nil {
				t.Fatalf("%T: %v\n%s", typ, err, b)
			}
			if !reflect.DeepEqual(in.Elem().Interface(), out.Elem().Interface()) {
				t.Fatalf("%T changed on the wire:\n in: %+v\nout: %+v\nwire: %s", typ, in.Elem().Interface(), out.Elem().Interface(), b)
			}
		}
	}
}

func TestWireZeroValuesAndPresence(t *testing.T) {
	// A pointer to a zero struct is "present" (Capabilities.Mandates non-nil means mandates are
	// supported) and empty slices stay empty, not nil.
	in := sdk.Capabilities{Mandates: &sdk.MandateCaps{}, Currencies: []string{}}
	b, err := Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out sdk.Capabilities
	if err := Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Mandates == nil || out.Currencies == nil || len(out.Currencies) != 0 || out.Settlement != nil {
		t.Fatalf("presence lost: %s → %+v", b, out)
	}
	if string(b) != `{"currencies":[],"mandates":{}}` {
		t.Fatalf("zero values sent: %s", b)
	}
}

func TestWireNames(t *testing.T) {
	cases := map[string]string{"ProviderPaymentID": "provider_payment_id", "RRN": "rrn", "ThreeDS": "three_ds",
		"URL": "url", "HTTPStatus": "http_status", "ID": "id", "OffSession": "off_session", "Line1": "line1"}
	for in, want := range cases {
		if got := snake(in); got != want {
			t.Errorf("snake(%q) = %q, want %q", in, got, want)
		}
	}
	b, _ := Marshal(Error{RetryAfter: 1500 * time.Millisecond, ProviderHTTPStatus: 502})
	if string(b) != `{"provider_http_status":502,"retry_after_ms":1500}` {
		t.Fatalf("got %s", b)
	}
	b, _ = Marshal(sdk.SavedToken{Token: "tok", ProviderCustomerID: "cus"})
	if !strings.Contains(string(b), `"token":"tok"`) || !strings.Contains(string(b), `"provider_customer_id":"cus"`) {
		t.Fatalf("fields hidden from the public JSON must still cross the wire: %s", b)
	}
}

func TestWireRefusesWrongTypes(t *testing.T) {
	for _, bad := range []string{`{"amount":{"amount":"12"}}`, `{"expires_at":"yesterday"}`, `{"metadata":[1]}`, `[]`} {
		var req sdk.CreatePaymentRequest
		if err := Unmarshal([]byte(bad), &req); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	var req sdk.CreatePaymentRequest
	if err := Unmarshal([]byte(`{"description":"x","unknown_field":{"a":1}}`), &req); err != nil || req.Description != "x" {
		t.Fatalf("unknown fields must be ignored: %v", err)
	}
}

func FuzzWireUnmarshal(f *testing.F) {
	f.Add([]byte(`{"connection":{"id":"c"},"request":{"amount":{"amount":100,"currency":"INR"}}}`))
	f.Add([]byte(`{"result":{"observations":[{"kind":"payment","payment":{"state":"succeeded"}}]}}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		var c Call[sdk.CreatePaymentRequest]
		_ = Unmarshal(b, &c)
		var r Result[Observations]
		_ = Unmarshal(b, &r)
	})
}

func BenchmarkWireCreatePayment(b *testing.B) {
	r := rand.New(rand.NewPCG(5, 6))
	var call Call[sdk.CreatePaymentRequest]
	fill(reflect.ValueOf(&call).Elem(), r, 0)
	var res Result[sdk.PaymentObservation]
	fill(reflect.ValueOf(&res).Elem(), r, 0)
	b.ResetTimer()
	for b.Loop() {
		in, _ := Marshal(call)
		var c Call[sdk.CreatePaymentRequest]
		_ = Unmarshal(in, &c)
		out, _ := Marshal(res)
		var o Result[sdk.PaymentObservation]
		_ = Unmarshal(out, &o)
	}
}
