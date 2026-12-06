// Package scenario runs failure-simulator scenarios (12 §12.3): YAML files that set up sandbox
// connections, drive payments step by step, inject provider faults and assert the outcome.
//
// A run happens in-process against a real PostgreSQL database: the payments engine, the
// webhook pipeline (inbound and outbound) and the job runner are the production code; only the
// provider is the sandbox adapter, wrapped so that faults can be scripted per connection and
// operation and calls can be counted. Each run creates a fresh tenant, so scenarios never see
// each other's data.
//
// File format:
//
//	name: upi-timeout-after-accept-then-webhook-success
//	tenant: { connections: [cashfree_sbx: {profile: {idempotency: weak}}, razorpay_sbx: {}] }
//	routing: { strategy: priority, connections: [cashfree_sbx, razorpay_sbx] }
//	steps:
//	  - create_payment: { amount: 250000, currency: INR, method: { type: upi, upi: { flow: intent } } }
//	  - provider: cashfree_sbx
//	    on: create
//	    do: accept_then_drop_response
//	  - expect: { payment.status: processing, attempts: 1, provider_calls: { cashfree_sbx.create: 1 } }
//	  - advance_clock: 20s
//	  - provider: cashfree_sbx
//	    do: send_webhook
//	    with: { status: SUCCESS }
//	  - expect: { payment.status: succeeded, merchant_webhooks_delivered: 3 }
//
// Fault steps ("provider" with "on") arm a fault for the next call of that operation. Fault
// steps written directly after an action (as in the example above) are armed before the
// action runs, so a file reads in the order a person describes the story.
//
// Header keys besides name/tenant/routing/steps: description, tags (the "fast" tag puts a
// file in the set every pull request runs, 12 §12.4) and gap (a known product gap: the file
// is not run and its report says why). A connection may set sandbox_scenario, a named sandbox
// scenario applied to every payment created on that connection (as the
// PayMesh-Sandbox-Scenario header would, but per connection).
//
// Steps: create_payment, confirm, capture, cancel, refund, cancel_refund, sync, advance_clock, settle,
// provider (fault: on + do [+ always]; provider action: do = send_webhook|approve|decline|
// abandon|dispute|provider_refund), customer (approve|decline|abandon), expect.
//
// expect keys: payment.<field> / attempts / attempts.<i>.<field> / refunds / refund.<field>
// (latest refund), provider_calls {name.op: n}, provider_payments {name: n} (payments created
// at the simulated provider), events [types] (exact sequence for the payment),
// events_include [types], refund_events [types] (exact sequence for the latest refund),
// merchant_webhooks_delivered n, provider_webhooks_sent n (simulated provider webhooks sent
// for the payment, forged copies included), audit_include [actions], observations_include
// ["source:raw status"] (attempt observations; attempts.<i>.provider_status_raw and
// refund.provider_status_raw read the provider's raw status). Every run also checks
// the domain invariants of 03 §3.15 at the end (no over-refund, at most one succeeded
// attempt...).
package scenario

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// File is a parsed scenario.
type File struct {
	Name        string
	Description string
	Tags        []string
	Gap         string // known product gap: the scenario states the specified outcome but is not run
	Connections []ConnSpec
	Routing     *RoutingSpec
	Steps       []Step
	Path        string
}

// ConnSpec is one named sandbox connection.
type ConnSpec struct {
	Name       string
	Profile    map[string]any
	Methods    map[string][]string
	Currencies []string
	// SandboxScenario forces a named sandbox scenario on every create on this connection.
	SandboxScenario string
}

// HasTag reports whether the file carries a tag.
func (f *File) HasTag(tag string) bool {
	for _, t := range f.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

// RoutingSpec is the routing policy of the scenario.
type RoutingSpec struct {
	Strategy    string         `yaml:"strategy"`
	Connections []string       `yaml:"connections"`
	Weights     map[string]int `yaml:"weights"`
}

// Step is one step: Kind is the action ("create_payment", "expect", "provider"...), Args the
// rest of the step's keys.
type Step struct {
	Kind string
	Arg  any            // value of the action key (map, string, number)
	Opts map[string]any // other keys (provider steps: on, do, with, always)
	Line int
}

var actionKeys = []string{"create_payment", "confirm", "capture", "cancel", "refund", "cancel_refund", "sync", "advance_clock", "settle",
	"provider", "customer", "expect"}

// Load reads and validates a scenario file.
func Load(path string) (*File, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	f.Path = path
	return f, nil
}

// LoadDir loads every *.yaml / *.yml file of a directory, sorted by name.
func LoadDir(dir string) ([]*File, error) {
	var paths []string
	for _, pat := range []string{"*.yaml", "*.yml"} {
		m, err := filepath.Glob(filepath.Join(dir, pat))
		if err != nil {
			return nil, err
		}
		paths = append(paths, m...)
	}
	sort.Strings(paths)
	out := make([]*File, 0, len(paths))
	for _, p := range paths {
		f, err := Load(p)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// Parse decodes a scenario document.
func Parse(b []byte) (*File, error) {
	var doc struct {
		Name        string                          `yaml:"name"`
		Description string                          `yaml:"description"`
		Tags        []string                        `yaml:"tags"`
		Gap         string                          `yaml:"gap"`
		Tenant      struct{ Connections yaml.Node } `yaml:"tenant"`
		Routing     *RoutingSpec                    `yaml:"routing"`
		Steps       []yaml.Node                     `yaml:"steps"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	if doc.Name == "" {
		return nil, errors.New("name is required")
	}
	f := &File{Name: doc.Name, Description: doc.Description, Tags: doc.Tags, Gap: strings.TrimSpace(doc.Gap), Routing: doc.Routing}
	conns, err := parseConnections(&doc.Tenant.Connections)
	if err != nil {
		return nil, err
	}
	if len(conns) == 0 {
		conns = []ConnSpec{{Name: "sandbox"}}
	}
	f.Connections = conns
	known := map[string]bool{}
	for _, c := range conns {
		known[c.Name] = true
	}
	if f.Routing != nil {
		for _, n := range f.Routing.Connections {
			if !known[n] {
				return nil, fmt.Errorf("routing references unknown connection %q", n)
			}
		}
		for n := range f.Routing.Weights {
			if !known[n] {
				return nil, fmt.Errorf("routing weights reference unknown connection %q", n)
			}
		}
	}
	if len(doc.Steps) == 0 {
		return nil, errors.New("steps are required")
	}
	for i := range doc.Steps {
		var m map[string]any
		if err := doc.Steps[i].Decode(&m); err != nil {
			return nil, fmt.Errorf("step %d (line %d): %w", i+1, doc.Steps[i].Line, err)
		}
		st, err := stepOf(m)
		if err != nil {
			return nil, fmt.Errorf("step %d (line %d): %w", i+1, doc.Steps[i].Line, err)
		}
		st.Line = doc.Steps[i].Line
		if st.Kind == "provider" {
			name, _ := st.Arg.(string)
			if !known[name] {
				return nil, fmt.Errorf("step %d (line %d): unknown connection %q", i+1, st.Line, name)
			}
		}
		f.Steps = append(f.Steps, st)
	}
	return f, nil
}

// parseConnections accepts a map {name: spec} or a list of single-key maps [name: spec].
func parseConnections(n *yaml.Node) ([]ConnSpec, error) {
	if n.Kind == 0 {
		return nil, nil
	}
	type raw struct {
		Profile         map[string]any      `yaml:"profile"`
		Methods         map[string][]string `yaml:"methods"`
		Currencies      []string            `yaml:"currencies"`
		SandboxScenario string              `yaml:"sandbox_scenario"`
	}
	var out []ConnSpec
	add := func(name string, v *yaml.Node) error {
		var r raw
		if v != nil && v.Kind != yaml.ScalarNode {
			if err := v.Decode(&r); err != nil {
				return fmt.Errorf("connection %s: %w", name, err)
			}
		}
		for _, c := range out {
			if c.Name == name {
				return fmt.Errorf("connection %q declared twice", name)
			}
		}
		out = append(out, ConnSpec{Name: name, Profile: r.Profile, Methods: r.Methods, Currencies: r.Currencies,
			SandboxScenario: r.SandboxScenario})
		return nil
	}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if err := add(n.Content[i].Value, n.Content[i+1]); err != nil {
				return nil, err
			}
		}
	case yaml.SequenceNode:
		for _, item := range n.Content {
			switch item.Kind {
			case yaml.ScalarNode:
				if err := add(item.Value, nil); err != nil {
					return nil, err
				}
			case yaml.MappingNode:
				for i := 0; i+1 < len(item.Content); i += 2 {
					if err := add(item.Content[i].Value, item.Content[i+1]); err != nil {
						return nil, err
					}
				}
			default:
				return nil, errors.New("tenant.connections entries must be names or {name: spec}")
			}
		}
	default:
		return nil, errors.New("tenant.connections must be a list or a map")
	}
	return out, nil
}

func stepOf(m map[string]any) (Step, error) {
	var st Step
	for _, k := range actionKeys {
		if v, ok := m[k]; ok {
			if st.Kind != "" {
				return st, fmt.Errorf("a step has one action, found %s and %s", st.Kind, k)
			}
			st.Kind, st.Arg = k, v
		}
	}
	if st.Kind == "" {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		return st, fmt.Errorf("unknown step %v (want one of %s)", keys, strings.Join(actionKeys, ", "))
	}
	st.Opts = map[string]any{}
	for k, v := range m {
		if k != st.Kind {
			st.Opts[k] = v
		}
	}
	switch st.Kind {
	case "provider":
		do, _ := st.Opts["do"].(string)
		if do == "" {
			return st, errors.New("provider steps need do")
		}
		for k := range st.Opts {
			if k != "on" && k != "do" && k != "with" && k != "always" {
				return st, fmt.Errorf("unknown provider step key %q", k)
			}
		}
		if on, ok := st.Opts["on"].(string); ok {
			if !knownOps[on] {
				return st, fmt.Errorf("unknown operation %q", on)
			}
			if do != "none" && !knownFaults[do] {
				return st, fmt.Errorf("unknown fault %q", do)
			}
		} else if !providerActions[do] {
			return st, fmt.Errorf("unknown provider action %q (faults need on: <operation>)", do)
		}
	case "advance_clock":
		s, ok := st.Arg.(string)
		if !ok {
			return st, errors.New("advance_clock takes a duration like 20s")
		}
		if d, err := time.ParseDuration(s); err != nil || d <= 0 {
			return st, fmt.Errorf("advance_clock: invalid duration %q", s)
		}
	case "customer":
		if s, _ := st.Arg.(string); s != "approve" && s != "decline" && s != "abandon" {
			return st, errors.New("customer takes approve, decline or abandon")
		}
	case "expect":
		if _, ok := st.Arg.(map[string]any); !ok {
			return st, errors.New("expect takes a map of assertions")
		}
	default:
		for k := range st.Opts {
			if k != "expect_error" {
				return st, fmt.Errorf("unknown key %q on %s", k, st.Kind)
			}
		}
	}
	return st, nil
}

var providerActions = map[string]bool{"send_webhook": true, "approve": true, "decline": true, "abandon": true,
	"dispute": true, "provider_refund": true}
