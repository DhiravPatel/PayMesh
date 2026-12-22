package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/paymesh/paymesh/internal/golive"
)

// Exit statuses of `paymesh go-live`, so a deploy pipeline can stop before live traffic.
const (
	exitGoLiveNotReady = 3 // an item must be fixed (with --strict: or is worth fixing)
)

// goLiveGroups is the order of the report's sections, as in the dashboard.
var goLiveGroups = []struct{ key, title string }{
	{"providers", "Providers"},
	{"operations", "Operations"},
	{"security", "Security"},
	{"instance", "This server"},
}

// cmdGoLive prints the go-live report of the tenant of a live secret key
// (GET /v1/admin/go_live) and exits 3 when the account is not ready.
func cmdGoLive(ctx context.Context, args []string) error {
	fs := newFlags("go-live", "[flags]\nExits 0 when the account is ready for real payments, 3 when it is not, 1 on an error.")
	base, key := apiFlags(fs)
	asJSON := fs.Bool("json", false, "print the report as JSON")
	strict := fs.Bool("strict", false, "also exit 3 when items are only worth fixing")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	c, err := newAPIClient(*base, *key)
	if err != nil {
		return err
	}
	b, err := c.do(ctx, http.MethodGet, "/v1/admin/go_live", nil, nil)
	if err != nil {
		return err
	}
	var r golive.Report
	if err := json.Unmarshal(b, &r); err != nil {
		return fmt.Errorf("reading the report: %w", err)
	}
	if *asJSON {
		if err := printJSON(b); err != nil {
			return err
		}
	} else {
		printGoLive(os.Stdout, &r)
	}
	return goLiveExit(&r, *strict)
}

// goLiveExit is nil when the report passes, otherwise an exit status 3 (the report itself says why).
func goLiveExit(r *golive.Report, strict bool) error {
	if !r.Ready || (strict && r.Warnings > 0) {
		return &exitError{code: exitGoLiveNotReady}
	}
	return nil
}

// printGoLive writes the report for a terminal or a CI log.
func printGoLive(w io.Writer, r *golive.Report) {
	verdict := map[string]string{"ready": "READY", "ready_with_warnings": "READY, WITH WARNINGS", "not_ready": "NOT READY"}[r.Status]
	if verdict == "" {
		verdict = strings.ToUpper(r.Status)
	}
	fmt.Fprintf(w, "Go-live report: %s (%d must fix, %d worth fixing, %d ready)\n", verdict, r.Failed, r.Warnings, r.Passed)
	mark := map[string]string{golive.Pass: "ok  ", golive.Warn: "warn", golive.Fail: "FAIL"}
	seen := map[string]bool{}
	section := func(title string, items []golive.Item) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(w, "\n%s\n", title)
		for _, it := range items {
			m := mark[it.Status]
			if m == "" {
				m = it.Status
			}
			fmt.Fprintf(w, "  %s  %s: %s\n", m, it.Title, it.Message)
			for _, o := range it.Objects {
				if o.Status == golive.Pass {
					continue
				}
				line := o.Name + " (" + o.ID + ")"
				if o.Detail != "" {
					line += ": " + o.Detail
				}
				fmt.Fprintf(w, "          - %s\n", line)
			}
			if it.Fix != "" && it.Status != golive.Pass {
				fmt.Fprintf(w, "          fix in the dashboard: %s\n", it.Fix)
			}
		}
	}
	for _, g := range goLiveGroups {
		var items []golive.Item
		for _, it := range r.Items {
			if it.Group == g.key {
				items = append(items, it)
			}
		}
		seen[g.key] = true
		section(g.title, items)
	}
	var other []golive.Item // groups added by a newer server
	for _, it := range r.Items {
		if !seen[it.Group] {
			other = append(other, it)
		}
	}
	section("Other", other)
	fmt.Fprintf(w, "\nWhat PayMesh cannot check (provider approval, settlement accounts, legal pages, backups):\n  %s\n", r.ChecklistURL)
}
