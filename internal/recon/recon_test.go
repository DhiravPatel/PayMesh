package recon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/metrics/metricstest"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// fakeObserver stands in for payments.Engine: it records observations and applies the
// reported state to the attempt or refund row.
type fakeObserver struct {
	d   *db.DB
	mu  sync.Mutex
	obs []sdk.Observation
}

func (f *fakeObserver) ApplyObservation(ctx context.Context, conn *registry.Conn, o sdk.Observation) error {
	f.mu.Lock()
	f.obs = append(f.obs, o)
	f.mu.Unlock()
	return f.d.Tenant(ctx, conn.Scope(), func(tx db.Tx) error {
		if o.Kind == sdk.ObsRefund {
			_, err := tx.Exec(ctx, `UPDATE refunds SET status=$2 WHERE id=$1 AND tenant_id=$3`, o.RefundRef.RefundID, string(o.Refund.State), conn.TenantID)
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE payment_attempts SET status=$2 WHERE id=$1 AND tenant_id=$3`, o.PaymentRef.AttemptID, string(o.Payment.State), conn.TenantID)
		return err
	})
}

func (f *fakeObserver) sources() []sdk.ObservationSource {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sdk.ObservationSource
	for _, o := range f.obs {
		if o.Payment != nil {
			out = append(out, o.Payment.Source)
		} else if o.Refund != nil {
			out = append(out, o.Refund.Source)
		}
	}
	return out
}

type env struct {
	t    *testing.T
	ctx  context.Context
	d    *db.DB
	sc   db.Scope
	s    *Service
	f    *files.Service
	obs  *fakeObserver
	conn string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	d := testdb.New(t)
	contract.Events(t, d)
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	sbx := all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: "http://localhost:8080"})
	reg, err := registry.New(d, v, append(all.Providers(), sbx), "http://localhost:8080", true, log)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, ctx: context.Background(), d: d, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_recon"), Environment: "test"}}
	e.f = files.New(d, v)
	e.obs = &fakeObserver{d: d}
	e.s = New(d, reg, e.f, e.obs, log)
	e.conn = ids.New(ids.Connection)
	e.exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies, fees)
		VALUES ($1,$2,$3,'sandbox','Sandbox','active','{"upi":["intent"]}','{INR}','[{"method":"upi","percent_bps":200,"fixed":0}]')`,
		e.conn, e.sc.TenantID, e.sc.Environment)
	return e
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if err := e.d.System(e.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(e.ctx, q, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.d.System(e.ctx, func(tx db.Tx) error { return tx.QueryRow(e.ctx, q, args...).Scan(&n) }); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) attempt(ref, status string, amount int64, completed time.Time) string {
	e.t.Helper()
	id := ids.New(ids.Attempt)
	e.exec(`INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version,
			routing_decision_id, provider_reference, amount, currency, method_type, status, completed_at, created_at)
		VALUES ($1,$2,$3,$4,1,$5,'sandbox','1','rd_test',$6,$7,'INR','upi',$8,$9,$9)`,
		id, ids.New(ids.Payment), e.sc.TenantID, e.sc.Environment, e.conn, ref, amount, status, completed)
	return id
}

func (e *env) run(p CreateParams) *Run {
	e.t.Helper()
	p.ConnectionID = e.conn
	run, err := e.s.CreateRun(e.ctx, e.sc, p)
	if err != nil {
		e.t.Fatal(err)
	}
	for range 10 {
		err = e.s.Execute(e.ctx, e.sc, run.ID)
		if err == nil {
			break
		}
		var ra *jobs.RetryAfter
		if !errors.As(err, &ra) {
			e.t.Fatalf("execute: %v", err)
		}
	}
	got, err := e.s.GetRun(e.ctx, e.sc, run.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	if got.Status != runCompleted {
		e.t.Fatalf("run %s status %s (%s)", got.ID, got.Status, got.Error)
	}
	return got
}

func (e *env) items(runID string) map[string][]*Item {
	e.t.Helper()
	items, _, err := e.s.ListItems(e.ctx, e.sc, runID, ItemFilter{Limit: 100})
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string][]*Item{}
	for _, it := range items {
		out[it.Outcome] = append(out[it.Outcome], it)
	}
	return out
}

func TestFileRun(t *testing.T) {
	e := newEnv(t)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -3)
	at := day.Add(10 * time.Hour)
	a1 := e.attempt("ref_1", "succeeded", 10000, at)
	a2 := e.attempt("ref_2", "unknown", 5000, at)
	a3 := e.attempt("ref_3", "succeeded", 7000, at)
	e.attempt("ref_4", "succeeded", 3000, at)
	a5 := e.attempt("ref_5", "failed", 4000, at)
	ts := at.Format(time.RFC3339)
	csv := "id,reference,amount,currency,fee,status,occurred_at\n" +
		"t1,ref_1,100.00,INR,2.00,captured," + ts + "\n" +
		"t2,ref_2,50.00,INR,1.00,captured," + ts + "\n" +
		"t4,ref_4,29.00,INR,,captured," + ts + "\n" +
		"t5,ref_5,40.00,INR,0.80,captured," + ts + "\n" +
		"tx,ref_x,70.00,INR,,captured," + ts + "\n" +
		"bad,,1,INR,,captured," + ts + "\n"
	f, _, err := e.f.Put(e.ctx, e.sc, files.PutParams{Purpose: files.PurposeReconciliation, Filename: "r.csv"}, []byte(csv))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{OutcomeMatched: 1, OutcomeStatusMismatch: 2, OutcomeAmountMismatch: 1, OutcomeMissingInPayMesh: 1,
		OutcomeMissingAtProvider: 1}
	counted := map[string]float64{}
	for k, v := range want {
		counted[`paymesh_reconciliation_items_total{outcome="`+k+`"}`] = float64(v)
	}
	var run *Run
	metricstest.Want(t, []string{metrics.ReconciliationItemsTotal}, counted, func() {
		run = e.run(CreateParams{Source: "file", FileID: f.ID, PeriodStart: day, PeriodEnd: day})
		// The job runs again after the run completed (its own completion was lost).
		if err := e.s.Execute(e.ctx, e.sc, run.ID); err != nil {
			t.Fatal(err)
		}
	})
	sum := run.Summary
	for k, v := range want {
		if sum.Counts[k] != v {
			t.Errorf("count %s = %d, want %d (summary %+v)", k, sum.Counts[k], v, sum.Counts)
		}
	}
	if sum.AutoResolved != 0 || sum.Open != 5 || sum.Records != 5 || sum.FeesActual != 200 || sum.FeesEstimated != 200 {
		t.Errorf("summary %+v", sum)
	}
	if sum.Import == nil || sum.Import.Accepted != 5 || sum.Import.Rejected != 1 || sum.Import.FileID != f.ID {
		t.Errorf("import report %+v", sum.Import)
	}
	// An uploaded file never changes payment state: the unknown attempt and the late success
	// are left for review and the provider is asked about them instead.
	if src := e.obs.sources(); len(src) != 0 {
		t.Fatalf("a file run applied observations %v", src)
	}
	for id, st := range map[string]string{a2: "unknown", a5: "failed"} {
		if n := e.count(`SELECT count(*) FROM payment_attempts WHERE id=$1 AND status=$2`, id, st); n != 1 {
			t.Errorf("attempt %s changed by a file run", id)
		}
		if n := e.count(`SELECT count(*) FROM jobs WHERE kind=$1 AND unique_key=$2`, jobAttemptInquire, "attempt.inquire:"+id); n != 1 {
			t.Errorf("no status inquiry for attempt %s", id)
		}
	}
	items := e.items(run.ID)
	if it := items[OutcomeMatched][0]; it.ObjectID != a1 || it.Status != ItemResolved {
		t.Errorf("matched item %+v", it)
	}
	for _, it := range items[OutcomeStatusMismatch] {
		ar, _ := it.Details["auto_resolution"].(map[string]any)
		if it.Status != ItemOpen || ar["applied"] != false {
			t.Errorf("status mismatch item %+v", it)
		}
	}
	if it := items[OutcomeMissingAtProvider][0]; it.ObjectID != a3 || it.Status != ItemOpen {
		t.Errorf("missing at provider %+v", it)
	}
	if it := items[OutcomeAmountMismatch][0]; it.AmountDifference == nil || *it.AmountDifference != -100 {
		t.Errorf("amount mismatch %+v", it)
	}
	if n := e.count(`SELECT count(*) FROM outbox_events WHERE type=$1`, EventDiscrepancy); n != 5 {
		t.Errorf("discrepancy events %d", n)
	}
	if n := e.count(`SELECT count(*) FROM outbox_events WHERE type=$1 AND object_id=$2`, EventCompleted, run.ID); n != 1 {
		t.Errorf("completed events %d", n)
	}

	// Fee audit over the period: only attempts whose provider record matched carry fees (the
	// status mismatches are classified before fees).
	fa, err := e.s.FeeAudit(e.ctx, e.sc, e.conn, day, day.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if len(fa.Rows) != 1 || fa.Rows[0].N != 1 || fa.Rows[0].ActualFees != 200 || fa.Rows[0].EstimatedFees != 200 {
		b, _ := json.Marshal(fa)
		t.Errorf("fee audit %s", b)
	}

	// TST-RCN-001: importing the same file again adds no records; the new run supersedes the
	// open items of the first about the same subjects.
	run2 := e.run(CreateParams{Source: "file", FileID: f.ID, PeriodStart: day, PeriodEnd: day})
	if n := e.count(`SELECT count(*) FROM recon_records`); n != 5 {
		t.Errorf("records after re-import %d", n)
	}
	if run2.Summary.Counts[OutcomeMatched] != 1 || run2.Summary.Open != 5 {
		t.Errorf("second run %+v", run2.Summary)
	}
	if n := e.count(`SELECT count(*) FROM reconciliation_items WHERE status='open'`); n != 5 {
		t.Errorf("open items %d", n)
	}
	if n := e.count(`SELECT count(*) FROM reconciliation_items WHERE run_id=$1 AND resolution='superseded'`, run.ID); n != 5 {
		t.Errorf("superseded %d", n)
	}

	// TST-RCN-009: manual resolutions are audited and change state only through observations.
	items = e.items(run2.ID)
	am := items[OutcomeAmountMismatch][0]
	actor := Actor{Type: "user", ID: "usr_fin", IP: "10.0.0.1", RequestID: "req_1"}
	if _, err := e.s.Resolve(e.ctx, e.sc, am.ID, ResolveParams{Resolution: ResolutionWriteOff}, actor); err == nil {
		t.Fatal("resolution without a note accepted")
	}
	res, err := e.s.Resolve(e.ctx, e.sc, am.ID, ResolveParams{Resolution: ResolutionWriteOff, Note: "bank charge"}, actor)
	if err != nil || res.Status != ItemResolved || res.Resolution != ResolutionWriteOff || res.ResolvedBy != "usr_fin" {
		t.Fatalf("resolve: %v %+v", err, res)
	}
	_, err = e.s.Resolve(e.ctx, e.sc, am.ID, ResolveParams{Resolution: ResolutionIgnore, Note: "again"}, actor)
	if ae, ok := apierr.As(err); !ok || ae.Code != "state_transition_invalid" {
		t.Fatalf("second resolve: %v", err)
	}
	mp := items[OutcomeMissingInPayMesh][0]
	if _, err := e.s.Resolve(e.ctx, e.sc, mp.ID, ResolveParams{Resolution: ResolutionLinkToAttempt, Note: "lost reference", AttemptID: a3},
		actor); err != nil {
		t.Fatal(err)
	}
	src := e.obs.sources()
	if src[len(src)-1] != sdk.SourceManual {
		t.Fatalf("manual observation source %v", src)
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE action='reconciliation_item.resolved' AND actor_id='usr_fin'`); n != 2 {
		t.Errorf("audit rows %d", n)
	}
}

func TestProviderAPIRun(t *testing.T) {
	e := newEnv(t)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
	at := day.Add(12 * time.Hour)
	// 205 successes: two pages of the sandbox lister (200 per page).
	for i := range 205 {
		ref := fmt.Sprintf("ref_%03d", i)
		e.attempt(ref, "succeeded", 1000, at)
		e.exec(`INSERT INTO sandbox_objects (id, tenant_id, environment, connection_id, kind, reference, amount, currency, state, scenario,
				data, created_at, updated_at)
			VALUES ($1,$2,$3,$4,'payment',$5,1000,'INR','succeeded','success',$6,$7,$7)`,
			fmt.Sprintf("sbx_pay_%03d", i), e.sc.TenantID, e.sc.Environment, e.conn, ref, `{"captured":1000,"fee":20}`, at)
	}
	run := e.run(CreateParams{Source: "provider_api", PeriodStart: day, PeriodEnd: day})
	if run.Summary.Counts[OutcomeMatched] != 206 || run.Summary.Records != 411 || // 205 payments, and the day's payout with them
		run.Summary.NetSettled != 205*980 || run.Checkpoint.TxnPages != 2 {
		t.Fatalf("summary %+v checkpoint %+v", run.Summary, run.Checkpoint)
	}
	// Scheduled runs are unique per connection and period.
	p := CreateParams{ConnectionID: e.conn, Source: "provider_api", PeriodStart: day, PeriodEnd: day, Origin: "scheduled"}
	if r, err := e.s.CreateRun(e.ctx, e.sc, p); err != nil || r == nil {
		t.Fatalf("first scheduled: %v", err)
	}
	if r, err := e.s.CreateRun(e.ctx, e.sc, p); err != nil || r != nil {
		t.Fatalf("second scheduled: %v %v", r, err)
	}
	// Validation.
	if _, err := e.s.CreateRun(e.ctx, e.sc, CreateParams{ConnectionID: e.conn, Source: "file", PeriodStart: day, PeriodEnd: day}); err == nil {
		t.Fatal("file run without file accepted")
	}
	if _, err := e.s.CreateRun(e.ctx, e.sc, CreateParams{ConnectionID: e.conn, Source: "provider_api", PeriodStart: day,
		PeriodEnd: day.AddDate(0, 0, -1)}); err == nil {
		t.Fatal("inverted period accepted")
	}
}

// TST-RCN-002: a provider_api run applies a verified provider outcome through the state machine
// with source reconciliation and closes the item.
func TestProviderAPIRunAutoResolves(t *testing.T) {
	e := newEnv(t)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
	at := day.Add(12 * time.Hour)
	a := e.attempt("ref_u", "unknown", 1000, at)
	e.exec(`INSERT INTO sandbox_objects (id, tenant_id, environment, connection_id, kind, reference, amount, currency, state, scenario,
			data, created_at, updated_at)
		VALUES ('sbx_pay_u',$1,$2,$3,'payment','ref_u',1000,'INR','succeeded','success','{"captured":1000,"fee":20}',$4,$4)`,
		e.sc.TenantID, e.sc.Environment, e.conn, at)
	run := e.run(CreateParams{Source: "provider_api", PeriodStart: day, PeriodEnd: day})
	if run.Summary.Counts[OutcomeStatusMismatch] != 1 || run.Summary.AutoResolved != 1 {
		t.Fatalf("summary %+v", run.Summary)
	}
	if src := e.obs.sources(); len(src) != 1 || src[0] != sdk.SourceReconciliation {
		t.Fatalf("observations %v", src)
	}
	if n := e.count(`SELECT count(*) FROM payment_attempts WHERE id=$1 AND status='succeeded'`, a); n != 1 {
		t.Error("attempt not resolved")
	}
	if it := e.items(run.ID)[OutcomeStatusMismatch][0]; it.Status != ItemAutoResolved || it.Resolution != ResolutionAcceptProvider {
		t.Errorf("auto item %+v", it)
	}
}

func TestInquiryJobKind(t *testing.T) {
	if jobAttemptInquire != payments.JobAttemptInquire {
		t.Fatalf("job kind %q, the payment engine handles %q", jobAttemptInquire, payments.JobAttemptInquire)
	}
}
