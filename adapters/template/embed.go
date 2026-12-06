package template

import "embed"

// Files holds the scaffold's sources, tests, manifest, research record and fixtures, so that
// `paymesh adapter new` (cmd/paymesh/adapter.go) can copy them without a source checkout. This
// file itself is not copied into generated adapters.
//
//go:embed *.go *.yaml *.md fixtures
var Files embed.FS
