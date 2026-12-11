package payments

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
)

// savedProvider records what the core hands to an adapter about saved methods.
type savedProvider struct {
	*all.Sandbox
	mu      sync.Mutex
	created []sdk.CreatePaymentRequest
	removed []sdk.SavedMethodRef
	fail    error
}

func (p *savedProvider) CreatePayment(ctx context.Context, c sdk.Connection, r sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	p.mu.Lock()
	p.created = append(p.created, r)
	p.mu.Unlock()
	return p.Sandbox.CreatePayment(ctx, c, r)
}

func (p *savedProvider) RemoveMethod(_ context.Context, _ sdk.Connection, ref sdk.SavedMethodRef) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return p.fail
	}
	p.removed = append(p.removed, ref)
	return nil
}

func (p *savedProvider) last() sdk.CreatePaymentRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.created[len(p.created)-1]
}

func tokenMethod(id string) *sdk.PaymentMethod {
	return &sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{Flow: "token", Token: id}}
}

func (h *harness) useSavedProvider() *savedProvider {
	h.t.Helper()
	p := &savedProvider{Sandbox: h.sbx}
	h.useProvider(p)
	return p
}

func (h *harness) saveCard(customer string) customers.Token {
	h.t.Helper()
	before := len(h.savedMethods(customer))
	o := h.create(5000, card(), func(p *CreateParams) {
		p.Customer, p.SetupFutureUsage, p.Scenario = &CustomerParams{ID: customer}, "off_session", "instant_success"
	})
	wantStatus(h.t, o, "succeeded")
	toks := h.savedMethods(customer)
	if len(toks) != before+1 {
		h.t.Fatalf("%d saved methods, want %d", len(toks), before+1)
	}
	return toks[0]
}

// A saved method keeps the provider's customer record: later saves and charges name it.
func TestSavedMethodProviderCustomer(t *testing.T) {
	h := newHarness(t)
	p := h.useSavedProvider()
	h.addConn(0, nil)
	cus := h.fovCustomer()
	addr := &Address{Line1: "1 MG Road", City: "Pune", Country: "IN"}
	h.create(5000, card(), func(c *CreateParams) { c.Billing, c.Scenario = addr, "instant_success" })
	if r := p.last(); r.BillingAddress == nil || *r.BillingAddress != sdk.Address(*addr) || r.ShippingAddress != nil || r.ProviderCustomerID != "" {
		t.Fatalf("addresses %+v %+v, provider customer %q", r.BillingAddress, r.ShippingAddress, r.ProviderCustomerID)
	}

	h.saveCard(cus)
	if r := p.last(); r.ProviderCustomerID != "" || r.Customer == nil || r.Customer.ID != cus {
		t.Fatalf("first save: %q %+v", r.ProviderCustomerID, r.Customer)
	}
	tok := h.saveCard(cus)
	record := p.last().ProviderCustomerID
	if record == "" {
		t.Fatal("the second save does not name the provider's customer record")
	}
	paid := h.create(700, tokenMethod(tok.ID), func(c *CreateParams) { c.Customer = &CustomerParams{ID: cus} })
	wantStatus(t, paid, "succeeded")
	if r := p.last(); r.SavedMethodToken == "" || r.ProviderCustomerID != record || r.OffSession {
		t.Fatalf("on-session charge: token %v customer %q off-session %v", r.SavedMethodToken != "", r.ProviderCustomerID, r.OffSession)
	}
	off := func(sc string) func(*CreateParams) {
		return func(c *CreateParams) { c.Customer, c.OffSession, c.Scenario = &CustomerParams{ID: cus}, true, sc }
	}
	wantStatus(t, h.create(700, tokenMethod(tok.ID), off("")), "succeeded")
	if !p.last().OffSession {
		t.Fatal("off_session did not reach the adapter")
	}
	// Nobody is there to answer a 3DS challenge.
	o := h.create(700, tokenMethod(tok.ID), off("16"))
	wantStatus(t, o, "failed")
	if o.FailureCode != string(sdk.FailAuthenticationRequired) {
		t.Fatalf("failure %q", o.FailureCode)
	}
}

func TestSavedMethodValidation(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	cus := h.fovCustomer()
	tok := h.saveCard(cus)
	save := func(p *CreateParams) { p.Customer, p.SetupFutureUsage = &CustomerParams{ID: cus}, "on_session" }
	for name, p := range map[string]CreateParams{
		"setup_future_usage": h.createParams(500, upi("intent", ""), save),
		"already saved":      h.createParams(500, tokenMethod(tok.ID), save),
		"off_session":        h.createParams(500, card(), func(p *CreateParams) { p.OffSession = true }),
	} {
		_, err := h.e.Create(h.ctx, h.s, p)
		if ae, ok := apierr.As(err); !ok || (ae.Param != "setup_future_usage" && ae.Param != "off_session") {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Confirming with another method drops the saved one; another customer's method is refused.
	o := h.create(500, tokenMethod(tok.ID), func(p *CreateParams) { p.Customer, p.Confirm = &CustomerParams{ID: cus}, false })
	if _, err := h.e.Confirm(h.ctx, h.s, o.ID, ConfirmParams{Method: card(), ReturnURL: "https://shop.example/r"}); err != nil {
		t.Fatal(err)
	}
	if n := h.num(`SELECT count(*) FROM payments WHERE id=$1 AND token_id IS NOT NULL`, o.ID); n != 0 {
		t.Fatal("the payment still uses the saved method")
	}
	o = h.create(500, card(), func(p *CreateParams) { p.Customer, p.Confirm = &CustomerParams{ID: h.fovCustomer()}, false })
	if _, err := h.e.Confirm(h.ctx, h.s, o.ID, ConfirmParams{Method: tokenMethod(tok.ID)}); err == nil {
		t.Fatal("confirmed with another customer's saved method")
	}
}

// Detaching removes the method at the provider; erasing the customer also removes the
// provider's customer record, including the record of a method detached earlier.
func TestSavedMethodRemoval(t *testing.T) {
	h := newHarness(t)
	p := h.useSavedProvider()
	h.addConn(0, nil)
	cus := h.fovCustomer()
	a := h.saveCard(cus)
	h.saveCard(cus)
	left := func() int {
		return h.num(`SELECT count(*) FROM payment_method_tokens WHERE customer_id=$1 AND (provider_token_enc IS NOT NULL OR provider_customer_id IS NOT NULL)`, cus)
	}
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error { return h.e.Customers.DetachToken(h.ctx, tx, h.s, cus, a.ID) }); err != nil {
		t.Fatal(err)
	}
	h.drainJobs()
	if len(p.removed) != 1 || p.removed[0].Token == "" || p.removed[0].ProviderCustomerID == "" || p.removed[0].EraseCustomer {
		t.Fatalf("after detach: %+v", p.removed)
	}
	if n := h.num(`SELECT count(*) FROM payment_method_tokens WHERE id=$1 AND provider_token_enc IS NULL AND provider_removed_at IS NOT NULL`, a.ID); n != 1 {
		t.Fatal("the detached method keeps its provider token")
	}

	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error { _, _, err := h.e.Customers.Erase(h.ctx, tx, h.s, cus); return err }); err != nil {
		t.Fatal(err)
	}
	h.drainJobs()
	if len(p.removed) != 3 || !p.removed[1].EraseCustomer || !p.removed[2].EraseCustomer {
		t.Fatalf("after erasure: %+v", p.removed)
	}
	if n := left(); n != 0 {
		t.Fatalf("%d methods keep provider data after erasure", n)
	}
	// One event when each method was saved and one when it could no longer be used: detached by the
	// merchant, or with the customer's erasure (the method detached before erasure gets no second).
	if ev := strings.Join(h.events(a.ID), ","); ev != "payment_method.attached,payment_method.detached" {
		t.Fatalf("events of the detached method: %s", ev)
	}
	if n := h.num(`SELECT count(*) FROM outbox_events WHERE type = 'payment_method.detached' AND object_id IN
		(SELECT id FROM payment_method_tokens WHERE customer_id = $1)`, cus); n != 2 {
		t.Fatalf("%d detached events for the customer's two methods", n)
	}

	// A provider that keeps refusing: the error is retried, and the last attempt still deletes
	// the stored token.
	cus = h.fovCustomer()
	c := h.saveCard(cus)
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error { return h.e.Customers.DetachToken(h.ctx, tx, h.s, cus, c.ID) }); err != nil {
		t.Fatal(err)
	}
	p.fail = &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachYes, Err: errors.New("key revoked")}
	has := func() int {
		return h.num(`SELECT count(*) FROM payment_method_tokens WHERE id=$1 AND provider_token_enc IS NOT NULL`, c.ID)
	}
	if err := h.e.removeMethod(h.ctx, h.s, c.ID, false); err == nil || has() != 1 {
		t.Fatalf("a failed removal: err %v, token kept %d", err, has())
	}
	if err := h.e.removeMethod(h.ctx, h.s, c.ID, true); err == nil || has() != 0 {
		t.Fatalf("the last failed removal: err %v, token kept %d", err, has())
	}
	if n := h.num(`SELECT count(*) FROM payment_method_tokens WHERE id=$1 AND provider_removed_at IS NULL`, c.ID); n != 1 {
		t.Fatal("an unconfirmed removal is recorded as confirmed")
	}
}

// The provider saves a method for a customer that was erased meanwhile: it is removed again.
func TestSavedMethodOfErasedCustomer(t *testing.T) {
	h := newHarness(t)
	p := h.useSavedProvider()
	h.addConn(0, nil)
	cus := h.fovCustomer()
	o := h.create(5000, card(), func(p *CreateParams) { p.Customer, p.SetupFutureUsage = &CustomerParams{ID: cus}, "off_session" })
	h.sql(`UPDATE customers SET anonymised_at = now() WHERE id = $1`, cus)
	if _, err := h.sbx.SimAct(h.ctx, h.sbxObject(o.ID), "approve"); err != nil {
		t.Fatal(err)
	}
	h.inquireAll(o.ID)
	h.advance(5 * time.Second)
	h.inquireAll(o.ID)
	h.drainJobs()
	if len(p.removed) != 1 || p.removed[0].Token == "" || !p.removed[0].EraseCustomer {
		t.Fatalf("removed %+v", p.removed)
	}
}
