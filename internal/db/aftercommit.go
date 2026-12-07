package db

import "log/slog"

// hookTx is the transaction handed to callbacks, with the functions to run once it has
// committed. Every attempt of a retried transaction gets its own, so what an attempt that was
// rolled back registered is forgotten.
type hookTx struct {
	Tx
	after []func()
}

// AfterCommit runs fn once tx has committed: never when it rolls back, and once when a
// serialization failure makes the transaction run again. Metrics use it, so that a counter only
// counts what happened. fn runs on the caller's goroutine: it must be quick, must not use tx and
// cannot fail the operation (a panic is logged). When the connection is lost during COMMIT the
// outcome is unknown and fn does not run. A tx that does not come from Tenant, TenantRead or System
// has no commit to wait for, and fn is dropped.
func AfterCommit(tx Tx, fn func()) {
	if h, ok := tx.(*hookTx); ok {
		h.after = append(h.after, fn)
	}
}

func (h *hookTx) committed() {
	for _, fn := range h.after {
		runHook(fn)
	}
}

func runHook(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("after-commit hook panicked", "panic", r)
		}
	}()
	fn()
}
