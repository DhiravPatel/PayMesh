package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// object is a sandbox_objects row: one simulated provider-side payment, refund, mandate or
// dispute.
type object struct {
	ID           string
	TenantID     string
	Environment  string
	ConnectionID string
	Kind         string // payment | refund | mandate | dispute
	Reference    string
	ParentID     string
	Amount       int64
	Currency     string
	State        string
	Scenario     string
	Data         objData
	VisibleAt    time.Time
	ResolveAt    *time.Time
	ResolveTo    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// objData is the flexible part of a simulated object.
type objData struct {
	AttemptID      string     `json:"attempt_id,omitempty"`
	Method         string     `json:"method,omitempty"`
	Flow           string     `json:"flow,omitempty"`
	CaptureMethod  string     `json:"capture_method,omitempty"`
	ReturnURL      string     `json:"return_url,omitempty"`
	FailureCode    string     `json:"failure_code,omitempty"`
	FailureMessage string     `json:"failure_message,omitempty"`
	ResolveFailure string     `json:"resolve_failure,omitempty"`
	Seq            int64      `json:"seq,omitempty"`
	Authorized     int64      `json:"authorized,omitempty"`
	Captured       int64      `json:"captured,omitempty"`
	CaptureBefore  *time.Time `json:"capture_before,omitempty"`
	Duplicates     []string   `json:"duplicates,omitempty"`
	// ProviderDuplicate marks the second provider payment of scenario 22 (made by the
	// provider, not caused by PayMesh).
	ProviderDuplicate bool            `json:"provider_duplicate,omitempty"`
	VPAMasked         string          `json:"vpa_masked,omitempty"`
	CardBrand         string          `json:"card_brand,omitempty"`
	CardLast4         string          `json:"card_last4,omitempty"`
	Bank              string          `json:"bank,omitempty"`
	Wallet            string          `json:"wallet,omitempty"`
	NextAction        *sdk.NextAction `json:"next_action,omitempty"`
	ThreeDS           bool            `json:"three_ds,omitempty"`
	SaveToken         bool            `json:"save_token,omitempty"`
	Token             string          `json:"token,omitempty"`
	ProviderCustomer  string          `json:"provider_customer,omitempty"`
	MandateID         string          `json:"mandate_id,omitempty"`
	Speed             string          `json:"speed,omitempty"`
	Reversed          bool            `json:"reversed,omitempty"`
	ARN               string          `json:"arn,omitempty"`
	UTR               string          `json:"utr,omitempty"`
	RRN               string          `json:"rrn,omitempty"`
	Fee               int64           `json:"fee,omitempty"`
	Tax               int64           `json:"tax,omitempty"`
	AmountRule        string          `json:"amount_rule,omitempty"`
	Frequency         string          `json:"frequency,omitempty"`
	Reason            string          `json:"reason,omitempty"`
	EvidenceDue       *time.Time      `json:"evidence_due,omitempty"`
	Evidence          bool            `json:"evidence,omitempty"`
	Attempts          int             `json:"attempts,omitempty"` // create calls seen for this reference
	// UPI QR codes (qr.go).
	QRUsage     string     `json:"qr_usage,omitempty"`
	QRPayload   string     `json:"qr_payload,omitempty"`
	QRExpires   *time.Time `json:"qr_expires,omitempty"`
	CloseReason string     `json:"close_reason,omitempty"`
	// Virtual accounts (va.go); their expiry is QRExpires.
	VAReceivers []string `json:"va_receivers,omitempty"`
	VAName      string   `json:"va_name,omitempty"`
	// Transfers (transfers.go).
	TransferAccount string     `json:"transfer_account,omitempty"`
	OnHold          bool       `json:"on_hold,omitempty"`
	HoldUntil       *time.Time `json:"hold_until,omitempty"`
	AmountReversed  int64      `json:"amount_reversed,omitempty"`
}

const objCols = `id, tenant_id, environment, connection_id, kind, reference, coalesce(parent_id,''), amount, currency, state, scenario,
	data, visible_at, resolve_at, coalesce(resolve_to,''), created_at, updated_at`

func scanObject(row pgx.Row) (*object, error) {
	var o object
	var data []byte
	err := row.Scan(&o.ID, &o.TenantID, &o.Environment, &o.ConnectionID, &o.Kind, &o.Reference, &o.ParentID, &o.Amount,
		&o.Currency, &o.State, &o.Scenario, &data, &o.VisibleAt, &o.ResolveAt, &o.ResolveTo, &o.CreatedAt, &o.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &o.Data); err != nil {
			return nil, err
		}
	}
	return &o, nil
}

// tx runs fn in a transaction scoped to a tenant (row-level security), or across tenants
// when tenant is empty (Tick).
func (a *Adapter) tx(ctx context.Context, tenant, env string, fn func(tx pgx.Tx) error) error {
	if a.cfg.Pool == nil {
		return &sdk.AdapterError{Class: sdk.ErrProviderUnavailable, ReachedProvider: sdk.ReachNo, NotProcessed: true,
			Err: errors.New("sandbox store not configured")}
	}
	return pgx.BeginTxFunc(ctx, a.cfg.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var err error
		if tenant == "" {
			_, err = tx.Exec(ctx, `SELECT set_config('app.bypass_rls', 'on', true)`)
		} else {
			_, err = tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true), set_config('app.environment', $2, true)`, tenant, env)
		}
		if err != nil {
			return err
		}
		return fn(tx)
	})
}

func (a *Adapter) realNow() time.Time {
	if a.cfg.Now != nil {
		return a.cfg.Now().UTC()
	}
	return time.Now().UTC()
}

// now returns the tenant's sandbox time (real time plus the advanced offset).
func (a *Adapter) now(ctx context.Context, tx pgx.Tx, tenant string) (time.Time, error) {
	var off int64
	err := tx.QueryRow(ctx, `SELECT offset_seconds FROM sandbox_clocks WHERE tenant_id=$1`, tenant).Scan(&off)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, err
	}
	return a.realNow().Add(time.Duration(off) * time.Second), nil
}

// Clock returns a tenant's sandbox time and offset.
func (a *Adapter) Clock(ctx context.Context, tenant string) (now time.Time, offset time.Duration, err error) {
	err = a.tx(ctx, "", "", func(tx pgx.Tx) error {
		var off int64
		e := tx.QueryRow(ctx, `SELECT offset_seconds FROM sandbox_clocks WHERE tenant_id=$1`, tenant).Scan(&off)
		if e != nil && !errors.Is(e, pgx.ErrNoRows) {
			return e
		}
		offset = time.Duration(off) * time.Second
		now = a.realNow().Add(offset)
		return nil
	})
	return now, offset, err
}

// AdvanceClock moves a tenant's sandbox clock forward (12.1 REQ-SBX-004) and applies the
// transitions that became due. Only forward moves are allowed.
func (a *Adapter) AdvanceClock(ctx context.Context, tenant string, d time.Duration) (time.Time, error) {
	if d <= 0 || d > 400*24*time.Hour {
		return time.Time{}, errors.New("duration must be positive and at most 400 days")
	}
	err := a.tx(ctx, "", "", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO sandbox_clocks (tenant_id, offset_seconds) VALUES ($1, $2)
			ON CONFLICT (tenant_id) DO UPDATE SET offset_seconds = sandbox_clocks.offset_seconds + EXCLUDED.offset_seconds, updated_at = now()`,
			tenant, int64(d/time.Second))
		return err
	})
	if err != nil {
		return time.Time{}, err
	}
	if err := a.Tick(ctx); err != nil {
		return time.Time{}, err
	}
	now, _, err := a.Clock(ctx, tenant)
	return now, err
}

func newID(prefix string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// The helpers below filter by the owning tenant and environment as well as by id (defence in
// depth on top of row-level security, 16 §16.2).

func lockByRef(ctx context.Context, tx pgx.Tx, tenant, env, connID, kind, ref string) (*object, error) {
	return scanObject(tx.QueryRow(ctx, `SELECT `+objCols+` FROM sandbox_objects WHERE connection_id=$1 AND kind=$2 AND reference=$3
		AND tenant_id=$4 AND environment=$5 FOR UPDATE`, connID, kind, ref, tenant, env))
}

func lockByID(ctx context.Context, tx pgx.Tx, tenant, env, id string) (*object, error) {
	return scanObject(tx.QueryRow(ctx, `SELECT `+objCols+` FROM sandbox_objects WHERE id=$1 AND tenant_id=$2 AND environment=$3 FOR UPDATE`,
		id, tenant, env))
}

func insertObject(ctx context.Context, tx pgx.Tx, o *object) error {
	data, err := json.Marshal(o.Data)
	if err != nil {
		return err
	}
	var parent any
	if o.ParentID != "" {
		parent = o.ParentID
	}
	var resolveTo any
	if o.ResolveTo != "" {
		resolveTo = o.ResolveTo
	}
	_, err = tx.Exec(ctx, `INSERT INTO sandbox_objects (id, tenant_id, environment, connection_id, kind, reference, parent_id, amount,
		currency, state, scenario, data, visible_at, resolve_at, resolve_to, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$16)`,
		o.ID, o.TenantID, o.Environment, o.ConnectionID, o.Kind, o.Reference, parent, o.Amount, o.Currency, o.State, o.Scenario,
		data, o.VisibleAt, o.ResolveAt, resolveTo, o.CreatedAt)
	return err
}

func updateObject(ctx context.Context, tx pgx.Tx, o *object, now time.Time) error {
	data, err := json.Marshal(o.Data)
	if err != nil {
		return err
	}
	var resolveTo any
	if o.ResolveTo != "" {
		resolveTo = o.ResolveTo
	}
	o.UpdatedAt = now
	_, err = tx.Exec(ctx, `UPDATE sandbox_objects SET state=$2, data=$3, resolve_at=$4, resolve_to=$5, amount=$6, updated_at=$7
		WHERE id=$1 AND tenant_id=$8 AND environment=$9`,
		o.ID, o.State, data, o.ResolveAt, resolveTo, o.Amount, now, o.TenantID, o.Environment)
	return err
}

func children(ctx context.Context, tx pgx.Tx, parent *object, kind string) ([]*object, error) {
	rows, err := tx.Query(ctx, `SELECT `+objCols+` FROM sandbox_objects WHERE parent_id=$1 AND kind=$2 AND tenant_id=$3 AND environment=$4
		ORDER BY created_at, id`, parent.ID, kind, parent.TenantID, parent.Environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*object
	for rows.Next() {
		o, err := scanObject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// queueWebhook stores a simulated webhook for delivery at sandbox time `at`.
func queueWebhook(ctx context.Context, tx pgx.Tx, o *object, body []byte, bad bool, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO sandbox_webhooks (tenant_id, environment, connection_id, object_id, body, bad_signature, deliver_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, o.TenantID, o.Environment, o.ConnectionID, o.ID, body, bad, at)
	return err
}
