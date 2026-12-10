package subscriptions

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/checkout"
)

// The customer portal lists the customer's subscriptions with a link to each one's page, and the
// payments of their charges with receipts.
func TestCustomerPortalListsSubscriptions(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.run()
	ps, err := h.co.CreatePortalSession(h.ctx, h.sc, checkout.CreatePortalParams{Customer: h.customer}, nil)
	h.must(err)
	u, err := url.Parse(ps.URL)
	h.must(err)
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, httptest.NewRequest("GET", u.Path+"?"+u.RawQuery+"&cookie_check=1", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("portal: %d %s", w.Code, w.Body)
	}
	body := w.Body.String()
	manage, err := url.Parse(h.get(id)["manage_url"].(string))
	h.must(err)
	for _, want := range []string{"Gold", "Active", "₹499.00", manage.Path, "Receipt"} {
		if !strings.Contains(body, want) {
			t.Errorf("portal lacks %q", want)
		}
	}
}
