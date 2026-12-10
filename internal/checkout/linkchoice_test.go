package checkout

import (
	"net/http"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/httpx"
)

// A link whose customer chooses the amount: presets and a field on the page, within the bounds;
// every payment counts, and the link stays open until max_uses or its expiry.
func TestPaymentLinkCustomerChoice(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	least, most := int64(10000), int64(500000)
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 50000, Currency: "INR", AmountType: AmountCustomerChoice,
		MinAmount: &least, MaxAmount: &most, Presets: []int64{100000, 25000, 50000}, Description: "Donation"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.AmountType != AmountCustomerChoice || len(l.Presets) != 3 || l.Presets[0] != 25000 || l.AmountDue != nil {
		t.Fatalf("new link: %+v", l)
	}
	body := h.open(strings.TrimPrefix(l.URL, testBase)).Body.String()
	for _, want := range []string{`value="250.00">₹250.00</button>`, `value="1000.00"`, "Between ₹100.00 and ₹5,000.00", `name="amount"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "data-auto-submit") {
		t.Error("the page continued without asking for the amount")
	}
	for amount, want := range map[string]string{"50": "at least", "6000": "at most", "1,0": "such as"} {
		if _, code, body := h.openPart(l, amount); code != http.StatusUnprocessableEntity || !strings.Contains(body, want) {
			t.Errorf("amount %s: %d, want 422 with %q", amount, code, want)
		}
	}
	suggested, _, _ := h.openPart(l, "")
	if got := h.session(suggested); got.Amount != 50000 {
		t.Fatalf("no amount typed: session of %d, want the suggestion", got.Amount)
	}
	for _, amount := range []string{"250", "1,234.50"} {
		s, code, body := h.openPart(l, amount)
		if code != http.StatusSeeOther {
			t.Fatalf("%s: %d %s", amount, code, body)
		}
		p, err := h.svc.Pay(h.ctx, h.s, s, upiMethod("intent", ""), PayOptions{})
		if err != nil {
			t.Fatal(err)
		}
		h.sim(p.Payment.ID, "approve")
	}
	if got := h.link(l.ID); got.Uses != 2 || got.AmountPaid != 25000+123450 || got.Status != LinkActive {
		t.Fatalf("after two payments: %+v", got)
	}

	// Changing the bounds and presets; the suggestion must stay within them.
	up := func(body string) error {
		var p UpdateLinkParams
		if err := httpx.DecodeBytes([]byte(body), &p); err != nil {
			t.Fatal(err)
		}
		_, err := h.svc.UpdateLink(h.ctx, h.s, l.ID, p, nil)
		return err
	}
	if err := up(`{"max_amount":40000}`); !isCode(err, "invalid_request") {
		t.Fatalf("bounds that exclude the suggestion: %v", err)
	}
	if err := up(`{"max_amount":null,"presets":null}`); err != nil {
		t.Fatal(err)
	}
	if got := h.link(l.ID); got.MaxAmount != nil || len(got.Presets) != 0 || *got.MinAmount != least {
		t.Fatalf("after clearing: %+v", got)
	}
}

func TestPaymentLinkChoiceValidation(t *testing.T) {
	h := newHarness(t)
	one, least, most := int64(1), int64(10000), int64(20000)
	for name, c := range map[string]struct {
		p     CreateLinkParams
		param string
	}{
		"bounds on a fixed link":     {CreateLinkParams{MinAmount: &least}, "min_amount"},
		"presets on a fixed link":    {CreateLinkParams{Presets: []int64{100}}, "presets"},
		"unknown type":               {CreateLinkParams{AmountType: "any"}, "amount_type"},
		"with parts":                 {CreateLinkParams{AmountType: AmountCustomerChoice, AcceptPartial: true}, "accept_partial"},
		"minimum above maximum":      {CreateLinkParams{AmountType: AmountCustomerChoice, MinAmount: &most, MaxAmount: &least}, "min_amount"},
		"suggestion out of bounds":   {CreateLinkParams{AmountType: AmountCustomerChoice, MinAmount: &least, MaxAmount: &most}, "amount"},
		"preset out of bounds":       {CreateLinkParams{Amount: 15000, AmountType: AmountCustomerChoice, MaxAmount: &most, Presets: []int64{30000}}, "presets"},
		"five presets":               {CreateLinkParams{AmountType: AmountCustomerChoice, Presets: []int64{1, 2, 3, 4, 5}}, "presets"},
		"the same preset twice":      {CreateLinkParams{AmountType: AmountCustomerChoice, Presets: []int64{100, 100}}, "presets"},
		"a preset of nothing":        {CreateLinkParams{AmountType: AmountCustomerChoice, Presets: []int64{0}}, "presets"},
		"a minimum of one paisa set": {CreateLinkParams{AmountType: AmountCustomerChoice, MinAmount: &one, MaxAmount: &one}, "amount"},
	} {
		c.p.Currency = "INR"
		if c.p.Amount == 0 {
			c.p.Amount = 25000
		}
		_, err := h.svc.CreateLink(h.ctx, h.s, c.p, nil)
		if ae, ok := apierr.As(err); !ok || ae.Param != c.param {
			t.Errorf("%s: %v", name, err)
		}
	}
}
