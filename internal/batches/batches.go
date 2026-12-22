// Package batches makes many payment links or refunds from one request. The rows are stored and made
// one after the other by a background job.
//
// Each row is made exactly once: its result is written in the transaction that creates the payment
// link or refund, and only while the row is still pending. A worker that dies leaves either both or
// neither, and a second worker on the same row, or one whose batch was cancelled meanwhile, creates
// nothing.
//
// A batch runs with the permission of whoever created it, looked up again while it runs: when an API
// key is revoked or a member leaves, the batch stops.
package batches

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/vault"
)

// What a batch makes.
const (
	TypeLinks   = "payment_links"
	TypeRefunds = "refunds"
)

// Batch states. A cancelled batch has no pending rows: those left were skipped.
const (
	StatusPending   = "pending"
	StatusRunning   = "running"
	StatusCompleted = "completed"
	StatusCancelled = "cancelled"
)

// Row states. A created row's refund may still fail at the provider.
const (
	RowPending = "pending"
	RowCreated = "created"
	RowFailed  = "failed"
	RowSkipped = "skipped"
)

const (
	// MaxRows bounds a batch.
	MaxRows = 1000
	// JobRun makes the rows of a batch.
	JobRun = "batches.run"
	// EvCompleted is sent when every row of a batch was tried.
	EvCompleted = "batch.completed"

	maxRowErrors = 50 // problems listed in the answer to a refused request
)

// Service makes and serves batches.
type Service struct {
	DB       *db.DB
	Vault    *vault.Vault
	Checkout *checkout.Service
	Payments *payments.Engine
	Tenants  *tenant.Cache
	BaseURL  string
	Log      *slog.Logger
	Now      func() time.Time // tests
	// Slice is how long one job runs before it lets others run (default 45 s).
	Slice time.Duration
	// Parallel is how many rows of one batch are made at once (default 4). The rows made at once
	// by all batches of a process are also limited to a quarter of the database pool.
	Parallel int

	seatsOnce sync.Once
	seats     chan struct{}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// RefundRow is a row of a batch of refunds. The payment is named by its id or by the merchant's
// order_id.
type RefundRow struct {
	PaymentID       string            `json:"payment_id,omitempty"`
	OrderID         string            `json:"order_id,omitempty"`
	Amount          *int64            `json:"amount,omitempty"`
	Currency        string            `json:"currency,omitempty"` // of amount: the payment's must be the same
	Reason          string            `json:"reason,omitempty"`
	Speed           string            `json:"speed,omitempty"`
	RefundReference string            `json:"refund_reference,omitempty"`
	Metadata        map[string]string `json:"metadata,omitempty"`
	// ReverseTransfers takes the payment's transfers back in proportion, as on a single refund.
	ReverseTransfers bool `json:"reverse_transfers,omitempty"`
}

// Summary is what a row is about, without personal data.
type Summary struct {
	Amount    *int64 `json:"amount,omitempty"`
	Currency  string `json:"currency,omitempty"`
	Reference string `json:"reference,omitempty"` // a link's reference, a refund's refund_reference
	PaymentID string `json:"payment_id,omitempty"`
	OrderID   string `json:"order_id,omitempty"`
}

// batch is a batches row with the number of its rows in each state.
type batch struct {
	ID, Type, Name, Status, Error, WaitReason string
	sc                                        db.Scope
	Total                                     int
	WaitUntil, CompletedAt                    *time.Time
	ActorType, ActorID                        string
	Reauthenticated                           bool
	Version                                   int
	CreatedAt                                 time.Time
	pending, created, failed, skipped         int
}

// Object is the batch representation.
type Object struct {
	ID          string      `json:"id"`
	Object      string      `json:"object"`
	Type        string      `json:"type"`
	Name        string      `json:"name,omitempty"`
	Status      string      `json:"status"`
	Error       string      `json:"error,omitempty"` // why PayMesh stopped it
	Total       int         `json:"total"`
	Pending     int         `json:"pending"`
	Created     int         `json:"created"`
	Failed      int         `json:"failed"`
	Skipped     int         `json:"skipped"`
	WaitUntil   *stamp.Time `json:"wait_until,omitempty"` // waiting for a limit
	WaitReason  string      `json:"wait_reason,omitempty"`
	Livemode    bool        `json:"livemode"`
	CreatedAt   stamp.Time  `json:"created_at"`
	CompletedAt *stamp.Time `json:"completed_at"`
}

func (b *batch) render() *Object {
	o := &Object{ID: b.ID, Object: "batch", Type: b.Type, Name: b.Name, Status: b.Status, Error: b.Error, Total: b.Total, Pending: b.pending,
		Created: b.created, Failed: b.failed, Skipped: b.skipped, Livemode: b.sc.Environment == "live", CreatedAt: stamp.At(b.CreatedAt),
		CompletedAt: stamp.Ptr(b.CompletedAt)}
	if b.WaitUntil != nil && (b.Status == StatusRunning || b.Status == StatusPending) {
		o.WaitUntil, o.WaitReason = stamp.Ptr(b.WaitUntil), b.WaitReason
	}
	return o
}

const batchCols = `b.id, b.tenant_id, b.environment, b.type, coalesce(b.name,''), b.status, b.total, coalesce(b.error,''), b.wait_until,
	coalesce(b.wait_reason,''), b.actor_type, b.actor_id, b.reauthenticated, b.version, b.created_at, b.completed_at,
	r.pending, r.created, r.failed, r.skipped`

const batchFrom = ` FROM batches b JOIN LATERAL (SELECT count(*) FILTER (WHERE status = 'pending')::int AS pending,
	count(*) FILTER (WHERE status = 'created')::int AS created, count(*) FILTER (WHERE status = 'failed')::int AS failed,
	count(*) FILTER (WHERE status = 'skipped')::int AS skipped FROM batch_rows WHERE batch_id = b.id AND tenant_id = b.tenant_id) r ON true
	WHERE b.tenant_id = $1 AND b.environment = $2`

func scanBatch(row pgx.Row) (*batch, error) {
	var b batch
	err := row.Scan(&b.ID, &b.sc.TenantID, &b.sc.Environment, &b.Type, &b.Name, &b.Status, &b.Total, &b.Error, &b.WaitUntil, &b.WaitReason,
		&b.ActorType, &b.ActorID, &b.Reauthenticated, &b.Version, &b.CreatedAt, &b.CompletedAt, &b.pending, &b.created, &b.failed, &b.skipped)
	return &b, db.NotFound(err)
}

func load(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*batch, error) {
	return scanBatch(tx.QueryRow(ctx, `SELECT `+batchCols+batchFrom+` AND b.id = $3`, sc.TenantID, sc.Environment, id))
}

// lock holds a batch's row: its state changes one at a time.
func lock(ctx context.Context, tx db.Tx, sc db.Scope, id string) error {
	var one int
	return db.NotFound(tx.QueryRow(ctx, `SELECT 1 FROM batches WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR NO KEY UPDATE`,
		id, sc.TenantID, sc.Environment).Scan(&one))
}

// CreateParams is POST /v1/batches.
type CreateParams struct {
	Type string            `json:"type"`
	Name string            `json:"name,omitempty"`
	Rows []json.RawMessage `json:"rows"`
}

// rowError is one problem of a refused request.
type rowError struct {
	Row     int    `json:"row"`
	Param   string `json:"param,omitempty"`
	Message string `json:"message"`
}

type newRow struct {
	input   []byte
	summary Summary
	split   string // the field that moves recipients' money (transfers, reverse_transfers), if the row has one
}

// check validates every row, so that mistakes are found before anything is made.
func (s *Service) check(ctx context.Context, sc db.Scope, p *CreateParams) ([]newRow, error) {
	if p.Type != TypeLinks && p.Type != TypeRefunds {
		return nil, apierr.Invalid("type", "type must be payment_links or refunds")
	}
	p.Name = strings.TrimSpace(p.Name)
	if len([]rune(p.Name)) > 100 {
		return nil, apierr.Invalid("name", "name must be at most 100 characters")
	}
	if len(p.Rows) == 0 || len(p.Rows) > MaxRows {
		return nil, apierr.Invalid("rows", "rows must list 1 to %d rows", MaxRows)
	}
	var out []newRow
	var bad []rowError
	seen := map[string]int{} // what only one row may have → its number
	whole := map[string]bool{}
	for i, raw := range p.Rows {
		x := newRow{input: raw}
		var err error
		if p.Type == TypeLinks {
			err = s.checkLink(ctx, sc, &x, seen, i+1)
		} else {
			err = checkRefund(&x, seen, whole, i+1)
		}
		if err == nil {
			out = append(out, x)
			continue
		}
		ae, ok := apierr.As(err)
		if !ok || ae.Status() >= 500 {
			return nil, err
		}
		bad = append(bad, rowError{Row: i + 1, Param: ae.Param, Message: ae.Message})
	}
	if len(bad) == 0 {
		return out, nil
	}
	param := fmt.Sprintf("rows[%d]", bad[0].Row-1)
	if bad[0].Param != "" {
		param += "." + bad[0].Param
	}
	msg := fmt.Sprintf("row %d: %s", bad[0].Row, bad[0].Message)
	if len(bad) > 1 {
		msg += fmt.Sprintf(" (%d rows have a problem)", len(bad))
	}
	return nil, apierr.Param("invalid_request", param, "%s", msg).
		WithDetails(map[string]any{"invalid_rows": len(bad), "rows": bad[:min(len(bad), maxRowErrors)]})
}

func (s *Service) checkLink(ctx context.Context, sc db.Scope, x *newRow, seen map[string]int, n int) error {
	var p checkout.CreateLinkParams
	if err := httpx.DecodeBytes(x.input, &p); err != nil {
		return err
	}
	if err := s.Checkout.CheckLink(ctx, sc, &p); err != nil {
		return err
	}
	if err := once(seen, "reference", p.Reference, n); err != nil {
		return err
	}
	x.summary = Summary{Amount: &p.Amount, Currency: p.Currency, Reference: p.Reference}
	if len(p.Transfers) > 0 {
		x.split = "transfers"
	}
	return nil
}

func checkRefund(x *newRow, seen map[string]int, whole map[string]bool, n int) error {
	var p RefundRow
	if err := httpx.DecodeBytes(x.input, &p); err != nil {
		return err
	}
	switch {
	case (p.PaymentID == "") == (p.OrderID == ""):
		return apierr.Invalid("payment_id", "give either payment_id or order_id")
	case p.PaymentID != "" && !ids.Valid(p.PaymentID, ids.Payment):
		return apierr.Invalid("payment_id", "payment_id must be a pay_ id")
	case len(p.OrderID) > 64:
		return apierr.Invalid("order_id", "order_id must be at most 64 characters")
	}
	if err := payments.CheckRefund(payments.RefundParams{Amount: p.Amount, Reason: p.Reason, Speed: p.Speed, RefundReference: p.RefundReference,
		Metadata: p.Metadata}); err != nil {
		return err
	}
	if p.Currency = strings.ToUpper(p.Currency); p.Currency != "" && !sdk.ValidCurrency(p.Currency) {
		return apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
	}
	if err := once(seen, "refund_reference", p.RefundReference, n); err != nil {
		return err
	}
	// Two parts of one payment are fine; its rest and another part are a mistake.
	key := "payment:" + p.PaymentID + p.OrderID
	if before, ok := seen[key]; ok && (p.Amount == nil || whole[key]) {
		return apierr.Invalid("payment_id", "the payment is also in row %d, and one of the two rows refunds all of it", before)
	}
	seen[key], whole[key] = n, whole[key] || p.Amount == nil
	x.summary = Summary{Amount: p.Amount, Currency: p.Currency, Reference: p.RefundReference, PaymentID: p.PaymentID, OrderID: p.OrderID}
	if p.ReverseTransfers {
		x.split = "reverse_transfers"
	}
	return nil
}

// once refuses a value that an earlier row has.
func once(seen map[string]int, param, v string, n int) error {
	if v == "" {
		return nil
	}
	if before, ok := seen[param+":"+v]; ok {
		return apierr.Invalid(param, "%s %q is also in row %d", param, v, before)
	}
	seen[param+":"+v] = n
	return nil
}

// writeScopes are the scopes that let a caller create a batch of a type (any of them).
func writeScopes(typ string) []string {
	if typ == TypeRefunds {
		return []string{auth.ScopeRefundsWrite}
	}
	return []string{auth.ScopePaymentsWrite, auth.ScopePaymentLinksWrite}
}

func readScopes(typ string) []string {
	if typ == TypeRefunds {
		return []string{auth.ScopeRefundsRead}
	}
	return []string{auth.ScopePaymentsRead, auth.ScopePaymentLinksRead}
}

func can(p *auth.Principal, scopes []string) bool {
	for _, sc := range scopes {
		if p.Can(sc) {
			return true
		}
	}
	return false
}

// Create validates and queues a batch for the caller pr.
func (s *Service) Create(ctx context.Context, sc db.Scope, p CreateParams, pr *auth.Principal, actor audit.Event) (*Object, error) {
	rows, err := s.check(ctx, sc, &p)
	if err != nil {
		return nil, err
	}
	for i := range rows { // as for one link or refund
		if rows[i].split != "" && !pr.Can(auth.ScopePaymentsWrite) {
			return nil, apierr.New("permission_denied", "row %d has %s, and this key or role lacks the %s scope", i+1, rows[i].split, auth.ScopePaymentsWrite)
		}
	}
	reauthenticated := true
	if p.Type == TypeRefunds {
		if pr.Role == auth.RoleSupport && pr.RefundLimit == nil {
			return nil, errNoRefundLimit()
		}
		t, err := s.Tenants.Get(ctx, sc.TenantID)
		if err != nil {
			return nil, err
		}
		// The rows may refund whole payments, so their total is not known yet: where large refunds
		// need the password again, a batch always does (09 §9.4).
		reauthenticated = pr.RecentlyReauthenticated(s.now())
		if sc.Environment == "live" && t.Settings.RefundApprovalThreshold > 0 && !reauthenticated {
			return nil, apierr.New("reauthentication_required", "confirm your password to continue: a batch of refunds needs it")
		}
	}
	id := ids.New(ids.Batch)
	var b *batch
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO batches (id, tenant_id, environment, type, name, total, actor_type, actor_id, reauthenticated)
			VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,$7,$8,$9)`, id, sc.TenantID, sc.Environment, p.Type, p.Name, len(rows), pr.ActorType(), pr.ActorID(),
			reauthenticated); err != nil {
			return err
		}
		var rowIDs []string
		var numbers []int
		var inputs [][]byte
		var summaries []string
		for i, x := range rows {
			rid := ids.New(ids.BatchRow)
			enc, err := s.Vault.EncryptField(ctx, tx, sc, "batch_rows", rid, "input_enc", x.input)
			if err != nil {
				return err
			}
			sum, err := json.Marshal(x.summary)
			if err != nil {
				return err
			}
			rowIDs, numbers, inputs, summaries = append(rowIDs, rid), append(numbers, i+1), append(inputs, enc), append(summaries, string(sum))
		}
		if _, err := tx.Exec(ctx, `INSERT INTO batch_rows (id, tenant_id, environment, batch_id, row_number, input_enc, summary)
			SELECT r.id, $1, $2, $3, r.n, r.input, r.summary::jsonb FROM unnest($4::text[], $5::int[], $6::bytea[], $7::text[]) AS r(id, n, input, summary)`,
			sc.TenantID, sc.Environment, id, rowIDs, numbers, inputs, summaries); err != nil {
			return err
		}
		if err := jobs.Enqueue(ctx, tx, s.job(sc, id)); err != nil {
			return err
		}
		if err := idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), id); err != nil {
			return err
		}
		actor.Action, actor.ObjectType, actor.ObjectID = "batch.create", "batch", id
		actor.Details = map[string]any{"type": p.Type, "rows": len(rows), "name": p.Name}
		if _, err := audit.Write(ctx, tx, actor); err != nil {
			return err
		}
		var err error
		b, err = load(ctx, tx, sc, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return b.render(), nil
}

func (s *Service) job(sc db.Scope, id string) jobs.Spec {
	return jobs.Spec{Kind: JobRun, TenantID: sc.TenantID, Environment: sc.Environment, Payload: map[string]string{"batch_id": id},
		UniqueKey: JobRun + ":" + id}
}

func errNoRefundLimit() error {
	return apierr.New("permission_denied", "the support role can refund only up to a limit set on your membership, and none is set; ask an owner or admin to set refund_limit")
}

// Get returns a batch.
func (s *Service) Get(ctx context.Context, sc db.Scope, id string) (*Object, error) {
	var b *batch
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		b, err = load(ctx, tx, sc, id)
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("batch", id)
	}
	if err != nil {
		return nil, err
	}
	return b.render(), nil
}

// Cancel stops a batch: the rows not made yet are skipped. What was made stays.
func (s *Service) Cancel(ctx context.Context, sc db.Scope, id string, actor audit.Event) (*Object, error) {
	var b *batch
	err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if err := lock(ctx, tx, sc, id); err != nil {
			return err
		}
		var err error
		if b, err = load(ctx, tx, sc, id); err != nil {
			return err
		}
		switch b.Status {
		case StatusCancelled:
			return nil
		case StatusCompleted:
			return apierr.Transition("batch %s is completed", id)
		}
		if err := stop(ctx, tx, sc, id, ""); err != nil {
			return err
		}
		actor.Action, actor.ObjectType, actor.ObjectID = "batch.cancel", "batch", id
		if _, err := audit.Write(ctx, tx, actor); err != nil {
			return err
		}
		b, err = load(ctx, tx, sc, id)
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("batch", id)
	}
	if err != nil {
		return nil, err
	}
	return b.render(), nil
}

// stop cancels a locked batch and skips its pending rows.
func stop(ctx context.Context, tx db.Tx, sc db.Scope, id, why string) error {
	if _, err := tx.Exec(ctx, `UPDATE batches SET status='cancelled', error=NULLIF($4,''), wait_until=NULL, wait_reason=NULL, completed_at=now(), version=version+1
		WHERE id=$1 AND tenant_id=$2 AND environment=$3`, id, sc.TenantID, sc.Environment, why); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE batch_rows SET status='skipped', input_enc=NULL, updated_at=now()
		WHERE batch_id=$1 AND tenant_id=$2 AND environment=$3 AND status='pending'`, id, sc.TenantID, sc.Environment)
	return err
}

// List lists batches of the given types, newest first.
func (s *Service) List(ctx context.Context, sc db.Scope, pg httpx.Page, types []string, status string) ([]*Object, bool, error) {
	out := []*Object{}
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		q, args := `SELECT `+batchCols+batchFrom+` AND b.type = ANY($3)`, []any{sc.TenantID, sc.Environment, types}
		arg := func(v any) string {
			args = append(args, v)
			return "$" + strconv.Itoa(len(args))
		}
		if status != "" {
			q += ` AND b.status = ` + arg(status)
		}
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM batches WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			q += ` AND (b.created_at, b.id) < (` + arg(at) + `, ` + arg(pg.StartingAfter) + `)`
		}
		rows, err := tx.Query(ctx, q+fmt.Sprintf(` ORDER BY b.created_at DESC, b.id DESC LIMIT %d`, pg.Limit+1), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			b, err := scanBatch(rows)
			if err != nil {
				return err
			}
			out = append(out, b.render())
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	if len(out) > pg.Limit {
		return out[:pg.Limit], true, nil
	}
	return out, false, nil
}

// RowError is why a row was not made.
type RowError struct {
	Code    string `json:"code"`
	Param   string `json:"param,omitempty"`
	Message string `json:"message"`
}

// RowObject is the batch_row representation.
type RowObject struct {
	ID        string    `json:"id"`
	Object    string    `json:"object"`
	RowNumber int       `json:"row_number"`
	Status    string    `json:"status"`
	ObjectID  string    `json:"object_id,omitempty"` // the payment link or refund made
	URL       string    `json:"url,omitempty"`       // of the payment link
	Error     *RowError `json:"error,omitempty"`
	Summary
}

// Rows lists the rows of a batch in the order of the request.
func (s *Service) Rows(ctx context.Context, sc db.Scope, id string, pg httpx.Page, status string) ([]*RowObject, bool, error) {
	out := []*RowObject{}
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		q, args := `SELECT r.id, r.row_number, r.status, coalesce(r.object_id,''), coalesce(r.error_code,''), coalesce(r.error_param,''),
			coalesce(r.error_message,''), r.summary, coalesce(l.token,'')
			FROM batch_rows r LEFT JOIN payment_links l ON l.id = r.object_id AND l.tenant_id = r.tenant_id AND l.environment = r.environment
			WHERE r.tenant_id = $1 AND r.environment = $2 AND r.batch_id = $3`, []any{sc.TenantID, sc.Environment, id}
		if status != "" {
			args = append(args, status)
			q += fmt.Sprintf(` AND r.status = $%d`, len(args))
		}
		if pg.StartingAfter != "" {
			var after int
			if err := tx.QueryRow(ctx, `SELECT row_number FROM batch_rows WHERE id = $1 AND batch_id = $2 AND tenant_id = $3 AND environment = $4`,
				pg.StartingAfter, id, sc.TenantID, sc.Environment).Scan(&after); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			args = append(args, after)
			q += fmt.Sprintf(` AND r.row_number > $%d`, len(args))
		}
		rows, err := tx.Query(ctx, q+fmt.Sprintf(` ORDER BY r.row_number LIMIT %d`, pg.Limit+1), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			o := &RowObject{Object: "batch_row"}
			var e RowError
			var sum []byte
			var token string
			if err := rows.Scan(&o.ID, &o.RowNumber, &o.Status, &o.ObjectID, &e.Code, &e.Param, &e.Message, &sum, &token); err != nil {
				return err
			}
			if err := json.Unmarshal(sum, &o.Summary); err != nil {
				return err
			}
			if e.Code != "" {
				o.Error = &e
			}
			if token != "" {
				o.URL = s.BaseURL + "/pay/" + token
			}
			out = append(out, o)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	if len(out) > pg.Limit {
		return out[:pg.Limit], true, nil
	}
	return out, false, nil
}
