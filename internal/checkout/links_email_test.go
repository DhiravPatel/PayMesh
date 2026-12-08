package checkout

import (
	"context"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
)

type discard struct{}

func (discard) Send(context.Context, string, string, []byte) error { return nil }

// 04 §4.7: a live link is e-mailed to customer_notify.email; test links never are, and one
// tenant cannot send more than maxLinkEmailsPerHour.
func TestPaymentLinkCustomerEmail(t *testing.T) {
	h := newHarness(t)
	live := db.Scope{TenantID: h.s.TenantID, Environment: "live"}
	actor := &audit.Event{TenantID: live.TenantID, Environment: "live", ActorType: audit.ActorSystem, ActorID: "test"}
	create := func(sc db.Scope, n *NotifyInput) error {
		_, err := h.svc.CreateLink(h.ctx, sc, CreateLinkParams{Amount: 25000, Currency: "INR", CustomerNotify: n}, actor)
		return err
	}
	queued := func() (n int) {
		t.Helper()
		if err := h.d.System(h.ctx, func(tx db.Tx) error {
			return tx.QueryRow(h.ctx, `SELECT count(*) FROM jobs WHERE kind = $1`, notify.JobKind).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ravi := &NotifyInput{Email: "ravi@example.com"}
	if err := create(live, ravi); err != nil || queued() != 0 {
		t.Fatalf("without e-mail: %v, %d queued", err, queued())
	}
	h.svc.mail = &notify.Mailer{From: "PayMesh <no-reply@paymesh.test>", Transport: discard{}, Sealer: h.v, BaseURL: testBase}
	for _, c := range []struct {
		sc   db.Scope
		n    *NotifyInput
		want int
	}{{h.s, ravi, 0}, {live, &NotifyInput{Phone: "+919876543210"}, 0}, {live, ravi, 1}} {
		if err := create(c.sc, c.n); err != nil || queued() != c.want {
			t.Fatalf("%s %+v: %v, %d queued, want %d", c.sc.Environment, c.n, err, queued(), c.want)
		}
	}
	var notified int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO payment_links (id, tenant_id, environment, token, status, amount, currency, emailed_at)
			SELECT 'plink_bulk_' || i, $1, 'live', 'bulk-token-' || i, 'active', 100, 'INR', now() FROM generate_series(1, $2::int) i`,
			live.TenantID, maxLinkEmailsPerHour); err != nil {
			return err
		}
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM audit_events WHERE action = 'payment_link.create' AND details->>'customer_notified' = 'true'`).Scan(&notified)
	}); err != nil {
		t.Fatal(err)
	}
	if notified != 1 {
		t.Fatalf("%d links audited as e-mailed, want 1", notified)
	}
	if err := create(live, ravi); !isCode(err, "rate_limited") || queued() != 1 {
		t.Fatalf("over the limit: %v, %d queued", err, queued())
	}
	if err := create(live, nil); err != nil {
		t.Fatalf("a link without an address is not limited: %v", err)
	}
}

func TestSendPaymentLink(t *testing.T) {
	h := newHarness(t)
	live := db.Scope{TenantID: h.s.TenantID, Environment: "live"}
	create := func(sc db.Scope, n *NotifyInput) string {
		t.Helper()
		o, err := h.svc.CreateLink(h.ctx, sc, CreateLinkParams{Amount: 25000, Currency: "INR", CustomerNotify: n}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	send := func(sc db.Scope, id, want string) {
		t.Helper()
		o, err := h.svc.SendLink(h.ctx, sc, id, nil)
		if want != "" && !isCode(err, want) || want == "" && (err != nil || o.EmailedAt == nil) {
			t.Fatalf("send: %+v %v, want %q", o, err, want)
		}
	}
	old := create(live, &NotifyInput{Email: "ravi@example.com"}) // created before e-mail was configured
	send(live, old, "invalid_request")
	h.svc.mail = &notify.Mailer{From: "PayMesh <no-reply@paymesh.test>", Transport: discard{}, Sealer: h.v, BaseURL: testBase}
	send(live, old, "")
	send(live, old, "rate_limited")
	send(live, create(live, &NotifyInput{Email: "ravi@example.com"}), "rate_limited") // sent when created
	send(live, create(live, nil), "invalid_request")
	send(h.s, create(h.s, &NotifyInput{Email: "ravi@example.com"}), "invalid_request")
	closed := create(live, nil)
	if _, err := h.svc.DeactivateLink(h.ctx, live, closed, nil); err != nil {
		t.Fatal(err)
	}
	send(live, closed, "state_transition_invalid")
	svg, err := qrSVG(testBase + "/pay/abc")
	if err != nil || !strings.HasPrefix(svg, "<svg xmlns=") {
		t.Fatalf("%v %s", err, svg)
	}
}
