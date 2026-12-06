package paymesh_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"

	paymesh "github.com/paymesh/paymesh-go"
	"github.com/paymesh/paymesh-go/webhook"
)

// The quick start from the specification (13 §13.3.2). Compiled, not run.
func Example() {
	ctx := context.Background()
	client := paymesh.NewClient(os.Getenv("PAYMESH_SECRET_KEY"),
		paymesh.WithBaseURL("http://localhost:8080"))

	p, err := client.Payments.Create(ctx, &paymesh.PaymentCreateParams{
		Amount:   250000,
		Currency: "INR",
		OrderID:  "order_12345",
		PaymentMethod: &paymesh.PaymentMethod{
			Type: paymesh.MethodUPI,
			UPI:  &paymesh.UPIOptions{Flow: paymesh.UPIIntent},
		},
		ReturnURL: "https://merchant.example/payment-result",
	}, paymesh.WithIdempotencyKey("order_12345-attempt-1"))
	if err != nil {
		var apiErr *paymesh.Error
		if errors.As(err, &apiErr) && apiErr.Code == "routing_no_eligible_provider" {
			log.Printf("no provider: %s", apiErr.Message)
		}
		return
	}
	if p.Status == paymesh.PaymentStatusRequiresCustomerAction {
		fmt.Println(p.CheckoutURL) // or hand p.NextAction to your frontend
	}

	secret := os.Getenv("PAYMESH_WEBHOOK_SECRET")
	http.HandleFunc("/webhooks/paymesh", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		ev, err := webhook.ConstructEvent(body,
			r.Header.Get("PayMesh-Signature"), r.Header.Get("PayMesh-Timestamp"), secret)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		_ = ev
		w.WriteHeader(200)
	})
}

func ExamplePaymentsService_Iter() {
	client := paymesh.NewClient(os.Getenv("PAYMESH_SECRET_KEY"))
	it := client.Payments.Iter(context.Background(), &paymesh.PaymentListParams{
		Status: paymesh.PaymentStatusSucceeded,
	})
	for it.Next() {
		fmt.Println(it.Current().ID)
	}
	if err := it.Err(); err != nil {
		log.Fatal(err)
	}
}
