package sandbox

// The magic-value table of 12.2.2 and the profile settings of 12.2.3. It is the single
// source for the named scenarios of the PayMesh-Sandbox-Scenario header, and the scenario
// suite (internal/scenario TestMagicValueCoverage) checks that every row is exercised by at
// least one file of test/scenarios.

// Magic value triggers.
const (
	TriggerAmount       = "amount"        // last two digits of a payment amount (Value "00".."22")
	TriggerVPA          = "vpa"           // UPI payer VPA
	TriggerRefundAmount = "refund_amount" // last two digits of a refund amount
	TriggerHeader       = "header"        // the PayMesh-Sandbox-Scenario request header
	TriggerScenario     = "scenario"      // a named scenario reachable only through the header
	TriggerProfile      = "profile"       // a simulated provider profile setting (12.2.3)
)

// HeaderScenario is the request header that overrides magic amounts with a named scenario.
const HeaderScenario = "PayMesh-Sandbox-Scenario"

// Magic VPAs (12.2.2).
const (
	VPASuccess = "success@sandbox"
	VPAFail    = "fail@sandbox"
	VPAInvalid = "invalid@sandbox"
	VPASlow    = "slow@sandbox"
)

// Refund amount endings (12.2.2).
const (
	refundFails          = "01"
	refundTimeoutSuccess = "06"
	refundReversed       = "12"
)

// MagicValue is one row of the sandbox's magic-value table.
//
// For TriggerProfile rows Value is a profile key ("webhook_delay") or key=value when the row
// is about one value of the key ("idempotency=none").
type MagicValue struct {
	Trigger string
	Value   string
	Name    string // named scenario for the header ("" when none)
	Outcome string
}

var magicValues = []MagicValue{
	{TriggerAmount, "00", "success_after_action", "Success after customer action"},
	{TriggerAmount, "01", "decline", "Immediate decline card_declined / upi_customer_declined"},
	{TriggerAmount, "02", "insufficient_funds", "insufficient_funds (wallet_insufficient_balance for wallets)"},
	{TriggerAmount, "03", "delayed_success", "Success after 30 s delay (processing -> succeeded)"},
	{TriggerAmount, "04", "delayed_failure", "Failure after 30 s delay"},
	{TriggerAmount, "05", "connect_timeout", "Timeout before the provider accepts (connect error), failover-eligible"},
	{TriggerAmount, "06", "timeout_after_accept_success", "Timeout after the provider accepts; status inquiry later returns succeeded"},
	{TriggerAmount, "07", "timeout_after_accept_failure", "Timeout after the provider accepts; status inquiry returns failed"},
	{TriggerAmount, "08", "provider_unavailable", "Provider 503, definitive (not processed)"},
	{TriggerAmount, "09", "rate_limited", "Provider 429 with Retry-After: 2"},
	{TriggerAmount, "10", "duplicate_webhooks", "Duplicate webhook x3"},
	{TriggerAmount, "11", "out_of_order_webhooks", "Out-of-order webhooks (succeeded then processing)"},
	{TriggerAmount, "12", "late_success", "Late success: fails, then succeeds 5 minutes later"},
	{TriggerAmount, "13", "no_webhook", "Webhook never sent; only status inquiry reveals the outcome"},
	{TriggerAmount, "14", "bad_signature_webhook", "Malformed webhook (bad signature) followed by a valid one"},
	{TriggerAmount, "15", "visibility_delay", "Status inquiry returns not-found for 60 s, then succeeded"},
	{TriggerAmount, "16", "three_ds_challenge", "3DS challenge required"},
	{TriggerAmount, "17", "authentication_required", "authentication_required soft decline, then success with 3DS"},
	{TriggerAmount, "18", "manual_capture", "Manual capture: authorized; capture succeeds"},
	{TriggerAmount, "19", "authorization_expires", "Authorization expires after 7 simulated days"},
	{TriggerAmount, "20", "bank_unavailable", "upi_bank_unavailable definitive (after the customer was asked to pay)"},
	{TriggerAmount, "21", "risk_rejected", "Risk rejected by provider"},
	{TriggerAmount, "22", "duplicate_capture", "Provider duplicates the capture (two provider payments for one reference)"},
	{TriggerScenario, "IS", "instant_success", "Succeeds at once, without customer action"},
	{TriggerVPA, VPASuccess, "", "UPI approve"},
	{TriggerVPA, VPAFail, "", "UPI decline"},
	{TriggerVPA, VPAInvalid, "", "upi_vpa_invalid"},
	{TriggerVPA, VPASlow, "", "Approve after 90 s"},
	{TriggerRefundAmount, refundFails, "", "Refund fails"},
	{TriggerRefundAmount, refundTimeoutSuccess, "", "Refund times out after acceptance -> unknown -> succeeded"},
	{TriggerRefundAmount, refundReversed, "", "Refund succeeds then is reversed"},
	{TriggerHeader, HeaderScenario, "", "Overrides magic values with a named scenario"},
	{TriggerProfile, "emulate", "", "Status vocabulary and webhook shape of a provider family"},
	{TriggerProfile, "emulate=" + FamilyRazorpay, "", "razorpay-like status vocabulary and webhook shape"},
	{TriggerProfile, "emulate=" + FamilyCashfree, "", "cashfree-like status vocabulary and webhook shape"},
	{TriggerProfile, "emulate=" + FamilyStripe, "", "stripe-like status vocabulary and webhook shape"},
	{TriggerProfile, "emulate=" + FamilyAdyen, "", "adyen-like status vocabulary and webhook shape"},
	{TriggerProfile, "emulate=" + FamilyPayU, "", "payu-like status vocabulary and webhook shape"},
	{TriggerProfile, "idempotency=none", "", "A repeated reference creates a second provider payment"},
	{TriggerProfile, "idempotency=weak", "", "A repeated reference is rejected (409) without the original result"},
	{TriggerProfile, "idempotency=strong", "", "A repeated reference returns the original result"},
	{TriggerProfile, "status_by_reference=false", "", "Status inquiry needs the provider payment id"},
	{TriggerProfile, "visibility_delay", "", "New payments stay invisible to status inquiry for this long"},
	{TriggerProfile, "webhook_delay", "", "Webhooks are sent this long (or a range) after the change"},
	{TriggerProfile, "webhook_duplicate_rate", "", "Share of webhooks sent twice"},
	{TriggerProfile, "webhook_reorder_rate", "", "Share of final webhooks followed by a stale processing one"},
	{TriggerProfile, "error_rate_5xx", "", "Share of payment creations answered 503 (not processed)"},
	{TriggerProfile, "latency_p50", "", "Typical response latency"},
	{TriggerProfile, "latency_p99", "", "Tail response latency (1% of calls)"},
}

// MagicValues returns a copy of the magic-value table (12.2.2) and the profile settings
// (12.2.3).
func MagicValues() []MagicValue {
	return append([]MagicValue(nil), magicValues...)
}

// Named scenarios for the PayMesh-Sandbox-Scenario header; the two-digit code is accepted too.
var scenarioNames = func() map[string]string {
	m := map[string]string{}
	for _, v := range magicValues {
		if v.Name != "" {
			m[v.Name] = v.Value
		}
	}
	return m
}()
