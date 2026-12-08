package registry

// What a connection proves with real traffic (connection_checks.name).
const (
	CheckPayment      = "payment"       // money was taken
	CheckWebhook      = "webhook"       // a signed provider event about one of its payments arrived
	CheckStatusLookup = "status_lookup" // the provider answered a question about one of its payments
	CheckRefund       = "refund"        // the provider accepted a refund PayMesh sent
)
