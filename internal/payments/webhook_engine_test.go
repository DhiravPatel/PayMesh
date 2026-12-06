package payments

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// observations returns "source:state:applied" for every recorded observation of an attempt.
func (h *harness) observations(attemptID string) []string {
	h.t.Helper()
	var out []string
	err := h.d.System(h.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT source, state, applied FROM attempt_observations WHERE attempt_id = $1 ORDER BY id`, attemptID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var src, st string
			var applied bool
			if err := rows.Scan(&src, &st, &applied); err != nil {
				return err
			}
			out = append(out, src+":"+st+":"+strconv.FormatBool(applied))
		}
		return rows.Err()
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

// redeliverWebhooks queues every simulated webhook of a connection again (a provider
// retrying deliveries) and delivers the due ones.
func (h *harness) redeliverWebhooks(connID string) {
	h.t.Helper()
	h.sql(`UPDATE sandbox_webhooks SET delivered_at = NULL, attempts = 0 WHERE connection_id = $1`, connID)
	h.advance(time.Second)
}

// Late success (03 §3.6 edge A11, roadmap phase 4 exit criterion): a verified provider
// success after PayMesh recorded a failure moves the payment to succeeded with late_success,
// and payment.succeeded is emitted exactly once however often the provider repeats it.
func TestLateSuccessAfterFailure(t *testing.T) {
	t.Run("by webhook", func(t *testing.T) {
		h := newHarness(t)
		conn := h.addConn(0, nil)
		// …12: the provider reports a UPI timeout, then captures 5 minutes later.
		o := h.create(10012, upi("collect", "someone@okbank"))
		wantStatus(t, o, "failed")
		h.advance(6 * time.Minute)
		o = h.get(o.ID)
		wantStatus(t, o, "succeeded")
		if !o.LateSuccess || o.AmountCaptured != 10012 || o.FailureCode != "" {
			t.Fatalf("late_success %v captured %d failure %q", o.LateSuccess, o.AmountCaptured, o.FailureCode)
		}
		a := h.onlyAttempt(o.ID)
		if a.Status != string(sdk.AttemptSucceeded) || !a.LateSuccess {
			t.Fatalf("attempt %s late_success %v", a.Status, a.LateSuccess)
		}
		if obs := h.observations(a.ID); !contains2(obs, "webhook:succeeded:true") {
			t.Fatalf("observations %v", obs)
		}
		// The provider repeats the webhook; an inquiry sees the same success.
		h.redeliverWebhooks(conn)
		h.inquireAll(o.ID)
		evs := h.events(o.ID)
		if count(evs, "payment.succeeded") != 1 || count(evs, "payment.failed") != 1 {
			t.Fatalf("events %v", evs)
		}
		// A late-succeeded payment is refundable like any other (REQ-RFD-005).
		amt := int64(2000)
		if _, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &amt}); err != nil {
			t.Fatalf("refund of a late success: %v", err)
		}
	})

	t.Run("by status inquiry", func(t *testing.T) {
		h := newHarness(t)
		h.addConn(0, nil)
		h.deliverOff.Store(true)
		o := h.create(20012, upi("collect", "someone@okbank"))
		wantStatus(t, o, "failed")
		h.inquireAll(o.ID) // still failed at the provider: nothing changes
		wantStatus(t, h.get(o.ID), "failed")
		h.advance(6 * time.Minute)
		h.inquireAll(o.ID)
		h.inquireAll(o.ID)
		o = h.get(o.ID)
		wantStatus(t, o, "succeeded")
		if !o.LateSuccess {
			t.Fatal("late_success not set")
		}
		if evs := h.events(o.ID); count(evs, "payment.succeeded") != 1 {
			t.Fatalf("events %v", evs)
		}
	})

	t.Run("unverified source rejected", func(t *testing.T) {
		h := newHarness(t)
		connID := h.addConn(0, nil)
		h.deliverOff.Store(true)
		o := h.create(30012, upi("collect", "someone@okbank"))
		wantStatus(t, o, "failed")
		a := h.onlyAttempt(o.ID)
		c, err := h.reg.Get(h.ctx, h.s, connID)
		if err != nil {
			t.Fatal(err)
		}
		// A success that is not a verified provider observation (here: what a browser redirect
		// claims, REQ-WHI-003) must not resurrect a failed payment.
		err = h.e.ApplyObservation(h.ctx, c, sdk.Observation{Kind: sdk.ObsPayment,
			PaymentRef: &sdk.PaymentRef{AttemptID: a.ID, ProviderReference: a.ProviderReference},
			Payment: &sdk.PaymentObservation{State: sdk.AttemptSucceeded, AmountCaptured: 30012, Source: sdk.ObservationSource("redirect"),
				ProviderPaymentID: a.ProviderPaymentID, ObservedAt: time.Now()}})
		if err != nil {
			t.Fatal(err)
		}
		if got := h.get(o.ID); got.Status != "failed" || got.LateSuccess {
			t.Fatalf("unverified late success applied: %s %v", got.Status, got.LateSuccess)
		}
		if evs := h.events(o.ID); count(evs, "payment.succeeded") != 0 {
			t.Fatalf("events %v", evs)
		}
	})
}

// TST-WHK-002 / TST-WHK-003 at the payment level: the provider sends the success three times
// (…10) or a stale "processing" after the success (…11); the payment ends succeeded with one
// payment.succeeded event.
func TestDuplicateAndOutOfOrderWebhooks(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	// TST-WHK-002: duplicate deliveries processed once.
	dup := h.create(10010, upi("collect", "someone@okbank"))
	// TST-WHK-003: `succeeded` then `processing` (out of order) leaves the payment succeeded.
	ooo := h.create(10011, upi("collect", "someone@okbank"))
	h.advance(10 * time.Second)
	for _, id := range []string{dup.ID, ooo.ID} {
		o := h.get(id)
		wantStatus(t, o, "succeeded")
		if evs := h.events(id); count(evs, "payment.succeeded") != 1 {
			t.Fatalf("%s events %v", id, evs)
		}
	}
	obs := h.observations(h.onlyAttempt(ooo.ID).ID)
	last := obs[len(obs)-1]
	if !contains2(obs, "webhook:succeeded:true") || last != "webhook:processing:false" {
		t.Fatalf("out-of-order observations %v (the stale processing must be recorded and not applied)", obs)
	}
	obs = h.observations(h.onlyAttempt(dup.ID).ID)
	applied := 0
	for _, x := range obs {
		if x == "webhook:succeeded:true" {
			applied++
		}
	}
	if applied != 1 {
		t.Fatalf("duplicate observations %v", obs)
	}
}

// TST-WHK-009: a webhook for a payment of another tenant's connection is rejected (connection
// mismatch): observations are matched only against the connection whose URL and secret
// received them.
func TestWebhookConnectionMismatchRejected(t *testing.T) {
	h := newHarness(t)
	connA := h.addConn(0, nil)
	// Tenant B with its own sandbox connection and webhook secret; its webhooks are held.
	sB := db.Scope{TenantID: testdb.SeedTenant(t, h.d, "ten_pay_b"), Environment: "test"}
	connB := ids.New(ids.Connection)
	secretB := []byte("whsec_tenant_b_0123456789abcdef0123")
	if err := h.d.Tenant(h.ctx, sB, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies, settings) VALUES ($1,$2,$3,'sandbox','Sandbox B','active',$4,'{INR}',$5)`,
			connB, sB.TenantID, sB.Environment, `{"upi":["intent","qr","collect"],"card":[],"netbanking":[],"wallet":[]}`,
			`{"sandbox_profile":"{\"webhook_delay\":\"1h\"}"}`); err != nil {
			return err
		}
		return h.v.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: sB, OwnerType: "connection", OwnerID: connB},
			map[string][]byte{"webhook_secret": secretB}, 0)
	}); err != nil {
		t.Fatal(err)
	}
	pB, err := h.e.Create(h.ctx, sB, CreateParams{Amount: 40000, Currency: "INR", OrderID: "ord_b_1", Method: upi("intent", ""),
		Confirm: true, ReturnURL: "https://merchant-b.example/return"})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, pB, "requires_customer_action")
	if _, err := h.sbx.SimAct(h.ctx, h.sbxObject(pB.ID), "approve"); err != nil {
		t.Fatal(err)
	}
	var body []byte
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT body FROM sandbox_webhooks WHERE connection_id = $1 AND delivered_at IS NULL
			ORDER BY id DESC LIMIT 1`, connB).Scan(&body)
	}); err != nil {
		t.Fatal(err)
	}
	var ev struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &ev); err != nil || ev.Data.Status != string(sdk.AttemptSucceeded) {
		t.Fatalf("tenant B's success webhook: %s %v", body, err)
	}
	signed := func(secret []byte) sdk.WebhookInput {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		hd := http.Header{}
		hd.Set(all.SandboxTimestampHeader, ts)
		hd.Set(all.SandboxSignatureHeader, all.SandboxSign(secret, ts, body))
		return sdk.WebhookInput{RawBody: body, Headers: hd}
	}
	// B's genuine webhook posted to A's connection URL fails A's signature check.
	if err := h.deliver(h.ctx, connA, signed(secretB)); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("B-signed webhook on A's connection: %v", err)
	}
	// Even correctly signed for A (A's secret leaked or a malicious tenant replaying B's
	// identifiers), it matches nothing on A's connection.
	cA, err := h.reg.Get(h.ctx, h.s, connA)
	if err != nil {
		t.Fatal(err)
	}
	vw, err := cA.Adapter.Provider.VerifyWebhook(h.ctx, h.reg.SDKConn(cA), signed([]byte("whsec_test_0123456789abcdef0123456789")))
	if err != nil {
		t.Fatal(err)
	}
	obs, err := cA.Adapter.Provider.ParseWebhook(h.ctx, h.reg.SDKConn(cA), vw)
	if err != nil || len(obs) == 0 {
		t.Fatalf("parse: %v %v", obs, err)
	}
	for _, o := range obs {
		if err := h.e.ApplyObservation(h.ctx, cA, o); !errors.Is(err, ErrUnmatched) {
			t.Fatalf("B's payment observation applied on A's connection: %v", err)
		}
	}
	got, err := h.e.Get(h.ctx, sB, pB.ID, Expand{})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, got, "requires_customer_action")
	if n := h.num(`SELECT count(*) FROM outbox_events WHERE object_id = $1 AND type = 'payment.succeeded'`, pB.ID); n != 0 {
		t.Fatal("event emitted for a mismatched webhook")
	}
}
