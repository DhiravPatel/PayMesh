package registry

import (
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/metrics"
)

// Provider call metrics (15 §15.1.2). The buckets reach past the longest adapter deadline.
var (
	callDuration = metrics.Default.NewHistogramVec(metrics.ProviderRequestDurationSeconds, "Duration of provider calls in seconds, by adapter and operation.",
		[]float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60}, "provider", "operation")
	callErrors = metrics.Default.NewCounterVec(metrics.ProviderErrorsTotal, "Failed provider calls, by adapter, operation and error class.",
		"provider", "operation", "class")
)

// ObserveCall records one finished adapter call that began at start. provider is the adapter code
// and operation a fixed name such as create_payment. A decline is an answer, not an error. An
// operation the adapter does not implement counts as an error without a duration: nothing was sent.
func ObserveCall(provider, operation string, start time.Time, err error) {
	if err != nil {
		ae := sdk.AsAdapterError(err)
		callErrors.With(provider, operation, ae.Class.String()).Inc()
		if ae.Class == sdk.ErrUnsupported {
			return
		}
	}
	callDuration.With(provider, operation).Observe(time.Since(start).Seconds())
}
