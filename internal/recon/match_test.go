package recon

import (
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/routing"
)

func i64(v int64) *int64 { return &v }

func TestParseCSV(t *testing.T) {
	data := "\xef\xbb\xbfTransaction ID;Type;Reference;Payment-ID;Gross;Currency;Fee;GST;Status;Date\n" +
		"t1;payment;ref_1;pay_1;2500.00;inr;50.00;9.00;captured;2026-12-01 10:00:00\n" +
		"t2;refund;ref_r;;1000;INR;;;processed;2026-12-01\n" +
		"t3;payment;;;100;INR;;;success;2026-12-01\n" + // no reference: rejected (never amount-only)
		"t4;payment;ref_4;;12.345;INR;;;success;2026-12-01\n" + // too many decimals
		"t5;payment;ref_5;;1;XXQ;;;success;2026-12-01\n" + // bad currency
		"t6;payment;ref_6;;1;INR;;;weird;2026-12-01\n" + // unknown status
		"t1;payment;ref_1;pay_1;2500.00;INR;;;captured;2026-12-01\n" + // duplicate id
		";;;;;;;;;\n" + // blank
		"t7;chargeback;;pay_1;-2500;INR;;;;2026-12-02T08:00:00Z\n"
	recs, rep, err := ParseCSV([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rows != 8 || rep.Accepted != 3 || rep.Rejected != 5 || len(rep.Errors) != 5 {
		t.Fatalf("report %+v", rep)
	}
	if rep.Errors[0].Line != 4 || !strings.Contains(rep.Errors[0].Message, "provider_reference") {
		t.Fatalf("first error %+v", rep.Errors[0])
	}
	r := recs[0]
	if r.SourceKey != "t1" || r.Kind != "payment" || r.ProviderReference != "ref_1" || r.ProviderPaymentID != "pay_1" ||
		r.Amount != 250000 || r.Currency != "INR" || *r.Fee != 5000 || *r.Tax != 900 || r.State != string(sdk.AttemptSucceeded) ||
		r.OccurredAt.Format(time.RFC3339) != "2026-12-01T10:00:00Z" || r.Source != SourceProviderTxn {
		t.Fatalf("record 1 %+v", r)
	}
	if recs[1].Kind != "refund" || recs[1].Amount != 1000 || recs[1].State != string(sdk.RefundSucceeded) || recs[1].Fee != nil {
		t.Fatalf("record 2 %+v", recs[1])
	}
	if recs[2].Kind != "chargeback" || recs[2].Amount != 2500 || recs[2].State != "" {
		t.Fatalf("record 3 %+v", recs[2])
	}

	// Rows without an id are keyed by content: the same file parses to the same keys.
	noID := "reference,amount,currency,status\nref_a,100,INR,success\nref_b,200,INR,failed\n"
	a, _, err := ParseCSV([]byte(noID))
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := ParseCSV([]byte(noID))
	if len(a) != 2 || a[0].SourceKey != b[0].SourceKey || a[0].SourceKey == a[1].SourceKey || !strings.HasPrefix(a[0].SourceKey, "row:") {
		t.Fatalf("content keys %q %q", a[0].SourceKey, a[1].SourceKey)
	}
	if a[1].State != string(sdk.AttemptFailed) {
		t.Fatalf("state %q", a[1].State)
	}

	for name, bad := range map[string]string{
		"no amount":    "reference,currency\nr,INR\n",
		"no currency":  "reference,amount\nr,1\n",
		"no reference": "amount,currency,status\n1,INR,success\n",
		"not utf8":     "reference,amount,currency\n\xff,1,INR\n",
	} {
		if _, _, err := ParseCSV([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// Tab delimited, JPY has no minor unit.
	recs, rep, err = ParseCSV([]byte("reference\tamount\tcurrency\nr1\t1500\tJPY\n"))
	if err != nil || rep.Accepted != 1 || recs[0].Amount != 1500 {
		t.Fatalf("tsv: %v %+v", err, rep)
	}
}

func TestTolerance(t *testing.T) {
	// TST-RCN-005: |actual − estimated| ≤ abs + floor(|estimated|×bps/10000), exact at the boundary.
	tol := Tolerance{Abs: 1, BPS: 50} // 1 minor unit + 0.5%
	cases := []struct {
		actual, est int64
		exceeded    bool
	}{
		{1000, 1000, false},
		{1006, 1000, false}, // 1 + floor(1000×50/10000)=5 → 6 allowed
		{1007, 1000, true},
		{994, 1000, false},
		{993, 1000, true},
		{1, 0, false},
		{2, 0, true},
		{2009, 1999, false}, // 1 + floor(1999×50/10000)=1+9 → 10 allowed (floor, not round)
		{2010, 1999, true},
		{-6, 0, true}, // refunds of fees: magnitudes compared
	}
	for _, c := range cases {
		if got := tol.Exceeded(c.actual, c.est); got != c.exceeded {
			t.Errorf("Exceeded(%d, %d) = %v, want %v", c.actual, c.est, got, c.exceeded)
		}
	}
	if (Tolerance{}).Exceeded(5, 5) || !(Tolerance{}).Exceeded(6, 5) {
		t.Fatal("zero tolerance")
	}
	// No overflow on extreme values.
	if mulDivFloor(1<<62, 1<<40, 3) != 1<<63-1 || mulDivFloor(1<<40, 10000, 10000) != 1<<40 {
		t.Fatal("mulDivFloor")
	}
}

func TestMatch(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	day := now.Add(-48 * time.Hour)
	old := now.Add(-10 * 24 * time.Hour)
	fees := []routing.FeeRule{{Method: sdk.MethodUPI, PercentBPS: 200, Fixed: 0}} // 2%
	succ, fail, proc := string(sdk.AttemptSucceeded), string(sdk.AttemptFailed), string(sdk.AttemptProcessing)

	att := func(id, ref, pid, status string, amount int64) *Attempt {
		return &Attempt{ID: id, PaymentID: "pay_" + id, ProviderReference: ref, ProviderPaymentID: pid, Status: status, Amount: amount,
			Currency: "INR", Method: string(sdk.MethodUPI)}
	}
	rec := func(id int64, ref, pid, state string, amount int64) *Record {
		return &Record{ID: id, Kind: "payment", ProviderReference: ref, ProviderPaymentID: pid, State: state, Amount: amount,
			Currency: "INR", OccurredAt: &day, SettledAt: &day}
	}
	type tc struct {
		name    string
		atts    []*Attempt
		recs    []*Record
		outcome string
		subject string
		auto    bool
		mutate  func(m *Matcher)
	}
	cases := []tc{
		{name: "matched by reference", atts: []*Attempt{att("a1", "ref1", "", succ, 1000)},
			recs: []*Record{rec(1, "ref1", "", succ, 1000)}, outcome: OutcomeMatched, subject: "att:a1"},
		{name: "matched by provider id", atts: []*Attempt{att("a1", "ref1", "p1", succ, 1000)},
			recs: []*Record{rec(1, "", "p1", succ, 1000)}, outcome: OutcomeMatched, subject: "att:a1"},
		{name: "reference wins over provider id", atts: []*Attempt{att("a1", "ref1", "p1", succ, 1000), att("a2", "ref2", "p2", succ, 1000)},
			recs: []*Record{rec(1, "ref2", "p1", succ, 1000)}, outcome: OutcomeMatched, subject: "att:a2"},
		// TST-RCN-004: same amount, same day, no reference → never matched.
		{name: "amount-only coincidence", atts: []*Attempt{att("a1", "ref1", "p1", succ, 1000), att("a2", "ref2", "p2", succ, 1000)},
			recs: []*Record{rec(7, "other", "px", succ, 1000)}, outcome: OutcomeMissingInPayMesh, subject: "rec:7"},
		{name: "amount mismatch", atts: []*Attempt{att("a1", "ref1", "", succ, 1000)},
			recs: []*Record{rec(1, "ref1", "", succ, 900)}, outcome: OutcomeAmountMismatch},
		{name: "captured amount is expected", atts: []*Attempt{func() *Attempt { a := att("a1", "ref1", "", succ, 1000); a.AmountCaptured = 900; return a }()},
			recs: []*Record{rec(1, "ref1", "", succ, 900)}, outcome: OutcomeMatched},
		{name: "failed record ignores amount", atts: []*Attempt{att("a1", "ref1", "", fail, 1000)},
			recs: []*Record{rec(1, "ref1", "", fail, 0)}, outcome: OutcomeMatched},
		{name: "currency mismatch", atts: []*Attempt{att("a1", "ref1", "", succ, 1000)},
			recs: []*Record{func() *Record { r := rec(1, "ref1", "", succ, 1000); r.Currency = "USD"; return r }()}, outcome: OutcomeCurrencyMismatch},
		// TST-RCN-002: unknown attempt resolved by the provider's record, both variants.
		{name: "unknown resolved to success", atts: []*Attempt{att("a1", "ref1", "", "unknown", 1000)},
			recs: []*Record{rec(1, "ref1", "", succ, 1000)}, outcome: OutcomeStatusMismatch, auto: true},
		{name: "unknown resolved to failure", atts: []*Attempt{att("a1", "ref1", "", "unknown", 1000)},
			recs: []*Record{rec(1, "ref1", "", fail, 1000)}, outcome: OutcomeStatusMismatch, auto: true},
		// TST-RCN-003: late success after failure.
		{name: "late success", atts: []*Attempt{att("a1", "ref1", "", fail, 1000)},
			recs: []*Record{rec(1, "ref1", "", succ, 1000)}, outcome: OutcomeStatusMismatch, auto: true},
		{name: "provider failure for PayMesh success is manual", atts: []*Attempt{att("a1", "ref1", "", succ, 1000)},
			recs: []*Record{rec(1, "ref1", "", fail, 1000)}, outcome: OutcomeStatusMismatch},
		{name: "both pending", atts: []*Attempt{att("a1", "ref1", "", proc, 1000)},
			recs: []*Record{rec(1, "ref1", "", proc, 1000)}, outcome: OutcomeMatched},
		{name: "duplicate success", atts: []*Attempt{att("a1", "ref1", "p1", succ, 1000)},
			recs: []*Record{rec(1, "ref1", "p1", succ, 1000), rec(2, "", "p1", succ, 1000)}, outcome: OutcomeDuplicate},
		{name: "failed try then success is not duplicate", atts: []*Attempt{att("a1", "ref1", "p1", succ, 1000)},
			recs: []*Record{rec(1, "ref1", "p1", fail, 1000), rec(2, "", "p1", succ, 1000)}, outcome: OutcomeMatched},
		{name: "fee within tolerance", atts: []*Attempt{att("a1", "ref1", "", succ, 10000)},
			recs: []*Record{func() *Record { r := rec(1, "ref1", "", succ, 10000); r.Fee = i64(201); return r }()}, outcome: OutcomeMatched},
		{name: "fee mismatch", atts: []*Attempt{att("a1", "ref1", "", succ, 10000)},
			recs: []*Record{func() *Record { r := rec(1, "ref1", "", succ, 10000); r.Fee = i64(202); return r }()}, outcome: OutcomeFeeMismatch},
		{name: "fee includes tax", atts: []*Attempt{att("a1", "ref1", "", succ, 10000)},
			recs: []*Record{func() *Record { r := rec(1, "ref1", "", succ, 10000); r.Fee, r.Tax = i64(150), i64(50); return r }()}, outcome: OutcomeMatched},
		{name: "unsettled overdue", atts: []*Attempt{att("a1", "ref1", "p1", succ, 1000)},
			recs:    []*Record{func() *Record { r := rec(1, "ref1", "p1", succ, 1000); r.SettledAt, r.OccurredAt = nil, &old; return r }()},
			outcome: OutcomeUnsettledOverdue, mutate: func(m *Matcher) { m.SettlementReported = true }},
		{name: "settled via settlement report", atts: []*Attempt{att("a1", "ref1", "p1", succ, 1000)},
			recs:    []*Record{func() *Record { r := rec(1, "ref1", "p1", succ, 1000); r.SettledAt, r.OccurredAt = nil, &old; return r }()},
			outcome: OutcomeMatched, mutate: func(m *Matcher) { m.SettlementReported, m.Settled = true, map[string]bool{"p1": true} }},
		{name: "no settlement data at all is not overdue", atts: []*Attempt{att("a1", "ref1", "p1", succ, 1000)},
			recs:    []*Record{func() *Record { r := rec(1, "ref1", "p1", succ, 1000); r.SettledAt, r.OccurredAt = nil, &old; return r }()},
			outcome: OutcomeMatched},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := &Matcher{Fees: fees, Tolerance: Tolerance{Abs: 1}, UnsettledAfter: 7 * 24 * time.Hour, Now: now}
			if c.mutate != nil {
				c.mutate(m)
			}
			res := m.Match(c.recs, NewIndex(c.atts, nil))
			if len(res) != 1 {
				t.Fatalf("got %d results: %+v", len(res), res)
			}
			r := res[0]
			if r.Outcome != c.outcome {
				t.Fatalf("outcome %s (%s), want %s", r.Outcome, r.Reason, c.outcome)
			}
			if c.subject != "" && r.Subject != c.subject {
				t.Fatalf("subject %s, want %s", r.Subject, c.subject)
			}
			if (r.Auto != nil) != c.auto {
				t.Fatalf("auto = %v, want %v", r.Auto != nil, c.auto)
			}
		})
	}
}

func TestMatchRefunds(t *testing.T) {
	succ, proc := string(sdk.RefundSucceeded), string(sdk.RefundProcessing)
	rf := &Refund{ID: "rfd_1", ProviderReference: "rref", ProviderRefundID: "pr1", Status: proc, Amount: 500, Currency: "INR"}
	m := &Matcher{}
	r := m.Match([]*Record{{ID: 1, Kind: "refund", ProviderRefundID: "pr1", State: succ, Amount: 500, Currency: "INR"}},
		NewIndex(nil, []*Refund{rf}))
	if r[0].Outcome != OutcomeRefundMismatch || r[0].Auto == nil || r[0].Subject != "rfd:rfd_1" {
		t.Fatalf("pending refund now succeeded: %+v", r[0])
	}
	r = m.Match([]*Record{{ID: 1, Kind: "refund", ProviderReference: "rref", State: succ, Amount: 400, Currency: "INR"}},
		NewIndex(nil, []*Refund{rf}))
	if r[0].Outcome != OutcomeRefundMismatch || r[0].Auto != nil || *r[0].AmountDifference != -100 {
		t.Fatalf("amount differs: %+v", r[0])
	}
	done := *rf
	done.Status = succ
	r = m.Match([]*Record{{ID: 1, Kind: "refund", ProviderReference: "rref", State: succ, Amount: 500, Currency: "INR"}},
		NewIndex(nil, []*Refund{&done}))
	if r[0].Outcome != OutcomeMatched {
		t.Fatalf("matched refund: %+v", r[0])
	}
	r = m.Match([]*Record{{ID: 9, Kind: "refund", ProviderRefundID: "nope", State: succ, Amount: 500, Currency: "INR"}},
		NewIndex(nil, []*Refund{rf}))
	if r[0].Outcome != OutcomeMissingInPayMesh {
		t.Fatalf("unknown refund: %+v", r[0])
	}
	// Chargebacks and fees are not matched individually.
	if r := m.Match([]*Record{{ID: 3, Kind: "chargeback", ProviderPaymentID: "p"}}, NewIndex(nil, nil)); len(r) != 0 {
		t.Fatalf("chargeback produced %+v", r)
	}
}

func TestCheckSettlements(t *testing.T) {
	// TST-RCN-010: net mismatch classified, never auto-resolved.
	payout := &Record{ID: 1, Kind: "payout", SettlementID: "s1", Amount: 9700, Net: i64(9700), Currency: "INR"}
	items := map[string][]*Record{"s1": {
		{Kind: "payment", Amount: 10000, Net: i64(9800)},
		{Kind: "refund", Amount: 100},
	}}
	r := CheckSettlements([]*Record{payout}, items)
	if r[0].Outcome != OutcomeMatched {
		t.Fatalf("balanced payout: %+v", r[0])
	}
	payout.Net = i64(9600)
	r = CheckSettlements([]*Record{payout}, items)
	if r[0].Outcome != OutcomeSettlementMismatch || *r[0].AmountDifference != -100 || r[0].Auto != nil {
		t.Fatalf("unbalanced payout: %+v", r[0])
	}
}

func TestMissingAtProvider(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	recent, old := now.Add(-time.Hour), now.Add(-72*time.Hour)
	out, pending := MissingAtProvider([]*Attempt{{ID: "a1", CompletedAt: &recent, Amount: 5}, {ID: "a2", CompletedAt: &old, Amount: 7}},
		now, 48*time.Hour)
	if pending != 1 || len(out) != 1 || out[0].Subject != "att:a2" || out[0].Outcome != OutcomeMissingAtProvider || out[0].Amount != 7 {
		t.Fatalf("got %+v pending %d", out, pending)
	}
}

func TestSchedule(t *testing.T) {
	for in, want := range map[string]int{"06:00": 360, "0:05": 5, "23:59": 1439} {
		if got, ok := parseLocalTime(in); !ok || got != want {
			t.Errorf("parseLocalTime(%q) = %d, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "24:00", "6", "aa:bb", "12:60"} {
		if _, ok := parseLocalTime(in); ok {
			t.Errorf("parseLocalTime(%q) accepted", in)
		}
	}
	if got := localTimeSetting([]byte(`{"reconciliation_local_time":"07:30"}`)); got != 450 {
		t.Errorf("setting = %d", got)
	}
	if got := localTimeSetting([]byte(`{}`)); got != 360 {
		t.Errorf("default = %d", got)
	}
	ist, _ := time.LoadLocation("Asia/Kolkata")
	// 2026-12-06 is a Sunday. 00:20 UTC is 05:50 IST: not yet due.
	if d, _, _ := Due(time.Date(2026, 12, 6, 0, 20, 0, 0, time.UTC), ist, 360); d {
		t.Fatal("due before local time")
	}
	daily, weekly, day := Due(time.Date(2026, 12, 6, 0, 40, 0, 0, time.UTC), ist, 360)
	if !daily || !weekly || day.Format(time.DateOnly) != "2026-12-05" {
		t.Fatalf("Due = %v %v %s", daily, weekly, day)
	}
	daily, weekly, _ = Due(time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC), ist, 360)
	if !daily || weekly {
		t.Fatalf("Monday: %v %v", daily, weekly)
	}
}
