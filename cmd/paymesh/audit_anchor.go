package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
)

// cmdAudit verifies the audit log and prints anchors of it (09 §9.4, threat model T23).
func cmdAudit(ctx context.Context, args []string) error {
	return subcommand(ctx, "audit", args, map[string]func(context.Context, []string) error{
		"verify": auditVerify,
		"anchor": auditAnchor,
	})
}

// auditVerify checks the prev_hash links, the row hashes, the MAC of every signed row and,
// with --anchor, that an anchor taken earlier is still in the chain unchanged. Exit 1 when
// anything fails.
func auditVerify(ctx context.Context, args []string) error {
	fs := newFlags("audit verify", "[--anchor file] [-config file]")
	file := fs.String("config", "", "config file")
	anchorFile := fs.String("anchor", "", "anchor JSON from 'paymesh audit anchor' (or an 'audit anchor' log line of the worker): its row must still be in the chain unchanged")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	// The KEK (full configuration) unwraps the audit key. With only the database configured the
	// chain is still checked, but signed rows cannot be, and fail.
	c, kerr := loadConfig(*file, false)
	if kerr != nil {
		var err error
		if c, err = loadConfig(*file, true); err != nil {
			return err
		}
	} else if _, err := buildKEK(c); err != nil {
		kerr = err
	}
	if kerr != nil {
		stderrf("warning: no usable key-encryption key, so the MACs of signed audit rows cannot be checked: %v\n", kerr)
	}
	var o audit.VerifyOptions
	if *anchorFile != "" {
		a, err := readAnchor(*anchorFile)
		if err != nil {
			return err
		}
		o.Anchor = &a
	}
	d, err := openDB(ctx, c, "paymesh-audit")
	if err != nil {
		return err
	}
	defer d.Close()
	res, err := audit.VerifyWith(ctx, d, o)
	if err != nil {
		return err
	}
	if res.OK {
		stdout("audit chain intact: %d row(s), head seq %d hash %s\n", res.Rows, res.HeadSeq, res.HeadHash)
	} else {
		stdout("audit chain BROKEN at seq %d: %s\n", res.BrokenAt, res.Reason)
		for _, p := range res.Problems[1:] {
			stdout("  seq %d: %s\n", p.Seq, p.Reason)
		}
		if res.ProblemsOmitted > 0 {
			stdout("  ... and %d more problem(s)\n", res.ProblemsOmitted)
		}
		for _, g := range res.Gaps {
			stdout("  gap: rows between seq %d and %d are missing\n", g.AfterSeq, g.BeforeSeq)
		}
	}
	stdout("  signed rows: %d MAC verified, %d not checkable; unsigned rows: %d legacy (before audit MACs), %d authenticated by a later signed row\n",
		res.MACChecked, res.MACUnchecked, res.LegacyRows, res.UnsignedRows)
	if a := res.Anchor; a != nil && a.OK {
		stdout("  anchor seq %d: present and unchanged\n", a.Seq)
	}
	if !res.OK {
		return &exitError{code: 1, msg: "the audit hash chain is broken"}
	}
	return nil
}

// auditAnchor prints the head of the chain as JSON {seq, hash, mac, created_at}. Keep it
// outside the database (a ticket, object storage with retention, a log): `audit verify
// --anchor` then detects deleted newest rows and a chain rewritten up to it.
func auditAnchor(ctx context.Context, args []string) error {
	fs := newFlags("audit anchor", "[-config file]")
	file := fs.String("config", "", "config file")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	c, err := loadConfig(*file, true)
	if err != nil {
		return err
	}
	d, err := openDB(ctx, c, "paymesh-audit")
	if err != nil {
		return err
	}
	defer d.Close()
	a, err := audit.Head(ctx, d)
	if errors.Is(err, db.ErrNotFound) {
		return &exitError{code: 1, msg: "the audit log is empty: nothing to anchor"}
	}
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(a)
}

func readAnchor(path string) (audit.Anchor, error) {
	var a audit.Anchor
	b, err := os.ReadFile(path)
	if err != nil {
		return a, fmt.Errorf("--anchor: %w", err)
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return a, fmt.Errorf("--anchor %s: %w", path, err)
	}
	if err := a.Validate(); err != nil {
		return a, fmt.Errorf("--anchor %s: %w", path, err)
	}
	return a, nil
}
