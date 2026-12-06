package all

import (
	"github.com/paymesh/paymesh/adapters/cashfree"
	"github.com/paymesh/paymesh/adapters/payu"
	"github.com/paymesh/paymesh/adapters/phonepe"
	"github.com/paymesh/paymesh/adapters/razorpay"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// India payment providers (spec 11.4, 11.5, 11.7, 11.9). All are maturity "experimental".
func init() {
	Register(func() sdk.Provider { return razorpay.New() })
	Register(func() sdk.Provider { return cashfree.New() })
	Register(func() sdk.Provider { return payu.New() })
	Register(func() sdk.Provider { return phonepe.New() })
}
