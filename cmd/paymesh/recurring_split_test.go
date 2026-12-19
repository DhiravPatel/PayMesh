package main

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
)

// sandboxTime lets the sandbox send the webhooks of the next minute and takes them in.
func (b *batchTest) sandboxTime() {
	b.t.Helper()
	if _, err := b.s.sbx.AdvanceClock(b.ctx, b.sc.TenantID, time.Minute); err != nil {
		b.t.Fatal(err)
	}
	if err := b.s.sbx.Tick(b.ctx); err != nil {
		b.t.Fatal(err)
	}
	b.inbound()
}

// approved lets the customer approve a mandate.
func (b *batchTest) approved(mandate string) {
	b.t.Helper()
	sim := b.str(`SELECT id FROM sandbox_objects WHERE kind = 'mandate' AND reference = (SELECT provider_reference FROM mandates WHERE id = $1)`, mandate)
	if _, err := b.s.sbx.SimAct(b.ctx, sim, "approve"); err != nil {
		b.t.Fatal(err)
	}
	if err := b.s.eng.InquireMandate(b.ctx, b.sc, mandate); err != nil {
		b.t.Fatal(err)
	}
}

// lastCharge is the newest charge of a subscription.
func (b *batchTest) lastCharge(sub string) map[string]any {
	b.t.Helper()
	return b.call(200, "GET", "/v1/subscriptions/"+sub+"/charges?limit=1", "")["data"].([]any)[0].(map[string]any)
}

// submit posts a form of a hosted page and pays the checkout session it continues to.
func (b *batchTest) submit(path string, form url.Values) (session, payment string) {
	b.t.Helper()
	r := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	r.RemoteAddr = "198.51.100.7:5000"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil || u.Query().Get("client_secret") == "" {
		b.t.Fatalf("POST %s: %d, to %q: %s", path, w.Code, u, w.Body)
	}
	session = u.Path[strings.LastIndex(u.Path, "/")+1:]
	paying := b.call(200, "POST", "/v1/checkout/sessions/"+session+"/pay", `{"payment_method":"upi"}`, "Authorization", "",
		"PayMesh-Client-Secret", u.Query().Get("client_secret"))
	payment = paying["payment"].(map[string]any)["id"].(string)
	sim := b.str(`SELECT o.id FROM sandbox_objects o JOIN payment_attempts a ON a.provider_payment_id = o.id WHERE a.payment_id = $1 LIMIT 1`, payment)
	if _, err := b.s.sbx.SimAct(b.ctx, sim, "approve"); err != nil {
		b.t.Fatal(err)
	}
	b.sandboxTime()
	if b.str(`SELECT status FROM payments WHERE id = $1`, payment) != "succeeded" { // a connection without webhooks
		if err := b.s.eng.Inquire(b.ctx, b.sc, b.str(`SELECT id FROM payment_attempts WHERE payment_id = $1 ORDER BY id DESC LIMIT 1`, payment), ""); err != nil {
			b.t.Fatal(err)
		}
	}
	if p := b.call(200, "GET", "/v1/payments/"+payment, ""); p["status"] != "succeeded" {
		b.t.Fatalf("payment %v", p)
	}
	return session, payment
}

// wantShares carries the payment's plan out and checks what each recipient got.
func (b *batchTest) wantShares(payment string, want map[string]float64) {
	b.t.Helper()
	plan := b.planNow(payment)
	got := map[string]float64{}
	for _, id := range plan["transfer_ids"].([]any) {
		x := b.call(200, "GET", "/v1/transfers/"+id.(string), "")
		got[x["recipient_id"].(string)] += x["amount"].(float64)
	}
	if plan["status"] != "done" || fmt.Sprint(got) != fmt.Sprint(want) {
		b.t.Fatalf("plan %v made %v, want %v", plan, got, want)
	}
}

func (b *batchTest) subscriptionPlan(amount int) string {
	b.t.Helper()
	return b.call(201, "POST", "/v1/plans", fmt.Sprintf(`{"name":"Box","amount":%d,"currency":"INR","frequency":"monthly"}`, amount))["id"].(string)
}

func (b *batchTest) customer() string {
	b.t.Helper()
	return b.call(201, "POST", "/v1/customers", `{"name":"Asha","email":"asha@example.com","phone":"+919876543210"}`)["id"].(string)
}

// Every payment of a split subscription is split: its debits, with the plan in effect when each starts, and
// a failed charge the customer pays themselves. The debits go to the recipients' connection.
func TestSplitPlanOfASubscription(t *testing.T) {
	b := newBatchTest(t)
	one, two, cus := b.recipient("acc_one"), b.recipient("acc_two"), b.customer()
	good, declined := b.subscriptionPlan(50000), b.subscriptionPlan(50002) // the bank declines ...02
	body := func(more string) string {
		return fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"},"max_amount":90000,"return_url":"https://shop.example/m"%s}`, cus, good, more)
	}
	split := func(r string, percent float64) string {
		return fmt.Sprintf(`"transfers":[{"recipient_id":%q,"percent":%v}]`, r, percent)
	}
	// Amounts vary (coupons, proration): percent only. Another connection than the recipients' is refused.
	b.call(400, "POST", "/v1/subscriptions", body(fmt.Sprintf(`,"transfers":[{"recipient_id":%q,"amount":100}]`, one)))
	b.call(400, "POST", "/v1/subscriptions", body(`,"connection_id":"conn_01JZZZZZZZZZZZZZZZZZZZZZZZ",`+split(one, 10)))
	b.call(404, "POST", "/v1/subscriptions", body(`,`+split("trcp_01JZZZZZZZZZZZZZZZZZZZZZZZ", 10)))

	sub := b.call(201, "POST", "/v1/subscriptions", body(`,`+split(one, 12.5)))
	id, mandate := sub["id"].(string), sub["mandate_id"].(string)
	if tr, _ := sub["transfers"].([]any); len(tr) != 1 {
		t.Fatalf("subscription %v", sub)
	}
	if conn := b.call(200, "GET", "/v1/mandates/"+mandate, "")["connection_id"]; conn != b.str(`SELECT connection_id FROM transfer_recipients WHERE id = $1`, one) {
		t.Fatalf("mandate at %v", conn)
	}
	b.approved(mandate)
	b.call(200, "POST", "/v1/subscriptions/"+id+"/bill_now", "")
	b.sandboxTime()
	first := b.lastCharge(id)
	if first["status"] != "paid" {
		t.Fatalf("charge %v", first)
	}
	b.wantShares(first["payment_id"].(string), map[string]float64{one: 6250})

	// Fixed amounts and unknown recipients are refused, and leave the plan as it was.
	b.call(400, "PATCH", "/v1/subscriptions/"+id, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":100}]}`, one))
	b.call(404, "PATCH", "/v1/subscriptions/"+id, `{`+split("trcp_01JZZZZZZZZZZZZZZZZZZZZZZZ", 1)+`}`)
	if o := b.call(200, "PATCH", "/v1/subscriptions/"+id, `{"metadata":{"k":"v"}}`); fmt.Sprint(o["transfers"]) != fmt.Sprint(sub["transfers"]) {
		t.Fatalf("another change lost the plan: %v", o)
	}
	// The next debit is declined, and the customer pays the charge with the link: split by the new plan.
	b.call(200, "PATCH", "/v1/subscriptions/"+id, fmt.Sprintf(`{"plan_id":%q,%s}`, declined, split(two, 50)))
	b.call(200, "POST", "/v1/subscriptions/"+id+"/bill_now", "")
	b.sandboxTime()
	failed := b.lastCharge(id)
	link, _ := failed["pay_url"].(string)
	if failed["status"] == "paid" || link == "" {
		t.Fatalf("charge %v", failed)
	}
	if plan := b.planNow(failed["payment_id"].(string)); plan["status"] != "skipped" {
		t.Fatalf("plan of the declined debit %v", plan)
	}
	// The sandbox declines ...02 at the checkout too, so the customer pays another amount here.
	b.exec(`UPDATE subscription_charges SET amount = 50000 WHERE id = $1`, failed["id"])
	u, _ := url.Parse(link)
	_, paid := b.submit(u.Path, url.Values{})
	b.wantShares(paid, map[string]float64{two: 25000})
	if c := b.lastCharge(id); c["status"] != "paid" || c["payment_id"] != paid {
		t.Fatalf("charge the customer paid %v", c)
	}

	// Without a plan, the next debit is not split.
	if o := b.call(200, "PATCH", "/v1/subscriptions/"+id, fmt.Sprintf(`{"plan_id":%q,"transfers":null}`, good)); o["transfers"] != nil {
		t.Fatalf("plan not ended: %v", o)
	}
	b.call(200, "POST", "/v1/subscriptions/"+id+"/bill_now", "")
	b.sandboxTime()
	c := b.lastCharge(id)
	if c["status"] != "paid" || c["payment_id"] == paid {
		t.Fatalf("charge %v", c)
	}
	b.call(404, "GET", "/v1/payments/"+c["payment_id"].(string)+"/transfer_plan", "")
}

// What happens to a recipient after the plan was set never stops a debit: the plan fails, and says so.
func TestSplitSubscriptionDebitsWithADisabledRecipient(t *testing.T) {
	b := newBatchTest(t)
	one := b.recipient("acc_one")
	sub := b.call(201, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"},
		"transfers":[{"recipient_id":%q,"percent":10}]}`, b.customer(), b.subscriptionPlan(50000), one))
	b.approved(sub["mandate_id"].(string))
	b.call(200, "PATCH", "/v1/transfer_recipients/"+one, `{"status":"disabled"}`)
	b.call(200, "POST", "/v1/subscriptions/"+sub["id"].(string)+"/bill_now", "")
	b.sandboxTime()
	c := b.lastCharge(sub["id"].(string))
	if c["status"] != "paid" {
		t.Fatalf("charge %v", c)
	}
	pay := c["payment_id"].(string)
	if plan := b.planNow(pay); plan["status"] != "failed" || plan["failure_message"] == nil {
		t.Fatalf("plan %v", plan)
	}
	if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = 'transfer_plan.failed' AND object_id = $1`, pay); n != 1 {
		t.Fatalf("%d failed events", n)
	}
}

// A debit of a mandate takes a plan, by amount too; a provider that does not transfer mandate debits
// (Cashfree) is refused before the customer is debited.
func TestSplitPlanOfAMandateDebit(t *testing.T) {
	b := newBatchTest(t)
	one, cus := b.recipient("acc_one"), b.customer()
	m := b.call(201, "POST", "/v1/mandates", fmt.Sprintf(`{"customer_id":%q,"method":{"type":"upi"},"amount_rule":"max","max_amount":90000,"currency":"INR","frequency":"as_presented","return_url":"https://shop.example/m"}`, cus))["id"].(string)
	b.approved(m)
	debit := func(want int, items string) map[string]any {
		t.Helper()
		return b.call(want, "POST", "/v1/mandates/"+m+"/executions", fmt.Sprintf(`{"amount":50000,"order_id":%q,"transfers":[%s]}`, orderID(), items))
	}
	debit(400, fmt.Sprintf(`{"recipient_id":%q,"amount":50001}`, one))
	p := debit(201, fmt.Sprintf(`{"recipient_id":%q,"amount":20000}`, one))
	b.sandboxTime()
	b.wantShares(p["id"].(string), map[string]float64{one: 20000})

	// A recipient of another connection.
	b.exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies, settings, routing_order)
		SELECT 'conn_01JZZZZZZZZZZZZZZZZZZZZZZZ', tenant_id, environment, adapter_code, 'Second', status, enabled_methods, currencies, settings, 9 FROM provider_connections LIMIT 1`)
	other := b.call(201, "POST", "/v1/transfer_recipients", `{"provider_account_id":"acc_two","name":"Two","connection_id":"conn_01JZZZZZZZZZZZZZZZZZZZZZZZ"}`)["id"].(string)
	debit(400, fmt.Sprintf(`{"recipient_id":%q,"percent":10}`, other))
	plan := b.subscriptionPlan(50000)
	b.call(400, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"mandate_id":%q,"transfers":[{"recipient_id":%q,"percent":10}]}`, cus, plan, m, other))

	b.sandboxProfile(`{"transfer_no_mandates":true}`)
	before := b.count(`SELECT count(*) FROM payments`)
	debit(400, fmt.Sprintf(`{"recipient_id":%q,"percent":10}`, one))
	b.call(400, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"},"transfers":[{"recipient_id":%q,"percent":10}]}`, cus, plan, one))
	if n := b.count(`SELECT count(*) FROM payments`); n != before {
		t.Fatalf("%d payments, before %d", n, before)
	}
}

// Each order of a split payment page is split, after the discount of a code.
func TestSplitPlanOfAPaymentPage(t *testing.T) {
	b := newBatchTest(t)
	one := b.recipient("acc_one")
	page := func(want int, transfers string) map[string]any {
		t.Helper()
		return b.call(want, "POST", "/v1/payment_pages", fmt.Sprintf(`{"title":"Workshop","currency":"INR","allow_coupons":true,"items":[{"name":"Seat","amount":40000,"max_quantity":5}],
			"customer_fields":{"name":"off","email":"off","phone":"off"},"transfers":%s}`, transfers))
	}
	page(400, fmt.Sprintf(`[{"recipient_id":%q,"amount":100}]`, one))
	page(404, `[{"recipient_id":"trcp_01JZZZZZZZZZZZZZZZZZZZZZZZ","percent":10}]`)
	p := page(201, fmt.Sprintf(`[{"recipient_id":%q,"percent":80}]`, one))
	id, item := p["id"].(string), p["items"].([]any)[0].(map[string]any)["id"].(string)
	if tr, _ := p["transfers"].([]any); len(tr) != 1 {
		t.Fatalf("page %v", p)
	}
	b.call(201, "POST", "/v1/coupons", `{"code":"half","name":"Half","percent_off":5000,"duration":"once","applies_to":["payment_pages"]}`)
	order := func(form url.Values) (string, string) {
		form.Set("qty_"+item, "2")
		return b.submit("/page/"+p["slug"].(string), form)
	}
	cs, pay := order(url.Values{"coupon": {"half"}})
	if s := b.call(200, "GET", "/v1/checkout/sessions/"+cs, ""); s["transfers"] == nil {
		t.Fatalf("session without the page's plan %v", s)
	}
	b.wantShares(pay, map[string]float64{one: 32000})

	b.call(400, "PATCH", "/v1/payment_pages/"+id, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":100}]}`, one))
	if o := b.call(200, "PATCH", "/v1/payment_pages/"+id, `{"title":"Workshop 2"}`); fmt.Sprint(o["transfers"]) != fmt.Sprint(p["transfers"]) {
		t.Fatalf("another change lost the plan: %v", o)
	}
	b.call(200, "PATCH", "/v1/payment_pages/"+id, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"percent":25}]}`, one))
	_, pay = order(url.Values{})
	b.wantShares(pay, map[string]float64{one: 20000})
	if o := b.call(200, "PATCH", "/v1/payment_pages/"+id, `{"transfers":null}`); o["transfers"] != nil {
		t.Fatalf("plan not ended: %v", o)
	}
	_, pay = order(url.Values{})
	b.call(404, "GET", "/v1/payments/"+pay+"/transfer_plan", "")
	// The customer never learns how the money is split.
	r := httptest.NewRequest("GET", "/page/"+p["slug"].(string), nil)
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), "trcp_") {
		t.Fatal("the page names a recipient")
	}
}

// Setting or ending a split plan sends money somewhere else, so it needs payments:write, as a transfer
// does, besides what the request itself needs.
func TestSplitPlanPermissions(t *testing.T) {
	b := newBatchTest(t)
	one, cus, plan := b.recipient("acc_one"), b.customer(), b.subscriptionPlan(50000)
	split := fmt.Sprintf(`"transfers":[{"recipient_id":%q,"percent":10}]`, one)
	body := fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"}%%s}`, cus, plan)
	link := `{"amount":50000,"currency":"INR","description":"Lamp"%s}`
	page := `{"title":"T","currency":"INR","items":[{"name":"A","amount":100}]%s}`
	session := `{"amount":50000,"currency":"INR","order_id":"split-perm","return_url":"https://shop.example/r"%s}`

	m := b.call(201, "POST", "/v1/mandates", fmt.Sprintf(`{"customer_id":%q,"method":{"type":"upi"},"amount_rule":"max","max_amount":90000,"currency":"INR","frequency":"as_presented","return_url":"https://shop.example/m"}`, cus))["id"].(string)
	b.approved(m)
	mandates := &contractClient{t: t, h: b.h, key: b.newKey("restricted", nil, auth.ScopeMandatesWrite).Secret}
	mandates.call(403, "POST", "/v1/subscriptions", fmt.Sprintf(body, ","+split))
	sub := mandates.call(201, "POST", "/v1/subscriptions", fmt.Sprintf(body, ""))["id"].(string)
	mandates.call(403, "PATCH", "/v1/subscriptions/"+sub, `{`+split+`}`)
	mandates.call(403, "PATCH", "/v1/subscriptions/"+sub, `{"transfers":null}`)
	mandates.call(200, "PATCH", "/v1/subscriptions/"+sub, `{"metadata":{"k":"v"}}`)
	mandates.call(403, "POST", "/v1/mandates/"+m+"/executions", fmt.Sprintf(`{"amount":50000,"order_id":"split-perm-1",%s}`, split))
	mandates.call(201, "POST", "/v1/mandates/"+m+"/executions", `{"amount":50000,"order_id":"split-perm-1"}`)
	both := &contractClient{t: t, h: b.h, key: b.newKey("restricted", nil, auth.ScopeMandatesWrite, auth.ScopePaymentsWrite).Secret}
	both.call(200, "PATCH", "/v1/subscriptions/"+sub, `{`+split+`}`)

	links := &contractClient{t: t, h: b.h, key: b.newKey("restricted", nil, auth.ScopePaymentLinksWrite).Secret}
	links.call(403, "POST", "/v1/payment_links", fmt.Sprintf(link, ","+split))
	links.call(201, "POST", "/v1/payment_links", fmt.Sprintf(link, ""))
	links.call(403, "POST", "/v1/batches", fmt.Sprintf(`{"type":"payment_links","rows":[%s]}`, fmt.Sprintf(link, ","+split)))
	links.call(201, "POST", "/v1/batches", fmt.Sprintf(`{"type":"payment_links","rows":[%s]}`, fmt.Sprintf(link, "")))
	links.call(403, "POST", "/v1/payment_pages", fmt.Sprintf(page, ","+split))
	p := links.call(201, "POST", "/v1/payment_pages", fmt.Sprintf(page, ""))["id"].(string)
	links.call(403, "PATCH", "/v1/payment_pages/"+p, `{`+split+`}`)
	links.call(403, "PATCH", "/v1/payment_pages/"+p, `{"transfers":null}`)
	links.call(200, "PATCH", "/v1/payment_pages/"+p, `{"title":"T2"}`)
	checkout := &contractClient{t: t, h: b.h, key: b.newKey("restricted", nil, auth.ScopeCheckoutWrite).Secret}
	checkout.call(403, "POST", "/v1/checkout/sessions", fmt.Sprintf(session, ","+split))
	checkout.call(201, "POST", "/v1/checkout/sessions", fmt.Sprintf(session, ""))
}

// A misspelled field inside a plan is refused on PATCH as on POST (the money would not be held), and who
// set or ended a plan is in the audit log with its recipients.
func TestSplitPlanChangesAreStrictAndAudited(t *testing.T) {
	b := newBatchTest(t)
	one := b.recipient("acc_one")
	split := fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"percent":10}]}`, one)
	typo := fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"percent":10,"on_hold":true,"hold_day":7}]}`, one)
	sub := b.call(201, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"},%s`, b.customer(), b.subscriptionPlan(50000), split[1:]))["id"].(string)
	page := b.call(201, "POST", "/v1/payment_pages", `{"title":"T","currency":"INR","items":[{"name":"A","amount":100}],`+split[1:])["id"].(string)
	for _, x := range []struct{ path, object, created, updated string }{
		{"/v1/subscriptions/", sub, "subscription.created", "subscription.updated"},
		{"/v1/payment_pages/", page, "payment_page.create", "payment_page.update"},
	} {
		for _, bad := range []string{typo, `{"transfers":{}}`, `{"transfers":[]}`, `{"transfers":"x"}`} {
			b.call(400, "PATCH", x.path+x.object, bad)
		}
		b.call(200, "PATCH", x.path+x.object, split)
		b.call(200, "PATCH", x.path+x.object, `{"transfers":null}`)
		b.call(200, "PATCH", x.path+x.object, `{"metadata":{"k":"v"}}`)
		with := `SELECT count(*) FROM audit_events WHERE object_id = $1 AND action = $2 AND details->'transfers'->0->>'recipient_id' = $3`
		if n := b.count(with, x.object, x.created, one); n != 1 {
			t.Fatalf("%s: %d entries with the recipient", x.created, n)
		}
		if n := b.count(with, x.object, x.updated, one); n != 1 {
			t.Fatalf("%s: %d entries with the recipient", x.updated, n)
		}
		if n := b.count(`SELECT count(*) FROM audit_events WHERE object_id = $1 AND action = $2 AND details->'transfers' = 'null'::jsonb`, x.object, x.updated); n != 1 {
			t.Fatalf("%s: %d entries of the ended plan", x.updated, n)
		}
	}
}

// When the recipients' connection can take no payment, the customer still pays a failed charge through its
// link, at another connection; the split then fails, and says so. New plans for that connection are refused.
func TestSplitChargeIsPaidWithoutTheRecipientsConnection(t *testing.T) {
	b := newBatchTest(t)
	one := b.recipient("acc_one")
	sub := b.call(201, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"},
		"transfers":[{"recipient_id":%q,"percent":10}]}`, b.customer(), b.subscriptionPlan(50002), one))
	id := sub["id"].(string)
	b.approved(sub["mandate_id"].(string))
	b.call(200, "POST", "/v1/subscriptions/"+id+"/bill_now", "")
	b.sandboxTime()
	failed := b.lastCharge(id)
	link, _ := failed["pay_url"].(string)
	if link == "" {
		t.Fatalf("charge %v", failed)
	}
	b.exec(`UPDATE subscription_charges SET amount = 50000 WHERE id = $1`, failed["id"]) // the sandbox declines ...02
	home := b.str(`SELECT connection_id FROM transfer_recipients WHERE id = $1`, one)
	b.exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies, settings, routing_order)
		SELECT 'conn_01JZZZZZZZZZZZZZZZZZZZZZZZ', tenant_id, environment, adapter_code, 'Second', status, enabled_methods, currencies, settings, 9 FROM provider_connections WHERE id = $1`, home)
	b.call(200, "POST", "/v1/admin/connections/"+home+"/disable", `{"status":"disabled"}`)

	u, _ := url.Parse(link)
	_, paid := b.submit(u.Path, url.Values{})
	if at := b.call(200, "GET", "/v1/payments/"+paid, "")["connection_id"]; at != "conn_01JZZZZZZZZZZZZZZZZZZZZZZZ" {
		t.Fatalf("paid at %v", at)
	}
	if c := b.lastCharge(id); c["status"] != "paid" || c["payment_id"] != paid {
		t.Fatalf("charge %v", c)
	}
	if plan := b.planNow(paid); plan["status"] != "failed" || plan["failure_message"] == nil {
		t.Fatalf("plan %v", plan)
	}
	split := fmt.Sprintf(`"transfers":[{"recipient_id":%q,"percent":10}]`, one)
	b.call(400, "PATCH", "/v1/subscriptions/"+id, `{`+split+`}`)
	b.call(400, "POST", "/v1/payment_pages", `{"title":"T","currency":"INR","items":[{"name":"A","amount":100}],`+split+`}`)
}
