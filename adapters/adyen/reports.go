package adyen

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Automatic report download [Verified 2026-12-09: https://docs.adyen.com/reporting/automatically-get-reports
// and https://docs.adyen.com/reporting/settlement-reconciliation/transaction-level/settlement-details-report].
//
// When a report is ready Adyen sends REPORT_AVAILABLE: pspReference is the file name and reason the
// download URL. The webhook is signed like every Standard webhook, but the signature covers
// pspReference and not reason, so PayMesh builds the address itself from the signed name and the
// connection's merchant account (the pattern of Adyen's example) and never follows reason.
//
// The download needs the API key of a "Report user" with the "Merchant Report Download role"
// (credential report_api_key). Without it the webhook is ignored and the reports are uploaded by
// hand as before. Only the batch settlement details report is fetched: it is the one
// file the reconciliation import reads, and "At batch close" is how Adyen sends one per payout.

const (
	credReportKey  = "report_api_key"
	reportTestBase = "https://ca-test.adyen.com/reports/download/MerchantAccount/"
	// The live Customer Area host [Unverified: only the test URL appears in Adyen's example].
	reportLiveBase = "https://ca-live.adyen.com/reports/download/MerchantAccount/"
)

// reportName matches the batch settlement details report of one merchant account.
var reportName = regexp.MustCompile(`^settlement_detail_report_batch_[0-9]{1,9}\.csv$`)

// reportsEnabled reports whether the connection has the Report user's key.
func reportsEnabled(ctx context.Context, conn sdk.Connection) bool {
	if conn.Credentials == nil {
		return false
	}
	s, err := conn.Credentials.Get(ctx, credReportKey)
	if err != nil || s == nil {
		return false
	}
	defer s.Close()
	return !s.Empty()
}

// reportEvent turns REPORT_AVAILABLE into a report notice. Other reports, and every report of a
// connection without the Report user's key, are ignored.
func reportEvent(ctx context.Context, conn sdk.Connection, it notificationItem) sdk.Observation {
	if it.Success != "true" || !reportName.MatchString(it.PSPReference) || !reportsEnabled(ctx, conn) {
		return sdk.Observation{Kind: sdk.ObsReport, EventType: it.EventCode, Ignored: true}
	}
	return sdk.Observation{Kind: sdk.ObsReport, EventType: it.EventCode, Report: &sdk.ReportNotice{Name: it.PSPReference}}
}

// FetchReport implements sdk.ReportFetcher.
func (a *Adapter) FetchReport(ctx context.Context, conn sdk.Connection, name string, limit int64) ([]byte, error) {
	if !reportName.MatchString(name) {
		return nil, badRequest("not a settlement details report")
	}
	ma, err := merchantAccount(conn)
	if err != nil {
		return nil, err
	}
	base := reportTestBase
	if conn.Environment == sdk.EnvLive {
		base = reportLiveBase
	}
	_, b, err := a.send(ctx, conn, outbound{method: http.MethodGet, url: base + url.PathEscape(ma) + "/" + name,
		cred: credReportKey, max: limit, accept: "text/csv, */*"})
	if err != nil {
		if errors.Is(err, sdk.ErrResponseTooLarge) { // a broken download is tried again; a file too large is not
			return nil, &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, NotProcessed: true, Err: err}
		}
		return nil, err
	}
	return b, nil
}
