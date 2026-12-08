package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/scenario"
)

// cmdSandboxScenario runs failure-simulator scenarios (12 §12.3).
func cmdSandboxScenario(ctx context.Context, args []string) error {
	return subcommand(ctx, "sandbox scenario", args, map[string]func(context.Context, []string) error{
		"run": sandboxScenarioRun,
	})
}

func sandboxScenarioRun(ctx context.Context, args []string) error {
	fs := newFlags("sandbox scenario run", "<file.yaml | directory> [--json] [--timeout 20s]")
	file := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print the reports as JSON")
	timeout := fs.Duration("timeout", 20*time.Second, "how long to wait for background work after each step")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errUsage
	}
	target := fs.Arg(0)
	var files []*scenario.File
	st, err := os.Stat(target)
	if err != nil {
		return err
	}
	if st.IsDir() {
		files, err = scenario.LoadDir(target)
	} else {
		var f *scenario.File
		f, err = scenario.Load(target)
		files = []*scenario.File{f}
	}
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return errors.New("no scenario files found")
	}
	// Local: a checkout with only a database configured works. The mode has no default here, so
	// a server's database is never filled with scenario tenants by accident.
	c, err := loadConfigWith(config.Options{File: *file, Local: true})
	if err != nil {
		return err
	}
	if !c.Development() {
		// Every run creates a tenant named "Scenario: <name>" with sandbox connections.
		return &exitError{code: 2, msg: "scenarios create test tenants; run them against a development database (PAYMESH_ENVIRONMENT_MODE=development)"}
	}
	if c.KEKProvider == "file" {
		if err := ensureMasterKey(c.MasterKeyFile); err != nil {
			return err
		}
	}
	d, err := openDB(ctx, c, "paymesh-scenario")
	if err != nil {
		return err
	}
	defer d.Close()
	v, k, err := openVault(ctx, c, d)
	if err != nil {
		return err
	}
	failed := 0
	reports := make([]*scenario.Report, 0, len(files))
	for _, f := range files {
		rep := scenario.Run(ctx, f, scenario.Options{DB: d, Vault: v, Pepper: pepper(c, k), SettleTimeout: *timeout})
		reports = append(reports, rep)
		if !rep.Passed {
			failed++
		}
		if *asJSON {
			continue
		}
		mark := "PASS"
		switch {
		case !rep.Passed:
			mark = "FAIL"
		case rep.Skipped != "":
			mark = "SKIP"
		}
		stdout("%s  %s (%s, tenant %s)\n", mark, rep.Name, rep.Duration.Round(time.Millisecond), rep.TenantID)
		if rep.Skipped != "" {
			stdout("      %s\n", rep.Skipped)
		}
		for _, msg := range rep.Failures {
			stdout("      %s\n", msg)
		}
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(reports); err != nil {
			return err
		}
	} else {
		stdout("%d scenario(s), %d failed\n", len(reports), failed)
	}
	if failed > 0 {
		return &exitError{code: 1}
	}
	return nil
}
