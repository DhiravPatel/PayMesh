package recon

import (
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/metrics"
)

// itemsTotal counts items when their run completes: a run that is resumed writes its items again.
var itemsTotal = metrics.Default.NewCounterVec(metrics.ReconciliationItemsTotal, "Reconciliation items of completed runs, by outcome.", "outcome")

// Prometheus sees no increase in a series that starts at 1, and alerts watch the rare outcomes.
func init() {
	for _, o := range []string{OutcomeMatched, OutcomeMissingInPayMesh, OutcomeMissingAtProvider, OutcomeStatusMismatch,
		OutcomeAmountMismatch, OutcomeCurrencyMismatch, OutcomeDuplicate, OutcomeRefundMismatch, OutcomeFeeMismatch,
		OutcomeUnsettledOverdue, OutcomeSettlementMismatch, OutcomeBankMissing} {
		itemsTotal.With(o)
	}
}

// countItems counts the items of a run once tx, which completes it, has committed.
func countItems(tx db.Tx, sum *Summary) {
	db.AfterCommit(tx, func() {
		for outcome, n := range sum.Counts {
			itemsTotal.With(outcome).Add(float64(n))
		}
	})
}
