package batches

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/payments"
)

const (
	defaultSlice = 45 * time.Second
	rowsAtOnce   = 50
	maxRunning   = 4 // batches at once, of PAYMESH_WORKER_CONCURRENCY jobs (32)
	maxPerTenant = 2 // of them, batches of one account and mode: others are not kept waiting
	maxAttempts  = 5 // tries of a row that PayMesh itself fails
	// defaultParallel rows of a batch are made at once. Refunds wait for the provider, so this is what
	// makes a batch of 1,000 refunds take minutes rather than an hour.
	defaultParallel = 4
	limitPause      = 10 * time.Minute // a limit (payment links e-mailed in an hour) was reached
)

// errTaken: the row is not pending any more (made by another worker, or its batch was cancelled).
var errTaken = errors.New("batches: row already handled")

// Register installs the job that makes the rows of a batch.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobRun, 5*time.Minute, func(ctx context.Context, j *jobs.Job) error {
		sc, ok := j.Scope()
		var p struct {
			BatchID string `json:"batch_id"`
		}
		if err := j.Decode(&p); err != nil || !ok || p.BatchID == "" {
			return &jobs.Permanent{Err: errors.New("batches.run job without a batch")}
		}
		return s.Run(ctx, sc, p.BatchID)
	})
	r.Handle(JobSweep, time.Minute, func(ctx context.Context, _ *jobs.Job) error { return s.sweep(ctx) })
	r.Every(jobs.Cron{Kind: JobSweep, Interval: 5 * time.Minute})
}

// JobSweep finds batches whose job gave up (a database outage longer than its retries) and starts
// them again.
const JobSweep = "batches.sweep"

func (s *Service) sweep(ctx context.Context) error {
	return s.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT tenant_id, environment, id FROM batches WHERE status IN ('pending','running') ORDER BY created_at LIMIT 500`)
		if err != nil {
			return err
		}
		type unfinished struct{ Tenant, Env, ID string }
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[unfinished])
		if err != nil {
			return err
		}
		for _, x := range list {
			if err := jobs.EnqueueIfAbsent(ctx, tx, s.job(db.Scope{TenantID: x.Tenant, Environment: x.Env}, x.ID)); err != nil {
				return err
			}
		}
		return nil
	})
}

// grant is what the creator of a batch may do at this moment.
type grant struct {
	refundLimit *int64
	limitHolder string
	budget      []string // keys whose refunds count towards refundLimit (auth.KeyFamily)
	split       bool     // set or reverse transfers
}

// errSplitGone: the creator of a batch has lost the right to move recipients' money since.
func errSplitGone(field string) error {
	return apierr.New("permission_denied", "the creator of the batch may no longer use %s: it needs the %s scope", field, auth.ScopePaymentsWrite)
}

// permission looks up the creator of b again: the key may have been revoked or the member removed
// since. A reason not to go on is returned as an *apierr.Error.
func (s *Service) permission(ctx context.Context, b *batch) (grant, error) {
	var g grant
	pr := auth.Principal{TenantID: b.sc.TenantID, Environment: b.sc.Environment}
	active := false
	err := s.DB.System(ctx, func(tx db.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT status = 'active' FROM tenants WHERE id = $1`, b.sc.TenantID).Scan(&active); err != nil || !active {
			return db.NotFound(err)
		}
		switch b.ActorType {
		case "api_key":
			pr.Kind = auth.KindAPIKey
			// A batch carries on with the key that replaced its creator in a roll that handed over (a routine
			// rotation); that key decides. Its account is another one when a platform acted on a sub-tenant.
			var keyTenant, keyEnv string
			if err := tx.QueryRow(ctx, `SELECT tenant_id, environment FROM api_keys WHERE id = $1`, b.ActorID).Scan(&keyTenant, &keyEnv); err != nil {
				return db.NotFound(err)
			}
			var err error
			if g.budget, _, err = auth.KeyFamily(ctx, tx, keyTenant, keyEnv, b.ActorID); err != nil {
				return err
			}
			newest, err := auth.HandedOver(ctx, tx, keyTenant, keyEnv, b.ActorID)
			if err != nil {
				return err
			}
			// As auth.Keys.Authenticate.
			err = tx.QueryRow(ctx, `SELECT k.kind, k.scopes, k.daily_refund_limit FROM api_keys k JOIN tenants t ON t.id = k.tenant_id
				WHERE k.id = $1 AND t.status = 'active' AND (k.revoked_at IS NULL OR k.revoked_at > $2)
				AND (k.expires_at IS NULL OR k.expires_at > $2)`, newest, s.now()).Scan(&pr.KeyKind, &pr.Scopes, &g.refundLimit)
			g.limitHolder = "this API key's"
			return db.NotFound(err)
		case "user":
			pr.Kind = auth.KindUser
			err := tx.QueryRow(ctx, `SELECT m.role, m.refund_limit FROM memberships m JOIN users u ON u.id = m.user_id
				WHERE m.user_id = $1 AND m.tenant_id = $2 AND u.status = 'active'`, b.ActorID, b.sc.TenantID).Scan(&pr.Role, &g.refundLimit)
			return db.NotFound(err)
		}
		return db.ErrNotFound
	})
	who := "the member who created the batch is no longer part of this account"
	if b.ActorType == "api_key" {
		who = "the API key that created the batch, or the key that replaced it, no longer works"
	}
	if errors.Is(err, db.ErrNotFound) {
		return g, apierr.New("permission_denied", "%s", who)
	}
	if err != nil {
		return g, err
	}
	if !active {
		return g, apierr.New("permission_denied", "this account is suspended")
	}
	if !can(&pr, writeScopes(b.Type)) {
		return g, apierr.New("permission_denied", "the creator of the batch is no longer allowed to create what it makes")
	}
	if b.Type == TypeRefunds && pr.Role == auth.RoleSupport && g.refundLimit == nil {
		return g, errNoRefundLimit()
	}
	g.split = pr.Can(auth.ScopePaymentsWrite)
	return g, nil
}

// Run makes rows of a batch until none is pending, the batch is cancelled or the job has run for a
// while; it then asks to be run again.
func (s *Service) Run(ctx context.Context, sc db.Scope, id string) error {
	// Two jobs on one batch would be harmless, but the second would only find rows taken.
	unlock, ok, err := s.DB.TryLock(ctx, "batch:"+id)
	if err != nil {
		return err
	}
	if !ok {
		return &jobs.RetryAfter{After: 30 * time.Second, Reason: "another worker runs the batch"}
	}
	defer unlock()
	// One account's batches must not keep the others' waiting: only some of the places are its.
	mine, ok, err := s.slot(ctx, fmt.Sprintf("batches:%s:%s:slot", sc.TenantID, sc.Environment), maxPerTenant)
	if err != nil {
		return err
	}
	if !ok {
		return &jobs.RetryAfter{After: 5 * time.Second, Reason: "other batches of the account are running"}
	}
	defer mine()
	// Batches must not take every worker from payments: only a few run at a time.
	free, ok, err := s.slot(ctx, "batches:slot", maxRunning)
	if err != nil {
		return err
	}
	if !ok {
		return &jobs.RetryAfter{After: 5 * time.Second, Reason: "other batches are running"}
	}
	defer free()
	slice := s.Slice
	if slice <= 0 {
		slice = defaultSlice
	}
	b, err := s.start(ctx, sc, id)
	if err != nil || b == nil {
		return err
	}
	deadline := time.Now().Add(slice)
	for {
		rows, err := s.pending(ctx, sc, id)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return s.finish(ctx, sc, id)
		}
		if err := s.rows(ctx, b, rows, deadline); err != nil {
			return err
		}
	}
}

// stopRun is what ends a run of the job early: an error (the job is repeated), or a reason the
// batch may not go on (halt).
type stopRun struct {
	mu   sync.Mutex
	err  error
	halt string
}

func (r *stopRun) set(err error, halt string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err == nil && r.halt == "" {
		r.err, r.halt = err, halt
	}
}

func (r *stopRun) stopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err != nil || r.halt != ""
}

// rows makes a chunk of rows, several at a time. Rows about the same payment (or order) are made
// one after another in row order, so whether the second refund of a payment fits never depends on
// timing. The first problem stops the chunk: rows already started finish, none is started after it.
func (s *Service) rows(ctx context.Context, b *batch, rows []pendingRow, deadline time.Time) error {
	groups := groupRows(b.Type, rows)
	work := make(chan []pendingRow)
	var stop stopRun
	var wg sync.WaitGroup
	for range min(s.parallel(), len(groups)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for g := range work {
				for _, r := range g {
					if stop.stopped() {
						break
					}
					if err := s.oneRow(ctx, b, r, deadline, &stop); err != nil {
						break
					}
				}
			}
		}()
	}
	for _, g := range groups {
		if stop.stopped() {
			break
		}
		work <- g
	}
	close(work)
	wg.Wait()
	if stop.halt != "" {
		return s.halt(ctx, b.sc, b.ID, stop.halt)
	}
	return stop.err
}

// oneRow makes a row within the process-wide limit of rows made at once. It returns the problem
// it recorded in stop, if any.
func (s *Service) oneRow(ctx context.Context, b *batch, r pendingRow, deadline time.Time, stop *stopRun) error {
	if ctx.Err() != nil {
		stop.set(ctx.Err(), "")
		return ctx.Err()
	}
	if time.Now().After(deadline) {
		err := &jobs.RetryAfter{After: time.Second, Reason: "more rows are left"}
		stop.set(err, "")
		return err
	}
	release, err := s.seat(ctx)
	if err != nil {
		stop.set(err, "")
		return err
	}
	defer release()
	// Looked up before every row: a key revoked, a member removed or an account suspended while the
	// batch runs stops it at the next row, not at the next slice.
	g, err := s.permission(ctx, b)
	if ae, ok := apierr.As(err); ok && ae.Status() < 500 {
		stop.set(nil, ae.Message)
		return err
	}
	if err == nil {
		err = s.row(ctx, b, g, r)
	}
	if err != nil {
		stop.set(err, "")
	}
	return err
}

// groupRows splits rows into the groups that must be made in order: refunds of one payment or
// order. Payment links are independent. Groups keep the order of their first row.
func groupRows(typ string, rows []pendingRow) [][]pendingRow {
	var out [][]pendingRow
	at := map[string]int{}
	for _, r := range rows {
		key := r.ID
		if typ == TypeRefunds {
			var p RefundRow
			if json.Unmarshal(r.Input, &p) == nil {
				switch {
				case p.PaymentID != "":
					key = "payment:" + p.PaymentID
				case p.OrderID != "":
					key = "order:" + p.OrderID
				}
			}
		}
		if i, ok := at[key]; ok {
			out[i] = append(out[i], r)
			continue
		}
		at[key] = len(out)
		out = append(out, []pendingRow{r})
	}
	return out
}

// parallel is how many rows of one batch are made at once.
func (s *Service) parallel() int {
	if s.Parallel > 0 {
		return s.Parallel
	}
	return defaultParallel
}

// seat waits for one of the places for rows being made in this process. Their number follows the
// database pool, so batches never take the connections payments need.
func (s *Service) seat(ctx context.Context) (func(), error) {
	s.seatsOnce.Do(func() {
		n := defaultParallel
		if s.DB != nil && s.DB.Pool != nil {
			n = max(1, int(s.DB.Pool.Config().MaxConns)/4)
		}
		if s.Parallel > n {
			n = s.Parallel
		}
		s.seats = make(chan struct{}, n)
	})
	select {
	case s.seats <- struct{}{}:
		return func() { <-s.seats }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// slot takes one of n places called name for running batches, shared by all replicas.
func (s *Service) slot(ctx context.Context, name string, n int) (free func(), ok bool, err error) {
	for i := range n {
		if free, ok, err = s.DB.TryLock(ctx, fmt.Sprintf("%s:%d", name, i)); err != nil || ok {
			return free, ok, err
		}
	}
	return nil, false, nil
}

// start marks a batch running and returns it; nil when there is nothing to do.
func (s *Service) start(ctx context.Context, sc db.Scope, id string) (*batch, error) {
	var b *batch
	err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		b = nil
		if err := lock(ctx, tx, sc, id); err != nil {
			return err
		}
		x, err := load(ctx, tx, sc, id)
		if err != nil || x.Status != StatusPending && x.Status != StatusRunning {
			return err
		}
		b = x
		_, err = tx.Exec(ctx, `UPDATE batches SET status='running', wait_until=NULL, wait_reason=NULL WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
			id, sc.TenantID, sc.Environment)
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	return b, err
}

// halt stops a batch that may not go on.
func (s *Service) halt(ctx context.Context, sc db.Scope, id, why string) error {
	s.Log.Warn("batch stopped", "batch_id", id, "reason", why)
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if err := lock(ctx, tx, sc, id); err != nil {
			return err
		}
		return stop(ctx, tx, sc, id, why)
	})
}

// finish completes a batch without pending rows.
func (s *Service) finish(ctx context.Context, sc db.Scope, id string) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if err := lock(ctx, tx, sc, id); err != nil {
			return err
		}
		b, err := load(ctx, tx, sc, id)
		if err != nil || b.Status != StatusRunning || b.pending > 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE batches SET status='completed', completed_at=$4, version=version+1 WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
			id, sc.TenantID, sc.Environment, s.now()); err != nil {
			return err
		}
		if b, err = load(ctx, tx, sc, id); err != nil {
			return err
		}
		_, err = outbox.Emit(ctx, tx, sc, outbox.Event{Type: EvCompleted, ObjectType: "batch", ObjectID: id, Sequence: int64(b.Version), Object: b.render()})
		return err
	})
}

// pendingRow is a row to make.
type pendingRow struct {
	ID       string
	Number   int
	Input    []byte
	Attempts int
}

// pending reads the next rows to make.
func (s *Service) pending(ctx context.Context, sc db.Scope, id string) ([]pendingRow, error) {
	var out []pendingRow
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, row_number, input_enc, attempts FROM batch_rows
			WHERE batch_id = $1 AND tenant_id = $2 AND environment = $3 AND status = 'pending' ORDER BY row_number LIMIT $4`,
			id, sc.TenantID, sc.Environment, rowsAtOnce)
		if err != nil {
			return err
		}
		if out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[pendingRow]); err != nil {
			return err
		}
		for i := range out {
			if out[i].Input, err = s.Vault.DecryptField(ctx, tx, sc, "batch_rows", out[i].ID, "input_enc", out[i].Input); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// row makes one row. An error stops this run of the job, which is repeated; the row's own mistakes
// are stored with it.
func (s *Service) row(ctx context.Context, b *batch, g grant, r pendingRow) error {
	err := s.make(ctx, b, g, r)
	if err == nil || errors.Is(err, errTaken) {
		return nil
	}
	if ctx.Err() != nil { // shutting down: the row is tried again
		return ctx.Err()
	}
	// A refund that was created but could not be sent: the row is made, and the engine sends it.
	if st, serr := s.status(ctx, b.sc, r.ID); serr != nil {
		return serr
	} else if st != RowPending {
		return nil
	}
	ae, ok := apierr.As(err)
	if ok && ae.Code == "rate_limited" {
		return s.pause(ctx, b.sc, b.ID, ae.Message)
	}
	if ok && ae.Status() < 500 {
		return s.fail(ctx, b.sc, r.ID, ae)
	}
	if r.Attempts+1 >= maxAttempts {
		s.Log.Error("batch row failed", "batch_id", b.ID, "row", r.Number, "error", err)
		if !ok || ae.Status() == 500 {
			ae = apierr.New("internal_error", "PayMesh could not process this row; try it again in a new batch")
		}
		return s.fail(ctx, b.sc, r.ID, ae)
	}
	s.Log.Warn("batch row to be tried again", "batch_id", b.ID, "row", r.Number, "error", err)
	if err := s.DB.Tenant(ctx, b.sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE batch_rows SET attempts = attempts + 1, updated_at = now() WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			r.ID, b.sc.TenantID, b.sc.Environment)
		return err
	}); err != nil {
		return err
	}
	return &jobs.RetryAfter{After: time.Duration(r.Attempts+1) * 15 * time.Second, Reason: "a row could not be made"}
}

func (s *Service) status(ctx context.Context, sc db.Scope, rowID string) (st string, err error) {
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT status FROM batch_rows WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			rowID, sc.TenantID, sc.Environment).Scan(&st)
	})
	return st, err
}

func (s *Service) fail(ctx context.Context, sc db.Scope, rowID string, e *apierr.Error) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE batch_rows SET status='failed', error_code=$4, error_param=NULLIF($5,''), error_message=$6, input_enc=NULL, updated_at=now()
			WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND status='pending'`, rowID, sc.TenantID, sc.Environment, e.Code, e.Param, e.Message)
		return err
	})
}

// pause makes a batch wait for a limit.
func (s *Service) pause(ctx context.Context, sc db.Scope, id, why string) error {
	if err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE batches SET wait_until=$4, wait_reason=$5 WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND status='running'`,
			id, sc.TenantID, sc.Environment, s.now().Add(limitPause), why)
		return err
	}); err != nil {
		return err
	}
	return &jobs.RetryAfter{After: limitPause, Reason: "waiting for a limit"}
}

// make creates the payment link or refund of a row.
func (s *Service) make(ctx context.Context, b *batch, g grant, r pendingRow) error {
	ev := audit.Event{TenantID: b.sc.TenantID, Environment: b.sc.Environment, ActorType: b.ActorType, ActorID: b.ActorID}
	// Both create functions run done in the transaction that creates the object.
	done := func(ctx context.Context, tx db.Tx, objectID string) error {
		tag, err := tx.Exec(ctx, `UPDATE batch_rows SET status='created', object_id=$4, input_enc=NULL, updated_at=now()
			WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND status='pending'`, r.ID, b.sc.TenantID, b.sc.Environment, objectID)
		if err == nil && tag.RowsAffected() == 0 {
			err = errTaken
		}
		return err
	}
	if b.Type == TypeLinks {
		var p checkout.CreateLinkParams
		if err := httpx.DecodeBytes(r.Input, &p); err != nil {
			return err
		}
		if len(p.Transfers) > 0 && !g.split {
			return errSplitGone("transfers")
		}
		_, err := s.Checkout.CreateLinkWithin(ctx, b.sc, p, &ev, done)
		return err
	}
	var p RefundRow
	if err := json.Unmarshal(r.Input, &p); err != nil {
		return err
	}
	if p.ReverseTransfers && !g.split {
		return errSplitGone("reverse_transfers")
	}
	if p.PaymentID == "" {
		var err error
		if p.PaymentID, err = s.paymentOf(ctx, b.sc, p.OrderID); err != nil {
			return err
		}
	}
	if p.Currency != "" {
		// The amount was worked out for this currency: in another one it would be a different sum.
		o, err := s.Payments.Get(ctx, b.sc, p.PaymentID, payments.Expand{})
		if errors.Is(err, payments.ErrNotFound) {
			return apierr.Param("resource_missing", "payment_id", "no such payment: '%s'", p.PaymentID)
		}
		if err != nil {
			return err
		}
		if !strings.EqualFold(o.Currency, p.Currency) {
			return apierr.Param("currency_invalid", "currency", "the payment is in %s, not %s", o.Currency, strings.ToUpper(p.Currency))
		}
	}
	t, err := s.Tenants.Get(ctx, b.sc.TenantID)
	if err != nil {
		return err
	}
	rp := payments.RefundParams{PaymentID: p.PaymentID, Amount: p.Amount, Reason: p.Reason, Speed: p.Speed, RefundReference: p.RefundReference,
		Metadata: p.Metadata, ActorID: b.ActorID, RefundLimit: g.refundLimit, RefundLimitHolder: g.limitHolder, RefundBudgetActors: g.budget,
		ReverseTransfers: p.ReverseTransfers}
	if b.ActorType == "user" && b.sc.Environment == "live" {
		rp.ReauthThreshold, rp.Reauthenticated = t.Settings.RefundApprovalThreshold, b.Reauthenticated
	}
	rp.Within = func(ctx context.Context, tx db.Tx, refundID string) error {
		if err := done(ctx, tx, refundID); err != nil {
			return err
		}
		// The row shows what was refunded: the amount of a whole refund, the currency and payment of
		// a row that named only an amount, or only an order.
		if _, err := tx.Exec(ctx, `UPDATE batch_rows r SET summary = r.summary || jsonb_build_object('amount', f.amount, 'currency', f.currency, 'payment_id', f.payment_id)
			FROM refunds f WHERE r.id = $1 AND r.tenant_id = $2 AND r.environment = $3 AND f.id = $4 AND f.tenant_id = $2`,
			r.ID, b.sc.TenantID, b.sc.Environment, refundID); err != nil {
			return err
		}
		e := ev
		e.Action, e.ObjectType, e.ObjectID = "refund.created", "refund", refundID
		e.Details = map[string]any{"payment_id": p.PaymentID, "reason": p.Reason, "batch_id": b.ID, "reverse_transfers": p.ReverseTransfers}
		_, err := audit.Write(ctx, tx, e)
		return err
	}
	_, err = s.Payments.CreateRefund(ctx, b.sc, rp)
	return err
}

// paymentOf finds the paid payment of an order.
func (s *Service) paymentOf(ctx context.Context, sc db.Scope, orderID string) (string, error) {
	var found []string
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM payments WHERE tenant_id = $1 AND environment = $2 AND order_id = $3 AND status = 'succeeded' LIMIT 2`,
			sc.TenantID, sc.Environment, orderID)
		if err != nil {
			return err
		}
		found, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	switch {
	case err != nil:
		return "", err
	case len(found) == 0:
		return "", apierr.Param("resource_missing", "order_id", "no paid payment has the order_id %q", orderID)
	case len(found) > 1:
		return "", apierr.Invalid("order_id", "%s", fmt.Sprintf("several paid payments have the order_id %q; name the one to refund with payment_id", orderID))
	}
	return found[0], nil
}
