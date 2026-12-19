package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
)

// UpdateLinkParams is PATCH /v1/payment_links/{id}. Absent fields are kept; null clears the
// nullable ones. The amount, currency, methods and return_url never change: customers may hold
// the link already.
type UpdateLinkParams struct {
	Description        *string           `json:"description,omitempty"`
	ExpiresAt          json.RawMessage   `json:"expires_at,omitempty"`
	MaxUses            json.RawMessage   `json:"max_uses,omitempty"`
	Metadata           map[string]string `json:"metadata,omitempty"`
	CustomerNotify     json.RawMessage   `json:"customer_notify,omitempty"`
	Reference          json.RawMessage   `json:"reference,omitempty"`
	MinPartialAmount   json.RawMessage   `json:"min_partial_amount,omitempty"`
	ReminderDays       json.RawMessage   `json:"reminder_days,omitempty"`
	RemindBeforeExpiry *bool             `json:"remind_before_expiry,omitempty"`
	MinAmount          json.RawMessage   `json:"min_amount,omitempty"`
	MaxAmount          json.RawMessage   `json:"max_amount,omitempty"`
	Presets            json.RawMessage   `json:"presets,omitempty"`
	Transfers          json.RawMessage   `json:"transfers,omitempty"` // null: payments are not split
}

// nullable decodes a field that may be null: set reports whether it was given at all.
func nullable[T any](raw json.RawMessage, param string) (v *T, set bool, err error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return nil, true, nil
	}
	v = new(T)
	if err := httpx.DecodeField(raw, param, v); err != nil {
		return nil, true, err
	}
	return v, true, nil
}

// UpdateLink changes a payment link that is not completed. A link that expired takes payments again
// when it gets a later expires_at (or none); a deactivated one stays inactive until it is activated.
func (s *Service) UpdateLink(ctx context.Context, sc db.Scope, id string, p UpdateLinkParams, actor *audit.Event) (*LinkObject, error) {
	expires, expSet, err := nullable[time.Time](p.ExpiresAt, "expires_at")
	if err != nil {
		return nil, err
	}
	maxUses, maxSet, err := nullable[int](p.MaxUses, "max_uses")
	if err != nil {
		return nil, err
	}
	notifyIn, notifySet, err := nullable[NotifyInput](p.CustomerNotify, "customer_notify")
	if err != nil {
		return nil, err
	}
	ref, refSet, err := nullable[string](p.Reference, "reference")
	if err != nil {
		return nil, err
	}
	minPart, minSet, err := nullable[int64](p.MinPartialAmount, "min_partial_amount")
	if err != nil {
		return nil, err
	}
	days, daysSet, err := nullable[[]int](p.ReminderDays, "reminder_days")
	if err != nil {
		return nil, err
	}
	minA, minASet, err := nullable[int64](p.MinAmount, "min_amount")
	if err != nil {
		return nil, err
	}
	maxA, maxASet, err := nullable[int64](p.MaxAmount, "max_amount")
	if err != nil {
		return nil, err
	}
	presets, presetsSet, err := nullable[[]int64](p.Presets, "presets")
	if err != nil {
		return nil, err
	}
	plan, planSet, err := nullable[[]payments.PlanItem](p.Transfers, "transfers")
	if err != nil {
		return nil, err
	}
	if plan != nil {
		// What the check depends on never changes: the amount, its type, the currency and accept_partial.
		o, err := s.GetLink(ctx, sc, id)
		if err != nil {
			return nil, err
		}
		if err := s.checkLinkPlan(ctx, sc, *plan, o.Amount, o.Currency, o.AcceptPartial || o.AmountType == AmountCustomerChoice); err != nil {
			return nil, err
		}
	}
	var l *link
	var changed []string
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if l, err = scanLink(tx.QueryRow(ctx, `SELECT `+linkCols+` FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR NO KEY UPDATE`,
			id, sc.TenantID, sc.Environment)); err != nil {
			return err
		}
		now := s.now()
		if st := l.effectiveStatus(now); st == LinkCompleted {
			return apierr.Transition("payment link %s is completed and cannot be changed", l.ID)
		}
		if p.Description != nil {
			if len(*p.Description) > 255 {
				return apierr.Invalid("description", "description must be at most 255 characters")
			}
			if sdk.ContainsPAN(*p.Description) {
				return apierr.Invalid("description", "card numbers must not be sent to PayMesh")
			}
			l.Description, changed = *p.Description, append(changed, "description")
		}
		if expSet {
			if expires != nil {
				t := expires.UTC()
				if !t.After(now.Add(time.Minute)) {
					return apierr.Invalid("expires_at", "expires_at must be at least one minute in the future")
				}
				if t.After(now.Add(maxLinkLife)) {
					return apierr.Invalid("expires_at", "expires_at must be within one year")
				}
				expires = &t
			}
			l.ExpiresAt, changed = expires, append(changed, "expires_at")
			if l.Status == LinkExpired {
				l.Status = LinkActive
			}
		}
		if maxSet {
			if maxUses != nil && (*maxUses <= l.Uses || *maxUses > maxLinkUses) {
				return apierr.Invalid("max_uses", "max_uses must be more than the %d uses so far, and at most %d", l.Uses, maxLinkUses)
			}
			l.MaxUses, changed = maxUses, append(changed, "max_uses")
		}
		if p.Metadata != nil {
			if len(p.Metadata) >= 50 {
				return apierr.Invalid("metadata", "payment link metadata may have at most 49 keys (payment_link_id is added to payments)")
			}
			if err := customers.ValidateMetadata(p.Metadata); err != nil {
				return err
			}
			l.Metadata, changed = p.Metadata, append(changed, "metadata")
		}
		if refSet {
			l.Reference = ""
			if ref != nil {
				if err := checkReference(*ref); err != nil {
					return err
				}
				l.Reference = *ref
			}
			changed = append(changed, "reference")
		}
		if minSet {
			l.MinPartial, changed = minPart, append(changed, "min_partial_amount")
		}
		if err := checkPartial(l.AcceptPartial, l.MinPartial, l.MaxUses, l.Amount); err != nil {
			return err
		}
		if minASet {
			l.MinAmount, changed = minA, append(changed, "min_amount")
		}
		if maxASet {
			l.MaxAmount, changed = maxA, append(changed, "max_amount")
		}
		if presetsSet {
			l.Presets, changed = nil, append(changed, "presets")
			if presets != nil {
				l.Presets = *presets
			}
		}
		typ := l.AmountType
		if typ == "" {
			typ = AmountFixed
		}
		if l.Presets, err = checkChoice(typ, l.Amount, l.MinAmount, l.MaxAmount, l.Presets, l.AcceptPartial); err != nil {
			return err
		}
		if planSet {
			l.TransferPlan, changed = nil, append(changed, "transfers")
			if plan != nil {
				l.TransferPlan = *plan
			}
		}
		hasEmail := l.NotifyMasked != nil && (l.NotifyMasked.Email != "" || l.NotifyMasked.Phone != "") // somewhere to send reminders
		var masked, enc []byte
		if notifySet {
			if err := validateNotify(notifyIn); err != nil {
				return err
			}
			l.NotifyMasked, hasEmail = nil, false
			if notifyIn != nil && *notifyIn != (NotifyInput{}) {
				l.NotifyMasked, hasEmail = maskNotify(notifyIn), notifyIn.Email != "" || notifyIn.Phone != ""
				masked = mustJSON(l.NotifyMasked)
				if enc, err = s.vault.EncryptField(ctx, tx, sc, "payment_links", l.ID, "customer_notify_enc", mustJSON(notifyIn)); err != nil {
					return err
				}
			}
			changed = append(changed, "customer_notify")
		}
		reminders := make([]int, 0, len(l.ReminderDays))
		for _, d := range l.ReminderDays {
			reminders = append(reminders, int(d))
		}
		if daysSet {
			reminders = nil
			if days != nil {
				reminders = *days
			}
			changed = append(changed, "reminder_days")
		}
		if p.RemindBeforeExpiry != nil {
			l.RemindBeforeExpiry, changed = *p.RemindBeforeExpiry, append(changed, "remind_before_expiry")
		} else if expSet && l.ExpiresAt == nil {
			l.RemindBeforeExpiry = false // nothing to remind before
		}
		if notifySet && !hasEmail { // nobody to remind, unless the request asks for reminders
			if !daysSet {
				reminders = nil
			}
			if p.RemindBeforeExpiry == nil {
				l.RemindBeforeExpiry = false
			}
		}
		var contact *NotifyInput
		if hasEmail {
			contact = &NotifyInput{Email: "set"}
		}
		if reminders, err = checkReminders(reminders, l.RemindBeforeExpiry, l.ExpiresAt, contact); err != nil {
			return err
		}
		l.ReminderDays = l.ReminderDays[:0]
		for _, d := range reminders {
			l.ReminderDays = append(l.ReminderDays, int32(d))
		}
		if len(changed) == 0 {
			return nil
		}
		l.Version++
		if _, err := tx.Exec(ctx, `UPDATE payment_links SET description = NULLIF($4,''), expires_at = $5, max_uses = $6, metadata = $7,
			reference = NULLIF($8,''), min_partial_amount = $9, reminder_days = $10, remind_before_expiry = $11, status = $12, version = $13,
			customer_notify = CASE WHEN $14 THEN $15::jsonb ELSE customer_notify END,
			customer_notify_enc = CASE WHEN $14 THEN $16::bytea ELSE customer_notify_enc END,
			min_amount = $17, max_amount = $18, presets = $19, transfer_plan = $20
			WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			l.ID, sc.TenantID, sc.Environment, l.Description, l.ExpiresAt, l.MaxUses, mustJSON(l.Metadata), l.Reference, l.MinPartial,
			l.ReminderDays, l.RemindBeforeExpiry, l.Status, l.Version, notifySet, masked, enc, l.MinAmount, l.MaxAmount, l.Presets, planJSON(l.TransferPlan)); err != nil {
			if db.IsUniqueViolation(err, "payment_links_reference") {
				return apierr.Param("invalid_request", "reference", "a payment link with reference %q already exists", l.Reference)
			}
			return err
		}
		if err := s.scheduleReminder(ctx, tx, l); err != nil {
			return err
		}
		details := map[string]any{"fields": changed}
		if planSet {
			details["transfers"] = l.TransferPlan
		}
		return writeAudit(ctx, tx, actor, "payment_link.update", l.ID, details)
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("payment_link", id)
	}
	if err != nil {
		return nil, err
	}
	o := s.renderLink(l)
	return &o, nil
}

// ActivateLink lets a deactivated link take payments again, unless it expired or completed meanwhile.
func (s *Service) ActivateLink(ctx context.Context, sc db.Scope, id string, actor *audit.Event) (*LinkObject, error) {
	var l *link
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		if l, err = scanLink(tx.QueryRow(ctx, `SELECT `+linkCols+` FROM payment_links WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR NO KEY UPDATE`,
			id, sc.TenantID, sc.Environment)); err != nil {
			return err
		}
		switch l.Status {
		case LinkActive:
			return nil
		case LinkInactive:
		default:
			return apierr.Transition("payment link %s is %s", l.ID, l.Status)
		}
		l.Status = LinkActive
		if st := l.effectiveStatus(s.now()); st != LinkActive {
			l.Status = LinkInactive
			return apierr.Transition("payment link %s would be %s: change expires_at or max_uses first", l.ID, st)
		}
		l.Version++
		if _, err := tx.Exec(ctx, `UPDATE payment_links SET status = 'active', version = $4 WHERE id = $1 AND tenant_id = $2 AND environment = $3 AND status = 'inactive'`,
			l.ID, sc.TenantID, sc.Environment, l.Version); err != nil {
			return err
		}
		if err := s.scheduleReminder(ctx, tx, l); err != nil {
			return err
		}
		return writeAudit(ctx, tx, actor, "payment_link.activate", l.ID, nil)
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("payment_link", id)
	}
	if err != nil {
		return nil, err
	}
	o := s.renderLink(l)
	return &o, nil
}

// LinkFilter narrows GET /v1/payment_links.
type LinkFilter struct {
	Status         string
	Reference      string
	CreatedFrom    *time.Time
	CreatedTo      *time.Time
	AcceptsPartial *bool
}

func linkFilter(r *http.Request) (LinkFilter, error) {
	var f LinkFilter
	q := r.URL.Query()
	switch f.Status = q.Get("status"); f.Status {
	case "", LinkActive, LinkInactive, LinkExpired, LinkCompleted:
	default:
		return f, apierr.Invalid("status", "status must be active, inactive, expired or completed")
	}
	f.Reference = q.Get("reference")
	var err error
	if f.CreatedFrom, f.CreatedTo, err = httpx.TimeRange(r, "created"); err != nil {
		return f, err
	}
	f.AcceptsPartial, err = httpx.Bool(r, "accept_partial")
	return f, err
}

func (s *Service) handleUpdateLink(w http.ResponseWriter, r *http.Request) error {
	if err := requireAny(r, auth.ScopePaymentsWrite, auth.ScopePaymentLinksWrite); err != nil {
		return err
	}
	id, err := idParam(r, "id", ids.PaymentLink, "payment_link")
	if err != nil {
		return err
	}
	var p UpdateLinkParams
	if err := httpx.Decode(w, r, &p); err != nil {
		return err
	}
	if err := requireSplit(r, len(p.Transfers) > 0); err != nil {
		return err
	}
	o, err := s.UpdateLink(r.Context(), httpx.Scope(r), id, p, actorOf(r))
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

func (s *Service) handleActivateLink(w http.ResponseWriter, r *http.Request) error {
	return s.linkAction(w, r, s.ActivateLink)
}
