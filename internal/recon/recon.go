package recon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Resolutions (08 §8.10).
const (
	ResolutionAcceptProvider = "accept_provider"
	ResolutionAcceptPayMesh  = "accept_paymesh"
	ResolutionLinkToAttempt  = "link_to_attempt"
	ResolutionWriteOff       = "write_off"
	ResolutionIgnore         = "ignore"
	// ResolutionSuperseded closes an open item when a later run classified the same subject.
	ResolutionSuperseded = "superseded"
)

// Item statuses (reconciliation_items.status).
const (
	ItemOpen         = "open"
	ItemResolved     = "resolved"
	ItemAutoResolved = "auto_resolved"
)

// Run statuses as stored; the API renders pending as "queued" and succeeded runs as "completed".
const (
	runPending   = "pending"
	runRunning   = "running"
	runCompleted = "completed"
	runFailed    = "failed"
)

// SystemActor is resolved_by for automatic resolutions.
const SystemActor = "system:reconciliation"

// Observer applies provider observations through the payments state machine
// (payments.Engine.ApplyObservation).
type Observer interface {
	ApplyObservation(ctx context.Context, conn *registry.Conn, o sdk.Observation) error
}

// Service runs reconciliation.
type Service struct {
	DB       *db.DB
	Registry *registry.Registry
	Files    *files.Service
	// Observer applies auto-resolutions and state-changing manual resolutions. When nil,
	// auto-resolution is skipped (items stay open) and state-changing resolutions are refused.
	Observer Observer
	Log      *slog.Logger
	Now      func() time.Time

	// Budget is how long one job execution ingests before yielding (the run resumes from its
	// checkpoint). Default 90 s: below the 2 min job lease, which is not extended while a
	// handler runs, so a long ingest is never re-claimed by another worker mid-page.
	Budget time.Duration
	// MissingAfter: PayMesh successes more recent than this are not reported missing_at_provider
	// yet (two daily report cycles, 08 §8.7). Default 48 h.
	MissingAfter time.Duration
	// UnsettledAfter is the default T+N for unsettled_overdue (connection setting
	// settlement_days overrides). Default 7 days.
	UnsettledAfter time.Duration
	// FeeTolerance is the default fee drift tolerance (connection settings
	// recon_fee_tolerance / recon_fee_tolerance_bps override). Default 1 minor unit.
	FeeTolerance Tolerance
	// MaxFileBytes bounds report files read for a run. Default 64 MiB.
	MaxFileBytes int64
}

// New returns a reconciliation service.
func New(d *db.DB, reg *registry.Registry, f *files.Service, obs Observer, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{DB: d, Registry: reg, Files: f, Observer: obs, Log: log, Budget: 90 * time.Second,
		MissingAfter: 48 * time.Hour, UnsettledAfter: 7 * 24 * time.Hour, FeeTolerance: Tolerance{Abs: 1}, MaxFileBytes: 64 << 20}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Summary is the run summary (08 §8.8 step 6; notes §6).
type Summary struct {
	Counts        map[string]int64 `json:"counts"`
	Amounts       map[string]int64 `json:"amounts"`
	FeesActual    int64            `json:"fees_actual"`
	FeesEstimated int64            `json:"fees_estimated"`
	NetSettled    int64            `json:"net_settled"`
	Records       int64            `json:"records"`
	AutoResolved  int64            `json:"auto_resolved"`
	Open          int64            `json:"open"`
	// PendingReport counts PayMesh successes too recent to be reported missing at the provider.
	PendingReport int64 `json:"pending_report"`
	// Unreadable counts provider records that could not be read and were left out.
	Unreadable int64         `json:"unreadable"`
	Import     *ImportReport `json:"import,omitempty"`
}

// checkpoint is the resumable progress of a run (reconciliation_runs.checkpoint).
type checkpoint struct {
	Phase            string        `json:"phase,omitempty"` // "" (transactions), settlements, refresh, match
	TxnCursor        string        `json:"txn_cursor,omitempty"`
	TxnPages         int           `json:"txn_pages,omitempty"`
	SettlementCursor string        `json:"settlement_cursor,omitempty"`
	SettlementPages  int           `json:"settlement_pages,omitempty"`
	Unreadable       int           `json:"unreadable,omitempty"`
	Import           *ImportReport `json:"import,omitempty"`
}

const (
	phaseTransactions = ""
	phaseSettlements  = "settlements"
	phaseRefresh      = "refresh"
	phaseMatch        = "match"
)

// Run is a reconciliation run.
type Run struct {
	ID           string
	TenantID     string
	Environment  string
	ConnectionID string
	Source       string
	FileID       string
	PeriodStart  time.Time // UTC midnight
	PeriodEnd    time.Time // UTC midnight of the last day included
	Status       string
	Summary      *Summary
	Error        string
	CreatedBy    string
	Origin       string
	Checkpoint   checkpoint
	CreatedAt    time.Time
	StartedAt    *time.Time
	CompletedAt  *time.Time
}

// Scope returns the run's tenant scope.
func (r *Run) Scope() db.Scope { return db.Scope{TenantID: r.TenantID, Environment: r.Environment} }

// window returns the half-open time range covered by the period.
func (r *Run) window() (time.Time, time.Time) {
	return r.PeriodStart, r.PeriodEnd.AddDate(0, 0, 1)
}

// RunObject is the API representation (notes §6 reconciliation_run).
type RunObject struct {
	ID             string      `json:"id"`
	Object         string      `json:"object"`
	ConnectionID   string      `json:"connection_id"`
	Source         string      `json:"source"`
	FileID         string      `json:"file_id,omitempty"`
	PeriodStart    stamp.Time  `json:"period_start"`
	PeriodEnd      stamp.Time  `json:"period_end"`
	Status         string      `json:"status"`
	Origin         string      `json:"origin"`
	Summary        *Summary    `json:"summary,omitempty"`
	FailureMessage string      `json:"failure_message,omitempty"`
	Livemode       bool        `json:"livemode"`
	CreatedAt      stamp.Time  `json:"created_at"`
	StartedAt      *stamp.Time `json:"started_at,omitempty"`
	CompletedAt    *stamp.Time `json:"completed_at,omitempty"`
}

// APIRunStatus maps a stored run status to the API enum.
func APIRunStatus(s string) string {
	if s == runPending {
		return "queued"
	}
	return s
}

// Render returns the API object.
func (r *Run) Render() RunObject {
	return RunObject{ID: r.ID, Object: "reconciliation_run", ConnectionID: r.ConnectionID, Source: r.Source, FileID: r.FileID,
		PeriodStart: stamp.At(r.PeriodStart), PeriodEnd: stamp.At(r.PeriodEnd), Status: APIRunStatus(r.Status), Origin: r.Origin, Summary: r.Summary,
		FailureMessage: r.Error, Livemode: r.Environment == "live", CreatedAt: stamp.At(r.CreatedAt), StartedAt: stamp.Ptr(r.StartedAt),
		CompletedAt: stamp.Ptr(r.CompletedAt)}
}

// Item is a reconciliation item.
type Item struct {
	ID               string
	TenantID         string
	Environment      string
	RunID            string
	Outcome          string
	Status           string
	Subject          string
	ObjectType       string
	ObjectID         string
	RecordIDs        []int64
	Details          map[string]any
	AmountDifference *int64
	Resolution       string
	ResolvedBy       string
	ResolvedAt       *time.Time
	Note             string
	CreatedAt        time.Time
}

// ItemObject is the API representation (notes §6 reconciliation_item).
type ItemObject struct {
	ID                string         `json:"id"`
	Object            string         `json:"object"`
	RunID             string         `json:"run_id"`
	Outcome           string         `json:"outcome"`
	Status            string         `json:"status"`
	PayMeshObjectType string         `json:"paymesh_object_type,omitempty"`
	PayMeshObjectID   string         `json:"paymesh_object_id,omitempty"`
	Details           map[string]any `json:"details"`
	AmountDifference  *int64         `json:"amount_difference,omitempty"`
	Resolution        string         `json:"resolution,omitempty"`
	ResolvedBy        string         `json:"resolved_by,omitempty"`
	ResolvedAt        *stamp.Time    `json:"resolved_at,omitempty"`
	Note              string         `json:"note,omitempty"`
	Livemode          bool           `json:"livemode"`
	CreatedAt         stamp.Time     `json:"created_at"`
}

// Render returns the API object.
func (it *Item) Render() ItemObject {
	d := it.Details
	if d == nil {
		d = map[string]any{}
	}
	return ItemObject{ID: it.ID, Object: "reconciliation_item", RunID: it.RunID, Outcome: it.Outcome, Status: it.Status,
		PayMeshObjectType: it.ObjectType, PayMeshObjectID: it.ObjectID, Details: d, AmountDifference: it.AmountDifference,
		Resolution: it.Resolution, ResolvedBy: it.ResolvedBy, ResolvedAt: stamp.Ptr(it.ResolvedAt), Note: it.Note,
		Livemode: it.Environment == "live", CreatedAt: stamp.At(it.CreatedAt)}
}

// ErrNotFound is returned for unknown runs and items.
var ErrNotFound = errors.New("not found")

const runCols = `id, tenant_id, environment, connection_id, source, coalesce(file_id,''), period_start, period_end, status,
	summary, coalesce(error,''), coalesce(created_by,''), origin, checkpoint, created_at, started_at, completed_at`

func scanRun(row pgx.Row) (*Run, error) {
	var r Run
	var summary, cp []byte
	var ps, pe time.Time
	if err := row.Scan(&r.ID, &r.TenantID, &r.Environment, &r.ConnectionID, &r.Source, &r.FileID, &ps, &pe, &r.Status,
		&summary, &r.Error, &r.CreatedBy, &r.Origin, &cp, &r.CreatedAt, &r.StartedAt, &r.CompletedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.PeriodStart = time.Date(ps.Year(), ps.Month(), ps.Day(), 0, 0, 0, 0, time.UTC)
	r.PeriodEnd = time.Date(pe.Year(), pe.Month(), pe.Day(), 0, 0, 0, 0, time.UTC)
	if len(summary) > 0 {
		r.Summary = &Summary{}
		if err := json.Unmarshal(summary, r.Summary); err != nil {
			return nil, err
		}
	}
	if len(cp) > 0 {
		_ = json.Unmarshal(cp, &r.Checkpoint)
	}
	return &r, nil
}

func getRun(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*Run, error) {
	return scanRun(tx.QueryRow(ctx, `SELECT `+runCols+` FROM reconciliation_runs WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
		id, sc.TenantID, sc.Environment))
}

const itemCols = `id, tenant_id, environment, run_id, outcome, status, coalesce(subject,''), coalesce(paymesh_object_type,''),
	coalesce(paymesh_object_id,''), coalesce(record_ids,'{}'), details, amount_difference, coalesce(resolution,''),
	coalesce(resolved_by,''), resolved_at, coalesce(note,''), created_at`

func scanItem(row pgx.Row) (*Item, error) {
	var it Item
	var details []byte
	if err := row.Scan(&it.ID, &it.TenantID, &it.Environment, &it.RunID, &it.Outcome, &it.Status, &it.Subject, &it.ObjectType,
		&it.ObjectID, &it.RecordIDs, &details, &it.AmountDifference, &it.Resolution, &it.ResolvedBy, &it.ResolvedAt, &it.Note,
		&it.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if err := json.Unmarshal(details, &it.Details); err != nil {
		return nil, err
	}
	return &it, nil
}

func getItem(ctx context.Context, tx db.Tx, sc db.Scope, id string, forUpdate bool) (*Item, error) {
	q := `SELECT ` + itemCols + ` FROM reconciliation_items WHERE id=$1 AND tenant_id=$2 AND environment=$3`
	if forUpdate {
		q += ` FOR UPDATE`
	}
	return scanItem(tx.QueryRow(ctx, q, id, sc.TenantID, sc.Environment))
}

// GetRun reads a run.
func (s *Service) GetRun(ctx context.Context, sc db.Scope, id string) (*Run, error) {
	var r *Run
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		r, err = getRun(ctx, tx, sc, id)
		return err
	})
	return r, err
}

// GetItem reads an item.
func (s *Service) GetItem(ctx context.Context, sc db.Scope, id string) (*Item, error) {
	var it *Item
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		it, err = getItem(ctx, tx, sc, id, false)
		return err
	})
	return it, err
}

// RunFilter filters run listings.
type RunFilter struct {
	ConnectionID  string
	Status        string // stored status
	Limit         int
	StartingAfter string
}

// ListRuns lists runs newest first.
func (s *Service) ListRuns(ctx context.Context, sc db.Scope, f RunFilter) ([]*Run, bool, error) {
	var out []*Run
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+runCols+` FROM reconciliation_runs
			WHERE tenant_id=$1 AND environment=$2 AND ($3 = '' OR connection_id=$3) AND ($4 = '' OR status=$4)
			  AND ($5 = '' OR id < $5)
			ORDER BY id DESC LIMIT $6`, sc.TenantID, sc.Environment, f.ConnectionID, f.Status, f.StartingAfter, f.Limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanRun(rows)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	more := len(out) > f.Limit
	if more {
		out = out[:f.Limit]
	}
	return out, more, nil
}

// ItemFilter filters item listings.
type ItemFilter struct {
	Outcome       string
	Status        string
	Limit         int
	StartingAfter string
}

// ListItems lists a run's items in creation order.
func (s *Service) ListItems(ctx context.Context, sc db.Scope, runID string, f ItemFilter) ([]*Item, bool, error) {
	var out []*Item
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		if _, err := getRun(ctx, tx, sc, runID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+itemCols+` FROM reconciliation_items
			WHERE run_id=$1 AND tenant_id=$2 AND environment=$3 AND ($4 = '' OR outcome=$4) AND ($5 = '' OR status=$5)
			  AND ($6 = '' OR id > $6)
			ORDER BY id LIMIT $7`, runID, sc.TenantID, sc.Environment, f.Outcome, f.Status, f.StartingAfter, f.Limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			it, err := scanItem(rows)
			if err != nil {
				return err
			}
			out = append(out, it)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	more := len(out) > f.Limit
	if more {
		out = out[:f.Limit]
	}
	return out, more, nil
}
