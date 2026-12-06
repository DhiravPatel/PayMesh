package all

import (
	"github.com/paymesh/paymesh/adapters/adyen"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/stripe"
)

// Global card/APM providers (spec 11.6 Stripe, 11.8 Adyen). Both are experimental.
func init() {
	Register(func() sdk.Provider { return stripe.New() })
	Register(func() sdk.Provider { return adyen.New() })
}
