package scenario

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/adapters/all"
)

// TestMagicValueCoverage: every row of the sandbox's magic-value table (12 §12.2.2 amounts,
// VPAs, refund amounts and the scenario header; 12 §12.2.3 profile settings) is exercised by at
// least one runnable scenario of test/scenarios. Files that declare a known gap do not count.
//
// phase 9 exit: all magic values covered by scenarios
func TestMagicValueCoverage(t *testing.T) {
	files, err := LoadDir(filepath.Join("..", "..", "test", "scenarios"))
	if err != nil {
		t.Fatal(err)
	}
	covered := map[string][]string{}
	gapOnly := map[string][]string{}
	for _, f := range files {
		for k := range magicRefs(f) {
			if f.Gap != "" {
				gapOnly[k] = append(gapOnly[k], f.Name)
				continue
			}
			covered[k] = append(covered[k], f.Name)
		}
	}
	values := all.SandboxMagicValues()
	if len(values) == 0 {
		t.Fatal("the sandbox magic-value table is empty")
	}
	for _, mv := range values {
		k := mv.Trigger + ":" + mv.Value
		if len(covered[k]) == 0 {
			t.Errorf("magic value %s (%s) is not exercised by any runnable scenario in test/scenarios (gap files: %v)",
				k, mv.Outcome, gapOnly[k])
			continue
		}
		sort.Strings(covered[k])
		t.Logf("%-40s %s", k, strings.Join(covered[k], ", "))
	}

	// The detector itself: a synthetic file references exactly what it uses.
	f, err := Parse([]byte(`name: x
tenant: { connections: [a: {profile: {idempotency: none, webhook_delay: 2s}}, b: {sandbox_scenario: instant_success}] }
steps:
  - create_payment: { amount: 1007, method: { type: upi, upi: { flow: collect, vpa: Slow@Sandbox } } }
  - create_payment: { amount: 1001, scenario: "15" }
  - refund: { amount: 512 }
`))
	if err != nil {
		t.Fatal(err)
	}
	got := magicRefs(f)
	for _, k := range []string{"amount:07", "vpa:slow@sandbox", "amount:15", "header:PayMesh-Sandbox-Scenario", "refund_amount:12",
		"scenario:IS", "profile:idempotency", "profile:idempotency=none", "profile:webhook_delay"} {
		if !got[k] {
			t.Errorf("detector missed %s (got %v)", k, got)
		}
	}
	if got["amount:01"] {
		t.Error("an amount overridden by the scenario header counted as its magic value")
	}
}

// magicRefs lists the magic values a scenario file actually exercises, as Trigger:Value keys.
func magicRefs(f *File) map[string]bool {
	refs := map[string]bool{}
	names := all.SandboxScenarios()
	code := func(s string) string {
		if c, ok := names[s]; ok {
			return c
		}
		if n, err := strconv.Atoi(s); err == nil && n >= 0 && n < 100 {
			return fmt.Sprintf("%02d", n)
		}
		return ""
	}
	addCode := func(c string) {
		if c != "" {
			refs[all.SandboxTriggerAmount+":"+c] = true
			refs[all.SandboxTriggerScenario+":"+c] = true
		}
	}
	unforced := false
	for _, c := range f.Connections {
		if c.SandboxScenario != "" {
			addCode(code(c.SandboxScenario))
		} else {
			unforced = true
		}
		for k, v := range c.Profile {
			refs[all.SandboxTriggerProfile+":"+k] = true
			refs[all.SandboxTriggerProfile+":"+k+"="+fmt.Sprint(v)] = true
		}
	}
	for _, st := range f.Steps {
		args, _ := st.Arg.(map[string]any)
		switch st.Kind {
		case "create_payment":
			if sc, ok := args["scenario"]; ok {
				refs[all.SandboxTriggerHeader+":"+all.SandboxScenarioHeader] = true
				addCode(code(fmt.Sprint(sc)))
			} else if amt, ok := num(args["amount"]); ok && unforced {
				refs[all.SandboxTriggerAmount+":"+fmt.Sprintf("%02d", amt%100)] = true
			}
			m := args["method"]
			if m == nil {
				m = args["payment_method"]
			}
			if pm, err := method(m); err == nil && pm.UPI != nil && pm.UPI.VPA != "" {
				refs[all.SandboxTriggerVPA+":"+strings.ToLower(pm.UPI.VPA)] = true
			}
		case "refund":
			if amt, ok := num(args["amount"]); ok {
				refs[all.SandboxTriggerRefundAmount+":"+fmt.Sprintf("%02d", amt%100)] = true
			}
		}
	}
	return refs
}
