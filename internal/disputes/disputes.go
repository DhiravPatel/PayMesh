package disputes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// Event types (07 §7.2.4). EventEvidenceDueSoon is the deadline alert of 08 §8.3; it is an
// addition to the catalogue (see IMPLEMENTATION_NOTES).
const (
	EventCreated         = "dispute.created"
	EventUpdated         = "dispute.updated"
	EventClosed          = "dispute.closed"
	EventEvidenceDueSoon = "dispute.evidence_due_soon"
)

// Errors.
var (
	// ErrUnmatched is returned when a dispute observation identifies no attempt on the
	// connection. The inbound webhook worker retries it a bounded number of times (the attempt
	// may not be committed yet) exactly like payments.ErrUnmatched.
	ErrUnmatched = errors.New("dispute observation matches no PayMesh attempt")
	// ErrAmbiguous is returned when the provider references match several attempts and none
	// of them is the single captured one: PayMesh never guesses.
	ErrAmbiguous = errors.New("dispute observation matches several attempts")
	// ErrInvalidObservation marks an observation the adapter should never have produced.
	ErrInvalidObservation = errors.New("invalid dispute observation")
)

// FileStore reads uploaded dispute evidence files (files table, purpose dispute_evidence).
// The files service implements it; without one, evidence can carry text only.
type FileStore interface {
	ReadFile(ctx context.Context, s db.Scope, fileID string) (sdk.EvidenceFile, error)
}

// Config holds the service dependencies.
type Config struct {
	DB       *db.DB
	Registry *registry.Registry
	Files    FileStore // optional
	Now      func() time.Time
	Log      *slog.Logger
	// SyncInterval is the provider refresh period of open disputes (default 24 h).
	SyncInterval time.Duration
}

// Service ingests disputes and serves the dispute API.
type Service struct {
	db    *db.DB
	reg   *registry.Registry
	files FileStore
	nowFn func() time.Time
	log   *slog.Logger
	sync  time.Duration
}

// New creates the service.
func New(cfg Config) *Service {
	if cfg.DB == nil || cfg.Registry == nil {
		panic("disputes: DB and Registry are required")
	}
	s := &Service{db: cfg.DB, reg: cfg.Registry, files: cfg.Files, nowFn: cfg.Now, log: cfg.Log, sync: cfg.SyncInterval}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.sync <= 0 {
		s.sync = 24 * time.Hour
	}
	return s
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Dispute is the dispute API object (IMPLEMENTATION_NOTES §6).
type Dispute struct {
	ID                  string      `json:"id"`
	Object              string      `json:"object"`
	PaymentID           string      `json:"payment_id"`
	AttemptID           string      `json:"attempt_id"`
	ConnectionID        string      `json:"connection_id"`
	Provider            string      `json:"provider"`
	ProviderDisputeID   string      `json:"provider_dispute_id"`
	Amount              int64       `json:"amount"`
	Currency            string      `json:"currency"`
	Reason              string      `json:"reason"`
	NetworkReasonCode   string      `json:"network_reason_code,omitempty"`
	Status              string      `json:"status"`
	EvidenceDueBy       *stamp.Time `json:"evidence_due_by,omitempty"`
	EvidenceSubmittedAt *stamp.Time `json:"evidence_submitted_at,omitempty"`
	Evidence            *Evidence   `json:"evidence,omitempty"`
	// Answer is set on a single dispute that needs a response, not in lists or events.
	Answer    *Answer     `json:"answer,omitempty"`
	ClosedAt  *stamp.Time `json:"closed_at,omitempty"`
	Livemode  bool        `json:"livemode"`
	CreatedAt stamp.Time  `json:"created_at"`
	UpdatedAt stamp.Time  `json:"updated_at"`

	version     int
	environment string
}

// Evidence is the merchant's evidence for a dispute (stored in disputes.evidence).
type Evidence struct {
	FileIDs []string `json:"file_ids"`
	// FileTypes says what a file shows (sdk.EvidenceTypes), by file id.
	FileTypes map[string]string `json:"file_types,omitempty"`
	Fields    map[string]string `json:"evidence"`
	// DefenseReason is the provider's defence reason the merchant chose, and DocumentTypes the
	// provider's document type of each file, by file id (Disputes.Reasons, contract 2.10).
	DefenseReason string            `json:"defense_reason,omitempty"`
	DocumentTypes map[string]string `json:"document_types,omitempty"`
	// HandledExternally records that the merchant answered in the provider's dashboard (08 §8.3):
	// PayMesh sent nothing.
	HandledExternally bool   `json:"handled_externally,omitempty"`
	SubmittedBy       string `json:"submitted_by,omitempty"`
	AcceptedBy        string `json:"accepted_by,omitempty"`
	// SubmissionPending is set while a provider submission is in flight or its outcome is
	// unknown; it blocks a second submission.
	SubmissionPending *stamp.Time `json:"submission_pending_since,omitempty"`
	// AcceptPending is the same for an acceptance.
	AcceptPending *stamp.Time `json:"accept_pending_since,omitempty"`
}

func (e *Evidence) fileType(id string) string {
	if t := e.FileTypes[id]; t != "" {
		return t
	}
	return sdk.EvidenceOther
}

// open reports whether a response is still possible.
func open(status string) bool {
	return status == string(sdk.DisputeNeedsResponse) || status == string(sdk.DisputeWarningNeedsResponse)
}

// reasons are the normalized dispute reasons (08 §8.3).
var reasons = map[string]bool{"fraudulent": true, "product_not_received": true, "duplicate": true, "subscription_cancelled": true,
	"credit_not_processed": true, "general": true, "unrecognized": true, "other": true}

// reasonAliases are provider words for them (Stripe, Razorpay).
var reasonAliases = map[string]string{"subscription_canceled": "subscription_cancelled",
	"goods_or_services_not_received_or_partially_received": "product_not_received"}

func normalizeReason(r string) string {
	r = strings.ToLower(strings.TrimSpace(r))
	switch {
	case r == "":
		return "general"
	case reasons[r]:
		return r
	case reasonAliases[r] != "":
		return reasonAliases[r]
	}
	return "other"
}

var statuses = map[sdk.DisputeStatus]bool{sdk.DisputeWarningNeedsResponse: true, sdk.DisputeWarningClosed: true,
	sdk.DisputeNeedsResponse: true, sdk.DisputeUnderReview: true, sdk.DisputeWon: true, sdk.DisputeLost: true, sdk.DisputeAccepted: true}

const columns = `d.id, d.environment, d.payment_id, d.attempt_id, d.connection_id, coalesce(pc.adapter_code,''), d.provider_dispute_id,
	d.amount, d.currency, d.reason, coalesce(d.network_reason_code,''), d.status, d.evidence_due_by, d.evidence_submitted_at, d.evidence,
	d.closed_at, d.version, d.created_at, d.updated_at`

const fromClause = ` FROM disputes d LEFT JOIN provider_connections pc ON pc.id = d.connection_id`

func scan(row pgx.Row) (*Dispute, error) {
	d := &Dispute{Object: "dispute"}
	var ev []byte
	err := row.Scan(&d.ID, &d.environment, &d.PaymentID, &d.AttemptID, &d.ConnectionID, &d.Provider, &d.ProviderDisputeID,
		&d.Amount, &d.Currency, &d.Reason, &d.NetworkReasonCode, &d.Status, &d.EvidenceDueBy, &d.EvidenceSubmittedAt, &ev,
		&d.ClosedAt, &d.version, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		return nil, db.NotFound(err)
	}
	d.Currency = strings.TrimSpace(d.Currency)
	d.Livemode = d.environment == string(sdk.EnvLive)
	if len(ev) > 0 && string(ev) != "null" {
		d.Evidence = &Evidence{}
		if err := json.Unmarshal(ev, d.Evidence); err != nil {
			return nil, fmt.Errorf("dispute %s evidence: %w", d.ID, err)
		}
	}
	for _, t := range []**stamp.Time{&d.EvidenceDueBy, &d.EvidenceSubmittedAt, &d.ClosedAt} {
		if *t != nil {
			u := stamp.At((*t).UTC())
			*t = &u
		}
	}
	d.CreatedAt, d.UpdatedAt = stamp.At(d.CreatedAt.UTC()), stamp.At(d.UpdatedAt.UTC())
	return d, nil
}

// get loads a dispute of the transaction's scope (optionally locking it).
func get(ctx context.Context, tx db.Tx, s db.Scope, id string, forUpdate bool) (*Dispute, error) {
	q := `SELECT ` + columns + fromClause + ` WHERE d.id=$1 AND d.tenant_id=$2 AND d.environment=$3`
	if forUpdate {
		q += ` FOR UPDATE OF d`
	}
	d, err := scan(tx.QueryRow(ctx, q, id, s.TenantID, s.Environment))
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("dispute", id)
	}
	return d, err
}

// eventObject is the event payload: the dispute without the merchant's evidence text.
func (d *Dispute) eventObject() Dispute {
	c := *d
	c.Evidence, c.Answer = nil, nil
	return c
}

// Apply ingests one verified dispute observation received on connection conn (07 §7.1,
// 08 §8.3). It is idempotent: replays of the same provider state change nothing.
func (s *Service) Apply(ctx context.Context, conn *registry.Conn, o sdk.Observation) error {
	if o.Ignored {
		return nil
	}
	if o.Kind != sdk.ObsDispute || o.Dispute == nil {
		return fmt.Errorf("%w: kind %q without dispute payload", ErrInvalidObservation, o.Kind)
	}
	obs := *o.Dispute
	if obs.ProviderDisputeID == "" {
		return fmt.Errorf("%w: provider dispute id missing", ErrInvalidObservation)
	}
	if obs.Status != "" && !statuses[obs.Status] {
		return fmt.Errorf("%w: unknown dispute status %q", ErrInvalidObservation, obs.Status)
	}
	return s.db.Tenant(ctx, conn.Scope(), func(tx db.Tx) error {
		_, err := s.applyTx(ctx, tx, conn, obs)
		return err
	})
}

// applyTx creates or updates the dispute an observation describes and returns it.
func (s *Service) applyTx(ctx context.Context, tx db.Tx, conn *registry.Conn, obs sdk.DisputeObservation) (*Dispute, error) {
	for range 2 {
		d, err := scan(tx.QueryRow(ctx, `SELECT `+columns+fromClause+` WHERE d.connection_id=$1 AND d.provider_dispute_id=$2
			AND d.tenant_id=$3 AND d.environment=$4 FOR UPDATE OF d`,
			conn.ID, obs.ProviderDisputeID, conn.TenantID, string(conn.Environment)))
		if err == nil {
			return d, s.update(ctx, tx, conn, d, obs)
		}
		if !errors.Is(err, db.ErrNotFound) {
			return nil, err
		}
		d, inserted, err := s.insert(ctx, tx, conn, obs)
		if err != nil || inserted {
			return d, err
		}
		// A concurrent transaction inserted the same dispute: apply as an update.
	}
	return nil, fmt.Errorf("dispute %s/%s: concurrent insert did not become visible", conn.ID, obs.ProviderDisputeID)
}

type attemptMatch struct {
	ID, PaymentID, Status, Currency string
	Amount, Captured                int64
}

// matchAttempt finds the attempt a dispute refers to on its connection, using the same
// identifiers as payment webhooks (attempt id, our provider reference, provider payment or
// order id). Disputes are raised on captured funds, so among several matches the single
// succeeded attempt wins; anything else is ambiguous.
func matchAttempt(ctx context.Context, tx db.Tx, sc db.Scope, connID string, ref sdk.PaymentRef) (*attemptMatch, error) {
	if ref.AttemptID == "" && ref.ProviderReference == "" && ref.ProviderPaymentID == "" && ref.ProviderOrderID == "" {
		return nil, ErrUnmatched
	}
	// One lookup per index: see payments.AttemptsByReference.
	rows, err := tx.Query(ctx, `SELECT id, payment_id, status, currency, amount, amount_captured FROM payment_attempts WHERE id IN (
			SELECT id FROM payment_attempts WHERE id=$2 AND connection_id=(SELECT $1::text)
			UNION SELECT id FROM payment_attempts WHERE connection_id=(SELECT $1::text) AND provider_reference=$3 AND $3 <> ''
			UNION SELECT id FROM payment_attempts WHERE connection_id=(SELECT $1::text) AND provider_payment_id=$4 AND $4 <> ''
			UNION SELECT id FROM payment_attempts WHERE connection_id=(SELECT $1::text) AND provider_order_id=$5 AND $5 <> '')
		AND tenant_id=$6 AND environment=$7 ORDER BY id LIMIT 5`,
		connID, ref.AttemptID, ref.ProviderReference, ref.ProviderPaymentID, ref.ProviderOrderID, sc.TenantID, sc.Environment)
	if err != nil {
		return nil, err
	}
	var list []attemptMatch
	for rows.Next() {
		var m attemptMatch
		if err := rows.Scan(&m.ID, &m.PaymentID, &m.Status, &m.Currency, &m.Amount, &m.Captured); err != nil {
			rows.Close()
			return nil, err
		}
		m.Currency = strings.TrimSpace(m.Currency)
		list = append(list, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	switch len(list) {
	case 0:
		return nil, ErrUnmatched
	case 1:
		return &list[0], nil
	}
	var succeeded []attemptMatch
	for _, m := range list {
		if m.Status == string(sdk.AttemptSucceeded) {
			succeeded = append(succeeded, m)
		}
	}
	if len(succeeded) == 1 {
		return &succeeded[0], nil
	}
	return nil, ErrAmbiguous
}

func (s *Service) insert(ctx context.Context, tx db.Tx, conn *registry.Conn, obs sdk.DisputeObservation) (*Dispute, bool, error) {
	m, err := matchAttempt(ctx, tx, conn.Scope(), conn.ID, obs.Payment)
	if err != nil {
		return nil, false, err
	}
	status := obs.Status
	if status == "" {
		status = sdk.DisputeNeedsResponse
	}
	amount, currency := obs.Amount.Amount, strings.ToUpper(obs.Amount.Currency)
	if amount <= 0 {
		amount = m.Captured
		if amount <= 0 {
			amount = m.Amount
		}
	}
	if currency == "" {
		currency = m.Currency
	}
	if !strings.EqualFold(currency, m.Currency) {
		// Stored as reported (the provider's own record), but the amount cannot be compared with
		// the charge: refunds treat a dispute that takes money in another currency as taking the
		// whole charge (internal/payments), and transfers are refused while any such dispute holds money.
		s.log.Warn("dispute currency differs from the charge's; it blocks refunds of the whole charge",
			"provider_dispute_id", obs.ProviderDisputeID, "payment_id", m.PaymentID, "attempt_id", m.ID,
			"dispute_currency", currency, "charge_currency", m.Currency)
	}
	var due, closed *time.Time
	if !obs.EvidenceDueBy.IsZero() {
		t := obs.EvidenceDueBy.UTC()
		due = &t
	}
	now := s.now()
	if sm.DisputeClosed(status) {
		closed = &now
	}
	if err := lockPayment(ctx, tx, conn.Scope(), m.PaymentID); err != nil {
		return nil, false, err
	}
	// The provider payment the dispute names tells a dispute of a duplicate capture of the
	// attempt from one of its own charge (refunds count each against its own money).
	meta := map[string]string{}
	if obs.Payment.ProviderPaymentID != "" {
		meta["provider_payment_id"] = obs.Payment.ProviderPaymentID
	}
	id := ids.New(ids.Dispute)
	tag, err := tx.Exec(ctx, `INSERT INTO disputes (id, tenant_id, environment, payment_id, attempt_id, connection_id, provider_dispute_id,
		amount, currency, reason, network_reason_code, status, provider_status_raw, evidence_due_by, closed_at, created_at, updated_at, metadata)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,NULLIF($11,''),$12,$13,$14,$15,$16,$16,$17)
		ON CONFLICT (connection_id, provider_dispute_id) DO NOTHING`,
		id, conn.TenantID, string(conn.Environment), m.PaymentID, m.ID, conn.ID, obs.ProviderDisputeID, amount, currency,
		normalizeReason(obs.Reason), obs.NetworkReasonCode, string(status), string(obs.Status), due, closed, now, mustJSON(meta))
	if err != nil {
		return nil, false, err
	}
	if tag.RowsAffected() == 0 {
		return nil, false, nil
	}
	d, err := get(ctx, tx, conn.Scope(), id, false)
	if err != nil {
		return nil, false, err
	}
	evs := []outbox.Event{{Type: EventCreated, ObjectType: "dispute", ObjectID: id, Sequence: 1, Object: d.eventObject()}}
	if closed != nil {
		evs = append(evs, outbox.Event{Type: EventClosed, ObjectType: "dispute", ObjectID: id, Sequence: 1, Object: d.eventObject()})
	}
	if _, err := outbox.Emit(ctx, tx, conn.Scope(), evs...); err != nil {
		return nil, false, err
	}
	return d, true, s.schedule(ctx, tx, conn, d)
}

// update applies an observation to an existing dispute. Status moves go through the state
// machine; a move it rejects (an out-of-order or stale provider event, or a provider report
// after the merchant accepted) leaves the status unchanged and is logged.
func (s *Service) update(ctx context.Context, tx db.Tx, conn *registry.Conn, d *Dispute, obs sdk.DisputeObservation) error {
	prev := map[string]any{}
	next := *d
	accepting := d.Evidence != nil && d.Evidence.AcceptPending != nil
	if accepting && obs.Status == sdk.DisputeLost {
		obs.Status = sdk.DisputeAccepted // how providers report an accepted dispute
	}
	reopened := d.Status == string(sdk.DisputeUnderReview) && open(string(obs.Status))
	if obs.Status != "" && string(obs.Status) != d.Status {
		if reopened && !obs.ObservedAt.After(d.UpdatedAt.Time) {
			s.log.Info("dispute observation ignored: older than the review", "dispute_id", d.ID, "to", obs.Status)
		} else if err := sm.DisputeTransition(sdk.DisputeStatus(d.Status), obs.Status); err != nil {
			s.log.Info("dispute observation ignored: transition not allowed", "dispute_id", d.ID, "from", d.Status, "to", obs.Status)
		} else {
			prev["status"] = d.Status
			next.Status = string(obs.Status)
			if reopened && d.EvidenceSubmittedAt != nil {
				// The provider wants more: the saved evidence becomes the draft of the next answer.
				prev["evidence_submitted_at"], next.EvidenceSubmittedAt = d.EvidenceSubmittedAt, nil
			}
			if d.Evidence != nil && (reopened || !open(next.Status)) {
				ev := *d.Evidence
				ev.SubmissionPending, ev.AcceptPending = nil, nil
				if reopened {
					ev.HandledExternally, ev.SubmittedBy = false, ""
				}
				next.Evidence = &ev
			}
		}
	}
	// Facts other than the status are only taken while the dispute is open: after closing,
	// the record is final.
	if !sm.DisputeClosed(sdk.DisputeStatus(d.Status)) {
		if obs.Amount.Amount > 0 && obs.Amount.Amount != d.Amount {
			prev["amount"], next.Amount = d.Amount, obs.Amount.Amount
		}
		if !obs.EvidenceDueBy.IsZero() && (d.EvidenceDueBy == nil || !obs.EvidenceDueBy.Equal(d.EvidenceDueBy.Time)) {
			t := obs.EvidenceDueBy.UTC()
			prev["evidence_due_by"], next.EvidenceDueBy = d.EvidenceDueBy, stamp.Ptr(&t)
		}
		if obs.NetworkReasonCode != "" && obs.NetworkReasonCode != d.NetworkReasonCode {
			prev["network_reason_code"], next.NetworkReasonCode = d.NetworkReasonCode, obs.NetworkReasonCode
		}
		if r := normalizeReason(obs.Reason); obs.Reason != "" && r != d.Reason {
			prev["reason"], next.Reason = d.Reason, r
		}
	}
	if len(prev) == 0 {
		return nil
	}
	_, status := prev["status"]
	_, amount := prev["amount"]
	if status || amount {
		if err := lockPayment(ctx, tx, conn.Scope(), d.PaymentID); err != nil {
			return err
		}
	}
	return s.save(ctx, tx, conn, d, &next, prev)
}

// lockPayment takes the payment row lock that refunds and transfers are made under, so a refund
// and a dispute that takes the same money back are serialized: whichever comes second sees the
// other. Disputes lock their own row first; nothing locks a dispute while holding a payment.
func lockPayment(ctx context.Context, tx db.Tx, sc db.Scope, paymentID string) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM payments WHERE id=$1 AND tenant_id=$2 AND environment=$3 FOR UPDATE`,
		paymentID, sc.TenantID, sc.Environment)
	return err
}

// save persists a changed dispute, bumps its version and emits dispute.updated, or
// dispute.closed when the change closes it.
func (s *Service) save(ctx context.Context, tx db.Tx, conn *registry.Conn, old, next *Dispute, prev map[string]any) error {
	now := s.now()
	closing := !sm.DisputeClosed(sdk.DisputeStatus(old.Status)) && sm.DisputeClosed(sdk.DisputeStatus(next.Status))
	if closing {
		next.ClosedAt = stamp.Ptr(&now)
	}
	var ev []byte
	if next.Evidence != nil {
		ev = mustJSON(next.Evidence)
	}
	err := tx.QueryRow(ctx, `UPDATE disputes SET status=$2, amount=$3, evidence_due_by=$4, network_reason_code=NULLIF($5,''), reason=$6,
		evidence=$7, evidence_submitted_at=$8, closed_at=$9, version=version+1 WHERE id=$1 AND tenant_id=$10 AND environment=$11
		RETURNING version, updated_at`,
		old.ID, next.Status, next.Amount, next.EvidenceDueBy, next.NetworkReasonCode, next.Reason, ev, next.EvidenceSubmittedAt,
		next.ClosedAt, conn.TenantID, string(conn.Environment)).Scan(&next.version, &next.UpdatedAt)
	if err != nil {
		return err
	}
	next.UpdatedAt = stamp.At(next.UpdatedAt.UTC())
	typ := EventUpdated
	if closing {
		typ = EventClosed
	}
	if _, err := outbox.Emit(ctx, tx, conn.Scope(), outbox.Event{Type: typ, ObjectType: "dispute", ObjectID: old.ID,
		Sequence: int64(next.version), Object: next.eventObject(), Previous: prev}); err != nil {
		return err
	}
	*old = *next
	return s.schedule(ctx, tx, conn, old)
}

// Job kinds.
const (
	JobSync     = "dispute.sync"
	JobReminder = "dispute.reminder"
	JobPoll     = "dispute.poll"
	JobList     = "dispute.list"
)

// reminderDays are the alert points before evidence_due_by (08 §8.3).
var reminderDays = []int{7, 3, 1}

// schedule enqueues the provider refresh and the deadline reminders of an open dispute. Unique
// keys make it idempotent; reminder keys include the deadline, so a moved deadline schedules
// new reminders and the handler drops those of the old one.
func (s *Service) schedule(ctx context.Context, tx db.Tx, conn *registry.Conn, d *Dispute) error {
	if sm.DisputeClosed(sdk.DisputeStatus(d.Status)) {
		return nil
	}
	sc := conn.Scope()
	if s.disputeAPI(ctx, conn) && !s.statusByWebhook(ctx, conn) {
		if err := jobs.EnqueueIfAbsent(ctx, tx, jobs.Spec{Kind: JobSync, TenantID: sc.TenantID, Environment: sc.Environment,
			Payload: map[string]string{"dispute_id": d.ID}, RunAt: s.now().Add(s.sync), UniqueKey: JobSync + ":" + d.ID}); err != nil {
			return err
		}
	}
	if !open(d.Status) || d.EvidenceDueBy == nil || d.EvidenceSubmittedAt != nil {
		return nil
	}
	now, due := s.now(), *d.EvidenceDueBy
	if !due.After(now) {
		return nil
	}
	// A dispute that arrives inside an alert window gets one immediate reminder for the most
	// urgent threshold already passed, then the remaining future ones.
	immediate := 0
	for _, days := range reminderDays {
		at := due.Add(-time.Duration(days) * 24 * time.Hour)
		if !at.After(now) {
			immediate = days
			continue
		}
		if err := s.enqueueReminder(ctx, tx, sc, d.ID, days, due.Time, at); err != nil {
			return err
		}
	}
	if immediate > 0 {
		return s.enqueueReminder(ctx, tx, sc, d.ID, immediate, due.Time, now)
	}
	return nil
}

func (s *Service) enqueueReminder(ctx context.Context, tx db.Tx, sc db.Scope, id string, days int, due, at time.Time) error {
	return jobs.EnqueueIfAbsent(ctx, tx, jobs.Spec{Kind: JobReminder, TenantID: sc.TenantID, Environment: sc.Environment,
		Payload: reminderPayload{DisputeID: id, Days: days, Due: due.Unix()}, RunAt: at, MaxAttempts: 5,
		UniqueKey: fmt.Sprintf("%s:%s:%d:%d", JobReminder, id, days, due.Unix())})
}

type reminderPayload struct {
	DisputeID string `json:"dispute_id"`
	Days      int    `json:"days"`
	Due       int64  `json:"due"`
}

// disputeAPI reports whether the connection's adapter exposes the dispute API.
func (s *Service) disputeAPI(ctx context.Context, conn *registry.Conn) bool {
	if conn.Adapter == nil {
		return false
	}
	if _, ok := sdk.Optional[sdk.DisputeProvider](conn.Adapter.Provider); !ok {
		return false
	}
	caps, err := s.reg.Capabilities(ctx, conn)
	return err == nil && caps.Disputes != nil && caps.Disputes.API
}

// statusByWebhook reports a provider that cannot be asked for a dispute's status (contract 2.10).
func (s *Service) statusByWebhook(ctx context.Context, conn *registry.Conn) bool {
	if conn == nil || conn.Adapter == nil {
		return false
	}
	caps, err := s.reg.Capabilities(ctx, conn)
	return err == nil && caps.Disputes != nil && caps.Disputes.StatusByWebhook
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("disputes: marshal %T: %v", v, err))
	}
	return b
}
