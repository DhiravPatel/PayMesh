package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
)

// contractClient calls the wired server; contract.Handler checks each exchange.
type contractClient struct {
	t   *testing.T
	h   http.Handler
	key string
}

func (c *contractClient) call(want int, method, target, body string, hdr ...string) map[string]any {
	c.t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr = "198.51.100.7:5000"
	r.Header.Set("Authorization", "Bearer "+c.key)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if method != "GET" {
		r.Header.Set("Idempotency-Key", ids.New("idem_"))
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	if w.Code != want {
		c.t.Fatalf("%s %s: %d, want %d: %s", method, target, w.Code, want, w.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

// The operations merchants integrate with, called on the server as `paymesh serve` wires it, with
// every request field the contract documents: each must be accepted, and each response must have
// the documented shape.
func TestMerchantOperationsMatchTheContract(t *testing.T) {
	d := testdb.New(t)
	contract.Events(t, d)
	ctx := context.Background()
	env := map[string]string{"HOME": t.TempDir(), "PAYMESH_DATABASE_URL": d.Pool.Config().ConnString(), "PAYMESH_DATABASE_MAX_CONNS": "6"}
	c, err := config.Load(config.Options{Getenv: func(k string) string { return env[k] }, Local: true, Defaults: sandboxDefaults})
	if err != nil {
		t.Fatal(err)
	}
	if err := runInit(ctx, c, initOptions{tenantName: "Contract", country: "IN", currency: "INR", adminEmail: "admin@localhost", sandboxConnection: true}); err != nil {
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
	var tenantID, conn string
	var key *auth.APIKey
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT tenant_id, id FROM provider_connections LIMIT 1`).Scan(&tenantID, &conn)
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.Tenant(ctx, db.Scope{TenantID: tenantID, Environment: "test"}, func(tx db.Tx) (err error) {
		key, err = newKeys(d, peppers(c, s.kek), s.log).Create(ctx, tx, auth.NewKeySpec{TenantID: tenantID, Environment: "test", Kind: "secret", Name: "contract"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a := &contractClient{t: t, h: contract.Handler(t, srv.Handler()), key: key.Secret}
	str := func(m map[string]any, k string) string { v, _ := m[k].(string); return v }
	order := func() string { return ids.New("ord_") }
	now := time.Now().UTC()

	a.call(200, "GET", "/health/ready", "")
	a.call(200, "GET", "/health/live", "")
	a.call(200, "GET", "/v1/admin/license", "")
	cus := str(a.call(201, "POST", "/v1/customers", `{"name":"Asha Rao","email":"asha@example.com","phone":"+919876543210","reference":"c-1","metadata":{"segment":"vip"}}`), "id")
	a.call(200, "PATCH", "/v1/customers/"+cus, `{"name":"Asha R","email":"asha.r@example.com","phone":"+919876543211","reference":"c-2","metadata":{"segment":"gold"},
		"tax_id":"27AAPFU0939F1ZV","address":{"line1":"1 MG Road","city":"Pune","state":"MH","postal_code":"411001","country":"IN"}}`)
	a.call(200, "GET", "/v1/customers?limit=5&created%5Bgte%5D=2026-01-01T00:00:00Z", "")
	portal := str(a.call(201, "POST", "/v1/customer_portal/sessions", `{"customer":"`+cus+`","return_url":"https://shop.example/account","expires_in":600,
		"allow_details_update":true}`), "id")
	a.call(200, "GET", "/v1/customer_portal/sessions?customer="+cus+"&status=open&limit=5", "")
	a.call(200, "POST", "/v1/customer_portal/sessions/"+portal+"/expire", "")
	a.call(200, "GET", "/v1/customer_portal/sessions?customer="+cus, "")
	a.call(201, "POST", "/v1/customers/"+cus+"/data_export", "")

	// Payments.
	const success = "instant_success"
	pay := func(want int, extra string, hdr ...string) map[string]any {
		t.Helper()
		return a.call(want, "POST", "/v1/payments", fmt.Sprintf(`{"amount":5000,"currency":"INR","order_id":%q,"return_url":"https://shop.example/return"%s}`, order(), extra), hdr...)
	}
	browser := `{"ip":"203.0.113.9","user_agent":"UA","accept_header":"*/*","language":"en-IN","screen_width":400,"screen_height":800,
		"screen_color_depth":24,"timezone_offset_minutes":-330,"javascript_enabled":true,"ip_country":"IN"}`
	address := `{"line1":"1 MG Road","line2":"2","city":"Pune","state":"MH","postal_code":"411001","country":"IN"}`
	full := pay(201, `,"payment_method":{"type":"card","card":{"network_preference":"visa","installments":1,"provider_hosted":true,"flow":"hosted"}},
		"capture_method":"manual","customer":{"id":"`+cus+`"},"description":"d","cancel_url":"https://shop.example/cancel","confirm":false,
		"routing":{"connection_id":"`+conn+`"},"expires_in":900,"statement_descriptor":"ACME","billing_address":`+address+`,"shipping_address":`+address+`,
		"browser_info":`+browser+`,"setup_future_usage":"off_session","metadata":{"k":"v"},"channel":"app"`)
	id := str(full, "id")
	a.call(200, "POST", "/v1/payments/"+id+"/confirm", `{"payment_method":"card","return_url":"https://shop.example/r2","browser_info":`+browser+`}`,
		"PayMesh-Sandbox-Scenario", success)
	a.call(200, "POST", "/v1/payments/"+id+"/capture", `{"amount":4000,"final":true}`)
	a.call(200, "GET", "/v1/payments/"+id+"?expand%5B%5D=attempts&expand%5B%5D=refunds", "")
	methods := a.call(200, "GET", "/v1/customers/"+cus+"/payment_methods?limit=10", "")["data"].([]any)
	if len(methods) != 1 {
		t.Fatalf("setup_future_usage saved %d methods", len(methods))
	}
	saved := pay(201, `,"payment_method":{"type":"card","card":{"token":"`+str(methods[0].(map[string]any), "id")+`"}},"customer":{"id":"`+cus+`"},"off_session":true`)
	if saved["status"] != "succeeded" {
		t.Fatalf("a saved method charged without the customer: %v %v", saved["status"], saved["failure_code"])
	}
	a.call(200, "DELETE", "/v1/customers/"+cus+"/payment_methods/"+str(methods[0].(map[string]any), "id"), "")
	a.call(200, "GET", "/v1/payment_methods?amount=5000&currency=INR", "")
	a.call(200, "POST", "/v1/payments/"+str(pay(201, `,"payment_method":"upi"`), "id")+"/cancel", `{"reason":"abandoned"}`)

	// Refunds.
	paid := str(pay(201, `,"payment_method":"card"`, "PayMesh-Sandbox-Scenario", success), "id")
	ref := a.call(201, "POST", "/v1/refunds", `{"payment_id":"`+paid+`","amount":100,"reason":"duplicate","speed":"instant","refund_reference":"r-1","metadata":{"k":"v"}}`)
	a.call(201, "POST", "/v1/payments/"+paid+"/refunds", `{"amount":100,"reason":"other","speed":"normal","refund_reference":"r-2","metadata":{"k":"v"}}`)
	a.call(200, "POST", "/v1/refunds/"+str(ref, "id")+"/sync", "")
	if got := a.call(200, "GET", "/v1/refunds/"+str(ref, "id"), ""); got["simulated"] != true {
		t.Errorf("a sandbox refund is not marked simulated: %v", got)
	}
	a.call(200, "POST", "/v1/payments/"+paid+"/sync", "")

	// Invoices.
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE tenants SET settings = settings || '{"invoicing": {"legal_name": "Acme Pvt Ltd", "address": {"line1": "1 MG Road",
			"state": "KA", "country": "IN"}, "tax_id": "29AAGCB7383J1Z4", "tax_rate": 1800, "code": "998314"}}' WHERE id = $1`, tenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	inv := str(a.call(201, "POST", "/v1/payments/"+str(saved, "id")+"/invoice?expand%5B%5D=customer_pii", `{"buyer":{"name":"Asha R","tax_id":"27AAPFU0939F1ZV",
		"address":`+address+`},"lines":[{"description":"Shoes","code":"6403","quantity":1,"unit":"pair","amount":3000,"tax_rate":1200},
		{"description":"Delivery","amount":2000}],"place_of_supply":"MH","note":"PO 7"}`), "id")
	a.call(200, "GET", "/v1/invoices/"+inv+"?expand%5B%5D=customer_pii", "")
	a.call(201, "POST", "/v1/invoices/"+inv+"/credit_notes", `{"amount":500,"reason":"Goodwill"}`)
	a.call(200, "GET", "/v1/invoices?limit=5&kind=credit_note&invoice_id="+inv, "")
	a.call(200, "GET", "/v1/payments/"+paid+"/timeline", "")

	// Review.
	a.call(200, "PUT", "/v1/admin/risk_rules", `{"rules":[{"id":"big","when":{"field":"amount","op":"gt","value":900000},"action":"review","reason":"big","enabled":true,"score":10},
		{"id":"kp","when":{"field":"ip_country","op":"eq","value":"KP"},"action":"block"}],"fail_mode":"open"}`)
	held := a.call(201, "POST", "/v1/payments", fmt.Sprintf(`{"amount":950000,"currency":"INR","order_id":%q,"payment_method":"upi","return_url":"https://shop.example/r"}`, order()))
	a.call(200, "POST", "/v1/payments/"+str(held, "id")+"/review", `{"decision":"approve"}`)

	// Mandates.
	start, end := now.Add(time.Minute).Format(time.RFC3339), now.AddDate(1, 0, 0).Format(time.RFC3339)
	for _, frequency := range []string{"daily", "weekly", "monthly", "quarterly", "half_yearly", "yearly", "as_presented"} {
		pay(201, `,"payment_method":{"type":"upi","upi":{"flow":"collect","vpa":"asha@okbank"}},"customer":{"id":"`+cus+`"},
			"mandate":{"amount_rule":"max","max_amount":90000,"frequency":"`+frequency+`","start_at":"`+start+`","end_at":"`+end+`"}`)
	}
	m := str(a.call(201, "POST", "/v1/mandates", `{"customer_id":"`+cus+`","method":{"type":"upi","upi":{"flow":"collect","vpa":"asha@okbank"}},"amount_rule":"max",
		"max_amount":90000,"currency":"INR","frequency":"monthly","end_at":"`+end+`","return_url":"https://shop.example/m","connection_id":"`+conn+`","metadata":{"k":"v"}}`), "id")
	var sim string
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM sandbox_objects WHERE kind='mandate' ORDER BY created_at DESC LIMIT 1`).Scan(&sim)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.sbx.SimAct(ctx, sim, "approve"); err != nil {
		t.Fatal(err)
	}
	if err := s.eng.InquireMandate(ctx, db.Scope{TenantID: tenantID, Environment: "test"}, m); err != nil {
		t.Fatal(err)
	}
	if got := a.call(200, "GET", "/v1/mandates/"+m, ""); got["status"] != "active" {
		t.Fatalf("mandate %v", got)
	}
	a.call(200, "GET", "/v1/mandates?limit=3&customer_id="+cus, "")
	a.call(201, "POST", "/v1/mandates/"+m+"/executions", fmt.Sprintf(`{"amount":5000,"debit_at":%q,"order_id":%q,"description":"d","metadata":{"k":"v"}}`,
		now.Add(48*time.Hour).Format(time.RFC3339), order()))
	a.call(200, "POST", "/v1/mandates/"+m+"/pause", "")
	if e, _ := a.call(409, "POST", "/v1/mandates/"+m+"/executions", fmt.Sprintf(`{"amount":5000,"order_id":%q}`, order()))["error"].(map[string]any); e["code"] != "mandate_not_active" {
		t.Errorf("paused mandate: %v", e)
	}
	a.call(200, "POST", "/v1/mandates/"+m+"/resume", "")
	a.call(200, "POST", "/v1/mandates/"+m+"/revoke", "")

	// Plans and subscriptions.
	plan := str(a.call(201, "POST", "/v1/plans", `{"name":"Gold","description":"d","amount":5000,"currency":"INR","frequency":"monthly","trial_days":0,"metadata":{"k":"v"}}`), "id")
	failing := str(a.call(201, "POST", "/v1/plans", `{"name":"Declined","amount":5002,"currency":"INR","frequency":"monthly"}`), "id") // the bank declines ...02
	a.call(201, "POST", "/v1/plans", `{"name":"Milk","amount":4900,"currency":"INR","frequency":"daily"}`)
	a.call(200, "GET", "/v1/plans?limit=1&active=true", "")
	a.call(200, "PATCH", "/v1/plans/"+plan, `{"name":"Gold","description":"e","active":true,"metadata":{}}`)
	a.call(200, "GET", "/v1/plans/"+plan, "")
	a.call(201, "POST", "/v1/coupons", `{"code":"welcome10","name":"Welcome","percent_off":1000,"duration":"repeating","duration_periods":3,"max_redemptions":5,
		"redeem_by":"2099-01-01T00:00:00Z","metadata":{"k":"v"}}`)
	coupon := str(a.call(201, "POST", "/v1/coupons", `{"name":"Fifty off","amount_off":5000,"currency":"INR","duration":"forever"}`), "id")
	a.call(200, "GET", "/v1/coupons?limit=1&active=true&code=welcome10", "")
	a.call(200, "PATCH", "/v1/coupons/"+coupon, `{"name":"Fifty","active":true,"metadata":{}}`)
	a.call(200, "GET", "/v1/coupons/"+coupon, "")
	subscription := str(a.call(201, "POST", "/v1/subscriptions", `{"customer_id":"`+cus+`","plan_id":"`+plan+`","method":{"type":"upi"},"max_amount":9000,
		"connection_id":"`+conn+`","return_url":"https://shop.example/m","total_cycles":12,"notify_customer":true,"metadata":{"k":"v"},"coupon":"WELCOME10"}`), "id")
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM sandbox_objects WHERE kind='mandate' ORDER BY created_at DESC LIMIT 1`).Scan(&sim)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.sbx.SimAct(ctx, sim, "approve"); err != nil {
		t.Fatal(err)
	}
	if err := s.eng.InquireMandate(ctx, db.Scope{TenantID: tenantID, Environment: "test"}, str(a.call(200, "GET", "/v1/subscriptions/"+subscription, ""), "mandate_id")); err != nil {
		t.Fatal(err)
	}
	if got := a.call(200, "PATCH", "/v1/subscriptions/"+subscription, `{"coupon":"`+coupon+`"}`); got["coupon_id"] != coupon || got["coupon_periods_left"] != nil {
		t.Fatalf("coupon not given: %v", got)
	}
	a.call(200, "GET", "/v1/subscriptions/"+subscription+"/plan_change_preview?plan_id="+failing, "")
	if got := a.call(200, "PATCH", "/v1/subscriptions/"+subscription, `{"plan_id":"`+failing+`","proration":"next_payment","total_cycles":24,"metadata":{"k":"w"},"coupon":null}`); got["coupon_id"] != nil {
		t.Fatalf("coupon not taken away: %v", got)
	}
	if got := a.call(200, "POST", "/v1/subscriptions/"+subscription+"/bill_now", ""); got["status"] != "past_due" {
		t.Fatalf("declined subscription %v", got)
	}
	charge := str(a.call(200, "GET", "/v1/subscriptions/"+subscription+"/charges?limit=1", "")["data"].([]any)[0].(map[string]any), "id")
	a.call(200, "POST", "/v1/subscriptions/"+subscription+"/charges/"+charge+"/retry", "")
	a.call(200, "POST", "/v1/subscriptions/"+subscription+"/charges/"+charge+"/void", "")
	a.call(200, "POST", "/v1/subscriptions/"+subscription+"/pause", "")
	a.call(200, "POST", "/v1/subscriptions/"+subscription+"/resume", "")
	if got := a.call(200, "POST", "/v1/subscriptions/"+subscription+"/mandate_change", `{"method":{"type":"upi"},"max_amount":9000,"connection_id":"`+conn+`",
		"return_url":"https://shop.example/m"}`); got["pending_mandate"] == nil {
		t.Fatalf("mandate change not pending: %v", got)
	}
	a.call(200, "POST", "/v1/subscriptions/"+subscription+"/mandate_change/cancel", "")
	a.call(200, "POST", "/v1/subscriptions/"+subscription+"/cancel", `{"at_period_end":true,"reason":"r"}`)
	a.call(200, "POST", "/v1/subscriptions/"+subscription+"/cancel", "")
	// A credit left when it ended, paid back from a payment of the subscription.
	if err := d.System(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE subscriptions SET pending_amount=-150 WHERE id=$1`, subscription); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO subscription_charges (id, tenant_id, environment, subscription_id, plan_id, cycle, period_start, period_end,
			amount, currency, status, lines, payment_id) SELECT $2, tenant_id, environment, id, plan_id, 99, now(), now(), 5000, currency, 'paid', '[]', $3
			FROM subscriptions WHERE id=$1`, subscription, ids.New(ids.SubscriptionCharge), paid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := a.call(200, "POST", "/v1/subscriptions/"+subscription+"/refund_credit", `{"amount":100,"reason":"requested_by_customer"}`); got["refundable_credit"] != 50.0 {
		t.Fatalf("credit refund: %v", got)
	}
	a.call(200, "GET", "/v1/subscriptions?limit=3&status=active,cancelled&customer_id="+cus, "")

	// Checkout and payment links.
	session := func() map[string]any {
		t.Helper()
		return a.call(201, "POST", "/v1/checkout/sessions", fmt.Sprintf(`{"amount":5000,"currency":"INR","order_id":%q,"allowed_methods":["upi","card"],
			"method_order":["card","upi"],"customer":{"id":%q},"return_url":"https://shop.example/r","ui":{"mode":"hosted","locale":"en","theme":{"primary_color":"#111111"}},
			"expires_in":600,"description":"d","metadata":{"k":"v"}}`, order(), cus))
	}
	cs := session()
	secret := str(cs, "client_secret")
	a.call(200, "GET", "/v1/checkout/sessions/"+str(cs, "id"), "")
	a.call(200, "GET", "/v1/checkout/sessions/"+str(cs, "id")+"/public", "", "Authorization", "", "PayMesh-Client-Secret", secret)
	// The customer's browser sends this one: the address and country in it must not reach risk rules.
	paying := a.call(200, "POST", "/v1/checkout/sessions/"+str(cs, "id")+"/pay", `{"payment_method":"upi","browser_info":`+strings.Replace(browser, `"IN"`, `"KP"`, 1)+`}`,
		"Authorization", "", "PayMesh-Client-Secret", secret)
	if p, _ := paying["payment"].(map[string]any); p["status"] != "requires_customer_action" {
		t.Errorf("session payment %v", p)
	}
	a.call(422, "POST", "/v1/checkout/sessions/"+str(cs, "id")+"/otp", `{"otp":"123456"}`, "Authorization", "", "PayMesh-Client-Secret", secret)
	a.call(200, "POST", "/v1/checkout/sessions/"+str(session(), "id")+"/expire", "")
	link := str(a.call(201, "POST", "/v1/payment_links", `{"amount":5000,"currency":"INR","description":"d","expires_at":"`+end+`","max_uses":2,
		"customer_notify":{"email":"asha@example.com","phone":"+919876543210"},"allowed_methods":["upi"],"return_url":"https://shop.example/r","metadata":{"k":"v"}}`), "id")
	if l := a.call(200, "GET", "/v1/payment_links/"+link+"?expand%5B%5D=qr_code", ""); !strings.HasPrefix(str(l, "qr_code"), "<svg") {
		t.Errorf("qr_code %v", l["qr_code"])
	}
	a.call(200, "GET", "/v1/payments?payment_link_id="+link, "")
	a.call(400, "POST", "/v1/payment_links/"+link+"/send", "") // test links are not e-mailed
	a.call(200, "GET", "/v1/payment_links?limit=2&status=active&reference=INV-7", "")
	a.call(200, "PATCH", "/v1/payment_links/"+link, `{"description":"d2","reference":"INV-7","reminder_days":[2,5],"remind_before_expiry":true,"max_uses":null}`)
	a.call(200, "POST", "/v1/payment_links/"+link+"/deactivate", "")
	a.call(200, "POST", "/v1/payment_links/"+link+"/activate", "")
	a.call(201, "POST", "/v1/payment_links", `{"amount":90000,"currency":"INR","accept_partial":true,"min_partial_amount":10000,"reference":"INV-8"}`)
	a.call(201, "POST", "/v1/payment_links", `{"amount":50000,"currency":"INR","amount_type":"customer_choice","min_amount":10000,"max_amount":500000,"presets":[25000,100000]}`)

	// Payment pages and batches.
	payPage := a.call(201, "POST", "/v1/payment_pages", `{"title":"Workshop","description":"Two hours","slug":"contract-workshop","currency":"INR",
		"items":[{"name":"Place","description":"One seat","amount":50000,"amount_type":"fixed","required":true,"max_quantity":4,"stock":20},
		{"name":"Gift","amount":1000,"amount_type":"customer_choice","min_amount":100,"max_amount":9000}],
		"customer_fields":{"name":"required","email":"required","phone":"optional"},"fields":[{"key":"level","label":"Level","type":"select","required":true,"options":["A","B"]}],
		"button_text":"Book","success_message":"Thanks","theme_color":"#112233","allowed_methods":["upi"],"return_url":"https://shop.example/r","metadata":{"k":"v"},"expires_at":"`+end+`"}`)
	pageID, item := str(payPage, "id"), str(payPage["items"].([]any)[0].(map[string]any), "id")
	if p := a.call(200, "GET", "/v1/payment_pages/"+pageID+"?expand%5B%5D=qr_code", ""); !strings.HasPrefix(str(p, "qr_code"), "<svg") {
		t.Errorf("qr_code of a page: %v", p["qr_code"])
	}
	a.call(200, "GET", "/v1/payment_pages?limit=2&status=active", "")
	a.call(200, "PATCH", "/v1/payment_pages/"+pageID, `{"title":"Workshop 2","description":"","slug":"contract-workshop-2","items":[{"id":"`+item+`","name":"Seat","amount":60000}],
		"customer_fields":{"email":"optional"},"fields":[],"button_text":"","success_message":"","theme_color":"","allowed_methods":[],"return_url":"","metadata":{},"expires_at":null}`)
	a.call(200, "POST", "/v1/payment_pages/"+pageID+"/deactivate", "")
	a.call(200, "POST", "/v1/payment_pages/"+pageID+"/activate", "")
	for _, buyer := range []string{"a@example.com", "b@example.com"} {
		r := httptest.NewRequest("POST", "/page/contract-workshop-2", strings.NewReader("qty_"+item+"=1&email="+buyer))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("order on a payment page: %d %s", w.Code, w.Body)
		}
	}
	orders := a.call(200, "GET", "/v1/payment_page_orders?limit=5&status=open&payment_page_id="+pageID+"&created%5Bgte%5D=2026-01-01T00:00:00Z", "")["data"].([]any)
	if len(orders) != 2 {
		t.Fatalf("orders %v", orders)
	}
	a.call(200, "GET", "/v1/payment_page_orders/"+str(orders[0].(map[string]any), "id")+"?expand%5B%5D=customer_pii", "")
	a.call(409, "POST", "/v1/payment_page_orders/"+str(orders[0].(map[string]any), "id")+"/restock", `{"lines":[{"item_id":"`+item+`","quantity":1}]}`) // open orders hold no stock
	// A paid order goes back into stock.
	{
		r := httptest.NewRequest("POST", "/page/contract-workshop-2", strings.NewReader("qty_"+item+"=2&email=c@example.com"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		loc, err := url.Parse(w.Header().Get("Location"))
		if w.Code != http.StatusSeeOther || err != nil {
			t.Fatalf("paid page order: %d %v", w.Code, err)
		}
		pcs, secret := path.Base(loc.Path), loc.Query().Get("client_secret")
		pay := a.call(200, "POST", "/v1/checkout/sessions/"+pcs+"/pay", `{"payment_method":"upi"}`, "Authorization", "", "PayMesh-Client-Secret", secret)
		pid := str(pay["payment"].(map[string]any), "id")
		var sim, attempt string
		if err := d.System(ctx, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT o.id, a.id FROM sandbox_objects o JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
				WHERE a.payment_id = $1 AND o.kind = 'payment' ORDER BY o.created_at DESC LIMIT 1`, pid).Scan(&sim, &attempt)
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.sbx.SimAct(ctx, sim, "approve"); err != nil {
			t.Fatal(err)
		}
		if err := s.eng.Inquire(ctx, db.Scope{TenantID: tenantID, Environment: "test"}, attempt, ""); err != nil {
			t.Fatal(err)
		}
		paidOrder := a.call(200, "GET", "/v1/payment_page_orders?status=paid&payment_id="+pid, "")["data"].([]any)
		if len(paidOrder) != 1 {
			t.Fatalf("paid page order %v", paidOrder)
		}
		if open := a.call(200, "GET", "/v1/payment_page_orders?status=open&payment_id="+pid, "")["data"].([]any); len(open) != 0 {
			t.Fatalf("status=open lists a paid order: %v", open)
		}
		a.call(200, "POST", "/v1/payment_page_orders/"+str(paidOrder[0].(map[string]any), "id")+"/restock", `{"lines":[{"item_id":"`+item+`","quantity":1}]}`)
	}
	batch := str(a.call(201, "POST", "/v1/batches", `{"type":"payment_links","name":"June","rows":[{"amount":100,"currency":"INR"},{"amount":200,"currency":"INR"}]}`), "id")
	a.call(201, "POST", "/v1/batches", `{"type":"refunds","rows":[{"payment_id":"`+paid+`","amount":10,"currency":"INR","reason":"other","speed":"normal","refund_reference":"b-1","metadata":{"k":"v"}},{"order_id":"o-1"}]}`)
	a.call(200, "GET", "/v1/batches/"+batch, "")
	a.call(200, "GET", "/v1/batches?type=payment_links&status=pending", "")
	a.call(200, "GET", "/v1/batches/"+batch+"/rows?status=pending&limit=1", "")
	a.call(200, "POST", "/v1/batches/"+batch+"/cancel", "")

	// Alerts.
	channel := str(a.call(201, "POST", "/v1/admin/alert_channels", `{"type":"email","name":"Ops","email":"ops@example.com","alerts":["breaker_open"]}`), "id")
	a.call(200, "GET", "/v1/admin/alert_channels", "")
	a.call(200, "PATCH", "/v1/admin/alert_channels/"+channel, `{"name":"On-call","alerts":["*"],"status":"active"}`)
	if r := a.call(200, "POST", "/v1/admin/alert_channels/"+channel+"/test", ""); r["sent"] != true {
		t.Errorf("test message %v", r)
	}
	a.call(200, "DELETE", "/v1/admin/alert_channels/"+channel, "")

	// Customer messages, to a relay of ours.
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer relay.Close()
	mep := str(a.call(201, "POST", "/v1/admin/message_endpoints", `{"url":"`+relay.URL+`/sms","channel":"sms","kinds":["payment_link","receipt"]}`), "id")
	a.call(200, "GET", "/v1/admin/message_endpoints", "")
	a.call(200, "PATCH", "/v1/admin/message_endpoints/"+mep, `{"kinds":["payment_link"],"status":"active"}`)
	if r := a.call(200, "POST", "/v1/admin/message_endpoints/"+mep+"/test", `{"to":"+919800000000"}`); r["delivered"] != true {
		t.Errorf("test message %v", r)
	}
	a.call(201, "POST", "/v1/payment_links", `{"amount":5000,"currency":"INR","customer_notify":{"phone":"+919800000001"}}`)
	a.call(200, "GET", "/v1/admin/customer_messages?limit=5", "")
	a.call(200, "DELETE", "/v1/admin/message_endpoints/"+mep, "")
	if err := s.d.Tenant(ctx, db.Scope{TenantID: tenantID, Environment: "test"}, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO alerts (id, tenant_id, environment, kind, subject, severity, summary, opened_at, last_seen_at)
			VALUES ($1, $2, 'test', 'capture_failed', 'pay_x', 'critical', 's', now(), now())`, ids.New(ids.Alert), tenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if l, _ := a.call(200, "GET", "/v1/admin/alerts?status=open", "")["data"].([]any); len(l) == 0 {
		t.Error("no alerts listed")
	}

	// Reports.
	day := now.AddDate(0, 0, -1).Format("2006-01-02") + "T00:00:00Z"
	run := str(a.call(201, "POST", "/v1/admin/reconciliation/runs", `{"connection_id":"`+conn+`","source":"provider_api","period_start":"`+day+`","period_end":"`+day+`"}`), "id")
	if err := s.recon.Execute(ctx, db.Scope{TenantID: tenantID, Environment: "test"}, run); err != nil {
		t.Fatal(err)
	}
	a.call(200, "GET", "/v1/admin/reconciliation/runs?limit=2", "")
	a.call(200, "GET", "/v1/admin/reconciliation/runs/"+run, "")
	a.call(200, "GET", "/v1/admin/reconciliation/runs/"+run+"/items?limit=2", "")
	item = ids.New(ids.ReconItem)
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO reconciliation_items (id, tenant_id, environment, run_id, outcome, details, status)
			VALUES ($1,$2,'test',$3,'amount_mismatch','{}','open')`, item, tenantID, run)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a.call(200, "POST", "/v1/admin/reconciliation/items/"+item+"/resolve", `{"resolution":"ignore","note":"checked by hand"}`)
	day2 := now.Format("2006-01-02") + "T00:00:00Z"
	if err := s.recon.Execute(ctx, db.Scope{TenantID: tenantID, Environment: "test"}, str(a.call(201, "POST", "/v1/admin/reconciliation/runs",
		`{"connection_id":"`+conn+`","source":"provider_api","period_start":"`+day2+`","period_end":"`+day2+`"}`), "id")); err != nil {
		t.Fatal(err)
	}
	payout, _ := a.call(200, "GET", "/v1/admin/settlements?limit=1", "")["data"].([]any)
	if len(payout) == 0 {
		t.Fatal("the run stored no payout")
	}
	stl := "/v1/admin/settlements/" + str(payout[0].(map[string]any), "id")
	a.call(200, "GET", stl, "")
	a.call(200, "GET", stl+"/transactions?limit=2", "")
	a.call(200, "POST", stl+"/bank_check", `{"status":"received","note":"statement"}`)
	a.call(200, "GET", "/v1/admin/settlements/summary?connection_id="+conn, "")
	window := "from=" + now.AddDate(0, 0, -2).Format(time.RFC3339) + "&to=" + now.Format(time.RFC3339)
	a.call(200, "GET", "/v1/admin/reconciliation/fee_audit?"+window, "")
	a.call(200, "GET", "/v1/admin/analytics/overview", "")
	a.call(200, "GET", "/v1/admin/analytics/timeseries?metric=success_rate&"+window, "")
	a.call(200, "GET", "/v1/admin/analytics/summary?group_by=connection&"+window, "")
	a.call(200, "GET", "/v1/admin/analytics/subscriptions?interval=week", "")
	a.call(200, "GET", "/v1/admin/analytics/revenue?interval=week&"+window, "")
	a.call(200, "GET", "/v1/admin/analytics/breakdown?dimension=source&"+window, "")
	a.call(200, "GET", "/v1/admin/analytics/customers?limit=5", "")
	a.call(200, "GET", "/v1/admin/analytics/funnel", "")
	a.call(200, "GET", "/v1/admin/analytics/subscriptions/movements?limit=5&kind=new", "")

	// Every list filter: a value nothing has leaves nothing.
	a.call(201, "POST", "/v1/admin/webhook_endpoints", `{"url":"http://127.0.0.1:1/hooks","events":["*"],"description":"d","max_concurrency":2}`)
	for range 2 {
		a.call(201, "POST", "/v1/admin/blocklists/blocked_emails/entries", `{"kind":"email","value":"`+ids.New("x")+`@example.com","note":"n","expires_at":"`+end+`"}`)
	}
	const future, past = "2099-01-01T00:00:00Z", "2001-01-01T00:00:00Z"
	for _, l := range []struct {
		path    string
		filters []string
	}{
		{"/v1/payments", []string{"status=expired", "order_id=none", "customer_id=cus_none", "provider=stripe", "connection_id=conn_none", "payment_method_type=wallet",
			"currency=USD", "created[gte]=" + future, "created[lt]=" + past, "amount[gte]=99999999", "amount[lte]=1", "outcome_uncertain=true", "q=nothing-like-it", "mandate_id=man_none"}},
		{"/v1/refunds", []string{"payment_id=pay_none", "status=failed", "created[gte]=" + future, "created[lt]=" + past}},
		{"/v1/customers", []string{"reference=none", "email=none@example.com", "phone=%2B919999999999", "created[gte]=" + future, "created[lt]=" + past}},
		{"/v1/mandates", []string{"customer_id=cus_none", "status=expired", "connection_id=conn_none"}},
		{"/v1/plans", []string{"active=false"}},
		{"/v1/coupons", []string{"active=false", "code=NONE"}},
		{"/v1/subscriptions", []string{"customer_id=cus_none", "status=unpaid", "plan_id=plan_none", "mandate_id=mdt_none"}},
		{"/v1/events", []string{"type=dispute.created", "types[]=dispute.created", "object_id=none", "created[gte]=" + future, "created[lt]=" + past}},
		{"/v1/admin/connections", []string{"status=disabled", "provider=stripe"}},
		{"/v1/admin/routing/decisions", []string{"payment_id=pay_none"}},
		{"/v1/admin/blocklists/blocked_emails/entries", []string{"value=none@example.com"}},
		{"/v1/admin/webhook_endpoints", []string{"status=disabled"}},
		{"/v1/admin/reconciliation/runs", []string{"connection_id=conn_none", "status=failed"}},
		{"/v1/admin/reconciliation/runs/" + run + "/items", []string{"outcome=duplicate", "status=open"}},
		{"/v1/admin/settlements", []string{"connection_id=conn_none", "state=failed", "bank_status=missing", "settled[gte]=" + future, "settled[lt]=" + past}},
		{stl + "/transactions", nil},
		{"/v1/admin/audit_events", []string{"actor=none", "action=none.none", "object_id=none", "from=" + future, "to=" + past}},
		{"/v1/payment_links", nil},
		{"/v1/payment_pages", []string{"status=inactive"}},
		{"/v1/payment_page_orders", []string{"payment_page_id=ppg_none", "payment_id=pay_none", "created[gte]=" + future, "created[lt]=" + past}},
		{"/v1/batches", []string{"status=running"}},
		{"/v1/batches/" + batch + "/rows", []string{"status=failed"}},
		{"/v1/admin/api_keys", nil},
	} {
		get := func(q string) []any {
			t.Helper()
			d, _ := a.call(200, "GET", l.path+"?"+strings.NewReplacer("[", "%5B", "]", "%5D").Replace(q), "")["data"].([]any)
			return d
		}
		all := get("limit=100")
		if len(all) == 0 {
			t.Errorf("%s is empty: its filters are not tested", l.path)
		}
		for _, q := range l.filters {
			if n := len(get(q)); n != 0 {
				t.Errorf("%s?%s returned %d of %d rows", l.path, q, n, len(all))
			}
		}
		if len(all) < 2 {
			continue
		}
		id := func(v any) string { return str(v.(map[string]any), "id") }
		if one := get("limit=1"); len(one) != 1 || id(one[0]) != id(all[0]) {
			t.Errorf("%s?limit=1 returned %v", l.path, one)
		}
		if next := get("limit=1&starting_after=" + id(all[0])); len(next) != 1 || id(next[0]) != id(all[1]) {
			t.Errorf("%s: starting_after does not continue the list", l.path)
		}
	}

	// The operations above must also have passed the contract check.
	spec, err := contract.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range spec.Operations() {
		p := op.Path
		mine := strings.HasPrefix(p, "/v1/payment") || strings.HasPrefix(p, "/v1/mandates") || strings.HasPrefix(p, "/v1/plans") || strings.HasPrefix(p, "/v1/coupons") || strings.HasPrefix(p, "/v1/subscriptions") || strings.HasPrefix(p, "/v1/refunds") ||
			strings.HasPrefix(p, "/v1/checkout/") || strings.HasPrefix(p, "/v1/batches") || strings.HasPrefix(p, "/v1/admin/alert") || strings.HasPrefix(p, "/v1/admin/reconciliation/") ||
			strings.HasPrefix(p, "/v1/admin/settlements")
		if mine && !spec.Covered(op.Key()) && notCalled[op.Key()] == "" {
			t.Errorf("%s: no successful call was checked; add one here", op.Key())
		}
	}
}

// notCalled lists operations TestMerchantOperationsMatchTheContract does not call, and why.
var notCalled = map[string]string{
	"POST /v1/checkout/sessions/{id}/otp":    "always refused: no adapter takes one-time passwords yet",
	"POST /v1/payment_links/{id}/send":       "live links only; internal/checkout",
	"POST /v1/payments/{id}/transfers":       "needs recipients; checked by the contract client in TestTransfersSplitAPayment (transfers_test.go)",
	"GET /v1/payments/{id}/transfer_plan":    "needs recipients; checked by the contract client in TestSplitPlanOfAPayment (transferplans_test.go)",
	"GET /v1/refunds/{id}/transfer_reversal": "needs transfers; checked by the contract client in TestRefundTakesTransfersBack (refund_reversals_test.go)",
	"POST /v1/refunds/{id}/cancel":           "only refunds waiting for approval; internal/api",
}
