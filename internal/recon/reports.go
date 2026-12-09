package recon

import (
	"context"
	"errors"
	"fmt"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/registry"
)

// Provider reports (contract 2.10): a provider announces a report file in a webhook, the adapter
// downloads it, and PayMesh imports it exactly like an uploaded report, in a run of origin
// provider_report. A file whose contents were imported before is not imported again.

// JobReport downloads and imports one announced report (payload connection_id, name).
const JobReport = "reconciliation.report"

// OriginReport marks runs started by a provider's report.
const OriginReport = "provider_report"

// maxReportName bounds the name taken from a webhook.
const maxReportName = 200

// ApplyReport queues the download of a report a verified webhook announced.
func (s *Service) ApplyReport(ctx context.Context, conn *registry.Conn, o sdk.Observation) error {
	if o.Report == nil || o.Report.Name == "" || len(o.Report.Name) > maxReportName {
		return &jobs.Permanent{Err: errors.New("recon: report notice without a usable name")}
	}
	if _, ok, err := s.reportFetcher(ctx, conn); err != nil || !ok {
		return err // nothing to download with: the merchant uploads the report
	}
	sc := conn.Scope()
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobReport, TenantID: sc.TenantID, Environment: sc.Environment,
			Payload: map[string]string{"connection_id": conn.ID, "name": o.Report.Name}, MaxAttempts: 10,
			UniqueKey: JobReport + ":" + conn.ID + ":" + o.Report.Name})
	})
}

func (s *Service) reportFetcher(ctx context.Context, conn *registry.Conn) (sdk.ReportFetcher, bool, error) {
	if conn.Adapter == nil {
		return nil, false, nil
	}
	f, ok := sdk.Optional[sdk.ReportFetcher](conn.Adapter.Provider)
	if !ok {
		return nil, false, nil
	}
	caps, err := s.Registry.Capabilities(ctx, conn)
	if err != nil {
		return nil, false, err
	}
	return f, caps.Settlement != nil && caps.Settlement.Reports, nil
}

func (s *Service) handleReport(ctx context.Context, j *jobs.Job) error {
	sc, ok := j.Scope()
	var p map[string]string
	if !ok || j.Decode(&p) != nil || p["connection_id"] == "" || p["name"] == "" {
		return &jobs.Permanent{Err: fmt.Errorf("%s job: bad payload", j.Kind)}
	}
	return s.ImportReport(ctx, sc, p["connection_id"], p["name"])
}

// ImportReport downloads a report and starts its run.
func (s *Service) ImportReport(ctx context.Context, sc db.Scope, connID, name string) error {
	conn, err := s.Registry.Get(ctx, sc, connID)
	if errors.Is(err, registry.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	fetcher, ok, err := s.reportFetcher(ctx, conn)
	if err != nil || !ok {
		return err
	}
	fctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	start := time.Now()
	data, err := fetcher.FetchReport(fctx, s.Registry.SDKConn(conn), name, s.MaxFileBytes)
	registry.ObserveCall(conn.AdapterCode, "fetch_report", start, err)
	if err != nil {
		s.Log.Warn("reconciliation: provider report not downloaded", "connection_id", conn.ID, "report", name,
			"class", sdk.AsAdapterError(err).Class.String())
		return classifyAdapterError(err)
	}
	recs, _, err := ParseReport(data, conn.SettingString("merchant_account"))
	if err != nil {
		return &jobs.Permanent{Err: fmt.Errorf("the report %s could not be read: %w", name, err)}
	}
	first, last, ok := reportPeriod(recs)
	if !ok {
		s.Log.Info("reconciliation: provider report has no dated rows; nothing to import", "connection_id", conn.ID, "report", name)
		return nil
	}
	if last.Sub(first) >= MaxPeriodDays*24*time.Hour { // a run covers at most MaxPeriodDays: the newest days
		first = last.AddDate(0, 0, -(MaxPeriodDays - 1))
	}
	if today := utcDate(s.now()); last.After(today) {
		last = today
	}
	if first.After(last) {
		first = last
	}
	pp := files.PutParams{Purpose: files.PurposeReconciliation, Filename: name, ContentType: "text/csv", UploadedBy: "system:" + conn.AdapterCode}
	if s.Files.ReconciliationRetention > 0 {
		exp := s.now().Add(s.Files.ReconciliationRetention).UTC()
		pp.ExpiresAt = &exp
	}
	f, created, err := s.Files.Put(ctx, sc, pp, data)
	if err != nil {
		return err
	}
	if !created {
		// The same file was uploaded or downloaded before: import it once. A run is looked for
		// because a crash after storing the file must not lose the import.
		var exists bool
		if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM reconciliation_runs WHERE tenant_id=$1 AND environment=$2 AND file_id=$3)`,
				sc.TenantID, sc.Environment, f.ID).Scan(&exists)
		}); err != nil || exists {
			return err
		}
	}
	_, err = s.CreateRun(ctx, sc, CreateParams{ConnectionID: conn.ID, Source: "file", FileID: f.ID, PeriodStart: first, PeriodEnd: last,
		Origin: OriginReport, Audit: &audit.Event{ActorType: audit.ActorSystem, Action: "reconciliation_run.created",
			Details: map[string]any{"connection_id": conn.ID, "source": "file", "file_id": f.ID, "report": name,
				"period_start": first.Format(time.DateOnly), "period_end": last.Format(time.DateOnly)}}})
	return err
}

// reportPeriod is the range of UTC dates of a report's rows.
func reportPeriod(recs []*Record) (first, last time.Time, ok bool) {
	for _, r := range recs {
		for _, t := range []*time.Time{r.OccurredAt, r.SettledAt} {
			if t == nil || t.IsZero() {
				continue
			}
			d := utcDate(*t)
			if !ok || d.Before(first) {
				first = d
			}
			if !ok || d.After(last) {
				last = d
			}
			ok = true
		}
	}
	return first, last, ok
}
