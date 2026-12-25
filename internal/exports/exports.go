package exports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/vault"
)

// JobBuild builds one export file (payload export_id).
const JobBuild = "export.build"

// DefaultRetention is how long a completed export can be downloaded.
const DefaultRetention = 7 * 24 * time.Hour

// Limits of requested exports: at most MaxActive queued or running at a time per tenant
// environment (scheduled report exports not counted), each over at most MaxRange.
const (
	MaxActive = 3
	MaxRange  = 366 * 24 * time.Hour
)

// systemReport is created_by of the exports of scheduled reports (internal/reports).
const systemReport = "system:report"

// checkActive refuses a requested export while MaxActive are queued or running. The lock makes
// concurrent requests count one after the other.
func checkActive(ctx context.Context, tx db.Tx, sc db.Scope) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('exports_active:' || $1 || ':' || $2, 0))`,
		sc.TenantID, sc.Environment); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM exports WHERE tenant_id=$1 AND environment=$2 AND status IN ('pending','running')
		AND coalesce(created_by,'') <> $3`, sc.TenantID, sc.Environment, systemReport).Scan(&n); err != nil {
		return err
	}
	if n >= MaxActive {
		e := apierr.New("rate_limited", "%d exports are already queued or running; wait until one completes", n)
		e.RetryAfter = 60
		return e
	}
	return nil
}

// Stored statuses; the API renders pending as "queued" and succeeded as "completed".
const (
	statusPending   = "pending"
	statusRunning   = "running"
	statusSucceeded = "succeeded"
	statusFailed    = "failed"
	statusExpired   = "expired"
)

// Service creates, builds and serves data exports.
type Service struct {
	DB    *db.DB
	Vault *vault.Vault
	Files *files.Service
	Log   *slog.Logger
	Now   func() time.Time
	// Retention is how long export files are kept (default 7 days).
	Retention time.Duration
	// PageSize is the number of rows read per query (default 1000).
	PageSize int
}

// New returns an export service.
func New(d *db.DB, v *vault.Vault, f *files.Service, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{DB: d, Vault: v, Files: f, Log: log, Retention: DefaultRetention, PageSize: 1000}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Filters narrow an export. Each filter applies to the objects that have the column
// (connection_id, status, currency, recipient_id) and is ignored for the others.
type Filters struct {
	ConnectionID string `json:"connection_id,omitempty"`
	Status       string `json:"status,omitempty"`
	Currency     string `json:"currency,omitempty"`
	RecipientID  string `json:"recipient_id,omitempty"` // transfers and transfer_entries
	// CustomerID is set only on customer data exports (customerdata.go).
	CustomerID string `json:"customer_id,omitempty"`
}

func (f Filters) empty() bool { return f == Filters{} }

// Export is an export request.
type Export struct {
	ID          string
	TenantID    string
	Environment string
	Objects     []string
	Format      string
	From, To    time.Time
	Status      string
	FileID      string
	RowCount    *int64
	Error       string
	CreatedBy   string
	Filters     Filters
	IncludePII  bool
	CreatedAt   time.Time
	CompletedAt *time.Time
	ExpiresAt   *time.Time
}

// Object is the API representation (notes §6 export).
type Object struct {
	ID             string      `json:"id"`
	Object         string      `json:"object"`
	Objects        []string    `json:"objects"`
	Format         string      `json:"format"`
	From           stamp.Time  `json:"from"`
	To             stamp.Time  `json:"to"`
	Filters        *Filters    `json:"filters,omitempty"`
	Status         string      `json:"status"`
	PIIIncluded    bool        `json:"pii_included"`
	RowCount       *int64      `json:"row_count,omitempty"`
	FileID         string      `json:"file_id,omitempty"`
	FailureMessage string      `json:"failure_message,omitempty"`
	Livemode       bool        `json:"livemode"`
	CreatedAt      stamp.Time  `json:"created_at"`
	CompletedAt    *stamp.Time `json:"completed_at,omitempty"`
	ExpiresAt      *stamp.Time `json:"expires_at,omitempty"`
}

// APIStatus maps a stored status to the API enum.
func APIStatus(s string) string {
	switch s {
	case statusPending:
		return "queued"
	case statusSucceeded:
		return "completed"
	}
	return s
}

// Render returns the API object.
func (e *Export) Render() Object {
	o := Object{ID: e.ID, Object: "export", Objects: e.Objects, Format: e.Format, From: stamp.At(e.From), To: stamp.At(e.To), Status: APIStatus(e.Status),
		PIIIncluded: e.IncludePII, RowCount: e.RowCount, FileID: e.FileID, FailureMessage: e.Error, Livemode: e.Environment == "live",
		CreatedAt: stamp.At(e.CreatedAt), CompletedAt: stamp.Ptr(e.CompletedAt), ExpiresAt: stamp.Ptr(e.ExpiresAt)}
	if !e.Filters.empty() {
		f := e.Filters
		o.Filters = &f
	}
	if e.Status == statusExpired {
		o.FileID = ""
	}
	return o
}

// ErrNotFound is returned for unknown exports.
var ErrNotFound = errors.New("export not found")

const exportCols = `id, tenant_id, environment, objects, format, period_from, period_to, status, coalesce(file_id,''), row_count,
	coalesce(error,''), coalesce(created_by,''), filters, include_pii, created_at, completed_at, expires_at`

func scanExport(row pgx.Row) (*Export, error) {
	var e Export
	var filters []byte
	if err := row.Scan(&e.ID, &e.TenantID, &e.Environment, &e.Objects, &e.Format, &e.From, &e.To, &e.Status, &e.FileID, &e.RowCount,
		&e.Error, &e.CreatedBy, &filters, &e.IncludePII, &e.CreatedAt, &e.CompletedAt, &e.ExpiresAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal(filters, &e.Filters)
	return &e, nil
}

// CreateParams describes a new export.
type CreateParams struct {
	Objects    []string
	Format     string
	From, To   time.Time
	Filters    Filters
	CreatedBy  string
	IncludePII bool
	// Audit is written in the creating transaction (ObjectID filled in).
	Audit *audit.Event
	// Within, when set, runs in the creating transaction: the export exists only if it succeeds
	// (internal/reports).
	Within func(ctx context.Context, tx db.Tx, exportID string) error
}

// Create validates and queues an export.
func (s *Service) Create(ctx context.Context, sc db.Scope, p CreateParams) (*Export, error) {
	if len(p.Objects) == 0 {
		return nil, apierr.Invalid("objects", "objects must list at least one of %s", strings.Join(Objects, ", "))
	}
	seen := map[string]bool{}
	for _, o := range p.Objects {
		if !slices.Contains(Objects, o) {
			return nil, apierr.Invalid("objects", "unknown object %q; exportable objects are %s", o, strings.Join(Objects, ", "))
		}
		if seen[o] {
			return nil, apierr.Invalid("objects", "%q is listed twice", o)
		}
		seen[o] = true
	}
	if p.Format != "csv" && p.Format != "jsonl" {
		return nil, apierr.Invalid("format", "format must be csv or jsonl")
	}
	switch {
	case p.From.IsZero():
		return nil, apierr.Invalid("from", "from is required")
	case p.To.IsZero():
		return nil, apierr.Invalid("to", "to is required")
	case !p.To.After(p.From):
		return nil, apierr.Invalid("to", "to must be after from")
	case p.To.Sub(p.From) > MaxRange:
		return nil, apierr.Invalid("to", "an export covers at most 366 days; split a longer period into several exports")
	}
	if p.Filters.CustomerID != "" {
		return nil, apierr.Invalid("filters.customer_id", "export one customer's data with POST /v1/customers/{id}/data_export")
	}
	if p.Filters.ConnectionID != "" && !ids.Valid(p.Filters.ConnectionID, ids.Connection) {
		return nil, apierr.Invalid("filters.connection_id", "connection_id must be a connection id")
	}
	if p.Filters.RecipientID != "" && !ids.Valid(p.Filters.RecipientID, ids.TransferRecipient) {
		return nil, apierr.Invalid("filters.recipient_id", "recipient_id must be a transfer recipient id")
	}
	if len(p.Filters.Status) > 40 {
		return nil, apierr.Invalid("filters.status", "unknown status")
	}
	p.Filters.Currency = strings.ToUpper(p.Filters.Currency)
	if p.Filters.Currency != "" && len(p.Filters.Currency) != 3 {
		return nil, apierr.Param("currency_invalid", "filters.currency", "currency must be an ISO 4217 code")
	}
	filters, err := json.Marshal(p.Filters)
	if err != nil {
		return nil, err
	}
	id := ids.New(ids.Export)
	var out *Export
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if p.CreatedBy != systemReport {
			if err := checkActive(ctx, tx, sc); err != nil {
				return err
			}
		}
		var err error
		out, err = scanExport(tx.QueryRow(ctx, `INSERT INTO exports (id, tenant_id, environment, objects, format, period_from, period_to,
				status, created_by, filters, include_pii)
			VALUES ($1,$2,$3,$4,$5,$6,$7,'pending',NULLIF($8,''),$9,$10) RETURNING `+exportCols,
			id, sc.TenantID, sc.Environment, p.Objects, p.Format, p.From.UTC(), p.To.UTC(), p.CreatedBy, filters, p.IncludePII))
		if err != nil {
			return err
		}
		if err := jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobBuild, TenantID: sc.TenantID, Environment: sc.Environment,
			Payload: map[string]string{"export_id": id}, UniqueKey: JobBuild + ":" + id, MaxAttempts: 5}); err != nil {
			return err
		}
		if p.Within != nil {
			if err := p.Within(ctx, tx, id); err != nil {
				return err
			}
		}
		if p.Audit != nil {
			e := *p.Audit
			e.TenantID, e.Environment, e.ObjectType, e.ObjectID = sc.TenantID, sc.Environment, "export", id
			if _, err := audit.Write(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Get reads an export.
func (s *Service) Get(ctx context.Context, sc db.Scope, id string) (*Export, error) {
	var e *Export
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		e, err = scanExport(tx.QueryRow(ctx, `SELECT `+exportCols+` FROM exports WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
			id, sc.TenantID, sc.Environment))
		return err
	})
	return e, err
}

// List lists exports newest first.
func (s *Service) List(ctx context.Context, sc db.Scope, limit int, startingAfter string) ([]*Export, bool, error) {
	var out []*Export
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+exportCols+` FROM exports WHERE tenant_id=$1 AND environment=$2 AND ($3 = '' OR id < $3)
			ORDER BY id DESC LIMIT $4`, sc.TenantID, sc.Environment, startingAfter, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			e, err := scanExport(rows)
			if err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, nil
}

// Register installs the export build job.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobBuild, 30*time.Minute, func(ctx context.Context, j *jobs.Job) error {
		sc, ok := j.Scope()
		if !ok {
			return &jobs.Permanent{Err: errors.New("export.build job without tenant scope")}
		}
		var p struct {
			ExportID string `json:"export_id"`
		}
		if err := j.Decode(&p); err != nil || p.ExportID == "" {
			return &jobs.Permanent{Err: errors.New("export.build job without export_id")}
		}
		err := s.Build(ctx, sc, p.ExportID)
		if err == nil {
			return nil
		}
		var ra *jobs.RetryAfter
		if errors.As(err, &ra) {
			return err
		}
		if j.Attempts >= j.MaxAttempts {
			s.fail(ctx, sc, p.ExportID)
			return &jobs.Permanent{Err: err}
		}
		return err
	})
}

func (s *Service) fail(ctx context.Context, sc db.Scope, id string) {
	err := s.DB.Tenant(context.WithoutCancel(ctx), sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE exports SET status='failed', error='the export could not be generated', completed_at=now()
			WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND status IN ('pending','running')`, id, sc.TenantID, sc.Environment)
		return err
	})
	if err != nil {
		s.Log.Error("exports: could not mark export failed", "export_id", id, "error", err)
	}
}

// lock makes sure that a job re-claimed after its lease expired never builds the same export twice
// concurrently.
func (s *Service) lock(ctx context.Context, id string) (func(), error) {
	unlock, ok, err := s.DB.TryLock(ctx, "export:"+id)
	if err == nil && !ok {
		err = &jobs.RetryAfter{After: time.Minute, Reason: "export is being built by another worker"}
	}
	return unlock, err
}

// Build generates the export file. An interrupted build restarts from the beginning with a new
// file; chunks of the abandoned attempt are removed by the retention job.
func (s *Service) Build(ctx context.Context, sc db.Scope, id string) error {
	e, err := s.Get(ctx, sc, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if e.Status != statusPending && e.Status != statusRunning {
		return nil
	}
	unlock, err := s.lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE exports SET status='running' WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND status IN ('pending','running')`,
			id, sc.TenantID, sc.Environment)
		return err
	}); err != nil {
		return err
	}
	exp := s.now().Add(s.Retention).UTC()
	ext, ct := "csv", "text/csv"
	switch e.Format {
	case "jsonl":
		ext, ct = "jsonl", "application/x-ndjson"
	case "json":
		ext, ct = "json", "application/json"
	}
	w := s.Files.NewWriter(ctx, sc, files.PutParams{Purpose: files.PurposeExport, Filename: e.ID + "." + ext, ContentType: ct,
		UploadedBy: "system:export", ExpiresAt: &exp})
	var rows int64
	if e.isCustomerData() {
		n, err := s.buildCustomerData(ctx, sc, e, w)
		if err != nil {
			w.Abort()
			return err
		}
		rows = n
	} else {
		enc := newEncoder(e.Format, w, e.Objects)
		for _, obj := range e.Objects {
			n, err := s.dump(ctx, sc, e, defs[obj], enc)
			rows += n
			if err != nil {
				w.Abort()
				return err
			}
		}
		if err := enc.Close(); err != nil {
			w.Abort()
			return err
		}
	}
	f, err := w.Commit()
	if err != nil {
		w.Abort()
		return err
	}
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE exports SET status='succeeded', file_id=$2, row_count=$3, completed_at=now(), expires_at=$4, error=NULL
			WHERE id=$1 AND tenant_id=$5 AND environment=$6 AND status IN ('pending','running')`, id, f.ID, rows, f.ExpiresAt, sc.TenantID, sc.Environment)
		return err
	})
}

// ulidPrefix returns the 10-character time component of a ULID for t.
func ulidPrefix(t time.Time) string {
	const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	ms := uint64(max(t.UnixMilli(), 0))
	var out [10]byte
	for i := 9; i >= 0; i-- {
		out[i] = crockford[ms&31]
		ms >>= 5
	}
	return string(out[:])
}

// dump streams one object type. Rows are read in id order (ids are time-ordered ULIDs, so the
// primary key bounds the scan to the period) in short read transactions of PageSize rows; the
// created_at condition keeps the period exact.
func (s *Service) dump(ctx context.Context, sc db.Scope, e *Export, def *objectDef, enc encoder) (int64, error) {
	exprs := make([]string, len(def.cols))
	names := make([]string, len(def.cols))
	for i, c := range def.cols {
		exprs[i], names[i] = c.expr, c.name
	}
	// One minute of slack on the id bounds covers ids minted just before created_at was set.
	lo := def.prefix + ulidPrefix(e.From.Add(-time.Minute)) + "0000000000000000"
	hi := def.prefix + ulidPrefix(e.To.Add(time.Minute)) + "ZZZZZZZZZZZZZZZZ"
	when := "t.created_at"
	if def.when != "" {
		lo, hi, when = def.prefix, def.prefix+strings.Repeat("Z", 26), def.when // every id of the type
	}
	args := []any{"", hi, sc.TenantID, sc.Environment, e.From, e.To}
	where := []string{"t.id > $1", "t.id <= $2", "t.tenant_id = $3", "t.environment = $4", when + " >= $5", when + " < $6"}
	if def.where != "" {
		where = append(where, def.where)
	}
	for key, val := range map[string]string{"connection_id": e.Filters.ConnectionID, "status": e.Filters.Status, "currency": e.Filters.Currency,
		"recipient_id": e.Filters.RecipientID} {
		if expr, ok := def.filters[key]; ok && val != "" {
			args = append(args, val)
			where = append(where, fmt.Sprintf("%s = $%d", expr, len(args)))
		}
	}
	args = append(args, s.PageSize)
	q := `SELECT ` + strings.Join(exprs, ", ") + ` FROM ` + def.table + ` t WHERE ` + strings.Join(where, " AND ") +
		fmt.Sprintf(` ORDER BY t.id LIMIT $%d`, len(args))
	cursor := lo
	var n int64
	for {
		args[0] = cursor
		var page [][]any
		err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
			page = page[:0] // a retried transaction starts the page again
			rows, err := tx.Query(ctx, q, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				vals, err := rows.Values()
				if err != nil {
					rows.Close()
					return err
				}
				page = append(page, vals)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if def.post != nil {
				for _, vals := range page {
					if err := def.post(ctx, tx, sc, s.Vault, e.IncludePII, vals); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return n, err
		}
		for _, vals := range page {
			if err := enc.Write(def.single, names, vals); err != nil {
				return n, err
			}
			n++
		}
		if len(page) < s.PageSize {
			return n, nil
		}
		last, _ := page[len(page)-1][0].(string)
		cursor = last
	}
}

// Expire marks completed exports past their expiry as expired (retention job); their files
// expire at the same time and are purged by files.PurgeExpired.
func Expire(ctx context.Context, d *db.DB, now time.Time, limit int) (int64, error) {
	var n int64
	err := d.System(ctx, func(tx db.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE exports SET status='expired' WHERE id IN (
			SELECT id FROM exports WHERE status='succeeded' AND expires_at < $1 ORDER BY expires_at LIMIT $2)`, now, limit)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}
