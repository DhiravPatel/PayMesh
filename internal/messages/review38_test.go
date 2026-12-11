package messages

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"unicode"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
)

func (h *harness) count(q string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.d.System(h.t.Context(), func(tx db.Tx) error { return tx.QueryRow(h.t.Context(), q, args...).Scan(&n) }); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *harness) endpoint(url, channel, kinds string) string {
	h.t.Helper()
	code, ep := h.call(auth.RoleOwner, "POST", "/v1/admin/message_endpoints", `{"url":"`+url+`","channel":"`+channel+`","kinds":[`+kinds+`]}`)
	if code != 201 {
		h.t.Fatalf("create endpoint: %d %v", code, ep)
	}
	return ep["id"].(string)
}

// Defect (review 38): POST /message_endpoints/{id}/test both enqueued a messages.send job and
// delivered the message itself. A worker that picked the job up while the request's own POST was
// in flight read the message as still queued and posted it a second time: the number got the test
// twice. Here the worker runs exactly then, from inside the endpoint's handler.
func TestReview38TestMessageSentOnce(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	got := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		got++
		first := got == 1
		mu.Unlock()
		if first {
			h.run(1) // the worker takes the queued job while this request is open
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	id := h.endpoint(srv.URL+"/sms", "sms", `"receipt"`)
	if code, out := h.call(auth.RoleOwner, "POST", "/v1/admin/message_endpoints/"+id+"/test", `{"to":"+919800000004"}`); code != 200 || out["delivered"] != true {
		t.Fatalf("test: %d %v", code, out)
	}
	h.run(1)
	mu.Lock()
	defer mu.Unlock()
	if got != 1 {
		t.Fatalf("the test message reached the endpoint %d times", got)
	}
}

// Defect (review 38): the test of a paused endpoint stored the message (with the phone number) and
// its delivery job before answering 409, so a refused test still counted towards the 20 an hour and
// left a queued record behind.
func TestReview38PausedEndpointTestLeavesNothing(t *testing.T) {
	h := newHarness(t)
	id := h.endpoint(h.url, "sms", `"receipt"`)
	if code, _ := h.call(auth.RoleOwner, "PATCH", "/v1/admin/message_endpoints/"+id, `{"status":"paused"}`); code != 200 {
		t.Fatalf("pause: %d", code)
	}
	if code, out := h.call(auth.RoleOwner, "POST", "/v1/admin/message_endpoints/"+id+"/test", `{"to":"+919800000004"}`); code != 409 {
		t.Fatalf("test of a paused endpoint: %d %v", code, out)
	}
	if n := h.count(`SELECT count(*) FROM customer_messages`); n != 0 {
		t.Fatalf("%d messages stored for a refused test", n)
	}
	if n := h.count(`SELECT count(*) FROM jobs WHERE kind = $1`, JobSend); n != 0 {
		t.Fatalf("%d jobs queued for a refused test", n)
	}
	if len(h.relay.got) != 0 {
		t.Fatal("a paused endpoint received a test")
	}
}

// Defect (review 38): deleting an endpoint left its queued messages, phone number and text
// included, in customer_messages until their next retry, which may be hours away.
func TestReview38DeletedEndpointDropsQueuedContent(t *testing.T) {
	h := newHarness(t)
	id := h.endpoint(h.url, "sms", `"receipt"`)
	h.relay.status = 503
	h.send(Message{Kind: KindReceipt, To: "+919800000002", ObjectType: "payment", ObjectID: "pay_a", Text: "Receipt"})
	h.run(1)
	if code, _ := h.call(auth.RoleOwner, "DELETE", "/v1/admin/message_endpoints/"+id, ""); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if n := h.count(`SELECT count(*) FROM customer_messages WHERE payload_enc IS NOT NULL OR status = 'queued'`); n != 0 {
		t.Fatalf("%d messages of the deleted endpoint keep their content", n)
	}
}

// Defect (review 38): merchant strings went into WhatsApp template variables with newlines, tabs
// and other control characters (a payment link description may hold several lines). WhatsApp
// refuses template parameters with new-line or tab characters, so the message failed at the
// merchant's provider; control characters in SMS text are not in the GSM alphabet either.
func TestReview38ControlCharacters(t *testing.T) {
	h := newHarness(t)
	h.endpoint(h.url, "whatsapp", `"payment_link"`)
	h.send(Message{Kind: KindPaymentLink, To: "+919800000001", ObjectType: "payment_link", ObjectID: "plink_x",
		Text:      "Shop asks you to pay for Rent\r\nDecember\x1b[2J\u202e. Pay: https://pay.example/pay/x",
		Variables: map[string]string{"description": "Rent\nDecember\t\t2026\x00", "url": "https://pay.example/pay/x"}})
	h.run(1)
	if len(h.relay.got) != 1 {
		t.Fatalf("relay received %d", len(h.relay.got))
	}
	var p Payload
	if err := json.Unmarshal(h.relay.got[0], &p); err != nil {
		t.Fatal(err)
	}
	bad := func(s string, keepNewline bool) bool {
		for _, r := range s {
			if r == '\n' && keepNewline {
				continue
			}
			if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
				return true
			}
		}
		return false
	}
	if bad(p.Text, true) || bad(p.Variables["description"], false) || p.Variables["description"] != "Rent December 2026" {
		t.Fatalf("text %q, description %q", p.Text, p.Variables["description"])
	}
}
