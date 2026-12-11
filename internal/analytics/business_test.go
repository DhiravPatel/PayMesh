package analytics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
)

type bizPay struct {
	status, method, currency, customer, failure, category, session string
	amount                                                         int64
	attempts                                                       int
	at                                                             time.Time
	details                                                        string
	fee                                                            int64
}

// pay inserts a payment with one attempt and returns the payment and attempt ids.
func (e *env) pay(p bizPay) (string, string) {
	e.t.Helper()
	pay, att := ids.New(ids.Payment), ids.New(ids.Attempt)
	if p.currency == "" {
		p.currency = "INR"
	}
	if p.attempts == 0 && p.status != "created" {
		p.attempts = 1
	}
	if p.details == "" {
		p.details = "{}"
	}
	attStatus := p.status
	if p.status == "created" {
		attStatus = "initialized"
	}
	var captured int64
	if p.status == "succeeded" {
		captured = p.amount
	}
	e.exec(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, method_type,
			selected_connection_id, attempt_count, expires_at, created_at, amount_captured, customer_id, failure_code, checkout_session_id,
			current_attempt_id)
		VALUES ($1,$2,$3,$1,$4,$5,$6,'automatic',$7,$8,$9,$10,$10,$11,NULLIF($12,''),NULLIF($13,''),NULLIF($14,''),$15)`,
		pay, e.sc.TenantID, e.sc.Environment, p.amount, p.currency, p.status, p.method, e.conn, p.attempts, p.at, captured, p.customer,
		p.failure, p.session, att)
	e.exec(`INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version,
			routing_decision_id, provider_reference, amount, currency, method_type, status, failure_category, failure_code, method_details,
			amount_captured, provider_fee, provider_tax, created_at, completed_at)
		VALUES ($1,$2,$3,$4,1,$5,'sandbox','1','rd',$1,$6,$7,$8,$9,NULLIF($10,''),NULLIF($11,''),$12::jsonb,$13,
			CASE WHEN $14::bigint > 0 THEN $14::bigint END, CASE WHEN $14::bigint > 0 THEN 36 END, $15, $15)`,
		att, pay, e.sc.TenantID, e.sc.Environment, e.conn, p.amount, p.currency, p.method, attStatus, p.category, p.failure, p.details,
		captured, p.fee, p.at)
	return pay, att
}

func TestBusinessAnalytics(t *testing.T) {
	d := testdb.New(t)
	e := &env{t: t, ctx: context.Background(), d: d, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_biz"), Environment: "test"},
		s: New(d, nil), conn: ids.New(ids.Connection)}
	e.exec(`UPDATE tenants SET timezone = 'Asia/Kolkata', default_currency = 'INR' WHERE id = $1`, e.sc.TenantID)
	e.exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
		VALUES ($1,$2,$3,'sandbox','Main sandbox','active','{"upi":["intent"]}','{INR}')`, e.conn, e.sc.TenantID, e.sc.Environment)
	ist, _ := time.LoadLocation("Asia/Kolkata")
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, ist) // a Sunday
	to := from.AddDate(0, 0, 7)
	day := func(n, hour int) time.Time { return from.AddDate(0, 0, n).Add(time.Duration(hour) * time.Hour) }
	c1, c2 := ids.New(ids.Customer), ids.New(ids.Customer)
	e.exec(`INSERT INTO customers (id, tenant_id, environment, reference, created_at) VALUES ($1,$3,$4,'C-1',$5), ($2,$3,$4,'C-2',$6)`,
		c1, c2, e.sc.TenantID, e.sc.Environment, from.AddDate(0, 0, -3), day(2, 1))
	link, cs := ids.New(ids.PaymentLink), ids.New(ids.CheckoutSession)

	// The period before: c1's first payment.
	e.pay(bizPay{status: "succeeded", method: "upi", amount: 15000, customer: c1, at: from.AddDate(0, 0, -3)})
	p1, a1 := e.pay(bizPay{status: "succeeded", method: "card", amount: 10000, customer: c1, at: day(0, 10), fee: 200,
		details: `{"card_network":"Visa","card_type":"credit","card_issuer_country":"in"}`})
	p2, a2 := e.pay(bizPay{status: "succeeded", method: "upi", amount: 20000, customer: c1, at: day(1, 9), details: `{"upi_app":"gpay"}`})
	p3, _ := e.pay(bizPay{status: "succeeded", method: "upi", amount: 31000, customer: c2, at: day(2, 12), session: cs})
	e.pay(bizPay{status: "failed", method: "card", amount: 5000, at: day(2, 13), failure: "card_declined", category: "declined"})
	e.pay(bizPay{status: "expired", method: "upi", amount: 4000, at: day(3, 14), category: "customer_abandoned"})
	e.pay(bizPay{status: "succeeded", method: "netbanking", amount: 6000, at: day(4, 15), attempts: 2})
	e.pay(bizPay{status: "created", method: "upi", amount: 7000, at: day(5, 16)})
	e.pay(bizPay{status: "succeeded", method: "card", currency: "USD", amount: 900, at: day(1, 9)}) // another currency
	e.pay(bizPay{status: "succeeded", method: "upi", amount: 99000, at: to.Add(time.Minute)})       // after the range

	e.exec(`INSERT INTO payment_links (id, tenant_id, environment, token, status, amount, currency, amount_paid, created_at)
		VALUES ($1,$2,$3,'tok_biz','completed',31000,'INR',31000,$4)`, link, e.sc.TenantID, e.sc.Environment, day(2, 11))
	e.exec(`INSERT INTO checkout_sessions (id, tenant_id, environment, status, amount, currency, order_id, allowed_methods, method_order,
			client_secret_hash, expires_at, created_at, payment_id, payment_link_id)
		VALUES ($1,$2,$3,'complete',31000,'INR','o1','{upi}','{upi}','\x00',$4,$5,$6,$7),
			($8,$2,$3,'open',1000,'INR','o2','{upi}','{upi}','\x00',$4,$5,NULL,NULL),
			($9,$2,$3,'expired',1000,'INR','o3','{upi}','{upi}','\x00',$4,$5,NULL,NULL)`,
		cs, e.sc.TenantID, e.sc.Environment, to.AddDate(0, 0, 1), day(2, 11), p3, link, ids.New(ids.CheckoutSession), ids.New(ids.CheckoutSession))
	e.exec(`INSERT INTO refunds (id, tenant_id, environment, payment_id, attempt_id, connection_id, amount, currency, status, provider_reference, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,5000,'INR','succeeded','r1',$7), ($8,$2,$3,$4,$5,$6,1000,'INR','pending','r2',$7)`,
		ids.New(ids.Refund), e.sc.TenantID, e.sc.Environment, p2, a2, e.conn, day(3, 10), ids.New(ids.Refund))
	e.exec(`INSERT INTO disputes (id, tenant_id, environment, payment_id, attempt_id, connection_id, provider_dispute_id, amount, currency, reason, status, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,'d1',10000,'INR','fraudulent','lost',$7), ($8,$2,$3,$4,$5,$6,'d2',10000,'INR','fraudulent','warning_closed',$7)`,
		ids.New(ids.Dispute), e.sc.TenantID, e.sc.Environment, p1, a1, e.conn, day(4, 10), ids.New(ids.Dispute))

	rev, err := e.s.Revenue(e.ctx, e.sc, BusinessParams{From: from, To: to})
	if err != nil {
		t.Fatal(err)
	}
	c := rev.Current
	if c.Payments != 7 || c.Succeeded != 4 || c.Failed != 1 || !near(c.SuccessRate, 4.0/6) || c.GrossVolume != 67000 || c.AverageOrderValue != 16750 {
		t.Fatalf("payments %+v", c)
	}
	if c.Refunds != 1 || c.RefundedAmount != 5000 || !near(c.RefundRate, 0.0746) || c.Disputes != 1 || c.DisputesLostAmount != 10000 ||
		!near(c.DisputeRate, 0.25) || c.NetVolume != 52000 || c.FeesReported != 236 || c.Customers != 2 {
		t.Fatalf("refunds, disputes, net %+v", c)
	}
	if rev.Currency != "INR" || rev.Timezone != "Asia/Kolkata" || rev.Previous.GrossVolume != 15000 || rev.Previous.Customers != 1 ||
		rev.Change.GrossVolume == nil || !near(*rev.Change.GrossVolume, 3.4667) || rev.Change.DisputeRate != 0.25 {
		t.Fatalf("comparison %+v %+v", rev.Previous, rev.Change)
	}
	if len(rev.Periods) != 7 || rev.Periods[0].GrossVolume != 10000 || !rev.Periods[0].Start.Equal(from) || rev.Periods[1].NetVolume != 20000 ||
		rev.Periods[3].RefundedAmount != 5000 || rev.Periods[3].NetVolume != -5000 || rev.Periods[4].DisputesLost != 10000 {
		t.Fatalf("days %+v", rev.Periods)
	}
	week, err := e.s.Revenue(e.ctx, e.sc, BusinessParams{From: from, To: to, Interval: "week"})
	if err != nil || len(week.Periods) != 2 || !week.Periods[0].Start.Equal(from) || !week.Periods[0].End.Equal(day(1, 0)) ||
		week.Periods[0].GrossVolume != 10000 || week.Periods[1].GrossVolume != 57000 {
		t.Fatalf("weeks (Monday to Sunday) %+v %v", week, err)
	}
	if usd, err := e.s.Revenue(e.ctx, e.sc, BusinessParams{From: from, To: to, Currency: "USD"}); err != nil || usd.Current.GrossVolume != 900 {
		t.Fatalf("USD %+v %v", usd, err)
	}
	if _, err := e.s.Revenue(e.ctx, e.sc, BusinessParams{From: from.AddDate(-2, 0, 0), To: to}); err == nil {
		t.Fatal("two years accepted")
	}

	bd := func(dim string, limit int) *Breakdown {
		t.Helper()
		b, err := e.s.Breakdown(e.ctx, e.sc, dim, BusinessParams{From: from, To: to, Limit: limit})
		if err != nil {
			t.Fatal(dim, err)
		}
		return b
	}
	m := bd("method", 0)
	if len(m.Rows) != 3 || m.Rows[0].Key != "upi" || m.Rows[0].Payments != 4 || m.Rows[0].GrossVolume != 51000 || m.Rows[1].Key != "card" ||
		!near(m.Rows[1].SuccessRate, 0.5) || m.Rows[1].FailedAmount != 5000 || !near(m.Rows[0].VolumeShare, 51000.0/67000) || m.Other != nil {
		t.Fatalf("method %+v", m.Rows)
	}
	if m := bd("method", 1); len(m.Rows) != 1 || m.Other == nil || m.Other.Payments != 3 || m.Other.GrossVolume != 16000 {
		t.Fatalf("limit and other %+v %+v", m.Rows, m.Other)
	}
	if n := bd("card_network", 0); n.Rows[0].Key != "" || n.Rows[1].Key != "visa" || n.Rows[1].GrossVolume != 10000 {
		t.Fatalf("card_network %+v", n.Rows)
	}
	if f := bd("failure_code", 0); len(f.Rows) != 1 || f.Rows[0].Key != "card_declined" || f.Rows[0].Payments != 1 || f.Rows[0].PaymentShare != 1 {
		t.Fatalf("failure_code %+v", f.Rows)
	}
	if f := bd("failure_category", 0); len(f.Rows) != 1 || f.Rows[0].Key != "declined" {
		t.Fatalf("failure_category %+v", f.Rows)
	}
	src := bd("source", 0)
	if len(src.Rows) != 2 || src.Rows[0].Key != "api" || src.Rows[1].Key != "payment_link" || src.Rows[1].GrossVolume != 31000 {
		t.Fatalf("source %+v", src.Rows)
	}
	if c := bd("connection", 0); len(c.Rows) != 1 || c.Rows[0].Label != "Main sandbox" || c.Rows[0].Provider != "sandbox" {
		t.Fatalf("connection %+v", c.Rows)
	}
	if p := bd("provider", 0); len(p.Rows) != 1 || p.Rows[0].Key != "sandbox" {
		t.Fatalf("provider %+v", p.Rows)
	}
	h := bd("hour_of_day", 0)
	if len(h.Rows) != 24 || h.Rows[10].Key != "10" || h.Rows[10].Payments != 1 || h.Rows[11].Payments != 0 {
		t.Fatalf("hours (local) %+v", h.Rows)
	}
	w := bd("day_of_week", 0)
	if len(w.Rows) != 7 || w.Rows[6].Label != "Sunday" || w.Rows[6].Payments != 1 || w.Rows[0].Label != "Monday" || w.Rows[0].Payments != 1 {
		t.Fatalf("weekdays %+v", w.Rows)
	}
	if wh := bd("weekday_hour", 0); len(wh.Rows) != 168 || wh.Rows[6*24+10].Key != "7-10" || wh.Rows[6*24+10].Payments != 1 {
		t.Fatalf("weekday_hour %d rows", len(wh.Rows))
	}
	for _, dim := range Dimensions {
		bd(dim, 0) // every dimension's SQL runs
	}
	if _, err := e.s.Breakdown(e.ctx, e.sc, "colour", BusinessParams{From: from, To: to}); err == nil {
		t.Fatal("unknown dimension accepted")
	}

	cu, err := e.s.Customers(e.ctx, e.sc, BusinessParams{From: from, To: to})
	if err != nil {
		t.Fatal(err)
	}
	if cu.PayingCustomers != 2 || cu.NewCustomers != 1 || cu.ReturningCustomers != 1 || cu.RepeatCustomers != 1 || cu.RepeatRate != 0.5 ||
		cu.CustomerVolume != 61000 || cu.RevenuePerCustomer != 30500 || cu.AverageLifetimeValue != 38000 || cu.PaymentsPerCustomer != 1.5 ||
		cu.GuestPayments != 1 || cu.GuestVolume != 6000 || cu.CustomersCreated != 1 {
		t.Fatalf("customers %+v", cu)
	}
	if len(cu.TopCustomers) != 2 || cu.TopCustomers[0].CustomerID != c2 || cu.TopCustomers[0].Reference != "C-2" ||
		cu.TopCustomers[1].LifetimeValue != 45000 || cu.TopCustomers[1].Payments != 2 || !cu.TopCustomers[1].FirstPaidAt.Equal(from.AddDate(0, 0, -3)) {
		t.Fatalf("top customers %+v", cu.TopCustomers)
	}

	fu, err := e.s.Funnel(e.ctx, e.sc, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if fu.Checkout[0].Count != 3 || fu.Checkout[1].Count != 1 || fu.Checkout[2].Count != 1 || fu.CheckoutClosed != 1 || !near(fu.Checkout[2].Rate, 1.0/3) {
		t.Fatalf("checkout funnel %+v", fu.Checkout)
	}
	// Payments of every currency: the USD one counts.
	if fu.Payments[0].Count != 8 || fu.Payments[1].Count != 7 || fu.Payments[2].Count != 5 || fu.Failed != 1 || fu.Abandoned != 1 ||
		fu.Pending != 0 || fu.RecoveredByRetry != 1 {
		t.Fatalf("payment funnel %+v %+v", fu.Payments, fu)
	}
	if fu.PaymentLinks[0].Count != 1 || fu.PaymentLinks[1].Count != 1 || fu.PaymentLinks[2].Count != 1 {
		t.Fatalf("link funnel %+v", fu.PaymentLinks)
	}

	// HTTP: every endpoint answers what the contract describes; analytics:read is needed.
	mux := http.NewServeMux()
	e.s.Routes(mux)
	get := func(p *auth.Principal, url string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req = req.WithContext(httpx.WithPrincipal(req.Context(), p))
		rec := httptest.NewRecorder()
		contract.Handler(t, mux).ServeHTTP(rec, req)
		return rec
	}
	ro := &auth.Principal{Kind: auth.KindUser, TenantID: e.sc.TenantID, Environment: "test", UserID: "usr_ro", Role: auth.RoleReadOnly}
	rng := "from=" + from.UTC().Format(time.RFC3339) + "&to=" + to.UTC().Format(time.RFC3339)
	for _, u := range []string{"revenue?interval=month&" + rng, "breakdown?dimension=card_network&limit=1&" + rng, "breakdown?dimension=weekday_hour&" + rng,
		"customers?limit=1&" + rng, "funnel?" + rng, "revenue", "breakdown", "customers", "funnel"} {
		if rec := get(ro, "/v1/admin/analytics/"+u); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", u, rec.Code, rec.Body)
		}
	}
	rec := get(ro, "/v1/admin/analytics/revenue?interval=week&"+rng)
	var body Revenue
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Current.GrossVolume != 67000 || len(body.Periods) != 2 {
		t.Fatalf("revenue body %s", rec.Body)
	}
	for _, u := range []string{"revenue?interval=year", "breakdown?dimension=colour", "customers?limit=500", "revenue?currency=RUPEES",
		"funnel?from=2024-01-01T00:00:00Z&to=2026-01-01T00:00:00Z"} {
		if rec := get(ro, "/v1/admin/analytics/"+u); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d, want 400", u, rec.Code)
		}
	}
	restricted := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", TenantID: e.sc.TenantID, Environment: "test",
		KeyID: "key_r", Scopes: []string{auth.ScopePaymentsRead}}
	if rec := get(restricted, "/v1/admin/analytics/revenue"); rec.Code != http.StatusForbidden {
		t.Fatalf("restricted key: %d", rec.Code)
	}
}
