package adyen

import (
	"context"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Review 31: storedCardWith lists the saved card with the recurring models Adyen says it
// supports (GET /storedPaymentMethods, supportedRecurringProcessingModels).
func storedCardWith(models ...string) testkit.Route {
	return testkit.JSON(200, map[string]any{"merchantAccount": testMA, "shopperReference": cardShopper,
		"storedPaymentMethods": []map[string]any{{"id": savedCardID, "type": "scheme", "brand": "visa", "lastFour": "1111",
			"expiryMonth": "03", "expiryYear": "2030", "supportedRecurringProcessingModels": models}}})
}

// Review 31, defect: a card saved with setup_future_usage on_session is stored with
// recurringProcessingModel CardOnFile ("can be used to enable one-click payments", Adyen
// managing-tokens). Charging it with off_session sent ContAuth + UnscheduledCardOnFile anyway: a
// merchant-initiated debit of a card the customer only agreed to use while present. The adapter
// must refuse before /payments is called.
func TestReview31OffSessionChargeOfOneClickCard(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", pathTokens, storedCardWith(cardOnFile))
	ps.Handle("POST", "/v71/payments", testkit.JSON(200, map[string]any{"resultCode": "Authorised", "pspReference": "P1"}))
	_, err := New().CreatePayment(context.Background(), newConn(ps), tokenReq(true))
	if ae := adapterErr(t, err); ae.Class != sdk.ErrUnsupported || ae.ReachedProvider != sdk.ReachNo || !ae.NotProcessed {
		t.Errorf("off-session charge of a one-click card: %v", err)
	}
	if n := ps.CallCount("POST", "/v71/payments"); n != 0 {
		t.Errorf("%d /payments calls for a card saved for one-click only", n)
	}

	// A card saved for off-session payments is charged.
	ps = testkit.NewProviderServer(t)
	ps.Handle("GET", pathTokens, storedCardWith(onDemand))
	ps.Handle("POST", "/v71/payments", testkit.JSON(200, map[string]any{"resultCode": "Authorised", "pspReference": "P1"}))
	if obs, err := New().CreatePayment(context.Background(), newConn(ps), tokenReq(true)); err != nil || obs.State != sdk.AttemptSucceeded {
		t.Errorf("off-session card: %+v %v", obs, err)
	}
	if q := ps.Calls()[0].Query; q.Get("shopperReference") != cardShopper || q.Get("merchantAccount") != testMA {
		t.Errorf("lookup query %v", q)
	}

	// A lookup that fails sends nothing and says so: no payment reached Adyen.
	ps = testkit.NewProviderServer(t)
	ps.Handle("GET", pathTokens, testkit.JSON(503, map[string]any{}))
	_, err = New().CreatePayment(context.Background(), newConn(ps), tokenReq(true))
	if ae := adapterErr(t, err); ae.ReachedProvider != sdk.ReachNo || !ae.NotProcessed || ps.CallCount("POST", "/v71/payments") != 0 {
		t.Errorf("lookup down: %v", err)
	}
}
