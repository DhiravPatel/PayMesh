//go:build !enterprise

package main

import (
	"context"
	"encoding/json"
	"os"

	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/edition"
)

const editionName = "community"

// loadEdition returns the Community provider: Enterprise features stay off (REQ-ED-001).
func loadEdition(_ context.Context, _ *config.Config, _ *db.DB) (edition.Provider, error) {
	return edition.Community{}, nil
}

func cmdLicense(ctx context.Context, args []string) error {
	return subcommand(ctx, "license", args, map[string]func(context.Context, []string) error{
		"show": func(context.Context, []string) error {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(edition.Community{}.Status())
		},
		"install": func(context.Context, []string) error {
			return &exitError{code: 2, msg: "this is the Community edition build; licences apply to builds made with -tags enterprise"}
		},
	})
}
