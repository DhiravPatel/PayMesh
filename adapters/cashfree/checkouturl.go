package cashfree

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// checkoutHosts are the hosts a hosted_checkout_url may point at: Cashfree's own, by environment.
// The API hosts are those of baseURLTest / baseURLLive; payments(-test).cashfree.com serve
// Cashfree's hosted order page [Unverified]. A test connection cannot redirect to production
// and the other way round.
var checkoutHosts = map[sdk.Environment][]string{
	sdk.EnvTest: {"sandbox.cashfree.com", "payments-test.cashfree.com"},
	sdk.EnvLive: {"api.cashfree.com", "payments.cashfree.com"},
}

// CheckHostedCheckoutURL checks a hosted_checkout_url template: an https URL on one of
// Cashfree's hosts for env, with no user info or port, containing {payment_session_id}. Every
// customer of the connection is redirected there, so any other host (a phishing page) is refused.
func CheckHostedCheckoutURL(env sdk.Environment, tmpl string) error {
	if !strings.Contains(tmpl, "{payment_session_id}") {
		return fmt.Errorf("hosted_checkout_url must contain {payment_session_id}")
	}
	u, err := url.Parse(strings.ReplaceAll(tmpl, "{payment_session_id}", "session"))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" {
		return fmt.Errorf("hosted_checkout_url must be an https URL without user info or port")
	}
	hosts := checkoutHosts[env]
	if env != sdk.EnvLive {
		hosts = checkoutHosts[sdk.EnvTest]
	}
	if !slices.Contains(hosts, strings.ToLower(u.Hostname())) {
		return fmt.Errorf("hosted_checkout_url must be on one of Cashfree's hosts for this environment: %s", strings.Join(hosts, ", "))
	}
	return nil
}

// CheckSettings checks setting values beyond the settings schema (connections create and
// update call it): it returns a message for each invalid setting.
func (a *Adapter) CheckSettings(conn sdk.Connection) map[string]string {
	if tmpl, ok := conn.Settings["hosted_checkout_url"]; ok && tmpl != "" {
		if err := CheckHostedCheckoutURL(conn.Environment, tmpl); err != nil {
			return map[string]string{"hosted_checkout_url": err.Error()}
		}
	}
	return nil
}
