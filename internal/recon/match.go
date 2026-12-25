package recon

import (
	"fmt"
	"math/bits"
	"sort"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/routing"
)

// Outcomes (08 §8.7).
const (
	OutcomeMatched            = "matched"
	OutcomeMissingInPayMesh   = "missing_in_paymesh"
	OutcomeMissingAtProvider  = "missing_at_provider"
	OutcomeStatusMismatch     = "status_mismatch"
	OutcomeAmountMismatch     = "amount_mismatch"
	OutcomeCurrencyMismatch   = "currency_mismatch"
	OutcomeDuplicate          = "duplicate"
	OutcomeRefundMismatch     = "refund_mismatch"
	OutcomeFeeMismatch        = "fee_mismatch"
	OutcomeUnsettledOverdue   = "unsettled_overdue"
	OutcomeSettlementMismatch = "settlement_mismatch"
	OutcomeBankMissing        = "bank_missing"
)

// Outcomes lists every outcome in catalogue order.
var Outcomes = []string{OutcomeMatched, OutcomeMissingInPayMesh, OutcomeMissingAtProvider, OutcomeStatusMismatch,
	OutcomeAmountMismatch, OutcomeCurrencyMismatch, OutcomeDuplicate, OutcomeRefundMismatch, OutcomeFeeMismatch,
	OutcomeUnsettledOverdue, OutcomeSettlementMismatch, OutcomeBankMissing}

// Record sources (08 §8.6). Provider report files are imported as provider_txn records: they
// describe the same transactions as the transaction API.
const (
	SourceProviderTxn        = "provider_txn"
	SourceProviderSettlement = "provider_settlement"
)

// Record is a normalized provider record (recon_records row).
type Record struct {
	ID                int64
	Source            string
	SourceKey         string
	Kind              string
	ProviderReference string
	ProviderPaymentID string
	ProviderRefundID  string
	SettlementID      string
	BankReference     string
	Amount            int64
	Currency          string
	Fee, Tax, Net     *int64
	StatusRaw         string
	State             string // normalized attempt state (payments) or refund state (refunds)
	OccurredAt        *time.Time
	SettledAt         *time.Time
}

// Attempt is the PayMesh side of a payment record.
type Attempt struct {
	ID                string
	PaymentID         string
	ConnectionID      string
	ProviderReference string
	ProviderPaymentID string
	Status            string
	Amount            int64
	AmountCaptured    int64
	Currency          string
	Method            string
	CardNetwork       string
	CardType          string
	CardCountry       string
	CompletedAt       *time.Time
}

// Refund is the PayMesh side of a refund record.
type Refund struct {
	ID                string
	PaymentID         string
	AttemptID         string
	ProviderReference string
	ProviderRefundID  string
	Status            string
	Amount            int64
	Currency          string
}

// Index looks PayMesh objects up by the matching keys of 08 §8.7. Keys are scoped to one
// connection by construction (the loader filters by connection).
type Index struct {
	attByRef, attByPID map[string]*Attempt
	rfdByRef, rfdByRID map[string]*Refund
}

// NewIndex indexes attempts and refunds.
func NewIndex(atts []*Attempt, rfds []*Refund) *Index {
	ix := &Index{attByRef: map[string]*Attempt{}, attByPID: map[string]*Attempt{}, rfdByRef: map[string]*Refund{}, rfdByRID: map[string]*Refund{}}
	for _, a := range atts {
		if a.ProviderReference != "" {
			ix.attByRef[a.ProviderReference] = a
		}
		if a.ProviderPaymentID != "" {
			// Several attempts can share a provider payment id only when a provider reuses an order
			// for a retry; prefer the successful one.
			if prev, ok := ix.attByPID[a.ProviderPaymentID]; !ok || (prev.Status != string(sdk.AttemptSucceeded) && a.Status == string(sdk.AttemptSucceeded)) {
				ix.attByPID[a.ProviderPaymentID] = a
			}
		}
	}
	for _, r := range rfds {
		if r.ProviderReference != "" {
			ix.rfdByRef[r.ProviderReference] = r
		}
		if r.ProviderRefundID != "" {
			ix.rfdByRID[r.ProviderRefundID] = r
		}
	}
	return ix
}

// attempt applies key priority: our deterministic reference first, then the provider id.
func (ix *Index) attempt(r *Record) (*Attempt, string) {
	if r.ProviderReference != "" {
		if a, ok := ix.attByRef[r.ProviderReference]; ok {
			return a, "provider_reference"
		}
	}
	if r.ProviderPaymentID != "" {
		if a, ok := ix.attByPID[r.ProviderPaymentID]; ok {
			return a, "provider_payment_id"
		}
	}
	return nil, ""
}

func (ix *Index) refund(r *Record) (*Refund, string) {
	if r.ProviderReference != "" {
		if f, ok := ix.rfdByRef[r.ProviderReference]; ok {
			return f, "provider_reference"
		}
	}
	if r.ProviderRefundID != "" {
		if f, ok := ix.rfdByRID[r.ProviderRefundID]; ok {
			return f, "provider_refund_id"
		}
	}
	return nil, ""
}

// Tolerance bounds acceptable fee drift: |actual − estimated| ≤ Abs + floor(|estimated|×BPS/10000).
// Integer arithmetic only (TST-RCN-005).
type Tolerance struct {
	Abs int64
	BPS int64
}

// Exceeded reports whether actual differs from estimated by more than the tolerance.
func (t Tolerance) Exceeded(actual, estimated int64) bool {
	return absInt(actual-estimated) > t.Abs+mulDivFloor(absInt(estimated), t.BPS, 10000)
}

func absInt(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// mulDivFloor computes floor(a*b/d) for non-negative operands without intermediate overflow.
func mulDivFloor(a, b, d int64) int64 {
	if a <= 0 || b <= 0 || d <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	if hi >= uint64(d) {
		return 1<<63 - 1
	}
	q, _ := bits.Div64(hi, lo, uint64(d))
	if q > 1<<63-1 {
		return 1<<63 - 1
	}
	return int64(q)
}

// Action is an automatic resolution through the state machine (08 §8.8 step 5).
type Action struct {
	Kind    string // payment | refund
	State   string // target state reported by the provider
	Attempt *Attempt
	Refund  *Refund
	Record  *Record
}

// Result is one classified reconciliation item before persistence.
type Result struct {
	Outcome          string
	Subject          string
	Records          []*Record
	Attempt          *Attempt
	Refund           *Refund
	Reason           string
	AmountDifference *int64
	// Amount is the amount the item is about (summary amounts by outcome).
	Amount       int64
	Currency     string
	Method       string
	ActualFee    *int64
	EstimatedFee *int64
	// Auto is applied only by provider_api runs; a file run asks the provider instead.
	Auto *Action
	// AutoResolved and AutoError record the outcome of applying Auto.
	AutoResolved bool
	AutoError    string
}

// Matcher classifies provider records against PayMesh records.
type Matcher struct {
	Fees      []routing.FeeRule
	Tolerance Tolerance
	// SettlementReported is true when the source reports settlement data at all; only then can a
	// captured transaction without settlement data be overdue.
	SettlementReported bool
	// Settled holds provider payment ids that appear in a settlement report.
	Settled        map[string]bool
	UnsettledAfter time.Duration
	// FromPayouts: the records are the transactions of payouts. One payment can have several, in
	// one payout or in different ones.
	FromPayouts bool
	Now         time.Time
}

// stateClass groups attempt states for comparison: provider reports never distinguish
// failed/expired/cancelled reliably, and in-flight states are all "pending".
func stateClass(s string) string {
	switch sdk.AttemptState(s) {
	case sdk.AttemptSucceeded:
		return "success"
	case sdk.AttemptAuthorized:
		return "authorized"
	case sdk.AttemptFailed, sdk.AttemptExpired, sdk.AttemptCancelled:
		return "failure"
	case "":
		return ""
	}
	return "pending"
}

func refundClass(s string) string {
	switch sdk.RefundState(s) {
	case sdk.RefundSucceeded:
		return "success"
	case sdk.RefundFailed, sdk.RefundCancelled:
		return "failure"
	case "":
		return ""
	}
	return "pending"
}

// Match classifies transaction records (payments and refunds). Records of other kinds
// (chargebacks, fees, adjustments, payouts) are not matched individually and produce no result.
func (m *Matcher) Match(recs []*Record, ix *Index) []Result {
	var out []Result
	payGroups := map[string][]*Record{}
	var payOrder []string
	rfdGroups := map[string][]*Record{}
	var rfdOrder []string
	for _, r := range recs {
		switch sdk.TxnKind(r.Kind) {
		case sdk.TxnPayment:
			a, _ := ix.attempt(r)
			if a == nil {
				out = append(out, m.unmatched(r, "payment"))
				continue
			}
			if _, ok := payGroups[a.ID]; !ok {
				payOrder = append(payOrder, a.ID)
			}
			payGroups[a.ID] = append(payGroups[a.ID], r)
		case sdk.TxnRefund:
			f, _ := ix.refund(r)
			if f == nil {
				out = append(out, m.unmatched(r, "refund"))
				continue
			}
			if _, ok := rfdGroups[f.ID]; !ok {
				rfdOrder = append(rfdOrder, f.ID)
			}
			rfdGroups[f.ID] = append(rfdGroups[f.ID], r)
		}
	}
	for _, id := range payOrder {
		group := payGroups[id]
		a, _ := ix.attempt(group[0])
		out = append(out, m.matchPayment(a, group))
	}
	for _, id := range rfdOrder {
		group := rfdGroups[id]
		f, _ := ix.refund(group[0])
		out = append(out, m.matchRefund(f, group))
	}
	return out
}

func (m *Matcher) unmatched(r *Record, kind string) Result {
	return Result{Outcome: OutcomeMissingInPayMesh, Subject: fmt.Sprintf("rec:%d", r.ID), Records: []*Record{r},
		Amount: r.Amount, Currency: r.Currency,
		Reason: "the provider reports a " + kind + " that no PayMesh " + kind + " on this connection references"}
}

// expectedAmount is what the provider should report for an attempt.
func expectedAmount(a *Attempt) int64 {
	if a.AmountCaptured > 0 {
		return a.AmountCaptured
	}
	return a.Amount
}

func (m *Matcher) matchPayment(a *Attempt, group []*Record) Result {
	res := Result{Subject: "att:" + a.ID, Attempt: a, Method: a.Method, Currency: a.Currency}
	all := group
	if m.FromPayouts {
		var total int64
		if group, total = m.paidOut(a, group); total > expectedAmount(a) && len(all) > 1 {
			d := total - expectedAmount(a)
			res.Outcome, res.Records, res.Amount, res.AmountDifference = OutcomeDuplicate, all, total, &d
			res.Reason = fmt.Sprintf("payouts contain %d for this payment, PayMesh captured %d", total, expectedAmount(a))
			return res
		}
	}
	// Several provider transactions for one attempt: a duplicate only when more than one of them
	// succeeded (a failed try followed by a success on the same order is normal).
	var successes []*Record
	for _, r := range group {
		if stateClass(r.State) == "success" || r.State == "" {
			successes = append(successes, r)
		}
	}
	if len(successes) > 1 {
		res.Outcome, res.Records = OutcomeDuplicate, group
		var total int64
		for _, r := range successes {
			total += r.Amount
		}
		res.Amount = total
		res.Reason = fmt.Sprintf("the provider reports %d successful transactions for one attempt", len(successes))
		return res
	}
	var r *Record
	if len(successes) == 1 {
		r = successes[0]
	} else {
		// Prefer the most recent report when every record is a non-success.
		sort.SliceStable(group, func(i, j int) bool { return timeOr(group[i].OccurredAt).After(timeOr(group[j].OccurredAt)) })
		r = group[0]
	}
	res.Records = []*Record{r}
	if m.FromPayouts {
		res.Records = all
	}
	res.Amount = r.Amount
	pc, mc := stateClass(r.State), stateClass(a.Status)
	switch {
	case !strings.EqualFold(r.Currency, a.Currency):
		res.Outcome = OutcomeCurrencyMismatch
		res.Reason = fmt.Sprintf("provider currency %s, PayMesh currency %s", r.Currency, a.Currency)
		return res
	case pc != "failure" && pc != "pending" && r.Amount != expectedAmount(a):
		d := r.Amount - expectedAmount(a)
		res.Outcome, res.AmountDifference = OutcomeAmountMismatch, &d
		res.Reason = fmt.Sprintf("provider amount %d, PayMesh amount %d", r.Amount, expectedAmount(a))
		return res
	case pc != "" && pc != mc:
		res.Outcome = OutcomeStatusMismatch
		res.Reason = fmt.Sprintf("provider state %s, PayMesh attempt state %s", r.State, a.Status)
		// Auto-resolvable (08 §8.7): a verified provider outcome for an attempt PayMesh has not
		// settled yet (unknown, processing, ...) or a late success after a failure. A provider
		// failure for a PayMesh success is never auto-resolved.
		if (mc == "pending" && pc != "pending") || (pc == "success" && mc == "failure") {
			res.Auto = &Action{Kind: "payment", State: r.State, Attempt: a, Record: r}
		}
		return res
	}
	res.Outcome = OutcomeMatched
	if pc == "success" || (pc == "" && mc == "success") {
		if r.Fee != nil {
			actual := *r.Fee
			if r.Tax != nil {
				actual += *r.Tax
			}
			res.ActualFee = &actual
			est, ok := routing.EstimateFee(m.Fees, routing.Context{Amount: r.Amount, Currency: a.Currency,
				MethodType: sdk.MethodType(a.Method), CardNetwork: a.CardNetwork, CardType: a.CardType, CardCountry: a.CardCountry})
			if ok {
				res.EstimatedFee = &est
				if m.Tolerance.Exceeded(actual, est) {
					d := actual - est
					res.Outcome, res.AmountDifference = OutcomeFeeMismatch, &d
					res.Reason = fmt.Sprintf("actual fee %d, estimated fee %d (from the connection's fee schedule)", actual, est)
					return res
				}
			}
		}
		if m.SettlementReported && r.SettledAt == nil && r.SettlementID == "" && !m.Settled[r.ProviderPaymentID] &&
			r.OccurredAt != nil && m.UnsettledAfter > 0 && m.Now.Sub(*r.OccurredAt) > m.UnsettledAfter {
			res.Outcome = OutcomeUnsettledOverdue
			res.Reason = fmt.Sprintf("captured %s and not settled after %d days", r.OccurredAt.UTC().Format(time.DateOnly),
				int(m.UnsettledAfter.Hours()/24))
		}
	}
	return res
}

// paidOut adds up what payouts contain for one attempt. While the rest can still be on its way,
// a part counts as the whole.
func (m *Matcher) paidOut(a *Attempt, group []*Record) ([]*Record, int64) {
	sum := *group[0]
	if sum.State == "" {
		sum.State = string(sdk.AttemptSucceeded)
	}
	add := func(dst **int64, v *int64) {
		if *dst == nil || v == nil {
			*dst = nil // one part without a fee: the total is unknown
			return
		}
		t := **dst + *v
		*dst = &t
	}
	for _, r := range group[1:] {
		sum.Amount += r.Amount
		add(&sum.Fee, r.Fee)
		add(&sum.Tax, r.Tax)
		add(&sum.Net, r.Net)
	}
	total := sum.Amount
	if total < expectedAmount(a) && a.CompletedAt != nil && m.Now.Sub(*a.CompletedAt) <= m.UnsettledAfter {
		sum.Amount, sum.Fee = expectedAmount(a), nil
	}
	return []*Record{&sum}, total
}

func (m *Matcher) matchRefund(f *Refund, group []*Record) Result {
	res := Result{Subject: "rfd:" + f.ID, Refund: f, Currency: f.Currency}
	var successes []*Record
	for _, r := range group {
		if refundClass(r.State) == "success" || r.State == "" {
			successes = append(successes, r)
		}
	}
	if len(successes) > 1 {
		res.Outcome, res.Records = OutcomeDuplicate, group
		for _, r := range successes {
			res.Amount += r.Amount
		}
		res.Reason = fmt.Sprintf("the provider reports %d successful refunds for one PayMesh refund", len(successes))
		return res
	}
	r := group[0]
	if len(successes) == 1 {
		r = successes[0]
	}
	res.Records = []*Record{r}
	res.Amount = r.Amount
	pc, mc := refundClass(r.State), refundClass(f.Status)
	var reasons []string
	if !strings.EqualFold(r.Currency, f.Currency) {
		reasons = append(reasons, fmt.Sprintf("provider currency %s, PayMesh currency %s", r.Currency, f.Currency))
	}
	if r.Amount != f.Amount {
		d := r.Amount - f.Amount
		res.AmountDifference = &d
		reasons = append(reasons, fmt.Sprintf("provider amount %d, PayMesh amount %d", r.Amount, f.Amount))
	}
	if pc != "" && pc != mc {
		reasons = append(reasons, fmt.Sprintf("provider state %s, PayMesh refund state %s", r.State, f.Status))
	}
	if len(reasons) == 0 {
		res.Outcome = OutcomeMatched
		return res
	}
	res.Outcome, res.Reason = OutcomeRefundMismatch, strings.Join(reasons, "; ")
	// Partly auto-resolvable: only a final provider state for a refund PayMesh still considers
	// in flight, with matching amount and currency.
	if len(reasons) == 1 && res.AmountDifference == nil && strings.EqualFold(r.Currency, f.Currency) && mc == "pending" && (pc == "success" || pc == "failure") {
		res.Auto = &Action{Kind: "refund", State: r.State, Refund: f, Record: r}
	}
	return res
}

// CheckSettlements compares each payout's net with the sum of its items' net (08 §8.7
// settlement_mismatch). items maps settlement id → item records.
func CheckSettlements(payouts []*Record, items map[string][]*Record) []Result {
	var out []Result
	for _, p := range payouts {
		res := Result{Subject: fmt.Sprintf("rec:%d", p.ID), Records: []*Record{p}, Amount: p.Amount, Currency: p.Currency}
		its := items[p.SettlementID]
		var sum int64
		for _, it := range its {
			if it.Net != nil {
				sum += *it.Net
			} else {
				sum += signedAmount(it)
			}
		}
		net := p.Amount
		if p.Net != nil {
			net = *p.Net
		}
		// An instant payout has a price of its own, which is on none of the items.
		cost := int64(0)
		for _, v := range []*int64{p.Fee, p.Tax} {
			if v != nil {
				cost += *v
			}
		}
		if len(its) > 0 && sum != net && sum != net+cost {
			d := net - sum
			res.Outcome, res.AmountDifference = OutcomeSettlementMismatch, &d
			res.Reason = fmt.Sprintf("settlement net %d, sum of %d items %d", net, len(its), sum)
		} else {
			res.Outcome = OutcomeMatched
		}
		out = append(out, res)
	}
	return out
}

// signedAmount is the contribution of an item without a reported net: money out of the
// merchant balance counts negative.
func signedAmount(r *Record) int64 {
	switch sdk.TxnKind(r.Kind) {
	case sdk.TxnRefund, sdk.TxnChargeback, sdk.TxnFee, sdk.TxnTax:
		return -r.Amount
	}
	return r.Amount
}

// MissingAtProvider classifies PayMesh successes that no provider record references. Successes
// newer than after are skipped (reported as pending) because provider reports lag (08 §8.7:
// wait two report cycles).
func MissingAtProvider(atts []*Attempt, now time.Time, after time.Duration) (out []Result, pending int) {
	for _, a := range atts {
		if a.CompletedAt != nil && now.Sub(*a.CompletedAt) < after {
			pending++
			continue
		}
		out = append(out, Result{Outcome: OutcomeMissingAtProvider, Subject: "att:" + a.ID, Attempt: a,
			Amount: expectedAmount(a), Currency: a.Currency, Method: a.Method,
			Reason: "PayMesh recorded a success that the provider does not report"})
	}
	return out, pending
}

// NotPaidOut classifies PayMesh successes that no payout contains, for providers that only report
// payouts. They are overdue after the connection's settlement time.
func NotPaidOut(atts []*Attempt, now time.Time, after time.Duration) ([]Result, int) {
	out, pending := MissingAtProvider(atts, now, after)
	for i := range out {
		out[i].Outcome = OutcomeUnsettledOverdue
		out[i].Reason = fmt.Sprintf("captured %s and in no payout after %d days", out[i].Attempt.CompletedAt.UTC().Format(time.DateOnly), int(after.Hours()/24))
	}
	return out, pending
}

func timeOr(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// NormalizePaymentState maps raw provider/report statuses to attempt states (CSV imports).
func NormalizePaymentState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "succeeded", "success", "successful", "captured", "paid", "settled", "completed", "complete", "processed":
		return string(sdk.AttemptSucceeded)
	case "authorized", "authorised", "auth":
		return string(sdk.AttemptAuthorized)
	case "failed", "failure", "declined", "rejected", "error":
		return string(sdk.AttemptFailed)
	case "cancelled", "canceled", "voided", "void":
		return string(sdk.AttemptCancelled)
	case "expired":
		return string(sdk.AttemptExpired)
	case "pending", "processing", "created", "initiated":
		return string(sdk.AttemptProcessing)
	}
	return ""
}

// NormalizeRefundState maps raw statuses to refund states.
func NormalizeRefundState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "succeeded", "success", "successful", "processed", "refunded", "completed", "complete", "settled":
		return string(sdk.RefundSucceeded)
	case "failed", "failure", "rejected", "declined", "reversed":
		return string(sdk.RefundFailed)
	case "cancelled", "canceled":
		return string(sdk.RefundCancelled)
	case "pending", "processing", "created", "initiated":
		return string(sdk.RefundProcessing)
	}
	return ""
}
