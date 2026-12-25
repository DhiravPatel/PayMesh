package checkout

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
)

// changeRecorder is a Subscriptions that records what the customer asked for.
type changeRecorder struct{ calls []string }

func (c *changeRecorder) Subscription(context.Context, string) (*Subscription, error) {
	return nil, payments.ErrNotFound
}

func (c *changeRecorder) CustomerCancel(_ context.Context, _, how string) error {
	c.calls = append(c.calls, "cancel:"+how)
	return nil
}

func (c *changeRecorder) CustomerKeep(context.Context, string) error {
	c.calls = append(c.calls, "keep")
	return nil
}

// Only /cancel and /keep change a subscription; any other action is not found and changes nothing.
func TestSubscriptionChangeActions(t *testing.T) {
	h := newHarness(t)
	rec := &changeRecorder{}
	h.svc.Subscriptions = rec
	id := ids.New(ids.Subscription)
	form := url.Values{"token": {h.e.PageToken(id)}, "how": {CancelNow}}
	for _, action := range []string{"pause", "cancelx", "Cancel", "x"} {
		w := h.browser(false).post("/checkout/subscription/"+id+"/"+action, form)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", action, w.Code)
		}
	}
	if len(rec.calls) != 0 {
		t.Fatalf("an unknown action changed the subscription: %v", rec.calls)
	}
	h.browser(false).post("/checkout/subscription/"+id+"/keep", form)
	h.browser(false).post("/checkout/subscription/"+id+"/cancel", form)
	if len(rec.calls) != 2 || rec.calls[0] != "keep" || rec.calls[1] != "cancel:"+CancelNow {
		t.Fatalf("calls %v", rec.calls)
	}
}
