package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// A connection that customers cannot use yet is tested with a payment pinned to it. Each check
// passes because of real traffic, and starts again when the credentials or settings change.
func TestConnectionCheck(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	env := map[string]string{"HOME": t.TempDir(), "PAYMESH_DATABASE_URL": d.Pool.Config().ConnString(), "PAYMESH_DATABASE_MAX_CONNS": "6"}
	c, err := config.Load(config.Options{Getenv: func(k string) string { return env[k] }, Local: true, Defaults: sandboxDefaults})
	if err != nil {
		t.Fatal(err)
	}
	if err := runInit(ctx, c, initOptions{tenantName: "Check", country: "IN", currency: "INR", adminEmail: "admin@localhost", sandboxConnection: true}); err != nil {
		t.Fatal(err)
	}
	s, err := build(ctx, c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.lookup.Close(); s.d.Close() })
	srv, err := s.apiServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close(ctx) })
	sc := db.Scope{Environment: "test"}
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT tenant_id FROM provider_connections LIMIT 1`).Scan(&sc.TenantID)
	}); err != nil {
		t.Fatal(err)
	}
	var key *auth.APIKey
	if err := d.Tenant(ctx, sc, func(tx db.Tx) (err error) {
		key, err = newKeys(d, peppers(c, s.kek), s.log).Create(ctx, tx, auth.NewKeySpec{TenantID: sc.TenantID, Environment: "test", Kind: "secret", Name: "check"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a := &contractClient{t: t, h: contract.Handler(t, srv.Handler()), key: key.Secret}
	str := func(m map[string]any, k string) string { v, _ := m[k].(string); return v }

	// Not for customers yet.
	conn := a.call(201, "POST", "/v1/admin/connections", `{"provider":"sandbox","display_name":"New","status":"disabled_for_new_payments"}`)
	id := str(conn, "id")
	if conn["status"] != "disabled_for_new_payments" || conn["verified_at"] != nil || conn["disabled_at"] == nil {
		t.Fatalf("created %v", conn)
	}
	a.call(400, "POST", "/v1/admin/connections", `{"provider":"sandbox","status":"disabled"}`)
	path := "/v1/admin/connections/" + id
	check := func(when string, want map[string]string) map[string]any {
		t.Helper()
		v := a.call(200, "GET", path+"/verification", "")
		all := true
		for _, k := range v["checks"].([]any) {
			k := k.(map[string]any)
			name, status := str(k, "name"), str(k, "status")
			if want[name] != status {
				t.Errorf("%s: %s is %s, want %s", when, name, status, want[name])
			}
			delete(want, name)
			all = all && status == "passed"
			if status == "passed" && name != "credentials" && (str(k, "payment_id") == "" || k["passed_at"] == nil) {
				t.Errorf("%s: %s has no evidence: %v", when, name, k)
			}
		}
		if len(want) > 0 || v["verified"] != all || (v["verified_at"] != nil) != all {
			t.Errorf("%s: missing %v in %v", when, want, v)
		}
		return v
	}
	const passed, pending = "passed", "pending"
	check("new", map[string]string{"credentials": passed, "payment": pending, "webhook": pending, "status_lookup": pending, "refund": pending})

	// Customers and API callers cannot reach it, with or without the internal flag.
	forced := `{"amount":5000,"currency":"INR","order_id":"o-1","payment_method":"upi","return_url":"https://shop.example/r","routing":{"connection_id":"` + id + `"`
	a.call(422, "POST", "/v1/payments", forced+`}}`)
	resp := a.call(400, "POST", "/v1/payments", forced+`,"test":true}}`)
	if e, _ := resp["error"].(map[string]any); e["param"] != "routing.test" {
		t.Errorf("routing.test: %v", resp)
	}

	// A test payment can.
	a.call(404, "POST", "/v1/admin/connections/conn_none/test_payment", `{"amount":5000,"currency":"INR"}`)
	a.call(400, "POST", path+"/test_payment", `{"amount":0,"currency":"INR"}`)
	a.call(422, "POST", path+"/test_payment", `{"amount":5000,"currency":"XPF"}`)
	pay := func() string {
		t.Helper()
		cs := a.call(201, "POST", path+"/test_payment", `{"amount":5000,"currency":"INR"}`)
		out := a.call(200, "POST", "/v1/checkout/sessions/"+str(cs, "id")+"/pay", `{"payment_method":"upi"}`, "Authorization", "", "PayMesh-Client-Secret", str(cs, "client_secret"))
		p, _ := out["payment"].(map[string]any)
		if p["status"] != "requires_customer_action" {
			t.Fatalf("test payment %v", p)
		}
		return str(p, "id")
	}
	settle := func(payment string) {
		t.Helper()
		var used, sim string
		if err := d.System(ctx, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT a.connection_id, o.id FROM payment_attempts a JOIN sandbox_objects o ON o.connection_id=a.connection_id AND o.kind='payment'
				WHERE a.payment_id=$1 ORDER BY o.created_at DESC LIMIT 1`, payment).Scan(&used, &sim)
		}); err != nil {
			t.Fatal(err)
		}
		if used != id {
			t.Fatalf("the test payment used %s, want %s", used, id)
		}
		if _, err := s.sbx.SimAct(ctx, sim, "approve"); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(when, name string) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if err := s.sbx.Tick(ctx); err != nil { // the simulated provider sends its webhooks
				t.Fatal(err)
			}
			for _, k := range a.call(200, "GET", path+"/verification", "")["checks"].([]any) {
				if k := k.(map[string]any); k["name"] == name && k["status"] == passed {
					return
				}
			}
			if time.Now().After(end) {
				t.Fatalf("%s: %s did not pass", when, name)
			}
		}
	}
	first := pay()
	settle(first)
	a.call(200, "POST", "/v1/payments/"+first+"/sync", "")
	check("paid", map[string]string{"credentials": passed, "payment": passed, "webhook": pending, "status_lookup": passed, "refund": pending})
	if err := d.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE connection_checks SET passed_at = passed_at - interval '10 minutes' WHERE connection_id=$1 AND tenant_id=$2 AND name='payment'`, id, sc.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check("webhook overdue", map[string]string{"credentials": passed, "payment": passed, "webhook": "failed", "status_lookup": passed, "refund": pending})

	a.call(201, "POST", "/v1/refunds", `{"payment_id":"`+first+`"}`)
	bg, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = s.worker().Run(bg) }()
	t.Cleanup(func() { s.hooks.Close(); stop(); <-done })
	wait("workers on", "webhook")
	wait("workers on", "refund")
	check("all", map[string]string{"credentials": passed, "payment": passed, "webhook": passed, "status_lookup": passed, "refund": passed})
	if got := a.call(200, "GET", path, ""); got["verified_at"] == nil {
		t.Errorf("verified connection %v", got)
	}

	// A new name changes nothing; new settings may mean another provider account.
	a.call(200, "PATCH", path, `{"display_name":"Renamed"}`)
	if got := a.call(200, "GET", path, ""); got["verified_at"] == nil {
		t.Error("renaming the connection reset its check")
	}
	old := pay()
	a.call(200, "PATCH", path, `{"settings":{"sandbox_profile":{"webhook_delay":"1s"}}}`)
	settle(old) // started before the change: proves nothing
	a.call(200, "POST", "/v1/payments/"+old+"/sync", "")
	check("reset", map[string]string{"credentials": passed, "payment": pending, "webhook": pending, "status_lookup": pending, "refund": pending})

	a.call(200, "POST", path+"/disable", `{"status":"disabled"}`)
	if e, _ := a.call(409, "POST", path+"/test_payment", `{"amount":5000,"currency":"INR"}`)["error"].(map[string]any); e["code"] != "connection_disabled" {
		t.Errorf("disabled connection: %v", e)
	}
}
