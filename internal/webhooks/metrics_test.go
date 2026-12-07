package webhooks

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/metrics/metricstest"
)

// Every delivery attempt counts once: failed while a retry follows, dead when it was the last.
func TestDeliveryMetrics(t *testing.T) {
	h := newHarness(t)
	rc := &receiver{failN: 9}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	ep, _ := h.createEndpoint(srv.URL, "payment.*")
	ev := h.emit("payment.succeeded", "pay_M", 1)
	names := []string{metrics.WebhookDeliveriesTotal}
	const series = `paymesh_webhook_deliveries_total{outcome=`
	metricstest.Want(t, names, map[string]float64{series + `"failed"}`: 8, series + `"dead"}`: 1}, func() {
		for i := range 9 {
			h.dispatchAndDeliver()
			if i < 8 {
				h.advance(retrySchedule[i+1] + time.Second)
			}
		}
	})
	metricstest.Want(t, names, map[string]float64{series + `"succeeded"}`: 1}, func() {
		h.mustCall("POST", "/v1/admin/events/"+ev+"/redeliver", map[string]any{"endpoint_id": ep})
	})
}
