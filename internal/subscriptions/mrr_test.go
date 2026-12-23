package subscriptions

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/migrations"
)

func TestMonthly(t *testing.T) {
	for _, c := range []struct {
		price int64
		freq  string
		want  int64
	}{
		{49900, "monthly", 49900},
		{10000, "weekly", 43333}, // 52/12 a month
		{10001, "weekly", 43338},
		{30000, "quarterly", 10000},
		{10000, "quarterly", 3333},
		{20000, "quarterly", 6667},
		{60000, "half_yearly", 10000},
		{119900, "yearly", 9992},
		{0, "monthly", 0},
		{3000, "daily", 91250}, // 365/12 a month
		{100, "daily", 3042},
		{100, "fortnightly", 0},
	} {
		if got := monthly(c.price, c.freq); got != c.want {
			t.Errorf("monthly(%d, %s) = %d, want %d", c.price, c.freq, got, c.want)
		}
	}
}

func (h *harness) movements(id string) (kinds []string, deltas []int64) {
	h.t.Helper()
	var list struct {
		Data []Movement `json:"data"`
	}
	b, _ := json.Marshal(h.call(200, "GET", "/v1/admin/analytics/subscriptions/movements?limit=100&subscription_id="+id, ""))
	h.must(json.Unmarshal(b, &list))
	for i := len(list.Data) - 1; i >= 0; i-- { // oldest first
		kinds, deltas = append(kinds, list.Data[i].Kind), append(deltas, list.Data[i].MRRDelta)
	}
	return kinds, deltas
}

// A subscription enters MRR at its first billed period and moves with every change: a dearer plan,
// a coupon, a pause and its resume, a failed debit that ends unpaid, and a cancellation.
func TestMRRMovements(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe(`,"max_amount":200000`)
	if k, _ := h.movements(id); len(k) != 0 {
		t.Fatalf("counted before its first period: %v", k)
	}
	h.run()
	dear := h.newPlan(99900, "monthly")
	h.call(200, "PATCH", "/v1/subscriptions/"+id, fmt.Sprintf(`{"plan_id":%q}`, dear))
	half := h.call(201, "POST", "/v1/coupons", `{"name":"Half","percent_off":5000,"duration":"forever"}`)["id"].(string)
	h.call(200, "PATCH", "/v1/subscriptions/"+id, fmt.Sprintf(`{"coupon":%q}`, half))
	h.call(200, "POST", "/v1/subscriptions/"+id+"/pause", `{}`)
	h.call(200, "POST", "/v1/subscriptions/"+id+"/resume", `{}`)
	h.call(200, "POST", "/v1/subscriptions/"+id+"/cancel", `{}`)
	kinds, deltas := h.movements(id)
	want := []string{MRRNew, MRRExpansion, MRRContraction, MRRChurn, MRRReactivation, MRRChurn}
	wantD := []int64{49900, 50000, -49950, -49950, 49950, -49950}
	if fmt.Sprint(kinds) != fmt.Sprint(want) || fmt.Sprint(deltas) != fmt.Sprint(wantD) {
		t.Fatalf("movements %v %v, want %v %v", kinds, deltas, want, wantD)
	}
	if mrr := h.get(id)["mrr"]; mrr != nil {
		t.Fatalf("the subscription shows mrr: %v", mrr)
	}

	// The metrics: one day, everything in it.
	var m Metrics
	b, _ := json.Marshal(h.call(200, "GET", "/v1/admin/analytics/subscriptions?interval=day&from="+t0.Add(-time.Hour).Format(time.RFC3339)+
		"&to="+t0.Add(time.Hour).Format(time.RFC3339), ""))
	h.must(json.Unmarshal(b, &m))
	if m.Currency != "INR" || m.Timezone != "Asia/Kolkata" || len(m.Periods) != 1 || m.Current.MRR != 0 {
		t.Fatalf("metrics %+v", m)
	}
	p := m.Periods[0]
	if p.MRRStart != 0 || p.MRREnd != 0 || p.New != 49900 || p.Expansion != 50000 || p.Contraction != -49950 || p.Churn != -99900 ||
		p.Reactivation != 49950 || p.NetNew != 0 || p.NewSubscriptions != 2 || p.ChurnedSubscriptions != 2 || p.SubscriptionChurn != nil {
		t.Fatalf("period %+v", p)
	}
}

// Past due still counts; unpaid does not. A yearly plan counts a twelfth. Metrics per month carry
// MRR over from period to period, and test-mode figures never mix with live ones.
func TestMRRMetrics(t *testing.T) {
	h := newHarness(t)
	h.plan = h.newPlan(120000, "yearly")
	yearly := h.subscribe(`,"max_amount":200000`)
	h.plan = h.newPlan(49900, "monthly")
	monthlySub := h.subscribe("")
	h.run()
	var m Metrics
	get := func(q string) {
		t.Helper()
		b, _ := json.Marshal(h.call(200, "GET", "/v1/admin/analytics/subscriptions?"+q, ""))
		m = Metrics{}
		h.must(json.Unmarshal(b, &m))
	}
	get("interval=month")
	if m.Current.MRR != 10000+49900 || m.Current.ARR != 12*59900 || m.Current.Subscriptions != 2 || m.Current.Customers != 1 ||
		m.Current.ARPU != 59900 || len(m.Periods) != 13 {
		t.Fatalf("now: %+v, %d periods", m.Current, len(m.Periods))
	}
	last := m.Periods[len(m.Periods)-1]
	if last.MRREnd != 59900 || last.New != 59900 || last.SubscriptionsEnd != 2 {
		t.Fatalf("this month %+v", last)
	}

	// Next month the monthly debit fails: past due counts, unpaid churns.
	h.p.result = declined("insufficient_funds")
	h.goTo("2027-02-11T10:00:00+05:30")
	h.status(monthlySub, StatusPastDue)
	get("interval=month&from=2027-01-01T00:00:00%2B05:30&to=2027-02-28T00:00:00%2B05:30")
	if m.Current.MRR != 59900 || len(m.Periods) != 2 {
		t.Fatalf("past due: %+v", m)
	}
	h.must(h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error { // as the last failed retry does
		x, err := lockSub(h.ctx, tx, h.sc, monthlySub)
		if err != nil {
			return err
		}
		x.Status = StatusUnpaid
		return h.svc.save(h.ctx, tx, x)
	}))
	get("interval=month&from=2027-01-01T00:00:00%2B05:30&to=2027-02-28T00:00:00%2B05:30")
	jan, feb := m.Periods[0], m.Periods[1]
	if jan.MRREnd != 59900 || feb.MRRStart != 59900 || feb.Churn != -49900 || feb.MRREnd != 10000 || feb.SubscriptionsStart != 2 ||
		feb.ChurnedSubscriptions != 1 || feb.SubscriptionChurn == nil || *feb.SubscriptionChurn != 0.5 || feb.RevenueChurn == nil ||
		*feb.RevenueChurn != 0.8331 {
		t.Fatalf("january %+v\nfebruary %+v", jan, feb)
	}
	_ = yearly

	// Validation.
	h.call(400, "GET", "/v1/admin/analytics/subscriptions?interval=hour", "")
	h.call(400, "GET", "/v1/admin/analytics/subscriptions?interval=day&from=2020-01-01T00:00:00Z", "")
	h.call(400, "GET", "/v1/admin/analytics/subscriptions/movements?kind=refund", "")
}

// Migration 0040 gives existing subscriptions their MRR with SQL: it must compute what the Go code
// does (coupons, rounding, frequencies).
func TestMRRBackfillMatchesCode(t *testing.T) {
	h := newHarness(t)
	half := h.call(201, "POST", "/v1/coupons", `{"name":"Third","percent_off":3333,"duration":"forever"}`)["id"].(string)
	fixed := h.call(201, "POST", "/v1/coupons", `{"name":"Flat","amount_off":1001,"currency":"INR","duration":"repeating","duration_periods":5}`)["id"].(string)
	for _, c := range []struct {
		amount int
		freq   string
		extra  string
	}{{10001, "weekly", ""}, {20000, "quarterly", ""}, {119900, "yearly", ""}, {49900, "monthly", `,"coupon":"` + half + `"`},
		{77700, "half_yearly", `,"coupon":"` + fixed + `"`}, {30000, "monthly", ""}} {
		h.plan = h.newPlan(c.amount, c.freq)
		h.subscribe(`,"max_amount":200000` + c.extra)
	}
	h.run()
	want := map[string]int64{}
	h.must(h.d.System(h.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT id, mrr FROM subscriptions WHERE tenant_id = $1`, h.sc.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var mrr int64
			if err := rows.Scan(&id, &mrr); err != nil {
				return err
			}
			want[id] = mrr
		}
		return rows.Err()
	}))
	if len(want) != 6 {
		t.Fatalf("%d subscriptions", len(want))
	}
	b, err := migrations.FS.ReadFile("0040_subscription_mrr.sql")
	h.must(err)
	i := strings.Index(string(b), "WITH counted AS (")
	if i < 0 {
		t.Fatal("backfill not found in 0040")
	}
	backfill := string(b)[i:]
	h.system(`DELETE FROM subscription_mrr_movements WHERE tenant_id = $1`, h.sc.TenantID)
	h.system(`UPDATE subscriptions SET mrr = 0 WHERE tenant_id = $1`, h.sc.TenantID)
	h.system(backfill)
	for id, mrr := range want {
		var got, moved int64
		h.must(h.d.System(h.ctx, func(tx db.Tx) error {
			return tx.QueryRow(h.ctx, `SELECT s.mrr, (SELECT sum(mrr_delta) FROM subscription_mrr_movements m WHERE m.subscription_id = s.id)
				FROM subscriptions s WHERE s.id = $1`, id).Scan(&got, &moved)
		}))
		if mrr == 0 || got != mrr || moved != mrr {
			t.Errorf("%s: code %d, migration %d, movements %d", id, mrr, got, moved)
		}
	}
}
