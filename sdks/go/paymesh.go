// Package paymesh is the official Go client for the PayMesh payment orchestration API.
//
// It is a thin, typed wrapper over the documented HTTP API with a hand-written
// ergonomic layer: automatic idempotency keys, safe network retries, typed errors,
// auto-paging iterators and webhook signature verification (package webhook).
//
//	client := paymesh.NewClient(os.Getenv("PAYMESH_SECRET_KEY"),
//	    paymesh.WithBaseURL("http://localhost:8080"))
//
//	p, err := client.Payments.Create(ctx, &paymesh.PaymentCreateParams{
//	    Amount:   250000,
//	    Currency: "INR",
//	    OrderID:  "order_12345",
//	    PaymentMethod: &paymesh.PaymentMethod{
//	        Type: paymesh.MethodUPI,
//	        UPI:  &paymesh.UPIOptions{Flow: paymesh.UPIIntent},
//	    },
//	    ReturnURL: "https://merchant.example/payment-result",
//	}, paymesh.WithIdempotencyKey("order_12345-attempt-1"))
//
// The SDK sends no telemetry. Every request carries only a User-Agent
// ("paymesh-go/<version>") and a PayMesh-Client ("go/<version>") header.
package paymesh

const (
	// Version is the SDK version (semver, independent of the API version).
	Version = "0.1.0"

	// DefaultAPIVersion is the PayMesh-Version pinned by this SDK release.
	DefaultAPIVersion = "2026-12-01"

	// DefaultBaseURL is used when WithBaseURL is not given (self-hosted sandbox default).
	DefaultBaseURL = "http://localhost:8080"

	userAgent    = "paymesh-go/" + Version
	clientHeader = "go/" + Version
)

// String returns a pointer to v. Helper for optional string params.
func String(v string) *string { return &v }

// Int64 returns a pointer to v. Helper for optional integer params.
func Int64(v int64) *int64 { return &v }

// Int returns a pointer to v. Helper for optional integer params.
func Int(v int) *int { return &v }

// Bool returns a pointer to v. Helper for optional boolean params.
func Bool(v bool) *bool { return &v }
