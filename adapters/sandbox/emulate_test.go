package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/adyen"
	"github.com/paymesh/paymesh/adapters/cashfree"
	"github.com/paymesh/paymesh/adapters/payu"
	"github.com/paymesh/paymesh/adapters/razorpay"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
	"github.com/paymesh/paymesh/adapters/stripe"
)

// Tests of provider family emulation (12 §12.2.3: "emulate: razorpay-like # status vocabulary
// and webhook shape only, not branding").

// emuCase is one simulated object state a webhook or inquiry can report.
type emuCase struct {
	kind, state string
	reversed    bool // refund reversed after success
	origin      bool // refund made by the provider (provider_auto)
}

func (c emuCase) String() string {
	s := c.kind + ":" + c.state
	if c.reversed {
		s += "(reversed)"
	}
	if c.origin {
		s += "(provider_auto)"
	}
	return s
}

func emuCases() []emuCase {
	var out []emuCase
	for _, s := range paymentStates {
		out = append(out, emuCase{kind: "payment", state: s})
	}
	for _, s := range refundStates {
		out = append(out, emuCase{kind: "refund", state: s})
	}
	out = append(out, emuCase{kind: "refund", state: "failed", reversed: true},
		emuCase{kind: "refund", state: "processing", origin: true})
	for _, s := range disputeStates {
		out = append(out, emuCase{kind: "dispute", state: s})
	}
	for _, s := range []string{"requires_customer_action", "active", "revoked", "failed"} {
		out = append(out, emuCase{kind: "mandate", state: s})
	}
	return out
}

// emuObjects builds the object (and its parent payment) for a case. full sets every optional
// field, whatever the state, to prove the shapes carry everything; otherwise the object looks
// like one the sandbox produces in that state.
func emuObjects(c emuCase, full bool) (o, parent *object) {
	cb := t0.Add(7 * 24 * time.Hour)
	due := t0.Add(7*24*time.Hour + 1500*time.Millisecond)
	pay := &object{ID: "sbx_pay_0a1b2c", TenantID: "ten_1", Environment: "test", ConnectionID: "conn_1", Kind: "payment",
		Reference: "att_01JEMULATE0000000000000000", Amount: 250000, Currency: "INR", State: c.state, Scenario: "00"}
	pay.Data = objData{AttemptID: pay.Reference, Method: "upi", Seq: 3}
	switch c.state {
	case "authorized":
		pay.Data.Authorized, pay.Data.CaptureBefore = pay.Amount, &cb
	case "succeeded":
		pay.Data.Captured, pay.Data.Fee, pay.Data.Tax, pay.Data.UTR, pay.Data.VPAMasked =
			pay.Amount, 5000, 900, "SBX000000004242", "s*****@okbank"
	case "failed":
		pay.Data.FailureCode, pay.Data.FailureMessage = "upi_customer_declined", "The customer declined the UPI request."
	case "cancelled":
		pay.Data.FailureCode, pay.Data.FailureMessage = "cancelled", "The payment was cancelled."
	case "expired":
		pay.Data.FailureCode, pay.Data.FailureMessage = "expired", "The payment expired."
	}
	if full {
		pay.Data.Authorized, pay.Data.Captured, pay.Data.CaptureBefore = pay.Amount, 200000, &cb
		pay.Data.Fee, pay.Data.Tax, pay.Data.UTR, pay.Data.RRN, pay.Data.VPAMasked = 4000, 720, "SBX000000004242", "SBX000000004", "s*****@okbank"
		pay.Data.Duplicates = []string{"sbx_pay_dup1", "sbx_pay_dup2"}
		pay.Data.FailureCode, pay.Data.FailureMessage = "card_declined", "The card was declined."
	}
	if c.kind == "payment" {
		return pay, nil
	}
	parent = pay
	parent.State = "succeeded"
	o = &object{TenantID: "ten_1", Environment: "test", ConnectionID: "conn_1", Kind: c.kind, ParentID: pay.ID, Currency: "INR",
		State: c.state, Scenario: "00"}
	o.Data.Seq = 2
	switch c.kind {
	case "refund":
		o.ID, o.Reference, o.Amount = "sbx_rfd_9f8e7d", "rfd_01JEMULATEREFUND000000000", 100000
		o.Data.Speed = "normal"
		if c.origin {
			o.Scenario = "provider_auto"
		}
		switch c.state {
		case "succeeded":
			o.Data.ARN = "SBXARN0000001234"
		case "failed":
			o.Data.FailureCode, o.Data.FailureMessage = "processing_error", "The refund was rejected by the bank."
			o.Data.Reversed = c.reversed
		}
		if full {
			o.Data.ARN, o.Data.UTR, o.Data.Speed = "SBXARN0000001234", "SBX000000009999", "instant"
			o.Data.FailureCode, o.Data.FailureMessage = "processing_error", "The refund was rejected by the bank."
		}
	case "dispute":
		o.ID, o.Reference, o.Amount = "sbx_dsp_5a5a5a", "dsp_0123456789", 250000
		o.Data.Reason, o.Data.EvidenceDue = "fraudulent", &due
		if c.state == "needs_response" {
			o.Data.Seq = 1
		}
	case "mandate":
		o.ID, o.Reference, o.Amount, o.ParentID = "sbx_mdt_1234ab", "mdt_ref_1", 1500000, ""
		parent = nil
		if c.state == "failed" || full {
			o.Data.FailureCode, o.Data.FailureMessage = "upi_customer_declined", "The customer declined the mandate."
		}
	}
	return o, parent
}

var emuAt = t0.Add(1234567 * time.Microsecond) // sandbox time with sub-second precision

func render(t *testing.T, f *family, c emuCase, full bool) []byte {
	t.Helper()
	o, parent := emuObjects(c, full)
	b, err := renderEvent("sbxevt_emulated1", o, parent, f, c.state, 7, emuAt, t0)
	if err != nil {
		t.Fatalf("%s %s: render: %v", f.name, c, err)
	}
	return b
}

// TestEmulateVocabularyRoundTrip: for every family, every sandbox state of every object kind
// maps to a raw token of the family and back to the same normalized state; stand-ins (states the
// provider never reports) keep the sandbox's name; no token names two states.
func TestEmulateVocabularyRoundTrip(t *testing.T) {
	if got := Families(); !slices.Equal(got, []string{FamilyRazorpay, FamilyCashfree, FamilyStripe, FamilyAdyen, FamilyPayU}) {
		t.Fatalf("families %v", got)
	}
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			for _, kind := range []string{"payment", "refund", "dispute"} {
				if !f.emulates(kind) {
					if kind != "dispute" {
						t.Fatalf("%s must be emulated", kind)
					}
					for _, s := range disputeStates {
						if f.raw(kind, s, false) != s || f.normalize(kind, s) != s {
							t.Errorf("dispute %s: a kind the family does not emulate keeps the sandbox vocabulary", s)
						}
					}
					continue
				}
				tbl := f.table(kind)
				states := map[string][]string{"payment": paymentStates, "refund": refundStates, "dispute": disputeStates}[kind]
				seen := map[string]string{}
				for _, s := range states {
					tok := f.raw(kind, s, false)
					if tok == "" {
						t.Fatalf("%s %s: empty token", kind, s)
					}
					if prev, dup := seen[tok]; dup {
						t.Errorf("%s: token %q names %s and %s", kind, tok, prev, s)
					}
					seen[tok] = s
					if back := f.normalize(kind, tok); back != s {
						t.Errorf("%s %s -> %q -> %s", kind, s, tok, back)
					}
					if tbl.standIn[s] != (tok == s && !authenticSame[f.name+":"+kind+":"+s]) {
						t.Errorf("%s %s: stand-in marking wrong (token %q)", kind, s, tok)
					}
				}
				for tok, s := range tbl.parse {
					if f.normalize(kind, tok) != s {
						t.Errorf("%s alias %q", kind, tok)
					}
				}
				if f.normalize(kind, "teleported") != "unknown" {
					t.Errorf("%s: an unknown token must normalize to unknown", kind)
				}
			}
			if r := f.raw("refund", "failed", true); f.normalize("refund", r) != "failed" {
				t.Errorf("reversed refund token %q does not map back to failed", r)
			}
			for _, s := range []string{"active", "revoked"} {
				if f.raw("mandate", s, false) != s {
					t.Errorf("mandates keep the sandbox vocabulary")
				}
			}
		})
	}
	var nilFamily *family // no emulation: the sandbox's own names
	if nilFamily.raw("payment", "succeeded", false) != "succeeded" || nilFamily.normalize("refund", "failed") != "failed" {
		t.Fatal("no family must report sandbox states unchanged")
	}
}

// authenticSame lists provider tokens that happen to equal the sandbox's state name (they are
// the provider's own words, not stand-ins).
var authenticSame = map[string]bool{
	"razorpay-like:payment:authorized": true, "razorpay-like:payment:failed": true, "razorpay-like:refund:failed": true,
	"stripe-like:payment:requires_action": true, "stripe-like:payment:processing": true, "stripe-like:payment:succeeded": true,
	"stripe-like:payment:expired": true, "stripe-like:refund:succeeded": true, "stripe-like:refund:failed": true,
	"stripe-like:dispute:needs_response": true, "stripe-like:dispute:under_review": true, "stripe-like:dispute:won": true,
	"stripe-like:dispute:lost": true, "payu-like:refund:failed": true,
}

// inTreeTokens are the in-tree adapters' mappings of the tokens the families use, copied from
// their tables (adapters/<family>/mapping.go; adyen's event tokens from webhooks.go parseItem;
// payu's composite form from resolveOutcome). The families must agree with them: they are the
// reference for the reverse mapping.
var inTreeTokens = map[string]map[string]string{
	"razorpay-like:payment": {"created": "requires_action", "authorized": "authorized", "captured": "succeeded",
		"refunded": "succeeded", "failed": "failed", "attempted": "processing" /* orderStatusMap */, "paid": "succeeded"},
	"razorpay-like:refund": {"pending": "processing", "processed": "succeeded", "failed": "failed"},
	"cashfree-like:payment": {"SUCCESS": "succeeded", "NOT_ATTEMPTED": "requires_action", "FAILED": "failed",
		"USER_DROPPED": "failed", "VOID": "cancelled", "CANCELLED": "failed", "PENDING": "processing",
		/* orderStatusMap */ "ACTIVE": "requires_action", "PAID": "succeeded", "EXPIRED": "expired", "TERMINATED": "cancelled",
		"TERMINATION_REQUESTED": "processing"},
	"cashfree-like:refund": {"SUCCESS": "succeeded", "PENDING": "processing", "PENDING_APPROVAL": "processing",
		"ONHOLD": "processing", "CANCELLED": "failed", "REJECTED": "failed", "FAILED": "failed"},
	"stripe-like:payment": {"requires_confirmation": "requires_action", "requires_action": "requires_action",
		"processing": "processing", "requires_capture": "authorized", "canceled": "cancelled", "succeeded": "succeeded",
		// requires_payment_method is requires_action unless last_payment_error is set; the
		// sandbox only reports it for failed attempts, always with last_payment_error.
		"requires_payment_method": "failed",
		"expired":                 "expired" /* checkoutSessionStatuses */},
	"stripe-like:refund": {"pending": "processing", "requires_action": "processing", "succeeded": "succeeded",
		"failed": "failed", "canceled": "failed"},
	"stripe-like:dispute": {"warning_needs_response": "warning_needs_response", "warning_under_review": "under_review",
		"warning_closed": "warning_closed", "needs_response": "needs_response", "under_review": "under_review",
		"won": "won", "lost": "lost", "prevented": "lost"},
	"adyen-like:payment": {"Authorised": "authorized", "Refused": "failed", "Pending": "processing", "Received": "processing",
		"RedirectShopper": "requires_action", "IdentifyShopper": "requires_action", "ChallengeShopper": "requires_action",
		"PresentToShopper": "requires_action", "Error": "failed", "Cancelled": "cancelled", "PartiallyAuthorised": "authorized",
		"AuthenticationFinished": "processing", "AuthenticationNotRequired": "processing",
		// parseItem (AUTHORISATION:true read as a manual-capture authorization)
		"AUTHORISATION:true": "authorized", "AUTHORISATION:false": "failed", "CAPTURE:true": "succeeded",
		"CANCELLATION:true": "cancelled", "OFFER_CLOSED:true": "expired", "EXPIRE:true": "expired", "PENDING:true": "processing"},
	"adyen-like:refund": {"received": "processing", "REFUND:true": "succeeded", "REFUND:false": "failed",
		"REFUND_FAILED:true": "failed", "REFUNDED_REVERSED:true": "failed"},
	"adyen-like:dispute": {"NOTIFICATION_OF_CHARGEBACK": "needs_response", "CHARGEBACK": "needs_response",
		"CHARGEBACK_REVERSED": "under_review", "SECOND_CHARGEBACK": "lost", "PREARBITRATION_WON": "won", "PREARBITRATION_LOST": "lost",
		"REQUEST_FOR_INFORMATION": "warning_needs_response", "NOTIFICATION_OF_FRAUD": "warning_closed",
		"INFORMATION_SUPPLIED": "under_review", "DISPUTE_DEFENSE_PERIOD_ENDED": "lost"},
	"payu-like:payment": {"success/captured": "succeeded", "pending/initiated": "requires_action",
		"pending/pending": "processing", "pending/in progress": "processing", "failure/failed": "failed",
		"failure/userCancelled": "failed", "failure/bounced": "failed", "failure/dropped": "failed",
		"success": "succeeded", "failure": "failed", "pending": "processing"},
	"payu-like:refund": {"success": "succeeded", "failure": "failed", "failed": "failed", "queued": "processing",
		"pending": "processing", "in progress": "processing", "requested": "processing", "processing": "processing",
		"od_hit": "processing"},
}

// TestEmulateVocabularyMatchesInTreeAdapters: every provider token a family emits or accepts
// (stand-ins aside) is mapped by the in-tree adapter to the same normalized state.
func TestEmulateVocabularyMatchesInTreeAdapters(t *testing.T) {
	for _, f := range families {
		for _, kind := range []string{"payment", "refund", "dispute"} {
			if !f.emulates(kind) {
				continue
			}
			ref, ok := inTreeTokens[f.name+":"+kind]
			if !ok {
				t.Fatalf("%s %s: no in-tree reference", f.name, kind)
			}
			tbl := f.table(kind)
			for tok, s := range tbl.parse {
				if tbl.standIn[tok] && tbl.emit[tok] == tok && !authenticSame[f.name+":"+kind+":"+tok] {
					continue // the sandbox's own name: the provider has no such status
				}
				if want, ok := ref[tok]; !ok || want != s {
					t.Errorf("%s %s: token %q -> %s, the in-tree adapter maps it to %q", f.name, kind, tok, s, want)
				}
			}
		}
	}
}

// TestEmulatedWebhookRoundTrip: emit -> verify -> parse of every family's shape gives the same
// observation as the sandbox's own shape (same dedupe key, state, ids, amounts, failure,
// sequence, timestamps...), apart from the raw status and the event type, which are the
// family's. Bodies of every shape parse whatever the connection's profile (webhooks queued
// before a profile change).
func TestEmulatedWebhookRoundTrip(t *testing.T) {
	a := New(Config{})
	ctx := context.Background()
	for _, f := range families {
		emuConn, _ := conn(sdk.EnvTest, map[string]string{"sandbox_profile": `{"emulate":"` + f.name + `"}`})
		plainConn, _ := conn(sdk.EnvTest, nil)
		t.Run(f.name, func(t *testing.T) {
			for _, full := range []bool{false, true} {
				for _, c := range emuCases() {
					plainBody, emuBody := render(t, nil, c, full), render(t, f, c, full)
					if !f.emulates(c.kind) {
						if string(plainBody) != string(emuBody) {
							t.Errorf("%s: kinds the family does not emulate keep the sandbox shape", c)
						}
						continue
					}
					if shapeOf(emuBody) != f || shapeOf(plainBody) != nil {
						t.Fatalf("%s: shape detection: %s", c, emuBody)
					}
					var pv, ev sdk.VerifiedWebhook
					var err error
					// The plain body under the emulating connection: a webhook queued before emulate was set.
					if pv, err = a.VerifyWebhook(ctx, emuConn, signed(plainBody, t0, secret)); err != nil {
						t.Fatalf("%s: verify plain: %v", c, err)
					}
					if ev, err = a.VerifyWebhook(ctx, plainConn, signed(emuBody, t0, secret)); err != nil {
						t.Fatalf("%s: verify %s: %v\n%s", c, f.name, err, emuBody)
					}
					if ev.DedupeKey != "sbxevt_emulated1" || ev.DedupeKey != pv.DedupeKey || ev.ProviderEventID != pv.ProviderEventID {
						t.Fatalf("%s: dedupe key %q vs %q", c, ev.DedupeKey, pv.DedupeKey)
					}
					po, err := a.ParseWebhook(ctx, emuConn, pv)
					if err != nil {
						t.Fatalf("%s: parse plain: %v", c, err)
					}
					eo, err := a.ParseWebhook(ctx, plainConn, ev)
					if err != nil {
						t.Fatalf("%s: parse %s: %v\n%s", c, f.name, err, emuBody)
					}
					if len(eo) != 1 || len(po) != 1 || eo[0].Ignored || po[0].Ignored {
						t.Fatalf("%s: observations %+v / %+v", c, eo, po)
					}
					o, _ := emuObjects(c, full)
					wantRaw := f.raw(c.kind, c.state, c.reversed)
					if want := familyEvents[f.name][c.String()]; eo[0].EventType != want || ev.EventType != want {
						t.Errorf("%s: event type %q (verified %q), want %q", c, eo[0].EventType, ev.EventType, want)
					}
					// Normalize the two representation fields, then everything else must match.
					got, want := eo[0], po[0]
					got.EventType, want.EventType = "", ""
					switch c.kind {
					case "payment":
						if got.Payment.ProviderStatusRaw != wantRaw || want.Payment.ProviderStatusRaw != c.state {
							t.Errorf("%s: raw %q, want %q", c, got.Payment.ProviderStatusRaw, wantRaw)
						}
						cp := *got.Payment
						cp.ProviderStatusRaw = want.Payment.ProviderStatusRaw
						got.Payment = &cp
					case "refund":
						if got.Refund.ProviderStatusRaw != wantRaw || want.Refund.ProviderStatusRaw != c.state {
							t.Errorf("%s: raw %q, want %q", c, got.Refund.ProviderStatusRaw, wantRaw)
						}
						cp := *got.Refund
						cp.ProviderStatusRaw = want.Refund.ProviderStatusRaw
						got.Refund = &cp
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("%s (full=%v): observation differs\n emulated %s\n plain    %s\n body %s", c, full,
							dump(got), dump(want), emuBody)
					}
					// The decoded fields match field for field too (nothing lost in the metadata).
					pe, _ := decodeEvent(plainBody)
					ee, _ := decodeEvent(emuBody)
					if !reflect.DeepEqual(pe.Data, ee.Data) {
						t.Errorf("%s (full=%v): decoded data differs\n emulated %+v\n plain    %+v", c, full, ee.Data, pe.Data)
					}
					if o.Kind == "dispute" && ee.raw != wantRaw {
						t.Errorf("%s: dispute token %q, want %q", c, ee.raw, wantRaw)
					}
				}
			}
		})
	}
}

// familyEvents are the event names each family's webhooks carry (stand-in states use the
// family's naming pattern with the sandbox's state name).
var familyEvents = map[string]map[string]string{
	FamilyRazorpay: {"payment:requires_action": "payment.created", "payment:processing": "payment.attempted",
		"payment:authorized": "payment.authorized", "payment:succeeded": "payment.captured", "payment:failed": "payment.failed",
		"payment:cancelled": "payment.cancelled", "payment:expired": "payment.expired",
		"refund:processing": "refund.created", "refund:succeeded": "refund.processed", "refund:failed": "refund.failed",
		"refund:failed(reversed)": "refund.failed", "refund:processing(provider_auto)": "refund.created"},
	FamilyCashfree: {"payment:requires_action": "PAYMENT_NOT_ATTEMPTED_WEBHOOK", "payment:processing": "PAYMENT_PENDING_WEBHOOK",
		"payment:authorized": "PAYMENT_AUTHORIZED_WEBHOOK", "payment:succeeded": "PAYMENT_SUCCESS_WEBHOOK",
		"payment:failed": "PAYMENT_FAILED_WEBHOOK", "payment:cancelled": "PAYMENT_VOID_WEBHOOK",
		"payment:expired": "PAYMENT_EXPIRED_WEBHOOK", "refund:processing": "REFUND_STATUS_WEBHOOK",
		"refund:succeeded": "REFUND_STATUS_WEBHOOK", "refund:failed": "REFUND_STATUS_WEBHOOK",
		"refund:failed(reversed)": "REFUND_STATUS_WEBHOOK", "refund:processing(provider_auto)": "REFUND_STATUS_WEBHOOK"},
	FamilyStripe: {"payment:requires_action": "payment_intent.requires_action", "payment:processing": "payment_intent.processing",
		"payment:authorized": "payment_intent.amount_capturable_updated", "payment:succeeded": "payment_intent.succeeded",
		"payment:failed": "payment_intent.payment_failed", "payment:cancelled": "payment_intent.canceled",
		"payment:expired": "checkout.session.expired", "refund:processing": "refund.created", "refund:succeeded": "refund.updated",
		"refund:failed": "refund.failed", "refund:failed(reversed)": "refund.failed",
		"refund:processing(provider_auto)": "refund.created", "dispute:needs_response": "charge.dispute.created",
		"dispute:under_review": "charge.dispute.updated", "dispute:won": "charge.dispute.closed",
		"dispute:lost": "charge.dispute.closed"},
	FamilyAdyen: {"payment:requires_action": "REDIRECT_SHOPPER", "payment:processing": "PENDING",
		"payment:authorized": "AUTHORISATION", "payment:succeeded": "CAPTURE", "payment:failed": "AUTHORISATION",
		"payment:cancelled": "CANCELLATION", "payment:expired": "EXPIRE", "refund:processing": "REFUND_RECEIVED",
		"refund:succeeded": "REFUND", "refund:failed": "REFUND", "refund:failed(reversed)": "REFUNDED_REVERSED",
		"refund:processing(provider_auto)": "REFUND_RECEIVED", "dispute:needs_response": "NOTIFICATION_OF_CHARGEBACK",
		"dispute:under_review": "INFORMATION_SUPPLIED", "dispute:won": "PREARBITRATION_WON", "dispute:lost": "SECOND_CHARGEBACK"},
	FamilyPayU: {"payment:requires_action": "payment:pending", "payment:processing": "payment:pending",
		"payment:authorized": "payment:authorized", "payment:succeeded": "payment:success", "payment:failed": "payment:failure",
		"payment:cancelled": "payment:cancelled", "payment:expired": "payment:expired", "refund:processing": "refund:pending",
		"refund:succeeded": "refund:success", "refund:failed": "refund:failed", "refund:failed(reversed)": "refund:failed",
		"refund:processing(provider_auto)": "refund:pending"},
}

func dump(o sdk.Observation) string {
	b, _ := json.Marshal(o)
	return string(b)
}

// TestEmulatedBodiesParseInTreeAdapters: the emulated shapes are the families' real ones. The
// in-tree adapter of each family parses the sandbox's emulated webhook body into the same
// normalized state, payment id and reference (it ignores events the provider never sends for
// a stand-in or derived event). This is the check that vocabulary and shape are authentic.
func TestEmulatedBodiesParseInTreeAdapters(t *testing.T) {
	parsers := map[string]sdk.Provider{FamilyRazorpay: razorpay.New(), FamilyCashfree: cashfree.New(), FamilyStripe: stripe.New(),
		FamilyAdyen: adyen.New(), FamilyPayU: payu.New()}
	// Cases the in-tree adapter must recognise (it may ignore the others, never disagree).
	mustParse := map[string][]string{
		FamilyRazorpay: {"payment:authorized", "payment:succeeded", "payment:failed", "refund:processing", "refund:succeeded",
			"refund:failed", "refund:failed(reversed)", "refund:processing(provider_auto)"},
		FamilyCashfree: {"payment:succeeded", "payment:failed", "refund:processing", "refund:succeeded", "refund:failed",
			"refund:failed(reversed)", "refund:processing(provider_auto)"},
		FamilyStripe: {"payment:requires_action", "payment:processing", "payment:authorized", "payment:succeeded", "payment:failed",
			"payment:cancelled", "payment:expired", "refund:processing", "refund:succeeded", "refund:failed",
			"refund:failed(reversed)", "dispute:needs_response", "dispute:under_review", "dispute:won", "dispute:lost"},
		FamilyAdyen: {"payment:processing", "payment:authorized", "payment:succeeded", "payment:failed", "payment:cancelled",
			"payment:expired", "refund:succeeded", "refund:failed", "refund:failed(reversed)", "dispute:needs_response",
			"dispute:under_review", "dispute:won", "dispute:lost"},
		FamilyPayU: {"payment:requires_action", "payment:processing", "payment:succeeded", "payment:failed"},
	}
	ctx := context.Background()
	c := testkit.Conn(sdk.EnvTest, nil, nil, nil, testkit.NewFakeClock(t0))
	for _, f := range families {
		p := parsers[f.name]
		parsed := map[string]bool{}
		for _, ec := range emuCases() {
			if !f.emulates(ec.kind) {
				continue
			}
			body := render(t, f, ec, false)
			obs, err := p.ParseWebhook(ctx, c, sdk.VerifiedWebhook{RawBody: body, Timestamp: t0})
			if err != nil {
				t.Errorf("%s %s: in-tree adapter rejects the body: %v\n%s", f.name, ec, err, body)
				continue
			}
			if len(obs) != 1 {
				t.Errorf("%s %s: %d observations", f.name, ec, len(obs))
				continue
			}
			o := obs[0]
			if o.Ignored {
				continue
			}
			parsed[ec.String()] = true
			tok := f.raw(ec.kind, ec.state, ec.reversed)
			obj, parent := emuObjects(ec, false)
			switch ec.kind {
			case "payment":
				if o.Payment == nil || string(o.Payment.State) != ec.state || !strings.Contains(o.Payment.ProviderStatusRaw, tok) {
					t.Errorf("%s %s: in-tree adapter reads %+v (token %q)", f.name, ec, o.Payment, tok)
					continue
				}
				wantID := obj.ID
				if f.name == FamilyPayU {
					wantID = "" // mihpayid is outside PayU's reverse hash: never taken from a callback
				}
				if f.name == FamilyAdyen && ec.state == "expired" {
					wantID = "" // EXPIRE names the payment only as originalReference
				}
				if r := o.PaymentRef; r == nil || r.ProviderPaymentID != wantID || r.ProviderReference != obj.Reference {
					t.Errorf("%s %s: payment ref %+v", f.name, ec, o.PaymentRef)
				}
			case "refund":
				if o.Refund == nil || string(o.Refund.State) != ec.state || !strings.Contains(o.Refund.ProviderStatusRaw, tok) {
					t.Errorf("%s %s: in-tree adapter reads %+v (token %q)", f.name, ec, o.Refund, tok)
					continue
				}
				if r := o.RefundRef; r == nil || r.ProviderRefundID != obj.ID || r.Payment.ProviderPaymentID != parent.ID {
					t.Errorf("%s %s: refund ref %+v", f.name, ec, o.RefundRef)
				}
				if o.Refund.Amount.Amount != obj.Amount && f.name != FamilyRazorpay { // razorpay leaves the amount to the core
					t.Errorf("%s %s: refund amount %+v", f.name, ec, o.Refund.Amount)
				}
			case "dispute":
				if o.Dispute == nil || string(o.Dispute.Status) != ec.state || o.Dispute.ProviderDisputeID != obj.ID ||
					o.Dispute.Payment.ProviderPaymentID != parent.ID || o.Dispute.Amount.Amount != obj.Amount {
					t.Errorf("%s %s: in-tree adapter reads %+v", f.name, ec, o.Dispute)
				}
			}
		}
		for _, want := range mustParse[f.name] {
			if !parsed[want] {
				t.Errorf("%s: the in-tree adapter does not recognise the emulated %s webhook", f.name, want)
			}
		}
	}
}

// TestEmulatedInquiryRawStatus: status inquiries (and synchronous answers) report the family's
// token as ProviderStatusRaw; the normalized state is unchanged.
func TestEmulatedInquiryRawStatus(t *testing.T) {
	for _, f := range families {
		for _, s := range paymentStates {
			o, _ := emuObjects(emuCase{kind: "payment", state: s}, false)
			plain, emu := o.paymentObs(sdk.SourceStatusInquiry, nil), o.paymentObs(sdk.SourceStatusInquiry, f)
			if plain.ProviderStatusRaw != s || emu.ProviderStatusRaw != f.raw("payment", s, false) || emu.State != plain.State {
				t.Errorf("%s payment %s: raw %q state %s", f.name, s, emu.ProviderStatusRaw, emu.State)
			}
			emu.ProviderStatusRaw = plain.ProviderStatusRaw
			if !reflect.DeepEqual(emu, plain) {
				t.Errorf("%s payment %s: emulation changed more than the raw status", f.name, s)
			}
		}
		for _, c := range []emuCase{{kind: "refund", state: "processing"}, {kind: "refund", state: "succeeded"},
			{kind: "refund", state: "failed"}, {kind: "refund", state: "failed", reversed: true}} {
			o, _ := emuObjects(c, false)
			plain, emu := o.refundObs(sdk.SourceStatusInquiry, nil), o.refundObs(sdk.SourceStatusInquiry, f)
			if plain.ProviderStatusRaw != c.state || emu.ProviderStatusRaw != f.raw("refund", c.state, c.reversed) || emu.State != plain.State {
				t.Errorf("%s %s: raw %q state %s", f.name, c, emu.ProviderStatusRaw, emu.State)
			}
		}
	}
}

// TestEmulateUnknownFamilyRejected: an unknown emulate value is rejected with the supported
// families listed (connection create/update validate the profile through the manifest's
// settings schema and ValidateCredentials); a profile stored before the check keeps working
// without emulation. The empty value is the sandbox's own vocabulary, as before.
func TestEmulateUnknownFamilyRejected(t *testing.T) {
	for _, bad := range []string{"acme-like", "razorpay", "Razorpay-Like", " stripe-like"} {
		_, err := ParseProfile(`{"emulate":"` + bad + `"}`)
		if !errors.Is(err, errUnknownFamily) {
			t.Fatalf("%q accepted: %v", bad, err)
		}
		for _, f := range Families() {
			if !strings.Contains(err.Error(), f) {
				t.Errorf("the error does not list %s: %v", f, err)
			}
		}
	}
	for _, ok := range append(Families(), "") {
		p, err := ParseProfile(`{"emulate":"` + ok + `"}`)
		if err != nil || p.Emulate != ok {
			t.Fatalf("%q: %+v %v", ok, p, err)
		}
		if (p.family() == nil) != (ok == "") {
			t.Fatalf("%q: family %v", ok, p.family())
		}
	}
	a := New(Config{})
	bad, _ := conn(sdk.EnvTest, map[string]string{"sandbox_profile": `{"emulate":"acme-like","idempotency":"none"}`})
	if err := a.ValidateCredentials(context.Background(), bad); err == nil {
		t.Fatal("ValidateCredentials accepted an unknown family")
	} else if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrBadRequest {
		t.Fatalf("want a bad-request configuration error, got %v", err)
	}
	if p := profileOf(bad); p.Emulate != "" || p.Idempotency != "none" {
		t.Fatalf("a stored profile with an unknown family must keep its other settings: %+v", p)
	}
}

// TestManifestFamilies: the manifest's settings schema (which rejects unknown families with
// the list when a connection is created or updated) lists exactly Families() and "".
func TestManifestFamilies(t *testing.T) {
	props := New(Config{}).Manifest().SettingsSchema["properties"].(map[string]any)
	prof := props["sandbox_profile"].(map[string]any)["properties"].(map[string]any)
	enum, _ := prof["emulate"].(map[string]any)["enum"].([]any)
	var got []string
	for _, e := range enum {
		got = append(got, e.(string))
	}
	if want := append(Families(), ""); !slices.Equal(got, want) {
		t.Fatalf("manifest emulate enum %v, want %v", got, want)
	}
}

// TestEmulateMagicRows: every family has a profile row in the magic-value table, so the
// scenario coverage test requires a scenario per family.
func TestEmulateMagicRows(t *testing.T) {
	for _, f := range Families() {
		found := false
		for _, v := range MagicValues() {
			if v.Trigger == TriggerProfile && v.Value == "emulate="+f {
				found = true
			}
		}
		if !found {
			t.Errorf("no magic-value row for emulate=%s", f)
		}
	}
}
