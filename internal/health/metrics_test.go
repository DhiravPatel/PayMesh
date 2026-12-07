package health

import (
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/metrics/metricstest"
	"github.com/paymesh/paymesh/internal/routing"
)

func TestBreakerStateMetric(t *testing.T) {
	now := time.Now()
	m := New(Config{}, func() time.Time { return now })
	r := metrics.NewRegistry()
	m.ExportMetrics(r)
	// printf %s conn_1 | shasum -a 256 | cut -c1-12
	series := `paymesh_breaker_state{connection_id_hash="` + ConnectionHash("conn_1") + `",method="upi"}`
	check := func(what string, want float64) {
		t.Helper()
		if got := metricstest.Samples(t, r); len(got) != 1 || got[series] != want {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	m.Record(Outcome{ConnectionID: "conn_1", Method: sdk.MethodUPI, Kind: Success, At: now})
	check("closed", 0)
	for range 5 {
		m.Record(Outcome{ConnectionID: "conn_1", Method: sdk.MethodUPI, Kind: ProviderFailure, ConnectError: true, At: now})
	}
	check("open", 2)
	now = now.Add(time.Minute) // without traffic: the scrape itself sees the open period end
	check("half-open", 1)
	m.Override("conn_1", sdk.MethodUPI, routing.HealthForcedOpen)
	check("forced open", 2)
	m.Override("conn_1", sdk.MethodUPI, routing.HealthForcedClosed)
	check("forced closed", 0)
}
