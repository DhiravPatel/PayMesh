package main

import (
	"strings"
	"testing"
)

// The IDs below use the prefix TST-ZZZ so they never match a real specification row.

func TestParseSpec(t *testing.T) {
	spec := strings.Join([]string{
		"# 12.5",
		"| ID | Setup | Expected |",
		"|---|---|---|",
		"| TST-ZZZ-001 | Tenant | 201, created |",
		"| TST-ZZZ-002 | | 400 `amount_invalid` |",
		"Text mentioning TST-ZZZ-003 outside a table row is not a definition.",
		"| TST-ZZZ-001 | duplicate row is ignored | |",
	}, "\n")
	got, err := ParseSpec(strings.NewReader(spec))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "TST-ZZZ-001" || got[1].ID != "TST-ZZZ-002" {
		t.Fatalf("rows = %+v", got)
	}
	if got[0].Description != "Tenant — 201, created" || got[0].Line != 4 {
		t.Fatalf("row 1 = %+v", got[0])
	}
	if got[1].Description != "400 `amount_invalid`" {
		t.Fatalf("empty cells must be dropped: %q", got[1].Description)
	}
}

func TestScanFileAttachesReferencesToTests(t *testing.T) {
	src := `package x

// TST-ZZZ-001: comment block directly above the test.
func TestOne(t *testing.T) {
	t.Run("TST-ZZZ-002 sub case", func(t *testing.T) {})
	// TST-ZZZ-003 inside the body
	t.Skip("GAP: provider has no such API")
}

// TST-ZZZ-004 is separated from the function by a blank line.

func TestTwo(t *testing.T) {
	// TST-ZZZ-005
	check()
}

func oneLiner() { return }

// TST-ZZZ-008 above a test that follows a one-line function.
func TestThree(t *testing.T) {}

func helper() {
	// TST-ZZZ-006 in a helper
	t.Skip("GAP: not a test function")
}
`
	refs := scanFile("x_test.go", strings.NewReader(src), true)
	want := map[string]Ref{
		"TST-ZZZ-001": {File: "x_test.go", Line: 3, Test: "TestOne"},
		"TST-ZZZ-002": {File: "x_test.go", Line: 5, Test: "TestOne/TST-ZZZ-002_sub_case"},
		"TST-ZZZ-003": {File: "x_test.go", Line: 6, Test: "TestOne", Gap: "provider has no such API"},
		"TST-ZZZ-005": {File: "x_test.go", Line: 13, Test: "TestTwo"},
	}
	for id, w := range want {
		rs := refs[id]
		if len(rs) != 1 || rs[0] != w {
			t.Errorf("%s: got %+v, want %+v", id, rs, w)
		}
	}
	if rs := refs["TST-ZZZ-008"]; len(rs) != 1 || rs[0].Test != "TestThree" {
		t.Errorf("after a one-line function: %+v", rs)
	}
	if len(refs["TST-ZZZ-004"]) != 0 {
		t.Errorf("a comment block not directly above a function must not attach: %+v", refs["TST-ZZZ-004"])
	}
	// The GAP skip after 003 must not leak back to 001/002, which precede another reference.
	if refs["TST-ZZZ-001"][0].Gap != "" || refs["TST-ZZZ-002"][0].Gap != "" {
		t.Errorf("gap leaked to earlier references")
	}
	// Helpers are scanned but have no test name; their GAP skips are ignored.
	if rs := refs["TST-ZZZ-006"]; len(rs) != 1 || rs[0].Test != "" || rs[0].Gap != "" {
		t.Errorf("helper reference = %+v", rs)
	}
}

func TestScanFileNonGo(t *testing.T) {
	refs := scanFile("test/scenarios/a.yaml", strings.NewReader("name: x # TST-ZZZ-007\nsteps: []\n"), false)
	if rs := refs["TST-ZZZ-007"]; len(rs) != 1 || rs[0].Line != 1 || rs[0].Test != "" {
		t.Fatalf("refs = %+v", rs)
	}
}

func TestTraceStatus(t *testing.T) {
	spec := []SpecTest{{ID: "A"}, {ID: "B"}, {ID: "C"}, {ID: "D"}, {ID: "E"}, {ID: "F"}}
	refs := map[string][]Ref{
		"A": {{Test: "TestA"}},
		"B": {{Test: "TestB/sub"}},
		"C": {{Test: "TestC", Gap: "later"}},
		"D": {{Test: "TestD"}, {Test: "TestD2"}},
		"E": {{File: "s.yaml"}},
	}
	results := map[string]string{"TestA": "pass", "TestB": "pass", "TestC": "skip", "TestD": "pass", "TestD2": "fail"}
	got := map[string]string{}
	for _, c := range Trace(spec, refs, results) {
		got[c.ID] = c.Status
	}
	want := map[string]string{"A": "pass", "B": "pass", "C": "gap", "D": "fail", "E": "covered", "F": "missing"}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s: status %s, want %s", id, got[id], w)
		}
	}
	// Without executed results, a labelled test counts as covered.
	for _, c := range Trace(spec[:1], refs, nil) {
		if c.Status != "covered" {
			t.Errorf("no results: %s", c.Status)
		}
	}
}

func TestLicencePolicy(t *testing.T) {
	for id, want := range map[string]string{
		"MIT": "allowed", "Apache-2.0": "allowed", "BSD-3-Clause": "allowed", "ISC": "allowed",
		"(MIT OR Apache-2.0)": "allowed", "MPL-2.0": "review", "LGPL-3.0": "review", "UNKNOWN": "review",
		"GPL-3.0": "denied", "AGPL-3.0-only": "denied", "SSPL-1.0": "denied", "": "review",
	} {
		if got := licensePolicy(id); got != want {
			t.Errorf("%q: %s, want %s", id, got, want)
		}
	}
	if got := classifyLicenseText("Permission is hereby granted, free of charge, to any person"); got != "MIT" {
		t.Errorf("MIT text: %s", got)
	}
	if got := classifyLicenseText("Apache License\nVersion 2.0, January 2004"); got != "Apache-2.0" {
		t.Errorf("Apache text: %s", got)
	}
	if got := classifyLicenseText("Redistribution and use in source and binary forms ... Neither the name of"); got != "BSD-3-Clause" {
		t.Errorf("BSD text: %s", got)
	}
}
