package paymesh

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type wantRequest struct{ method, path, query, body string }

// checkRequests compares what the fake server got, and that exactly the mutating calls carry an
// Idempotency-Key.
func checkRequests(t *testing.T, f *fakeServer, want []wantRequest) {
	t.Helper()
	r := f.reqs()
	if len(r) != len(want) {
		t.Fatalf("%d requests, want %d: %+v", len(r), len(want), r)
	}
	for i, w := range want {
		if r[i].Method != w.method || r[i].Path != w.path || r[i].Query != w.query || r[i].Body != w.body {
			t.Fatalf("request %d: %s %s?%s %s\nwant %+v", i, r[i].Method, r[i].Path, r[i].Query, r[i].Body, w)
		}
		if key := r[i].Header.Get("Idempotency-Key"); (key != "") != (w.method != "GET") {
			t.Fatalf("request %d: Idempotency-Key %q on %s", i, key, w.method)
		}
	}
}

const pageJSON = `{"id":"ppg_1","object":"payment_page","url":"https://pay.example/page/fair","slug":"fair","status":"active","title":"Fair","description":"","currency":"INR","items":[{"id":"ppi_1","name":"Ticket","amount_type":"fixed","amount":50000,"required":true,"max_quantity":5,"stock":100,"sold":7},{"id":"ppi_2","name":"Donation","amount_type":"customer_choice","amount":10000,"min_amount":1000,"max_amount":900000,"required":false,"max_quantity":1,"stock":null,"sold":0}],"customer_fields":{"name":"required","email":"required","phone":"off"},"fields":[{"key":"size","label":"Shirt size","type":"select","required":true,"options":["S","M"]}],"theme_color":"#112233","metadata":{},"expires_at":null,"orders_paid":7,"amount_paid":350000,"livemode":false,"created_at":"2026-12-10T00:00:00.000Z","updated_at":"2026-12-11T00:00:00.000Z"}`

func TestPaymentPages(t *testing.T) {
	f := newFake(t, fakeResponse{status: 201, body: pageJSON},
		fakeResponse{status: 200, body: pageJSON[:len(pageJSON)-1] + `,"qr_code":"<svg/>"}`},
		fakeResponse{status: 200, body: pageJSON},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + pageJSON + `],"has_more":true,"next_cursor":"ppg_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + pageJSON + `],"has_more":false,"next_cursor":"ppg_1"}`},
		fakeResponse{status: 200, body: pageJSON})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	exp := time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC)
	p, err := c.PaymentPages.Create(ctx, &PaymentPageCreateParams{Title: "Fair", Slug: "fair", Currency: "INR",
		Items: []PaymentPageItemInput{
			{Name: "Ticket", Amount: 50000, Required: true, MaxQuantity: 5, Stock: Int64(0)},
			{Name: "Donation", AmountType: ItemAmountCustomerChoice, Amount: 10000, MinAmount: Int64(1000), MaxAmount: Int64(900000)},
		},
		CustomerFields: &PaymentPageCustomerFields{Name: CustomerFieldRequired, Email: CustomerFieldRequired},
		Fields:         []PaymentPageField{{Key: "size", Label: "Shirt size", Type: PageFieldSelect, Required: true, Options: []string{"S", "M"}}},
		ThemeColor:     "#112233", ExpiresAt: &exp, Metadata: map[string]string{"event": "fair"}})
	if err != nil || p.ID != "ppg_1" || p.Status != PaymentPageActive || p.Slug != "fair" || len(p.Items) != 2 ||
		*p.Items[0].Stock != 100 || p.Items[0].Sold != 7 || p.Items[1].Stock != nil || p.Items[1].AmountType != ItemAmountCustomerChoice ||
		*p.Items[1].MaxAmount != 900000 || p.CustomerFields.Phone != CustomerFieldOff || p.Fields[0].Options[1] != "M" ||
		p.ExpiresAt != nil || p.OrdersPaid != 7 || p.AmountPaid != 350000 || p.UpdatedAt.IsZero() {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err = c.PaymentPages.Retrieve(ctx, "ppg_1", &PaymentPageRetrieveParams{Expand: []string{"qr_code"}}); err != nil || p.QRCode != "<svg/>" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := c.PaymentPages.Retrieve(ctx, "ppg_1", nil); err != nil {
		t.Fatal(err)
	}
	all, err := c.PaymentPages.Iter(ctx, &PaymentPageListParams{ListParams: ListParams{Limit: 1}, Status: PaymentPageActive}).All()
	if err != nil || len(all) != 2 {
		t.Fatalf("%+v %v", all, err)
	}
	if _, err := c.PaymentPages.Activate(ctx, "ppg_1", WithIdempotencyKey("on-1")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PaymentPages.Deactivate(ctx, "ppg_1"); err != nil {
		t.Fatal(err)
	}
	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/payment_pages", "", `{"title":"Fair","slug":"fair","currency":"INR","items":[{"name":"Ticket","amount":50000,"required":true,"max_quantity":5,"stock":0},{"name":"Donation","amount_type":"customer_choice","amount":10000,"min_amount":1000,"max_amount":900000}],"customer_fields":{"name":"required","email":"required"},"fields":[{"key":"size","label":"Shirt size","type":"select","required":true,"options":["S","M"]}],"theme_color":"#112233","metadata":{"event":"fair"},"expires_at":"2027-01-10T00:00:00Z"}`},
		{"GET", "/v1/payment_pages/ppg_1", "expand%5B%5D=qr_code", ""},
		{"GET", "/v1/payment_pages/ppg_1", "", ""},
		{"GET", "/v1/payment_pages", "limit=1&status=active", ""},
		{"GET", "/v1/payment_pages", "limit=1&starting_after=ppg_1&status=active", ""},
		{"POST", "/v1/payment_pages/ppg_1/activate", "", `{}`},
		{"POST", "/v1/payment_pages/ppg_1/deactivate", "", `{}`},
	})
	if key := f.reqs()[5].Header.Get("Idempotency-Key"); key != "on-1" {
		t.Fatalf("Idempotency-Key %q", key)
	}
}

func TestPaymentPageUpdate(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: pageJSON})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	var page PaymentPage
	if err := json.Unmarshal([]byte(pageJSON), &page); err != nil {
		t.Fatal(err)
	}
	ticket, donation := page.Items[0].Input(), page.Items[1].Input()
	ticket.Stock = nil // no limit any more
	exp := time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC)
	for _, p := range []*PaymentPageUpdateParams{
		{Title: String("Winter fair")},
		{Items: []PaymentPageItemInput{ticket, donation, {Name: "Poster", Amount: 100}}},
		{ClearExpiresAt: true, Description: String(""), ButtonText: String(""), SuccessMessage: String(""), ThemeColor: String(""), ReturnURL: String("")},
		{Fields: []PaymentPageField{}, AllowedMethods: []PaymentMethodType{}, Metadata: map[string]string{}, CustomerFields: &PaymentPageCustomerFields{}},
		{Fields: []PaymentPageField{}, Params: Params{Extra: map[string]any{"new_field": 1}}},
		{ExpiresAt: &exp},
		{},
	} {
		if _, err := c.PaymentPages.Update(ctx, "ppg_1", p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.PaymentPages.Update(ctx, "ppg_1", &PaymentPageUpdateParams{ExpiresAt: &exp, ClearExpiresAt: true}); err == nil {
		t.Fatal("both ExpiresAt and ClearExpiresAt were sent")
	}
	path := "/v1/payment_pages/ppg_1"
	checkRequests(t, f, []wantRequest{
		{"PATCH", path, "", `{"title":"Winter fair"}`},
		{"PATCH", path, "", `{"items":[{"id":"ppi_1","name":"Ticket","amount_type":"fixed","amount":50000,"required":true,"max_quantity":5},{"id":"ppi_2","name":"Donation","amount_type":"customer_choice","amount":10000,"min_amount":1000,"max_amount":900000,"max_quantity":1},{"name":"Poster","amount":100}]}`},
		{"PATCH", path, "", `{"button_text":"","description":"","expires_at":null,"return_url":"","success_message":"","theme_color":""}`},
		{"PATCH", path, "", `{"allowed_methods":[],"customer_fields":{},"fields":[],"metadata":{}}`},
		{"PATCH", path, "", `{"fields":[],"new_field":1}`},
		{"PATCH", path, "", `{"expires_at":"2027-01-10T00:00:00Z"}`},
		{"PATCH", path, "", `{}`},
	})
}

func TestPaymentPageOrders(t *testing.T) {
	order := func(id string) string {
		return `{"id":"` + id + `","object":"payment_page_order","payment_page_id":"ppg_1","checkout_session_id":"cs_1","payment_id":"pay_1","status":"paid","amount":110000,"currency":"INR","lines":[{"item_id":"ppi_1","name":"Ticket","unit_amount":50000,"quantity":2,"amount":100000},{"item_id":"ppi_2","name":"Donation","unit_amount":10000,"quantity":1,"amount":10000}],"customer":{"name":"Asha","email":"asha@example.com"},"answers":[{"key":"size","label":"Shirt size","value":"M"}],"paid_at":"2026-12-10T00:05:00.000Z","livemode":false,"created_at":"2026-12-10T00:00:00.000Z"}`
	}
	f := newFake(t, fakeResponse{status: 200, body: `{"object":"list","data":[` + order("ppo_2") + `],"has_more":true,"next_cursor":"ppo_2"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + order("ppo_1") + `],"has_more":false,"next_cursor":"ppo_1"}`},
		fakeResponse{status: 200, body: order("ppo_1")},
		fakeResponse{status: 200, body: `{"id":"ppo_3","object":"payment_page_order","status":"open","paid_at":null,"customer":{"email":"a***@example.com"}}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	gte, lt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	all, err := c.PaymentPageOrders.Iter(ctx, &PaymentPageOrderListParams{PaymentPageID: "ppg_1", Status: PaymentPageOrderPaid,
		Created: &TimeRange{Gte: &gte, Lt: &lt}, Expand: []string{"customer_pii"}}).All()
	if err != nil || len(all) != 2 || all[0].ID != "ppo_2" || all[1].ID != "ppo_1" || all[0].Lines[0].Quantity != 2 ||
		all[0].Lines[0].UnitAmount != 50000 || all[0].Customer.Name != "Asha" || all[0].Answers[0].Value != "M" || all[0].PaidAt == nil {
		t.Fatalf("%+v %v", all, err)
	}
	if _, err := c.PaymentPageOrders.Retrieve(ctx, "ppo_1", &PaymentPageOrderRetrieveParams{Expand: []string{"customer_pii"}}); err != nil {
		t.Fatal(err)
	}
	o, err := c.PaymentPageOrders.Retrieve(ctx, "ppo_3", nil)
	if err != nil || o.Status != PaymentPageOrderOpen || o.PaidAt != nil || o.Answers != nil || o.Customer.Email != "a***@example.com" {
		t.Fatalf("%+v %v", o, err)
	}
	if _, err := c.PaymentPageOrders.List(ctx, &PaymentPageOrderListParams{PaymentID: "pay_1"}); err != nil {
		t.Fatal(err)
	}
	filters := "created%5Bgte%5D=2026-12-01T00%3A00%3A00.000Z&created%5Blt%5D=2026-12-11T00%3A00%3A00.000Z&expand%5B%5D=customer_pii&payment_page_id=ppg_1"
	checkRequests(t, f, []wantRequest{
		{"GET", "/v1/payment_page_orders", filters + "&status=paid", ""},
		{"GET", "/v1/payment_page_orders", filters + "&starting_after=ppo_2&status=paid", ""},
		{"GET", "/v1/payment_page_orders/ppo_1", "expand%5B%5D=customer_pii", ""},
		{"GET", "/v1/payment_page_orders/ppo_3", "", ""},
		{"GET", "/v1/payment_page_orders", "payment_id=pay_1", ""},
	})

	var ev Event
	if err := json.Unmarshal([]byte(`{"id":"evt_1","object":"event","type":"payment_page_order.paid","data":{"object":`+order("ppo_1")+`}}`), &ev); err != nil {
		t.Fatal(err)
	}
	if o, err := ev.Data.PaymentPageOrder(); err != nil || ev.Data.ObjectType() != "payment_page_order" || o.ID != "ppo_1" || o.PaymentID != "pay_1" {
		t.Fatalf("%+v %v", o, err)
	}
	var cs CheckoutSession
	if err := json.Unmarshal([]byte(`{"id":"cs_1","payment_page_id":"ppg_1"}`), &cs); err != nil || cs.PaymentPageID != "ppg_1" {
		t.Fatalf("%+v %v", cs, err)
	}
}

func TestDiscountCodes(t *testing.T) {
	coupon := `{"id":"cpn_1","object":"coupon","code":"FAIR10","name":"Fair","percent_off":1000,"duration":"once","times_redeemed":0,"active":true,"applies_to":["subscriptions","payment_pages"],"metadata":{},"livemode":false,"created_at":"2026-12-01T00:00:00Z"}`
	order := `{"id":"ppo_1","object":"payment_page_order","payment_page_id":"ppg_1","checkout_session_id":"cs_1","status":"paid","amount":90000,"currency":"INR","lines":[{"item_id":"ppi_1","name":"Ticket","unit_amount":50000,"quantity":2,"amount":100000}],"discount":{"coupon_id":"cpn_1","code":"FAIR10","amount":10000},"livemode":false,"created_at":"2026-12-10T00:00:00.000Z"}`
	withCoupons := pageJSON[:len(pageJSON)-1] + `,"allow_coupons":true}`
	f := newFake(t, fakeResponse{status: 201, body: coupon}, fakeResponse{status: 200, body: coupon},
		fakeResponse{status: 201, body: withCoupons}, fakeResponse{status: 200, body: withCoupons},
		fakeResponse{status: 200, body: pageJSON}, fakeResponse{status: 200, body: pageJSON},
		fakeResponse{status: 200, body: order})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	cp, err := c.Coupons.Create(ctx, &CouponCreateParams{Code: "fair10", Name: "Fair", PercentOff: 1000, Duration: CouponOnce,
		AppliesTo: []string{CouponAppliesToSubscriptions, CouponAppliesToPaymentPages}})
	if err != nil || len(cp.AppliesTo) != 2 || cp.AppliesTo[1] != CouponAppliesToPaymentPages {
		t.Fatalf("%+v %v", cp, err)
	}
	if _, err := c.Coupons.Update(ctx, "cpn_1", &CouponUpdateParams{AppliesTo: []string{CouponAppliesToPaymentPages}}); err != nil {
		t.Fatal(err)
	}
	p, err := c.PaymentPages.Create(ctx, &PaymentPageCreateParams{Title: "Fair", Currency: "INR",
		Items: []PaymentPageItemInput{{Name: "Ticket", Amount: 50000}}, AllowCoupons: true})
	if err != nil || !p.AllowCoupons {
		t.Fatalf("%+v %v", p, err)
	}
	for _, u := range []*PaymentPageUpdateParams{{AllowCoupons: Bool(true)}, {AllowCoupons: Bool(false)}, {Title: String("Fair")}} {
		if _, err := c.PaymentPages.Update(ctx, "ppg_1", u); err != nil {
			t.Fatal(err)
		}
	}
	o, err := c.PaymentPageOrders.Retrieve(ctx, "ppo_1", nil)
	if err != nil || o.Discount == nil || *o.Discount != (PaymentPageOrderDiscount{CouponID: "cpn_1", Code: "FAIR10", Amount: 10000}) ||
		o.Amount+o.Discount.Amount != o.Lines[0].Amount {
		t.Fatalf("%+v %v", o, err)
	}
	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/coupons", "", `{"code":"fair10","name":"Fair","percent_off":1000,"duration":"once","applies_to":["subscriptions","payment_pages"]}`},
		{"PATCH", "/v1/coupons/cpn_1", "", `{"applies_to":["payment_pages"]}`},
		{"POST", "/v1/payment_pages", "", `{"title":"Fair","currency":"INR","items":[{"name":"Ticket","amount":50000}],"allow_coupons":true}`},
		{"PATCH", "/v1/payment_pages/ppg_1", "", `{"allow_coupons":true}`},
		{"PATCH", "/v1/payment_pages/ppg_1", "", `{"allow_coupons":false}`},
		{"PATCH", "/v1/payment_pages/ppg_1", "", `{"title":"Fair"}`},
		{"GET", "/v1/payment_page_orders/ppo_1", "", ""},
	})

	var ev Event
	if err := json.Unmarshal([]byte(`{"id":"evt_1","object":"event","type":"payment_page_order.paid","data":{"object":`+order+`}}`), &ev); err != nil {
		t.Fatal(err)
	}
	if o, err := ev.Data.PaymentPageOrder(); err != nil || o.Discount == nil || o.Discount.Code != "FAIR10" || o.Discount.Amount != 10000 {
		t.Fatalf("%+v %v", o, err)
	}
	var plain PaymentPageOrder
	if err := json.Unmarshal([]byte(`{"id":"ppo_2","amount":100}`), &plain); err != nil || plain.Discount != nil {
		t.Fatalf("%+v %v", plain, err)
	}
}

func TestPaymentPageOrderRestock(t *testing.T) {
	back := `{"id":"ppo_1","object":"payment_page_order","status":"paid","lines":[{"item_id":"ppi_1","name":"Ticket","unit_amount":50000,"quantity":2,"amount":100000,"restocked":1}]}`
	f := newFake(t, fakeResponse{status: 200, body: back}, fakeResponse{status: 200, body: back})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	o, err := c.PaymentPageOrders.Restock(ctx, "ppo_1", &PaymentPageOrderRestockParams{Lines: []PaymentPageOrderRestockLine{{ItemID: "ppi_1", Quantity: 1}}})
	if err != nil || o.Lines[0].Restocked != 1 {
		t.Fatalf("%+v %v", o, err)
	}
	if _, err := c.PaymentPageOrders.Restock(ctx, "ppo_1", nil); err != nil {
		t.Fatal(err)
	}
	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/payment_page_orders/ppo_1/restock", "", `{"lines":[{"item_id":"ppi_1","quantity":1}]}`},
		{"POST", "/v1/payment_page_orders/ppo_1/restock", "", `{}`},
	})
}
