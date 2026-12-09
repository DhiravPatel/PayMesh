package adapterplugin

import (
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// TestUnmarshalRefusesAValueBomb: a body within MaxBody made of many tiny values (here 13 million
// empty transactions in 40 MiB, gigabytes once decoded) is refused before it is decoded.
func TestUnmarshalRefusesAValueBomb(t *testing.T) {
	n := (MaxBody - 40) / 3
	bomb := []byte(`{"result":{"items":[` + strings.Repeat("{},", n) + `{}]}}`)
	var r Result[sdk.TxnPage]
	if err := Unmarshal(bomb, &r); err == nil || len(r.Result.Items) != 0 {
		t.Fatalf("a message of %d values must be refused (err %v, %d items decoded)", n, err, len(r.Result.Items))
	}
	// Brackets and commas inside strings are not values.
	s := `{"result":{"next_cursor":"` + strings.Repeat(`[{,\"`, maxValues) + `"}}`
	if err := Unmarshal([]byte(s), &r); err != nil {
		t.Fatalf("a long string is one value: %v", err)
	}
}

// TestLargePagesStillDecode: pages far larger than any provider's fit under the value limit.
func TestLargePagesStillDecode(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var page sdk.TxnPage
	for range 2000 {
		var rec sdk.TxnRecord
		fill(reflect.ValueOf(&rec).Elem(), r, 0)
		page.Items = append(page.Items, rec)
	}
	b, err := Marshal(Result[sdk.TxnPage]{Result: page})
	if err != nil {
		t.Fatal(err)
	}
	var got Result[sdk.TxnPage]
	if err := Unmarshal(b, &got); err != nil || len(got.Result.Items) != 2000 {
		t.Fatalf("a page of 2000 transactions (%d bytes): %v", len(b), err)
	}
}
