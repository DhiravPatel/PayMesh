package paymesh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// ===================== Checkout sessions =====================

// CheckoutService groups checkout resources.
type CheckoutService struct {
	Sessions *CheckoutSessionsService
}

// CheckoutSessionsService accesses /v1/checkout/sessions.
type CheckoutSessionsService struct{ c *Client }

// CheckoutSessionCreateParams is the body of POST /v1/checkout/sessions (04 §4.4).
type CheckoutSessionCreateParams struct {
	Params         `json:"-"`
	Amount         int64               `json:"amount"`
	Currency       string              `json:"currency"`
	OrderID        string              `json:"order_id"`
	AllowedMethods []PaymentMethodType `json:"allowed_methods,omitempty"`
	MethodOrder    []PaymentMethodType `json:"method_order,omitempty"`
	Customer       *CustomerInput      `json:"customer,omitempty"`
	ReturnURL      string              `json:"return_url,omitempty"`
	UI             *CheckoutSessionUI  `json:"ui,omitempty"`
	ExpiresIn      int                 `json:"expires_in,omitempty"`
	Metadata       map[string]string   `json:"metadata,omitempty"`
	// Transfers is a split plan (1 to 10 items) for the session's payment.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`
}

// Create creates a checkout session. Redirect the customer to session.URL, or
// pass session.ClientSecret to checkout.js.
func (s *CheckoutSessionsService) Create(ctx context.Context, params *CheckoutSessionCreateParams, opts ...RequestOption) (*CheckoutSession, error) {
	return doObj[CheckoutSession](ctx, s.c, http.MethodPost, "/v1/checkout/sessions", nil, params, opts)
}

// Retrieve fetches a checkout session.
func (s *CheckoutSessionsService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*CheckoutSession, error) {
	return doObj[CheckoutSession](ctx, s.c, http.MethodGet, pathf("/v1/checkout/sessions/%s", id), nil, nil, opts)
}

// Expire expires an open checkout session.
func (s *CheckoutSessionsService) Expire(ctx context.Context, id string, opts ...RequestOption) (*CheckoutSession, error) {
	return doObj[CheckoutSession](ctx, s.c, http.MethodPost, pathf("/v1/checkout/sessions/%s/expire", id), nil, nil, opts)
}

// ===================== Refunds =====================

// RefundsService accesses /v1/refunds.
type RefundsService struct{ c *Client }

// RefundCreateParams is the body of POST /v1/refunds (04 §4.5.1).
type RefundCreateParams struct {
	Params    `json:"-"`
	PaymentID string `json:"payment_id"`
	// Amount defaults to the remaining refundable amount.
	// ProviderPaymentID refunds that duplicate charge instead of the payment itself.
	ProviderPaymentID string `json:"provider_payment_id,omitempty"`
	Amount            *int64 `json:"amount,omitempty"`
	// Reason: requested_by_customer, duplicate, fraudulent, order_cancelled, other.
	Reason string `json:"reason,omitempty"`
	// Speed: normal or instant.
	Speed           string            `json:"speed,omitempty"`
	RefundReference string            `json:"refund_reference,omitempty"`
	Metadata        map[string]string `json:"metadata,omitempty"`
	// ReverseTransfers takes the payment's transfers back in proportion to this refund once it has
	// succeeded (each transfer's amount × refund ÷ captured, rounded down; all that is left of them
	// when this refund completes the payment's refunds and every one asked for it). Needs payments:write as well as refunds:write, and a
	// payment with transfers left to reverse; not for a duplicate charge. Follow it with
	// Refunds.TransferReversal.
	ReverseTransfers bool `json:"reverse_transfers,omitempty"`
}

// RefundListParams filters GET /v1/refunds.
type RefundListParams struct {
	ListParams
	PaymentID string       `query:"payment_id"`
	Status    RefundStatus `query:"status"`
	Created   *TimeRange   `query:"created"`
}

// Create creates a refund.
func (s *RefundsService) Create(ctx context.Context, params *RefundCreateParams, opts ...RequestOption) (*Refund, error) {
	return doObj[Refund](ctx, s.c, http.MethodPost, "/v1/refunds", nil, params, opts)
}

// Retrieve fetches a refund.
func (s *RefundsService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*Refund, error) {
	return doObj[Refund](ctx, s.c, http.MethodGet, pathf("/v1/refunds/%s", id), nil, nil, opts)
}

// List returns one page of refunds.
func (s *RefundsService) List(ctx context.Context, params *RefundListParams, opts ...RequestOption) (*List[Refund], error) {
	return getList[Refund](ctx, s.c, "/v1/refunds", encodeQuery(params), opts)
}

// Iter iterates over all refunds matching params.
func (s *RefundsService) Iter(ctx context.Context, params *RefundListParams, opts ...RequestOption) *Iter[Refund] {
	return iterList[Refund](ctx, s.c, "/v1/refunds", encodeQuery(params), opts)
}

// Sync forces a provider status inquiry for the refund.
func (s *RefundsService) Sync(ctx context.Context, id string, opts ...RequestOption) (*Refund, error) {
	return doObj[Refund](ctx, s.c, http.MethodPost, pathf("/v1/refunds/%s/sync", id), nil, nil, opts)
}

// Cancel cancels a refund that has not been dispatched yet.
func (s *RefundsService) Cancel(ctx context.Context, id string, opts ...RequestOption) (*Refund, error) {
	return doObj[Refund](ctx, s.c, http.MethodPost, pathf("/v1/refunds/%s/cancel", id), nil, nil, opts)
}

// TransferReversal returns how a refund created with ReverseTransfers took the payment's transfers
// back: pending, reversing, done (ReversalIDs), failed (FailureMessage) or skipped. A refund without
// ReverseTransfers is 404.
func (s *RefundsService) TransferReversal(ctx context.Context, id string, opts ...RequestOption) (*RefundTransferReversal, error) {
	return doObj[RefundTransferReversal](ctx, s.c, http.MethodGet, pathf("/v1/refunds/%s/transfer_reversal", id), nil, nil, opts)
}

// ===================== Customers =====================

// CustomersService accesses /v1/customers.
type CustomersService struct{ c *Client }

// CustomerParams is the body of POST and PATCH /v1/customers.
type CustomerParams struct {
	Params `json:"-"`
	Name   string `json:"name,omitempty"`
	Email  string `json:"email,omitempty"`
	Phone  string `json:"phone,omitempty"`
	TaxID  string `json:"tax_id,omitempty"`
	// Address is for invoices; &Address{} removes it.
	Address   *Address          `json:"address,omitempty"`
	Reference string            `json:"reference,omitempty"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

// CustomerRetrieveParams are query params for GET /v1/customers/{id}.
type CustomerRetrieveParams struct {
	// Expand, e.g. []string{"customer_pii"} (scope customers:read_pii).
	Expand []string `query:"expand"`
}

// CustomerListParams filters GET /v1/customers.
type CustomerListParams struct {
	ListParams
	Reference string     `query:"reference"`
	Email     string     `query:"email"`
	Created   *TimeRange `query:"created"`
}

// Create creates a customer.
func (s *CustomersService) Create(ctx context.Context, params *CustomerParams, opts ...RequestOption) (*Customer, error) {
	return doObj[Customer](ctx, s.c, http.MethodPost, "/v1/customers", nil, params, opts)
}

// Retrieve fetches a customer. params may be nil.
func (s *CustomersService) Retrieve(ctx context.Context, id string, params *CustomerRetrieveParams, opts ...RequestOption) (*Customer, error) {
	return doObj[Customer](ctx, s.c, http.MethodGet, pathf("/v1/customers/%s", id), encodeQuery(params), nil, opts)
}

// Update updates a customer (PATCH).
func (s *CustomersService) Update(ctx context.Context, id string, params *CustomerParams, opts ...RequestOption) (*Customer, error) {
	return doObj[Customer](ctx, s.c, http.MethodPatch, pathf("/v1/customers/%s", id), nil, params, opts)
}

// Delete anonymises a customer (payments are retained).
func (s *CustomersService) Delete(ctx context.Context, id string, opts ...RequestOption) (*Customer, error) {
	return doObj[Customer](ctx, s.c, http.MethodDelete, pathf("/v1/customers/%s", id), nil, nil, opts)
}

// List returns one page of customers.
func (s *CustomersService) List(ctx context.Context, params *CustomerListParams, opts ...RequestOption) (*List[Customer], error) {
	return getList[Customer](ctx, s.c, "/v1/customers", encodeQuery(params), opts)
}

// Iter iterates over all customers.
func (s *CustomersService) Iter(ctx context.Context, params *CustomerListParams, opts ...RequestOption) *Iter[Customer] {
	return iterList[Customer](ctx, s.c, "/v1/customers", encodeQuery(params), opts)
}

// ListPaymentMethods returns one page of the customer's saved payment methods.
func (s *CustomersService) ListPaymentMethods(ctx context.Context, customerID string, params *ListParams, opts ...RequestOption) (*List[PaymentMethodToken], error) {
	return getList[PaymentMethodToken](ctx, s.c, pathf("/v1/customers/%s/payment_methods", customerID), encodeQuery(params), opts)
}

// IterPaymentMethods iterates over all saved payment methods of a customer.
func (s *CustomersService) IterPaymentMethods(ctx context.Context, customerID string, params *ListParams, opts ...RequestOption) *Iter[PaymentMethodToken] {
	return iterList[PaymentMethodToken](ctx, s.c, pathf("/v1/customers/%s/payment_methods", customerID), encodeQuery(params), opts)
}

// DeletePaymentMethod deletes a saved payment method (pmt_...).
func (s *CustomersService) DeletePaymentMethod(ctx context.Context, customerID, paymentMethodID string, opts ...RequestOption) error {
	return s.c.call(ctx, http.MethodDelete, pathf("/v1/customers/%s/payment_methods/%s", customerID, paymentMethodID), nil, nil, nil, opts)
}

// ExportData queues an export of everything PayMesh holds about the customer, in clear, for a
// data subject's access request (objects ["customer_data"], format json). The key needs the
// exports:write and customers:read_pii scopes. Download the file with
// GET /v1/admin/exports/{id}/download once the export is completed.
func (s *CustomersService) ExportData(ctx context.Context, customerID string, opts ...RequestOption) (*Export, error) {
	return doObj[Export](ctx, s.c, http.MethodPost, pathf("/v1/customers/%s/data_export", customerID), nil, nil, opts)
}

// ===================== Customer portal =====================

// CustomerPortalService groups customer portal resources.
type CustomerPortalService struct {
	Sessions *CustomerPortalSessionsService
}

// CustomerPortalSessionsService accesses /v1/customer_portal/sessions.
type CustomerPortalSessionsService struct{ c *Client }

// CustomerPortalSessionCreateParams is the body of POST /v1/customer_portal/sessions.
type CustomerPortalSessionCreateParams struct {
	Params   `json:"-"`
	Customer string `json:"customer"`
	// ReturnURL is where the page's "Return" button leads (https, on one of the account's
	// return URL domains when that list is set).
	ReturnURL string `json:"return_url,omitempty"`
	// ExpiresIn is how many seconds the link works (300-86400; 0 means the default, 3600).
	ExpiresIn int `json:"expires_in,omitempty"`
	// AllowDetailsUpdate lets the customer change their name, e-mail, phone, tax number and
	// billing address on the page. Leave it off when the e-mail is how your app signs them in.
	AllowDetailsUpdate bool `json:"allow_details_update,omitempty"`
}

// CustomerPortalSessionListParams filters GET /v1/customer_portal/sessions.
type CustomerPortalSessionListParams struct {
	ListParams
	// Customer (cus_...) is required.
	Customer string `query:"customer"`
	// Status "open" lists only the links that still work.
	Status string `query:"status"`
}

// Create opens the customer portal for one customer. Send the customer to session.URL; it is
// returned only by this call.
func (s *CustomerPortalSessionsService) Create(ctx context.Context, params *CustomerPortalSessionCreateParams, opts ...RequestOption) (*CustomerPortalSession, error) {
	return doObj[CustomerPortalSession](ctx, s.c, http.MethodPost, "/v1/customer_portal/sessions", nil, params, opts)
}

// List returns one page of a customer's portal links, newest first, without their secrets.
func (s *CustomerPortalSessionsService) List(ctx context.Context, params *CustomerPortalSessionListParams, opts ...RequestOption) (*List[CustomerPortalSession], error) {
	return getList[CustomerPortalSession](ctx, s.c, "/v1/customer_portal/sessions", encodeQuery(params), opts)
}

// Iter iterates over all of a customer's portal links.
func (s *CustomerPortalSessionsService) Iter(ctx context.Context, params *CustomerPortalSessionListParams, opts ...RequestOption) *Iter[CustomerPortalSession] {
	return iterList[CustomerPortalSession](ctx, s.c, "/v1/customer_portal/sessions", encodeQuery(params), opts)
}

// Expire revokes a portal session; its link stops working at once.
func (s *CustomerPortalSessionsService) Expire(ctx context.Context, id string, opts ...RequestOption) (*CustomerPortalSession, error) {
	return doObj[CustomerPortalSession](ctx, s.c, http.MethodPost, pathf("/v1/customer_portal/sessions/%s/expire", id), nil, nil, opts)
}

// ===================== Payment links =====================

// PaymentLinksService accesses /v1/payment_links.
type PaymentLinksService struct{ c *Client }

// PaymentLinkCreateParams is the body of POST /v1/payment_links (04 §4.7).
type PaymentLinkCreateParams struct {
	Params         `json:"-"`
	Amount         int64             `json:"amount"`
	Currency       string            `json:"currency"`
	Description    string            `json:"description,omitempty"`
	ExpiresAt      *time.Time        `json:"expires_at,omitempty"`
	MaxUses        int               `json:"max_uses,omitempty"`
	CustomerNotify any               `json:"customer_notify,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	// Reference is your own reference, such as an invoice number; unique among your links in
	// the environment (at most 64 printable characters, no spaces).
	Reference string `json:"reference,omitempty"`
	// AcceptPartial lets the customer pay in parts, choosing each amount, until Amount is paid.
	// Not with MaxUses.
	AcceptPartial bool `json:"accept_partial,omitempty"`
	// MinPartialAmount is the least one part may be, except the last. Needs AcceptPartial.
	MinPartialAmount int64 `json:"min_partial_amount,omitempty"`
	// ReminderDays are days after creation (at most 3, each 1-60) on which an unpaid live link
	// is e-mailed to customer_notify.email again. Needs that address.
	ReminderDays []int `json:"reminder_days,omitempty"`
	// RemindBeforeExpiry e-mails an unpaid live link again a day before ExpiresAt. Needs
	// ExpiresAt and customer_notify.email.
	RemindBeforeExpiry bool `json:"remind_before_expiry,omitempty"`
	// AmountType LinkAmountCustomerChoice lets the customer choose the amount (donations, tips,
	// fees); Amount is then the suggested amount and must lie within MinAmount and MaxAmount.
	// Not with AcceptPartial. Empty means fixed.
	AmountType PaymentLinkAmountType `json:"amount_type,omitempty"`
	// MinAmount is the least the customer may pay. customer_choice only.
	MinAmount int64 `json:"min_amount,omitempty"`
	// MaxAmount is the most the customer may pay. customer_choice only.
	MaxAmount int64 `json:"max_amount,omitempty"`
	// Presets are up to four amounts offered as buttons, within the bounds. customer_choice only.
	Presets []int64 `json:"presets,omitempty"`
	// Transfers is a split plan (1 to 10 items), passed to every payment made with the link. Links
	// whose amount varies (AcceptPartial, customer_choice) take percentages only.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`
}

// PaymentLinkUpdateParams is the body of PATCH /v1/payment_links/{id}. Nil (zero) fields are
// kept. The Clear* flags send null, which removes the value; a Clear* flag cannot be combined
// with a value for the same field. The amount, currency, methods and return_url never change.
type PaymentLinkUpdateParams struct {
	Params             `json:"-"`
	Description        *string           `json:"description,omitempty"`
	ExpiresAt          *time.Time        `json:"expires_at,omitempty"`
	MaxUses            *int              `json:"max_uses,omitempty"`
	Metadata           map[string]string `json:"metadata,omitempty"`
	CustomerNotify     any               `json:"customer_notify,omitempty"` // replaces the contacts
	Reference          *string           `json:"reference,omitempty"`
	MinPartialAmount   *int64            `json:"min_partial_amount,omitempty"`
	ReminderDays       []int             `json:"reminder_days,omitempty"`
	RemindBeforeExpiry *bool             `json:"remind_before_expiry,omitempty"`
	// MinAmount, MaxAmount and Presets change the bounds and preset amounts of a customer_choice
	// link; the suggested amount must stay within the bounds.
	MinAmount *int64  `json:"min_amount,omitempty"`
	MaxAmount *int64  `json:"max_amount,omitempty"`
	Presets   []int64 `json:"presets,omitempty"`
	// Transfers replaces the split plan for customers who continue to the payment from now on.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`

	ClearExpiresAt        bool `json:"-"` // no expiry
	ClearMaxUses          bool `json:"-"` // no use limit
	ClearCustomerNotify   bool `json:"-"` // no contacts (stops reminders)
	ClearReference        bool `json:"-"`
	ClearMinPartialAmount bool `json:"-"`
	ClearReminderDays     bool `json:"-"` // no reminders on days after creation
	ClearMinAmount        bool `json:"-"` // no lower bound
	ClearMaxAmount        bool `json:"-"` // no upper bound
	ClearPresets          bool `json:"-"` // no preset amounts
	RemoveTransfers       bool `json:"-"` // payments are no longer split
}

// MarshalJSON sends null for the Clear* flags and RemoveTransfers.
func (p PaymentLinkUpdateParams) MarshalJSON() ([]byte, error) {
	type plain PaymentLinkUpdateParams
	b, err := json.Marshal(plain(p))
	if err != nil {
		return nil, err
	}
	clears := []struct {
		on    bool
		field string
		given bool
	}{
		{p.ClearExpiresAt, "expires_at", p.ExpiresAt != nil},
		{p.ClearMaxUses, "max_uses", p.MaxUses != nil},
		{p.ClearCustomerNotify, "customer_notify", p.CustomerNotify != nil},
		{p.ClearReference, "reference", p.Reference != nil},
		{p.ClearMinPartialAmount, "min_partial_amount", p.MinPartialAmount != nil},
		{p.ClearReminderDays, "reminder_days", p.ReminderDays != nil},
		{p.ClearMinAmount, "min_amount", p.MinAmount != nil},
		{p.ClearMaxAmount, "max_amount", p.MaxAmount != nil},
		{p.ClearPresets, "presets", p.Presets != nil},
		{p.RemoveTransfers, "transfers", p.Transfers != nil},
	}
	var m map[string]json.RawMessage
	for _, c := range clears {
		if !c.on {
			continue
		}
		if c.given {
			return nil, fmt.Errorf("paymesh: give %s or clear it, not both", c.field)
		}
		if m == nil {
			if err := json.Unmarshal(b, &m); err != nil {
				return nil, err
			}
		}
		m[c.field] = json.RawMessage("null")
	}
	if m == nil {
		return b, nil
	}
	return json.Marshal(m)
}

// PaymentLinkListParams filters GET /v1/payment_links.
type PaymentLinkListParams struct {
	ListParams
	// Status is active, inactive, expired or completed. A link past its expires_at counts as
	// expired at once.
	Status    string `query:"status"`
	Reference string `query:"reference"`
	// AcceptPartial selects only links paid in parts (true) or only the others (false).
	AcceptPartial *bool      `query:"accept_partial"`
	Created       *TimeRange `query:"created"`
}

// Create creates a payment link.
func (s *PaymentLinksService) Create(ctx context.Context, params *PaymentLinkCreateParams, opts ...RequestOption) (*PaymentLink, error) {
	return doObj[PaymentLink](ctx, s.c, http.MethodPost, "/v1/payment_links", nil, params, opts)
}

// Retrieve fetches a payment link.
func (s *PaymentLinksService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*PaymentLink, error) {
	return doObj[PaymentLink](ctx, s.c, http.MethodGet, pathf("/v1/payment_links/%s", id), nil, nil, opts)
}

// List returns one page of payment links.
func (s *PaymentLinksService) List(ctx context.Context, params *PaymentLinkListParams, opts ...RequestOption) (*List[PaymentLink], error) {
	return getList[PaymentLink](ctx, s.c, "/v1/payment_links", encodeQuery(params), opts)
}

// Iter iterates over all payment links.
func (s *PaymentLinksService) Iter(ctx context.Context, params *PaymentLinkListParams, opts ...RequestOption) *Iter[PaymentLink] {
	return iterList[PaymentLink](ctx, s.c, "/v1/payment_links", encodeQuery(params), opts)
}

// Update changes a payment link that is not completed (409 otherwise). An expired link with a
// later ExpiresAt (or ClearExpiresAt) takes payments again; an inactive one needs Activate.
func (s *PaymentLinksService) Update(ctx context.Context, id string, params *PaymentLinkUpdateParams, opts ...RequestOption) (*PaymentLink, error) {
	return doObj[PaymentLink](ctx, s.c, http.MethodPatch, pathf("/v1/payment_links/%s", id), nil, params, opts)
}

// Activate lets a deactivated link take payments again (409 when it has expired or completed
// meanwhile: change ExpiresAt or MaxUses first).
func (s *PaymentLinksService) Activate(ctx context.Context, id string, opts ...RequestOption) (*PaymentLink, error) {
	return doObj[PaymentLink](ctx, s.c, http.MethodPost, pathf("/v1/payment_links/%s/activate", id), nil, nil, opts)
}

// Deactivate deactivates a payment link.
func (s *PaymentLinksService) Deactivate(ctx context.Context, id string, opts ...RequestOption) (*PaymentLink, error) {
	return doObj[PaymentLink](ctx, s.c, http.MethodPost, pathf("/v1/payment_links/%s/deactivate", id), nil, nil, opts)
}

// Send e-mails an active live link to its customer_notify.email again (at most once an hour).
func (s *PaymentLinksService) Send(ctx context.Context, id string, opts ...RequestOption) (*PaymentLink, error) {
	return doObj[PaymentLink](ctx, s.c, http.MethodPost, pathf("/v1/payment_links/%s/send", id), nil, nil, opts)
}

// ===================== Mandates =====================

// MandatesService accesses /v1/mandates.
type MandatesService struct{ c *Client }

// MandateCreateParams is the body of POST /v1/mandates (04 §4.8).
type MandateCreateParams struct {
	Params     `json:"-"`
	CustomerID string         `json:"customer_id"`
	Method     *PaymentMethod `json:"method"`
	// AmountRule: max or fixed.
	AmountRule string `json:"amount_rule"`
	MaxAmount  int64  `json:"max_amount"`
	Currency   string `json:"currency"`
	// Frequency: monthly, weekly, daily, yearly, as_presented.
	Frequency    string               `json:"frequency"`
	StartAt      *time.Time           `json:"start_at,omitempty"`
	EndAt        *time.Time           `json:"end_at,omitempty"`
	FirstPayment *MandateFirstPayment `json:"first_payment,omitempty"`
	ApproveBy    *time.Time           `json:"approve_by,omitempty"` // at most 30 days ahead; default 7 days
	ReturnURL    string               `json:"return_url,omitempty"`
	Metadata     map[string]string    `json:"metadata,omitempty"`
}

// MandateFirstPayment charges a first payment with the mandate setup.
type MandateFirstPayment struct {
	Amount int64 `json:"amount"`
}

// MandateListParams filters GET /v1/mandates.
type MandateListParams struct {
	ListParams
	CustomerID string        `query:"customer_id"`
	Status     MandateStatus `query:"status"`
}

// MandateExecutionParams is the body of POST /v1/mandates/{id}/executions.
type MandateExecutionParams struct {
	Params  `json:"-"`
	Amount  int64      `json:"amount"`
	DebitAt *time.Time `json:"debit_at,omitempty"`
	OrderID string     `json:"order_id"`
	// Transfers split this debit once it is captured.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`
}

// Create creates a mandate.
func (s *MandatesService) Create(ctx context.Context, params *MandateCreateParams, opts ...RequestOption) (*Mandate, error) {
	return doObj[Mandate](ctx, s.c, http.MethodPost, "/v1/mandates", nil, params, opts)
}

// Retrieve fetches a mandate.
func (s *MandatesService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*Mandate, error) {
	return doObj[Mandate](ctx, s.c, http.MethodGet, pathf("/v1/mandates/%s", id), nil, nil, opts)
}

// List returns one page of mandates.
func (s *MandatesService) List(ctx context.Context, params *MandateListParams, opts ...RequestOption) (*List[Mandate], error) {
	return getList[Mandate](ctx, s.c, "/v1/mandates", encodeQuery(params), opts)
}

// Iter iterates over all mandates.
func (s *MandatesService) Iter(ctx context.Context, params *MandateListParams, opts ...RequestOption) *Iter[Mandate] {
	return iterList[Mandate](ctx, s.c, "/v1/mandates", encodeQuery(params), opts)
}

// CreateExecution debits an active mandate; the result is a payment with
// MandateID set.
func (s *MandatesService) CreateExecution(ctx context.Context, id string, params *MandateExecutionParams, opts ...RequestOption) (*Payment, error) {
	return doObj[Payment](ctx, s.c, http.MethodPost, pathf("/v1/mandates/%s/executions", id), nil, params, opts)
}

// Pause pauses a mandate (where supported).
func (s *MandatesService) Pause(ctx context.Context, id string, opts ...RequestOption) (*Mandate, error) {
	return doObj[Mandate](ctx, s.c, http.MethodPost, pathf("/v1/mandates/%s/pause", id), nil, nil, opts)
}

// Resume resumes a paused mandate.
func (s *MandatesService) Resume(ctx context.Context, id string, opts ...RequestOption) (*Mandate, error) {
	return doObj[Mandate](ctx, s.c, http.MethodPost, pathf("/v1/mandates/%s/resume", id), nil, nil, opts)
}

// Revoke revokes a mandate.
func (s *MandatesService) Revoke(ctx context.Context, id string, opts ...RequestOption) (*Mandate, error) {
	return doObj[Mandate](ctx, s.c, http.MethodPost, pathf("/v1/mandates/%s/revoke", id), nil, nil, opts)
}

// ===================== Disputes =====================

// DisputesService accesses /v1/disputes.
type DisputesService struct{ c *Client }

// DisputeListParams filters GET /v1/disputes.
type DisputeListParams struct {
	ListParams
	PaymentID string        `query:"payment_id"`
	Status    DisputeStatus `query:"status"`
}

// DisputeEvidenceParams is the body of POST /v1/disputes/{id}/evidence. Files are
// uploaded first through the files API and referenced by ID.
type DisputeEvidenceParams struct {
	Params  `json:"-"`
	FileIDs []string `json:"file_ids,omitempty"`
	// FileTypes says what each file shows, by file ID (see DisputeAnswer.FileTypes).
	FileTypes map[string]string `json:"file_types,omitempty"`
	// DefenseReason is the code of one of the dispute's defence reasons, where
	// DisputeAnswer.DefenseReasons is true. String("") removes the saved one.
	DefenseReason *string `json:"defense_reason,omitempty"`
	// DocumentTypes is the provider's document type of each file, by file ID, from the
	// chosen reason's documents. Replaces the saved ones.
	DocumentTypes map[string]string `json:"document_types,omitempty"`
	Explanation   string            `json:"explanation,omitempty"`
	// Evidence holds text fields by name; nil removes a saved field.
	Evidence map[string]any `json:"evidence,omitempty"`
	// Submit sends the evidence to the provider, which is final. The default saves a draft.
	Submit *bool `json:"submit,omitempty"`
	// HandledExternally records an answer given in the provider's dashboard. Nothing is sent.
	HandledExternally bool `json:"handled_externally,omitempty"`
}

// List returns one page of disputes.
func (s *DisputesService) List(ctx context.Context, params *DisputeListParams, opts ...RequestOption) (*List[Dispute], error) {
	return getList[Dispute](ctx, s.c, "/v1/disputes", encodeQuery(params), opts)
}

// Iter iterates over all disputes.
func (s *DisputesService) Iter(ctx context.Context, params *DisputeListParams, opts ...RequestOption) *Iter[Dispute] {
	return iterList[Dispute](ctx, s.c, "/v1/disputes", encodeQuery(params), opts)
}

// Retrieve fetches a dispute.
func (s *DisputesService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*Dispute, error) {
	return doObj[Dispute](ctx, s.c, http.MethodGet, pathf("/v1/disputes/%s", id), nil, nil, opts)
}

// SubmitEvidence saves dispute evidence and, with Submit, sends it to the provider. With many
// files that can take up to 90 seconds.
func (s *DisputesService) SubmitEvidence(ctx context.Context, id string, params *DisputeEvidenceParams, opts ...RequestOption) (*Dispute, error) {
	return doObj[Dispute](ctx, s.c, http.MethodPost, pathf("/v1/disputes/%s/evidence", id), nil, params, opts)
}

// ListDefenseReasons lists the defence reasons the provider offers for a dispute, where
// DisputeAnswer.DefenseReasons is true (Adyen). Other providers answer
// capability_not_supported. The list comes from the provider on each call.
func (s *DisputesService) ListDefenseReasons(ctx context.Context, id string, opts ...RequestOption) (*List[DisputeDefenseReason], error) {
	return getList[DisputeDefenseReason](ctx, s.c, pathf("/v1/disputes/%s/defense_reasons", id), nil, opts)
}

// Accept concedes a dispute at the provider. This cannot be undone.
func (s *DisputesService) Accept(ctx context.Context, id string, opts ...RequestOption) (*Dispute, error) {
	return doObj[Dispute](ctx, s.c, http.MethodPost, pathf("/v1/disputes/%s/accept", id), nil, nil, opts)
}

// RecordAccepted records a dispute that was accepted in the provider's dashboard. Nothing is sent.
func (s *DisputesService) RecordAccepted(ctx context.Context, id string, opts ...RequestOption) (*Dispute, error) {
	return doObj[Dispute](ctx, s.c, http.MethodPost, pathf("/v1/disputes/%s/accept", id), nil, map[string]bool{"handled_externally": true}, opts)
}

// ===================== Events =====================

// EventsService accesses /v1/events.
type EventsService struct{ c *Client }

// EventListParams filters GET /v1/events.
type EventListParams struct {
	ListParams
	// Type filters by event type, e.g. "payment.succeeded".
	Type    string     `query:"type"`
	Created *TimeRange `query:"created"`
}

// List returns one page of events (retained 30 days by default).
func (s *EventsService) List(ctx context.Context, params *EventListParams, opts ...RequestOption) (*List[Event], error) {
	return getList[Event](ctx, s.c, "/v1/events", encodeQuery(params), opts)
}

// Iter iterates over all events matching params.
func (s *EventsService) Iter(ctx context.Context, params *EventListParams, opts ...RequestOption) *Iter[Event] {
	return iterList[Event](ctx, s.c, "/v1/events", encodeQuery(params), opts)
}

// Retrieve fetches an event.
func (s *EventsService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*Event, error) {
	return doObj[Event](ctx, s.c, http.MethodGet, pathf("/v1/events/%s", id), nil, nil, opts)
}

// ===================== Plans and subscriptions =====================

// PlansService accesses /v1/plans.
type PlansService struct{ c *Client }

// PlanCreateParams is the body of POST /v1/plans.
type PlanCreateParams struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Amount      int64  `json:"amount"`
	Currency    string `json:"currency"`
	// Frequency: daily, weekly, monthly, quarterly, half_yearly, yearly. A daily plan paid by UPI uses an
	// as_presented mandate.
	Frequency string            `json:"frequency"`
	TrialDays int               `json:"trial_days,omitempty"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

// PlanUpdateParams is the body of PATCH /v1/plans/{id}. The price of a plan never changes.
type PlanUpdateParams struct {
	Name        *string           `json:"name,omitempty"`
	Description *string           `json:"description,omitempty"`
	Active      *bool             `json:"active,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// PlanListParams filters GET /v1/plans.
type PlanListParams struct {
	ListParams
	Active *bool `query:"active"`
}

// Create creates a plan.
func (s *PlansService) Create(ctx context.Context, params *PlanCreateParams, opts ...RequestOption) (*Plan, error) {
	return doObj[Plan](ctx, s.c, http.MethodPost, "/v1/plans", nil, params, opts)
}

// Retrieve fetches a plan.
func (s *PlansService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*Plan, error) {
	return doObj[Plan](ctx, s.c, http.MethodGet, pathf("/v1/plans/%s", id), nil, nil, opts)
}

// Update changes a plan.
func (s *PlansService) Update(ctx context.Context, id string, params *PlanUpdateParams, opts ...RequestOption) (*Plan, error) {
	return doObj[Plan](ctx, s.c, http.MethodPatch, pathf("/v1/plans/%s", id), nil, params, opts)
}

// List returns one page of plans.
func (s *PlansService) List(ctx context.Context, params *PlanListParams, opts ...RequestOption) (*List[Plan], error) {
	return getList[Plan](ctx, s.c, "/v1/plans", encodeQuery(params), opts)
}

// CouponsService accesses /v1/coupons.
type CouponsService struct{ c *Client }

// CouponCreateParams is the body of POST /v1/coupons. Give PercentOff, or AmountOff with Currency.
// The terms never change.
type CouponCreateParams struct {
	Code string `json:"code,omitempty"` // what a customer types; stored in capitals
	Name string `json:"name"`
	// PercentOff is in basis points: 1000 is 10%.
	PercentOff int    `json:"percent_off,omitempty"`
	AmountOff  int64  `json:"amount_off,omitempty"`
	Currency   string `json:"currency,omitempty"`
	// Duration: CouponOnce, CouponRepeating (DurationPeriods payments) or CouponForever.
	Duration        string            `json:"duration"`
	DurationPeriods int               `json:"duration_periods,omitempty"`
	MaxRedemptions  int               `json:"max_redemptions,omitempty"`
	RedeemBy        *time.Time        `json:"redeem_by,omitempty"`
	AppliesTo       []string          `json:"applies_to,omitempty"` // nil: subscriptions only; payment_pages needs a Code
	Metadata        map[string]string `json:"metadata,omitempty"`
}

// Coupon durations.
const (
	CouponOnce      = "once"
	CouponRepeating = "repeating"
	CouponForever   = "forever"
)

// Where a coupon can be used (Coupon.AppliesTo). Customers type the code of a payment_pages coupon
// on payment pages with AllowCoupons.
const (
	CouponAppliesToSubscriptions = "subscriptions"
	CouponAppliesToPaymentPages  = "payment_pages"
)

// CouponUpdateParams is the body of PATCH /v1/coupons/{id}. Active false stops new redemptions.
type CouponUpdateParams struct {
	Name      *string           `json:"name,omitempty"`
	Active    *bool             `json:"active,omitempty"`
	AppliesTo []string          `json:"applies_to,omitempty"` // replaces the list; payment_pages needs a code
	Metadata  map[string]string `json:"metadata,omitempty"`
}

// CouponListParams filters GET /v1/coupons.
type CouponListParams struct {
	ListParams
	Active *bool  `query:"active"`
	Code   string `query:"code"`
}

// Create creates a coupon.
func (s *CouponsService) Create(ctx context.Context, params *CouponCreateParams, opts ...RequestOption) (*Coupon, error) {
	return doObj[Coupon](ctx, s.c, http.MethodPost, "/v1/coupons", nil, params, opts)
}

// Retrieve fetches a coupon.
func (s *CouponsService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*Coupon, error) {
	return doObj[Coupon](ctx, s.c, http.MethodGet, pathf("/v1/coupons/%s", id), nil, nil, opts)
}

// Update changes the name, active or metadata of a coupon.
func (s *CouponsService) Update(ctx context.Context, id string, params *CouponUpdateParams, opts ...RequestOption) (*Coupon, error) {
	return doObj[Coupon](ctx, s.c, http.MethodPatch, pathf("/v1/coupons/%s", id), nil, params, opts)
}

// List returns one page of coupons.
func (s *CouponsService) List(ctx context.Context, params *CouponListParams, opts ...RequestOption) (*List[Coupon], error) {
	return getList[Coupon](ctx, s.c, "/v1/coupons", encodeQuery(params), opts)
}

// Iter iterates over all coupons.
func (s *CouponsService) Iter(ctx context.Context, params *CouponListParams, opts ...RequestOption) *Iter[Coupon] {
	return iterList[Coupon](ctx, s.c, "/v1/coupons", encodeQuery(params), opts)
}

// SubscriptionsService accesses /v1/subscriptions.
type SubscriptionsService struct{ c *Client }

// SubscriptionCreateParams is the body of POST /v1/subscriptions. Give Method to ask the customer
// for a new mandate, or MandateID.
type SubscriptionCreateParams struct {
	CustomerID     string            `json:"customer_id"`
	PlanID         string            `json:"plan_id"`
	Method         *PaymentMethod    `json:"method,omitempty"`
	MandateID      string            `json:"mandate_id,omitempty"`
	MaxAmount      int64             `json:"max_amount,omitempty"`
	ConnectionID   string            `json:"connection_id,omitempty"`
	ReturnURL      string            `json:"return_url,omitempty"`
	StartAt        *time.Time        `json:"start_at,omitempty"`
	TotalCycles    int               `json:"total_cycles,omitempty"`
	NotifyCustomer bool              `json:"notify_customer,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	Coupon         string            `json:"coupon,omitempty"` // id or code
	// Transfers split every payment once it is captured. Percentages only.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`
}

// SubscriptionUpdateParams is the body of PATCH /v1/subscriptions/{id}. A new plan applies from
// the next billing date.
type SubscriptionUpdateParams struct {
	// CancelAtPeriodEnd takes back a planned cancellation when it points to false.
	CancelAtPeriodEnd *bool             `json:"cancel_at_period_end,omitempty"`
	PlanID            string            `json:"plan_id,omitempty"`
	TotalCycles       int               `json:"total_cycles,omitempty"`
	Metadata          map[string]string `json:"metadata,omitempty"`
	// Proration, only with PlanID: ProrationNone (default) or ProrationNextPayment, which adds the
	// price difference for the rest of the period to the next payment.
	Proration Proration `json:"proration,omitempty"`
	// Coupon (id or code) replaces the coupon from the next payment; RemoveCoupon takes it away.
	Coupon       string `json:"coupon,omitempty"`
	RemoveCoupon bool   `json:"-"`
	// Transfers replaces the split plan for payments that start from now on; RemoveTransfers ends it.
	Transfers       []TransferPlanItem `json:"transfers,omitempty"`
	RemoveTransfers bool               `json:"-"`
}

// MarshalJSON sends null for RemoveCoupon and RemoveTransfers.
func (p SubscriptionUpdateParams) MarshalJSON() ([]byte, error) {
	type plain SubscriptionUpdateParams
	if p.RemoveCoupon && p.Coupon != "" {
		return nil, errors.New("paymesh: give Coupon or RemoveCoupon, not both")
	}
	if p.RemoveTransfers && len(p.Transfers) > 0 {
		return nil, errors.New("paymesh: give Transfers or RemoveTransfers, not both")
	}
	set := map[string]string{}
	if p.RemoveCoupon {
		set["coupon"] = "null"
	}
	if p.RemoveTransfers {
		set["transfers"] = "null"
	} else if p.Transfers != nil && len(p.Transfers) == 0 {
		set["transfers"] = "[]"
	}
	return marshalWith(plain(p), set)
}

// Proration says what a change of plan does to the running period.
type Proration string

const (
	ProrationNone        Proration = "none"
	ProrationNextPayment Proration = "next_payment"
)

// SubscriptionListParams filters GET /v1/subscriptions.
type SubscriptionListParams struct {
	ListParams
	CustomerID string `query:"customer_id"`
	PlanID     string `query:"plan_id"`
	MandateID  string `query:"mandate_id"`
	Status     string `query:"status"`
}

// SubscriptionCancelParams is the body of POST /v1/subscriptions/{id}/cancel.
type SubscriptionCancelParams struct {
	AtPeriodEnd bool   `json:"at_period_end,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// SubscriptionMandateChangeParams is the body of POST /v1/subscriptions/{id}/mandate_change. Give
// either MandateID or Method.
type SubscriptionMandateChangeParams struct {
	Params `json:"-"`
	// MandateID is an existing mandate of the customer (mdt_...).
	MandateID string `json:"mandate_id,omitempty"`
	// Method asks the customer to approve a new mandate. MaxAmount, ConnectionID and ReturnURL
	// go only with Method; MaxAmount defaults to the amount of the subscription.
	Method       *PaymentMethod `json:"method,omitempty"`
	MaxAmount    int64          `json:"max_amount,omitempty"`
	ConnectionID string         `json:"connection_id,omitempty"`
	ReturnURL    string         `json:"return_url,omitempty"`
}

// Create subscribes a customer to a plan.
func (s *SubscriptionsService) Create(ctx context.Context, params *SubscriptionCreateParams, opts ...RequestOption) (*Subscription, error) {
	return doObj[Subscription](ctx, s.c, http.MethodPost, "/v1/subscriptions", nil, params, opts)
}

// Retrieve fetches a subscription.
func (s *SubscriptionsService) Retrieve(ctx context.Context, id string, opts ...RequestOption) (*Subscription, error) {
	return doObj[Subscription](ctx, s.c, http.MethodGet, pathf("/v1/subscriptions/%s", id), nil, nil, opts)
}

// Update changes a subscription.
func (s *SubscriptionsService) Update(ctx context.Context, id string, params *SubscriptionUpdateParams, opts ...RequestOption) (*Subscription, error) {
	return doObj[Subscription](ctx, s.c, http.MethodPatch, pathf("/v1/subscriptions/%s", id), nil, params, opts)
}

// PreviewPlanChange shows what a change to another plan with ProrationNextPayment would add to the
// next payment. It changes nothing.
func (s *SubscriptionsService) PreviewPlanChange(ctx context.Context, id, planID string, opts ...RequestOption) (*PlanChangePreview, error) {
	return doObj[PlanChangePreview](ctx, s.c, http.MethodGet, pathf("/v1/subscriptions/%s/plan_change_preview", id), url.Values{"plan_id": {planID}}, nil, opts)
}

// List returns one page of subscriptions.
func (s *SubscriptionsService) List(ctx context.Context, params *SubscriptionListParams, opts ...RequestOption) (*List[Subscription], error) {
	return getList[Subscription](ctx, s.c, "/v1/subscriptions", encodeQuery(params), opts)
}

// Iter iterates over all subscriptions.
func (s *SubscriptionsService) Iter(ctx context.Context, params *SubscriptionListParams, opts ...RequestOption) *Iter[Subscription] {
	return iterList[Subscription](ctx, s.c, "/v1/subscriptions", encodeQuery(params), opts)
}

// Cancel cancels a subscription, now or on its next billing date.
func (s *SubscriptionsService) Cancel(ctx context.Context, id string, params *SubscriptionCancelParams, opts ...RequestOption) (*Subscription, error) {
	if params == nil {
		params = &SubscriptionCancelParams{}
	}
	return doObj[Subscription](ctx, s.c, http.MethodPost, pathf("/v1/subscriptions/%s/cancel", id), nil, params, opts)
}

// ListCharges returns one page of the billed periods of a subscription.
func (s *SubscriptionsService) ListCharges(ctx context.Context, id string, params *ListParams, opts ...RequestOption) (*List[SubscriptionCharge], error) {
	return getList[SubscriptionCharge](ctx, s.c, pathf("/v1/subscriptions/%s/charges", id), encodeQuery(params), opts)
}

// Pause pauses a subscription.
func (s *SubscriptionsService) Pause(ctx context.Context, id string, opts ...RequestOption) (*Subscription, error) {
	return doObj[Subscription](ctx, s.c, http.MethodPost, pathf("/v1/subscriptions/%s/pause", id), nil, nil, opts)
}

// Resume resumes a paused subscription.
func (s *SubscriptionsService) Resume(ctx context.Context, id string, opts ...RequestOption) (*Subscription, error) {
	return doObj[Subscription](ctx, s.c, http.MethodPost, pathf("/v1/subscriptions/%s/resume", id), nil, nil, opts)
}

// BillNow bills the next period or retry now (test mode).
func (s *SubscriptionsService) BillNow(ctx context.Context, id string, opts ...RequestOption) (*Subscription, error) {
	return doObj[Subscription](ctx, s.c, http.MethodPost, pathf("/v1/subscriptions/%s/bill_now", id), nil, nil, opts)
}

// ChangeMandate moves a subscription to another mandate of the customer, or asks the customer
// to approve a new one. The subscription debits its current mandate until the new one is active.
func (s *SubscriptionsService) ChangeMandate(ctx context.Context, id string, params *SubscriptionMandateChangeParams, opts ...RequestOption) (*Subscription, error) {
	return doObj[Subscription](ctx, s.c, http.MethodPost, pathf("/v1/subscriptions/%s/mandate_change", id), nil, params, opts)
}

// SubscriptionCreditRefundParams is the body of RefundCredit. Amount nil refunds all the credit left.
type SubscriptionCreditRefundParams struct {
	Amount *int64 `json:"amount,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// RefundCredit refunds the credit a cancelled or completed subscription had left from its paid
// charges, newest first. The refunds count toward the key's refund limits.
func (s *SubscriptionsService) RefundCredit(ctx context.Context, id string, params *SubscriptionCreditRefundParams, opts ...RequestOption) (*SubscriptionCreditRefund, error) {
	if params == nil {
		params = &SubscriptionCreditRefundParams{}
	}
	return doObj[SubscriptionCreditRefund](ctx, s.c, http.MethodPost, pathf("/v1/subscriptions/%s/refund_credit", id), nil, params, opts)
}

// CancelMandateChange drops a waiting mandate move; the subscription stays on its mandate.
func (s *SubscriptionsService) CancelMandateChange(ctx context.Context, id string, opts ...RequestOption) (*Subscription, error) {
	return doObj[Subscription](ctx, s.c, http.MethodPost, pathf("/v1/subscriptions/%s/mandate_change/cancel", id), nil, nil, opts)
}

// RetryCharge debits an unpaid charge again.
func (s *SubscriptionsService) RetryCharge(ctx context.Context, id, chargeID string, opts ...RequestOption) (*SubscriptionCharge, error) {
	return doObj[SubscriptionCharge](ctx, s.c, http.MethodPost, pathf("/v1/subscriptions/%s/charges/%s/retry", id, chargeID), nil, nil, opts)
}

// VoidCharge gives up an unpaid charge, or records that it was paid another way.
func (s *SubscriptionsService) VoidCharge(ctx context.Context, id, chargeID string, opts ...RequestOption) (*SubscriptionCharge, error) {
	return doObj[SubscriptionCharge](ctx, s.c, http.MethodPost, pathf("/v1/subscriptions/%s/charges/%s/void", id, chargeID), nil, nil, opts)
}

// ===================== Invoices =====================

// InvoicesService accesses tax invoices and credit notes. Prices include tax.
type InvoicesService struct{ c *Client }

// InvoiceLineParams is one line of InvoiceCreateParams. Amount includes tax.
type InvoiceLineParams struct {
	Description string `json:"description"`
	Code        string `json:"code,omitempty"`
	Quantity    int64  `json:"quantity,omitempty"`
	Unit        string `json:"unit,omitempty"`
	Amount      int64  `json:"amount"`
	// TaxRate in basis points (1800 is 18%); nil takes the account's rate.
	TaxRate *int `json:"tax_rate,omitempty"`
}

// InvoiceCreateParams is the body of POST /v1/payments/{id}/invoice. Everything is optional:
// what is not sent comes from the customer and the payment.
type InvoiceCreateParams struct {
	Params `json:"-"`
	Buyer  *InvoiceParty `json:"buyer,omitempty"`
	// Lines must add up to the amount captured.
	Lines []InvoiceLineParams `json:"lines,omitempty"`
	// PlaceOfSupply (India): a state name, ISO or GST code, or "96" for other countries.
	PlaceOfSupply string `json:"place_of_supply,omitempty"`
	Note          string `json:"note,omitempty"`
}

// InvoiceListParams filters GET /v1/invoices.
type InvoiceListParams struct {
	ListParams
	PaymentID  string `query:"payment_id"`
	CustomerID string `query:"customer_id"`
	// InvoiceID lists the credit notes of an invoice.
	InvoiceID string `query:"invoice_id"`
	// Number finds the document with this number, such as INV-2627-00012.
	Number  string     `query:"number"`
	Kind    string     `query:"kind"`
	Status  string     `query:"status"`
	Created *TimeRange `query:"created"`
	// Expand, e.g. []string{"customer_pii"} (scope customers:read_pii) unmasks the buyer.
	Expand []string `query:"expand"`
}

// InvoiceRetrieveParams are query params for GET /v1/invoices/{id}.
type InvoiceRetrieveParams struct {
	// Expand, e.g. []string{"customer_pii"} (scope customers:read_pii) unmasks the buyer.
	Expand []string `query:"expand"`
}

// CreditNoteCreateParams is the body of POST /v1/invoices/{id}/credit_notes.
type CreditNoteCreateParams struct {
	Params `json:"-"`
	// Amount includes tax; at most what is left of the invoice.
	Amount int64  `json:"amount"`
	Reason string `json:"reason"`
}

// Create issues the invoice of a succeeded payment now. params may be nil.
func (s *InvoicesService) Create(ctx context.Context, paymentID string, params *InvoiceCreateParams, opts ...RequestOption) (*Invoice, error) {
	if params == nil {
		params = &InvoiceCreateParams{}
	}
	return doObj[Invoice](ctx, s.c, http.MethodPost, pathf("/v1/payments/%s/invoice", paymentID), nil, params, opts)
}

// Retrieve fetches an invoice or credit note. params may be nil.
func (s *InvoicesService) Retrieve(ctx context.Context, id string, params *InvoiceRetrieveParams, opts ...RequestOption) (*Invoice, error) {
	return doObj[Invoice](ctx, s.c, http.MethodGet, pathf("/v1/invoices/%s", id), encodeQuery(params), nil, opts)
}

// List returns one page of invoices and credit notes.
func (s *InvoicesService) List(ctx context.Context, params *InvoiceListParams, opts ...RequestOption) (*List[Invoice], error) {
	return getList[Invoice](ctx, s.c, "/v1/invoices", encodeQuery(params), opts)
}

// Iter iterates over all invoices and credit notes matching params.
func (s *InvoicesService) Iter(ctx context.Context, params *InvoiceListParams, opts ...RequestOption) *Iter[Invoice] {
	return iterList[Invoice](ctx, s.c, "/v1/invoices", encodeQuery(params), opts)
}

// CreateCreditNote issues a credit note for money returned outside PayMesh. Refunds get theirs
// automatically.
func (s *InvoicesService) CreateCreditNote(ctx context.Context, id string, params *CreditNoteCreateParams, opts ...RequestOption) (*Invoice, error) {
	return doObj[Invoice](ctx, s.c, http.MethodPost, pathf("/v1/invoices/%s/credit_notes", id), nil, params, opts)
}
