package audit

import (
	"context"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// Rows of older versions hashed the zone of a link-local address, which is not stored. They verify,
// but a changed row does not pass when it is given such an address.
func TestLinkLocalZones(t *testing.T) {
	defer func(n int) { verifyPage = n }(verifyPage)
	verifyPage = 2
	d, ctx := testdb.New(t), context.Background()
	for i := range 5 {
		e := event(i)
		e.IP = "fe80::1%en0"
		if err := d.System(ctx, func(tx db.Tx) error { _, err := Write(ctx, tx, e); return err }); err != nil {
			t.Fatal(err)
		}
	}
	if res := verifyWith(t, d, VerifyOptions{}); !res.OK || res.Rows != 5 {
		t.Fatalf("%+v", res)
	}
	var f zoneFinder
	if !f.find("fe80::1", func(ip string) bool { return ip == "fe80::1%wlp2s0" }) || len(f.known) != 1 {
		t.Fatal("zone not found")
	}
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `ALTER TABLE audit_events DISABLE TRIGGER trg_audit_no_update; `+
			`UPDATE audit_events SET action='forged' WHERE seq=(SELECT max(seq) FROM audit_events)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if res := verifyWith(t, d, VerifyOptions{}); res.OK || len(res.Problems) != 1 {
		t.Fatalf("a forged row passed: %+v", res)
	}
}
