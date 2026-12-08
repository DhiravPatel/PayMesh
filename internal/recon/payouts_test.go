package recon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/vault"
)

// payoutsOnly is a provider that lists payouts but no transactions, like PayU.
type payoutsOnly struct {
	sdk.Provider
	payouts func(q sdk.SettlementQuery) []sdk.Settlement
	items   map[string][]sdk.TxnRecord
	itemsN  int
}

func (p *payoutsOnly) Code() string { return "payoutsonly" }
func (p *payoutsOnly) Info() sdk.AdapterInfo {
	i := p.Provider.Info()
	i.Code = p.Code()
	return i
}
func (p *payoutsOnly) Capabilities(ctx context.Context, c sdk.Connection) (sdk.Capabilities, error) {
	caps, err := p.Provider.Capabilities(ctx, c)
	return sdk.Capabilities{Methods: caps.Methods, Currencies: caps.Currencies, Refund: caps.Refund, Webhooks: caps.Webhooks,
		Settlement: &sdk.SettlementCaps{Settlements: true}, Sandbox: true}, err
}
func (p *payoutsOnly) ListSettlements(_ context.Context, _ sdk.Connection, q sdk.SettlementQuery) (sdk.SettlementPage, error) {
	return sdk.SettlementPage{Items: p.payouts(q)}, nil
}
func (p *payoutsOnly) ListSettlementItems(_ context.Context, _ sdk.Connection, id, _ string) (sdk.SettlementItemPage, error) {
	p.itemsN++
	return sdk.SettlementItemPage{Items: p.items[id]}, nil
}

func (e *env) outcome(runID, outcome string) int { return len(e.items(runID)[outcome]) }

func TestPayoutsOnlyProvider(t *testing.T) {
	e := newEnv(t)
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	p := &payoutsOnly{Provider: all.NewSandbox(all.SandboxConfig{Pool: e.d.Pool, BaseURL: "http://localhost:8080"})}
	if e.s.Registry, err = registry.New(e.d, vault.New(e.d, kek), []sdk.Provider{p}, "http://localhost:8080", true, e.s.Log); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE provider_connections SET adapter_code='payoutsonly' WHERE id=$1`, e.conn)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
	old := day.AddDate(0, 0, -10)
	e.attempt("whole", "succeeded", 1000, day)
	e.attempt("half", "succeeded", 1000, old) // captured in two parts
	e.attempt("twice", "succeeded", 1000, old)
	e.attempt("never", "succeeded", 1000, old) // in no payout
	e.attempt("fresh", "succeeded", 1000, day) // not paid out yet
	lost := e.attempt("lost", "unknown", 1000, day)
	pay := func(key, ref string, amount int64) sdk.TxnRecord {
		return sdk.TxnRecord{SourceKey: key, Kind: sdk.TxnPayment, ProviderReference: ref, ProviderPaymentID: "p_" + ref, State: "succeeded",
			Amount: sdk.Money{Amount: amount, Currency: "INR"}, Fee: amount / 50, Net: amount - amount/50}
	}
	p.items = map[string][]sdk.TxnRecord{
		"s0": {pay("1", "half", 500), pay("2", "twice", 1000)},
		"s1": {pay("3", "whole", 1000), pay("4", "half", 500), pay("5", "twice", 1000), pay("6", "lost", 1000)},
	}
	status := map[string]string{"s0": "in_transit", "s1": "in_transit"}
	at := map[string]time.Time{"s0": day.AddDate(0, 0, -3), "s1": day.Add(time.Hour)}
	p.payouts = func(q sdk.SettlementQuery) []sdk.Settlement {
		var out []sdk.Settlement
		for _, id := range []string{"s0", "s1"} {
			if at[id].Before(q.From) || !at[id].Before(q.To) {
				continue
			}
			var net int64
			for _, it := range p.items[id] {
				net += it.Net
			}
			out = append(out, sdk.Settlement{ProviderSettlementID: id, Amount: sdk.Money{Amount: net, Currency: "INR"}, Net: net, Status: status[id], SettledAt: at[id]})
		}
		return out
	}
	// s0 is older than the run's period, but new: it is read too.
	run := e.run(CreateParams{Source: "provider_api", PeriodStart: day, PeriodEnd: day})
	got := e.items(run.ID)
	// Matched: whole, half and both payouts. lost succeeded after all.
	if len(got[OutcomeMatched]) != 4 || len(got[OutcomeDuplicate]) != 1 || len(got[OutcomeStatusMismatch]) != 1 || len(got[OutcomeUnsettledOverdue]) != 0 {
		t.Fatalf("outcomes %+v", run.Summary.Counts)
	}
	if e.count(`SELECT count(*) FROM payment_attempts WHERE id=$1 AND status='succeeded'`, lost) != 1 {
		t.Error("the attempt a payout contains is not succeeded")
	}
	if p.itemsN != 2 {
		t.Errorf("transactions read %d times", p.itemsN)
	}
	// A later run learns that s0 failed without reading its transactions again.
	status["s0"] = "failed"
	e.run(CreateParams{Source: "provider_api", PeriodStart: day, PeriodEnd: day})
	if p.itemsN != 3 || e.count(`SELECT count(*) FROM settlements WHERE provider_settlement_id='s0' AND state='failed' AND item_count=2 AND gross=1500 AND fees=30`) != 1 {
		t.Errorf("after the failure: transactions read %d times", p.itemsN)
	}
	if n := e.count(`SELECT count(*) FROM outbox_events WHERE type='settlement.reported'`); n != 3 {
		t.Errorf("%d settlement.reported events", n)
	}
	// The weekly run finds the payment that no payout contains.
	run = e.run(CreateParams{Source: "provider_api", PeriodStart: day.AddDate(0, 0, -13), PeriodEnd: day})
	if e.outcome(run.ID, OutcomeUnsettledOverdue) != 1 || run.Summary.PendingReport != 1 {
		t.Errorf("weekly %+v", run.Summary)
	}
	sum, err := e.s.SettlementSummary(e.ctx, e.sc, "")
	if err != nil || len(sum.Rows) != 1 {
		t.Fatalf("summary %+v %v", sum, err)
	}
	if r := sum.Rows[0]; r.FailedCount != 1 || r.InTransitCount != 1 || *r.WaitingCount != 2 || *r.Waiting != 2000 || *r.LateCount != 1 || *r.Late != 1000 || r.SettlementDays != 7 {
		t.Errorf("summary row %+v", r)
	}
}

const adyenHead = `Company Account,Merchant Account,Psp Reference,Merchant Reference,Payment Method,Creation Date,TimeZone,Type,Modification Reference,Gross Currency,Gross Debit (GC),Gross Credit (GC),Exchange Rate,Net Currency,Net Debit (NC),Net Credit (NC),Commission (NC),Markup (NC),Scheme Fees (NC),Interchange (NC),Payment Method Variant,Modification Merchant Reference,Batch Number
`

func adyenFile(payout string) string {
	return adyenHead + strings.Join([]string{
		`Co,Shop,PSP1,ref_1-manual,visa,2026-12-01 10:00:00,CET,Settled,CAP1,EUR,,100.00,1,EUR,,98.50,,0.5,0.5,0.5,visa,,12`,
		`Co,Shop,PSP2,ref_2,visa,2026-12-01 10:00:00,CET,Settled,CAP2,USD,,50.00,0.9,EUR,,44.00,1,,,,visa,,12`,
		`Co,Shop,PSP1,ref_1,visa,2026-12-01 10:00:00,CET,Refunded,RF1,EUR,20.00,,1,EUR,20.00,,,,,,visa,rfd_1,12`,
		`Co,Shop,,,,2026-12-02 10:00:00,CET,Fee,Transaction Fees,,,,,EUR,0.30,,,,,,,,12`,
		`Co,Shop,,,,2026-12-02 10:00:00,CET,Fee,Transaction Fees,,,,,EUR,0.30,,,,,,,,12`,
		`Co,Other,PSP9,x,visa,2026-12-01 10:00:00,CET,Settled,CAP9,EUR,,1.00,1,EUR,,1.00,,,,,visa,,12`,
		`Co,Shop,,,,2026-12-03 10:00:00,CET,MerchantPayout,"Shop, batch 12, TX123XT",,,,,EUR,` + payout + `,,,,,,,,12`}, "\n")
}

func TestAdyenReport(t *testing.T) {
	recs, rep, err := ParseReport([]byte(adyenFile("121.90")), "Shop")
	if err != nil || rep.Accepted != 6 || rep.Rejected != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	pay, usd, rfd, fee, payout := recs[0], recs[1], recs[2], recs[4], recs[5]
	if pay.ProviderReference != "ref_1" || pay.ProviderPaymentID != "PSP1" || pay.Amount != 10000 || *pay.Fee != 150 || *pay.Net != 9850 ||
		!pay.OccurredAt.Equal(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("payment %+v", pay)
	}
	if usd.Currency != "USD" || usd.Amount != 5000 || usd.Fee != nil || *usd.Net != 4400 {
		t.Errorf("another currency %+v", usd)
	}
	if rfd.Kind != "refund" || rfd.ProviderRefundID != "RF1" || rfd.ProviderReference != "rfd_1" || *rfd.Net != -2000 {
		t.Errorf("refund %+v", rfd)
	}
	if recs[3].SourceKey == fee.SourceKey || fee.Kind != "fee" || *fee.Net != -30 {
		t.Errorf("equal rows %+v %+v", recs[3], fee)
	}
	if payout.Kind != "payout" || *payout.Net != 12190 || payout.BankReference != "TX123XT" || payout.SettlementID != "Shop:12" {
		t.Errorf("payout %+v", payout)
	}
}

func (e *env) upload(data string) string {
	e.t.Helper()
	f, _, err := e.f.Put(e.ctx, e.sc, files.PutParams{Purpose: files.PurposeReconciliation, Filename: "r.csv"}, []byte(data))
	if err != nil {
		e.t.Fatal(err)
	}
	return f.ID
}

func TestReportFilesBecomePayouts(t *testing.T) {
	e := newEnv(t)
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	params := func(data string) CreateParams {
		return CreateParams{Source: "file", FileID: e.upload(data), PeriodStart: day, PeriodEnd: day}
	}
	e.exec(`UPDATE provider_connections SET settings='{"merchant_account":"Shop"}' WHERE id=$1`, e.conn)
	run := e.run(params(adyenFile("121.90")))
	if n := e.outcome(run.ID, OutcomeSettlementMismatch); n != 0 || run.Summary.NetSettled != 12190 || run.Summary.Counts[OutcomeMissingInPayMesh] != 3 {
		t.Errorf("adyen run %+v", run.Summary)
	}
	if run = e.run(params(adyenFile("120.00"))); e.outcome(run.ID, OutcomeSettlementMismatch) != 1 {
		t.Errorf("short payout %+v", run.Summary)
	}
	// A report without payout rows, such as a converted PhonePe one.
	e.exec(`UPDATE provider_connections SET settings='{}' WHERE id=$1`, e.conn)
	e.attempt("pp_1", "succeeded", 10000, day)
	run = e.run(params("kind,reference,amount,currency,fee,tax,status,settlement_id,utr,settled_at\n" +
		"payment,pp_1,100.00,INR,1.70,0.30,success,ST1,UTR7,2026-12-02\nrefund,pp_r,10.00,INR,,,success,ST1,UTR7,2026-12-02\n"))
	if e.count(`SELECT count(*) FROM settlements WHERE provider_settlement_id='ST1' AND net=8800 AND state='paid' AND utr='UTR7' AND item_count=2 AND gross=10000 AND refunds=1000`) != 1 {
		t.Error("no payout from the file")
	}
	if run.Summary.Counts[OutcomeMatched] != 1 || run.Summary.NetSettled != 8800 {
		t.Errorf("file run %+v", run.Summary)
	}
	list, more, err := e.s.ListSettlements(e.ctx, e.sc, SettlementFilter{Limit: 1})
	if err != nil || !more || len(list) != 1 || list[0].ProviderSettlementID != "Shop:12" {
		t.Fatalf("list %+v %v %v", list, more, err)
	}
	list, more, err = e.s.ListSettlements(e.ctx, e.sc, SettlementFilter{Limit: 1, StartingAfter: list[0].ID})
	if err != nil || more || len(list) != 1 || list[0].ProviderSettlementID != "ST1" {
		t.Fatalf("second page %+v %v %v", list, more, err)
	}
}

func TestPayoutCosts(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	p := &Record{SettlementID: "s", Amount: 990, Net: n(980), Fee: n(8), Tax: n(2)}
	items := map[string][]*Record{"s": {{Kind: "payment", Amount: 1000, Net: n(990)}}}
	if r := CheckSettlements([]*Record{p}, items); r[0].Outcome != OutcomeMatched {
		t.Errorf("an instant payout: %+v", r)
	}
	for raw, want := range map[string]string{"processed": PayoutPaid, "PENDING_WITH_BANK": PayoutInTransit, "canceled": PayoutFailed, "odd": PayoutUnknown, "": PayoutUnknown} {
		if got := PayoutState(raw); got != want {
			t.Errorf("%s: %s", raw, got)
		}
	}
}
