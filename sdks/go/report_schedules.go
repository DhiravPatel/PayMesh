package paymesh

import (
	"context"
	"net/http"
	"time"
)

// ===================== Report schedules =====================

// ReportScheduleKind is what a scheduled report holds.
type ReportScheduleKind string

// Report kinds.
const (
	// ReportSummary e-mails sales, refunds, disputes, customers, payment methods and failures.
	ReportSummary ReportScheduleKind = "summary"
	// ReportExport makes an export and e-mails a link to it in the dashboard.
	ReportExport ReportScheduleKind = "export"
)

// ReportScheduleFrequency is how often a report is sent, in the account's time zone.
type ReportScheduleFrequency string

// Report frequencies.
const (
	ReportDaily   ReportScheduleFrequency = "daily"   // the day before
	ReportWeekly  ReportScheduleFrequency = "weekly"  // Monday to Sunday before; needs Weekday
	ReportMonthly ReportScheduleFrequency = "monthly" // the calendar month before; needs MonthDay
)

// ReportScheduleStatus is whether a schedule sends its reports.
type ReportScheduleStatus string

// Report schedule statuses.
const (
	ReportScheduleActive ReportScheduleStatus = "active"
	ReportSchedulePaused ReportScheduleStatus = "paused"
)

// ReportRunStatus is the state of one report sent by a schedule.
type ReportRunStatus string

// Report run statuses.
const (
	ReportRunPending ReportRunStatus = "pending"
	ReportRunSent    ReportRunStatus = "sent"
	ReportRunFailed  ReportRunStatus = "failed"
)

// ReportSchedule (rps_...) e-mails a summary of the business, or an export of the records, to
// members of the account for the last day, week or month in the account's time zone.
type ReportSchedule struct {
	ID        string                  `json:"id"`
	Object    string                  `json:"object"`
	Kind      ReportScheduleKind      `json:"kind"`
	Name      string                  `json:"name"`
	Frequency ReportScheduleFrequency `json:"frequency"`
	Weekday   int                     `json:"weekday,omitempty"`   // weekly only: 1 is Monday, 7 Sunday
	MonthDay  int                     `json:"month_day,omitempty"` // monthly only: 1 to 28
	Hour      int                     `json:"hour"`                // 0 to 23, in the account's time zone
	Currency  string                  `json:"currency,omitempty"`  // summary only
	Objects   []string                `json:"objects,omitempty"`   // export only: Export* object names
	Format    string                  `json:"format,omitempty"`    // export only: csv or jsonl
	// Recipients are members of the account, by user id (usr_...). Who may still see the report is
	// checked again for every report; the others are left out.
	Recipients []string             `json:"recipients"`
	Status     ReportScheduleStatus `json:"status"`
	NextRunAt  *time.Time           `json:"next_run_at"` // nil while paused
	Livemode   bool                 `json:"livemode"`
	CreatedAt  time.Time            `json:"created_at"`
	UpdatedAt  time.Time            `json:"updated_at"`
}

// ReportScheduleCreateParams is the body of POST /v1/admin/report_schedules. A summary needs
// recipients who may read analytics; an export, recipients who may make exports.
type ReportScheduleCreateParams struct {
	Params    `json:"-"`
	Kind      ReportScheduleKind      `json:"kind"`
	Name      string                  `json:"name"`
	Frequency ReportScheduleFrequency `json:"frequency"`
	Weekday   int                     `json:"weekday,omitempty"`   // required for weekly: 1 is Monday, 7 Sunday
	MonthDay  int                     `json:"month_day,omitempty"` // required for monthly: 1 to 28
	Hour      *int                    `json:"hour,omitempty"`      // 0 to 23; default 9
	Currency  string                  `json:"currency,omitempty"`  // summary only; default the account's currency
	Objects   []string                `json:"objects,omitempty"`   // export only: Export* object names
	Format    string                  `json:"format,omitempty"`    // export only: ExportFormatCSV (default) or ExportFormatJSONL
	// Recipients are 1 to 20 members of the account, by user id.
	Recipients []string `json:"recipients"`
}

// ReportScheduleUpdateParams is the body of PATCH /v1/admin/report_schedules/{id}. Absent fields
// are kept and the kind never changes; a new Frequency needs its Weekday or MonthDay in the same
// request. Status ReportSchedulePaused stops the reports until it is ReportScheduleActive again.
type ReportScheduleUpdateParams struct {
	Params    `json:"-"`
	Name      string                  `json:"name,omitempty"`
	Frequency ReportScheduleFrequency `json:"frequency,omitempty"`
	Weekday   int                     `json:"weekday,omitempty"`
	MonthDay  int                     `json:"month_day,omitempty"`
	Hour      *int                    `json:"hour,omitempty"`
	// Currency is for summaries; String("") goes back to the account's currency.
	Currency   *string              `json:"currency,omitempty"`
	Objects    []string             `json:"objects,omitempty"`
	Format     string               `json:"format,omitempty"`
	Recipients []string             `json:"recipients,omitempty"`
	Status     ReportScheduleStatus `json:"status,omitempty"`
}

// ReportRun (rpr_...) is one report sent by a schedule.
type ReportRun struct {
	ID         string          `json:"id"`
	Object     string          `json:"object"`
	ScheduleID string          `json:"schedule_id"`
	PeriodFrom time.Time       `json:"period_from"`
	PeriodTo   time.Time       `json:"period_to"`
	Manual     bool            `json:"manual"` // sent with Send, besides the schedule
	Status     ReportRunStatus `json:"status"`
	ExportID   string          `json:"export_id,omitempty"` // export reports only
	Recipients int             `json:"recipients"`          // how many members it was e-mailed to
	Error      string          `json:"error,omitempty"`     // why it was not sent
	CreatedAt  time.Time       `json:"created_at"`
	SentAt     *time.Time      `json:"sent_at"`
}

// ReportRecipient is an active member of the account who may receive a kind of report; put its
// ID in Recipients.
type ReportRecipient struct {
	ID     string `json:"id"`
	Object string `json:"object"`
	Name   string `json:"name,omitempty"`
	Email  string `json:"email"`
	Role   string `json:"role"`
}

// ReportRecipientListParams filters GET /v1/admin/report_recipients.
type ReportRecipientListParams struct {
	Kind ReportScheduleKind `query:"kind"` // required
}

// ReportSchedulesService accesses /v1/admin/report_schedules. At most 20 schedules in each mode (test and live), whatever their kind.
type ReportSchedulesService struct{ c *Client }

// Create creates a schedule.
func (s *ReportSchedulesService) Create(ctx context.Context, params *ReportScheduleCreateParams, opts ...RequestOption) (*ReportSchedule, error) {
	return doObj[ReportSchedule](ctx, s.c, http.MethodPost, "/v1/admin/report_schedules", nil, params, opts)
}

// List returns one page of schedules, newest first.
func (s *ReportSchedulesService) List(ctx context.Context, params *ListParams, opts ...RequestOption) (*List[ReportSchedule], error) {
	return getList[ReportSchedule](ctx, s.c, "/v1/admin/report_schedules", encodeQuery(params), opts)
}

// Iter iterates over all schedules.
func (s *ReportSchedulesService) Iter(ctx context.Context, params *ListParams, opts ...RequestOption) *Iter[ReportSchedule] {
	return iterList[ReportSchedule](ctx, s.c, "/v1/admin/report_schedules", encodeQuery(params), opts)
}

// Retrieve fetches a schedule.
func (s *ReportSchedulesService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*ReportSchedule, error) {
	return doObj[ReportSchedule](ctx, s.c, http.MethodGet, pathf("/v1/admin/report_schedules/%s", id), nil, nil, opts)
}

// Update changes a schedule (PATCH), or pauses and resumes it with Status.
func (s *ReportSchedulesService) Update(ctx context.Context, id string, params *ReportScheduleUpdateParams, opts ...RequestOption) (*ReportSchedule, error) {
	return doObj[ReportSchedule](ctx, s.c, http.MethodPatch, pathf("/v1/admin/report_schedules/%s", id), nil, params, opts)
}

// Delete deletes a schedule; the reports it sent are deleted with it.
func (s *ReportSchedulesService) Delete(ctx context.Context, id string, opts ...RequestOption) (*DeletedObject, error) {
	return doObj[DeletedObject](ctx, s.c, http.MethodDelete, pathf("/v1/admin/report_schedules/%s", id), nil, nil, opts)
}

// Send sends the report of the last complete period now, besides the schedule. At most 10 an
// hour for each account (429 otherwise).
func (s *ReportSchedulesService) Send(ctx context.Context, id string, opts ...RequestOption) (*ReportRun, error) {
	return doObj[ReportRun](ctx, s.c, http.MethodPost, pathf("/v1/admin/report_schedules/%s/send", id), nil, nil, opts)
}

// ListRuns returns one page of the reports a schedule sent, newest first.
func (s *ReportSchedulesService) ListRuns(ctx context.Context, id string, params *ListParams, opts ...RequestOption) (*List[ReportRun], error) {
	return getList[ReportRun](ctx, s.c, pathf("/v1/admin/report_schedules/%s/runs", id), encodeQuery(params), opts)
}

// IterRuns iterates over all the reports a schedule sent.
func (s *ReportSchedulesService) IterRuns(ctx context.Context, id string, params *ListParams, opts ...RequestOption) *Iter[ReportRun] {
	return iterList[ReportRun](ctx, s.c, pathf("/v1/admin/report_schedules/%s/runs", id), encodeQuery(params), opts)
}

// ListRecipients returns the active members of the account who may receive a kind of report, for
// choosing Recipients (GET /v1/admin/report_recipients; one page holds them all).
func (s *ReportSchedulesService) ListRecipients(ctx context.Context, params *ReportRecipientListParams, opts ...RequestOption) (*List[ReportRecipient], error) {
	return getList[ReportRecipient](ctx, s.c, "/v1/admin/report_recipients", encodeQuery(params), opts)
}
