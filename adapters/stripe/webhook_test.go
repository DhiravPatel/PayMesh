package stripe

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

func sign(secret string, ts int64, body []byte) string {
	mac := sdk.HMACSHA256([]byte(secret), []byte(fmt.Sprintf("%d.%s", ts, body)))
	return hex.EncodeToString(mac)
}

func eventBody(t testing.TB, typ string, obj any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"id": "evt_1", "object": "event", "type": typ, "created": t0.Unix(),
		"livemode": false, "data": map[string]any{"object": obj}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func webhookInput(body []byte, header string) sdk.WebhookInput {
	return sdk.WebhookInput{RawBody: body, ReceivedAt: t0, Headers: http.Header{"Stripe-Signature": {header}}}
}

func signedInput(body []byte, ts time.Time) sdk.WebhookInput {
	return webhookInput(body, fmt.Sprintf("t=%d,v1=%s,v0=deadbeef,secret=whsec_****,payload=abc", ts.Unix(), sign(testWHSec, ts.Unix(), body)))
}

func TestWebhookSignature(t *testing.T) {
	body := eventBody(t, "payment_intent.succeeded", pi("succeeded", map[string]any{"amount_received": 125000}))
	wrong := testkit.Conn(sdk.EnvTest, map[string]string{credWebhookSecret: "whsec_wrong"}, nil, nil, testkit.NewFakeClock(t0))
	testkit.CheckWebhookTamper(t, New(), newConn(nil), signedInput(body, t0), wrong)

	a, conn := New(), newConn(nil)
	v, err := a.VerifyWebhook(context.Background(), conn, signedInput(body, t0))
	if err != nil || v.DedupeKey != "evt_1" || v.ProviderEventID != "evt_1" || v.EventType != "payment_intent.succeeded" || !v.Timestamp.Equal(t0) {
		t.Fatalf("verified %+v %v", v, err)
	}
	// Rotation: two v1 signatures, one with the old secret.
	h := fmt.Sprintf("t=%d,v1=%s,v1=%s", t0.Unix(), sign("whsec_old", t0.Unix(), body), sign(testWHSec, t0.Unix(), body))
	if _, err := a.VerifyWebhook(context.Background(), conn, webhookInput(body, h)); err != nil {
		t.Fatalf("rotation overlap rejected: %v", err)
	}
	// Replay window: 301 s skew rejected, 299 s accepted.
	old := signedInput(body, t0.Add(-301*time.Second))
	if _, err := a.VerifyWebhook(context.Background(), conn, old); !errors.Is(err, sdk.ErrReplayWindow) {
		t.Fatalf("replay: %v", err)
	}
	if _, err := a.VerifyWebhook(context.Background(), conn, signedInput(body, t0.Add(-299*time.Second))); err != nil {
		t.Fatalf("inside window: %v", err)
	}
	// Signed timestamp cannot be swapped.
	tampered := webhookInput(body, fmt.Sprintf("t=%d,v1=%s", t0.Unix()+1, sign(testWHSec, t0.Unix(), body)))
	if _, err := a.VerifyWebhook(context.Background(), conn, tampered); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatal("timestamp swap accepted")
	}
	for _, h := range []string{"", "t=1", "v1=abc", "garbage", fmt.Sprintf("t=%d,v0=%s", t0.Unix(), sign(testWHSec, t0.Unix(), body))} {
		if _, err := a.VerifyWebhook(context.Background(), conn, webhookInput(body, h)); !errors.Is(err, sdk.ErrInvalidSignature) {
			t.Fatalf("header %q: %v", h, err)
		}
	}
	noSecret := testkit.Conn(sdk.EnvTest, map[string]string{}, nil, nil, nil)
	if _, err := a.VerifyWebhook(context.Background(), noSecret, signedInput(body, t0)); !errors.Is(err, sdk.ErrMissingSecret) {
		t.Fatalf("missing secret: %v", err)
	}
}

func parse(t *testing.T, conn sdk.Connection, body []byte) []sdk.Observation {
	t.Helper()
	a := New()
	v, err := a.VerifyWebhook(context.Background(), conn, signedInput(body, t0))
	if err != nil {
		t.Fatal(err)
	}
	obs, err := a.ParseWebhook(context.Background(), conn, v)
	if err != nil {
		t.Fatal(err)
	}
	return obs
}

func TestParseWebhookPaymentEvents(t *testing.T) {
	cases := []struct {
		typ   string
		obj   map[string]any
		state sdk.AttemptState
		fail  sdk.FailureCode
	}{
		{"payment_intent.succeeded", pi("succeeded", map[string]any{"amount_received": 125000}), sdk.AttemptSucceeded, ""},
		{"payment_intent.amount_capturable_updated", pi("requires_capture", map[string]any{"amount_capturable": 125000}), sdk.AttemptAuthorized, ""},
		{"payment_intent.processing", pi("processing", nil), sdk.AttemptProcessing, ""},
		{"payment_intent.canceled", pi("canceled", map[string]any{"cancellation_reason": "abandoned"}), sdk.AttemptCancelled, sdk.FailCancelled},
		{"payment_intent.payment_failed", pi("requires_payment_method", map[string]any{"last_payment_error": map[string]any{
			"type": "card_error", "code": "card_declined", "decline_code": "fraudulent"}}), sdk.AttemptFailed, sdk.FailRiskRejectedByProvider},
		{"payment_intent.payment_failed", pi("requires_payment_method", nil), sdk.AttemptFailed, sdk.FailUnknown},
		{"payment_intent.requires_action", pi("requires_action", nil), sdk.AttemptRequiresAction, ""},
	}
	for _, c := range cases {
		obs := parse(t, newConn(nil), eventBody(t, c.typ, c.obj))
		if len(obs) != 1 || obs[0].Ignored || obs[0].Payment == nil {
			t.Fatalf("%s: %+v", c.typ, obs)
		}
		p := obs[0].Payment
		if p.State != c.state || p.Source != sdk.SourceWebhook || !p.ObservedAt.Equal(t0) || p.NextAction != nil {
			t.Fatalf("%s: %+v", c.typ, p)
		}
		if c.fail != "" && (p.Failure == nil || p.Failure.Code != c.fail) {
			t.Fatalf("%s failure %+v", c.typ, p.Failure)
		}
		if r := obs[0].PaymentRef; r == nil || r.ProviderReference != testRef || r.ProviderPaymentID != "pi_3Abc" {
			t.Fatalf("%s ref %+v", c.typ, r)
		}
	}
	// Hosted flow: the session event links the PaymentIntent ID to our reference.
	obs := parse(t, newConn(nil), eventBody(t, "checkout.session.completed", map[string]any{"id": "cs_1", "object": "checkout.session",
		"status": "complete", "payment_status": "paid", "payment_intent": "pi_9", "metadata": map[string]any{"paymesh_ref": testRef}}))
	if p := obs[0]; p.Payment.State != sdk.AttemptSucceeded || p.PaymentRef.ProviderPaymentID != "pi_9" || p.PaymentRef.ProviderOrderID != "cs_1" || p.PaymentRef.ProviderReference != testRef {
		t.Fatalf("session completed %+v %+v", p.Payment, p.PaymentRef)
	}
	obs = parse(t, newConn(nil), eventBody(t, "checkout.session.expired", map[string]any{"id": "cs_1", "status": "expired",
		"client_reference_id": testRef}))
	if p := obs[0]; p.Payment.State != sdk.AttemptExpired || p.PaymentRef.ProviderReference != testRef {
		t.Fatalf("session expired %+v", p.Payment)
	}
}

func TestParseWebhookRefundsDisputesAndIgnored(t *testing.T) {
	obs := parse(t, newConn(nil), eventBody(t, "refund.updated", refundJSON("succeeded", map[string]any{
		"destination_details": map[string]any{"card": map[string]any{"reference": "74567890123456789012345", "reference_type": "acquirer_reference_number"}}})))
	r := obs[0]
	if r.Kind != sdk.ObsRefund || r.Refund.State != sdk.RefundSucceeded || r.RefundRef.ProviderReference != "rfd_ref_1" ||
		r.RefundRef.ProviderRefundID != "re_1" || r.RefundRef.Payment.ProviderPaymentID != "pi_3Abc" || r.Refund.ARN == "" {
		t.Fatalf("refund %+v %+v", r.Refund, r.RefundRef)
	}
	obs = parse(t, newConn(nil), eventBody(t, "refund.failed", refundJSON("failed", map[string]any{"failure_reason": "lost_or_stolen_card"})))
	if obs[0].Refund.State != sdk.RefundFailed || obs[0].Refund.Failure.Code != sdk.FailCardDeclined {
		t.Fatalf("refund failed %+v", obs[0].Refund)
	}
	obs = parse(t, newConn(nil), eventBody(t, "charge.refunded", map[string]any{"id": "ch_1", "object": "charge",
		"refunds": map[string]any{"data": []any{refundJSON("succeeded", nil)}}}))
	if len(obs) != 1 || obs[0].Refund == nil || obs[0].Refund.State != sdk.RefundSucceeded {
		t.Fatalf("charge.refunded with refunds %+v", obs)
	}
	obs = parse(t, newConn(nil), eventBody(t, "charge.refunded", map[string]any{"id": "ch_1", "object": "charge"}))
	if !obs[0].Ignored {
		t.Fatal("charge.refunded without refund list must be ignored (refund.* events carry it)")
	}
	obs = parse(t, newConn(nil), eventBody(t, "charge.dispute.created", map[string]any{"id": "dp_1", "amount": 125000,
		"currency": "usd", "status": "needs_response", "reason": "fraudulent", "payment_intent": "pi_3Abc",
		"evidence_details": map[string]any{"due_by": t0.Add(7 * 24 * time.Hour).Unix()}}))
	d := obs[0]
	if d.Kind != sdk.ObsDispute || d.Dispute.Status != sdk.DisputeNeedsResponse || d.Dispute.Amount.Amount != 125000 ||
		d.Dispute.Payment.ProviderPaymentID != "pi_3Abc" || d.Dispute.EvidenceDueBy.IsZero() {
		t.Fatalf("dispute %+v", d.Dispute)
	}
	for _, typ := range []string{"customer.created", "payment_intent.partially_funded", "invoice.paid"} {
		obs = parse(t, newConn(nil), eventBody(t, typ, map[string]any{"id": "x"}))
		if len(obs) != 1 || !obs[0].Ignored || obs[0].EventType != typ {
			t.Fatalf("%s not ignored: %+v", typ, obs)
		}
	}
	// A test-mode event on a live connection is ignored.
	live := testkit.Conn(sdk.EnvLive, creds(), nil, nil, testkit.NewFakeClock(t0))
	obs = parse(t, live, eventBody(t, "payment_intent.succeeded", pi("succeeded", nil)))
	if !obs[0].Ignored {
		t.Fatal("livemode mismatch must be ignored")
	}
}
