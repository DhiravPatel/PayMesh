package checkout

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/httpx"
)

// post calls the API as a key with the given scopes, through the contract checker.
func (h *harness) post(target, body string, scopes ...string) answer {
	h.t.Helper()
	pr := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", KeyID: "key_test", TenantID: h.s.TenantID, Environment: h.s.Environment, Scopes: scopes}
	r := httptest.NewRequest("POST", target, bytes.NewBufferString(body)).WithContext(httpx.WithPrincipal(h.ctx, pr))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	contract.Handler(h.t, h.mux).ServeHTTP(w, r)
	return answer{w.Code, w.Body.Bytes()}
}

// A merchant puts the items of a refunded order back into stock: their sold count goes down so the page
// sells them again, and nothing goes back twice.
func TestRestockPageOrder(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(CreatePageParams{Items: []PageItemInput{
		{Name: "Place", Amount: 10000, MaxQuantity: nint(3), Stock: n64(3)},
		{Name: "Apron", Amount: 3000, MaxQuantity: nint(2)},
	}, CustomerFields: &CustomerFields{}})
	place, apron := p.Items[0].ID, p.Items[1].ID
	open, code, body := h.order(p, url.Values{"qty_" + place: {"1"}})
	if code != http.StatusSeeOther {
		t.Fatalf("open order: %d %s", code, body)
	}
	paid, code, body := h.order(p, url.Values{"qty_" + place: {"2"}, "qty_" + apron: {"1"}})
	if code != http.StatusSeeOther {
		t.Fatalf("order: %d %s", code, body)
	}
	h.sim2(t, paid, "approve")
	if got := h.page(p.ID); got.Items[0].Sold != 2 || got.Items[1].Sold != 1 {
		t.Fatalf("sold %d and %d", got.Items[0].Sold, got.Items[1].Sold)
	}
	_, list := h.orders("/v1/payment_page_orders?payment_page_id="+p.ID, "payments:read")
	ids := map[string]string{}
	for _, o := range list {
		ids[o.CheckoutSessionID] = o.ID
	}
	order, unpaid := ids[paid], ids[open]
	if order == "" || unpaid == "" {
		t.Fatalf("orders %+v", list)
	}
	path := "/v1/payment_page_orders/" + order + "/restock"

	for _, c := range []struct {
		target, body string
		scopes       []string
		code         int
		want         string
	}{
		{path, `{}`, []string{"payments:read"}, 403, ""},
		{"/v1/payment_page_orders/" + unpaid + "/restock", `{}`, []string{"payments:write"}, 409, "not paid"},
		{"/v1/payment_page_orders/ppo_00000000000000000000000000/restock", `{}`, []string{"payments:write"}, 404, ""},
		{path, `{"lines":[{"item_id":"` + place + `","quantity":3}]}`, []string{"payments:write"}, 400, "only 2 of item"},
		{path, `{"lines":[{"item_id":"` + place + `","quantity":0}]}`, []string{"payments:write"}, 400, "at least 1"},
		{path, `{"lines":[{"item_id":"` + place + `","quantity":1},{"item_id":"` + place + `","quantity":1}]}`, []string{"payments:write"}, 400, "twice"},
		{path, `{"lines":[{"item_id":"ppi_00000000000000000000000000","quantity":1}]}`, []string{"payments:write"}, 400, "has no item"},
		{path, `{"lines":[{"item_id":"x","quantity":1}]}`, []string{"payments:write"}, 400, `"param":"lines[0].item_id"`},
	} {
		if a := h.post(c.target, c.body, c.scopes...); a.code != c.code || !strings.Contains(string(a.body), c.want) {
			t.Errorf("%s %s: %d %s", c.target, c.body, a.code, a.body)
		}
	}
	if got := h.page(p.ID); got.Items[0].Sold != 2 || got.Items[1].Sold != 1 {
		t.Fatalf("a refused restock changed sold: %d and %d", got.Items[0].Sold, got.Items[1].Sold)
	}

	restocked := func(a answer) map[string]int {
		t.Helper()
		if a.code != 200 {
			t.Fatalf("restock: %d %s", a.code, a.body)
		}
		var o OrderObject
		if err := json.Unmarshal(a.body, &o); err != nil {
			t.Fatal(err)
		}
		if o.Status != OrderPaid || o.Customer != nil || o.Answers != nil {
			t.Fatalf("restocked order %+v", o)
		}
		out := map[string]int{}
		for _, l := range o.Lines {
			out[l.ItemID] = l.Restocked
		}
		return out
	}
	// One place goes back: the page can sell it again.
	if got := restocked(h.post(path, `{"lines":[{"item_id":"`+place+`","quantity":1}]}`, "payment_links:write")); got[place] != 1 || got[apron] != 0 {
		t.Fatalf("after one place: %v", got)
	}
	if got := h.page(p.ID); got.Items[0].Sold != 1 || got.Items[1].Sold != 1 {
		t.Fatalf("sold after one place: %d and %d", got.Items[0].Sold, got.Items[1].Sold)
	}
	// Without lines, what is left goes back; then nothing is left.
	if got := restocked(h.post(path, ``, "payments:write")); got[place] != 2 || got[apron] != 1 {
		t.Fatalf("after the rest: %v", got)
	}
	if got := h.page(p.ID); got.Items[0].Sold != 0 || got.Items[1].Sold != 0 {
		t.Fatalf("sold after the rest: %d and %d", got.Items[0].Sold, got.Items[1].Sold)
	}
	if a := h.post(path, `{}`, "payments:write"); a.code != 409 || !strings.Contains(string(a.body), "back in stock already") {
		t.Fatalf("restock of a restocked order: %d %s", a.code, a.body)
	}
	if a := h.post(path, `{"lines":[{"item_id":"`+apron+`","quantity":1}]}`, "payments:write"); a.code != 400 {
		t.Fatalf("an apron went back twice: %d %s", a.code, a.body)
	}
	if n := h.count(`SELECT count(*) FROM audit_events WHERE action = 'payment_page_order.restock' AND object_id = $1`, order); n != 2 {
		t.Fatalf("%d restocks audited", n)
	}
	// The order's lines say what went back, when the order is read.
	_, list = h.orders("/v1/payment_page_orders?payment_page_id="+p.ID, "payments:read")
	for _, o := range list {
		if o.ID == order && (o.Lines[0].Restocked != o.Lines[0].Quantity || o.Lines[1].Restocked != o.Lines[1].Quantity) {
			t.Fatalf("listed order %+v", o.Lines)
		}
	}

	// Restocks of one order at the same moment go one after the other: only one puts the items back.
	again, code, body := h.order(p, url.Values{"qty_" + place: {"3"}})
	if code != http.StatusSeeOther {
		t.Fatalf("second order: %d %s", code, body)
	}
	h.sim2(t, again, "approve")
	_, list = h.orders("/v1/payment_page_orders?payment_page_id="+p.ID+"&status=paid", "payments:read")
	var second string
	for _, o := range list {
		if o.CheckoutSessionID == again {
			second = o.ID
		}
	}
	codes := make(chan int, 4)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- h.post("/v1/payment_page_orders/"+second+"/restock", `{}`, "payments:write").code
		}()
	}
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for c := range codes {
		got[c]++
	}
	if got[200] != 1 || got[409] != 3 {
		t.Fatalf("parallel restocks answered %v", got)
	}
	if sold := h.page(p.ID).Items[0].Sold; sold != 0 {
		t.Fatalf("sold %d after parallel restocks", sold)
	}
}

// A test payment opens a checkout session customers could pay: connections:write alone is not
// enough, checkout:write is needed too.
func TestTestPaymentNeedsCheckoutWrite(t *testing.T) {
	h := newHarness(t)
	conn := h.addConn()
	path := "/v1/admin/connections/" + conn + "/test_payment"
	body := `{"amount":5000,"currency":"INR"}`
	if a := h.post(path, body, auth.ScopeConnectionsWrite); a.code != http.StatusForbidden {
		t.Fatalf("connections:write alone: %d %s", a.code, a.body)
	}
	if a := h.post(path, body, auth.ScopeCheckoutWrite); a.code != http.StatusForbidden {
		t.Fatalf("checkout:write alone: %d %s", a.code, a.body)
	}
	if a := h.post(path, body, auth.ScopeConnectionsWrite, auth.ScopeCheckoutWrite); a.code != http.StatusCreated {
		t.Fatalf("both: %d %s", a.code, a.body)
	}
}
