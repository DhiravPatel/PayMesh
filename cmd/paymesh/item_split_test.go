package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/auth"
)

func (b *batchTest) param(e map[string]any) any { return e["error"].(map[string]any)["param"] }

func pageItem(p map[string]any, i int) map[string]any {
	return p["items"].([]any)[i].(map[string]any)
}

func jsonOf(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// otherConnection adds a second sandbox connection and returns a recipient there.
func (b *batchTest) otherConnection() string {
	b.t.Helper()
	b.exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies, settings, routing_order)
		SELECT 'conn_01JZZZZZZZZZZZZZZZZZZZZZZZ', tenant_id, environment, adapter_code, 'Second', status, enabled_methods, currencies, settings, 9 FROM provider_connections LIMIT 1`)
	return b.call(201, "POST", "/v1/transfer_recipients", `{"provider_account_id":"acc_far","name":"Far","connection_id":"conn_01JZZZZZZZZZZZZZZZZZZZZZZZ"}`)["id"].(string)
}

// A page that sells for several sellers: each item's money goes to its own seller, what is left to the
// page's plan, and a discount is shared by all of them. Every transfer is made once, of the one payment.
func TestSplitPlansOfPageItems(t *testing.T) {
	b := newBatchTest(t)
	potter, weaver, venue := b.recipient("acc_potter"), b.recipient("acc_weaver"), b.recipient("acc_venue")
	const none = "null"
	own := func(r string, percent float64) string {
		return fmt.Sprintf(`[{"recipient_id":%q,"percent":%v}]`, r, percent)
	}
	p := b.call(201, "POST", "/v1/payment_pages", fmt.Sprintf(`{"title":"Fair","currency":"INR","allow_coupons":true,"transfers":%s,
		"customer_fields":{"name":"off","email":"off","phone":"off"},"items":[
		{"name":"Pot","amount":10000,"max_quantity":5,"transfers":%s},
		{"name":"Shawl","amount":30000,"max_quantity":5,"transfers":%s},
		{"name":"Ticket","amount":20000,"max_quantity":5}]}`, own(venue, 50), own(potter, 90), own(weaver, 80)))
	id, path := p["id"].(string), "/page/"+p["slug"].(string)
	if tr, _ := pageItem(p, 0)["transfers"].([]any); len(tr) != 1 || pageItem(p, 2)["transfers"] != nil {
		t.Fatalf("page %v", p)
	}
	qty := func(n ...int) url.Values {
		form := url.Values{}
		for i, n := range n {
			form.Set("qty_"+pageItem(p, i)["id"].(string), fmt.Sprint(n))
		}
		return form
	}
	_, pay := b.submit(path, qty(2, 1, 1)) // 200 + 300 + 200
	b.wantShares(pay, map[string]float64{potter: 18000, weaver: 24000, venue: 10000})
	_, pay = b.submit(path, qty(1, 0, 0))
	b.wantShares(pay, map[string]float64{potter: 9000})
	b.call(201, "POST", "/v1/coupons", `{"code":"quarter","name":"Quarter","percent_off":2500,"duration":"once","applies_to":["payment_pages"]}`)
	form := qty(1, 1, 1) // 600 less a quarter: 75 + 225 + 150
	form.Set("coupon", "quarter")
	_, pay = b.submit(path, form)
	b.wantShares(pay, map[string]float64{potter: 6750, weaver: 18000, venue: 7500})

	// Refunded with its transfers: each seller gives their part back.
	b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":45000,"speed":"instant","reverse_transfers":true}`)
	if n := b.count(`SELECT count(*) FROM transfers WHERE payment_id = $1 AND status = 'reversed'`, pay); n != 3 {
		t.Fatalf("%d transfers taken back", n)
	}

	// Changing another field keeps the items' plans; new items say how each is split.
	if o := b.call(200, "PATCH", "/v1/payment_pages/"+id, `{"title":"Fair 2"}`); jsonOf(o["items"]) != jsonOf(b.call(200, "GET", "/v1/payment_pages/"+id, "")["items"]) || pageItem(o, 1)["transfers"] == nil {
		t.Fatalf("another change lost a plan: %v", o)
	}
	items := func(pot, shawl, ticket string) string {
		row := func(i int, name string, amount int, plan string) string {
			s := fmt.Sprintf(`{"id":%q,"name":%q,"amount":%d,"max_quantity":5`, pageItem(p, i)["id"], name, amount)
			if plan != "" {
				s += `,"transfers":` + plan
			}
			return s + "}"
		}
		return `"items":[` + row(0, "Pot", 10000, pot) + "," + row(1, "Shawl", 30000, shawl) + "," + row(2, "Ticket", 20000, ticket) + "]"
	}
	b.call(200, "PATCH", "/v1/payment_pages/"+id, `{"transfers":null,`+items(own(potter, 50), none, own(potter, 10))+"}")
	_, pay = b.submit(path, qty(1, 1, 1))
	b.wantShares(pay, map[string]float64{potter: 7000})
	_, pay = b.submit(path, qty(0, 1, 0)) // nobody's share: not split
	b.call(404, "GET", "/v1/payments/"+pay+"/transfer_plan", "")

	// Who set the items' plans, and to what, is in the audit log.
	for action, want := range map[string]int{"payment_page.create": 2, "payment_page.update": 2} {
		if n := b.count(`SELECT count(*) FROM audit_events, jsonb_array_elements(details->'item_transfers') x
			WHERE object_id = $1 AND action = $2 AND x->'transfers'->0->>'recipient_id' LIKE 'trcp_%' AND x->>'item_id' LIKE 'ppi_%'`, id, action); n != want {
			t.Fatalf("%s: %d items in the audit log, want %d", action, n, want)
		}
	}

	// The customer never learns how the money is split.
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	if strings.Contains(w.Body.String(), "trcp_") {
		t.Fatal("the page names a recipient")
	}

	// A seller disabled since does not stop other changes, or the customers; a new plan for them is refused.
	b.call(200, "PATCH", "/v1/transfer_recipients/"+potter, `{"status":"disabled"}`)
	b.call(200, "PATCH", "/v1/payment_pages/"+id, `{`+items(own(potter, 50), "", own(potter, 10))+"}")
	if e := b.call(400, "PATCH", "/v1/payment_pages/"+id, `{`+items(own(potter, 50), "", own(potter, 11))+"}"); b.param(e) != "items[2].transfers[0].recipient_id" {
		t.Fatalf("answer %v", e)
	}
	// Nor do they stop a split from being ended, or another seller from getting one.
	b.call(200, "PATCH", "/v1/payment_pages/"+id, `{`+items("", own(weaver, 80), none)+"}")
	// A client that does not know how items are split, or read the page before, leaves it as it is.
	if o := b.call(200, "PATCH", "/v1/payment_pages/"+id, `{`+items("", "", "")+"}"); pageItem(o, 0)["transfers"] == nil || pageItem(o, 1)["transfers"] == nil || pageItem(o, 2)["transfers"] != nil {
		t.Fatalf("items %v", o["items"])
	}
	_, pay = b.submit(path, qty(1, 0, 0))
	if plan := b.planNow(pay); plan["status"] != "failed" {
		t.Fatalf("plan %v", plan)
	}
	if o := b.call(200, "PATCH", "/v1/payment_pages/"+id, `{`+items(none, none, none)+"}"); strings.Contains(jsonOf(o["items"]), "trcp_") {
		t.Fatalf("plans not ended: %v", o)
	}
}

// The plans of a page and its items are checked alone and together, and each problem says where it is.
func TestSplitPlansOfPageItemsAreChecked(t *testing.T) {
	b := newBatchTest(t)
	one, far := b.recipient("acc_one"), b.otherConnection()
	page := func(want int, plan string, items ...string) map[string]any {
		t.Helper()
		var rows []string
		for i, it := range items {
			s := fmt.Sprintf(`{"name":"Item %d","amount":100`, i)
			if it != "" {
				s += `,"transfers":` + it
			}
			rows = append(rows, s+"}")
		}
		if plan != "" {
			plan = `,"transfers":` + plan
		}
		return b.call(want, "POST", "/v1/payment_pages", fmt.Sprintf(`{"title":"T","currency":"INR","items":[%s]%s}`, strings.Join(rows, ","), plan))
	}
	own := func(r string, more string) string { return fmt.Sprintf(`[{"recipient_id":%q%s}]`, r, more) }
	ok := own(one, `,"percent":10`)
	for _, c := range []struct {
		param, plan string
		items       []string
	}{
		{"items[1].transfers[0].amount", "", []string{"", own(one, `,"amount":10`)}},
		{"items[0].transfers[0].percent", "", []string{own(one, `,"percent":10.001`)}},
		{"items[0].transfers[0].hold_days", ok, []string{own(one, `,"percent":10,"hold_days":3`)}},
		{"items", ok, []string{own(far, `,"percent":10`)}},
		{"items", "", []string{ok, own(far, `,"percent":10`)}},
	} {
		if e := page(400, c.plan, c.items...); b.param(e) != c.param {
			t.Errorf("%v %v: %v", c.plan, c.items, e)
		}
	}
	var many []string // 11 transfers on different terms
	for i := range 11 {
		many = append(many, own(one, fmt.Sprintf(`,"percent":10,"description":"part %d"`, i)))
	}
	page(400, "", many...)
	page(201, "", many[:10]...)

	// The plan of the page must fit those of its items too.
	p := page(201, "", ok, "")
	if e := b.call(400, "PATCH", "/v1/payment_pages/"+p["id"].(string), `{"transfers":`+own(far, `,"percent":10`)+`}`); b.param(e) != "items" && b.param(e) != "items[0].transfers[0].recipient_id" {
		t.Fatalf("answer %v", e)
	}
	for _, bad := range []string{`[]`, `{}`, `"x"`} {
		page(400, "", bad)
		b.call(400, "PATCH", "/v1/payment_pages/"+p["id"].(string), `{"transfers":`+bad+`}`)
	}
	b.call(400, "PATCH", "/v1/payment_pages/"+p["id"].(string), fmt.Sprintf(`{"items":[{"name":"A","amount":100,"transfers":[{"recipient_id":%q,"percent":10,"hold_day":7}]}]}`, one))
}

// Where an item's money goes needs payments:write; a key for links and pages can change the rest.
func TestSplitPlansOfPageItemsPermissions(t *testing.T) {
	b := newBatchTest(t)
	one := b.recipient("acc_one")
	plan := fmt.Sprintf(`"transfers":[{"recipient_id":%q,"percent":10}]`, one)
	links := &contractClient{t: t, h: b.h, key: b.newKey("restricted", nil, auth.ScopePaymentLinksWrite).Secret}
	body := `{"title":"T","currency":"INR","items":[{"name":"A","amount":100,` + plan + `},{"name":"B","amount":100}]}`
	links.call(403, "POST", "/v1/payment_pages", body)
	p := b.call(201, "POST", "/v1/payment_pages", body)
	path, a, c := "/v1/payment_pages/"+p["id"].(string), pageItem(p, 0)["id"].(string), pageItem(p, 1)["id"].(string)
	links.call(200, "PATCH", path, fmt.Sprintf(`{"items":[{"id":%q,"name":"A2","amount":200,%s},{"id":%q,"name":"B","amount":100},{"name":"New","amount":5}]}`, a, plan, c))
	links.call(200, "PATCH", path, fmt.Sprintf(`{"items":[{"id":%q,"name":"A2","amount":300},{"id":%q,"name":"B","amount":100}]}`, a, c))
	for _, items := range []string{
		fmt.Sprintf(`{"id":%q,"name":"A","amount":100,"transfers":null}`, a),
		fmt.Sprintf(`{"id":%q,"name":"B","amount":100}`, c),
		fmt.Sprintf(`{"id":%q,"name":"A","amount":100,%s},{"id":%q,"name":"B","amount":100,%s}`, a, plan, c, plan),
		fmt.Sprintf(`{"id":%q,"name":"A","amount":100,%s}`, a, strings.Replace(plan, "10", "20", 1)),
	} {
		links.call(403, "PATCH", path, `{"items":[`+items+`]}`)
	}
	if o := b.call(200, "GET", path, ""); pageItem(o, 0)["transfers"] == nil || pageItem(o, 0)["name"] != "A2" {
		t.Fatalf("page %v", o)
	}
}

// The split of a payment link can be changed and ended: payments that start from then on follow it.
func TestSplitPlanOfALinkChanges(t *testing.T) {
	b := newBatchTest(t)
	one, two := b.recipient("acc_one"), b.recipient("acc_two")
	split := func(r, share string) string {
		return fmt.Sprintf(`{"transfers":[{"recipient_id":%q,%s}]}`, r, share)
	}
	link := b.call(201, "POST", "/v1/payment_links", `{"amount":50000,"currency":"INR"}`)
	path := "/v1/payment_links/" + link["id"].(string)
	b.call(200, "PATCH", path, split(one, `"amount":20000`))
	b.wantShares(b.payLink(link), map[string]float64{one: 20000})
	if o := b.call(200, "PATCH", path, `{"description":"Lamp"}`); o["transfers"] == nil {
		t.Fatalf("another change lost the plan: %v", o)
	}
	if o := b.call(200, "PATCH", path, split(two, `"percent":12.5`)); len(o["transfers"].([]any)) != 1 {
		t.Fatalf("link %v", o)
	}
	b.wantShares(b.payLink(link), map[string]float64{two: 6250})
	for _, bad := range []string{split(one, `"amount":50001`), split(one, `"percent":10,"hold_day":7`), `{"transfers":[]}`, `{"transfers":{}}`} {
		b.call(400, "PATCH", path, bad)
	}
	b.call(404, "PATCH", path, split("trcp_01JZZZZZZZZZZZZZZZZZZZZZZZ", `"percent":1`))
	b.call(404, "PATCH", "/v1/payment_links/plink_01JZZZZZZZZZZZZZZZZZZZZZZZ", split(one, `"percent":1`))

	links := &contractClient{t: t, h: b.h, key: b.newKey("restricted", nil, auth.ScopePaymentLinksWrite).Secret}
	links.call(403, "PATCH", path, split(one, `"percent":1`))
	links.call(403, "PATCH", path, `{"transfers":null}`)
	links.call(200, "PATCH", path, `{"description":"Lamp 2"}`)
	if o := b.call(200, "PATCH", path, `{"transfers":null}`); o["transfers"] != nil || o["description"] != "Lamp 2" {
		t.Fatalf("plan not ended: %v", o)
	}
	for q, want := range map[string]int{`details->'transfers'->0->>'recipient_id' LIKE 'trcp_%'`: 2, `details->'transfers' = 'null'::jsonb`: 1} {
		if n := b.count(`SELECT count(*) FROM audit_events WHERE object_id = $1 AND action = 'payment_link.update' AND `+q, link["id"]); n != want {
			t.Fatalf("%s: %d entries, want %d", q, n, want)
		}
	}
	// Amounts vary: by percent only.
	parts := "/v1/payment_links/" + b.call(201, "POST", "/v1/payment_links", `{"amount":50000,"currency":"INR","accept_partial":true}`)["id"].(string)
	b.call(400, "PATCH", parts, split(one, `"amount":100`))
	b.call(200, "PATCH", parts, split(one, `"percent":10`))
}

// A batch of refunds takes the recipients' shares back where its rows say so. That needs payments:write,
// when the batch is made and when it runs.
func TestBatchRefundsTakeTransfersBack(t *testing.T) {
	b := newBatchTest(t)
	one := b.recipient("acc_one")
	split := func() (string, string) {
		pay, _ := b.pay(100000)
		return pay, b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":40000}]}`, one), 201)[0]["id"].(string)
	}
	pay1, t1 := split()
	pay2, t2 := split()
	plain, _ := b.pay(5000)
	row := func(pay string, back bool) string {
		return fmt.Sprintf(`{"payment_id":%q,"amount":1000,"speed":"instant","reverse_transfers":%v}`, pay, back)
	}
	id := b.create("refunds", strings.Replace(row(pay1, true), "1000", "50000", 1), row(pay2, false), row(plain, true))
	b.run(id)
	b.batch(id, "completed", 2, 1, 0, 0)
	rows := b.rows(id, "")
	if e, _ := rows[2]["error"].(map[string]any); e["param"] != "reverse_transfers" {
		t.Fatalf("row %v", rows[2])
	}
	if rr := b.refundReversalNow(rows[0]["object_id"].(string)); rr["status"] != "done" {
		t.Fatalf("reversal %v", rr)
	}
	if n, _ := b.reversed(t1); n != 20000 {
		t.Fatalf("taken back %v", n)
	}
	if n, _ := b.reversed(t2); n != 0 {
		t.Fatalf("taken back without being asked: %v", n)
	}
	if n := b.count(`SELECT count(*) FROM audit_events WHERE action = 'refund.created' AND object_id = $1 AND details->>'reverse_transfers' = 'true'`, rows[0]["object_id"]); n != 1 {
		t.Fatalf("%d audit entries", n)
	}

	refunds := &contractClient{t: t, h: b.h, key: b.newKey("restricted", nil, auth.ScopeRefundsWrite).Secret}
	body := `{"type":"refunds","rows":[%s]}`
	refunds.call(403, "POST", "/v1/batches", fmt.Sprintf(body, row(pay2, true)))
	refunds.call(201, "POST", "/v1/batches", fmt.Sprintf(body, row(pay2, false)))
	// A key that loses the scope before the batch runs: the row fails, and nothing is refunded.
	key := b.newKey("restricted", nil, auth.ScopeRefundsWrite, auth.ScopeRefundsRead, auth.ScopePaymentsWrite)
	both := &contractClient{t: t, h: b.h, key: key.Secret}
	late := both.call(201, "POST", "/v1/batches", fmt.Sprintf(body, row(pay2, true)+","+row(pay1, false)))["id"].(string)
	b.exec(`UPDATE api_keys SET scopes = array_remove(scopes, 'payments:write') WHERE id = $1`, key.ID)
	b.run(late)
	b.batch(late, "completed", 1, 1, 0, 0)
	if e, _ := b.rows(late, "")[0]["error"].(map[string]any); e["code"] != "permission_denied" {
		t.Fatalf("row %v", b.rows(late, "")[0])
	}
}
