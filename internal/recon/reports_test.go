package recon

import (
	"context"
	"errors"
	"testing"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/vault"
)

// reporter announces report files like Adyen and serves them (contract 2.10).
type reporter struct {
	sdk.Provider
	files   map[string]string
	fetched []string
	err     error
}

func (p *reporter) Code() string { return "reporter" }
func (p *reporter) Info() sdk.AdapterInfo {
	i := p.Provider.Info()
	i.Code = p.Code()
	return i
}
func (p *reporter) Capabilities(ctx context.Context, c sdk.Connection) (sdk.Capabilities, error) {
	caps, err := p.Provider.Capabilities(ctx, c)
	return sdk.Capabilities{Methods: caps.Methods, Currencies: caps.Currencies, Refund: caps.Refund, Webhooks: caps.Webhooks,
		Settlement: &sdk.SettlementCaps{Reports: true}, Sandbox: true}, err
}
func (p *reporter) FetchReport(_ context.Context, _ sdk.Connection, name string, limit int64) ([]byte, error) {
	p.fetched = append(p.fetched, name)
	if p.err != nil {
		return nil, p.err
	}
	if limit <= 0 {
		return nil, errors.New("no limit")
	}
	return []byte(p.files[name]), nil
}

func TestProviderReportImported(t *testing.T) {
	e := newEnv(t)
	key, _ := vault.GenerateKey()
	kek, _ := vault.NewLocalKEK(key)
	p := &reporter{Provider: all.NewSandbox(all.SandboxConfig{Pool: e.d.Pool, BaseURL: "http://localhost:8080"}),
		files: map[string]string{"settlement_detail_report_batch_12.csv": adyenFile("121.90")}}
	var err error
	if e.s.Registry, err = registry.New(e.d, vault.New(e.d, kek), []sdk.Provider{p}, "http://localhost:8080", true, e.s.Log); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE provider_connections SET adapter_code='reporter', settings='{"merchant_account":"Shop"}' WHERE id=$1`, e.conn)
	conn, err := e.s.Registry.Get(e.ctx, e.sc, e.conn)
	if err != nil {
		t.Fatal(err)
	}
	notice := sdk.Observation{Kind: sdk.ObsReport, Report: &sdk.ReportNotice{Name: "settlement_detail_report_batch_12.csv"}}
	if err := e.s.ApplyReport(e.ctx, conn, notice); err != nil {
		t.Fatal(err)
	}
	if e.count(`SELECT count(*) FROM jobs WHERE kind=$1 AND payload->>'name'='settlement_detail_report_batch_12.csv'`, JobReport) != 1 {
		t.Fatal("no download job")
	}
	if err := e.s.ApplyReport(e.ctx, conn, sdk.Observation{Kind: sdk.ObsReport, Report: &sdk.ReportNotice{}}); err == nil {
		t.Fatal("a notice without a name")
	}
	for range 2 { // the second download of the same file starts no second run
		if err := e.s.ImportReport(e.ctx, e.sc, e.conn, "settlement_detail_report_batch_12.csv"); err != nil {
			t.Fatal(err)
		}
	}
	if e.count(`SELECT count(*) FROM reconciliation_runs WHERE connection_id=$1 AND origin='provider_report' AND source='file'
		AND period_start='2026-12-01' AND period_end='2026-12-03'`, e.conn) != 1 {
		t.Fatal("run")
	}
	if e.count(`SELECT count(*) FROM files WHERE filename='settlement_detail_report_batch_12.csv' AND purpose='reconciliation' AND expires_at > now()`) != 1 {
		t.Fatal("file")
	}
	if len(p.fetched) != 2 {
		t.Fatalf("fetched %v", p.fetched)
	}
	// A refusal is final; a lost answer is retried.
	p.err = &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachYes, NotProcessed: true, Err: errors.New("no")}
	var perm *jobs.Permanent
	if err := e.s.ImportReport(e.ctx, e.sc, e.conn, "settlement_detail_report_batch_13.csv"); !errors.As(err, &perm) {
		t.Fatalf("refused: %v", err)
	}
	p.err = &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("slow")}
	if err := e.s.ImportReport(e.ctx, e.sc, e.conn, "settlement_detail_report_batch_13.csv"); err == nil || errors.As(err, &perm) {
		t.Fatalf("timeout: %v", err)
	}
}
