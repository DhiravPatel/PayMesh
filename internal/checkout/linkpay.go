package checkout

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/payments"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// Payment link events (07 §7.2.4).
const (
	EvLinkPaid      = "payment_link.paid"      // a payment of the link succeeded (data.payment)
	EvLinkCompleted = "payment_link.completed" // it takes no more payments: max_uses reached, or paid in full
	EvLinkExpired   = "payment_link.expired"
)

// referenceRe is the merchant's own reference of a link: printable ASCII without spaces, like an
// invoice number.
var referenceRe = regexp.MustCompile(`^[\x21-\x7E]{1,64}$`)

func checkReference(ref string) error {
	if ref == "" {
		return nil
	}
	if !referenceRe.MatchString(ref) {
		return apierr.Invalid("reference", "reference must be 1 to 64 printable characters without spaces")
	}
	if sdk.ContainsPAN(ref) {
		return apierr.New("invalid_request", "card numbers must not be sent to PayMesh")
	}
	return nil
}

// checkPartial validates a link paid in parts. Such a link has one payer and one total, so it is
// not combined with max_uses.
func checkPartial(accept bool, minPart *int64, maxUses *int, amount int64) error {
	if !accept {
		if minPart != nil {
			return apierr.Invalid("min_partial_amount", "min_partial_amount needs accept_partial")
		}
		return nil
	}
	if maxUses != nil {
		return apierr.Invalid("max_uses", "a payment link paid in parts cannot have max_uses: it completes when its amount is paid")
	}
	if minPart != nil && (*minPart < 1 || *minPart > amount) {
		return apierr.Invalid("min_partial_amount", "min_partial_amount must be between 1 and the link's amount")
	}
	return nil
}

// Amount types of a payment link.
const (
	AmountFixed          = "fixed"
	AmountCustomerChoice = "customer_choice"
	maxPresets           = 4
)

// checkChoice validates a link whose customer chooses the amount: amount is the suggestion and lies
// within min_amount and max_amount, as every preset does. It returns the presets sorted. Bounds and
// presets need customer_choice, which does not combine with payment in parts.
func checkChoice(typ string, amount int64, minA, maxA *int64, presets []int64, partial bool) ([]int64, error) {
	switch typ {
	case AmountFixed:
		if minA != nil || maxA != nil || len(presets) > 0 {
			param := "presets"
			if minA != nil {
				param = "min_amount"
			} else if maxA != nil {
				param = "max_amount"
			}
			return nil, apierr.Invalid(param, "%s needs amount_type customer_choice", param)
		}
		return nil, nil
	case AmountCustomerChoice:
	default:
		return nil, apierr.Invalid("amount_type", "amount_type must be fixed or customer_choice")
	}
	if partial {
		return nil, apierr.Invalid("accept_partial", "a link whose customer chooses the amount cannot also be paid in parts")
	}
	for name, v := range map[string]*int64{"min_amount": minA, "max_amount": maxA} {
		if v != nil && (*v < 1 || sdk.ValidateAmount(*v) != nil) {
			return nil, apierr.Invalid(name, "%s must be a positive integer in minor units", name)
		}
	}
	if minA != nil && maxA != nil && *minA > *maxA {
		return nil, apierr.Invalid("min_amount", "min_amount must not be more than max_amount")
	}
	inBounds := func(v int64) bool { return (minA == nil || v >= *minA) && (maxA == nil || v <= *maxA) }
	if !inBounds(amount) {
		return nil, apierr.Invalid("amount", "the suggested amount must lie within min_amount and max_amount")
	}
	if len(presets) > maxPresets {
		return nil, apierr.Invalid("presets", "presets may list at most %d amounts", maxPresets)
	}
	out := slices.Clone(presets)
	slices.Sort(out)
	for i, v := range out {
		if v < 1 || sdk.ValidateAmount(v) != nil || !inBounds(v) {
			return nil, apierr.Invalid("presets", "each preset must be a positive amount within min_amount and max_amount")
		}
		if i > 0 && out[i-1] == v {
			return nil, apierr.Invalid("presets", "presets lists %d twice", v)
		}
	}
	return out, nil
}

// choiceAmount checks the amount a customer chose for a link of amount type customer_choice.
func choiceAmount(l *link, amount int64) error {
	switch {
	case amount <= 0:
		return linkAmountError("Enter the amount you want to pay.")
	case l.MinAmount != nil && amount < *l.MinAmount:
		return linkAmountError("Pay at least " + formatAmount(*l.MinAmount, l.Currency) + ".")
	case l.MaxAmount != nil && amount > *l.MaxAmount:
		return linkAmountError("You can pay at most " + formatAmount(*l.MaxAmount, l.Currency) + ".")
	case sdk.ValidateAmount(amount) != nil:
		return linkAmountError("This amount is too large.")
	}
	return nil
}

// ---------------- the amount a customer pays ----------------

// partialAmount checks the amount a customer chose on the page of a link paid in parts: at least
// min_partial_amount (unless it is what is left), at most what is due. It is checked again, with
// the payments in flight, when the payment starts (reserveLinkAmount).
func partialAmount(l *link, amount int64) error {
	due := l.due()
	switch {
	case amount <= 0:
		return linkAmountError("Enter the amount you want to pay.")
	case amount > due:
		return linkAmountError("You can pay at most " + formatAmount(due, l.Currency) + ".")
	case l.MinPartial != nil && amount < *l.MinPartial && amount != due:
		return linkAmountError(fmt.Sprintf("Pay at least %s, or the %s that is left.", formatAmount(*l.MinPartial, l.Currency), formatAmount(due, l.Currency)))
	}
	return nil
}

// linkAmountError is shown on the link page above the amount field.
type linkAmountError string

func (e linkAmountError) Error() string { return string(e) }

// reserve holds what session cs is about to pay for: the amount of a link paid in parts, the stock of
// a payment page's items.
func (s *Service) reserve(ctx context.Context, sc db.Scope, cs *session) error {
	if err := s.reserveLinkAmount(ctx, sc, cs); err != nil {
		return err
	}
	return s.reservePageStock(ctx, sc, cs)
}

// reserveLinkAmount holds the amount of session cs on its link, which is paid in parts, before its
// payment starts. The link row is locked, so two customers paying at once cannot pay more than is
// due between them: what is paid plus what other open sessions hold must leave room for this one.
// A session holds its amount until its payment fails (onPayment) or it closes; a session whose
// process died between this and the payment holds it until the session expires.
func (s *Service) reserveLinkAmount(ctx context.Context, sc db.Scope, cs *session) error {
	if cs.PaymentLinkID == "" {
		return nil
	}
	return s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		// Only links paid in parts are locked: payments of the others need not wait for each other.
		var partial bool
		if err := tx.QueryRow(ctx, `SELECT accept_partial FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			cs.PaymentLinkID, sc.TenantID, sc.Environment).Scan(&partial); err != nil || !partial {
			if errors.Is(err, pgx.ErrNoRows) {
				return apierr.New("checkout_session_closed", "the payment link of this checkout session no longer accepts payments")
			}
			return err
		}
		// The session row first, then the link row: the order of the payment hook (onPayment holds
		// the session when countLinkPayment locks the link). The other order deadlocks with a late
		// success of the session's earlier payment.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM checkout_sessions WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR NO KEY UPDATE`,
			cs.ID, sc.TenantID, sc.Environment); err != nil {
			return err
		}
		l, err := scanLink(tx.QueryRow(ctx, `SELECT `+linkCols+` FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR NO KEY UPDATE`,
			cs.PaymentLinkID, sc.TenantID, sc.Environment))
		if errors.Is(err, db.ErrNotFound) {
			return apierr.New("checkout_session_closed", "the payment link of this checkout session no longer accepts payments")
		}
		if err != nil || !l.AcceptPartial {
			return err
		}
		var held int64
		var mine bool
		// Held: open sessions whose payment runs, and completed ones whose payment is authorized but
		// not captured yet (countLinkPayment counts it only then).
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(cs.amount) FILTER (WHERE cs.id <> $4), 0), coalesce(bool_or(cs.id = $4), false)
			FROM checkout_sessions cs WHERE cs.tenant_id = $1 AND cs.environment = $2 AND cs.payment_link_id = $3
			AND (cs.status = 'open' AND cs.link_reserved
				OR cs.status = 'complete' AND EXISTS (SELECT 1 FROM payments p WHERE p.id = cs.payment_id AND p.tenant_id = $1 AND p.status = 'authorized')
					AND NOT EXISTS (SELECT 1 FROM payment_link_payments lp WHERE lp.payment_id = cs.payment_id))`,
			sc.TenantID, sc.Environment, l.ID, cs.ID).Scan(&held, &mine); err != nil {
			return err
		}
		if mine {
			return nil
		}
		if left := l.due() - held; cs.Amount > left {
			if left <= 0 {
				return apierr.New("checkout_session_closed", "other payments of this payment link are in progress for what is still due; wait for them to finish")
			}
			return apierr.Invalid("amount", "only %s of this payment link can still be paid while other payments are in progress; open the link again to pay less",
				formatAmount(left, l.Currency))
		}
		_, err = tx.Exec(ctx, `UPDATE checkout_sessions SET link_reserved = true WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			cs.ID, sc.TenantID, sc.Environment)
		return err
	})
}

// releaseUnstarted gives back what session cs held when its payment could not be started (Pay
// failed after reserveLinkAmount): unless a payment of the session is running, nothing holds it.
func (s *Service) releaseUnstarted(ctx context.Context, sc db.Scope, cs *session) {
	if cs.PaymentLinkID == "" && cs.PaymentPageID == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if cs.PaymentPageID != "" {
			_, err := tx.Exec(ctx, `UPDATE payment_page_orders o SET reserved = false
				WHERE o.session_id = $1 AND o.tenant_id = $2 AND o.environment = $3 AND o.reserved
				AND NOT EXISTS (SELECT 1 FROM checkout_sessions cs JOIN payments p ON p.id = cs.payment_id AND p.tenant_id = $2
					WHERE cs.id = $1 AND cs.tenant_id = $2
					AND p.status IN ('requires_review','requires_customer_action','processing','authorized','succeeded'))`,
				cs.ID, sc.TenantID, sc.Environment)
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE checkout_sessions cs SET link_reserved = false
			WHERE cs.id = $1 AND cs.tenant_id = $2 AND cs.environment = $3 AND cs.link_reserved
			AND NOT EXISTS (SELECT 1 FROM payments p WHERE p.id = cs.payment_id AND p.tenant_id = $2
				AND p.status IN ('requires_review','requires_customer_action','processing','authorized','succeeded'))`,
			cs.ID, sc.TenantID, sc.Environment)
		return err
	})
	if err != nil {
		s.log.Warn("payment link amount or payment page stock not released", "checkout_session_id", cs.ID, "error", err)
	}
}

// releaseLinkAmount gives back what session cs held after its payment failed: the customer may
// try again in the same session, which then holds it again.
func releaseLinkAmount(ctx context.Context, tx db.Tx, cs *session) error {
	if cs.PaymentLinkID == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE checkout_sessions SET link_reserved = false WHERE id = $1 AND tenant_id = $2 AND environment = $3 AND link_reserved`,
		cs.ID, cs.TenantID, cs.Environment)
	return err
}

// ---------------- counting payments ----------------

// countLinkPayment records a successful payment of a session of link linkID, once: the ledger
// (payment_link_payments) is keyed by payment. It counts a use and adds the amount, completes the
// link when max_uses is reached or a link paid in parts is paid in full, and stops reminders once
// a link with one payer has been paid. A payment that succeeds after its session expired is
// counted too: the money was received. A link that reaches max_uses or is paid in full completes,
// also one that expired or was deactivated meanwhile. It reports whether the link completed now.
func (s *Service) countLinkPayment(ctx context.Context, tx db.Tx, sc db.Scope, linkID string, p *payments.Payment) (bool, error) {
	// Only captured money counts: an authorization can still be voided or expire (P21, P22), and a
	// link paid in parts would then complete without being paid. The hook sees the capture later,
	// when the session is complete, and counts it then.
	if p.Status != sm.PaymentSucceeded {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `INSERT INTO payment_link_payments (payment_id, tenant_id, environment, payment_link_id, amount)
		VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, p.ID, sc.TenantID, sc.Environment, linkID, p.Amount)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	// FOR NO KEY UPDATE, not FOR UPDATE: the ledger row's foreign key has just taken FOR KEY SHARE
	// on the link, which FOR UPDATE conflicts with. Two payments of one link counted at once would
	// each hold KEY SHARE and wait for the other's FOR UPDATE: a deadlock.
	var prev string
	if err := tx.QueryRow(ctx, `SELECT status FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR NO KEY UPDATE`,
		linkID, sc.TenantID, sc.Environment).Scan(&prev); errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	l, err := scanLink(tx.QueryRow(ctx, `UPDATE payment_links SET uses = uses + 1, amount_paid = amount_paid + $4, version = version + 1,
		status = CASE WHEN (max_uses IS NOT NULL AND uses + 1 >= max_uses) OR (accept_partial AND amount_paid + $4 >= amount)
			THEN 'completed' ELSE status END,
		next_reminder_at = CASE WHEN accept_partial AND amount_paid + $4 < amount THEN next_reminder_at END
		WHERE id = $1 AND tenant_id = $2 AND environment = $3 RETURNING `+linkCols, linkID, sc.TenantID, sc.Environment, p.Amount))
	if err != nil {
		return false, err
	}
	if l.AcceptPartial && l.AmountPaid > l.Amount {
		s.log.Warn("payment link paid more than its amount", "payment_link_id", l.ID, "payment_id", p.ID,
			"amount", l.Amount, "amount_paid", l.AmountPaid)
	}
	if err := s.emitLink(ctx, tx, l, EvLinkPaid, map[string]any{"payment": map[string]any{"id": p.ID, "amount": p.Amount}}); err != nil {
		return false, err
	}
	// A link that expired or was deactivated while this payment ran completes too: it is used up
	// (or paid in full), which is final, and an expiry date set later must not reopen it.
	completed := prev != LinkCompleted && l.Status == LinkCompleted
	if completed {
		if err := s.emitLink(ctx, tx, l, EvLinkCompleted, nil); err != nil {
			return false, err
		}
	}
	return completed, nil
}

// emitLink queues an event of link l.
func (s *Service) emitLink(ctx context.Context, tx db.Tx, l *link, typ string, extra map[string]any) error {
	_, err := outbox.Emit(ctx, tx, l.scope(), outbox.Event{Type: typ, ObjectType: "payment_link", ObjectID: l.ID,
		Sequence: int64(l.Version), Object: s.renderLink(l), Extra: extra})
	return err
}
