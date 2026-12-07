package metrics

// Metric names from spec 15 §15.1.2. Packages declare the families they own with these names
// (for example `metrics.Default.NewCounterVec(metrics.AttemptsTotal, "...", "provider",
// "method", "outcome")`) so the exposition matches the documented contract.
const (
	HTTPRequestsTotal              = "paymesh_http_requests_total"               // counter: route, method, status_class
	HTTPRequestDurationSeconds     = "paymesh_http_request_duration_seconds"     // histogram: route
	PaymentsCreatedTotal           = "paymesh_payments_created_total"            // counter: method, environment
	PaymentTerminalTotal           = "paymesh_payment_terminal_total"            // counter: method, status
	AttemptsTotal                  = "paymesh_attempts_total"                    // counter: provider, method, outcome
	ProviderRequestDurationSeconds = "paymesh_provider_request_duration_seconds" // histogram: provider, operation
	ProviderErrorsTotal            = "paymesh_provider_errors_total"             // counter: provider, operation, class
	AttemptsUnknown                = "paymesh_attempts_unknown"                  // gauge: provider
	UnknownResolutionSeconds       = "paymesh_unknown_resolution_seconds"        // histogram: provider, source
	FailoversTotal                 = "paymesh_failovers_total"                   // counter: from_provider, to_provider, reason
	FailoverBlockedTotal           = "paymesh_failover_blocked_total"            // counter: provider, reason
	BreakerState                   = "paymesh_breaker_state"                     // gauge: connection_id_hash, method
	OutboxLagSeconds               = "paymesh_outbox_lag_seconds"                // gauge
	WebhookDeliveriesTotal         = "paymesh_webhook_deliveries_total"          // counter: outcome
	WebhookDLQSize                 = "paymesh_webhook_dlq_size"                  // gauge
	InboundWebhooksTotal           = "paymesh_inbound_webhooks_total"            // counter: provider, outcome
	JobsPending                    = "paymesh_jobs_pending"                      // gauge: kind
	JobsTenantMismatchTotal        = "paymesh_jobs_tenant_mismatch_total"        // counter: kind (alert; 12 TST-TEN-005)
	DBPoolInUse                    = "paymesh_db_pool_in_use"                    // gauge
	AdapterUnmappedCodeTotal       = "paymesh_adapter_unmapped_code_total"       // counter: provider
	RefundsTotal                   = "paymesh_refunds_total"                     // counter: provider, outcome
	ReconciliationItemsTotal       = "paymesh_reconciliation_items_total"        // counter: outcome
	RateLimitFallbackTotal         = "paymesh_rate_limit_fallback_total"         // counter: reason (not in 15 §15.1.2; shared rate-limit store)
)

// HTTP holds the HTTP server metrics of 15 §15.1.2.
type HTTP struct {
	Requests *CounterVec   // route, method, status_class
	Duration *HistogramVec // route
}

// NewHTTP declares (or returns) the HTTP server metric families on r.
func NewHTTP(r *Registry) HTTP {
	return HTTP{
		Requests: r.NewCounterVec(HTTPRequestsTotal, "HTTP requests served, by route pattern, method and status class.",
			"route", "method", "status_class"),
		Duration: r.NewHistogramVec(HTTPRequestDurationSeconds, "HTTP request duration in seconds, by route pattern.",
			DefBuckets, "route"),
	}
}

// StatusClass renders an HTTP status as its class label ("2xx", "4xx", ...).
func StatusClass(status int) string {
	switch {
	case status >= 100 && status < 200:
		return "1xx"
	case status < 300:
		return "2xx"
	case status < 400:
		return "3xx"
	case status < 500:
		return "4xx"
	default:
		return "5xx"
	}
}
