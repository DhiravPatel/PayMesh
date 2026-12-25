package payments

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/risk"
)

// Request fields that were accepted and then ignored.

func (h *harness) savedMethods(customer string) []customers.Token {
	h.t.Helper()
	var out []customers.Token
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) (err error) {
		out, err = h.e.Customers.Tokens(h.ctx, tx, h.s, customer)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func (h *harness) riskRules(doc string) {
	h.t.Helper()
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, issues, err := risk.SaveRuleSet(h.ctx, tx, h.s, []byte(doc), "test")
		if len(issues) > 0 {
			h.t.Fatalf("risk rules: %+v", issues)
		}
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}

// setup_future_usage saves the method once the payment succeeds, and the saved method pays.
func TestSetupFutureUsageSavesTheMethod(t *testing.T) {
	h := newHarness(t)
	conn := h.addConn(0, nil)
	save := func(customer string) func(*CreateParams) {
		return func(p *CreateParams) {
			p.Customer, p.SetupFutureUsage = &CustomerParams{ID: customer}, "off_session"
		}
	}

	// The token arrives with the create response.
	cus := h.fovCustomer()
	o := h.create(5000, card(), save(cus), func(p *CreateParams) { p.Scenario = "instant_success" })
	wantStatus(t, o, "succeeded")
	toks := h.savedMethods(cus)
	if len(toks) != 1 || toks[0].ConnectionID != conn || toks[0].Card == nil || toks[0].Card.Last4 == "" {
		t.Fatalf("saved methods %+v", toks)
	}
	h.inquireAll(o.ID)
	h.redeliverWebhooks(conn)
	if n := len(h.savedMethods(cus)); n != 1 {
		t.Fatalf("%d saved methods after more observations of the same payment", n)
	}
	paid := h.create(700, &sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{Flow: "token", Token: toks[0].ID}},
		func(p *CreateParams) { p.Customer = &CustomerParams{ID: cus} })
	if len(h.attempts(paid.ID)) != 1 || paid.Status == "failed" {
		t.Fatalf("the saved method does not pay: %s %s", paid.Status, paid.FailureCode)
	}

	// The success arrives by webhook, which carries no token: an inquiry fetches it.
	cus = h.fovCustomer()
	o = h.create(5000, card(), save(cus))
	if _, err := h.sbx.SimAct(h.ctx, h.sbxObject(o.ID), "approve"); err != nil {
		t.Fatal(err)
	}
	h.advance(5 * time.Second)
	wantStatus(t, h.get(o.ID), "succeeded")
	h.drainJobs()
	if n := len(h.savedMethods(cus)); n != 1 {
		t.Fatalf("%d saved methods after a success by webhook", n)
	}

	// A customer erased meanwhile gets none, and the payment still succeeds.
	cus = h.fovCustomer()
	o = h.create(5000, card(), save(cus))
	h.sql(`UPDATE customers SET anonymised_at = now() WHERE id = $1`, cus)
	if _, err := h.sbx.SimAct(h.ctx, h.sbxObject(o.ID), "approve"); err != nil {
		t.Fatal(err)
	}
	h.inquireAll(o.ID)
	wantStatus(t, h.get(o.ID), "succeeded")
	if n := h.num(`SELECT count(*) FROM payment_method_tokens WHERE customer_id = $1`, cus); n != 0 {
		t.Fatalf("%d methods saved for an erased customer", n)
	}

	// Not asked for: not saved.
	cus = h.fovCustomer()
	h.create(5000, card(), func(p *CreateParams) { p.Customer, p.Scenario = &CustomerParams{ID: cus}, "instant_success" })
	if n := len(h.savedMethods(cus)); n != 0 {
		t.Fatalf("%d methods saved without setup_future_usage", n)
	}
}

// channel and the customer's segment reach routing conditions.
func TestRoutingByChannelAndSegment(t *testing.T) {
	h := newHarness(t)
	a, b, c := h.addConn(0, nil), h.addConn(1, nil), h.addConn(2, nil)
	rule := func(id, field, value, conn string) map[string]any {
		return map[string]any{"id": id, "when": map[string]any{"field": field, "op": "eq", "value": value},
			"strategy": map[string]any{"type": "priority", "connections": []string{conn}}}
	}
	h.fovPolicy(map[string]any{"name": "x", "rules": []any{rule("app", "channel", "app", b), rule("vip", "customer.segment", "vip", c)},
		"fallback": map[string]any{"type": "priority", "connections": []string{a}}})
	vip := h.fovCustomer()
	h.sql(`UPDATE customers SET metadata = '{"segment":"vip"}' WHERE id = $1`, vip)
	for name, x := range map[string]struct {
		mut  func(*CreateParams)
		want string
	}{
		"default": {func(*CreateParams) {}, a},
		"app":     {func(p *CreateParams) { p.Channel = "app" }, b},
		"vip":     {func(p *CreateParams) { p.Customer = &CustomerParams{ID: vip} }, c},
	} {
		if got := h.attempts(h.create(5000, card(), x.mut).ID)[0].ConnectionID; got != x.want {
			t.Errorf("%s: went to %s, want %s", name, got, x.want)
		}
	}
	p := h.createParams(5000, card())
	p.Channel = "fax"
	if _, err := h.e.Create(h.ctx, h.s, p); err == nil {
		t.Error("unknown channel accepted")
	}
}

// A server-to-server request comes from the merchant's server: risk rules must see the IP and
// country in browser_info, not the API client's.
func TestRiskReadsBrowserInfo(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	h.riskRules(`{"rules":[
		{"id":"ip","when":{"field":"velocity.attempts.ip.1h","op":"gt","value":1},"action":"block"},
		{"id":"country","when":{"field":"ip_country","op":"eq","value":"KP"},"action":"block"}]}`)
	from := func(ip, country string) *Object {
		return h.create(5000, card(), func(p *CreateParams) {
			p.ClientIP, p.BrowserInfo = "198.51.100.1", &sdk.BrowserInfo{IP: ip, IPCountry: country}
		})
	}
	for i := range 4 { // four customers behind one merchant server
		if o := from("203.0.113."+string(rune('1'+i)), "IN"); o.Status == "failed" {
			t.Fatalf("customer %d was blocked: %s", i, o.FailureCode)
		}
	}
	from("203.0.113.1", "IN")
	if o := from("203.0.113.1", "IN"); o.FailureCode != "risk_blocked" {
		t.Errorf("third attempt of one customer: %s %s", o.Status, o.FailureCode)
	}
	if o := from("203.0.113.9", "KP"); o.FailureCode != "risk_blocked" {
		t.Errorf("ip_country rule: %s %s", o.Status, o.FailureCode)
	}
}

// expires_in is the lifetime the merchant asked for: confirming later does not stretch it, and a
// payment approved after review gets it anew.
func TestExpiresInIsKept(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	in := func(p *CreateParams) { p.ExpiresIn = 120 }
	o := h.create(5000, card(), in, func(p *CreateParams) { p.Confirm = false })
	c, err := h.e.Confirm(h.ctx, h.s, o.ID, ConfirmParams{})
	if err != nil {
		t.Fatal(err)
	}
	if !c.ExpiresAt.Equal(o.ExpiresAt.Time) {
		t.Errorf("confirm moved expires_at from %s to %s", o.ExpiresAt, c.ExpiresAt)
	}

	h.riskRules(`{"rules":[{"id":"all","when":{"field":"amount","op":"gt","value":1},"action":"review"}]}`)
	o = h.create(5000, card(), in)
	wantStatus(t, o, "requires_review")
	c, err = h.e.Review(h.ctx, h.s, o.ID, "approve")
	if err != nil {
		t.Fatal(err)
	}
	if left := time.Until(c.ExpiresAt.Time); left > 2*time.Minute || left < time.Minute {
		t.Errorf("after the review %s are left, want about 2 minutes", left)
	}
}

// A customer who calls off the payment at the provider goes to cancel_url.
func TestCancelURL(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	back := func(outcome string) string {
		t.Helper()
		o := h.create(5000, card(), func(p *CreateParams) { p.CancelURL = "https://merchant-cancel.example/cart" })
		if outcome == "cancelled" {
			if _, err := h.e.Cancel(h.ctx, h.s, o.ID, "requested_by_customer"); err != nil {
				t.Fatal(err)
			}
		} else if _, err := h.sbx.SimAct(h.ctx, h.sbxObject(o.ID), "approve"); err != nil {
			t.Fatal(err)
		}
		u, err := h.e.Return(h.ctx, h.attempts(o.ID)[0].ID, "")
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	if u := back("cancelled"); !strings.HasPrefix(u, "https://merchant-cancel.example/cart?") || !strings.Contains(u, "status=cancelled") {
		t.Errorf("cancelled: %s", u)
	}
	if u := back("paid"); !strings.HasPrefix(u, "https://merchant.example/return?") {
		t.Errorf("paid: %s", u)
	}
	// The payment may be older than the list of allowed domains.
	o := h.create(5000, card(), func(p *CreateParams) { p.CancelURL = "https://merchant-cancel.example/cart" })
	if _, err := h.e.Cancel(h.ctx, h.s, o.ID, "requested_by_customer"); err != nil {
		t.Fatal(err)
	}
	h.fovTenantSetting(`{"return_url_domains":["merchant.example"]}`)
	if u, err := h.e.Return(h.ctx, h.attempts(o.ID)[0].ID, ""); err != nil || !strings.HasPrefix(u, "https://merchant.example/return?") {
		t.Errorf("cancel_url on a removed domain: %s %v", u, err)
	}
}

// Mandate executions answer with the documented codes, and a debit planned far ahead does not
// expire before its date.
func TestMandateExecutionRules(t *testing.T) {
	h := newHarness(t)
	m := h.fovActiveMandate(h.addConn(0, nil))
	run := func(amount int64, at *time.Time) (*Object, string, int) {
		o, err := h.e.ExecuteMandate(h.ctx, h.s, m, ExecuteParams{Amount: amount, OrderID: ids.New("ord_"), DebitAt: at})
		if ae, ok := apierr.As(err); ok {
			return o, ae.Code, ae.Status()
		} else if err != nil {
			t.Fatal(err)
		}
		return o, "", 0
	}
	if _, code, status := run(500001, nil); code != "mandate_amount_exceeds_limit" || status != 422 {
		t.Errorf("above the maximum: %d %s", status, code)
	}
	if _, code, _ := run(0, nil); code != "amount_invalid" {
		t.Errorf("zero: %s", code)
	}
	at := time.Now().Add(72 * time.Hour)
	if o, code, _ := run(25000, &at); code != "" {
		t.Errorf("a debit in three days: %s", code)
	} else if o.ExpiresAt.Before(at) {
		t.Errorf("the payment expires at %s, before its debit at %s", o.ExpiresAt, at)
	}
	h.sql(`UPDATE mandates SET status = 'paused' WHERE id = $1`, m)
	if _, code, status := run(25000, nil); code != "mandate_not_active" || status != 409 {
		t.Errorf("paused: %d %s", status, code)
	}
}

// On failover the caps of the fallback strategy still apply.
func TestFailoverHonoursFallbackCaps(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b, c := h.addConn(0, nil), h.addConn(1, nil), h.addConn(2, nil)
	doc := fovPriorityPolicy(nil, 3, a, b, c)
	doc["fallback"].(map[string]any)["cap"] = map[string]any{b: map[string]any{"daily_count": 1}}
	h.fovPolicy(doc)
	// Both other connections start below their caps; b's is used up between routing and failover.
	fp.fault(a, "create", fov503, false)
	fp.onCreate = func() {
		h.sql(`INSERT INTO routing_counter_shards (tenant_id, environment, day, connection_id, slot, count, amount) VALUES ($1,'test',$2,$3,999,1,1)
			ON CONFLICT DO NOTHING`, h.s.TenantID, counterDay(h.e.now()), b)
	}
	o := h.create(5000, card())
	fovWantAttempts(t, h.attempts(o.ID), a, c)
}

// A provider that refuses the credentials of a live call is reported, and one that accepts them
// again too; other failures say nothing about them.
func TestLiveCallsReportCredentials(t *testing.T) {
	h, fp := newFOVHarness(t)
	conn := h.addConn(0, nil)
	var seen []bool
	h.e.Credentials = func(_ context.Context, s db.Scope, id string, accepted bool) error {
		if id != conn || s != h.s {
			t.Errorf("reported %s in %+v", id, s)
		}
		seen = append(seen, accepted)
		return errors.New("must not touch the payment")
	}
	h.create(5000, card()) // accepted, and not marked invalid: nothing to report
	fp.fault(conn, "create", fovConnectRefused, false)
	h.create(5000, card())
	if len(seen) != 0 {
		t.Fatalf("reported %v", seen)
	}
	fp.fault(conn, "create", fovCredentials, false)
	h.create(5000, card())
	h.sql(`UPDATE provider_connections SET credentials_status = 'invalid' WHERE id = $1`, conn)
	h.reg.Invalidate(h.ctx, conn)
	if o := h.create(5000, card()); o.Status != "requires_customer_action" {
		t.Errorf("status %s", o.Status)
	}
	if len(seen) != 2 || seen[0] || !seen[1] {
		t.Fatalf("reported %v, want refused then accepted", seen)
	}
}

// payment_method.details has the documented nested objects beside the older flat fields.
func TestMethodDetailsObjects(t *testing.T) {
	b, err := json.Marshal(methodObject(sdk.PaymentMethod{Type: sdk.MethodCard}, "", &sdk.MethodDetails{CardNetwork: "visa", CardLast4: "4242",
		CardIssuerCountry: "IN", CardType: "CREDIT_CARD"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"card":{"brand":"visa","last4":"4242","issuer_country":"IN","funding":"credit"}`, `"card_last4":"4242"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s lacks %s", b, want)
		}
	}
	b, _ = json.Marshal(methodObject(*upi("collect", "someone@okbank"), "so***@okbank", &sdk.MethodDetails{UPIApp: "gpay"}))
	if s := string(b); strings.Contains(s, "someone@") || !strings.Contains(s, `"upi":{"flow":"collect","payer_vpa_masked":"so***@okbank"}`) {
		t.Errorf("upi method %s", s)
	}
	for in, want := range map[string]string{"DEBIT": "debit", "prepaid_card": "prepaid", "charge": "unknown", "": ""} {
		if got := funding(in); got != want {
			t.Errorf("funding(%q) = %q, want %q", in, got, want)
		}
	}
}
