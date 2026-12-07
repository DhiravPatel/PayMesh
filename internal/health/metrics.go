package health

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/routing"
)

// ExportMetrics exports this replica's breakers as paymesh_breaker_state (15 §15.1.2): 0 closed (or
// degraded), 1 half-open, 2 open, also when an operator forced it. They are read at scrape time.
func (m *Monitor) ExportMetrics(r *metrics.Registry) {
	r.NewGaugeSetFunc(metrics.BreakerState, "Circuit breaker state by connection and method: 0 closed, 1 half-open, 2 open.",
		func(emit func(float64, ...string)) {
			for _, s := range m.States() {
				method := string(s.Method)
				if method == "" {
					method = "none"
				}
				emit(breakerValue(s.State), ConnectionHash(s.ConnectionID), method)
			}
		}, "connection_id_hash", "method")
}

func breakerValue(state string) float64 {
	switch state {
	case routing.HealthOpen, routing.HealthForcedOpen:
		return 2
	case routing.HealthHalfOpen:
		return 1
	}
	return 0
}

// ConnectionHash is the connection_id_hash label: the first 12 hex digits of the id's SHA-256.
func ConnectionHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:6])
}
