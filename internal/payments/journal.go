package payments

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// Operation kinds (03 §3.9).
const (
	opPaymentCreate  = "payment_create"
	opCapture        = "capture"
	opVoid           = "void"
	opCancelPending  = "cancel_pending"
	opRefundCreate   = "refund_create"
	opMandateCreate  = "mandate_create"
	opMandateExecute = "mandate_execute"
	opMandateRevoke  = "mandate_revoke"
)

// Operation statuses.
const (
	opPending   = "pending"
	opSent      = "sent"
	opSucceeded = "succeeded"
	opFailed    = "failed"
	opUnknown   = "unknown"
)

// Operation is an operations row.
type Operation struct {
	ID             string
	TenantID       string
	Environment    string
	Kind           string
	TargetID       string
	PaymentID      string
	ConnectionID   string
	IdempotencyKey string
	Status         string
	Attempts       int
	Reached        sdk.Reach
	LastError      string
	PayloadEnc     []byte
	SentAt         *time.Time
	CompletedAt    *time.Time
	CreatedAt      time.Time
}

// Scope of the operation.
func (o *Operation) Scope() db.Scope {
	return db.Scope{TenantID: o.TenantID, Environment: o.Environment}
}

// uncertain reports whether an earlier send of the operation may have reached the provider.
// Read it before markSent.
func (o *Operation) uncertain() bool { return o.Attempts > 0 && o.Reached == sdk.ReachMaybe }

// open: the provider has the operation and its result is not known yet.
func (o *Operation) open() bool { return o.Status == opSent || o.Status == opUnknown }

// insertOp writes a pending operation. The provider idempotency key is derived from the
// operation id when the provider supports keys for this operation.
func insertOp(ctx context.Context, tx db.Tx, s db.Scope, kind, target, paymentID, connID string, idem sdk.IdempotencyStrength,
	keyMaxLen int, hash []byte, payloadEnc []byte) (*Operation, error) {
	op := &Operation{ID: ids.New(ids.Operation), TenantID: s.TenantID, Environment: s.Environment, Kind: kind, TargetID: target,
		PaymentID: paymentID, ConnectionID: connID, Status: opPending, Reached: sdk.ReachNo, PayloadEnc: payloadEnc}
	if idem != "" && idem != sdk.IdempotencyNone {
		op.IdempotencyKey = sdk.IdempotencyKeyFor(op.ID, keyMaxLen)
	}
	err := db.Later(ctx, tx, `INSERT INTO operations (id, tenant_id, environment, kind, target_id, payment_id, connection_id,
		provider_idempotency_key, request_hash, payload_enc, status) VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,NULLIF($8,''),$9,$10,'pending')`,
		op.ID, s.TenantID, s.Environment, kind, target, paymentID, connID, op.IdempotencyKey, hash, payloadEnc)
	return op, err
}

const opCols = `id, tenant_id, environment, kind, target_id, coalesce(payment_id,''), connection_id, coalesce(provider_idempotency_key,''),
	status, attempts, reached, coalesce(last_error,''), payload_enc, sent_at, completed_at, created_at`

func scanOp(row interface{ Scan(...any) error }) (*Operation, error) {
	var o Operation
	var reached string
	err := row.Scan(&o.ID, &o.TenantID, &o.Environment, &o.Kind, &o.TargetID, &o.PaymentID, &o.ConnectionID, &o.IdempotencyKey,
		&o.Status, &o.Attempts, &reached, &o.LastError, &o.PayloadEnc, &o.SentAt, &o.CompletedAt, &o.CreatedAt)
	o.Reached = sdk.Reach(reached)
	return &o, err
}

// latestOp returns the newest operation of a kind for a target (nil when none).
func latestOp(ctx context.Context, tx db.Tx, s db.Scope, target string, kinds ...string) (*Operation, error) {
	op, err := scanOp(tx.QueryRow(ctx, `SELECT `+opCols+` FROM operations WHERE target_id=$1 AND kind = ANY($2) AND tenant_id=$3
		ORDER BY created_at DESC, id DESC LIMIT 1 FOR UPDATE`, target, kinds, s.TenantID))
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, nil
	}
	return op, err
}

func loadOp(ctx context.Context, tx db.Tx, s db.Scope, id string) (*Operation, error) {
	op, err := scanOp(tx.QueryRow(ctx, `SELECT `+opCols+` FROM operations WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, id, s.TenantID))
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, ErrNotFound
	}
	return op, err
}

// markSent records that a request is about to be written (03 §3.9: sent_at before the write).
func markSent(ctx context.Context, tx db.Tx, op *Operation, now time.Time) error {
	op.Status, op.Attempts, op.Reached = opSent, op.Attempts+1, sdk.ReachMaybe
	op.SentAt = &now
	return db.Later(ctx, tx, `UPDATE operations SET status='sent', attempts=attempts+1, reached='maybe', sent_at=$2 WHERE id=$1 AND tenant_id=$3`,
		op.ID, now, op.TenantID)
}

// finishOp records an operation outcome.
func finishOp(ctx context.Context, tx db.Tx, op *Operation, status string, reach sdk.Reach, lastErr string, result any, now time.Time) error {
	op.Status, op.Reached, op.LastError = status, reach, lastErr
	var completed *time.Time
	if status == opSucceeded || status == opFailed {
		completed = &now
	}
	op.CompletedAt = completed
	var res any
	if result != nil {
		b, err := json.Marshal(result)
		if err == nil {
			res = b
		}
	}
	if reach == "" {
		reach = sdk.ReachMaybe
	}
	return db.Later(ctx, tx, `UPDATE operations SET status=$2, reached=$3, last_error=NULLIF($4,''), result=coalesce($5, result), completed_at=$6
		WHERE id=$1 AND tenant_id=$7`, op.ID, status, string(reach), truncate(lastErr, 1000), res, completed, op.TenantID)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// opResult is the non-sensitive summary stored with an operation.
type opResult struct {
	State             string `json:"state,omitempty"`
	FailureCode       string `json:"failure_code,omitempty"`
	ProviderPaymentID string `json:"provider_payment_id,omitempty"`
	ErrorClass        string `json:"error_class,omitempty"`
	LatencyMS         int64  `json:"latency_ms,omitempty"`
}
