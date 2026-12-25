package recon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/registry"
)

// Job kinds.
const (
	JobRun      = "reconciliation.run"      // execute one run (payload run_id)
	JobSchedule = "reconciliation.schedule" // cron: create the daily and weekly scheduled runs
)

// Event types (07 §7.2.4).
const (
	EventCompleted   = "reconciliation.completed"
	EventDiscrepancy = "reconciliation.discrepancy_detected"
)

// MaxPeriodDays bounds a run's period.
const MaxPeriodDays = 92

// CreateParams describes a new run.
type CreateParams struct {
	ConnectionID string
	Source       string // provider_api | file
	FileID       string
	PeriodStart  time.Time // any time on the first day (UTC)
	PeriodEnd    time.Time // any time on the last day included (UTC)
	CreatedBy    string
	Origin       string // manual (default) | scheduled | provider_report
	// Audit, when set, is written in the creating transaction with ObjectID filled in.
	Audit *audit.Event
}

func utcDate(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// transactionLister returns the connection's lister when the adapter implements it and
// declares the capability (REQ-ADP-002).
func (s *Service) transactionLister(ctx context.Context, conn *registry.Conn) (sdk.TransactionLister, bool, error) {
	if conn.Adapter == nil {
		return nil, false, nil
	}
	l, ok := sdk.Optional[sdk.TransactionLister](conn.Adapter.Provider)
	if !ok {
		return nil, false, nil
	}
	caps, err := s.Registry.Capabilities(ctx, conn)
	if err != nil {
		return nil, false, err
	}
	return l, caps.Settlement != nil && caps.Settlement.Transactions, nil
}

func (s *Service) settlementReporter(ctx context.Context, conn *registry.Conn) (sdk.SettlementReporter, bool, error) {
	if conn.Adapter == nil {
		return nil, false, nil
	}
	r, ok := sdk.Optional[sdk.SettlementReporter](conn.Adapter.Provider)
	if !ok {
		return nil, false, nil
	}
	caps, err := s.Registry.Capabilities(ctx, conn)
	if err != nil {
		return nil, false, err
	}
	return r, caps.Settlement != nil && caps.Settlement.Settlements, nil
}

// reports says whether the connection can be reconciled over its provider's API.
func (s *Service) reports(ctx context.Context, conn *registry.Conn) (bool, error) {
	if _, ok, err := s.transactionLister(ctx, conn); ok || err != nil {
		return ok, err
	}
	_, ok, err := s.settlementReporter(ctx, conn)
	return ok, err
}

// CreateRun validates and queues a run. Scheduled runs are unique per connection and period:
// when one exists already, CreateRun returns (nil, nil).
func (s *Service) CreateRun(ctx context.Context, sc db.Scope, p CreateParams) (*Run, error) {
	if p.Origin == "" {
		p.Origin = "manual"
	}
	start, end := utcDate(p.PeriodStart), utcDate(p.PeriodEnd)
	switch {
	case p.PeriodStart.IsZero():
		return nil, apierr.Invalid("period_start", "period_start is required")
	case p.PeriodEnd.IsZero():
		return nil, apierr.Invalid("period_end", "period_end is required")
	case end.Before(start):
		return nil, apierr.Invalid("period_end", "period_end is before period_start")
	case end.Sub(start) >= MaxPeriodDays*24*time.Hour:
		return nil, apierr.Invalid("period_end", "a run covers at most %d days", MaxPeriodDays)
	case start.After(utcDate(s.now())):
		return nil, apierr.Invalid("period_start", "period_start is in the future")
	}
	conn, err := s.Registry.Get(ctx, sc, p.ConnectionID)
	if errors.Is(err, registry.ErrNotFound) {
		e := apierr.Missing("connection", p.ConnectionID)
		e.Param = "connection_id"
		return nil, e
	}
	if err != nil {
		return nil, err
	}
	switch p.Source {
	case "provider_api":
		if p.FileID != "" {
			return nil, apierr.Invalid("file_id", "file_id is only allowed with source file")
		}
		ok, err := s.reports(ctx, conn)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, apierr.Param("capability_not_supported", "source",
				"the %s adapter lists neither transactions nor payouts; upload a report file and use source file", conn.AdapterCode)
		}
	case "file":
		if p.FileID == "" {
			return nil, apierr.Invalid("file_id", "file_id is required with source file")
		}
		f, err := s.Files.Get(ctx, sc, p.FileID)
		if errors.Is(err, files.ErrNotFound) {
			e := apierr.Missing("file", p.FileID)
			e.Param = "file_id"
			return nil, e
		}
		if err != nil {
			return nil, err
		}
		if f.Purpose != files.PurposeReconciliation {
			return nil, apierr.Invalid("file_id", "the file was not uploaded with purpose reconciliation_report")
		}
	default:
		return nil, apierr.Invalid("source", "source must be provider_api or file")
	}
	id := ids.New(ids.ReconRun)
	var run *Run
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		run, err = scanRun(tx.QueryRow(ctx, `INSERT INTO reconciliation_runs (id, tenant_id, environment, connection_id, source, file_id,
				period_start, period_end, status, created_by, origin)
			VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8,'pending',NULLIF($9,''),$10)
			ON CONFLICT (connection_id, period_start, period_end) WHERE origin = 'scheduled' DO NOTHING
			RETURNING `+runCols, id, sc.TenantID, sc.Environment, conn.ID, p.Source, p.FileID, start, end, p.CreatedBy, p.Origin))
		if errors.Is(err, ErrNotFound) {
			run = nil
			return nil // scheduled run for this period exists
		}
		if err != nil {
			return err
		}
		if err := jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobRun, TenantID: sc.TenantID, Environment: sc.Environment,
			Payload: map[string]string{"run_id": id}, UniqueKey: JobRun + ":" + id, MaxAttempts: 8}); err != nil {
			return err
		}
		if p.Audit != nil {
			e := *p.Audit
			e.TenantID, e.Environment, e.ObjectType, e.ObjectID = sc.TenantID, sc.Environment, "reconciliation_run", id
			if _, err := audit.Write(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return run, nil
}

// lockConnection serialises runs of one connection: records carry the run that last ingested
// them, so two runs of the same connection must not ingest at the same time.
func (s *Service) lockConnection(ctx context.Context, connID string) (func(), error) {
	unlock, ok, err := s.DB.TryLock(ctx, "recon:"+connID)
	if err == nil && !ok {
		err = &jobs.RetryAfter{After: 30 * time.Second, Reason: "another reconciliation run of this connection is in progress"}
	}
	return unlock, err
}

// classifyAdapterError decides whether a provider error is worth retrying.
func classifyAdapterError(err error) error {
	ae := sdk.AsAdapterError(err)
	if ae == nil {
		return err
	}
	switch ae.Class {
	case sdk.ErrUnsupported, sdk.ErrAuthentication, sdk.ErrBadRequest:
		return &jobs.Permanent{Err: fmt.Errorf("provider rejected the reconciliation request (%s)", ae.Class)}
	case sdk.ErrRateLimited:
		if ae.RetryAfter > 0 {
			return &jobs.RetryAfter{After: ae.RetryAfter, Reason: "provider rate limit"}
		}
	}
	return err
}

// Execute performs (or resumes) a run. It returns *jobs.RetryAfter when it yields to continue
// later from its checkpoint.
func (s *Service) Execute(ctx context.Context, sc db.Scope, runID string) error {
	run, err := s.GetRun(ctx, sc, runID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if run.Status == runCompleted || run.Status == runFailed {
		return nil
	}
	unlock, err := s.lockConnection(ctx, run.ConnectionID)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE reconciliation_runs SET status='running', started_at=coalesce(started_at, now())
			WHERE id=$1 AND tenant_id=$2 AND environment=$3`, run.ID, sc.TenantID, sc.Environment)
		return err
	}); err != nil {
		return err
	}
	conn, err := s.Registry.Get(ctx, sc, run.ConnectionID)
	if errors.Is(err, registry.ErrNotFound) {
		return &jobs.Permanent{Err: errors.New("the connection no longer exists")}
	}
	if err != nil {
		return err
	}
	deadline := time.Now().Add(s.Budget)
	if run.Checkpoint.Phase != phaseMatch {
		switch run.Source {
		case "file":
			err = s.ingestFile(ctx, run, conn)
		default:
			err = s.ingestAPI(ctx, run, conn, deadline)
		}
		if err != nil {
			return err
		}
	}
	return s.matchAndFinish(ctx, run, conn)
}

// fail marks a run failed.
func (s *Service) fail(ctx context.Context, sc db.Scope, runID string, cause error) {
	msg := cause.Error()
	var perm *jobs.Permanent
	if errors.As(cause, &perm) {
		msg = perm.Err.Error()
	}
	if len(msg) > 500 {
		msg = msg[:500]
	}
	err := s.DB.Tenant(context.WithoutCancel(ctx), sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE reconciliation_runs SET status='failed', error=$2, completed_at=now()
			WHERE id=$1 AND tenant_id=$3 AND environment=$4 AND status IN ('pending','running')`, runID, msg, sc.TenantID, sc.Environment)
		return err
	})
	if err != nil {
		s.Log.Error("reconciliation: could not mark run failed", "run_id", runID, "error", err)
	}
}

func (s *Service) ingestAPI(ctx context.Context, run *Run, conn *registry.Conn, deadline time.Time) error {
	lister, ok, err := s.transactionLister(ctx, conn)
	if err != nil {
		return err
	}
	if !ok && run.Checkpoint.Phase == phaseTransactions {
		run.Checkpoint.Phase = phaseSettlements // the provider only lists payouts
	}
	sconn := s.Registry.SDKConn(conn)
	// Pull the period plus one day of margin on both sides (08 §8.8 step 1): provider timestamps
	// and PayMesh completion times straddle midnight.
	from, to := run.window()
	from, to = from.AddDate(0, 0, -1), to.AddDate(0, 0, 1)
	cp := &run.Checkpoint
	for cp.Phase == phaseTransactions {
		start := time.Now()
		page, err := lister.ListTransactions(ctx, sconn, sdk.TxnQuery{From: from, To: to, Cursor: cp.TxnCursor})
		registry.ObserveCall(conn.AdapterCode, "list_transactions", start, err)
		if err != nil {
			return classifyAdapterError(err)
		}
		next := *cp
		next.TxnCursor, next.TxnPages = page.NextCursor, cp.TxnPages+1
		if next.Unreadable, err = s.unreadable(run, cp.Unreadable, page.Unreadable, len(page.Items)); err != nil {
			return err
		}
		switch page.NextCursor {
		case "":
			next.Phase = phaseSettlements
		case cp.TxnCursor:
			return &jobs.Permanent{Err: errors.New("the provider returned the same page cursor twice")}
		}
		if err := s.saveRecords(ctx, run, recordsFromTxns(page.Items, SourceProviderTxn, ""), next, true); err != nil {
			return err
		}
		*cp = next
		if cp.Phase == phaseTransactions && time.Now().After(deadline) {
			return &jobs.RetryAfter{After: time.Second, Reason: "reconciliation run continues from its checkpoint"}
		}
	}
	reporter, ok, err := s.settlementReporter(ctx, conn)
	if err != nil {
		return err
	}
	finish := func(phase string) error {
		next := *cp
		next.Phase, next.SettlementCursor = phase, ""
		if err := s.saveRecords(ctx, run, nil, next, false); err != nil {
			return err
		}
		*cp = next
		return nil
	}
	if !ok {
		return finish(phaseMatch)
	}
	if cp.Phase == phaseSettlements {
		if err := s.ingestPayouts(ctx, run, conn, reporter, sdk.SettlementQuery{From: from, To: to}, deadline, phaseRefresh); err != nil {
			return err
		}
	}
	// A recent run also looks at earlier payouts: they can arrive or fail days later.
	if cp.Phase == phaseRefresh && s.now().Sub(to) > 3*24*time.Hour {
		return finish(phaseMatch)
	}
	if cp.Phase == phaseRefresh {
		return s.ingestPayouts(ctx, run, conn, reporter, sdk.SettlementQuery{From: from.AddDate(0, 0, -payoutRefreshDays), To: from}, deadline, phaseMatch)
	}
	return nil
}

// ingestPayouts reads the payouts of q and then moves the run to phase after. Each payout is
// stored on its own, so a run that a rate limit or its time budget stops goes on with the next
// one. In phaseRefresh only the status of payouts already known with their transactions is read.
func (s *Service) ingestPayouts(ctx context.Context, run *Run, conn *registry.Conn, reporter sdk.SettlementReporter, q sdk.SettlementQuery,
	deadline time.Time, after string) error {
	cp, phase := &run.Checkpoint, run.Checkpoint.Phase
	sconn := s.Registry.SDKConn(conn)
	yield := &jobs.RetryAfter{After: time.Second, Reason: "reconciliation run continues from its checkpoint"}
	for cp.Phase == phase {
		q.Cursor = cp.SettlementCursor
		unreadable := cp.Unreadable
		start := time.Now()
		page, err := reporter.ListSettlements(ctx, sconn, q)
		registry.ObserveCall(conn.AdapterCode, "list_settlements", start, err)
		if err != nil {
			return classifyAdapterError(err)
		}
		var ids []string
		for _, st := range page.Items {
			ids = append(ids, st.ProviderSettlementID)
		}
		onlyRun := run.ID
		if phase == phaseRefresh {
			onlyRun = ""
		}
		// The second look at old payouts does not count again.
		if n, err := s.unreadable(run, cp.Unreadable, page.Unreadable, len(page.Items)); err != nil {
			return err
		} else if phase != phaseRefresh {
			unreadable = n
		}
		known, err := s.knownSettlements(ctx, run, ids, onlyRun)
		if err != nil {
			return err
		}
		for _, st := range page.Items {
			payout := payoutRecord(st)
			if known[st.ProviderSettlementID] && (phase == phaseRefresh || !st.ItemsIncluded) {
				if phase == phaseRefresh {
					if err := s.DB.Tenant(ctx, run.Scope(), func(tx db.Tx) error {
						return s.syncSettlements(ctx, tx, run, []*Record{payout}, false)
					}); err != nil {
						return err
					}
				}
				continue
			}
			recs := append([]*Record{payout}, recordsFromTxns(st.Items, SourceProviderSettlement, st.ProviderSettlementID)...)
			for cursor := ""; !st.ItemsIncluded; {
				items, err := reporter.ListSettlementItems(ctx, sconn, st.ProviderSettlementID, cursor)
				if err != nil {
					return classifyAdapterError(err)
				}
				if unreadable, err = s.unreadable(run, unreadable, items.Unreadable, len(items.Items)); err != nil {
					return err
				}
				recs = append(recs, recordsFromTxns(items.Items, SourceProviderSettlement, st.ProviderSettlementID)...)
				if items.NextCursor == "" || items.NextCursor == cursor {
					break
				}
				cursor = items.NextCursor
			}
			if err := s.saveRecords(ctx, run, recs, *cp, true); err != nil {
				return err
			}
			if !st.ItemsIncluded && time.Now().After(deadline) {
				return yield
			}
		}
		next := *cp
		next.SettlementCursor, next.SettlementPages, next.Unreadable = page.NextCursor, cp.SettlementPages+1, unreadable
		switch page.NextCursor {
		case "":
			next.Phase = after
		case cp.SettlementCursor:
			return &jobs.Permanent{Err: errors.New("the provider returned the same settlement cursor twice")}
		}
		if err := s.saveRecords(ctx, run, nil, next, false); err != nil {
			return err
		}
		*cp = next
		if cp.Phase == phase && time.Now().After(deadline) {
			return yield
		}
	}
	return nil
}

// unreadable adds a page's unreadable records to the run's count. When nothing on a page of some
// length can be read, the provider changed its format: going on would report every payment missing.
func (s *Service) unreadable(run *Run, total, page, read int) (int, error) {
	if page == 0 {
		return total, nil
	}
	if read == 0 && page >= 10 {
		return total, &jobs.Permanent{Err: errors.New("the records of the provider cannot be read")}
	}
	s.Log.Warn("reconciliation: records of the provider could not be read and were left out", "run_id", run.ID, "connection_id", run.ConnectionID, "records", page)
	return total + page, nil
}

func (s *Service) ingestFile(ctx context.Context, run *Run, conn *registry.Conn) error {
	data, f, err := s.Files.ReadAll(ctx, run.Scope(), run.FileID, s.MaxFileBytes)
	if errors.Is(err, files.ErrNotFound) {
		return &jobs.Permanent{Err: errors.New("the report file no longer exists")}
	}
	if err != nil {
		if f != nil && f.Size > s.MaxFileBytes {
			return &jobs.Permanent{Err: err}
		}
		return err
	}
	recs, rep, err := ParseReport(data, conn.SettingString("merchant_account"))
	if err != nil {
		return &jobs.Permanent{Err: fmt.Errorf("the report file could not be imported: %w", err)}
	}
	rep.FileID, rep.SHA256 = f.ID, hex.EncodeToString(f.SHA256)
	next := run.Checkpoint
	next.Phase, next.Import = phaseMatch, rep
	if err := s.saveRecords(ctx, run, recs, next, true); err != nil {
		return err
	}
	run.Checkpoint = next
	return nil
}

// recordsFromTxns normalizes adapter transaction records.
func recordsFromTxns(items []sdk.TxnRecord, source, settlementID string) []*Record {
	out := make([]*Record, 0, len(items))
	for _, it := range items {
		r := &Record{Source: source, Kind: string(it.Kind), ProviderReference: it.ProviderReference,
			ProviderPaymentID: it.ProviderPaymentID, ProviderRefundID: it.ProviderRefundID, SettlementID: it.SettlementID,
			BankReference: it.BankReference, Amount: it.Amount.Amount, Currency: strings.ToUpper(it.Amount.Currency),
			StatusRaw: it.StatusRaw, State: it.State}
		if r.Kind == "" {
			r.Kind = string(sdk.TxnPayment)
		}
		if r.SettlementID == "" {
			r.SettlementID = settlementID
		}
		if r.Amount < 0 {
			r.Amount = -r.Amount
		}
		// TxnRecord fee/tax/net are plain integers: zero everywhere means "not reported".
		if it.Fee != 0 || it.Tax != 0 || it.Net != 0 {
			fee, tax, net := it.Fee, it.Tax, it.Net
			r.Fee, r.Tax, r.Net = &fee, &tax, &net
			if it.BalanceCurrency != "" {
				r.Fee, r.Tax = nil, nil // not comparable with the fee schedule of the payment's currency
			}
		}
		if r.State == "" && r.StatusRaw != "" {
			if r.Kind == string(sdk.TxnRefund) {
				r.State = NormalizeRefundState(r.StatusRaw)
			} else {
				r.State = NormalizePaymentState(r.StatusRaw)
			}
		}
		if !it.OccurredAt.IsZero() {
			t := it.OccurredAt.UTC()
			r.OccurredAt = &t
		}
		if !it.SettledAt.IsZero() {
			t := it.SettledAt.UTC()
			r.SettledAt = &t
		}
		r.SourceKey = it.SourceKey
		if r.SourceKey == "" {
			h := sha256.Sum256([]byte(strings.Join([]string{r.Kind, r.ProviderReference, r.ProviderPaymentID, r.ProviderRefundID,
				strconv.FormatInt(r.Amount, 10)}, "\x1f")))
			r.SourceKey = "derived:" + hex.EncodeToString(h[:16])
		}
		if source == SourceProviderSettlement {
			// Settlement items describe the same transactions as provider_txn records; keep them in
			// their own namespace per settlement.
			r.SourceKey = "item:" + settlementID + ":" + r.SourceKey
		}
		out = append(out, r)
	}
	return out
}

func payoutRecord(st sdk.Settlement) *Record {
	fee, tax, net := st.Fee, st.Tax, st.Net
	r := &Record{Source: SourceProviderSettlement, SourceKey: "settlement:" + st.ProviderSettlementID, Kind: string(sdk.TxnPayout),
		SettlementID: st.ProviderSettlementID, BankReference: st.UTR, Amount: st.Amount.Amount,
		Currency: strings.ToUpper(st.Amount.Currency), Fee: &fee, Tax: &tax, Net: &net, StatusRaw: st.Status}
	if !st.SettledAt.IsZero() {
		t := st.SettledAt.UTC()
		r.SettledAt, r.OccurredAt = &t, &t
	}
	return r
}

const upsertRecord = `INSERT INTO recon_records (tenant_id, environment, connection_id, source, source_key, kind, provider_reference,
		provider_payment_id, provider_refund_id, settlement_id, bank_reference, amount, currency, fee, tax, net, status_at_source,
		state, occurred_at, settled_at, run_id)
	VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,''),NULLIF($9,''),NULLIF($10,''),NULLIF($11,''),$12,$13,$14,$15,$16,
		NULLIF($17,''),NULLIF($18,''),$19,$20,$21)
	ON CONFLICT (connection_id, source, source_key) DO UPDATE SET kind=EXCLUDED.kind,
		provider_reference=EXCLUDED.provider_reference, provider_payment_id=EXCLUDED.provider_payment_id,
		provider_refund_id=EXCLUDED.provider_refund_id, settlement_id=EXCLUDED.settlement_id, bank_reference=EXCLUDED.bank_reference,
		amount=EXCLUDED.amount, currency=EXCLUDED.currency, fee=EXCLUDED.fee, tax=EXCLUDED.tax, net=EXCLUDED.net,
		status_at_source=EXCLUDED.status_at_source, state=EXCLUDED.state, occurred_at=EXCLUDED.occurred_at,
		settled_at=EXCLUDED.settled_at, run_id=EXCLUDED.run_id, updated_at=now()
	WHERE recon_records.tenant_id = EXCLUDED.tenant_id AND recon_records.environment = EXCLUDED.environment`

// saveRecords upserts records (idempotent by source key) and stores the checkpoint in the same
// transaction, so a resumed run never re-reads a page it already persisted.
// withItems says that recs hold the transactions of their payouts too.
func (s *Service) saveRecords(ctx context.Context, run *Run, recs []*Record, cp checkpoint, withItems bool) error {
	sc := run.Scope()
	cpJSON, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		for i := 0; i < len(recs); i += 1000 {
			b := &pgx.Batch{}
			for _, r := range recs[i:min(i+1000, len(recs))] {
				b.Queue(upsertRecord, sc.TenantID, sc.Environment, run.ConnectionID, r.Source, r.SourceKey, r.Kind, r.ProviderReference,
					r.ProviderPaymentID, r.ProviderRefundID, r.SettlementID, r.BankReference, r.Amount, r.Currency, r.Fee, r.Tax, r.Net,
					r.StatusRaw, r.State, r.OccurredAt, r.SettledAt, run.ID)
			}
			if err := tx.SendBatch(ctx, b).Close(); err != nil {
				return fmt.Errorf("save reconciliation records: %w", err)
			}
		}
		if err := s.syncSettlements(ctx, tx, run, recs, withItems); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE reconciliation_runs SET checkpoint=$2 WHERE id=$1 AND tenant_id=$3 AND environment=$4`,
			run.ID, cpJSON, sc.TenantID, sc.Environment)
		return err
	})
}

const recordCols = `id, source, source_key, kind, coalesce(provider_reference,''), coalesce(provider_payment_id,''),
	coalesce(provider_refund_id,''), coalesce(settlement_id,''), coalesce(bank_reference,''), amount, currency, fee, tax, net,
	coalesce(status_at_source,''), coalesce(state,''), occurred_at, settled_at`

func scanRecord(row pgx.Row) (*Record, error) {
	var r Record
	err := row.Scan(&r.ID, &r.Source, &r.SourceKey, &r.Kind, &r.ProviderReference, &r.ProviderPaymentID, &r.ProviderRefundID,
		&r.SettlementID, &r.BankReference, &r.Amount, &r.Currency, &r.Fee, &r.Tax, &r.Net, &r.StatusRaw, &r.State, &r.OccurredAt, &r.SettledAt)
	r.Currency = strings.TrimSpace(r.Currency)
	return &r, err
}

func (s *Service) loadRecords(ctx context.Context, sc db.Scope, runID, connID string) ([]*Record, error) {
	var out []*Record
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+recordCols+` FROM recon_records WHERE run_id=$1 AND connection_id=$2 AND tenant_id=$3
			AND environment=$4 ORDER BY id`, runID, connID, sc.TenantID, sc.Environment)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanRecord(rows)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

const attemptCols = `a.id, a.payment_id, a.connection_id, a.provider_reference, coalesce(a.provider_payment_id,''), a.status, a.amount,
	a.amount_captured, a.currency, coalesce(a.method_type,''), coalesce(a.method_details->>'card_network',''),
	coalesce(a.method_details->>'card_type',''), coalesce(a.method_details->>'card_issuer_country',''), a.completed_at`

func scanAttempt(row pgx.Row) (*Attempt, error) {
	var a Attempt
	err := row.Scan(&a.ID, &a.PaymentID, &a.ConnectionID, &a.ProviderReference, &a.ProviderPaymentID, &a.Status, &a.Amount,
		&a.AmountCaptured, &a.Currency, &a.Method, &a.CardNetwork, &a.CardType, &a.CardCountry, &a.CompletedAt)
	a.Currency = strings.TrimSpace(a.Currency)
	return &a, err
}

func queryAttempts(ctx context.Context, tx db.Tx, q string, args ...any) ([]*Attempt, error) {
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Attempt
	for rows.Next() {
		a, err := scanAttempt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// loadPayMesh loads the attempts and refunds referenced by records (by either key).
func (s *Service) loadPayMesh(ctx context.Context, sc db.Scope, connID string, recs []*Record) ([]*Attempt, []*Refund, error) {
	var payRefs, payIDs, rfdRefs, rfdIDs []string
	for _, r := range recs {
		switch sdk.TxnKind(r.Kind) {
		case sdk.TxnPayment:
			if r.ProviderReference != "" {
				payRefs = append(payRefs, r.ProviderReference)
			}
			if r.ProviderPaymentID != "" {
				payIDs = append(payIDs, r.ProviderPaymentID)
			}
		case sdk.TxnRefund:
			if r.ProviderReference != "" {
				rfdRefs = append(rfdRefs, r.ProviderReference)
			}
			if r.ProviderRefundID != "" {
				rfdIDs = append(rfdIDs, r.ProviderRefundID)
			}
		}
	}
	var atts []*Attempt
	var rfds []*Refund
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		for i := 0; i < max(len(payRefs), len(payIDs)); i += 1000 {
			got, err := queryAttempts(ctx, tx, `SELECT `+attemptCols+` FROM payment_attempts a
				WHERE a.connection_id=$1 AND a.tenant_id=$2 AND a.environment=$3 AND (a.provider_reference = ANY($4) OR a.provider_payment_id = ANY($5))`,
				connID, sc.TenantID, sc.Environment, window(payRefs, i), window(payIDs, i))
			if err != nil {
				return err
			}
			atts = append(atts, got...)
		}
		for i := 0; i < max(len(rfdRefs), len(rfdIDs)); i += 1000 {
			rows, err := tx.Query(ctx, `SELECT id, payment_id, attempt_id, provider_reference, coalesce(provider_refund_id,''), status, amount, currency
				FROM refunds WHERE connection_id=$1 AND tenant_id=$2 AND environment=$3 AND (provider_reference = ANY($4) OR provider_refund_id = ANY($5))`,
				connID, sc.TenantID, sc.Environment, window(rfdRefs, i), window(rfdIDs, i))
			if err != nil {
				return err
			}
			for rows.Next() {
				var f Refund
				if err := rows.Scan(&f.ID, &f.PaymentID, &f.AttemptID, &f.ProviderReference, &f.ProviderRefundID, &f.Status, &f.Amount, &f.Currency); err != nil {
					rows.Close()
					return err
				}
				f.Currency = strings.TrimSpace(f.Currency)
				rfds = append(rfds, &f)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	return dedupeAttempts(atts), rfds, err
}

func window(xs []string, i int) []string {
	if i >= len(xs) {
		return []string{}
	}
	return xs[i:min(i+1000, len(xs))]
}

func dedupeAttempts(in []*Attempt) []*Attempt {
	seen := map[string]bool{}
	out := in[:0]
	for _, a := range in {
		if !seen[a.ID] {
			seen[a.ID] = true
			out = append(out, a)
		}
	}
	return out
}

// loadUnreported returns PayMesh successes in the window that no provider record of the source
// (from any run) references.
func (s *Service) loadUnreported(ctx context.Context, sc db.Scope, connID, source string, from, to time.Time) ([]*Attempt, error) {
	var out []*Attempt
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		out, err = queryAttempts(ctx, tx, `SELECT `+attemptCols+` FROM payment_attempts a
			WHERE a.connection_id=$1 AND a.tenant_id=$2 AND a.environment=$3 AND a.status='succeeded'
			  AND a.completed_at >= $4 AND a.completed_at < $5
			  AND NOT EXISTS (SELECT 1 FROM recon_records r WHERE r.connection_id = a.connection_id AND r.source = $6
			    AND r.kind = 'payment' AND (r.provider_reference = a.provider_reference
			      OR (a.provider_payment_id IS NOT NULL AND r.provider_payment_id = a.provider_payment_id)))
			ORDER BY a.completed_at, a.id`, connID, sc.TenantID, sc.Environment, from, to, source)
		return err
	})
	return out, err
}

// connInt reads an integer connection setting.
func connInt(conn *registry.Conn, key string) (int64, bool) {
	v := conn.SettingString(key)
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func (s *Service) tolerance(conn *registry.Conn) Tolerance {
	t := s.FeeTolerance
	if v, ok := connInt(conn, "recon_fee_tolerance"); ok {
		t.Abs = v
	}
	if v, ok := connInt(conn, "recon_fee_tolerance_bps"); ok {
		t.BPS = v
	}
	return t
}

func (s *Service) unsettledAfter(conn *registry.Conn) time.Duration {
	if v, ok := connInt(conn, "settlement_days"); ok && v > 0 && v < 365 {
		return time.Duration(v) * 24 * time.Hour
	}
	return s.UnsettledAfter
}

func (s *Service) matchAndFinish(ctx context.Context, run *Run, conn *registry.Conn) error {
	sc := run.Scope()
	recs, err := s.loadRecords(ctx, sc, run.ID, conn.ID)
	if err != nil {
		return err
	}
	var txns, payouts, allItems []*Record
	items := map[string][]*Record{}
	settled := map[string]bool{}
	settlementReported := false
	for _, r := range recs {
		if r.Source == SourceProviderSettlement {
			settlementReported = true
			if r.Kind == string(sdk.TxnPayout) {
				payouts = append(payouts, r)
				continue
			}
			items[r.SettlementID] = append(items[r.SettlementID], r)
			allItems = append(allItems, r)
			if r.ProviderPaymentID != "" {
				settled[r.ProviderPaymentID] = true
			}
			continue
		}
		if r.SettledAt != nil || r.SettlementID != "" {
			settlementReported = true
		}
		txns = append(txns, r)
	}
	_, lists, err := s.transactionLister(ctx, conn)
	if err != nil {
		return err
	}
	// Without a list of transactions, the payouts say what the provider knows.
	fromPayouts := len(txns) == 0 && ((run.Source == "file" && len(allItems) > 0) || (run.Source != "file" && !lists))
	if fromPayouts {
		more, err := s.siblings(ctx, sc, run, allItems)
		if err != nil {
			return err
		}
		txns = append(allItems, more...)
	} else if settlementReported {
		var ids []string
		for _, r := range txns {
			if r.Kind == string(sdk.TxnPayment) && r.ProviderPaymentID != "" && !settled[r.ProviderPaymentID] {
				ids = append(ids, r.ProviderPaymentID)
			}
		}
		if err := s.settledBefore(ctx, sc, conn.ID, ids, settled); err != nil {
			return err
		}
	}
	atts, rfds, err := s.loadPayMesh(ctx, sc, conn.ID, txns)
	if err != nil {
		return err
	}
	now := s.now()
	m := &Matcher{Fees: conn.Fees, Tolerance: s.tolerance(conn), SettlementReported: settlementReported, Settled: settled,
		UnsettledAfter: s.unsettledAfter(conn), FromPayouts: fromPayouts, Now: now}
	results := m.Match(txns, NewIndex(atts, rfds))
	results = append(results, CheckSettlements(payouts, items)...)
	from, to := run.window()
	source := SourceProviderTxn
	if fromPayouts {
		source = SourceProviderSettlement
		// A test account without payouts never pays out.
		if run.Environment != "live" {
			if known, err := s.hasSettlements(ctx, sc, conn.ID); err != nil {
				return err
			} else if !known {
				to = from
			}
		}
	}
	unreported, err := s.loadUnreported(ctx, sc, conn.ID, source, from, to)
	if err != nil {
		return err
	}
	var missing []Result
	var pending int
	if fromPayouts {
		missing, pending = NotPaidOut(unreported, now, m.UnsettledAfter)
	} else {
		missing, pending = MissingAtProvider(unreported, now, s.MissingAfter)
	}
	results = append(results, missing...)
	for i := range results {
		switch {
		case results[i].Auto == nil:
		case run.Source == "provider_api":
			s.autoResolve(ctx, conn, &results[i])
		default:
			// A file is only as trustworthy as whoever uploaded it: it never changes payment or
			// refund state. The provider is asked instead and the item stays open for review.
			s.requestInquiry(ctx, sc, &results[i])
		}
	}
	sum := summarize(results, txns, payouts, int64(pending), run.Checkpoint.Import, run.Source == "file")
	sum.Unreadable = int64(run.Checkpoint.Unreadable)
	sum.Records = int64(len(recs))
	if err := s.writeItems(ctx, run, results); err != nil {
		return err
	}
	return s.complete(ctx, run, sum)
}

// autoResolve applies an allowed outcome through the state machine (source = reconciliation)
// and checks that the PayMesh object now agrees with the provider.
func (s *Service) autoResolve(ctx context.Context, conn *registry.Conn, r *Result) {
	if s.Observer == nil {
		return
	}
	obs := observation(r.Auto, sdk.SourceReconciliation, s.now())
	if err := s.Observer.ApplyObservation(ctx, conn, obs); err != nil {
		r.AutoError = "the state machine did not accept the provider outcome"
		s.Log.Warn("reconciliation: auto-resolution failed", "connection_id", conn.ID, "subject", r.Subject, "error", err)
		return
	}
	state, err := s.currentState(ctx, conn.Scope(), r.Auto)
	if err != nil {
		r.AutoError = "could not verify the resolution"
		return
	}
	if r.Auto.Kind == "refund" {
		r.AutoResolved = refundClass(state) == refundClass(r.Auto.State)
	} else {
		r.AutoResolved = stateClass(state) == stateClass(r.Auto.State)
	}
	if !r.AutoResolved {
		r.AutoError = "the state machine kept state " + state
	}
}

// jobAttemptInquire is payments.JobAttemptInquire (one status inquiry of an attempt).
const jobAttemptInquire = "attempt.inquire"

// requestInquiry asks for a provider status check of the object a file run disagrees with:
// an attempt inquiry job, or an earlier due check of a refund still in flight. The answer goes
// through the state machine like any other provider observation.
func (s *Service) requestInquiry(ctx context.Context, sc db.Scope, r *Result) {
	err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if r.Auto.Kind == "refund" {
			_, err := tx.Exec(ctx, `UPDATE refunds SET next_status_check_at=now() WHERE id=$1 AND tenant_id=$2 AND environment=$3
				AND status IN ('processing','unknown')`, r.Auto.Refund.ID, sc.TenantID, sc.Environment)
			return err
		}
		id := r.Auto.Attempt.ID
		return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: jobAttemptInquire, TenantID: sc.TenantID, Environment: sc.Environment,
			Payload: map[string]string{"attempt_id": id}, UniqueKey: "attempt.inquire:" + id})
	})
	if err != nil {
		r.AutoError = "a file run does not change state, and the provider status check could not be requested"
		s.Log.Warn("reconciliation: status check request failed", "subject", r.Subject, "error", err)
		return
	}
	r.AutoError = "a file run does not change state; a provider status check was requested"
}

func (s *Service) currentState(ctx context.Context, sc db.Scope, a *Action) (string, error) {
	var st string
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		if a.Kind == "refund" {
			return tx.QueryRow(ctx, `SELECT status FROM refunds WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
				a.Refund.ID, sc.TenantID, sc.Environment).Scan(&st)
		}
		return tx.QueryRow(ctx, `SELECT status FROM payment_attempts WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
			a.Attempt.ID, sc.TenantID, sc.Environment).Scan(&st)
	})
	return st, err
}

// observation converts a provider record into a state-machine observation for the PayMesh
// object the action targets.
func observation(a *Action, src sdk.ObservationSource, now time.Time) sdk.Observation {
	rec := a.Record
	if a.Kind == "refund" {
		ro := sdk.RefundObservation{State: sdk.RefundState(a.State), ProviderRefundID: rec.ProviderRefundID,
			ProviderStatusRaw: rec.StatusRaw, Amount: sdk.Money{Amount: rec.Amount, Currency: rec.Currency}, ObservedAt: now, Source: src}
		if refundClass(a.State) == "failure" {
			ro.Failure = sdk.NewFailure(sdk.FailUnknown, rec.StatusRaw, "reported "+a.State+" in provider reconciliation data")
		}
		return sdk.Observation{Kind: sdk.ObsRefund, EventType: "reconciliation", Refund: &ro,
			RefundRef: &sdk.RefundRef{RefundID: a.Refund.ID, ProviderReference: a.Refund.ProviderReference, ProviderRefundID: rec.ProviderRefundID}}
	}
	po := sdk.PaymentObservation{State: sdk.AttemptState(a.State), ProviderPaymentID: rec.ProviderPaymentID,
		ProviderStatusRaw: rec.StatusRaw, ObservedAt: now, Source: src}
	switch sdk.AttemptState(a.State) {
	case sdk.AttemptSucceeded:
		po.AmountAuthorized, po.AmountCaptured = rec.Amount, rec.Amount
	case sdk.AttemptAuthorized:
		po.AmountAuthorized = rec.Amount
	case sdk.AttemptExpired:
		po.Failure = sdk.NewFailure(sdk.FailExpired, rec.StatusRaw, "reported expired in provider reconciliation data")
	case sdk.AttemptCancelled:
		po.Failure = sdk.NewFailure(sdk.FailCancelled, rec.StatusRaw, "reported cancelled in provider reconciliation data")
	case sdk.AttemptFailed:
		po.Failure = sdk.NewFailure(sdk.FailUnknown, rec.StatusRaw, "reported failed in provider reconciliation data")
	}
	if rec.Fee != nil {
		po.ProviderFee = &sdk.Money{Amount: *rec.Fee, Currency: rec.Currency}
	}
	if rec.Tax != nil {
		po.ProviderTax = &sdk.Money{Amount: *rec.Tax, Currency: rec.Currency}
	}
	// Address the attempt by id only: the record's provider payment id may be new to PayMesh
	// (lost create response) and is merged into the attempt by the state machine.
	return sdk.Observation{Kind: sdk.ObsPayment, EventType: "reconciliation", Payment: &po, PaymentRef: &sdk.PaymentRef{AttemptID: a.Attempt.ID}}
}

func summarize(results []Result, txns, payouts []*Record, pending int64, imp *ImportReport, file bool) *Summary {
	sum := &Summary{Counts: map[string]int64{}, Amounts: map[string]int64{}, PendingReport: pending, Import: imp}
	for i := range results {
		r := &results[i]
		sum.Counts[r.Outcome]++
		sum.Amounts[r.Outcome] += absInt(r.Amount)
		if r.ActualFee != nil && r.EstimatedFee != nil {
			sum.FeesActual += *r.ActualFee
			sum.FeesEstimated += *r.EstimatedFee
		}
		switch {
		case r.AutoResolved:
			sum.AutoResolved++
		case r.Outcome != OutcomeMatched:
			sum.Open++
		}
	}
	for _, r := range txns {
		if file && r.Kind == string(sdk.TxnPayout) {
			payouts = append(payouts, r)
		}
	}
	for _, p := range payouts {
		if p.Net != nil {
			sum.NetSettled += *p.Net
		}
	}
	if len(payouts) == 0 {
		for _, r := range txns {
			if r.Net != nil && (r.SettledAt != nil || r.SettlementID != "") {
				sum.NetSettled += *r.Net
			}
		}
	}
	return sum
}

func recordDetails(r *Record) map[string]any {
	d := map[string]any{"record_id": r.ID, "source": r.Source, "source_key": r.SourceKey, "kind": r.Kind, "amount": r.Amount,
		"currency": r.Currency}
	for k, v := range map[string]string{"provider_reference": r.ProviderReference, "provider_payment_id": r.ProviderPaymentID,
		"provider_refund_id": r.ProviderRefundID, "settlement_id": r.SettlementID, "bank_reference": r.BankReference,
		"state": r.State, "status_raw": r.StatusRaw} {
		if v != "" {
			d[k] = v
		}
	}
	for k, v := range map[string]*int64{"fee": r.Fee, "tax": r.Tax, "net": r.Net} {
		if v != nil {
			d[k] = *v
		}
	}
	if r.OccurredAt != nil {
		d["occurred_at"] = r.OccurredAt.UTC()
	}
	if r.SettledAt != nil {
		d["settled_at"] = r.SettledAt.UTC()
	}
	return d
}

// itemFromResult builds the stored item. Details are documented and stable within an API
// version: reason, amount, currency, method?, occurred_at?, records[], paymesh{}, actual_fee?,
// estimated_fee?, auto_resolution?.
func itemFromResult(run *Run, r *Result, now time.Time) *Item {
	it := &Item{ID: ids.New(ids.ReconItem), TenantID: run.TenantID, Environment: run.Environment, RunID: run.ID, Outcome: r.Outcome,
		Subject: r.Subject, AmountDifference: r.AmountDifference, CreatedAt: now}
	d := map[string]any{"reason": r.Reason, "amount": r.Amount, "currency": r.Currency}
	if r.Method != "" {
		d["method"] = r.Method
	}
	recs := make([]map[string]any, 0, len(r.Records))
	for _, rec := range r.Records {
		it.RecordIDs = append(it.RecordIDs, rec.ID)
		recs = append(recs, recordDetails(rec))
	}
	d["records"] = recs
	if len(r.Records) > 0 && r.Records[0].OccurredAt != nil {
		d["occurred_at"] = r.Records[0].OccurredAt.UTC()
	} else if r.Attempt != nil && r.Attempt.CompletedAt != nil {
		d["occurred_at"] = r.Attempt.CompletedAt.UTC()
	}
	switch {
	case r.Attempt != nil:
		it.ObjectType, it.ObjectID = "attempt", r.Attempt.ID
		d["paymesh"] = map[string]any{"attempt_id": r.Attempt.ID, "payment_id": r.Attempt.PaymentID, "status": r.Attempt.Status,
			"amount": r.Attempt.Amount, "amount_captured": r.Attempt.AmountCaptured, "currency": r.Attempt.Currency,
			"provider_reference": r.Attempt.ProviderReference, "provider_payment_id": r.Attempt.ProviderPaymentID}
	case r.Refund != nil:
		it.ObjectType, it.ObjectID = "refund", r.Refund.ID
		d["paymesh"] = map[string]any{"refund_id": r.Refund.ID, "payment_id": r.Refund.PaymentID, "attempt_id": r.Refund.AttemptID,
			"status": r.Refund.Status, "amount": r.Refund.Amount, "currency": r.Refund.Currency,
			"provider_reference": r.Refund.ProviderReference, "provider_refund_id": r.Refund.ProviderRefundID}
	}
	if r.ActualFee != nil {
		d["actual_fee"] = *r.ActualFee
	}
	if r.EstimatedFee != nil {
		d["estimated_fee"] = *r.EstimatedFee
		d["estimated_fee_source"] = "merchant fee schedule"
	}
	it.Status = ItemOpen
	switch {
	case r.Outcome == OutcomeMatched:
		// Matched items document the run; they are not part of the discrepancy queue.
		it.Status = ItemResolved
	case r.AutoResolved:
		it.Status, it.Resolution, it.ResolvedBy = ItemAutoResolved, ResolutionAcceptProvider, SystemActor
		t := now
		it.ResolvedAt = &t
	}
	if r.Auto != nil {
		ar := map[string]any{"target_state": r.Auto.State, "applied": r.AutoResolved}
		if r.AutoError != "" {
			ar["error"] = r.AutoError
		}
		d["auto_resolution"] = ar
	}
	it.Details = d
	return it
}

// writeItems persists a run's items in batches. Earlier open items about the same subjects are
// superseded, and each new open discrepancy emits reconciliation.discrepancy_detected. A
// resumed run first removes the items a previous attempt wrote.
func (s *Service) writeItems(ctx context.Context, run *Run, results []Result) error {
	sc := run.Scope()
	if err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM reconciliation_items WHERE run_id=$1 AND tenant_id=$2`, run.ID, sc.TenantID)
		return err
	}); err != nil {
		return err
	}
	const batch = 500
	for i := 0; i < len(results); i += batch {
		chunk := results[i:min(i+batch, len(results))]
		err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
			now := s.now().UTC()
			b := &pgx.Batch{}
			subjects := make([]string, 0, len(chunk))
			var open []*Item
			for j := range chunk {
				it := itemFromResult(run, &chunk[j], now)
				details, err := json.Marshal(it.Details)
				if err != nil {
					return err
				}
				b.Queue(`INSERT INTO reconciliation_items (id, tenant_id, environment, run_id, outcome, paymesh_object_type, paymesh_object_id,
						record_ids, details, amount_difference, status, resolution, resolved_by, resolved_at, subject, created_at)
					VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),$8,$9,$10,$11,NULLIF($12,''),NULLIF($13,''),$14,$15,$16)`,
					it.ID, sc.TenantID, sc.Environment, run.ID, it.Outcome, it.ObjectType, it.ObjectID, it.RecordIDs, details,
					it.AmountDifference, it.Status, it.Resolution, it.ResolvedBy, it.ResolvedAt, it.Subject, it.CreatedAt)
				subjects = append(subjects, it.Subject)
				if it.Status == ItemOpen {
					open = append(open, it)
				}
			}
			if err := tx.SendBatch(ctx, b).Close(); err != nil {
				return fmt.Errorf("insert reconciliation items: %w", err)
			}
			if _, err := tx.Exec(ctx, `UPDATE reconciliation_items SET status='resolved', resolution=$4, resolved_by=$5, resolved_at=now(),
					note='superseded by reconciliation run ' || $3
				WHERE tenant_id=$1 AND environment=$2 AND status='open' AND run_id <> $3 AND subject = ANY($6)`,
				sc.TenantID, sc.Environment, run.ID, ResolutionSuperseded, SystemActor, subjects); err != nil {
				return err
			}
			for _, it := range open {
				if _, err := outbox.Emit(ctx, tx, sc, outbox.Event{Type: EventDiscrepancy, ObjectType: "reconciliation_item",
					ObjectID: it.ID, Sequence: 1, Object: it.Render()}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) complete(ctx context.Context, run *Run, sum *Summary) error {
	sc := run.Scope()
	sumJSON, err := json.Marshal(sum)
	if err != nil {
		return err
	}
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		countItems(tx, sum)
		done, err := scanRun(tx.QueryRow(ctx, `UPDATE reconciliation_runs SET status='completed', summary=$2, completed_at=now(), error=NULL
			WHERE id=$1 AND tenant_id=$3 RETURNING `+runCols, run.ID, sumJSON, sc.TenantID))
		if err != nil {
			return err
		}
		_, err = outbox.Emit(ctx, tx, sc, outbox.Event{Type: EventCompleted, ObjectType: "reconciliation_run", ObjectID: run.ID,
			Sequence: 1, Object: done.Render()})
		return err
	})
}
