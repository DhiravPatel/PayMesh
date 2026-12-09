package checkout

import (
	"context"
	"sync"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// More customers press Pay at once than there are database connections: all of them get through.
func TestManyPayAtOnce(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	n := int(h.d.Pool.Config().MaxConns) * 4
	ctx, cancel := context.WithTimeout(h.ctx, 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		cs, err := h.svc.CreateSession(h.ctx, h.s, CreateSessionParams{Amount: 5000 + int64(i)*100, Currency: "INR", OrderID: "many-" + time.Now().Format("150405.000000000"), ReturnURL: "https://shop.example/r"})
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := h.svc.Pay(ctx, h.s, cs.ID, &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}}, PayOptions{})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}
