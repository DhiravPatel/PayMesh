package adaptersdk

import "reflect"

// Dynamic is implemented by a Provider whose optional interfaces are known only at run time: the
// core's proxy for an out-of-process plugin (05 §5.6) has every optional method, and the plugin
// says in its handshake which of them it really implements. Built-in adapters do not implement it.
type Dynamic interface {
	// Implements reports whether the optional interface of this name (as Go names it, e.g.
	// "Capturer") is really implemented.
	Implements(iface string) bool
}

// Optional returns p as the optional interface T (Capturer, MandateProvider and so on) and whether
// p implements it. The core MUST use it rather than a type assertion: an assertion is always true
// for a plugin proxy.
func Optional[T any](p Provider) (T, bool) {
	var zero T
	t, ok := p.(T)
	if !ok {
		return zero, false
	}
	if d, isDynamic := p.(Dynamic); isDynamic && !d.Implements(reflect.TypeFor[T]().Name()) {
		return zero, false
	}
	return t, true
}

// OptionalInterfaces names every optional interface of the contract, as Dynamic.Implements takes
// them. ManifestProvider is not one: every plugin has a manifest.
var OptionalInterfaces = []string{"Capturer", "Voider", "Canceller", "MandateProvider", "SettlementReporter",
	"TransactionLister", "DisputeProvider", "DisputeAccepter", "DisputeLister", "MethodRemover", "HealthProber",
	"DefenseReasoner", "ReportFetcher"}
