package webhook

import (
	"errors"
	"strconv"
	"testing"
	"time"
)

const secret = "whsec_test_secret"

var payload = []byte(`{"id":"evt_1","object":"event","type":"payment.succeeded","api_version":"2026-12-01","created_at":"2026-11-29T07:00:00.000Z","livemode":false,"tenant_id":"ten_1","data":{"object":{"id":"pay_1","object":"payment","order_id":"order_12345","amount":250000,"currency":"INR","status":"succeeded","created_at":"2026-11-29T06:59:41.000Z","updated_at":"2026-11-29T07:00:00.000Z"},"previous_attributes":{"status":"requires_customer_action"}},"sequence":4}`)

func TestValidSignature(t *testing.T) {
	now := time.Now()
	sig, ts := GenerateTestHeaders(payload, now, secret)
	ev, err := ConstructEvent(payload, sig, ts, secret)
	if err != nil {
		t.Fatal(err)
	}
	if ev.ID != "evt_1" || ev.Type != "payment.succeeded" || ev.Sequence != 4 || ev.Data.ObjectType() != "payment" {
		t.Fatalf("%+v", ev)
	}
	p, err := ev.Data.Payment()
	if err != nil || p.OrderID != "order_12345" {
		t.Fatalf("%+v %v", p, err)
	}
	if ev.Data.PreviousAttributes["status"] != "requires_customer_action" {
		t.Fatal("previous attributes")
	}
}

func TestKnownVector(t *testing.T) {
	// hex(HMAC-SHA256("whsec_test_secret", "1764399600." + "{}"))
	got := GenerateSignature([]byte("{}"), secret, time.Unix(1764399600, 0))
	if len(got) != 64 {
		t.Fatalf("len %d", len(got))
	}
	clock := WithClock(func() time.Time { return time.Unix(1764399600, 0) })
	if err := VerifySignature([]byte("{}"), "v1="+got, "1764399600", secret, clock); err != nil {
		t.Fatal(err)
	}
}

func TestFailures(t *testing.T) {
	now := time.Unix(1764399600, 0)
	clock := WithClock(func() time.Time { return now })
	sig, ts := GenerateTestHeaders(payload, now, secret)
	tampered := append([]byte(nil), payload...)
	tampered[10] = 'X'

	oldSig, oldTs := GenerateTestHeaders(payload, now.Add(-301*time.Second), secret)
	futSig, futTs := GenerateTestHeaders(payload, now.Add(301*time.Second), secret)
	edgeSig, edgeTs := GenerateTestHeaders(payload, now.Add(-300*time.Second), secret)

	cases := []struct {
		name    string
		body    []byte
		sig, ts string
		secret  string
		want    error
	}{
		{"tampered body", tampered, sig, ts, secret, ErrSignatureMismatch},
		{"wrong secret", payload, sig, ts, "whsec_other", ErrSignatureMismatch},
		{"expired timestamp", payload, oldSig, oldTs, secret, ErrTimestampOutside},
		{"future timestamp", payload, futSig, futTs, secret, ErrTimestampOutside},
		{"timestamp swapped", payload, sig, strconv.FormatInt(now.Unix()+1, 10), secret, ErrSignatureMismatch},
		{"missing v1", payload, "v0=abc, t=123", ts, secret, ErrNoSignatures},
		{"empty header", payload, "", ts, secret, ErrNoSignatures},
		{"non numeric timestamp", payload, sig, "yesterday", secret, ErrInvalidTimestamp},
		{"empty secret", payload, sig, ts, "", ErrMissingSecret},
		{"not json", []byte("not json"), "", ts, secret, ErrNoSignatures},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ConstructEvent(tc.body, tc.sig, tc.ts, tc.secret, clock)
			var sve *SignatureVerificationError
			if !errors.As(err, &sve) || !errors.Is(err, tc.want) {
				t.Fatalf("err %v, want %v", err, tc.want)
			}
		})
	}
	if _, err := ConstructEvent(payload, edgeSig, edgeTs, secret, clock); err != nil {
		t.Fatalf("exactly at tolerance should pass: %v", err)
	}
}

func TestInvalidJSONAfterValidSignature(t *testing.T) {
	now := time.Now()
	body := []byte("not json")
	sig, ts := GenerateTestHeaders(body, now, secret)
	_, err := ConstructEvent(body, sig, ts, secret)
	if !errors.Is(err, ErrInvalidPayload) {
		t.Fatal(err)
	}
}

func TestRotationMultipleV1(t *testing.T) {
	now := time.Now()
	ts := strconv.FormatInt(now.Unix(), 10)
	newSig := GenerateSignature(payload, "whsec_new", now)
	oldSig := GenerateSignature(payload, "whsec_old", now)
	header := "v1=" + newSig + " ,  v1=" + oldSig + ",v0=ignored"
	for _, s := range []string{"whsec_new", "whsec_old"} {
		if _, err := ConstructEvent(payload, header, ts, s); err != nil {
			t.Fatalf("secret %s: %v", s, err)
		}
	}
	if _, err := ConstructEvent(payload, header, ts, "whsec_third"); !errors.Is(err, ErrSignatureMismatch) {
		t.Fatal(err)
	}
	sigHeader, _ := GenerateTestHeaders(payload, now, "a", "b")
	if got := ParseSignatureHeader(sigHeader); len(got) != 2 {
		t.Fatalf("%v", got)
	}
}

func TestCustomTolerance(t *testing.T) {
	now := time.Now()
	sig, ts := GenerateTestHeaders(payload, now.Add(-10*time.Minute), secret)
	if _, err := ConstructEvent(payload, sig, ts, secret); !errors.Is(err, ErrTimestampOutside) {
		t.Fatal(err)
	}
	if _, err := ConstructEventWithTolerance(payload, sig, ts, secret, 15*time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestCustomerMessage(t *testing.T) {
	body := []byte(`{"id":"msg_1","object":"customer_message","kind":"payment_link","channel":"sms","to":"+919800000000","text":"Pay 250.00 to Acme: https://pay.example/l/1","template":"payment_link","variables":{"merchant":"Acme","amount":"250.00","url":"https://pay.example/l/1"},"object_type":"payment_link","object_id":"plink_1","livemode":false,"created_at":"2026-12-01T07:00:00Z"}`)
	now := time.Unix(1764572400, 0)
	clock := WithClock(func() time.Time { return now })
	sig, ts := GenerateTestHeaders(body, now, secret)
	m, err := ConstructCustomerMessage(body, sig, ts, secret, clock)
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "msg_1" || m.Kind != "payment_link" || m.Channel != "sms" || m.To != "+919800000000" || m.Variables["amount"] != "250.00" || m.CreatedAt.IsZero() {
		t.Fatalf("%+v", m)
	}
	if _, err := ConstructCustomerMessage(body, sig, ts, "whsec_other", clock); !errors.Is(err, ErrSignatureMismatch) {
		t.Fatalf("wrong secret: %v", err)
	}
	wrong := "v1=" + GenerateSignature([]byte("{}"), secret, now)
	if _, err := ConstructCustomerMessage(body, wrong, ts, secret, clock); !errors.Is(err, ErrSignatureMismatch) {
		t.Fatalf("wrong signature: %v", err)
	}
}
