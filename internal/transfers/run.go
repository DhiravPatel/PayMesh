package transfers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/registry"
)

// JobCheck is the minute job that finds transfers and reversals whose answer was lost, and reads pending
// transfers until they are processed or failed.
const JobCheck = "transfers.check"

const (
	checkBatch  = 100
	checkBudget = 40 * time.Second
	checkLease  = 5 * time.Minute
	neverSeen   = "the provider never confirmed it: check the provider's dashboard before trying again"
	// codeUnconfirmed: failed because the provider never showed it; a later sighting at the provider wins.
	codeUnconfirmed = "provider_unconfirmed"
	// resendWindow bounds how long a lost request is sent again to an idempotent provider: well within the time
	// it keeps an idempotency key, so a late repeat is never taken as a new request.
	resendWindow = 30 * time.Minute
)

// ErrUnmatched: a provider event about a transfer PayMesh does not know.
var ErrUnmatched = errors.New("transfers: no such transfer")

// Register installs the job.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobCheck, time.Minute, func(ctx context.Context, _ *jobs.Job) error { return s.Check(ctx) })
	r.Every(jobs.Cron{Kind: JobCheck, Interval: time.Minute})
}

// rank orders transfer states: a state never goes back.
var rank = map[string]int{StatusCreating: 0, sdk.TransferPending: 1, sdk.TransferProcessed: 2, sdk.TransferPartiallyReversed: 3,
	sdk.TransferReversed: 4}

// observe applies the provider's view of a transfer inside tx and sends the event of a new state.
func (s *Service) observe(ctx context.Context, tx db.Tx, t *transfer, obs sdk.TransferObservation) error {
	cur, err := scanTransfer(tx.QueryRow(ctx, `SELECT `+transferCols+` FROM transfers WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, t.ID, t.TenantID))
	if err != nil {
		return err
	}
	status := cur.Status
	switch obs.State {
	case sdk.TransferFailed:
		if cur.Status == StatusCreating || cur.Status == sdk.TransferPending {
			status = sdk.TransferFailed
		}
	case StatusCreating, sdk.TransferPending, sdk.TransferProcessed, sdk.TransferPartiallyReversed, sdk.TransferReversed:
		switch {
		case cur.Status == sdk.TransferFailed && cur.FailureCode == codeUnconfirmed && obs.State != StatusCreating:
			// PayMesh gave up looking, but the provider made it after all: the money moved.
			status = obs.State
		case cur.Status != sdk.TransferFailed && rank[obs.State] > rank[cur.Status]:
			status = obs.State
		}
	}
	reversed := min(max(cur.AmountReversed, obs.AmountReversed), cur.Amount)
	if rank[status] >= rank[sdk.TransferProcessed] && status != sdk.TransferFailed && reversed > 0 {
		status = sdk.TransferPartiallyReversed
		if reversed == cur.Amount {
			status = sdk.TransferReversed
		}
	}
	code, msg := cur.FailureCode, cur.FailureMessage
	if status != sdk.TransferFailed {
		code, msg = "", ""
	}
	if status == sdk.TransferFailed && obs.Failure != nil {
		code, msg = string(obs.Failure.Code), obs.Failure.Message
		if code == "" {
			code = "provider_failed"
		}
	}
	now := s.now()
	var check *time.Time
	switch status {
	case StatusCreating:
		check = cur.CheckAt
	case sdk.TransferPending:
		at := now.Add(pendingEvery)
		check = &at
	}
	processed := cur.ProcessedAt
	if processed == nil && rank[status] >= rank[sdk.TransferProcessed] && status != sdk.TransferFailed {
		at := obs.ObservedAt
		if at.IsZero() {
			at = now
		}
		processed = &at
	}
	pid := cur.ProviderTransferID
	if pid == "" {
		pid = obs.ProviderTransferID
	}
	fresh, err := scanTransfer(tx.QueryRow(ctx, `UPDATE transfers SET provider_transfer_id = NULLIF($3,''), status = $4, amount_reversed = $5,
		on_hold = $6, hold_until = $7, settlement_status = NULLIF($8,''), failure_code = NULLIF($9,''), failure_message = NULLIF($10,''),
		check_at = $11, processed_at = $12, version = version + 1 WHERE id = $1 AND tenant_id = $2 RETURNING `+transferCols,
		cur.ID, cur.TenantID, pid, status, reversed, obs.OnHold, obs.HoldUntil, obs.SettlementStatus, code, msg, check, processed))
	if err != nil {
		return err
	}
	*t = *fresh
	if status == cur.Status && reversed == cur.AmountReversed {
		return nil
	}
	switch {
	case status == sdk.TransferProcessed && cur.Status != sdk.TransferProcessed:
		return emit(ctx, tx, t, EvProcessed)
	case status == sdk.TransferFailed:
		return emit(ctx, tx, t, EvFailed)
	case reversed > cur.AmountReversed:
		return emit(ctx, tx, t, EvReversed)
	}
	return nil
}

func emit(ctx context.Context, tx db.Tx, t *transfer, typ string) error {
	_, err := outbox.Emit(ctx, tx, t.scope(), outbox.Event{Type: typ, ObjectType: "transfer", ObjectID: t.ID, Sequence: int64(t.Version),
		Object: t.render()})
	return err
}

// failTransfers records transfers the provider refused or never showed.
func (s *Service) failTransfers(ctx context.Context, sc db.Scope, list []*transfer, code, msg string) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		for _, t := range list {
			fresh, err := scanTransfer(tx.QueryRow(ctx, `UPDATE transfers SET status = 'failed', failure_code = $3, failure_message = $4,
				check_at = NULL, version = version + 1 WHERE id = $1 AND tenant_id = $2 AND status = 'creating' RETURNING `+transferCols,
				t.ID, t.TenantID, code, msg))
			if errors.Is(err, db.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			*t = *fresh
			if err := emit(ctx, tx, t, EvFailed); err != nil {
				return err
			}
		}
		return nil
	})
}

// send asks the provider for transfers stored as creating, once.
// retry marks a request sent again after a lost answer: the first one may have been made, so a refusal
// now is no proof that nothing moved, and the transfers stay creating (never failed as refused).
func (s *Service) send(ctx context.Context, conn *registry.Conn, pay paid, list []*transfer, retry bool) error {
	tr, _, err := s.transferrer(ctx, conn)
	if err != nil {
		return err
	}
	sc := list[0].scope()
	req := sdk.CreateTransfersRequest{Payment: sdk.PaymentRef{ProviderPaymentID: pay.providerPaymentID, ProviderReference: pay.pref,
		ProviderOrderID: pay.orderID, Amount: sdk.Money{Amount: pay.captured, Currency: pay.currency}}}
	accounts := map[string]string{}
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		for _, t := range list {
			var acct string
			if err := tx.QueryRow(ctx, `SELECT provider_account_id FROM transfer_recipients WHERE id = $1 AND tenant_id = $2`,
				t.RecipientID, t.TenantID).Scan(&acct); err != nil {
				return err
			}
			accounts[t.ID] = acct
		}
		return nil
	}); err != nil {
		return err
	}
	for _, t := range list {
		spec := sdk.TransferSpec{TransferID: t.ID, Account: accounts[t.ID], Amount: sdk.Money{Amount: t.Amount, Currency: t.Currency}, OnHold: t.OnHold}
		if t.HoldUntil != nil {
			spec.HoldUntil = *t.HoldUntil
		}
		req.Transfers = append(req.Transfers, spec)
	}
	got, err := tr.CreateTransfers(ctx, s.Registry.SDKConn(conn), req)
	if err != nil {
		if ae := sdk.AsAdapterError(err); ae.Definitive() && !retry {
			msg := "the provider refused the transfers"
			if ae.ProviderCode != "" {
				msg += " (" + ae.ProviderCode + ")"
			}
			return s.failTransfers(ctx, sc, list, "provider_refused", msg)
		}
		return err // they stay creating: the job looks for them
	}
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		for i, obs := range got {
			var t *transfer
			for _, x := range list {
				if obs.TransferID != "" && x.ID == obs.TransferID {
					t = x
				}
			}
			if t == nil && obs.TransferID == "" && len(got) == len(list) && obs.Amount.Amount == list[i].Amount {
				t = list[i] // the provider answers in the order asked; the amount must agree
			}
			if t == nil || t.Status != StatusCreating {
				continue // a transfer recorded before a re-send (resend): the answer repeated is not newer
			}
			if err := s.observe(ctx, tx, t, obs); err != nil {
				return err
			}
		}
		return nil
	})
}

// reverse asks the provider for a reversal stored as creating, once.
func (s *Service) reverse(ctx context.Context, conn *registry.Conn, t *transfer, reversalID string, amount int64, retry bool) error {
	tr, _, err := s.transferrer(ctx, conn)
	if err != nil {
		return err
	}
	obs, err := tr.ReverseTransfer(ctx, s.Registry.SDKConn(conn), sdk.ReverseTransferRequest{ReversalID: reversalID,
		ProviderTransferID: t.ProviderTransferID, Amount: sdk.Money{Amount: amount, Currency: t.Currency}})
	if err != nil {
		if ae := sdk.AsAdapterError(err); ae.Definitive() && !retry {
			msg := "the provider refused the reversal"
			if ae.ProviderCode != "" {
				msg += " (" + ae.ProviderCode + ")"
			}
			return s.failReversal(ctx, t.scope(), reversalID, msg)
		}
		return err
	}
	return s.reversed(ctx, t, reversalID, obs)
}

func (s *Service) failReversal(ctx context.Context, sc db.Scope, id, msg string) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE transfer_reversals SET status = 'failed', failure_message = $3, check_at = NULL
			WHERE id = $1 AND tenant_id = $2 AND status = 'creating'`, id, sc.TenantID, msg)
		return err
	})
}

// reversed records a reversal the provider made and adds it to its transfer, once.
func (s *Service) reversed(ctx context.Context, t *transfer, reversalID string, obs sdk.ReversalObservation) error {
	return s.DB.Tenant(ctx, t.scope(), func(tx db.Tx) error {
		var amount int64
		err := tx.QueryRow(ctx, `UPDATE transfer_reversals SET status = 'succeeded', provider_reversal_id = NULLIF($3,''), check_at = NULL
			WHERE id = $1 AND tenant_id = $2 AND status = 'creating' RETURNING amount`, reversalID, t.TenantID, obs.ProviderReversalID).Scan(&amount)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // recorded already
		}
		if err != nil {
			return err
		}
		cur, err := scanTransfer(tx.QueryRow(ctx, `SELECT `+transferCols+` FROM transfers WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, t.ID, t.TenantID))
		if err != nil {
			return err
		}
		// What PayMesh's reversals took back, not amount_reversed + amount: a read of the transfer at the
		// provider (a hold, a release, an event) may have counted this reversal already while its answer
		// was lost, and counting it twice would free money that was never taken back. observe keeps the
		// larger of this and amount_reversed.
		var sum int64
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount), 0) FROM transfer_reversals WHERE transfer_id = $1 AND tenant_id = $2
			AND status = 'succeeded'`, t.ID, t.TenantID).Scan(&sum); err != nil {
			return err
		}
		// The update also names the reversal on its ledger entries (trigger pm_transfer_entries), when a read
		// had counted it before and when amount_reversed does not change.
		return s.observe(ctx, tx, t, sdk.TransferObservation{State: cur.Status, AmountReversed: sum, OnHold: cur.OnHold,
			HoldUntil: cur.HoldUntil, SettlementStatus: cur.SettlementStatus, ObservedAt: obs.ObservedAt})
	})
}

// Check looks at the transfers and reversals that are due, within a time budget.
func (s *Service) Check(ctx context.Context) error {
	deadline := time.Now().Add(checkBudget)
	// Plans first: a plan carried out makes transfers the same run may look at.
	if err := s.checkPlans(ctx, deadline.Add(-checkBudget/2)); err != nil {
		s.log().Warn("transfer plans not checked", "error", err)
	}
	// Then refunds that take transfers back: their reversals are looked at below.
	if err := s.checkRefundReversals(ctx, deadline.Add(-checkBudget/3)); err != nil {
		s.log().Warn("refund reversals not checked", "error", err)
	}
	for time.Now().Before(deadline) {
		var due []*transfer
		var revs []struct{ id, transferID, tenant, env string }
		err := s.DB.System(ctx, func(tx db.Tx) error {
			rows, err := tx.Query(ctx, `UPDATE transfers SET check_at = $2 WHERE id IN (SELECT id FROM transfers WHERE check_at <= $1
				ORDER BY check_at LIMIT $3 FOR UPDATE SKIP LOCKED) RETURNING `+transferCols, s.now(), s.now().Add(checkLease), checkBatch)
			if err != nil {
				return err
			}
			if due, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*transfer, error) { return scanTransfer(row) }); err != nil {
				return err
			}
			rows, err = tx.Query(ctx, `UPDATE transfer_reversals SET check_at = $2 WHERE id IN (SELECT id FROM transfer_reversals WHERE check_at <= $1
				ORDER BY check_at LIMIT $3 FOR UPDATE SKIP LOCKED) RETURNING id, transfer_id, tenant_id, environment`, s.now(), s.now().Add(checkLease), checkBatch)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var r struct{ id, transferID, tenant, env string }
				if err := rows.Scan(&r.id, &r.transferID, &r.tenant, &r.env); err != nil {
					return err
				}
				revs = append(revs, r)
			}
			return rows.Err()
		})
		if err != nil {
			return err
		}
		for _, t := range due {
			if err := s.checkTransfer(ctx, t); err != nil {
				s.log().Warn("transfer check failed", "transfer_id", t.ID, "status", t.Status, "error", err)
			}
		}
		for _, r := range revs {
			if err := s.checkReversal(ctx, db.Scope{TenantID: r.tenant, Environment: r.env}, r.id, r.transferID); err != nil {
				s.log().Warn("reversal check failed", "reversal_id", r.id, "error", err)
			}
		}
		if len(due) < checkBatch && len(revs) < checkBatch {
			return nil
		}
	}
	return nil
}

func (s *Service) schedule(ctx context.Context, sc db.Scope, table, id string, d time.Duration) error {
	at := s.now().Add(d)
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		// table is one of two constants of this file.
		_, err := tx.Exec(ctx, `UPDATE `+table+` SET check_at = $3 WHERE id = $1 AND tenant_id = $2`, id, sc.TenantID, at)
		return err
	})
}

// checkTransfer finds a creating transfer at the provider (never asking again) or reads a pending one.
func (s *Service) checkTransfer(ctx context.Context, t *transfer) error {
	sc := t.scope()
	conn, err := s.Registry.Get(ctx, sc, t.ConnectionID)
	if err != nil {
		return s.schedule(ctx, sc, "transfers", t.ID, time.Hour)
	}
	tr, caps, err := s.transferrer(ctx, conn)
	if err != nil {
		return s.schedule(ctx, sc, "transfers", t.ID, time.Hour)
	}
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	switch t.Status {
	case StatusCreating:
		if caps.Idempotent && s.now().Sub(t.CreatedAt) < resendWindow {
			return s.resend(call, ctx, conn, t)
		}
		// Past the re-send window (or a provider without idempotency): only look.
		var ref sdk.PaymentRef
		if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT coalesce(a.provider_payment_id,''), coalesce(a.provider_reference,''), coalesce(a.provider_order_id,'')
				FROM payments p JOIN payment_attempts a ON a.id = p.current_attempt_id WHERE p.id = $1 AND p.tenant_id = $2`, t.PaymentID, t.TenantID).
				Scan(&ref.ProviderPaymentID, &ref.ProviderReference, &ref.ProviderOrderID)
		}); err != nil {
			return err
		}
		list, err := tr.FindTransfers(call, s.Registry.SDKConn(conn), ref)
		if err != nil {
			if s.now().Sub(t.CreatedAt) >= giveUpAfter {
				return errors.Join(err, s.failTransfers(ctx, sc, []*transfer{t}, codeUnconfirmed, neverSeen))
			}
			return errors.Join(err, s.schedule(ctx, sc, "transfers", t.ID, recoverAfter))
		}
		for _, obs := range list {
			if obs.TransferID == t.ID {
				return s.DB.Tenant(ctx, sc, func(tx db.Tx) error { return s.observe(ctx, tx, t, obs) })
			}
		}
		// Not there. Asking again could send the money twice: wait, then give up.
		if s.now().Sub(t.CreatedAt) >= giveUpAfter {
			return s.failTransfers(ctx, sc, []*transfer{t}, codeUnconfirmed, neverSeen)
		}
		return s.schedule(ctx, sc, "transfers", t.ID, recoverAfter)
	case sdk.TransferPending:
		obs, err := tr.GetTransfer(call, s.Registry.SDKConn(conn), t.ProviderTransferID)
		if err != nil {
			return errors.Join(err, s.schedule(ctx, sc, "transfers", t.ID, pendingEvery))
		}
		return s.DB.Tenant(ctx, sc, func(tx db.Tx) error { return s.observe(ctx, tx, t, obs) })
	}
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE transfers SET check_at = NULL WHERE id = $1 AND tenant_id = $2`, t.ID, t.TenantID)
		return err
	})
}

// checkReversal finds a creating reversal at the provider (never asking again).
func (s *Service) checkReversal(ctx context.Context, sc db.Scope, id, transferID string) error {
	t, err := s.load(ctx, sc, transferID)
	if err != nil {
		return err
	}
	var created time.Time
	var status string
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT status, created_at FROM transfer_reversals WHERE id = $1 AND tenant_id = $2`, id, sc.TenantID).Scan(&status, &created)
	}); err != nil {
		return err
	}
	if status != StatusCreating {
		return nil
	}
	conn, err := s.Registry.Get(ctx, sc, t.ConnectionID)
	if err != nil {
		return s.schedule(ctx, sc, "transfer_reversals", id, time.Hour)
	}
	tr, caps, err := s.transferrer(ctx, conn)
	if err != nil {
		return s.schedule(ctx, sc, "transfer_reversals", id, time.Hour)
	}
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if caps.Idempotent && s.now().Sub(created) < resendWindow {
		// The provider returns the original result for the same reversal id: ask again.
		var amount int64
		if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT amount FROM transfer_reversals WHERE id = $1 AND tenant_id = $2`, id, sc.TenantID).Scan(&amount)
		}); err != nil {
			return err
		}
		err := s.reverse(call, conn, t, id, amount, true)
		if err != nil {
			return errors.Join(err, s.schedule(ctx, sc, "transfer_reversals", id, recoverAfter))
		}
		return nil
	}
	// Past the re-send window (or a provider without idempotency): only look.
	list, err := tr.FindReversals(call, s.Registry.SDKConn(conn), t.ProviderTransferID)
	if err == nil {
		for _, obs := range list {
			if obs.ReversalID == id {
				return s.reversed(ctx, t, id, obs)
			}
		}
	}
	if s.now().Sub(created) >= giveUpAfter {
		return errors.Join(err, s.failReversal(ctx, sc, id, neverSeen))
	}
	return errors.Join(err, s.schedule(ctx, sc, "transfer_reversals", id, recoverAfter))
}

// Apply handles a provider event about a transfer (webhooks).
func (s *Service) Apply(ctx context.Context, conn *registry.Conn, o sdk.Observation) error {
	obs := o.Transfer
	if obs == nil || obs.ProviderTransferID == "" && obs.TransferID == "" {
		return fmt.Errorf("transfers: transfer observation without the transfer")
	}
	sc := conn.Scope()
	var t *transfer
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		t, err = scanTransfer(tx.QueryRow(ctx, `SELECT `+transferCols+` FROM transfers WHERE connection_id = $1 AND tenant_id = $2 AND environment = $3
			AND (provider_transfer_id = $4 OR id = $5) ORDER BY (provider_transfer_id = $4) DESC NULLS LAST LIMIT 1`,
			conn.ID, sc.TenantID, sc.Environment, obs.ProviderTransferID, obs.TransferID))
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return ErrUnmatched
	}
	if err != nil {
		return err
	}
	if t.ProviderTransferID != "" && obs.ProviderTransferID != "" && t.ProviderTransferID != obs.ProviderTransferID {
		return ErrUnmatched
	}
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error { return s.observe(ctx, tx, t, *obs) })
}

// resend asks an idempotent provider again for the transfers of t's request (they share their creation
// time and payment): the provider returns the original result for the same ids and moves no money twice.
func (s *Service) resend(call, ctx context.Context, conn *registry.Conn, t *transfer) error {
	sc := t.scope()
	var pay paid
	var batch []*transfer
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT p.status, p.amount_captured, p.currency, coalesce(a.connection_id,''), coalesce(a.provider_payment_id,''),
			coalesce(a.provider_reference,''), coalesce(a.provider_order_id,''), p.updated_at
			FROM payments p JOIN payment_attempts a ON a.id = p.current_attempt_id WHERE p.id = $1 AND p.tenant_id = $2`, t.PaymentID, t.TenantID).
			Scan(&pay.status, &pay.captured, &pay.currency, &pay.connectionID, &pay.providerPaymentID, &pay.pref, &pay.orderID, &pay.updatedAt); err != nil {
			return err
		}
		// The whole request, also transfers of it recorded meanwhile (an event): the provider keys the request
		// by its ids, and another set would be a new request.
		rows, err := tx.Query(ctx, `SELECT `+transferCols+` FROM transfers WHERE payment_id = $1 AND tenant_id = $2 AND created_at = $3
			ORDER BY id`, t.PaymentID, t.TenantID, t.CreatedAt)
		if err != nil {
			return err
		}
		batch, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*transfer, error) { return scanTransfer(row) })
		return err
	})
	if err != nil {
		return err
	}
	creating := slices.DeleteFunc(slices.Clone(batch), func(b *transfer) bool { return b.Status != StatusCreating })
	if len(creating) == 0 {
		return nil // recorded meanwhile
	}
	err = s.send(call, conn, pay, batch, true)
	if err == nil {
		return nil
	}
	for _, b := range creating {
		if serr := s.schedule(ctx, sc, "transfers", b.ID, recoverAfter); serr != nil {
			return errors.Join(err, serr)
		}
	}
	return err
}
