package scenario

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

func TestParseSpecExample(t *testing.T) {
	f, err := Load(filepath.Join("..", "..", "test", "scenarios", "upi-timeout-after-accept-then-webhook-success.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Connections) != 2 || f.Connections[0].Name != "cashfree_sbx" || f.Connections[0].Profile["idempotency"] != "weak" {
		t.Fatalf("connections = %+v", f.Connections)
	}
	if f.Routing == nil || f.Routing.Strategy != "priority" || len(f.Steps) != 6 {
		t.Fatalf("routing %+v, %d steps", f.Routing, len(f.Steps))
	}
}

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		"no name":            "steps: [{settle: null}]",
		"unknown step":       "name: x\nsteps: [{fly: 1}]",
		"two actions":        "name: x\nsteps: [{settle: null, sync: null}]",
		"unknown connection": "name: x\nsteps: [{provider: nope, on: create, do: connect_refused}]",
		"unknown fault":      "name: x\ntenant: {connections: [a]}\nsteps: [{provider: a, on: create, do: explode}]",
		"unknown op":         "name: x\ntenant: {connections: [a]}\nsteps: [{provider: a, on: fly, do: connect_refused}]",
		"bad duration":       "name: x\nsteps: [{advance_clock: soon}]",
		"routing unknown":    "name: x\nrouting: {strategy: priority, connections: [b]}\nsteps: [{settle: null}]",
		"unknown top key":    "name: x\nfoo: 1\nsteps: [{settle: null}]",
		"stray step key":     "name: x\nsteps: [{sync: null, with: 1}]",
	}
	for name, doc := range cases {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func TestExecutionOrderArmsFaultsBeforeAction(t *testing.T) {
	f, err := Parse([]byte(`name: x
tenant: {connections: [a]}
steps:
  - create_payment: {amount: 100}
  - provider: a
    on: create
    do: connect_refused
  - expect: {attempts: 1}
`))
	if err != nil {
		t.Fatal(err)
	}
	if !isFault(f.Steps[1]) || isFault(f.Steps[0]) {
		t.Fatal("fault classification")
	}
}

func TestLookupAndCompare(t *testing.T) {
	root := map[string]any{"payment": map[string]any{"status": "succeeded", "amount": float64(100)},
		"attempts": []any{map[string]any{"status": "failed"}, map[string]any{"status": "succeeded"}}}
	if v, ok := lookup(root, "attempts.1.status"); !ok || v != "succeeded" {
		t.Fatalf("lookup = %v %v", v, ok)
	}
	if v, _ := lookup(root, "attempts"); !same(2, v) {
		t.Fatal("list length comparison")
	}
	if v, _ := lookup(root, "payment.amount"); !same(100, v) {
		t.Fatal("numeric comparison")
	}
	if _, ok := lookup(root, "attempts.5.status"); ok {
		t.Fatal("out of range resolved")
	}
}

// TestScenarios runs the files of test/scenarios against PostgreSQL.
func TestScenarios(t *testing.T) {
	d := testdb.New(t)
	contract.Events(t, d)
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	files, err := LoadDir(filepath.Join("..", "..", "test", "scenarios"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no scenarios found")
	}
	// Every PR runs the files tagged "fast"; PAYMESH_TEST_FULL=1 (nightly) runs them all (12
	// §12.4). Files run one after another: the job runner, polls and outbox dispatch of a run
	// are not tenant-scoped and use that run's virtual clock, so parallel runs would interfere.
	full := os.Getenv("PAYMESH_TEST_FULL") == "1"
	// TST-SEC-003: every run logs into one capture, scanned for secrets, PANs and VPAs at the end.
	la := newLogAudit(t, d, v, key)
	defer la.check(t)
	for _, f := range files {
		t.Run(f.Name, func(t *testing.T) {
			if f.Gap != "" {
				t.Skip("GAP: " + f.Gap)
			}
			if !full && !f.HasTag("fast") {
				t.Skip("not in the fast set (tags: [fast]); PAYMESH_TEST_FULL=1 runs it")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			// SettleTimeout only bounds waiting: loaded CI machines settle slowly.
			rep := Run(ctx, f, la.options(Options{DB: d, Vault: v, SettleTimeout: time.Minute}))
			la.collect(t, f.Name, rep)
			if !rep.Passed {
				t.Fatalf("%s failed:\n  %s", f.Name, strings.Join(rep.Failures, "\n  "))
			}
		})
	}
}
