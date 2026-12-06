package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Dependency is one third-party component shipped in a build.
type Dependency struct {
	Ecosystem string `json:"ecosystem"` // go | npm
	Name      string `json:"name"`
	Version   string `json:"version"`
	License   string `json:"license"`
	Source    string `json:"source"` // where it ships: binary, web/dashboard, web/checkout
	// Verdict: allowed | review | denied (see licensePolicy).
	Verdict string `json:"verdict"`
}

// licensePolicy classifies SPDX-like identifiers for a product whose Community edition is
// Apache-2.0 (00 A-4). Copyleft licences that would bind the distributed binary are denied;
// weak copyleft (MPL, LGPL) and unknown licences need a human review.
func licensePolicy(id string) string {
	u := strings.ToUpper(id)
	switch {
	case u == "" || u == "UNKNOWN":
		return "review"
	case strings.Contains(u, "AGPL"), strings.Contains(u, "GPL") && !strings.Contains(u, "LGPL"),
		strings.Contains(u, "SSPL"), strings.Contains(u, "BUSL"), strings.Contains(u, "CC-BY-NC"):
		return "denied"
	case strings.Contains(u, "LGPL"), strings.Contains(u, "MPL"), strings.Contains(u, "EPL"), strings.Contains(u, "CDDL"):
		return "review"
	}
	for _, ok := range []string{"MIT", "APACHE", "BSD", "ISC", "0BSD", "UNLICENSE", "CC0", "PYTHON", "ZLIB", "BLUEOAK", "CC-BY-4.0", "WTFPL"} {
		if strings.Contains(u, ok) {
			return "allowed"
		}
	}
	return "review"
}

// classifyLicenseText recognises the common licence texts by distinctive phrases.
func classifyLicenseText(text string) string {
	t := strings.ToLower(text)
	switch {
	case strings.Contains(t, "gnu affero general public license"):
		return "AGPL"
	case strings.Contains(t, "gnu lesser general public license"):
		return "LGPL"
	case strings.Contains(t, "gnu general public license"):
		return "GPL"
	case strings.Contains(t, "mozilla public license"):
		return "MPL-2.0"
	case strings.Contains(t, "apache license") && strings.Contains(t, "version 2.0"):
		return "Apache-2.0"
	case strings.Contains(t, "permission is hereby granted, free of charge"):
		return "MIT"
	case strings.Contains(t, "redistribution and use in source and binary forms"):
		if strings.Contains(t, "neither the name") || strings.Contains(t, "names of its") {
			return "BSD-3-Clause"
		}
		return "BSD-2-Clause"
	case strings.Contains(t, "permission to use, copy, modify, and/or distribute this software"):
		return "ISC"
	}
	return "UNKNOWN"
}

// GoDependencies lists the modules linked into the given packages with their licences.
func GoDependencies(root string, pkgs ...string) ([]Dependency, error) {
	args := append([]string{"list", "-deps", "-f", "{{with .Module}}{{.Path}}\t{{.Version}}\t{{.Dir}}\t{{.Main}}{{end}}"}, pkgs...)
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	seen := map[string]bool{}
	var deps []Dependency
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) != 4 || f[3] == "true" || seen[f[0]] {
			continue
		}
		seen[f[0]] = true
		lic := "UNKNOWN"
		for _, name := range []string{"LICENSE", "LICENSE.txt", "LICENSE.md", "LICENCE", "COPYING"} {
			if b, err := os.ReadFile(filepath.Join(f[2], name)); err == nil {
				lic = classifyLicenseText(string(b))
				break
			}
		}
		deps = append(deps, Dependency{Ecosystem: "go", Name: f[0], Version: f[1], License: lic, Source: "binary", Verdict: licensePolicy(lic)})
	}
	sort.Slice(deps, func(i, j int) bool { return deps[i].Name < deps[j].Name })
	return deps, sc.Err()
}

// NPMDependencies lists the production (non-dev) packages of a package-lock.json (lockfile v2/v3).
func NPMDependencies(lockPath, source string) ([]Dependency, error) {
	b, err := os.ReadFile(lockPath)
	if err != nil {
		return nil, err
	}
	var lock struct {
		Packages map[string]struct {
			Version string `json:"version"`
			License any    `json:"license"`
			Dev     bool   `json:"dev"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(b, &lock); err != nil {
		return nil, fmt.Errorf("%s: %w", lockPath, err)
	}
	var deps []Dependency
	for path, p := range lock.Packages {
		if path == "" || p.Dev {
			continue
		}
		name := path[strings.LastIndex(path, "node_modules/")+len("node_modules/"):]
		lic := "UNKNOWN"
		switch v := p.License.(type) {
		case string:
			lic = v
		case map[string]any:
			if t, ok := v["type"].(string); ok {
				lic = t
			}
		}
		deps = append(deps, Dependency{Ecosystem: "npm", Name: name, Version: p.Version, License: lic, Source: source, Verdict: licensePolicy(lic)})
	}
	sort.Slice(deps, func(i, j int) bool { return deps[i].Name < deps[j].Name })
	return deps, nil
}

// WriteLicenseMarkdown renders the scan; denied entries first.
func WriteLicenseMarkdown(w io.Writer, deps []Dependency) error {
	rank := map[string]int{"denied": 0, "review": 1, "allowed": 2}
	sort.SliceStable(deps, func(i, j int) bool { return rank[deps[i].Verdict] < rank[deps[j].Verdict] })
	counts := map[string]int{}
	for _, d := range deps {
		counts[d.Verdict]++
	}
	bw := bufio.NewWriter(w)
	fmt.Fprintf(bw, "# Licence scan\n\nShipped third-party components: %d (allowed %d, review %d, denied %d).\n\n",
		len(deps), counts["allowed"], counts["review"], counts["denied"])
	fmt.Fprintf(bw, "Policy: permissive licences are allowed; weak copyleft and unrecognised licences need review; strong copyleft and source-available licences are denied for the Apache-2.0 Community build.\n\n")
	fmt.Fprintf(bw, "| Verdict | Ecosystem | Component | Version | Licence | Ships in |\n|---|---|---|---|---|---|\n")
	for _, d := range deps {
		fmt.Fprintf(bw, "| %s | %s | %s | %s | %s | %s |\n", d.Verdict, d.Ecosystem, d.Name, d.Version, d.License, d.Source)
	}
	return bw.Flush()
}
