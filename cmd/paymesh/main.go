// Command paymesh is the single PayMesh binary: the API server, the background worker and the
// operator/developer CLI (02 §2.6, 13 §13.5).
//
//	paymesh serve [api|worker|all]       run the server (default mode from PAYMESH_MODE)
//	paymesh migrate up|status|down-to    database migrations (forward-only)
//	paymesh init                          create a master key, migrate, first tenant, admin, test key
//	paymesh doctor                        environment checks
//	paymesh healthcheck                   container HEALTHCHECK probe of /health/live
//	paymesh sandbox start                 local sandbox: setup, API and worker in one command
//	paymesh sandbox clock show|advance    sandbox clock (test environment)
//	paymesh sandbox scenario run <file>   run a failure-simulator scenario (12 §12.3)
//	paymesh listen --forward-to <url>     relay events to a local URL (07 §7.3)
//	paymesh trigger <event-type>          emit a test event
//	paymesh connection|routing|payments   API helpers (use PAYMESH_SECRET_KEY)
//	paymesh keys rotate-dek|rewrap|reindex-lookups|pepper-status   key rotation
//	paymesh users reset-mfa|password-reset-link      account recovery by the operator
//	paymesh license show|install          Enterprise licence
//	paymesh audit verify|anchor           verify the audit log (chain, MACs, anchor); print an anchor
//	paymesh verify invariants             domain invariant checks (15.6)
//	paymesh version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"syscall"
)

// Set by the linker: -X main.version=... -X main.commit=... -X main.date=...
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

// command is one CLI verb.
type command struct {
	name    string
	summary string
	run     func(ctx context.Context, args []string) error
}

// errUsage asks main to print the command's usage and exit with status 2.
var errUsage = errors.New("usage")

// exitError carries a specific exit status.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func commands() []command {
	return []command{
		{"serve", "Run the API server and/or worker", cmdServe},
		{"migrate", "Apply or inspect database migrations", cmdMigrate},
		{"init", "First-run setup: master key, migrations, tenant, admin user, test API key", cmdInit},
		{"doctor", "Check database, migrations, keys, clock and configuration", cmdDoctor},
		{"go-live", "Check that an account is ready for real payments (live secret key; exit 3 if not)", cmdGoLive},
		{"healthcheck", "Probe /health/live (container HEALTHCHECK)", cmdHealthcheck},
		{"sandbox", "Start a local sandbox, move its clock, run failure scenarios", cmdSandbox},
		{"listen", "Relay events from PayMesh to a local URL", cmdListen},
		{"trigger", "Emit a test event (test environment)", cmdTrigger},
		{"connection", "Manage provider connections through the API", cmdConnection},
		{"routing", "Validate, simulate, activate and replay routing policies", cmdRouting},
		{"payments", "Inspect payments through the API", cmdPayments},
		{"keys", "Vault key rotation and secret pepper status", cmdKeys},
		{"users", "Recover dashboard accounts: remove second factors, create a password reset link", cmdUsers},
		{"license", "Show or install the Enterprise licence", cmdLicense},
		{"audit", "Verify the audit log or print an anchor of its head", cmdAudit},
		{"verify", "Verify domain invariants", cmdVerify},
		{"backup", "Create, verify and restore encrypted database backups", cmdBackup},
		{"adapter", "Scaffold and test provider adapters (developer tool)", cmdAdapter},
		{"plugin", "Check, pin and sign out-of-process adapter plugins", cmdPlugin},
		{"version", "Print the version", cmdVersion},
	}
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "PayMesh %s — payment orchestration\n\nUsage: paymesh <command> [flags]\n\nCommands:\n", version)
	cs := commands()
	sort.Slice(cs, func(i, j int) bool { return cs[i].name < cs[j].name })
	for _, c := range cs {
		fmt.Fprintf(w, "  %-12s %s\n", c.name, c.summary)
	}
	fmt.Fprintf(w, "\nRun 'paymesh <command> -h' for the command's flags. Configuration: environment variables\n"+
		"PAYMESH_* or paymesh.yaml (docs/reference/configuration.md).\n")
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 1 && args[0] == "help" {
		args = append(slices.Clone(args[1:]), "-h") // "paymesh help backup create" is "paymesh backup create -h"
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		usage(os.Stdout)
		return 0
	}
	if args[0] == "-v" || args[0] == "--version" {
		args[0] = "version"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	for _, c := range commands() {
		if c.name != args[0] {
			continue
		}
		err := c.run(ctx, args[1:])
		var ee *exitError
		switch {
		case err == nil:
			return 0
		case errors.Is(err, flag.ErrHelp):
			return 0
		case errors.Is(err, errUsage):
			return 2
		case errors.As(err, &ee):
			if ee.msg != "" {
				fmt.Fprintln(os.Stderr, "paymesh:", ee.msg)
			}
			return ee.code
		default:
			fmt.Fprintln(os.Stderr, "paymesh "+c.name+":", err)
			return 1
		}
	}
	fmt.Fprintf(os.Stderr, "paymesh: unknown command %q\n\n", args[0])
	usage(os.Stderr)
	return 2
}

func cmdVersion(_ context.Context, args []string) error {
	fs := newFlags("version", "")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	fmt.Printf("paymesh %s (commit %s, built %s, %s edition)\n", version, commit, date, editionName)
	return nil
}

// parseFlags parses flags wherever they appear among the arguments, so both
// "paymesh backup verify x.dump --scratch-database-url u" and the flags-first order work. A
// "--" ends flag parsing; everything after it is positional. Positional arguments keep their
// order and are available through fs.Args() / fs.Arg(i) afterwards.
func parseFlags(fs *flag.FlagSet, args []string) error {
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return err
			}
			return errUsage // fs has printed the problem and the usage
		}
		rest := fs.Args()
		consumed := len(args) - len(rest)
		if consumed > 0 && args[consumed-1] == "--" {
			pos = append(pos, rest...)
			break
		}
		if len(rest) == 0 {
			break
		}
		pos, args = append(pos, rest[0]), rest[1:]
	}
	// Leave fs.Args() holding exactly the positional arguments (flag values are kept).
	return fs.Parse(append([]string{"--"}, pos...))
}

// parseOnlyFlags is parseFlags for a command without positional arguments: a stray word (a typo,
// a forgotten flag name, an unquoted value with a space) is refused instead of ignored.
func parseOnlyFlags(fs *flag.FlagSet, args []string) error {
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	return maxArgs(fs, 0)
}

// maxArgs refuses more than n positional arguments.
func maxArgs(fs *flag.FlagSet, n int) error {
	if fs.NArg() <= n {
		return nil
	}
	fmt.Fprintf(fs.Output(), "unexpected argument %q\n", fs.Arg(n))
	fs.Usage()
	return errUsage
}

// newFlags returns a flag set whose usage line names the command.
func newFlags(name, synopsis string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: paymesh %s %s\n", name, synopsis)
		fs.PrintDefaults()
	}
	return fs
}

// subcommand dispatches "paymesh <group> <verb>".
func subcommand(ctx context.Context, group string, args []string, verbs map[string]func(context.Context, []string) error) error {
	names := make([]string, 0, len(verbs))
	for k := range verbs {
		names = append(names, k)
	}
	sort.Strings(names)
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintf(os.Stderr, "Usage: paymesh %s <%s> [flags]\nRun 'paymesh %s <subcommand> -h' for its arguments and flags.\n", group, strings.Join(names, "|"), group)
		if len(args) == 0 {
			return errUsage
		}
		return nil
	}
	fn, ok := verbs[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "paymesh %s: unknown subcommand %q (want %s)\n", group, args[0], strings.Join(names, ", "))
		return errUsage
	}
	return fn(ctx, args[1:])
}
