package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// ConformanceReport is the subset of `paymesh adapter test --report` output the matrix needs.
type ConformanceReport struct {
	Adapter         string    `json:"adapter"`
	Suite           string    `json:"suite"`
	Environment     string    `json:"environment"`
	LiveTestAccount bool      `json:"live_test_account"`
	Passed          bool      `json:"passed"`
	FinishedAt      time.Time `json:"finished_at"`
	Summary         struct {
		Passed, Failed, Skipped int
	} `json:"summary"`
}

// AdapterRow is one provider column of the capability matrix (11 §11.11).
type AdapterRow struct {
	Code     string            `json:"code"`
	Name     string            `json:"name"`
	Version  string            `json:"version"`
	Maturity sdk.Maturity      `json:"maturity"`
	Declared map[string]string `json:"declared"` // capability → value as declared by the adapter
	// Report is the newest conformance report for the adapter, if any.
	Report *ConformanceReport `json:"conformance_report,omitempty"`
	Error  string             `json:"error,omitempty"`
}

// capabilityRows are the rows of the spec's matrix, in order.
var capabilityRows = []string{
	"UPI intent", "UPI QR", "UPI collect", "UPI AutoPay", "Cards (hosted/SDK)", "Manual capture",
	"Net banking", "Wallets", "Refund partial", "Idempotency strength", "Status by reference",
	"Settlement API", "Disputes API",
}

func hasFlow(c sdk.Capabilities, t sdk.MethodType, flows ...string) bool {
	for _, m := range c.Methods {
		if m.Type != t {
			continue
		}
		if len(flows) == 0 {
			return true
		}
		for _, f := range flows {
			if slices.Contains(m.Flows, f) {
				return true
			}
		}
	}
	return false
}

func declared(c sdk.Capabilities) map[string]string {
	b := func(v bool) string {
		if v {
			return "declared"
		}
		return "no"
	}
	upiAutoPay := c.Mandates != nil && slices.Contains(c.Mandates.Methods, sdk.MethodType("upi"))
	return map[string]string{
		"UPI intent":           b(hasFlow(c, "upi", "intent")),
		"UPI QR":               b(hasFlow(c, "upi", "qr")),
		"UPI collect":          b(hasFlow(c, "upi", "collect")),
		"UPI AutoPay":          b(upiAutoPay),
		"Cards (hosted/SDK)":   b(hasFlow(c, "card")),
		"Manual capture":       b(c.Payment.ManualCapture),
		"Net banking":          b(hasFlow(c, "netbanking")),
		"Wallets":              b(hasFlow(c, "wallet")),
		"Refund partial":       b(c.Refund.Supported && c.Refund.Partial),
		"Idempotency strength": string(c.Idempotency.For("payment_create")),
		"Status by reference":  b(c.Status.ByProviderReference),
		"Settlement API":       b(c.Settlement != nil && (c.Settlement.Settlements || c.Settlement.Transactions)),
		"Disputes API":         b(c.Disputes != nil && c.Disputes.API),
	}
}

// emptyCreds satisfies the credential accessor for capability discovery, which must not need
// secrets.
type emptyCreds struct{}

func (emptyCreds) Get(context.Context, string) (*sdk.Secret, error) {
	return nil, fmt.Errorf("no credentials during capability discovery")
}

// BuildCapabilityMatrix declares every registered adapter plus the sandbox, and attaches the newest
// conformance report found in reportDir (files *.json written by `paymesh adapter test --report`).
func BuildCapabilityMatrix(ctx context.Context, reportDir string) ([]AdapterRow, error) {
	reports, err := loadReports(reportDir)
	if err != nil {
		return nil, err
	}
	providers := append([]sdk.Provider{all.NewSandbox(all.SandboxConfig{})}, all.Providers()...)
	var rows []AdapterRow
	for _, p := range providers {
		info := p.Info()
		row := AdapterRow{Code: p.Code(), Name: info.DisplayName, Version: info.Version, Maturity: info.Maturity, Report: reports[p.Code()]}
		caps, err := capabilitiesOf(ctx, p)
		if err != nil {
			row.Error = err.Error()
		} else {
			row.Declared = declared(caps)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func capabilitiesOf(ctx context.Context, p sdk.Provider) (caps sdk.Capabilities, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("capabilities panicked: %v", r)
		}
	}()
	conn := sdk.Connection{ID: "conn_evidence", TenantID: "ten_evidence", Environment: sdk.EnvTest,
		Settings: map[string]string{}, Credentials: emptyCreds{}}
	return p.Capabilities(ctx, conn)
}

func loadReports(dir string) (map[string]*ConformanceReport, error) {
	out := map[string]*ConformanceReport{}
	if dir == "" {
		return out, nil
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var r ConformanceReport
		if json.Unmarshal(b, &r) != nil || r.Adapter == "" {
			continue
		}
		if prev := out[r.Adapter]; prev == nil || r.FinishedAt.After(prev.FinishedAt) {
			rr := r
			out[r.Adapter] = &rr
		}
	}
	return out, nil
}

// cell renders one matrix cell. A capability counts as verified (✓) only when the adapter
// declares it and its newest conformance report passed against a live test account, or the
// adapter is the sandbox (whose conformance runs offline by definition). Everything else is
// "declared, not verified" or "—".
func cell(row AdapterRow, capName string) string {
	if row.Error != "" {
		return "?"
	}
	v := row.Declared[capName]
	if capName == "Idempotency strength" {
		return v
	}
	if v != "declared" {
		return "—"
	}
	verified := row.Code == "sandbox" && row.Report != nil && row.Report.Passed ||
		row.Report != nil && row.Report.Passed && row.Report.LiveTestAccount && row.Report.Environment == "test"
	if verified {
		return "✓"
	}
	return "declared"
}

// WriteCapabilityMarkdown renders the matrix in the layout of 11 §11.11.
func WriteCapabilityMarkdown(w io.Writer, rows []AdapterRow) error {
	bw := bufio.NewWriter(w)
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Code == "sandbox" && rows[j].Code != "sandbox" })
	fmt.Fprintf(bw, "# Provider capability matrix\n\nGenerated from adapter capability declarations and conformance reports (11 §11.11).\n\n")
	fmt.Fprintf(bw, "Legend: ✓ declared and verified by a passing conformance report (live test account; offline suite for the sandbox); `declared` declared by the adapter but not verified; — not declared; `?` declaration unavailable.\n\n")
	fmt.Fprintf(bw, "| Capability |")
	for _, r := range rows {
		fmt.Fprintf(bw, " %s |", r.Name)
	}
	fmt.Fprintf(bw, "\n|---|")
	for range rows {
		fmt.Fprintf(bw, "---|")
	}
	fmt.Fprintf(bw, "\n")
	for _, c := range capabilityRows {
		fmt.Fprintf(bw, "| %s |", c)
		for _, r := range rows {
			fmt.Fprintf(bw, " %s |", cell(r, c))
		}
		fmt.Fprintf(bw, "\n")
	}
	fmt.Fprintf(bw, "\n## Adapters\n\n| Code | Version | Maturity | Conformance report |\n|---|---|---|---|\n")
	for _, r := range rows {
		rep := "none"
		if r.Report != nil {
			rep = fmt.Sprintf("%s suite, env %s, live account %t, passed %t (%d/%d/%d pass/fail/skip), %s",
				r.Report.Suite, r.Report.Environment, r.Report.LiveTestAccount, r.Report.Passed,
				r.Report.Summary.Passed, r.Report.Summary.Failed, r.Report.Summary.Skipped, r.Report.FinishedAt.Format(time.RFC3339))
		}
		if r.Error != "" {
			rep += "; capabilities error: " + strings.ReplaceAll(r.Error, "|", "/")
		}
		fmt.Fprintf(bw, "| %s | %s | %s | %s |\n", r.Code, r.Version, r.Maturity, rep)
	}
	return bw.Flush()
}
