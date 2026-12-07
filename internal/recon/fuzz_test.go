package recon

import "testing"

// FuzzParseCSV (REQ-SEC-006): uploaded provider reports are untrusted. Parsing never panics,
// and the report's counts agree with the records it returns.
func FuzzParseCSV(f *testing.F) {
	for _, s := range []string{
		"provider_payment_id,amount,currency,status,created_at\npay_1,2500.00,INR,captured,2026-12-01T10:00:00Z\n",
		"id;amount;currency\npay_1;1,00;INR\n",
		"\xef\xbb\xbfprovider_payment_id\tamount\tcurrency\npay_1\t-1\tINR\n",
		"provider_payment_id,amount,currency\n\"pay,1\",\"1\"\"0\",INR\n",
		"", "\n\n\n", "a,b,c\n1,2\n", "provider_payment_id,amount,currency\npay_1,99999999999999999999,INR\n",
		"provider_payment_id,amount,currency\n=cmd|' /C calc'!A0,1,INR\n", "\xff\xfe",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		recs, rep, err := ParseCSV(data)
		if err != nil {
			return
		}
		if rep == nil {
			t.Fatal("nil report without an error")
		}
		if rep.Accepted != len(recs) {
			t.Fatalf("report says %d accepted, %d records returned", rep.Accepted, len(recs))
		}
		if rep.Accepted+rep.Rejected != rep.Rows {
			t.Fatalf("rows %d != accepted %d + rejected %d", rep.Rows, rep.Accepted, rep.Rejected)
		}
		for _, r := range recs {
			if r == nil {
				t.Fatal("nil record")
			}
		}
	})
}
