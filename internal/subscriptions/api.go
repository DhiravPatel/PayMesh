package subscriptions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/payments"
)

const (
	maxTrialDays   = 730
	maxTotalCycles = 1200
	maxStartAhead  = 2 * 366 * day
)

// Routes implements api.Module. Subscriptions debit mandates, so they use the mandates scopes.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/plans", s.createPlan)
	httpx.Route(m, "GET /v1/admin/analytics/subscriptions", s.handleMetrics)
	httpx.Route(m, "GET /v1/admin/analytics/subscriptions/movements", s.handleMovements)
	httpx.Route(m, "GET /v1/plans", s.listPlans)
	httpx.Route(m, "GET /v1/plans/{id}", s.getPlan)
	httpx.Route(m, "PATCH /v1/plans/{id}", s.updatePlan)
	httpx.Route(m, "POST /v1/coupons", s.createCoupon)
	httpx.Route(m, "GET /v1/coupons", s.listCoupons)
	httpx.Route(m, "GET /v1/coupons/{id}", s.getCoupon)
	httpx.Route(m, "PATCH /v1/coupons/{id}", s.updateCoupon)
	httpx.Route(m, "POST /v1/subscriptions", s.create)
	httpx.Route(m, "GET /v1/subscriptions", s.list)
	httpx.Route(m, "GET /v1/subscriptions/{id}", s.get)
	httpx.Route(m, "PATCH /v1/subscriptions/{id}", s.update)
	httpx.Route(m, "GET /v1/subscriptions/{id}/plan_change_preview", s.previewChange)
	httpx.Route(m, "POST /v1/subscriptions/{id}/pause", s.pause)
	httpx.Route(m, "POST /v1/subscriptions/{id}/resume", s.unpause)
	httpx.Route(m, "POST /v1/subscriptions/{id}/cancel", s.cancel)
	httpx.Route(m, "POST /v1/subscriptions/{id}/bill_now", s.billNow)
	httpx.Route(m, "POST /v1/subscriptions/{id}/mandate_change", s.changeMandate)
	httpx.Route(m, "POST /v1/subscriptions/{id}/mandate_change/cancel", s.cancelMandateChange)
	httpx.Route(m, "POST /v1/subscriptions/{id}/refund_credit", s.refundCredit)
	httpx.Route(m, "GET /v1/subscriptions/{id}/charges", s.listCharges)
	httpx.Route(m, "POST /v1/subscriptions/{id}/charges/{charge_id}/retry", s.retryCharge)
	httpx.Route(m, "POST /v1/subscriptions/{id}/charges/{charge_id}/void", s.voidCharge)
}

func allow(r *http.Request, scope string) error {
	if err := httpx.Require(r, scope); err != nil {
		return err
	}
	if p := httpx.Principal(r); p.Kind == auth.KindCheckout || p.KeyKind == "publishable" {
		return apierr.New("permission_denied", "this credential cannot access the merchant API")
	}
	return nil
}

// allowSplit: a split plan sends money on, so setting or ending one also needs what making transfers does.
func allowSplit(r *http.Request) error { return allow(r, auth.ScopePaymentsWrite) }

func writeAudit(ctx context.Context, tx db.Tx, r *http.Request, action, typ, id string, details map[string]any) error {
	p, sc := httpx.Principal(r), httpx.Scope(r)
	e := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(),
		Action: action, ObjectType: typ, ObjectID: id, Details: details, RequestID: httpx.RequestID(ctx)}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		e.IP = ip.String()
	}
	_, err := audit.Write(ctx, tx, e)
	return err
}

func missing(err error, object, id string) error {
	if errors.Is(err, db.ErrNotFound) {
		return apierr.Missing(object, id)
	}
	return err
}

// page adds the cursor and limit of a newest-first list to a query on table (alias t).
func page(ctx context.Context, tx db.Tx, sc db.Scope, table, alias, q string, args []any, pg httpx.Page) (string, []any, error) {
	if pg.StartingAfter != "" {
		var at time.Time
		err := tx.QueryRow(ctx, `SELECT created_at FROM `+table+` WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, apierr.Invalid("starting_after", "unknown cursor")
		}
		if err != nil {
			return "", nil, err
		}
		args = append(args, at, pg.StartingAfter)
		q += fmt.Sprintf(` AND (%[1]s.created_at, %[1]s.id) < ($%[2]d, $%[3]d)`, alias, len(args)-1, len(args))
	}
	return q + fmt.Sprintf(` ORDER BY %[1]s.created_at DESC, %[1]s.id DESC LIMIT %[2]d`, alias, pg.Limit+1), args, nil
}

func writeList[T any](w http.ResponseWriter, list []T, limit int, id func(T) string) {
	more, next := len(list) > limit, ""
	if more {
		list = list[:limit]
	}
	if len(list) == 0 {
		list = []T{}
	} else {
		next = id(list[len(list)-1])
	}
	httpx.List(w, list, more, next)
}

// ---------------- Plans ----------------

func planText(name, description *string) error {
	if name != nil {
		*name = strings.TrimSpace(*name)
		if n := utf8.RuneCountInString(*name); n == 0 || n > 100 {
			return apierr.Invalid("name", "name must be 1–100 characters")
		}
		if sdk.ContainsPAN(*name) {
			return apierr.Invalid("name", "name must not contain card numbers")
		}
	}
	if description != nil {
		if utf8.RuneCountInString(*description) > 500 {
			return apierr.Invalid("description", "description must be at most 500 characters")
		}
		if sdk.ContainsPAN(*description) {
			return apierr.Invalid("description", "description must not contain card numbers")
		}
	}
	return nil
}

func (s *Service) createPlan(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesWrite); err != nil {
		return err
	}
	var req struct {
		Name        string            `json:"name"`
		Description string            `json:"description"`
		Amount      int64             `json:"amount"`
		Currency    string            `json:"currency"`
		Frequency   string            `json:"frequency"`
		TrialDays   int               `json:"trial_days"`
		Metadata    map[string]string `json:"metadata"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	if err := planText(&req.Name, &req.Description); err != nil {
		return err
	}
	if err := sdk.ValidateAmount(req.Amount); err != nil || req.Amount <= 0 {
		return apierr.Param("amount_invalid", "amount", "amount must be a positive integer in minor units")
	}
	req.Currency = strings.ToUpper(req.Currency)
	if !sdk.ValidCurrency(req.Currency) {
		return apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
	}
	if req.Frequency != "daily" && req.Frequency != "weekly" && months[req.Frequency] == 0 {
		return apierr.Invalid("frequency", "frequency must be daily, weekly, monthly, quarterly, half_yearly or yearly")
	}
	if req.TrialDays < 0 || req.TrialDays > maxTrialDays {
		return apierr.Invalid("trial_days", "trial_days must be between 0 and %d", maxTrialDays)
	}
	if err := customers.ValidateMetadata(req.Metadata); err != nil {
		return err
	}
	if req.Metadata == nil {
		req.Metadata = map[string]string{}
	}
	var p *Plan
	err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		if p, err = scanPlan(tx.QueryRow(ctx, `INSERT INTO plans (id, tenant_id, environment, name, description, amount, currency, frequency, trial_days, metadata)
			VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,$7,$8,$9,$10) RETURNING `+planCols, ids.New(ids.Plan), sc.TenantID, sc.Environment, req.Name,
			req.Description, req.Amount, req.Currency, req.Frequency, req.TrialDays, mustJSON(req.Metadata))); err != nil {
			return err
		}
		return writeAudit(ctx, tx, r, "plan.created", "plan", p.ID, map[string]any{"amount": p.Amount, "currency": p.Currency, "frequency": p.Frequency})
	})
	if err != nil {
		return err
	}
	httpx.Created(w, p)
	return nil
}

func readPlan(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*Plan, error) {
	return scanPlan(tx.QueryRow(ctx, `SELECT `+planCols+` FROM plans WHERE id=$1 AND tenant_id=$2 AND environment=$3`, id, sc.TenantID, sc.Environment))
}

func (s *Service) getPlan(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Plan)
	if err != nil {
		return err
	}
	var p *Plan
	err = s.DB.TenantRead(r.Context(), httpx.Scope(r), func(tx db.Tx) error {
		var err error
		p, err = readPlan(r.Context(), tx, httpx.Scope(r), id)
		return err
	})
	if err != nil {
		return missing(err, "plan", id)
	}
	httpx.OK(w, p)
	return nil
}

func (s *Service) listPlans(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	active, err := httpx.Bool(r, "active")
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var out []*Plan
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		q, args := `SELECT `+planCols+` FROM plans t WHERE t.tenant_id=$1 AND t.environment=$2`, []any{sc.TenantID, sc.Environment}
		if active != nil {
			args = append(args, *active)
			q += ` AND t.active=$3`
		}
		q, args, err := page(ctx, tx, sc, "plans", "t", q, args, pg)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, err := scanPlan(rows)
			if err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	writeList(w, out, pg.Limit, func(p *Plan) string { return p.ID })
	return nil
}

// updatePlan changes the texts of a plan or stops new subscriptions to it. Its price never
// changes: customers approved it.
func (s *Service) updatePlan(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Plan)
	if err != nil {
		return err
	}
	var req struct {
		Name        *string           `json:"name"`
		Description *string           `json:"description"`
		Active      *bool             `json:"active"`
		Metadata    map[string]string `json:"metadata"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if err := planText(req.Name, req.Description); err != nil {
		return err
	}
	if err := customers.ValidateMetadata(req.Metadata); err != nil {
		return err
	}
	var meta []byte
	if req.Metadata != nil {
		meta = mustJSON(req.Metadata)
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var p *Plan
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		if p, err = scanPlan(tx.QueryRow(ctx, `UPDATE plans SET name=coalesce($4,name), description=NULLIF(coalesce($5,description),''),
			active=coalesce($6,active), metadata=coalesce($7::jsonb,metadata) WHERE id=$1 AND tenant_id=$2 AND environment=$3 RETURNING `+planCols,
			id, sc.TenantID, sc.Environment, req.Name, req.Description, req.Active, meta)); err != nil {
			return err
		}
		return writeAudit(ctx, tx, r, "plan.updated", "plan", id, map[string]any{"active": p.Active})
	})
	if err != nil {
		return missing(err, "plan", id)
	}
	httpx.OK(w, p)
	return nil
}

// ---------------- Subscriptions ----------------

type createRequest struct {
	CustomerID     string             `json:"customer_id"`
	PlanID         string             `json:"plan_id"`
	MandateID      string             `json:"mandate_id"`
	Method         *sdk.PaymentMethod `json:"method"`
	MaxAmount      *int64             `json:"max_amount"`
	ConnectionID   string             `json:"connection_id"`
	ReturnURL      string             `json:"return_url"`
	StartAt        *time.Time         `json:"start_at"`
	TotalCycles    *int               `json:"total_cycles"`
	NotifyCustomer bool               `json:"notify_customer"`
	Metadata       map[string]string  `json:"metadata"`
	// Coupon is the id or code of a coupon (coupons.go).
	Coupon string `json:"coupon"`
	// Transfers splits each payment of the subscription once it is captured (a split plan).
	Transfers []payments.PlanItem `json:"transfers"`
}

func (q *createRequest) validate(now time.Time) error {
	switch {
	case !ids.Valid(q.CustomerID, ids.Customer):
		return apierr.Invalid("customer_id", "customer_id must be a cus_ id")
	case !ids.Valid(q.PlanID, ids.Plan):
		return apierr.Invalid("plan_id", "plan_id must be a plan_ id")
	case (q.MandateID == "") == (q.Method == nil):
		return apierr.Invalid("method", "give either method, to ask the customer for a new mandate, or mandate_id")
	case q.MandateID != "" && !ids.Valid(q.MandateID, ids.Mandate):
		return apierr.Invalid("mandate_id", "mandate_id must be an mdt_ id")
	case q.MandateID != "" && (q.MaxAmount != nil || q.ConnectionID != "" || q.ReturnURL != ""):
		return apierr.Invalid("mandate_id", "max_amount, connection_id and return_url are only for a new mandate")
	case q.StartAt != nil && (q.StartAt.Before(now.Add(-day)) || q.StartAt.After(now.Add(maxStartAhead))):
		return apierr.Invalid("start_at", "start_at must be a date from today to two years ahead")
	}
	if err := checkCycles(q.TotalCycles, 0); err != nil {
		return err
	}
	return customers.ValidateMetadata(q.Metadata)
}

func checkCycles(n *int, billed int) error {
	if n != nil && (*n < max(1, billed) || *n > maxTotalCycles) {
		return apierr.Invalid("total_cycles", "total_cycles must be between %d and %d", max(1, billed), maxTotalCycles)
	}
	return nil
}

// checkMandate reports whether a mandate allows the subscription's debits.
func checkMandate(m *payments.Mandate, caps *sdk.MandateCaps, amount int64, currency, frequency string) error {
	switch {
	case m.Currency != currency:
		return apierr.Invalid("plan_id", "the plan's currency is %s, the mandate's is %s", currency, m.Currency)
	case amount > m.MaxAmount || (m.AmountRule == "fixed" && amount != m.MaxAmount):
		return apierr.Param("mandate_amount_exceeds_limit", "plan_id", "the mandate does not allow a debit of %d", amount)
	case !covers(m.Frequency, frequency):
		return apierr.Invalid("plan_id", "a %s mandate does not allow %s debits", m.Frequency, frequency)
	case frequency == "daily" && cycleRule(m.MethodType, m.Frequency):
		return apierr.Invalid("plan_id", "a daily plan needs an as_presented UPI mandate: a %s UPI mandate allows one debit per bank cycle, "+
			"and each debit is taken a day after it is requested", m.Frequency)
	}
	if caps != nil {
		if lim := caps.MaxAmountNoAuth[currency]; lim > 0 && amount > lim {
			return apierr.Param("mandate_amount_exceeds_limit", "plan_id",
				"the plan's amount exceeds the connection's limit of %d for debits without customer authentication", lim)
		}
	}
	return nil
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesWrite); err != nil {
		return err
	}
	var req createRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	now := s.now()
	if err := req.validate(now); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	t, err := s.Engine.Tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	var plan *Plan
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		plan, err = readPlan(ctx, tx, sc, req.PlanID)
		return err
	}); err != nil {
		return missing(err, "plan", req.PlanID)
	}
	if !plan.Active {
		return apierr.Invalid("plan_id", "plan %s takes no new subscriptions", plan.ID)
	}
	if len(req.Transfers) > 0 {
		if err := allowSplit(r); err != nil {
			return err
		}
		if err := s.createPlanCheck(ctx, sc, &req, plan.Currency); err != nil {
			return err
		}
	}
	id := ids.New(ids.Subscription)
	insert := func(ctx context.Context, tx db.Tx, m *payments.Mandate, caps *sdk.MandateCaps) error {
		if err := checkMandate(m, caps, plan.Amount, plan.Currency, plan.Frequency); err != nil {
			return err
		}
		var waited bool // another subscription is moving to it (the mandate is locked)
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM subscriptions WHERE tenant_id=$1 AND environment=$2 AND pending_mandate_id=$3
			AND status NOT IN ('cancelled','completed'))`, sc.TenantID, sc.Environment, m.ID).Scan(&waited); err != nil {
			return err
		}
		if waited {
			return apierr.Invalid("mandate_id", "mandate %s already has a subscription; every subscription needs its own mandate", m.ID)
		}
		meta := req.Metadata
		if meta == nil {
			meta = map[string]string{}
		}
		zone := t.Timezone
		if cycleRule(m.MethodType, m.Frequency) {
			zone = "Asia/Kolkata" // the bank counts its cycles there
		}
		_, err := tx.Exec(ctx, `INSERT INTO subscriptions (id, tenant_id, environment, customer_id, plan_id, mandate_id, owns_mandate, bank_cycles, status,
			amount, currency, frequency, timezone, start_at, trial_days, total_cycles, notify_customer, next_run_at, metadata, created_at, transfer_plan)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'incomplete',$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)`,
			id, sc.TenantID, sc.Environment, req.CustomerID, plan.ID, m.ID, req.MandateID == "", cycleRule(m.MethodType, m.Frequency),
			plan.Amount, plan.Currency, plan.Frequency, zone, req.StartAt, plan.TrialDays, req.TotalCycles, req.NotifyCustomer,
			now.Add(approvalWindow), mustJSON(meta), now, planJSON(req.Transfers))
		if err == nil {
			err = idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), id)
		}
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.ConstraintName == "subscriptions_one_per_mandate" {
			return apierr.Invalid("mandate_id", "mandate %s already has a subscription; every subscription needs its own mandate", m.ID)
		}
		if err != nil {
			return err
		}
		x, err := lockSub(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		if req.Coupon != "" {
			if err := s.redeem(ctx, tx, x, m, req.Coupon); err != nil {
				return err
			}
		}
		if err := s.emit(ctx, tx, x, "subscription.created"); err != nil {
			return err
		}
		d := map[string]any{"customer_id": x.CustomerID, "plan_id": x.PlanID, "amount": x.Amount, "currency": x.Currency, "mandate_id": m.ID}
		if len(req.Transfers) > 0 {
			d["transfers"] = req.Transfers
		}
		if err := writeAudit(ctx, tx, r, "subscription.created", "subscription", id, d); err != nil {
			return err
		}
		if m.Status == sdk.MandateActive {
			return s.activate(ctx, tx, x, m)
		}
		return nil
	}
	if req.MandateID != "" {
		err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
			m, caps, err := s.Engine.LockMandate(ctx, tx, sc, req.MandateID)
			switch {
			case err != nil:
				return err
			case m.CustomerID != req.CustomerID:
				return apierr.Invalid("mandate_id", "mandate %s belongs to another customer", m.ID)
			case m.RevokeRequestedAt != nil || !slices.Contains([]sdk.MandateState{sdk.MandateCreated, sdk.MandateRequiresCustomerAction,
				sdk.MandatePendingConfirmation, sdk.MandateActive}, m.Status):
				return apierr.New("mandate_not_active", "mandate %s is %s", m.ID, m.Status)
			}
			return insert(ctx, tx, m, caps)
		})
	} else {
		limit := plan.Amount
		if req.MaxAmount != nil {
			if *req.MaxAmount < plan.Amount {
				return apierr.Invalid("max_amount", "max_amount must be at least the plan's amount of %d", plan.Amount)
			}
			limit = *req.MaxAmount
		}
		approveBy := now.Add(approvalWindow)
		_, err = s.Engine.CreateMandate(ctx, sc, payments.CreateMandateParams{CustomerID: req.CustomerID, ConnectionID: req.ConnectionID, Method: *req.Method,
			AmountRule: "max", MaxAmount: limit, Currency: plan.Currency, Frequency: dailyMandate(plan.Frequency, req.Method.Type), ReturnURL: req.ReturnURL,
			ApproveBy: &approveBy, Metadata: map[string]string{"subscription_id": id}, OnCreate: insert})
	}
	if err != nil {
		return err
	}
	return s.respond(w, r, http.StatusCreated, id)
}

// respond writes the subscription's current state.
func (s *Service) respond(w http.ResponseWriter, r *http.Request, status int, id string) error {
	o, err := s.Get(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	if httpx.Require(r, auth.ScopeMandatesWrite) == nil { // whoever has the link can cancel
		o.ManageURL = s.manageURL(id)
	}
	httpx.JSON(w, status, o)
	return nil
}

// Get returns a subscription.
func (s *Service) Get(ctx context.Context, sc db.Scope, id string) (*Object, error) {
	var x *sub
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		x, err = readSub(ctx, tx, sc, id)
		return err
	})
	if err != nil {
		return nil, missing(err, "subscription", id)
	}
	url := ""
	if x.Status == StatusIncomplete {
		m, err := s.Engine.GetMandate(ctx, sc, x.MandateID)
		if err != nil {
			return nil, err
		}
		url = m.CheckoutURL
	}
	o := x.object(url)
	if o.PendingMandate != nil {
		m, err := s.Engine.GetMandate(ctx, sc, o.PendingMandate.ID)
		if err != nil {
			return nil, err
		}
		o.PendingMandate.CheckoutURL = m.CheckoutURL
	}
	return &o, nil
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Subscription)
	if err != nil {
		return err
	}
	return s.respond(w, r, http.StatusOK, id)
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var out []Object
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		q, args := `SELECT `+subCols+subFrom+`WHERE s.tenant_id=$1 AND s.environment=$2`, []any{sc.TenantID, sc.Environment}
		for _, f := range []string{"customer_id", "plan_id", "mandate_id"} {
			if v := r.URL.Query().Get(f); v != "" {
				args = append(args, v)
				q += fmt.Sprintf(` AND s.%s=$%d`, f, len(args))
			}
		}
		if v := r.URL.Query().Get("status"); v != "" {
			args = append(args, strings.Split(v, ","))
			q += fmt.Sprintf(` AND s.status = ANY($%d)`, len(args))
		}
		q, args, err := page(ctx, tx, sc, "subscriptions", "s", q, args, pg)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			x, err := scanSub(rows)
			if err != nil {
				return err
			}
			out = append(out, x.object(""))
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	writeList(w, out, pg.Limit, func(o Object) string { return o.ID })
	return nil
}

// createPlanCheck checks the split plan of a new subscription. Its debits are captured where the mandate is, so
// a new mandate is set up at the recipients' connection.
func (s *Service) createPlanCheck(ctx context.Context, sc db.Scope, req *createRequest, currency string) error {
	c := payments.PlanCheck{Currency: currency, PercentOnly: true, Mandate: true}
	if req.MandateID != "" {
		m, err := s.Engine.GetMandate(ctx, sc, req.MandateID)
		if err != nil {
			return err
		}
		return s.Engine.CheckMandatePlan(ctx, sc, req.Transfers, m.ConnectionID, c)
	}
	if s.Engine.Plans == nil {
		return apierr.Invalid("transfers", "this server does not make transfers")
	}
	connID, err := s.Engine.Plans.CheckPlan(ctx, sc, req.Transfers, c)
	if err != nil {
		return err
	}
	if req.ConnectionID != "" && req.ConnectionID != connID {
		return apierr.Invalid("connection_id", "a split subscription is debited at its recipients' connection (%s)", connID)
	}
	req.ConnectionID = connID
	return nil
}

// updatePlanCheck checks a new split plan of subscription id, before its rows are locked: neither its mandate
// nor its currency ever changes.
func (s *Service) updatePlanCheck(ctx context.Context, sc db.Scope, id string, items []payments.PlanItem) error {
	var x *sub
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		x, err = readSub(ctx, tx, sc, id)
		return err
	}); err != nil {
		return missing(err, "subscription", id)
	}
	m, err := s.Engine.GetMandate(ctx, sc, x.MandateID)
	if err != nil {
		return err
	}
	return s.Engine.CheckMandatePlan(ctx, sc, items, m.ConnectionID, payments.PlanCheck{Currency: strings.TrimSpace(x.Currency), PercentOnly: true})
}

// change runs a change of one subscription and responds with the result.
func (s *Service) change(w http.ResponseWriter, r *http.Request, body any, action string,
	fn func(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate) error) error {
	return s.changeChecked(w, r, body, action, nil, nil, fn)
}

// changeChecked is change with a check of the request before the subscription is locked, and more details
// for the audit log.
func (s *Service) changeChecked(w http.ResponseWriter, r *http.Request, body any, action string,
	check func(ctx context.Context, sc db.Scope, id string) error, details func(d map[string]any), fn func(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate) error) error {
	if err := allow(r, auth.ScopeMandatesWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Subscription)
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, body); err != nil {
		return err
	}
	ctx := r.Context()
	if check != nil {
		if err := check(ctx, httpx.Scope(r), id); err != nil {
			return err
		}
	}
	if err := s.locked(ctx, httpx.Scope(r), id, func(tx db.Tx, x *sub, m *payments.Mandate) error {
		if err := fn(ctx, tx, x, m); err != nil {
			return err
		}
		d := map[string]any{"status": x.Status, "plan_id": x.PlanID}
		if details != nil {
			details(d)
		}
		return writeAudit(ctx, tx, r, "subscription."+action, "subscription", id, d)
	}); err != nil {
		return missing(err, "subscription", id)
	}
	return s.respond(w, r, http.StatusOK, id)
}

// planChange checks a change of x to plan planID and returns the plan and, with proration, the lines it
// adds to the next payment. The mandate is locked.
func (s *Service) planChange(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate, planID, proration string) (*Plan, []Line, error) {
	if proration != "" && proration != ProrateNone && proration != ProrateNext {
		return nil, nil, apierr.Invalid("proration", "proration must be none or next_payment")
	}
	if x.ended() {
		return nil, nil, apierr.Transition("subscription %s is %s", x.ID, x.Status)
	}
	p, err := readPlan(ctx, tx, x.scope(), planID)
	if err != nil {
		return nil, nil, missing(err, "plan", planID)
	}
	if !p.Active {
		return nil, nil, apierr.Invalid("plan_id", "plan %s takes no new subscriptions", p.ID)
	}
	if p.Frequency != x.Frequency {
		// A new schedule starts at the next billing date: the running period stays as it was paid.
		switch {
		case proration == ProrateNext:
			return nil, nil, apierr.Invalid("proration", "a change from %s to %s starts a new schedule at the next billing date and cannot be prorated", x.Frequency, p.Frequency)
		case !x.billing() || x.CancelAtPeriodEnd || x.NextBillingAt == nil || x.AnchorAt == nil:
			return nil, nil, apierr.Transition("subscription %s has no next period to start the %s schedule from", x.ID, p.Frequency)
		}
	}
	if proration == ProrateNext && x.PeriodFrequency != "" && x.PeriodFrequency != x.Frequency {
		// The running period was billed at the frequency before a change: pricing its rest at the new
		// frequency's prices would credit or charge the wrong amount.
		return nil, nil, apierr.Invalid("proration", "the running period was billed %s, before the change to %s; a change can be prorated from the next period on",
			x.PeriodFrequency, x.Frequency)
	}
	_, caps, err := s.Engine.LockMandate(ctx, tx, x.scope(), m.ID)
	if err != nil {
		return nil, nil, err
	}
	var lines []Line
	if proration == ProrateNext {
		if m.AmountRule == "fixed" {
			return nil, nil, apierr.Invalid("proration", "the mandate debits a fixed amount: a change cannot be prorated")
		}
		if !x.billing() || x.CancelAtPeriodEnd || x.NextBillingAt == nil {
			return nil, nil, apierr.Transition("subscription %s has no next payment to add the difference to", x.ID)
		}
		// Only time that was paid for can be credited, and only a period that is delivered charged.
		var status string
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(status),'') FROM subscription_charges WHERE subscription_id=$1 AND tenant_id=$2 AND cycle=$3`,
			x.ID, x.TenantID, x.Cycles).Scan(&status); err != nil {
			return nil, nil, err
		}
		if x.Cycles > 0 && status != ChargePaid {
			return nil, nil, apierr.Transition("the running period of subscription %s is not paid yet: change the plan without proration", x.ID)
		}
		lines = x.proration(p.Name, p.Amount, s.now())
	}
	// The next payment, whose debit the mandate must allow.
	if err := checkMandate(m, caps, max(p.Amount, p.Amount+x.PendingAmount+sum(lines)), p.Currency, p.Frequency); err != nil {
		return nil, nil, err
	}
	return p, lines, nil
}

// update changes the plan from the next period on, the number of periods or the metadata.
func (s *Service) update(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		PlanID *string `json:"plan_id"`
		// Proration: none (default; the new price applies from the next payment) or next_payment.
		Proration   string            `json:"proration"`
		TotalCycles *int              `json:"total_cycles"`
		Metadata    map[string]string `json:"metadata"`
		// Only false: POST .../cancel plans a cancellation.
		CancelAtPeriodEnd *bool `json:"cancel_at_period_end"`
		// Coupon gives a coupon (its id or code); null takes the current one away.
		Coupon json.RawMessage `json:"coupon"`
		// Transfers replaces the split plan; null ends it. Payments already started keep theirs.
		Transfers json.RawMessage `json:"transfers"`
	}
	var split []payments.PlanItem
	check := func(ctx context.Context, sc db.Scope, id string) error {
		if len(req.Transfers) == 0 {
			return nil
		}
		if err := allowSplit(r); err != nil {
			return err
		}
		if strings.TrimSpace(string(req.Transfers)) == "null" {
			return nil
		}
		if err := httpx.DecodeField(req.Transfers, "transfers", &split); err != nil {
			return err
		}
		return s.updatePlanCheck(ctx, sc, id, split)
	}
	details := func(d map[string]any) {
		if len(req.Transfers) > 0 {
			d["transfers"] = split // null: the plan was ended
		}
	}
	return s.changeChecked(w, r, &req, "updated", check, details, func(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate) error {
		if x.ended() {
			return apierr.Transition("subscription %s is %s", x.ID, x.Status)
		}
		if x.closing() && (req.PlanID != nil || req.CancelAtPeriodEnd != nil || len(req.Coupon) > 0 || req.TotalCycles != nil) {
			return apierr.Transition("subscription %s has ended its last period and only waits for its last payment", x.ID)
		}
		// The coupon first, so that the e-mails below quote the next payment with it.
		switch strings.TrimSpace(string(req.Coupon)) {
		case "":
		case "null":
			x.CouponID, x.CouponLeft, x.coupon = "", nil, nil
		default:
			var code string
			if err := json.Unmarshal(req.Coupon, &code); err != nil || code == "" {
				return apierr.Invalid("coupon", "coupon must be a coupon id or code, or null")
			}
			if err := s.redeem(ctx, tx, x, m, code); err != nil {
				return err
			}
		}
		if c := req.CancelAtPeriodEnd; c != nil {
			if *c {
				return apierr.Invalid("cancel_at_period_end", "use POST /v1/subscriptions/{id}/cancel with at_period_end to plan a cancellation")
			}
			if x.CancelAtPeriodEnd {
				told := x.CancelReason == reasonCustomer
				x.CancelAtPeriodEnd, x.CancelReason = false, ""
				if told { // they expect no more payments
					next, err := x.nextPayment(ctx, tx)
					if err != nil {
						return err
					}
					if err := s.mail(ctx, tx, x, notify.Subscription{Amount: x.Amount, Next: next, Continues: x.NextBillingAt, ManageURL: s.manageURL(x.ID)}); err != nil {
						return err
					}
				}
			}
		}
		if req.Proration == ProrateNext && req.PlanID == nil {
			return apierr.Invalid("proration", "proration applies to a change of plan_id")
		}
		if req.PlanID != nil && *req.PlanID != x.PlanID {
			p, lines, err := s.planChange(ctx, tx, x, m, *req.PlanID, req.Proration)
			if err != nil {
				return err
			}
			if x.PeriodAmount == nil { // billed before 0036, or by a version that did not keep it
				paid, name := x.Amount, x.PlanName
				x.PeriodAmount, x.PeriodPlan = &paid, name
			}
			newFrequency := p.Frequency != x.Frequency
			changed := x.Amount != p.Amount || len(lines) > 0 || newFrequency
			x.PlanID, x.PlanName, x.Amount = p.ID, p.Name, p.Amount
			if newFrequency {
				x.reschedule(p.Frequency)
			}
			x.PendingAmount += sum(lines)
			x.PendingLines = append(x.PendingLines, lines...)
			if len(lines) > 0 { // the rest of the period is now paid at the new price
				x.PeriodAmount, x.PeriodPlan = &p.Amount, p.Name
			}
			if changed && x.billing() && x.NextBillingAt != nil {
				next, err := x.nextPayment(ctx, tx)
				if err != nil {
					return err
				}
				if err := s.mail(ctx, tx, x, notify.Subscription{Amount: p.Amount, Next: next, NewPrice: x.NextBillingAt, NewFrequency: newFrequency,
					ManageURL: s.manageURL(x.ID)}); err != nil {
					return err
				}
			}
		}
		if req.TotalCycles != nil {
			if err := checkCycles(req.TotalCycles, x.Cycles); err != nil {
				return err
			}
			if *req.TotalCycles <= x.Cycles && x.PendingAmount != 0 {
				return apierr.Invalid("total_cycles", "%d is still to be settled with a next payment", x.PendingAmount)
			}
			x.TotalCycles = req.TotalCycles
			x.schedule()
		}
		if req.Metadata != nil {
			if err := customers.ValidateMetadata(req.Metadata); err != nil {
				return err
			}
			x.Metadata = req.Metadata
		}
		if len(req.Transfers) > 0 {
			x.TransferPlan = split
		}
		if err := s.emit(ctx, tx, x, "subscription.updated"); err != nil {
			return err
		}
		return s.settle(ctx, tx, x) // the last cycle may be the one already paid
	})
}

func (s *Service) pause(w http.ResponseWriter, r *http.Request) error {
	return s.change(w, r, &struct{}{}, "paused", func(ctx context.Context, tx db.Tx, x *sub, _ *payments.Mandate) error {
		if !x.billing() || x.closing() {
			return apierr.Transition("subscription %s is %s; only active and past_due subscriptions with a next period can be paused", x.ID, x.Status)
		}
		x.PauseReason = "merchant"
		return s.setStatus(ctx, tx, x, StatusPaused)
	})
}

func (s *Service) unpause(w http.ResponseWriter, r *http.Request) error {
	return s.change(w, r, &struct{}{}, "resumed", func(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate) error {
		if x.Status != StatusPaused {
			return apierr.Transition("subscription %s is %s; only paused subscriptions can be resumed", x.ID, x.Status)
		}
		if m.Status != sdk.MandateActive {
			return apierr.New("mandate_not_active", "mandate %s is %s; the subscription resumes when the mandate is active again", m.ID, m.Status)
		}
		return s.resume(ctx, tx, x)
	})
}

func (s *Service) cancel(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		AtPeriodEnd bool   `json:"at_period_end"`
		Reason      string `json:"reason"`
	}
	return s.change(w, r, &req, "cancelled", func(ctx context.Context, tx db.Tx, x *sub, _ *payments.Mandate) error {
		if utf8.RuneCountInString(req.Reason) > 255 || sdk.ContainsPAN(req.Reason) {
			return apierr.Invalid("reason", "reason must be at most 255 characters, without card numbers")
		}
		if req.Reason == "" {
			req.Reason = "requested_by_merchant"
		}
		switch {
		case x.Status == StatusCancelled:
			return nil
		case x.Status == StatusCompleted:
			return apierr.Transition("subscription %s is completed", x.ID)
		case !req.AtPeriodEnd:
			return s.end(ctx, tx, x, StatusCancelled, req.Reason)
		case !x.billing() || x.NextBillingAt == nil:
			return apierr.Transition("subscription %s is %s and has no next billing date; cancel it without at_period_end", x.ID, x.Status)
		}
		x.CancelAtPeriodEnd, x.CancelReason = true, req.Reason
		return s.emit(ctx, tx, x, "subscription.updated")
	})
}

// billNow bills the next retry or period at once, to try renewals in test mode.
func (s *Service) billNow(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesWrite); err != nil {
		return err
	}
	sc := httpx.Scope(r)
	if sc.Environment != "test" {
		return apierr.New("invalid_request", "bill_now is for test mode; live subscriptions are billed on their dates")
	}
	id, err := httpx.IDParam(r, "id", ids.Subscription)
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	ctx := r.Context()
	err = s.locked(ctx, sc, id, func(tx db.Tx, x *sub, m *payments.Mandate) error {
		if !x.billing() || !debitable(m, s.now()) {
			return apierr.Transition("subscription %s is %s and its mandate %s; nothing can be billed", id, x.Status, m.Status)
		}
		return writeAudit(ctx, tx, r, "subscription.bill_now", "subscription", id, nil)
	})
	if err == nil {
		err = s.bill(context.WithoutCancel(ctx), sc, id, true)
	}
	if err != nil {
		return missing(err, "subscription", id)
	}
	return s.respond(w, r, http.StatusOK, id)
}

// ---------------- Charges ----------------

func (s *Service) listCharges(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeMandatesRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Subscription)
	if err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var out []*Charge
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		x, err := readSub(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		q, args, err := page(ctx, tx, sc, "subscription_charges", "t", `SELECT `+chargeCols+` FROM subscription_charges t
			WHERE t.tenant_id=$1 AND t.environment=$2 AND t.subscription_id=$3`, []any{sc.TenantID, sc.Environment, id}, pg)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			c, err := scanCharge(rows)
			if err != nil {
				return err
			}
			out = append(out, s.show(x, c))
		}
		return rows.Err()
	})
	if err != nil {
		return missing(err, "subscription", id)
	}
	writeList(w, out, pg.Limit, func(c *Charge) string { return c.ID })
	return nil
}

// changeCharge runs a change of one charge and responds with the result. send, when fn returns
// it, is sent after the transaction.
func (s *Service) changeCharge(w http.ResponseWriter, r *http.Request, action string,
	fn func(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate, c *Charge) (*debit, error)) error {
	if err := allow(r, auth.ScopeMandatesWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Subscription)
	if err != nil {
		return err
	}
	chargeID, err := httpx.IDParam(r, "charge_id", ids.SubscriptionCharge)
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var send *debit
	if err := s.closeCustomerPages(ctx, sc, id, chargeID, time.Time{}); err != nil {
		return err
	}
	err = s.locked(ctx, sc, id, func(tx db.Tx, x *sub, m *payments.Mandate) error {
		c, err := readCharge(ctx, tx, sc, chargeID)
		if err == nil && c.SubscriptionID != id {
			err = db.ErrNotFound
		}
		if err != nil {
			return missing(err, "subscription_charge", chargeID)
		}
		if c.Status != ChargeUnpaid && c.Status != ChargeRetrying {
			return apierr.Transition("charge %s is %s", c.ID, c.Status)
		}
		if paying, uncertain, err := customerPayment(ctx, tx, sc, c.ID); err != nil {
			return err
		} else if paying != "" && (!uncertain && c.FailureCode != codeUncertain || action == "retried") {
			return errCustomerPaying(c.ID, paying, uncertain)
		}
		if send, err = fn(ctx, tx, x, m, c); err != nil {
			return err
		}
		if err := s.settle(ctx, tx, x); err != nil {
			return err
		}
		return writeAudit(ctx, tx, r, "subscription_charge."+action, "subscription_charge", c.ID, map[string]any{"subscription_id": id, "amount": c.Amount})
	})
	if err != nil {
		return missing(err, "subscription", id)
	}
	if send != nil {
		if err := s.send(context.WithoutCancel(ctx), sc, *send); err != nil { // a client that hangs up does not stop it halfway
			return err
		}
	}
	var c *Charge
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		x, err := readSub(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		if c, err = readCharge(ctx, tx, sc, chargeID); err == nil {
			s.show(x, c)
		}
		return err
	}); err != nil {
		return err
	}
	httpx.OK(w, c)
	return nil
}

// retryCharge debits the customer again now.
func (s *Service) retryCharge(w http.ResponseWriter, r *http.Request) error {
	return s.changeCharge(w, r, "retried", func(ctx context.Context, tx db.Tx, x *sub, m *payments.Mandate, c *Charge) (*debit, error) {
		var last string
		if err := tx.QueryRow(ctx, `SELECT status FROM subscription_debits WHERE charge_id=$1 AND tenant_id=$2 AND attempt=$3`,
			c.ID, x.TenantID, c.Attempts).Scan(&last); err != nil {
			return nil, err
		}
		switch {
		case x.ended() || x.Status == StatusPaused:
			return nil, apierr.Transition("subscription %s is %s", x.ID, x.Status)
		case !debitable(m, s.now()):
			return nil, apierr.New("mandate_not_active", "mandate %s takes no debits now (%s)", m.ID, m.Status)
		case last == "uncertain" || c.FailureCode == codeUncertain:
			return nil, apierr.Transition("the result of payment %s is not known, so a new debit could charge the customer twice; "+
				"check it at the provider, and void this charge if you settle it another way", c.PaymentID)
		case c.Attempts >= maxDebits:
			return nil, apierr.Transition("charge %s was tried %d times", c.ID, c.Attempts)
		}
		if err := s.newDebit(ctx, tx, x, c); err != nil {
			return nil, err
		}
		d := x.debit(c, false)
		return &d, nil
	})
}

// voidCharge gives up the money of a charge, or records that it was paid another way.
func (s *Service) voidCharge(w http.ResponseWriter, r *http.Request) error {
	return s.changeCharge(w, r, "voided", func(ctx context.Context, tx db.Tx, x *sub, _ *payments.Mandate, c *Charge) (*debit, error) {
		c.Status, c.nextAttempt = ChargeVoid, nil
		return nil, saveCharge(ctx, tx, x.scope(), c)
	})
}
