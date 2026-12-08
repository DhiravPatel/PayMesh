package checkout

import (
	"net/http"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/vault"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// TST-WHK-008: return URL landing without webhook: a status inquiry is run, and the merchant
// redirect contains no authoritative status (REQ-WHI-003): only payment_id and a status hint
// that PayMesh derived from its own state, never from what the browser brought back.
func TestReturnLandingRunsInquiryWithoutWebhook(t *testing.T) {
	h := newHarness(t)
	// The provider's webhooks are held for an hour: only the return landing can reveal the
	// outcome during this test.
	conn := ids.New(ids.Connection)
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies, settings) VALUES ($1,$2,$3,'sandbox','Sandbox','active',$4,'{INR}',$5)`,
			conn, h.s.TenantID, h.s.Environment, `{"upi":["intent"],"card":[],"netbanking":[],"wallet":[]}`,
			`{"sandbox_profile":"{\"webhook_delay\":\"1h\"}"}`); err != nil {
			return err
		}
		return h.v.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.s, OwnerType: "connection", OwnerID: conn},
			map[string][]byte{"webhook_secret": []byte("whsec_test_0123456789abcdef0123456789")}, 0)
	}); err != nil {
		t.Fatal(err)
	}
	const merchantReturn = "https://merchant.example/return?order=42"
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 45000, Currency: "INR", OrderID: "ord_return_1",
		Method: &sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{}}, Confirm: true, ReturnURL: merchantReturn})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != "requires_customer_action" || p.NextAction == nil || p.NextAction.Type != sdk.NextActionRedirect {
		t.Fatalf("card payment: %s %+v", p.Status, p.NextAction)
	}
	atts, err := h.e.Attempts(h.ctx, h.s, p.ID)
	if err != nil || len(atts) != 1 {
		t.Fatalf("attempts %v %v", atts, err)
	}
	att := atts[0].ID

	inquiries := func() int {
		var n int
		if err := h.d.System(h.ctx, func(tx db.Tx) error {
			return tx.QueryRow(h.ctx, `SELECT status_check_count FROM payment_attempts WHERE id = $1`, att).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	land := func(query string) (*url.URL, string) {
		t.Helper()
		w := h.do(http.MethodGet, "/checkout/return/"+att+"/done"+query, nil, nil)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("return landing: %d %s", w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("headers %v", w.Header())
		}
		u, err := url.Parse(w.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		return u, w.Header().Get("Location")
	}
	checkRedirect := func(u *url.URL, raw, wantHint string) {
		t.Helper()
		if u.Scheme+"://"+u.Host+u.Path != "https://merchant.example/return" {
			t.Fatalf("redirect to %s", raw)
		}
		q := u.Query()
		keys := make([]string, 0, len(q))
		for k := range q {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		// The merchant's own parameters, the payment id and a hint: nothing signed, no amount,
		// no provider identifiers a merchant could mistake for proof of payment.
		if !slices.Equal(keys, []string{"order", "payment_id", "status"}) || q.Get("order") != "42" || q.Get("payment_id") != p.ID {
			t.Fatalf("redirect query %v", q)
		}
		if q.Get("status") != wantHint {
			t.Fatalf("status hint %q, want %q", q.Get("status"), wantHint)
		}
	}

	// A forged landing before the customer paid: whatever the browser claims, the hint comes
	// from the inquiry and the payment does not move.
	before := inquiries()
	u, raw := land("?status=succeeded&razorpay_payment_id=pay_x&razorpay_signature=deadbeef")
	if inquiries() <= before {
		t.Fatal("the return landing did not run a status inquiry")
	}
	checkRedirect(u, raw, "requires_customer_action")
	if got, _ := h.e.Get(h.ctx, h.s, p.ID, payments.Expand{}); got.Status != "requires_customer_action" {
		t.Fatalf("payment moved by a forged return: %s", got.Status)
	}
	// The URL needs no credential: repeated landings within 10 s ask the provider at most once.
	before = inquiries()
	for range 5 {
		u, raw = land("")
		checkRedirect(u, raw, "requires_customer_action")
	}
	if inquiries() != before {
		t.Fatalf("repeated landings ran %d inquiries", inquiries()-before)
	}

	// The customer completes the provider page; the provider's webhook has not arrived. The
	// landing comes after the 10 s window.
	h.sim(p.ID, "approve")
	var shift atomic.Int64
	h.e.Now = func() time.Time { return time.Now().Add(time.Duration(shift.Load())) }
	shift.Store(int64(11 * time.Second))
	before = inquiries()
	u, raw = land("")
	if inquiries() <= before {
		t.Fatal("the return landing did not run a status inquiry")
	}
	checkRedirect(u, raw, "succeeded")
	got, err := h.e.Get(h.ctx, h.s, p.ID, payments.Expand{})
	if err != nil || got.Status != "succeeded" {
		t.Fatalf("after the landing: %+v %v", got, err)
	}
	var webhooks, applied int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FILTER (WHERE source = 'webhook'),
			count(*) FILTER (WHERE source = 'status_inquiry' AND state = 'succeeded' AND applied)
			FROM attempt_observations WHERE attempt_id = $1`, att).Scan(&webhooks, &applied)
	}); err != nil {
		t.Fatal(err)
	}
	if webhooks != 0 || applied != 1 {
		t.Fatalf("observations: %d webhook, %d applied inquiry success", webhooks, applied)
	}
	if evs := h.events(p.ID); !slices.Contains(evs, "payment.succeeded") {
		t.Fatalf("events %v", evs)
	}
	// A final payment is never inquired again from the return URL, whatever the window.
	before = inquiries()
	for i := range 3 {
		shift.Store(int64(time.Duration(i+2) * 11 * time.Second))
		u, raw = land("")
		checkRedirect(u, raw, "succeeded")
	}
	if inquiries() != before {
		t.Fatalf("landings on a succeeded payment ran %d inquiries", inquiries()-before)
	}
}
