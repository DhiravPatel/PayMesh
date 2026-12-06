// Package all registers every built-in adapter. The core imports only this package and the
// adapter SDK, never provider packages directly (REQ-ARC-004).
//
// Each adapter group registers itself from its own file with an init function, e.g.
//
//	func init() { Register(func() sdk.Provider { return razorpay.New() }) }
package all

import (
	"sync"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

var (
	mu        sync.Mutex
	factories []func() sdk.Provider
)

// Register adds a built-in adapter factory. Called from init functions.
func Register(f func() sdk.Provider) {
	mu.Lock()
	defer mu.Unlock()
	factories = append(factories, f)
}

// Providers instantiates every registered adapter.
func Providers() []sdk.Provider {
	mu.Lock()
	defer mu.Unlock()
	out := make([]sdk.Provider, 0, len(factories))
	for _, f := range factories {
		out = append(out, f())
	}
	return out
}
