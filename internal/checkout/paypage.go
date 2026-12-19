package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Payment pages: a public page (/page/{slug}) with the things a merchant sells or collects money
// for. The customer chooses items, fills in the merchant's fields and continues to a checkout
// session for the total; what they chose and entered is kept as an order (pageorder.go), and the
// page itself is served by pageform.go.

// Payment page states. A page past its expires_at is "expired"; that is not stored.
const (
	PageActive   = "active"
	PageInactive = "inactive"
	PageExpired  = "expired"
)

const (
	maxPageItems    = 20
	maxPageFields   = 10
	maxPageQuantity = 100
	maxFieldOptions = 30
	maxPageStock    = 1_000_000_000
	pageSlugLen     = 12
	maxPageText     = 2000
)

var (
	slugRe     = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{1,62}[a-z0-9])$`)
	fieldKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
)

// Whether a page asks for a contact detail.
const (
	askRequired = "required"
	askOptional = "optional"
	askOff      = "off"
)

// CustomerFields is which contact details a payment page asks for: required, optional or off.
type CustomerFields struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Phone string `json:"phone"`
}

// PageField is one of the merchant's own questions on a payment page.
type PageField struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Type     string   `json:"type"` // text | textarea | number | date | select | checkbox
	Required bool     `json:"required"`
	Options  []string `json:"options,omitempty"` // select
}

var fieldTypes = []string{"text", "textarea", "number", "date", "select", "checkbox"}

// PageItemInput is an item of a create or update request.
type PageItemInput struct {
	ID          string `json:"id,omitempty"` // update: keeps this item
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	AmountType  string `json:"amount_type,omitempty"`
	Amount      int64  `json:"amount"`
	MinAmount   *int64 `json:"min_amount,omitempty"`
	MaxAmount   *int64 `json:"max_amount,omitempty"`
	Required    bool   `json:"required,omitempty"`
	MaxQuantity *int   `json:"max_quantity,omitempty"`
	Stock       *int64 `json:"stock,omitempty"`
	// Transfers splits what is paid for this item, by percent, in place of the page's plan. On an update an
	// item without the field keeps its plan and null ends it, so that a client that does not know the field,
	// or read the page before another change, does not redirect money.
	Transfers json.RawMessage `json:"transfers,omitempty"`
}

// PageItem is an item of a payment page (API).
type PageItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	AmountType  string `json:"amount_type"`
	Amount      int64  `json:"amount"`
	MinAmount   *int64 `json:"min_amount,omitempty"`
	MaxAmount   *int64 `json:"max_amount,omitempty"`
	Required    bool   `json:"required"`
	MaxQuantity int    `json:"max_quantity"`
	Stock       *int64 `json:"stock"` // null: no limit
	Sold        int64  `json:"sold"`
	// Transfers splits what is paid for this item, by percent, in place of the page's plan.
	Transfers []payments.PlanItem `json:"transfers,omitempty"`

	removed  bool
	keepPlan bool // of an update: the request does not say how it is split
}

func (it *PageItem) chosen() bool { return it.AmountType == AmountCustomerChoice }

// payPage is a payment_pages row with its items.
type payPage struct {
	ID, TenantID, Environment    string
	Slug, Status                 string
	Title, Description, Currency string
	Collect                      CustomerFields
	Fields                       []PageField
	ButtonText, SuccessMessage   string
	ThemeColor                   string
	AllowCoupons                 bool
	AllowedMethods               []string
	ReturnURL                    string
	Metadata                     map[string]string
	ExpiresAt                    *time.Time
	TransferPlan                 []payments.PlanItem // split plan passed on to each order's payment
	OrdersPaid, AmountPaid       int64
	CreatedAt, UpdatedAt         time.Time
	Items                        []*PageItem
}

func (p *payPage) scope() db.Scope { return db.Scope{TenantID: p.TenantID, Environment: p.Environment} }

// sessionMetadata is the metadata of the checkout sessions p opens.
func (p *payPage) sessionMetadata() map[string]string {
	meta := map[string]string{}
	for k, v := range p.Metadata {
		meta[k] = v
	}
	meta["payment_page_id"] = p.ID
	return meta
}

func (p *payPage) effectiveStatus(now time.Time) string {
	if p.Status == PageActive && p.ExpiresAt != nil && !now.Before(*p.ExpiresAt) {
		return PageExpired
	}
	return p.Status
}

const pageCols = `id, tenant_id, environment, slug, status, title, coalesce(description,''), currency, collect, fields, coalesce(button_text,''),
	coalesce(success_message,''), coalesce(theme_color,''), allowed_methods, coalesce(return_url,''), metadata, expires_at, orders_paid, amount_paid,
	created_at, updated_at, allow_coupons, transfer_plan`

func scanPage(row pgx.Row) (*payPage, error) {
	var p payPage
	var collect, fields, meta, plan []byte
	if err := row.Scan(&p.ID, &p.TenantID, &p.Environment, &p.Slug, &p.Status, &p.Title, &p.Description, &p.Currency, &collect, &fields,
		&p.ButtonText, &p.SuccessMessage, &p.ThemeColor, &p.AllowedMethods, &p.ReturnURL, &meta, &p.ExpiresAt, &p.OrdersPaid, &p.AmountPaid,
		&p.CreatedAt, &p.UpdatedAt, &p.AllowCoupons, &plan); err != nil {
		return nil, db.NotFound(err)
	}
	p.Currency = strings.TrimSpace(p.Currency)
	for raw, into := range map[*[]byte]any{&collect: &p.Collect, &fields: &p.Fields, &meta: &p.Metadata} {
		if err := json.Unmarshal(*raw, into); err != nil {
			return nil, fmt.Errorf("payment page %s: %w", p.ID, err)
		}
	}
	if err := readPlan(plan, &p.TransferPlan); err != nil {
		return nil, fmt.Errorf("payment page %s: %w", p.ID, err)
	}
	if p.Metadata == nil {
		p.Metadata = map[string]string{}
	}
	return &p, nil
}

const itemCols = `id, name, coalesce(description,''), amount_type, amount, min_amount, max_amount, required, max_quantity, stock, sold, removed, transfer_plan`

func scanItem(row pgx.Row) (*PageItem, error) {
	var it PageItem
	var plan []byte
	if err := row.Scan(&it.ID, &it.Name, &it.Description, &it.AmountType, &it.Amount, &it.MinAmount, &it.MaxAmount, &it.Required,
		&it.MaxQuantity, &it.Stock, &it.Sold, &it.removed, &plan); err != nil {
		return &it, err
	}
	return &it, readPlan(plan, &it.Transfers)
}

// loadItems reads the items a set of pages offers, in page order.
func loadItems(ctx context.Context, tx db.Tx, sc db.Scope, pages ...*payPage) error {
	byID := map[string]*payPage{}
	var list []string
	for _, p := range pages {
		byID[p.ID] = p
		list = append(list, p.ID)
	}
	rows, err := tx.Query(ctx, `SELECT page_id, `+itemCols+` FROM payment_page_items
		WHERE tenant_id = $1 AND environment = $2 AND page_id = ANY($3) AND NOT removed ORDER BY page_id, position`,
		sc.TenantID, sc.Environment, list)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var pageID string
		var it PageItem
		var plan []byte
		if err := rows.Scan(&pageID, &it.ID, &it.Name, &it.Description, &it.AmountType, &it.Amount, &it.MinAmount, &it.MaxAmount,
			&it.Required, &it.MaxQuantity, &it.Stock, &it.Sold, &it.removed, &plan); err != nil {
			return err
		}
		if err := readPlan(plan, &it.Transfers); err != nil {
			return fmt.Errorf("payment page item %s: %w", it.ID, err)
		}
		p := byID[pageID]
		p.Items = append(p.Items, &it)
	}
	return rows.Err()
}

// loadPage reads a page with its items; lock also locks the page row.
func loadPage(ctx context.Context, tx db.Tx, sc db.Scope, id string, lock bool) (*payPage, error) {
	q := `SELECT ` + pageCols + ` FROM payment_pages WHERE id = $1 AND tenant_id = $2 AND environment = $3`
	if lock {
		q += ` FOR NO KEY UPDATE`
	}
	p, err := scanPage(tx.QueryRow(ctx, q, id, sc.TenantID, sc.Environment))
	if err != nil {
		return nil, err
	}
	return p, loadItems(ctx, tx, sc, p)
}

// PageObject is the payment_page representation.
type PageObject struct {
	ID             string            `json:"id"`
	Object         string            `json:"object"`
	URL            string            `json:"url"`
	Slug           string            `json:"slug"`
	Status         string            `json:"status"`
	Title          string            `json:"title"`
	Description    string            `json:"description"`
	Currency       string            `json:"currency"`
	Items          []*PageItem       `json:"items"`
	CustomerFields CustomerFields    `json:"customer_fields"`
	Fields         []PageField       `json:"fields"`
	ButtonText     string            `json:"button_text,omitempty"`
	SuccessMessage string            `json:"success_message,omitempty"`
	ThemeColor     string            `json:"theme_color,omitempty"`
	AllowCoupons   bool              `json:"allow_coupons"`
	AllowedMethods []string          `json:"allowed_methods,omitempty"`
	ReturnURL      string            `json:"return_url,omitempty"`
	Metadata       map[string]string `json:"metadata"`
	ExpiresAt      *stamp.Time       `json:"expires_at"`
	OrdersPaid     int64             `json:"orders_paid"`
	AmountPaid     int64             `json:"amount_paid"`
	QRCode         string            `json:"qr_code,omitempty"` // SVG, with expand[]=qr_code
	Livemode       bool              `json:"livemode"`
	CreatedAt      stamp.Time        `json:"created_at"`
	UpdatedAt      stamp.Time        `json:"updated_at"`
	// Transfers splits the payment of each order once it is captured (a split plan), by percent.
	Transfers []payments.PlanItem `json:"transfers,omitempty"`
}

func (s *Service) renderPayPage(p *payPage) *PageObject {
	o := &PageObject{ID: p.ID, Object: "payment_page", URL: s.baseURL + "/page/" + p.Slug, Slug: p.Slug, Status: p.effectiveStatus(s.now()),
		Title: p.Title, Description: p.Description, Currency: p.Currency, Items: p.Items, CustomerFields: p.Collect, Fields: p.Fields,
		ButtonText: p.ButtonText, SuccessMessage: p.SuccessMessage, ThemeColor: p.ThemeColor, AllowCoupons: p.AllowCoupons, AllowedMethods: p.AllowedMethods,
		ReturnURL: p.ReturnURL, Metadata: p.Metadata, OrdersPaid: p.OrdersPaid, AmountPaid: p.AmountPaid, Livemode: p.Environment == "live",
		CreatedAt: stamp.At(ms(p.CreatedAt)), UpdatedAt: stamp.At(ms(p.UpdatedAt)), Transfers: p.TransferPlan}
	if o.Items == nil {
		o.Items = []*PageItem{}
	}
	if o.Fields == nil {
		o.Fields = []PageField{}
	}
	if p.ExpiresAt != nil {
		t := ms(*p.ExpiresAt)
		o.ExpiresAt = stamp.Ptr(&t)
	}
	return o
}

// CreatePageParams is POST /v1/payment_pages.
type CreatePageParams struct {
	Title          string            `json:"title"`
	Description    string            `json:"description,omitempty"`
	Slug           string            `json:"slug,omitempty"`
	Currency       string            `json:"currency"`
	Items          []PageItemInput   `json:"items"`
	CustomerFields *CustomerFields   `json:"customer_fields,omitempty"`
	Fields         []PageField       `json:"fields,omitempty"`
	ButtonText     string            `json:"button_text,omitempty"`
	SuccessMessage string            `json:"success_message,omitempty"`
	ThemeColor     string            `json:"theme_color,omitempty"`
	AllowCoupons   bool              `json:"allow_coupons,omitempty"`
	AllowedMethods []string          `json:"allowed_methods,omitempty"`
	ReturnURL      string            `json:"return_url,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	ExpiresAt      *time.Time        `json:"expires_at,omitempty"`
	// Transfers splits the payment of each order once it is captured (a split plan), by percent.
	Transfers []payments.PlanItem `json:"transfers,omitempty"`
}

// checkText validates text shown to customers.
func checkText(param, v string, atMost int) error {
	if n := len([]rune(v)); n > atMost {
		return apierr.Invalid(param, "%s must be at most %d characters", param, atMost)
	}
	if sdk.ContainsPAN(v) {
		return apierr.Invalid(param, "card numbers must not be sent to PayMesh")
	}
	return nil
}

func checkCollect(c *CustomerFields) error {
	for param, v := range map[string]*string{"customer_fields.name": &c.Name, "customer_fields.email": &c.Email, "customer_fields.phone": &c.Phone} {
		switch *v {
		case "":
			*v = askOff
		case askRequired, askOptional, askOff:
		default:
			return apierr.Invalid(param, "%s must be required, optional or off", param)
		}
	}
	return nil
}

func checkFields(fields []PageField) error {
	if len(fields) > maxPageFields {
		return apierr.Invalid("fields", "fields may list at most %d fields", maxPageFields)
	}
	seen := map[string]bool{}
	for i := range fields {
		f := &fields[i]
		at := func(name string) string { return fmt.Sprintf("fields[%d].%s", i, name) }
		f.Label = strings.TrimSpace(f.Label)
		if f.Type == "" {
			f.Type = "text"
		}
		switch {
		case !fieldKeyRe.MatchString(f.Key):
			return apierr.Invalid(at("key"), "key must be 1 to 40 lower-case letters, digits and underscores, starting with a letter")
		case seen[f.Key]:
			return apierr.Invalid(at("key"), "the key %q is used twice", f.Key)
		case f.Label == "":
			return apierr.Invalid(at("label"), "label is required")
		case !slices.Contains(fieldTypes, f.Type):
			return apierr.Invalid(at("type"), "type must be one of %s", strings.Join(fieldTypes, ", "))
		}
		seen[f.Key] = true
		if err := checkText(at("label"), f.Label, 80); err != nil {
			return err
		}
		if f.Type != "select" {
			if len(f.Options) > 0 {
				return apierr.Invalid(at("options"), "options are for fields of type select")
			}
			continue
		}
		if len(f.Options) == 0 || len(f.Options) > maxFieldOptions {
			return apierr.Invalid(at("options"), "a select field needs 1 to %d options", maxFieldOptions)
		}
		for j, o := range f.Options {
			if o = strings.TrimSpace(o); o == "" || slices.Contains(f.Options[:j], o) {
				return apierr.Invalid(at("options"), "options must be different, non-empty texts")
			}
			f.Options[j] = o
			if err := checkText(at("options"), o, 80); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkItems validates items and returns them as page items (without ids for new ones).
func checkItems(in []PageItemInput) ([]*PageItem, error) {
	if len(in) == 0 || len(in) > maxPageItems {
		return nil, apierr.Invalid("items", "items must list 1 to %d items", maxPageItems)
	}
	out := make([]*PageItem, 0, len(in))
	for i, x := range in {
		at := func(name string) string { return fmt.Sprintf("items[%d].%s", i, name) }
		it := &PageItem{ID: x.ID, Name: strings.TrimSpace(x.Name), Description: strings.TrimSpace(x.Description), AmountType: x.AmountType,
			Amount: x.Amount, MinAmount: x.MinAmount, MaxAmount: x.MaxAmount, MaxQuantity: 1, Stock: x.Stock,
			Required: x.Required || len(in) == 1} // with one item there is nothing to choose
		if it.Name == "" {
			return nil, apierr.Invalid(at("name"), "name is required")
		}
		if err := checkText(at("name"), it.Name, 100); err != nil {
			return nil, err
		}
		if err := checkText(at("description"), it.Description, 300); err != nil {
			return nil, err
		}
		if it.Amount <= 0 || sdk.ValidateAmount(it.Amount) != nil {
			return nil, apierr.Param("amount_invalid", at("amount"), "amount must be a positive integer in minor units")
		}
		if it.AmountType == "" {
			it.AmountType = AmountFixed
		}
		if _, err := checkChoice(it.AmountType, it.Amount, it.MinAmount, it.MaxAmount, nil, false); err != nil {
			if ae, ok := apierr.As(err); ok && ae.Param != "" {
				ae.Param = at(ae.Param)
			}
			return nil, err
		}
		if x.MaxQuantity != nil {
			if *x.MaxQuantity < 1 || *x.MaxQuantity > maxPageQuantity {
				return nil, apierr.Invalid(at("max_quantity"), "max_quantity must be between 1 and %d", maxPageQuantity)
			}
			it.MaxQuantity = *x.MaxQuantity
		}
		if it.chosen() && it.MaxQuantity > 1 {
			return nil, apierr.Invalid(at("max_quantity"), "an item whose customer chooses the amount has no quantity")
		}
		if it.Stock != nil && (*it.Stock < 0 || *it.Stock > maxPageStock) {
			return nil, apierr.Invalid(at("stock"), "stock must be between 0 and %d", maxPageStock)
		}
		plan, set, err := nullable[[]payments.PlanItem](x.Transfers, at("transfers"))
		if err != nil {
			return nil, err
		}
		if plan != nil {
			if it.Transfers = *plan; len(it.Transfers) == 0 {
				return nil, apierr.Invalid(at("transfers"), "transfers holds 1 to %d transfers; null ends the split", maxPageSplits)
			}
		}
		it.keepPlan = !set
		out = append(out, it)
	}
	return out, nil
}

// checkPage validates and normalises the fields of a page, whether new or changed.
func (s *Service) checkPage(ctx context.Context, sc db.Scope, p *payPage) error {
	t, err := s.tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	p.Title, p.Description = strings.TrimSpace(p.Title), strings.TrimSpace(p.Description)
	if p.Title == "" {
		return apierr.Invalid("title", "title is required")
	}
	for _, f := range []struct {
		param, v string
		atMost   int
	}{{"title", p.Title, 100}, {"description", p.Description, maxPageText}, {"button_text", p.ButtonText, 30}, {"success_message", p.SuccessMessage, 500}} {
		if err := checkText(f.param, f.v, f.atMost); err != nil {
			return err
		}
	}
	if p.ThemeColor != "" && !colorRe.MatchString(p.ThemeColor) {
		return apierr.Invalid("theme_color", "theme_color must be a #RRGGBB colour")
	}
	if !slugRe.MatchString(p.Slug) {
		return apierr.Invalid("slug", "slug must be 3 to 64 lower-case letters, digits and hyphens, and must not start or end with a hyphen")
	}
	if len(p.Metadata) >= 50 {
		return apierr.Invalid("metadata", "payment page metadata may have at most 49 keys (payment_page_id is added to payments)")
	}
	// The rules of the sessions the page opens.
	sp := CreateSessionParams{Amount: 1, Currency: p.Currency, OrderID: "page", AllowedMethods: p.AllowedMethods, ReturnURL: p.ReturnURL,
		Metadata: p.sessionMetadata(), paymentPageID: "x"}
	if err := validateSession(&sp, sc.Environment, t.Settings.AllowedCurrencies); err != nil {
		return err
	}
	p.Currency = sp.Currency
	if len(p.AllowedMethods) > 0 {
		p.AllowedMethods = sp.AllowedMethods
	}
	if err := payments.CheckReturnDomain(t, p.ReturnURL, sc.Environment); err != nil {
		return err
	}
	if err := checkCollect(&p.Collect); err != nil {
		return err
	}
	return checkFields(p.Fields)
}

// checkPageExpiry validates a new expires_at.
func checkPageExpiry(at *time.Time, now time.Time) (*time.Time, error) {
	if at == nil {
		return nil, nil
	}
	t := at.UTC()
	if !t.After(now.Add(time.Minute)) {
		return nil, apierr.Invalid("expires_at", "expires_at must be at least one minute in the future")
	}
	return &t, nil
}

func slugTaken(slug string) error {
	return apierr.Param("invalid_request", "slug", "the address %q is already in use; choose another slug", slug)
}

// CreatePage creates a payment page. actor is recorded in the audit log.
func (s *Service) CreatePage(ctx context.Context, sc db.Scope, in CreatePageParams, actor *audit.Event) (*PageObject, error) {
	now := s.now()
	p := &payPage{ID: ids.New(ids.PaymentPage), TenantID: sc.TenantID, Environment: sc.Environment, Slug: in.Slug, Status: PageActive,
		Title: in.Title, Description: in.Description, Currency: in.Currency, Fields: in.Fields, ButtonText: strings.TrimSpace(in.ButtonText),
		SuccessMessage: strings.TrimSpace(in.SuccessMessage), ThemeColor: in.ThemeColor, AllowCoupons: in.AllowCoupons, AllowedMethods: in.AllowedMethods, ReturnURL: in.ReturnURL,
		Metadata: in.Metadata, CreatedAt: now, UpdatedAt: now, TransferPlan: in.Transfers, Collect: CustomerFields{Name: askRequired, Email: askRequired, Phone: askOptional}}
	if in.CustomerFields != nil {
		p.Collect = *in.CustomerFields
	}
	if p.Metadata == nil {
		p.Metadata = map[string]string{}
	}
	if p.Slug == "" {
		p.Slug = strings.ToLower(ids.Random(pageSlugLen))
	}
	if err := s.checkPage(ctx, sc, p); err != nil {
		return nil, err
	}
	var err error
	if p.Items, err = checkItems(in.Items); err != nil {
		return nil, err
	}
	if err := s.checkPageSplit(ctx, sc, p.TransferPlan, p.Items, nil, p.Currency); err != nil {
		return nil, err
	}
	for i, it := range p.Items {
		if it.ID != "" {
			return nil, apierr.Invalid(fmt.Sprintf("items[%d].id", i), "a new page gets new items: leave id out")
		}
		it.ID = ids.New(ids.PaymentPageItem)
	}
	if p.ExpiresAt, err = checkPageExpiry(in.ExpiresAt, now); err != nil {
		return nil, err
	}
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO payment_pages (id, tenant_id, environment, slug, status, title, description, currency, collect, fields,
			button_text, success_message, theme_color, allowed_methods, return_url, metadata, expires_at, created_at, updated_at, allow_coupons, transfer_plan)
			VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8,$9,$10,NULLIF($11,''),NULLIF($12,''),NULLIF($13,''),$14,NULLIF($15,''),$16,$17,$18,$18,$19,$20)`,
			p.ID, sc.TenantID, sc.Environment, p.Slug, p.Status, p.Title, p.Description, p.Currency, mustJSON(p.Collect), mustJSON(fieldsOf(p)),
			p.ButtonText, p.SuccessMessage, p.ThemeColor, nilIfEmpty(p.AllowedMethods), p.ReturnURL, mustJSON(p.Metadata), p.ExpiresAt, now, p.AllowCoupons, planJSON(p.TransferPlan)); err != nil {
			if db.IsUniqueViolation(err, "payment_pages_slug_key") {
				return slugTaken(p.Slug)
			}
			return err
		}
		for i, it := range p.Items {
			if err := insertItem(ctx, tx, sc, p.ID, i, it); err != nil {
				return err
			}
		}
		if err := idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), p.ID); err != nil {
			return err
		}
		d := map[string]any{"slug": p.Slug, "items": len(p.Items)}
		if len(p.TransferPlan) > 0 {
			d["transfers"] = p.TransferPlan
		}
		if itemsSplit(p.Items) {
			d["item_transfers"] = itemSplits(p.Items)
		}
		return writePageAudit(ctx, tx, actor, "payment_page.create", p.ID, d)
	})
	if err != nil {
		return nil, err
	}
	return s.renderPayPage(p), nil
}

func fieldsOf(p *payPage) []PageField {
	if p.Fields == nil {
		return []PageField{}
	}
	return p.Fields
}

func nilIfEmpty(list []string) any {
	if len(list) == 0 {
		return nil
	}
	return list
}

func insertItem(ctx context.Context, tx db.Tx, sc db.Scope, pageID string, position int, it *PageItem) error {
	_, err := tx.Exec(ctx, `INSERT INTO payment_page_items (id, tenant_id, environment, page_id, position, name, description, amount_type, amount,
		min_amount, max_amount, required, max_quantity, stock, transfer_plan) VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8,$9,$10,$11,$12,$13,$14,$15)`,
		it.ID, sc.TenantID, sc.Environment, pageID, position, it.Name, it.Description, it.AmountType, it.Amount, it.MinAmount, it.MaxAmount,
		it.Required, it.MaxQuantity, it.Stock, planJSON(it.Transfers))
	return err
}

func writePageAudit(ctx context.Context, tx db.Tx, actor *audit.Event, action, id string, details map[string]any) error {
	if actor == nil {
		return nil
	}
	e := *actor
	e.Action, e.ObjectType, e.ObjectID, e.Details = action, "payment_page", id, details
	_, err := audit.Write(ctx, tx, e)
	return err
}

// UpdatePageParams is PATCH /v1/payment_pages/{id}: absent fields are kept. items and fields replace
// the whole list; an item with the id of one the page has keeps that item's sales, one without
// an id is new, and one left out is no longer offered. The currency never changes.
type UpdatePageParams struct {
	Title          *string           `json:"title,omitempty"`
	Description    *string           `json:"description,omitempty"`
	Slug           *string           `json:"slug,omitempty"`
	Items          []PageItemInput   `json:"items,omitempty"`
	CustomerFields *CustomerFields   `json:"customer_fields,omitempty"`
	Fields         *[]PageField      `json:"fields,omitempty"`
	ButtonText     *string           `json:"button_text,omitempty"`
	SuccessMessage *string           `json:"success_message,omitempty"`
	ThemeColor     *string           `json:"theme_color,omitempty"`
	AllowCoupons   *bool             `json:"allow_coupons,omitempty"`
	AllowedMethods *[]string         `json:"allowed_methods,omitempty"`
	ReturnURL      *string           `json:"return_url,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	ExpiresAt      json.RawMessage   `json:"expires_at,omitempty"` // null: never
	Transfers      json.RawMessage   `json:"transfers,omitempty"`  // null: orders are not split

	keepSplits bool // the caller may not change how items are split
}

// UpdatePage changes a payment page. Customers who already continued to the payment keep what they
// chose.
func (s *Service) UpdatePage(ctx context.Context, sc db.Scope, id string, in UpdatePageParams, actor *audit.Event) (*PageObject, error) {
	expires, expSet, err := nullable[time.Time](in.ExpiresAt, "expires_at")
	if err != nil {
		return nil, err
	}
	plan, planSet, err := nullable[[]payments.PlanItem](in.Transfers, "transfers")
	if err != nil {
		return nil, err
	}
	var items []*PageItem
	if in.Items != nil {
		if items, err = checkItems(in.Items); err != nil {
			return nil, err
		}
	}
	splits := "" // the plans the new ones were checked with
	if plan != nil || items != nil {
		o, err := s.GetPage(ctx, sc, id)
		if err != nil {
			return nil, err
		}
		splits = splitState(o.Transfers, o.Items)
		keepPlans(o.Items, items)
		changed := items != nil && splitsChanged(o.Items, items)
		if changed && in.keepSplits {
			return nil, errSplitItems(auth.ScopePaymentsWrite)
		}
		if plan != nil || changed {
			page, with := o.Transfers, o.Items
			if planSet {
				page = nil
				if plan != nil {
					if page = *plan; len(page) == 0 {
						return nil, apierr.Invalid("transfers", "transfers holds 1 to %d transfers; null ends the split", maxPageSplits)
					}
				}
			}
			if items != nil {
				with = items
			}
			if err := s.checkPageSplit(ctx, sc, page, with, o, o.Currency); err != nil {
				return nil, err
			}
		}
	}
	if expires, err = checkPageExpiry(expires, s.now()); err != nil {
		return nil, err
	}
	var p *payPage
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if p, err = loadPage(ctx, tx, sc, id, true); err != nil {
			return err
		}
		if splits != "" && splitState(p.TransferPlan, p.Items) != splits {
			return apierr.Transition("the split of payment page %s was changed at the same time; read it and try again", p.ID)
		}
		resplit := items != nil && splitsChanged(p.Items, items)
		for to, v := range map[*string]*string{&p.Title: in.Title, &p.Description: in.Description, &p.Slug: in.Slug, &p.ButtonText: in.ButtonText,
			&p.SuccessMessage: in.SuccessMessage, &p.ThemeColor: in.ThemeColor, &p.ReturnURL: in.ReturnURL} {
			if v != nil {
				*to = strings.TrimSpace(*v)
			}
		}
		if in.CustomerFields != nil {
			p.Collect = *in.CustomerFields
		}
		if in.Fields != nil {
			p.Fields = *in.Fields
		}
		if in.AllowedMethods != nil {
			p.AllowedMethods = *in.AllowedMethods
		}
		if in.AllowCoupons != nil {
			p.AllowCoupons = *in.AllowCoupons
		}
		if in.Metadata != nil {
			p.Metadata = in.Metadata
		}
		if expSet {
			p.ExpiresAt = expires
		}
		if planSet {
			p.TransferPlan = nil
			if plan != nil {
				p.TransferPlan = *plan
			}
		}
		if err := s.checkPage(ctx, sc, p); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE payment_pages SET slug=$4, title=$5, description=NULLIF($6,''), collect=$7, fields=$8, button_text=NULLIF($9,''),
			success_message=NULLIF($10,''), theme_color=NULLIF($11,''), allowed_methods=$12, return_url=NULLIF($13,''), metadata=$14, expires_at=$15, allow_coupons=$16, transfer_plan=$17
			WHERE id=$1 AND tenant_id=$2 AND environment=$3`, p.ID, sc.TenantID, sc.Environment, p.Slug, p.Title, p.Description, mustJSON(p.Collect),
			mustJSON(fieldsOf(p)), p.ButtonText, p.SuccessMessage, p.ThemeColor, nilIfEmpty(p.AllowedMethods), p.ReturnURL, mustJSON(p.Metadata),
			p.ExpiresAt, p.AllowCoupons, planJSON(p.TransferPlan)); err != nil {
			if db.IsUniqueViolation(err, "payment_pages_slug_key") {
				return slugTaken(p.Slug)
			}
			return err
		}
		if items != nil {
			if err := replaceItems(ctx, tx, sc, p, items); err != nil {
				return err
			}
		}
		if p, err = loadPage(ctx, tx, sc, id, false); err != nil {
			return err
		}
		details := map[string]any{}
		if planSet {
			details["transfers"] = p.TransferPlan
		}
		if resplit {
			details["item_transfers"] = itemSplits(p.Items)
		}
		return writePageAudit(ctx, tx, actor, "payment_page.update", p.ID, details)
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("payment_page", id)
	}
	if err != nil {
		return nil, err
	}
	return s.renderPayPage(p), nil
}

// replaceItems gives a page the new list of items. The page row is locked, so two changes do not mix.
func replaceItems(ctx context.Context, tx db.Tx, sc db.Scope, p *payPage, items []*PageItem) error {
	old := map[string]bool{}
	for _, it := range p.Items {
		old[it.ID] = true
	}
	kept := map[string]bool{}
	for i, it := range items {
		if it.ID == "" {
			continue
		}
		if !old[it.ID] || kept[it.ID] {
			return apierr.Invalid(fmt.Sprintf("items[%d].id", i), "this page has no other item %s", it.ID)
		}
		kept[it.ID] = true
	}
	// In id order, the order in which payments lock items.
	order := slices.Clone(p.Items)
	slices.SortFunc(order, func(a, b *PageItem) int { return strings.Compare(a.ID, b.ID) })
	for _, o := range order {
		at := slices.IndexFunc(items, func(it *PageItem) bool { return it.ID == o.ID })
		var err error
		if at < 0 {
			_, err = tx.Exec(ctx, `UPDATE payment_page_items SET removed = true WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
				o.ID, sc.TenantID, sc.Environment)
		} else {
			it := items[at]
			_, err = tx.Exec(ctx, `UPDATE payment_page_items SET position=$4, name=$5, description=NULLIF($6,''), amount_type=$7, amount=$8,
				min_amount=$9, max_amount=$10, required=$11, max_quantity=$12, stock=$13, transfer_plan=$14 WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
				it.ID, sc.TenantID, sc.Environment, at, it.Name, it.Description, it.AmountType, it.Amount, it.MinAmount, it.MaxAmount,
				it.Required, it.MaxQuantity, it.Stock, planJSON(it.Transfers))
		}
		if err != nil {
			return err
		}
	}
	for i, it := range items {
		if it.ID != "" {
			continue
		}
		added := *it // the transaction may run again: items stay as they were given
		added.ID = ids.New(ids.PaymentPageItem)
		if err := insertItem(ctx, tx, sc, p.ID, i, &added); err != nil {
			return err
		}
	}
	return nil
}

// setPageStatus activates or deactivates a page.
func (s *Service) setPageStatus(ctx context.Context, sc db.Scope, id, status, action string, actor *audit.Event) (*PageObject, error) {
	var p *payPage
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		if p, err = loadPage(ctx, tx, sc, id, true); err != nil {
			return err
		}
		if p.Status == status {
			return nil
		}
		p.Status = status
		if _, err := tx.Exec(ctx, `UPDATE payment_pages SET status=$4 WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
			id, sc.TenantID, sc.Environment, status); err != nil {
			return err
		}
		return writePageAudit(ctx, tx, actor, action, id, nil)
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("payment_page", id)
	}
	if err != nil {
		return nil, err
	}
	return s.renderPayPage(p), nil
}

// DeactivatePage closes a page: it starts no more payments. A payment already waiting for the
// customer may complete.
func (s *Service) DeactivatePage(ctx context.Context, sc db.Scope, id string, actor *audit.Event) (*PageObject, error) {
	return s.setPageStatus(ctx, sc, id, PageInactive, "payment_page.deactivate", actor)
}

// ActivatePage opens a deactivated page again.
func (s *Service) ActivatePage(ctx context.Context, sc db.Scope, id string, actor *audit.Event) (*PageObject, error) {
	return s.setPageStatus(ctx, sc, id, PageActive, "payment_page.activate", actor)
}

// GetPage returns a payment page.
func (s *Service) GetPage(ctx context.Context, sc db.Scope, id string) (*PageObject, error) {
	var p *payPage
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		p, err = loadPage(ctx, tx, sc, id, false)
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("payment_page", id)
	}
	if err != nil {
		return nil, err
	}
	return s.renderPayPage(p), nil
}

// ListPages lists payment pages newest first.
func (s *Service) ListPages(ctx context.Context, sc db.Scope, pg httpx.Page, status string) ([]*PageObject, bool, error) {
	var pages []*payPage
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		q, args := `SELECT `+pageCols+` FROM payment_pages WHERE tenant_id = $1 AND environment = $2`, []any{sc.TenantID, sc.Environment}
		arg := func(v any) string {
			args = append(args, v)
			return fmt.Sprintf("$%d", len(args))
		}
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM payment_pages WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			q += ` AND (created_at, id) < (` + arg(at) + `, ` + arg(pg.StartingAfter) + `)`
		}
		now := s.now()
		switch status {
		case PageActive:
			q += ` AND status = 'active' AND (expires_at IS NULL OR expires_at > ` + arg(now) + `)`
		case PageExpired:
			q += ` AND status = 'active' AND expires_at <= ` + arg(now)
		case PageInactive:
			q += ` AND status = 'inactive'`
		}
		rows, err := tx.Query(ctx, q+fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT %d`, pg.Limit+1), args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			p, err := scanPage(rows)
			if err != nil {
				rows.Close()
				return err
			}
			pages = append(pages, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil || len(pages) == 0 {
			return err
		}
		return loadItems(ctx, tx, sc, pages...)
	})
	if err != nil {
		return nil, false, err
	}
	more := len(pages) > pg.Limit
	if more {
		pages = pages[:pg.Limit]
	}
	out := make([]*PageObject, 0, len(pages))
	for _, p := range pages {
		out = append(out, s.renderPayPage(p))
	}
	return out, more, nil
}

// ---------------- HTTP ----------------

// Payment pages are a kind of payment link: the same scopes.
func requirePageWrite(r *http.Request) error {
	return requireAny(r, auth.ScopePaymentsWrite, auth.ScopePaymentLinksWrite)
}

func requirePageRead(r *http.Request) error {
	return requireAny(r, auth.ScopePaymentsRead, auth.ScopePaymentLinksRead)
}

func (s *Service) handleCreatePage(w http.ResponseWriter, r *http.Request) error {
	if err := requirePageWrite(r); err != nil {
		return err
	}
	var p CreatePageParams
	if err := httpx.Decode(w, r, &p); err != nil {
		return err
	}
	split := len(p.Transfers) > 0 || slices.ContainsFunc(p.Items, func(it PageItemInput) bool { return len(it.Transfers) > 0 })
	if err := requireSplit(r, split); err != nil {
		return err
	}
	o, err := s.CreatePage(r.Context(), httpx.Scope(r), p, actorOf(r))
	if err != nil {
		return err
	}
	httpx.Created(w, o)
	return nil
}

func (s *Service) handleListPages(w http.ResponseWriter, r *http.Request) error {
	if err := requirePageRead(r); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	if pg.StartingAfter != "" && !ids.Valid(pg.StartingAfter, ids.PaymentPage) {
		return apierr.Invalid("starting_after", "starting_after must be a ppg_ id")
	}
	status := r.URL.Query().Get("status")
	switch status {
	case "", PageActive, PageInactive, PageExpired:
	default:
		return apierr.Invalid("status", "status must be active, inactive or expired")
	}
	out, more, err := s.ListPages(r.Context(), httpx.Scope(r), pg, status)
	if err != nil {
		return err
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

func (s *Service) handleGetPage(w http.ResponseWriter, r *http.Request) error {
	if err := requirePageRead(r); err != nil {
		return err
	}
	id, err := idParam(r, "id", ids.PaymentPage, "payment_page")
	if err != nil {
		return err
	}
	o, err := s.GetPage(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	if httpx.Expand(r)["qr_code"] {
		if o.QRCode, err = qrSVG(o.URL); err != nil {
			return err
		}
	}
	httpx.OK(w, o)
	return nil
}

func (s *Service) handleUpdatePage(w http.ResponseWriter, r *http.Request) error {
	if err := requirePageWrite(r); err != nil {
		return err
	}
	id, err := idParam(r, "id", ids.PaymentPage, "payment_page")
	if err != nil {
		return err
	}
	var p UpdatePageParams
	if err := httpx.Decode(w, r, &p); err != nil {
		return err
	}
	if err := requireSplit(r, len(p.Transfers) > 0); err != nil {
		return err
	}
	p.keepSplits = !httpx.Principal(r).Can(auth.ScopePaymentsWrite)
	o, err := s.UpdatePage(r.Context(), httpx.Scope(r), id, p, actorOf(r))
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

func (s *Service) pageAction(do func(context.Context, db.Scope, string, *audit.Event) (*PageObject, error)) httpx.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if err := requirePageWrite(r); err != nil {
			return err
		}
		id, err := idParam(r, "id", ids.PaymentPage, "payment_page")
		if err != nil {
			return err
		}
		if err := httpx.Decode(w, r, &struct{}{}); err != nil {
			return err
		}
		o, err := do(r.Context(), httpx.Scope(r), id, actorOf(r))
		if err != nil {
			return err
		}
		httpx.OK(w, o)
		return nil
	}
}
