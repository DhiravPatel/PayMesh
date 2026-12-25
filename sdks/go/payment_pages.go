package paymesh

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// ===================== Payment pages =====================

// PaymentPageStatus is a payment page state.
type PaymentPageStatus string

// Payment page statuses. A page past its ExpiresAt is expired.
const (
	PaymentPageActive   PaymentPageStatus = "active"
	PaymentPageInactive PaymentPageStatus = "inactive"
	PaymentPageExpired  PaymentPageStatus = "expired"
)

// PaymentPageItemAmountType says who sets the amount of an item of a payment page.
type PaymentPageItemAmountType string

// Payment page item amount types.
const (
	// ItemAmountFixed items cost Amount.
	ItemAmountFixed PaymentPageItemAmountType = "fixed"
	// ItemAmountCustomerChoice items let the customer type the amount; Amount is the suggestion.
	ItemAmountCustomerChoice PaymentPageItemAmountType = "customer_choice"
)

// Values of PaymentPageCustomerFields.
const (
	CustomerFieldRequired = "required"
	CustomerFieldOptional = "optional"
	CustomerFieldOff      = "off"
)

// Types of PaymentPageField.
const (
	PageFieldText     = "text"
	PageFieldTextarea = "textarea"
	PageFieldNumber   = "number"
	PageFieldDate     = "date"
	PageFieldSelect   = "select"
	PageFieldCheckbox = "checkbox"
)

// PaymentPage is a public page with one or more things to pay for. Each order on it is kept as a
// PaymentPageOrder.
type PaymentPage struct {
	ID             string                    `json:"id"`
	Object         string                    `json:"object"`
	URL            string                    `json:"url"` // the public address to share
	Slug           string                    `json:"slug"`
	Status         PaymentPageStatus         `json:"status"`
	Title          string                    `json:"title"`
	Description    string                    `json:"description,omitempty"`
	Currency       string                    `json:"currency"`
	Items          []PaymentPageItem         `json:"items"`
	CustomerFields PaymentPageCustomerFields `json:"customer_fields"`
	Fields         []PaymentPageField        `json:"fields"` // your own questions
	ButtonText     string                    `json:"button_text,omitempty"`
	SuccessMessage string                    `json:"success_message,omitempty"`
	ThemeColor     string                    `json:"theme_color,omitempty"` // #RRGGBB
	AllowCoupons   bool                      `json:"allow_coupons"`         // asks for a coupon code (Coupon.AppliesTo payment_pages)
	AllowedMethods []PaymentMethodType       `json:"allowed_methods,omitempty"`
	ReturnURL      string                    `json:"return_url,omitempty"`
	Metadata       map[string]string         `json:"metadata,omitempty"`
	ExpiresAt      *time.Time                `json:"expires_at,omitempty"`
	OrdersPaid     int64                     `json:"orders_paid"`
	// AmountPaid is what paid orders add up to, refunds not deducted.
	AmountPaid int64 `json:"amount_paid"`
	// Transfers split every order's payment; nil when there is no plan.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`
	// QRCode is a QR code of URL as an SVG image; only with Expand "qr_code" on one page.
	QRCode    string    `json:"qr_code,omitempty"`
	Livemode  bool      `json:"livemode"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// PaymentPageItem is something to pay for on a payment page.
type PaymentPageItem struct {
	ID          string                    `json:"id"`
	Name        string                    `json:"name"`
	Description string                    `json:"description,omitempty"`
	AmountType  PaymentPageItemAmountType `json:"amount_type"`
	Amount      int64                     `json:"amount"`
	MinAmount   *int64                    `json:"min_amount,omitempty"` // customer_choice
	MaxAmount   *int64                    `json:"max_amount,omitempty"` // customer_choice
	Required    bool                      `json:"required"`             // every order has at least one
	MaxQuantity int                       `json:"max_quantity"`         // how many one order may have
	Stock       *int64                    `json:"stock"`                // how many can be sold in all; nil for no limit
	Sold        int64                     `json:"sold"`
	// Transfers is the item's own split plan; without one the page's applies.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`
}

// Input returns the item as an update takes it, keeping its ID and so its sales, and its split plan.
func (i PaymentPageItem) Input() PaymentPageItemInput {
	return PaymentPageItemInput{ID: i.ID, Name: i.Name, Description: i.Description, AmountType: i.AmountType, Amount: i.Amount,
		MinAmount: i.MinAmount, MaxAmount: i.MaxAmount, Required: i.Required, MaxQuantity: i.MaxQuantity, Stock: i.Stock, Transfers: i.Transfers}
}

// PaymentPageItemInput is an item of a new or changed payment page.
type PaymentPageItemInput struct {
	// ID is the item to keep (updates only); an item without one is new.
	ID          string                    `json:"id,omitempty"`
	Name        string                    `json:"name"`
	Description string                    `json:"description,omitempty"`
	AmountType  PaymentPageItemAmountType `json:"amount_type,omitempty"` // empty means fixed
	Amount      int64                     `json:"amount"`
	MinAmount   *int64                    `json:"min_amount,omitempty"` // customer_choice only
	MaxAmount   *int64                    `json:"max_amount,omitempty"` // customer_choice only
	// Required: every order must have at least one. Always so for a page's only item.
	Required    bool `json:"required,omitempty"`
	MaxQuantity int  `json:"max_quantity,omitempty"` // how many one order may have (1-100, default 1)
	// Stock is how many can be sold in all, including those already sold; nil for no limit.
	Stock *int64 `json:"stock,omitempty"`
	// Transfers splits what is paid for this item in place of the page's Transfers. Percentages only. On an
	// update, an item sent without them keeps its plan; RemoveTransfers ends it.
	Transfers       []TransferPlanItem `json:"transfers,omitempty"`
	RemoveTransfers bool               `json:"-"`
}

// MarshalJSON sends null for RemoveTransfers.
func (p PaymentPageItemInput) MarshalJSON() ([]byte, error) {
	type plain PaymentPageItemInput
	if !p.RemoveTransfers {
		return json.Marshal(plain(p))
	}
	if len(p.Transfers) > 0 {
		return nil, errors.New("paymesh: give Transfers or RemoveTransfers, not both")
	}
	return marshalWith(plain(p), map[string]string{"transfers": "null"})
}

// PaymentPageCustomerFields says which contact details the page asks for: required, optional or
// off (empty means off).
type PaymentPageCustomerFields struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	Phone string `json:"phone,omitempty"`
}

// PaymentPageField is one of your own questions on a payment page.
type PaymentPageField struct {
	Key   string `json:"key"`   // lower-case letters, digits and underscores
	Label string `json:"label"` // the question shown to the customer
	// Type: text (default), textarea, number, date, select or checkbox.
	Type     string   `json:"type,omitempty"`
	Required bool     `json:"required,omitempty"`
	Options  []string `json:"options,omitempty"` // the choices of a select
}

// PaymentPageCreateParams is the body of POST /v1/payment_pages.
type PaymentPageCreateParams struct {
	Params      `json:"-"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"` // plain text; each line is a paragraph
	// Slug is the end of the page's address, /page/{slug}; a random one without it.
	Slug     string                 `json:"slug,omitempty"`
	Currency string                 `json:"currency"`
	Items    []PaymentPageItemInput `json:"items"` // 1-20
	// CustomerFields nil asks for a name and an e-mail address, and optionally a phone number.
	CustomerFields *PaymentPageCustomerFields `json:"customer_fields,omitempty"`
	Fields         []PaymentPageField         `json:"fields,omitempty"`      // at most 10
	ButtonText     string                     `json:"button_text,omitempty"` // default "Continue to payment"
	SuccessMessage string                     `json:"success_message,omitempty"`
	ThemeColor     string                     `json:"theme_color,omitempty"`   // #RRGGBB
	AllowCoupons   bool                       `json:"allow_coupons,omitempty"` // ask for a coupon code (Coupon.AppliesTo payment_pages)
	AllowedMethods []PaymentMethodType        `json:"allowed_methods,omitempty"`
	ReturnURL      string                     `json:"return_url,omitempty"`
	Metadata       map[string]string          `json:"metadata,omitempty"`
	ExpiresAt      *time.Time                 `json:"expires_at,omitempty"` // after this the page takes no payments
	// Transfers split every order's payment once it is captured. Percentages only.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`
}

// PaymentPageUpdateParams is the body of PATCH /v1/payment_pages/{id}. Nil fields are kept. A
// pointer to "" clears an optional text. Items and Fields replace the whole list, and a list or
// map that is empty but not nil is sent: Fields: []PaymentPageField{} removes every question. The
// currency never changes.
type PaymentPageUpdateParams struct {
	Params      `json:"-"`
	Title       *string `json:"title,omitempty"`
	Description *string `json:"description,omitempty"`
	Slug        *string `json:"slug,omitempty"`
	// Items: one sent with its ID keeps its sales, one without is new, and one left out is no
	// longer offered. PaymentPageItem.Input turns an item of the page into one to send.
	Items          []PaymentPageItemInput     `json:"items,omitempty"`
	CustomerFields *PaymentPageCustomerFields `json:"customer_fields,omitempty"` // replaces all three
	Fields         []PaymentPageField         `json:"fields,omitempty"`
	ButtonText     *string                    `json:"button_text,omitempty"`
	SuccessMessage *string                    `json:"success_message,omitempty"`
	ThemeColor     *string                    `json:"theme_color,omitempty"`
	AllowCoupons   *bool                      `json:"allow_coupons,omitempty"`   // Bool(false) stops asking for a discount code
	AllowedMethods []PaymentMethodType        `json:"allowed_methods,omitempty"` // empty: every method
	ReturnURL      *string                    `json:"return_url,omitempty"`
	Metadata       map[string]string          `json:"metadata,omitempty"` // replaces all metadata
	ExpiresAt      *time.Time                 `json:"expires_at,omitempty"`

	// Transfers replaces the split plan for orders that continue to the payment from now on.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`

	ClearExpiresAt  bool `json:"-"` // sends null: no expiry
	RemoveTransfers bool `json:"-"` // sends null: payments are no longer split
}

// MarshalJSON sends null for ClearExpiresAt and RemoveTransfers, and keeps lists and maps that are empty but not nil.
func (p PaymentPageUpdateParams) MarshalJSON() ([]byte, error) {
	type plain PaymentPageUpdateParams
	if p.ClearExpiresAt && p.ExpiresAt != nil {
		return nil, errors.New("paymesh: give expires_at or clear it, not both")
	}
	if p.RemoveTransfers && len(p.Transfers) > 0 {
		return nil, errors.New("paymesh: give Transfers or RemoveTransfers, not both")
	}
	set := map[string]string{}
	if p.ClearExpiresAt {
		set["expires_at"] = "null"
	}
	if p.Items != nil && len(p.Items) == 0 {
		set["items"] = "[]"
	}
	if p.Fields != nil && len(p.Fields) == 0 {
		set["fields"] = "[]"
	}
	if p.AllowedMethods != nil && len(p.AllowedMethods) == 0 {
		set["allowed_methods"] = "[]"
	}
	if p.Metadata != nil && len(p.Metadata) == 0 {
		set["metadata"] = "{}"
	}
	if p.RemoveTransfers {
		set["transfers"] = "null"
	} else if p.Transfers != nil && len(p.Transfers) == 0 {
		set["transfers"] = "[]"
	}
	return marshalWith(plain(p), set)
}

// marshalWith encodes v (a type without its own MarshalJSON) and puts the raw JSON values of set in it.
func marshalWith(v any, set map[string]string) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil || len(set) == 0 {
		return b, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for k, v := range set {
		m[k] = json.RawMessage(v)
	}
	return json.Marshal(m)
}

// PaymentPageRetrieveParams are query params for GET /v1/payment_pages/{id}.
type PaymentPageRetrieveParams struct {
	// Expand related data, e.g. []string{"qr_code"}.
	Expand []string `query:"expand"`
}

// PaymentPageListParams filters GET /v1/payment_pages.
type PaymentPageListParams struct {
	ListParams
	Status PaymentPageStatus `query:"status"`
}

// PaymentPagesService accesses /v1/payment_pages.
type PaymentPagesService struct{ c *Client }

// Create creates a payment page. Share page.URL.
func (s *PaymentPagesService) Create(ctx context.Context, params *PaymentPageCreateParams, opts ...RequestOption) (*PaymentPage, error) {
	return doObj[PaymentPage](ctx, s.c, http.MethodPost, "/v1/payment_pages", nil, params, opts)
}

// Retrieve fetches a payment page. params may be nil.
func (s *PaymentPagesService) Retrieve(ctx context.Context, id string, params *PaymentPageRetrieveParams, opts ...RequestOption) (*PaymentPage, error) {
	return doObj[PaymentPage](ctx, s.c, http.MethodGet, pathf("/v1/payment_pages/%s", id), encodeQuery(params), nil, opts)
}

// List returns one page of payment pages.
func (s *PaymentPagesService) List(ctx context.Context, params *PaymentPageListParams, opts ...RequestOption) (*List[PaymentPage], error) {
	return getList[PaymentPage](ctx, s.c, "/v1/payment_pages", encodeQuery(params), opts)
}

// Iter iterates over all payment pages.
func (s *PaymentPagesService) Iter(ctx context.Context, params *PaymentPageListParams, opts ...RequestOption) *Iter[PaymentPage] {
	return iterList[PaymentPage](ctx, s.c, "/v1/payment_pages", encodeQuery(params), opts)
}

// Update changes a payment page. Customers who already continued to the payment keep what they
// chose.
func (s *PaymentPagesService) Update(ctx context.Context, id string, params *PaymentPageUpdateParams, opts ...RequestOption) (*PaymentPage, error) {
	return doObj[PaymentPage](ctx, s.c, http.MethodPatch, pathf("/v1/payment_pages/%s", id), nil, params, opts)
}

// Activate opens a deactivated payment page again.
func (s *PaymentPagesService) Activate(ctx context.Context, id string, opts ...RequestOption) (*PaymentPage, error) {
	return doObj[PaymentPage](ctx, s.c, http.MethodPost, pathf("/v1/payment_pages/%s/activate", id), nil, nil, opts)
}

// Deactivate closes a payment page. A payment already waiting for the customer may still complete.
func (s *PaymentPagesService) Deactivate(ctx context.Context, id string, opts ...RequestOption) (*PaymentPage, error) {
	return doObj[PaymentPage](ctx, s.c, http.MethodPost, pathf("/v1/payment_pages/%s/deactivate", id), nil, nil, opts)
}

// ===================== Payment page orders =====================

// PaymentPageOrderStatus is the state of an order of a payment page.
type PaymentPageOrderStatus string

// Payment page order statuses. The customer of an open order may still be paying, or may have left.
const (
	PaymentPageOrderOpen PaymentPageOrderStatus = "open"
	PaymentPageOrderPaid PaymentPageOrderStatus = "paid"
)

// PaymentPageOrder is what one customer ordered on a payment page.
type PaymentPageOrder struct {
	ID                string                 `json:"id"`
	Object            string                 `json:"object"`
	PaymentPageID     string                 `json:"payment_page_id"`
	CheckoutSessionID string                 `json:"checkout_session_id"`
	PaymentID         string                 `json:"payment_id,omitempty"` // the payment that paid it
	Status            PaymentPageOrderStatus `json:"status"`
	Amount            int64                  `json:"amount"` // after Discount
	Currency          string                 `json:"currency"`
	Lines             []PaymentPageOrderLine `json:"lines"`
	// Discount is there when the customer used a discount code.
	Discount *PaymentPageOrderDiscount `json:"discount,omitempty"`
	// Customer is masked unless expanded with customer_pii, and absent from events.
	Customer *PaymentPageOrderCustomer `json:"customer,omitempty"`
	// Answers are only there with customer_pii.
	Answers   []PaymentPageAnswer `json:"answers,omitempty"`
	PaidAt    *time.Time          `json:"paid_at,omitempty"`
	Livemode  bool                `json:"livemode"`
	CreatedAt time.Time           `json:"created_at"`
}

// PaymentPageOrderLine is what was ordered of one item, as it was then.
type PaymentPageOrderLine struct {
	ItemID     string `json:"item_id"`
	Name       string `json:"name"`
	UnitAmount int64  `json:"unit_amount"`
	Quantity   int    `json:"quantity"`
	Amount     int64  `json:"amount"`
	// Restocked is how many of Quantity were put back into the item's stock.
	Restocked int `json:"restocked"`
}

// PaymentPageOrderDiscount is what a discount code took off an order. The order's Amount is after it.
type PaymentPageOrderDiscount struct {
	CouponID string `json:"coupon_id"`
	Code     string `json:"code"`
	Amount   int64  `json:"amount"`
}

// PaymentPageOrderCustomer is who ordered.
type PaymentPageOrderCustomer struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	Phone string `json:"phone,omitempty"`
}

// PaymentPageAnswer is a customer's answer to one of your questions.
type PaymentPageAnswer struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
}

// PaymentPageOrder decodes data.object as a PaymentPageOrder (payment_page_order.paid).
func (d EventData) PaymentPageOrder() (*PaymentPageOrder, error) {
	return decodeAs[PaymentPageOrder](d.Object)
}

// PaymentPageOrderRetrieveParams are query params for GET /v1/payment_page_orders/{id}.
type PaymentPageOrderRetrieveParams struct {
	// Expand "customer_pii" unmasks the customer and adds Answers (scope customers:read_pii; the
	// read is audited).
	Expand []string `query:"expand"`
}

// PaymentPageOrderListParams filters GET /v1/payment_page_orders.
type PaymentPageOrderListParams struct {
	ListParams
	PaymentPageID string                 `query:"payment_page_id"`
	PaymentID     string                 `query:"payment_id"` // the order this payment paid
	Status        PaymentPageOrderStatus `query:"status"`
	Created       *TimeRange             `query:"created"` // Gte and Lt
	// Expand "customer_pii" unmasks the customers and adds Answers (scope customers:read_pii; the
	// read is audited).
	Expand []string `query:"expand"`
}

// PaymentPageOrdersService accesses /v1/payment_page_orders.
type PaymentPageOrdersService struct{ c *Client }

// Retrieve fetches an order. params may be nil.
func (s *PaymentPageOrdersService) Retrieve(ctx context.Context, id string, params *PaymentPageOrderRetrieveParams, opts ...RequestOption) (*PaymentPageOrder, error) {
	return doObj[PaymentPageOrder](ctx, s.c, http.MethodGet, pathf("/v1/payment_page_orders/%s", id), encodeQuery(params), nil, opts)
}

// List returns one page of orders, newest first. Unpaid orders are kept.
func (s *PaymentPageOrdersService) List(ctx context.Context, params *PaymentPageOrderListParams, opts ...RequestOption) (*List[PaymentPageOrder], error) {
	return getList[PaymentPageOrder](ctx, s.c, "/v1/payment_page_orders", encodeQuery(params), opts)
}

// PaymentPageOrderRestockLine puts Quantity of an order's item back into stock.
type PaymentPageOrderRestockLine struct {
	ItemID   string `json:"item_id"`
	Quantity int    `json:"quantity"`
}

// PaymentPageOrderRestockParams is the body of POST /v1/payment_page_orders/{id}/restock. Without
// Lines, everything of the order that is not back in stock yet goes back.
type PaymentPageOrderRestockParams struct {
	Lines []PaymentPageOrderRestockLine `json:"lines,omitempty"`
}

// Restock puts items of a paid order back into their stock, for example after a refund: each item's
// Sold goes down, and the order's lines count what went back, so nothing goes back twice. The order
// and its payment do not change. params may be nil.
func (s *PaymentPageOrdersService) Restock(ctx context.Context, id string, params *PaymentPageOrderRestockParams, opts ...RequestOption) (*PaymentPageOrder, error) {
	if params == nil {
		params = &PaymentPageOrderRestockParams{}
	}
	return doObj[PaymentPageOrder](ctx, s.c, http.MethodPost, pathf("/v1/payment_page_orders/%s/restock", id), nil, params, opts)
}

// Iter iterates over all orders.
func (s *PaymentPageOrdersService) Iter(ctx context.Context, params *PaymentPageOrderListParams, opts ...RequestOption) *Iter[PaymentPageOrder] {
	return iterList[PaymentPageOrder](ctx, s.c, "/v1/payment_page_orders", encodeQuery(params), opts)
}
