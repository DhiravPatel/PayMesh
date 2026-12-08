package main

import (
	"context"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/paymesh/paymesh/migrations"
)

func cmdMigrate(ctx context.Context, args []string) error {
	run := func(fn func(ctx context.Context, file string) error, synopsis string, positional int) func(context.Context, []string) error {
		return func(ctx context.Context, args []string) error {
			fs := newFlags("migrate", synopsis)
			file := fs.String("config", "", "config file (default: PAYMESH_CONFIG_FILE or ./paymesh.yaml)")
			if err := parseFlags(fs, args); err != nil {
				return err
			}
			if err := maxArgs(fs, positional); err != nil {
				return err
			}
			return fn(ctx, *file)
		}
	}
	return subcommand(ctx, "migrate", args, map[string]func(context.Context, []string) error{
		"up":      run(migrateUp, "up [-config file]", 0),
		"status":  run(migrateStatus, "status [-config file]", 0),
		"down-to": run(migrateDown, "down-to <version>", 1),
	})
}

func migrateUp(ctx context.Context, file string) error {
	c, err := loadConfig(file, true)
	if err != nil {
		return err
	}
	d, err := openDB(ctx, c, "paymesh-migrate")
	if err != nil {
		return err
	}
	defer d.Close()
	applied, err := d.Migrate(ctx, migrations.FS, func(format string, a ...any) { stdout(format+"\n", a...) })
	if err != nil {
		return err
	}
	if len(applied) == 0 {
		stdout("database is up to date\n")
	} else {
		stdout("applied %d migration(s)\n", len(applied))
	}
	return nil
}

func migrateStatus(ctx context.Context, file string) error {
	c, err := loadConfig(file, true)
	if err != nil {
		return err
	}
	d, err := openDB(ctx, c, "paymesh-migrate")
	if err != nil {
		return err
	}
	defer d.Close()
	applied, pending, err := d.MigrationStatus(ctx, migrations.FS)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "VERSION\tSTATUS\tAPPLIED AT")
	for _, a := range applied {
		fmt.Fprintf(tw, "%s\tapplied\t%s\n", a.Version, a.AppliedAt.UTC().Format(time.RFC3339))
	}
	for _, p := range pending {
		fmt.Fprintf(tw, "%s\tpending\t\n", p.Version)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(pending) > 0 {
		return &exitError{code: 3, msg: fmt.Sprintf("%d pending migration(s); run 'paymesh migrate up'", len(pending))}
	}
	return nil
}

// migrateDown refuses: migrations are forward-only (15.5). Rolling back means restoring a
// backup and running the previous binary, which is the documented procedure.
func migrateDown(_ context.Context, _ string) error {
	return &exitError{code: 2, msg: "migrations are forward-only (15.5): to roll back, restore the pre-upgrade backup " +
		"and run the previous release; schema changes follow expand → migrate → contract so mixed versions keep working"}
}
