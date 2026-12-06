package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/policies"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// TST-RTE-007 at scale — phase 7 exit: routing replay 10k (17 §17.1: "routing replay
// reproduces 10k decisions"). The real payment engine routes payments over four sandbox
// connections and records its decisions (06 §6.11) while the inputs churn: policy versions
// are activated and rolled (priority, weighted, lowest_cost, fixed, caps, conditions on
// personal fields that are stored only as matched/not matched), breakers are forced open,
// daily counters grow, requests exclude or force connections, and some payments find no
// eligible provider. Every recorded decision is then replayed through
// POST /v1/admin/routing/decisions/{id}/replay, which must report it identical.
//
// PAYMESH_TEST_FULL=1 records and replays 10,000 decisions; the default is 400.
// PAYMESH_TEST_SEED fixes the seed (logged).
func TestReplayReproducesRecordedDecisionsAtScale(t *testing.T) {
	n := 400
	if os.Getenv("PAYMESH_TEST_FULL") == "1" {
		n = 10_000
	}
	seed := uint64(time.Now().UnixNano())
	if v := os.Getenv("PAYMESH_TEST_SEED"); v != "" {
		if _, err := fmt.Sscan(v, &seed); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("phase 7 exit: routing replay 10k — %d decisions, seed %d", n, seed)
	r := rand.New(rand.NewPCG(seed, 7))

	d := testdb.New(t)
	ctx := context.Background()
	s := db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_replay"), Environment: "test"}
	key, _ := vault.GenerateKey()
	kek, _ := vault.NewLocalKEK(key)
	v := vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sbx := all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: "http://localhost:8080"})
	reg, err := registry.New(d, v, append(all.Providers(), sbx), "http://localhost:8080", true, log)
	if err != nil {
		t.Fatal(err)
	}
	mon := health.New(health.Config{}, nil)
	facts := &risk.PGFacts{DB: d, Pepper: []byte("test-pepper-0123456789abcdef")}
	eng := payments.New(d, v, reg, mon, &risk.Engine{Facts: facts}, facts, &tenant.Cache{DB: d, TTL: time.Second},
		"http://localhost:8080", []byte("page-token-key-0123456789abcdef"), log)
	svc := New(Config{DB: d, Registry: reg, Health: mon, Facts: facts, Log: log})
	mux := http.NewServeMux()
	svc.Routes(mux)
	h := &harness{t: t, ctx: ctx, d: d, svc: svc, mon: mon, mux: mux, s: s,
		key: &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", KeyID: "key_replay", TenantID: s.TenantID, Environment: "test"}}

	// Four connections: different methods, amount limits and fees (lowest_cost differs).
	var conns []string
	connSpecs := []struct{ methods, limits, fees string }{
		{`{"upi":["intent","collect"],"card":[],"netbanking":[]}`, `{}`, `[{"method":"upi","percent_bps":0,"fixed":0},{"method":"card","percent_bps":200,"fixed":0,"tax_bps":1800}]`},
		{`{"upi":["intent","collect"],"card":[]}`, `{"upi":{"min_amount":100,"max_amount":5000000}}`, `[{"method":"card","percent_bps":180,"fixed":300}]`},
		{`{"upi":["intent"],"netbanking":[]}`, `{"netbanking":{"min_amount":50000}}`, `[{"method":"netbanking","percent_bps":120,"fixed":0}]`},
		{`{"card":[],"netbanking":[],"upi":["collect"]}`, `{"card":{"max_amount":2000000}}`, `[]`},
	}
	for i, c := range connSpecs {
		id := ids.New(ids.Connection)
		if err := d.Tenant(ctx, s, func(tx db.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
				enabled_methods, currencies, limits, fees, routing_order) VALUES ($1,$2,'test','sandbox',$3,'active',$4,'{INR}',$5,$6,$7)`,
				id, s.TenantID, fmt.Sprintf("Sandbox %d", i), c.methods, c.limits, c.fees, i)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		conns = append(conns, id)
	}
	var custs []string
	for i := range 3 {
		name := fmt.Sprintf("Customer %d", i)
		if err := d.Tenant(ctx, s, func(tx db.Tx) error {
			c, err := eng.Customers.Create(ctx, tx, s, customers.Params{Name: &name})
			if err == nil {
				custs = append(custs, c.ID)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	pick := func(k int) []string { // k distinct connections in random order
		p := r.Perm(len(conns))[:k]
		out := make([]string, k)
		for i, j := range p {
			out[i] = conns[j]
		}
		return out
	}
	strategy := func() map[string]any {
		switch r.IntN(5) {
		case 0, 1:
			return map[string]any{"type": "priority", "connections": pick(2 + r.IntN(3))}
		case 2:
			w := map[string]any{}
			for _, c := range pick(2 + r.IntN(2)) {
				w[c] = 1 + r.IntN(9)
			}
			return map[string]any{"type": "weighted", "weights": w}
		case 3:
			st := map[string]any{"type": "lowest_cost", "connections": "all_eligible"}
			if r.IntN(2) == 0 {
				st["caps"] = map[string]any{conns[r.IntN(4)]: map[string]any{"daily_count": 5 + r.IntN(40)}}
			}
			return st
		}
		return map[string]any{"type": "fixed", "connections": pick(1)}
	}
	condition := func() map[string]any {
		switch r.IntN(5) {
		case 0:
			return map[string]any{"field": "payment_method.type", "op": "eq", "value": []string{"upi", "card", "netbanking"}[r.IntN(3)]}
		case 1:
			return map[string]any{"field": "amount", "op": "gte", "value": 100 * (1 + r.IntN(20000))}
		case 2:
			return map[string]any{"field": "metadata.segment", "op": "eq", "value": []string{"gold", "silver"}[r.IntN(2)]}
		case 3:
			return map[string]any{"field": "customer.id", "op": "in", "value": []string{custs[r.IntN(3)], custs[r.IntN(3)]}}
		}
		return map[string]any{"all": []any{
			map[string]any{"field": "payment_method.type", "op": "eq", "value": "upi"},
			map[string]any{"field": "amount", "op": "lt", "value": 1_000_000},
		}}
	}
	policyDoc := func(name string) []byte {
		var rules []any
		for i := range 1 + r.IntN(4) {
			rules = append(rules, map[string]any{"id": fmt.Sprintf("r%d", i), "when": condition(), "strategy": strategy()})
		}
		fb := map[string]any{"type": []string{"priority", "lowest_cost"}[r.IntN(2)], "connections": "all_eligible"}
		b, _ := json.Marshal(map[string]any{"name": name, "defaults": map[string]any{"max_attempts": 1 + r.IntN(3)}, "rules": rules, "fallback": fb})
		return b
	}
	var policyIDs []string
	activate := func() {
		for try := 0; ; try++ {
			err := d.Tenant(ctx, s, func(tx db.Tx) error {
				cs, err := reg.ListScope(ctx, tx, s)
				if err != nil {
					return err
				}
				vin := routing.ValidationInput{Connections: reg.RoutingInfo(ctx, cs)}
				if len(policyIDs) < 2 {
					rec, err := policies.Create(ctx, tx, s, fmt.Sprintf("replay-%d", len(policyIDs)), "", policyDoc("p"))
					if err != nil {
						return err
					}
					if _, err := policies.Activate(ctx, tx, s, rec.ID, nil, "test", vin); err != nil {
						return err
					}
					policyIDs = append(policyIDs, rec.ID)
					return nil
				}
				id := policyIDs[r.IntN(len(policyIDs))]
				if _, err := policies.Activate(ctx, tx, s, id, policyDoc("p"), "test", vin); err != nil {
					return err
				}
				_, err = policies.SetDefault(ctx, tx, s, id)
				return err
			})
			if err == nil {
				return
			}
			if try > 50 {
				t.Fatalf("no valid policy after 50 tries: %v", err)
			}
		}
	}
	activate()
	activate()

	methods := []func() *sdk.PaymentMethod{
		func() *sdk.PaymentMethod {
			return &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}}
		},
		func() *sdk.PaymentMethod {
			return &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: "someone@okbank"}}
		},
		func() *sdk.PaymentMethod { return &sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{}} },
		func() *sdk.PaymentMethod {
			return &sdk.PaymentMethod{Type: sdk.MethodNetbanking, Netbanking: &sdk.NetbankingMethod{BankCode: "HDFC"}}
		},
	}
	noEligible := 0
	for i := range n {
		if i > 0 && i%50 == 0 {
			activate()
		}
		if r.IntN(10) == 0 { // breaker churn: stored in the decision's snapshot
			c, m := conns[r.IntN(4)], []sdk.MethodType{sdk.MethodUPI, sdk.MethodCard, sdk.MethodNetbanking}[r.IntN(3)]
			state := routing.HealthForcedOpen
			if r.IntN(2) == 0 {
				state = ""
			}
			mon.Override(c, m, state)
		}
		p := payments.CreateParams{Amount: 100 * int64(1+r.IntN(30000)), Currency: "INR", OrderID: ids.New("ord_"),
			Method: methods[r.IntN(len(methods))](), Confirm: true, ReturnURL: "https://merchant.example/return",
			Metadata: map[string]string{"segment": []string{"gold", "silver", "bronze"}[r.IntN(3)]}}
		if r.IntN(2) == 0 {
			p.Customer = &payments.CustomerParams{ID: custs[r.IntN(3)]}
		}
		switch r.IntN(12) {
		case 0:
			p.Routing = &payments.RoutingOverride{Exclude: pick(1 + r.IntN(2))}
		case 1:
			p.Routing = &payments.RoutingOverride{ConnectionID: conns[r.IntN(4)]}
		}
		if _, err := eng.Create(ctx, s, p); err != nil {
			if ae, ok := apierr.As(err); ok && ae.Code == "routing_no_eligible_provider" {
				noEligible++
				continue
			}
			t.Fatalf("payment %d: %v", i, err)
		}
	}

	var decisions []string
	if err := d.TenantRead(ctx, s, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM routing_decisions WHERE tenant_id=$1 ORDER BY created_at, id`, s.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			decisions = append(decisions, id)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(decisions) < n {
		t.Fatalf("recorded %d decisions for %d payments", len(decisions), n)
	}
	type shape struct{ policy, rule, strategy string }
	shapes := map[shape]int{}
	versions := map[string]bool{}
	excluded, draws, mismatches := 0, 0, 0
	for _, id := range decisions {
		code, out := h.do(h.key, "POST", "/v1/admin/routing/decisions/"+id+"/replay", map[string]any{})
		rp, _ := out["replay"].(map[string]any)
		if code != 200 || rp["identical"] != true || len(rp["differences"].([]any)) != 0 {
			mismatches++
			if mismatches <= 5 {
				t.Errorf("decision %s not reproduced: %d %v", id, code, rp)
			}
			continue
		}
		pv := fmt.Sprintf("%v@%v", out["policy_id"], out["policy_version"])
		versions[pv] = true
		mr, _ := out["matched_rule"].(string)
		st, _ := out["strategy"].(string)
		shapes[shape{pv, mr, st}]++
		if ex, _ := out["excluded"].([]any); len(ex) > 0 {
			excluded++
		}
		if out["random_draw"] != nil {
			draws++
		}
	}
	if mismatches > 0 {
		t.Fatalf("%d of %d recorded decisions not reproduced by replay", mismatches, len(decisions))
	}
	t.Logf("replayed %d recorded decisions identically (%d policy versions, %d policy/rule/strategy shapes, %d with exclusions, "+
		"%d weighted draws, %d without an eligible provider)", len(decisions), len(versions), len(shapes), excluded, draws, noEligible)
}
