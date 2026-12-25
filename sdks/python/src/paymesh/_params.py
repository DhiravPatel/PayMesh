"""Typed keyword arguments accepted by resource methods.

Every ``*Params`` TypedDict also accepts the request options of :class:`RequestOptions`
(``idempotency_key``, ``paymesh_version``, ``timeout``, ``tenant``, ``extra_headers``,
``max_retries``); they are sent as headers / client settings, never in the body or query.
Nested objects are typed loosely (``Mapping[str, Any]``) on purpose: the API rejects unknown
fields server-side with ``unknown_field``.
"""

from __future__ import annotations

from datetime import datetime
from typing import Any, Mapping, Optional, Sequence, TypedDict, Union

Timestamp = Union[str, int, datetime]
"""RFC 3339 string, unix seconds, or ``datetime`` (serialised as RFC 3339 UTC)."""

RangeFilter = Mapping[str, Any]
"""Range filter such as ``{"gte": "2026-12-01T00:00:00Z", "lt": ...}`` → ``created[gte]=...``."""


class RequestOptions(TypedDict, total=False):
    idempotency_key: str
    """Idempotency-Key for mutating calls. Generated (UUID v4) when omitted."""
    paymesh_version: str
    """Overrides the client's ``PayMesh-Version`` for this call."""
    timeout: float
    """Seconds. Defaults: 10 s for reads, 30 s for mutating calls."""
    tenant: str
    """``PayMesh-Tenant`` (platform act-as, scope ``platform:act_as``)."""
    extra_headers: Mapping[str, str]
    max_retries: int


class ListParams(RequestOptions, total=False):
    limit: int
    starting_after: str
    created: RangeFilter


class RetrieveParams(RequestOptions, total=False):
    expand: Sequence[str]


# ---------------------------------------------------------------------------- payments


class _TransferPlanItemParamRequired(TypedDict):
    recipient_id: str


class TransferPlanItemParam(_TransferPlanItemParamRequired, total=False):
    """One transfer of a split plan (``transfers`` on payments, checkout sessions, payment links,
    payment pages, subscriptions and mandate executions), made once the payment is captured. Give
    either ``amount`` or ``percent``."""

    #: Minor units.
    amount: int
    #: Of the captured amount (0.01 to 100, at most two decimals), rounded down to the minor unit.
    #: The only choice for payments whose amount varies (subscriptions, payment pages, and links
    #: paid in parts or at the customer's choice). Sent as a JSON number.
    percent: float
    on_hold: bool
    #: With ``on_hold``, the transfer is released this many days after it is made (0 to 365);
    #: 0 holds it until released.
    hold_days: int
    #: Up to 255 characters; copied to the transfer.
    description: str


class UpiOptionsParam(TypedDict, total=False):
    flow: str
    vpa: str


class PaymentMethodParam(TypedDict, total=False):
    """``{"type": "upi", "upi": {"flow": "intent"}}`` and friends (04 §4.3.2)."""

    type: str
    upi: UpiOptionsParam
    card: Mapping[str, Any]
    netbanking: Mapping[str, Any]
    wallet: Mapping[str, Any]
    emi: Mapping[str, Any]
    bnpl: Mapping[str, Any]
    bank_transfer: Mapping[str, Any]


class CustomerRefParam(TypedDict, total=False):
    id: str
    name: str
    email: str
    phone: str
    reference: str


class _PaymentCreateRequired(TypedDict):
    amount: int
    currency: str
    order_id: str


class PaymentCreateParams(_PaymentCreateRequired, RequestOptions, total=False):
    payment_method: Union[str, PaymentMethodParam, Mapping[str, Any]]
    capture_method: str
    customer: Union[CustomerRefParam, Mapping[str, Any]]
    description: str
    return_url: str
    cancel_url: str
    confirm: bool
    routing: Mapping[str, Any]
    expires_in: int
    statement_descriptor: str
    billing_address: Mapping[str, Any]
    shipping_address: Mapping[str, Any]
    browser_info: Mapping[str, Any]
    mandate: Mapping[str, Any]
    setup_future_usage: str
    off_session: bool
    metadata: Mapping[str, str]
    #: A split plan (1 to 10 items): PayMesh makes these transfers once the payment is captured.
    #: The payment is then captured at the recipients' connection.
    transfers: Sequence[TransferPlanItemParam]


class PaymentListParams(ListParams, total=False):
    status: str
    order_id: str
    customer_id: str
    provider: str
    connection_id: str
    payment_method_type: str
    payment_link_id: str
    #: Payments made with this UPI QR code.
    qr_code_id: str
    #: Credits to this virtual account.
    virtual_account_id: str
    currency: str
    amount: RangeFilter
    outcome_uncertain: bool
    expand: Sequence[str]


class PaymentConfirmParams(RequestOptions, total=False):
    payment_method: Union[str, PaymentMethodParam, Mapping[str, Any]]
    return_url: str
    browser_info: Mapping[str, Any]


class PaymentCaptureParams(RequestOptions, total=False):
    amount: int


class PaymentCancelParams(RequestOptions, total=False):
    reason: str


class _PaymentReviewRequired(TypedDict):
    decision: str


class PaymentReviewParams(_PaymentReviewRequired, RequestOptions, total=False):
    pass


# ---------------------------------------------------------------------------- checkout


class _CheckoutSessionCreateRequired(TypedDict):
    amount: int
    currency: str
    order_id: str


class CheckoutSessionCreateParams(_CheckoutSessionCreateRequired, RequestOptions, total=False):
    allowed_methods: Sequence[str]
    method_order: Sequence[str]
    customer: Mapping[str, Any]
    return_url: str
    ui: Mapping[str, Any]
    expires_in: int
    metadata: Mapping[str, str]
    #: A split plan (1 to 10 items) for the session's payment.
    transfers: Sequence[TransferPlanItemParam]


# ---------------------------------------------------------------------------- refunds


class _RefundCreateRequired(TypedDict):
    payment_id: str


class RefundCreateParams(_RefundCreateRequired, RequestOptions, total=False):
    provider_payment_id: str
    amount: int
    reason: str
    speed: str
    refund_reference: str
    metadata: Mapping[str, str]
    #: Take the payment's transfers back in proportion to this refund once it has succeeded (all
    #: that is left of them when it completes the payment's refunds and every one asked for it). Needs ``payments:write`` as well
    #: as ``refunds:write``. Follow it with ``refunds.transfer_reversal(id)``.
    reverse_transfers: bool


class RefundListParams(ListParams, total=False):
    payment_id: str
    status: str


# ---------------------------------------------------------------------------- customers


class CustomerCreateParams(RequestOptions, total=False):
    name: str
    email: str
    phone: str
    tax_id: str
    address: Mapping[str, Any]
    """For invoices. An empty mapping removes it."""
    reference: str
    metadata: Mapping[str, str]


CustomerUpdateParams = CustomerCreateParams


class _CustomerPortalSessionCreateRequired(TypedDict):
    customer: str
    """``cus_`` ID."""


class CustomerPortalSessionCreateParams(_CustomerPortalSessionCreateRequired, RequestOptions, total=False):
    return_url: str
    """Where the page's "Return" button leads; https, on one of the account's return URL domains."""
    expires_in: int
    """Seconds the link works: 300 to 86400 (default 3600)."""
    allow_details_update: bool
    """Let the customer change their name, e-mail, phone, tax number and address on the page."""


class _CustomerPortalSessionListRequired(TypedDict):
    customer: str


class CustomerPortalSessionListParams(_CustomerPortalSessionListRequired, ListParams, total=False):
    status: str
    """``open``: only the links that still work."""


class CustomerRetrieveParams(RetrieveParams, total=False):
    pass


class CustomerListParams(ListParams, total=False):
    email: str
    reference: str


# ---------------------------------------------------------------------------- payment links


class _PaymentLinkCreateRequired(TypedDict):
    amount: int
    currency: str


class CustomerNotifyParam(TypedDict, total=False):
    """Contacts of a payment link. A live link is e-mailed to ``email``; ``phone`` is only stored."""

    email: str
    phone: str


class PaymentLinkCreateParams(_PaymentLinkCreateRequired, RequestOptions, total=False):
    description: str
    expires_at: Timestamp
    #: Not with ``accept_partial``.
    max_uses: int
    customer_notify: Union[CustomerNotifyParam, Mapping[str, Any]]
    allowed_methods: Sequence[str]
    return_url: str
    metadata: Mapping[str, str]
    #: Your own reference, such as an invoice number; unique among your links.
    reference: str
    #: The customer chooses how much to pay, until ``amount`` is paid.
    accept_partial: bool
    #: The least one part may be, except the last. Needs ``accept_partial``.
    min_partial_amount: int
    #: Up to 3 days (1 to 60) after creation on which an unpaid live link is e-mailed again.
    #: Needs ``customer_notify.email``.
    reminder_days: Sequence[int]
    #: E-mail an unpaid live link again a day before ``expires_at``.
    remind_before_expiry: bool
    #: ``customer_choice`` lets the customer choose the amount; ``amount`` is then the suggested
    #: amount, within the bounds. Not with ``accept_partial``. Default ``fixed``.
    amount_type: str
    #: customer_choice only. The least the customer may pay.
    min_amount: int
    #: customer_choice only. The most the customer may pay.
    max_amount: int
    #: customer_choice only. Up to four amounts offered as buttons, within the bounds.
    presets: Sequence[int]
    #: A split plan (1 to 10 items), passed to every payment made with the link. Links whose
    #: amount varies (``accept_partial``, ``customer_choice``) take percentages only.
    transfers: Sequence[TransferPlanItemParam]


class PaymentLinkUpdateParams(RequestOptions, total=False):
    """Absent fields are kept; ``None`` clears the ``Optional`` ones (sent as JSON ``null``)."""

    description: str
    #: ``None`` removes the expiry.
    expires_at: Optional[Timestamp]
    max_uses: Optional[int]
    metadata: Mapping[str, str]
    #: Replaces the contacts; ``None`` removes them.
    customer_notify: Optional[Union[CustomerNotifyParam, Mapping[str, Any]]]
    reference: Optional[str]
    min_partial_amount: Optional[int]
    reminder_days: Optional[Sequence[int]]
    remind_before_expiry: bool
    #: customer_choice links only; the suggested amount must stay within the bounds.
    min_amount: Optional[int]
    max_amount: Optional[int]
    presets: Optional[Sequence[int]]
    #: Replaces the split plan for customers who continue to the payment from now on; ``None`` ends it.
    transfers: Optional[Sequence[TransferPlanItemParam]]


class PaymentLinkListParams(ListParams, total=False):
    #: ``active``, ``inactive``, ``expired`` or ``completed``.
    status: str
    reference: str
    #: Only links paid in parts (``True``) or only the others (``False``).
    accept_partial: bool


# ---------------------------------------------------------------------------- payment pages


class _PaymentPageCreateRequired(TypedDict):
    title: str
    currency: str
    #: 1 to 20 items, such as ``{"name": "Ticket", "amount": 50000, "max_quantity": 5, "stock": 200}``.
    #: Also ``description``, ``required`` and, for ``"amount_type": "customer_choice"``,
    #: ``min_amount`` and ``max_amount``. Without a ``stock`` there is no limit.
    #: ``transfers`` (percentages only) split what is paid for the item in place of the page's; on an
    #: update, an item sent without them keeps its plan and ``None`` ends it.
    items: Sequence[Mapping[str, Any]]


class PaymentPageCreateParams(_PaymentPageCreateRequired, RequestOptions, total=False):
    #: Plain text; each line is a paragraph.
    description: str
    #: The end of the page's address, ``/page/{slug}``; a random one without it.
    slug: str
    #: ``name``, ``email`` and ``phone``, each ``required``, ``optional`` or ``off``; one left out
    #: is ``off``. Without it: name and e-mail required, phone optional.
    customer_fields: Mapping[str, str]
    #: Up to 10 of your own questions, such as ``{"key": "size", "label": "Size", "type": "select",
    #: "required": True, "options": ["S", "M"]}``.
    fields: Sequence[Mapping[str, Any]]
    button_text: str
    #: Shown after the payment.
    success_message: str
    #: ``#RRGGBB``.
    theme_color: str
    #: Ask for a discount code: the account's coupons whose ``applies_to`` lists ``payment_pages``.
    allow_coupons: bool
    allowed_methods: Sequence[str]
    return_url: str
    metadata: Mapping[str, str]
    #: After this the page takes no payments.
    expires_at: Timestamp
    #: Splits every order's payment once it is captured. Percentages only.
    transfers: Sequence[TransferPlanItemParam]


class PaymentPageUpdateParams(RequestOptions, total=False):
    """Absent fields are kept, ``""`` clears an optional text and ``None`` clears ``expires_at`` or
    ``transfers``."""

    title: str
    description: str
    slug: str
    #: Replaces the whole list: an item sent with its ``id`` keeps its sales, one without is new,
    #: and one left out is no longer offered. ``"stock": None`` is no limit. Do not send ``sold``.
    items: Sequence[Mapping[str, Any]]
    #: Replaces all three.
    customer_fields: Mapping[str, str]
    #: Replaces the whole list; ``[]`` removes every question.
    fields: Sequence[Mapping[str, Any]]
    button_text: str
    success_message: str
    theme_color: str
    #: ``False`` stops asking for a discount code.
    allow_coupons: bool
    #: ``[]`` allows every method.
    allowed_methods: Sequence[str]
    return_url: str
    metadata: Mapping[str, str]
    #: ``None`` removes the expiry.
    expires_at: Optional[Timestamp]
    #: Replaces the split plan for orders that continue to the payment from now on; ``None`` ends it.
    transfers: Optional[Sequence[TransferPlanItemParam]]


class PaymentPageListParams(ListParams, total=False):
    #: ``active``, ``inactive`` or ``expired``.
    status: str


class PaymentPageOrderRestockLineParam(TypedDict):
    item_id: str
    #: At most the line's ``quantity`` minus its ``restocked``.
    quantity: int


class PaymentPageOrderRestockParams(RequestOptions, total=False):
    #: Without it, everything of the order that is not back in stock yet goes back.
    lines: Sequence[PaymentPageOrderRestockLineParam]


class PaymentPageOrderListParams(ListParams, total=False):
    payment_page_id: str
    #: The order this payment paid.
    payment_id: str
    #: ``open`` or ``paid``.
    status: str
    expand: Sequence[str]


# ---------------------------------------------------------------------------- batches


class _BatchCreateRequired(TypedDict):
    #: ``payment_links`` or ``refunds``.
    type: str
    #: Up to 1,000, 256 KiB in all. For ``payment_links`` what ``payment_links.create`` takes; for ``refunds``
    #: ``payment_id`` or ``order_id``, and optionally ``amount``, ``reason``, ``speed``,
    #: ``currency``, ``refund_reference``, ``metadata`` and ``reverse_transfers``.
    rows: Sequence[Mapping[str, Any]]


class BatchCreateParams(_BatchCreateRequired, RequestOptions, total=False):
    #: To find the batch again, such as the name of the spreadsheet.
    name: str


class BatchListParams(ListParams, total=False):
    type: str
    #: ``pending``, ``running``, ``completed`` or ``cancelled``.
    status: str


class BatchRowListParams(ListParams, total=False):
    #: ``pending``, ``created``, ``failed`` or ``skipped``.
    status: str


# ---------------------------------------------------------------------------- QR codes


class _QRCodeCreateRequired(TypedDict):
    currency: str


class QRCodeCreateParams(_QRCodeCreateRequired, RequestOptions, total=False):
    #: ``multiple_use`` (the default) or ``single_use``.
    usage: str
    #: A fixed amount in minor units. Needed for ``single_use``; without it a ``multiple_use`` code
    #: lets the customer type the amount.
    amount: int
    #: Up to 40 characters.
    name: str
    description: str
    #: Unique in the account and mode; up to 64 characters.
    reference: str
    customer_id: str
    #: By default the first active connection, in routing order, whose provider makes codes.
    connection_id: str
    #: When the code closes, at most five years ahead. A ``single_use`` code closes after 24 hours
    #: by default.
    expires_at: Timestamp
    metadata: Mapping[str, str]


class QRCodeListParams(ListParams, total=False):
    #: ``creating``, ``active``, ``closed`` or ``failed``.
    status: str
    #: ``single_use`` or ``multiple_use``.
    usage: str
    #: The code with this reference.
    reference: str


class QRCodeTestPaymentParams(RequestOptions, total=False):
    #: Minor units; needed only for a code without a fixed amount.
    amount: int


# ---------------------------------------------------------------------------- virtual accounts


class VirtualAccountCreateParams(RequestOptions, total=False):
    #: ``bank_account`` (the default), ``vpa``, or both.
    receivers: Sequence[str]
    currency: str
    #: Up to 40 characters.
    name: str
    #: Up to 255 characters; copied to each credit.
    description: str
    #: Unique in the account and mode; up to 64 characters.
    reference: str
    customer_id: str
    #: By default the first active connection, in routing order, whose provider opens accounts.
    connection_id: str
    #: When the account closes, at most five years ahead (Razorpay at least 15 minutes ahead).
    expires_at: Timestamp
    metadata: Mapping[str, str]


class VirtualAccountListParams(ListParams, total=False):
    #: ``creating``, ``active``, ``closed`` or ``failed``.
    status: str
    #: Accounts of this customer.
    customer_id: str
    #: The account with this reference.
    reference: str


class _VirtualAccountTestTransferRequired(TypedDict):
    #: Minor units.
    amount: int


class VirtualAccountTestTransferParams(
    _VirtualAccountTestTransferRequired, RequestOptions, total=False
):
    #: ``NEFT`` (the default), ``RTGS``, ``IMPS``, or ``UPI`` for an account with a UPI ID.
    mode: str


# ---------------------------------------------------------------------------- transfers


class _TransferRecipientCreateRequired(TypedDict):
    #: The provider's id of the account, e.g. a Razorpay Route linked account ``acc_...``.
    provider_account_id: str
    #: Up to 100 characters.
    name: str


class TransferRecipientCreateParams(_TransferRecipientCreateRequired, RequestOptions, total=False):
    #: By default the first active connection, in routing order, whose provider makes transfers.
    connection_id: str
    #: Up to 64 characters.
    reference: str
    metadata: Mapping[str, str]


class TransferRecipientUpdateParams(RequestOptions, total=False):
    #: Up to 100 characters.
    name: str
    #: ``active`` or ``disabled`` (no new transfers).
    status: str
    metadata: Mapping[str, str]


class TransferRecipientListParams(ListParams, total=False):
    #: ``active`` or ``disabled``.
    status: str
    #: The recipient with this reference.
    reference: str


class _TransferParamRequired(TypedDict):
    recipient_id: str
    #: Minor units.
    amount: int


class TransferParam(_TransferParamRequired, total=False):
    """One transfer of :class:`TransferCreateParams`."""

    #: The provider holds the money until it is released.
    on_hold: bool
    #: Needs ``on_hold``; at most a year ahead.
    hold_until: Timestamp
    #: Up to 255 characters.
    description: str
    metadata: Mapping[str, str]


class _TransferCreateRequired(TypedDict):
    #: 1 to 10 transfers.
    transfers: Sequence[TransferParam]


class TransferCreateParams(_TransferCreateRequired, RequestOptions, total=False):
    pass


class TransferListParams(ListParams, total=False):
    #: Transfers of this payment.
    payment_id: str
    #: Transfers to this recipient.
    recipient_id: str
    #: ``creating``, ``pending``, ``processed``, ``failed``, ``reversed`` or ``partially_reversed``.
    status: str


class TransferEntryListParams(ListParams, total=False):
    #: Included.
    from_: Timestamp
    #: Not included.
    to: Timestamp
    recipient_id: str
    transfer_id: str
    currency: str


class TransferTotalListParams(ListParams, total=False):
    #: Required; included. At most 366 days before ``to``.
    from_: Timestamp
    #: Required; not included.
    to: Timestamp
    #: ``recipient`` (default) or ``currency``.
    group_by: str
    recipient_id: str
    currency: str


class TransferReversalCreateParams(RequestOptions, total=False):
    #: Minor units; by default all that is left of the transfer.
    amount: int


class TransferHoldParams(RequestOptions, total=False):
    #: By default until released; at most a year ahead.
    hold_until: Timestamp


# ---------------------------------------------------------------------------- mandates


class _MandateCreateRequired(TypedDict):
    customer_id: str
    method: Mapping[str, Any]
    currency: str


class MandateCreateParams(_MandateCreateRequired, RequestOptions, total=False):
    amount_rule: str
    max_amount: int
    frequency: str
    start_at: Timestamp
    end_at: Timestamp
    first_payment: Mapping[str, Any]
    approve_by: Timestamp
    return_url: str
    metadata: Mapping[str, str]


class MandateListParams(ListParams, total=False):
    customer_id: str
    status: str


class _MandateExecutionRequired(TypedDict):
    amount: int


class MandateExecutionCreateParams(_MandateExecutionRequired, RequestOptions, total=False):
    debit_at: Timestamp
    order_id: str
    metadata: Mapping[str, str]
    #: Splits this debit once it is captured.
    transfers: Sequence[TransferPlanItemParam]


# ---------------------------------------------------------------------------- plans / subscriptions


class _PlanCreateRequired(TypedDict):
    name: str
    amount: int
    currency: str
    frequency: str
    """``daily``, ``weekly``, ``monthly``, ``quarterly``, ``half_yearly`` or ``yearly``. A daily plan paid by
    UPI uses an ``as_presented`` mandate."""


class PlanCreateParams(_PlanCreateRequired, RequestOptions, total=False):
    description: str
    trial_days: int
    metadata: Mapping[str, str]


class PlanUpdateParams(RequestOptions, total=False):
    name: str
    description: str
    active: bool
    metadata: Mapping[str, str]


class PlanListParams(ListParams, total=False):
    active: bool


class _CouponCreateRequired(TypedDict):
    name: str
    #: ``"once"``, ``"repeating"`` (with ``duration_periods``) or ``"forever"``.
    duration: str


class CouponCreateParams(_CouponCreateRequired, RequestOptions, total=False):
    code: str
    #: Basis points: 1000 is 10%. Or ``amount_off`` with ``currency``.
    percent_off: int
    amount_off: int
    currency: str
    duration_periods: int
    max_redemptions: int
    redeem_by: Timestamp
    #: ``"subscriptions"`` and/or ``"payment_pages"``; default ``["subscriptions"]``.
    #: ``payment_pages`` needs a ``code``.
    applies_to: Sequence[str]
    metadata: Mapping[str, str]


class CouponUpdateParams(RequestOptions, total=False):
    name: str
    active: bool
    #: Replaces the list. ``payment_pages`` needs the coupon to have a ``code``.
    applies_to: Sequence[str]
    metadata: Mapping[str, str]


class CouponListParams(ListParams, total=False):
    active: bool
    code: str


class _SubscriptionCreateRequired(TypedDict):
    customer_id: str
    plan_id: str


class SubscriptionCreateParams(_SubscriptionCreateRequired, RequestOptions, total=False):
    method: Mapping[str, Any]
    mandate_id: str
    max_amount: int
    connection_id: str
    return_url: str
    start_at: Timestamp
    total_cycles: int
    notify_customer: bool
    metadata: Mapping[str, str]
    #: Id or code of a coupon.
    coupon: str
    #: Splits every payment once it is captured. Percentages only.
    transfers: Sequence[TransferPlanItemParam]


class SubscriptionUpdateParams(RequestOptions, total=False):
    cancel_at_period_end: bool
    plan_id: str
    #: Only with ``plan_id``: ``"none"`` (default) or ``"next_payment"``.
    proration: str
    total_cycles: int
    metadata: Mapping[str, str]
    #: Id or code of a coupon; ``None`` takes the current one away.
    coupon: Optional[str]
    #: Replaces the split plan for payments that start from now on; ``None`` ends it.
    transfers: Optional[Sequence[TransferPlanItemParam]]


class _PlanChangePreviewRequired(TypedDict):
    plan_id: str


class PlanChangePreviewParams(_PlanChangePreviewRequired, RequestOptions, total=False):
    pass


class SubscriptionListParams(ListParams, total=False):
    customer_id: str
    plan_id: str
    mandate_id: str
    status: str


class SubscriptionCancelParams(RequestOptions, total=False):
    at_period_end: bool
    reason: str


class SubscriptionCreditRefundParams(RequestOptions, total=False):
    """Without ``amount``, all the credit left is refunded."""

    amount: int
    reason: str


class SubscriptionMandateChangeParams(RequestOptions, total=False):
    """Give either ``mandate_id`` (an existing mandate of the customer) or ``method`` (asks the
    customer to approve a new one). ``max_amount``, ``connection_id`` and ``return_url`` go only
    with ``method``; ``max_amount`` defaults to the amount of the subscription."""

    mandate_id: str
    method: Union[PaymentMethodParam, Mapping[str, Any]]
    max_amount: int
    connection_id: str
    return_url: str


# ---------------------------------------------------------------------------- invoices


class InvoiceCreateParams(RequestOptions, total=False):
    """Everything is optional: what is not sent comes from the customer and the payment."""

    buyer: Mapping[str, Any]
    lines: Sequence[Mapping[str, Any]]
    """Must add up to the amount captured; amounts include tax."""
    place_of_supply: str
    note: str


class InvoiceListParams(ListParams, total=False):
    payment_id: str
    customer_id: str
    invoice_id: str
    number: str
    kind: str
    status: str
    expand: Sequence[str]


class _CreditNoteCreateRequired(TypedDict):
    amount: int
    reason: str


class CreditNoteCreateParams(_CreditNoteCreateRequired, RequestOptions, total=False):
    pass


# ---------------------------------------------------------------------------- disputes / events


class DisputeListParams(ListParams, total=False):
    status: str
    payment_id: str


class DisputeEvidenceParams(RequestOptions, total=False):
    file_ids: Sequence[str]
    file_types: Mapping[str, str]
    # Where the dispute's ``answer.defense_reasons`` is true, the code of one of its defence
    # reasons (``disputes.list_defense_reasons``). An empty string removes the saved one.
    defense_reason: str
    # The provider's document type of each file, by file ID, from the chosen reason's
    # documents. Replaces the saved ones.
    document_types: Mapping[str, str]
    explanation: str
    evidence: Mapping[str, Optional[str]]
    submit: bool
    handled_externally: bool


class DisputeAcceptParams(RequestOptions, total=False):
    handled_externally: bool


class EventListParams(ListParams, total=False):
    type: str


# ---------------------------------------------------------------------------- admin


class ConnectionCreateParams(RequestOptions, total=False):
    provider: str
    display_name: str
    environment: str
    credentials: Mapping[str, str]
    enabled_methods: Sequence[str]
    currencies: Sequence[str]
    limits: Mapping[str, Any]
    fees: Sequence[Mapping[str, Any]]
    settings: Mapping[str, Any]
    allow_experimental: bool
    #: A live connection must send ``disabled_for_new_payments``, unless ``skip_check`` is set.
    status: str
    #: Make a live connection active before its connection check has passed (needs ``skip_check_reason``).
    skip_check: bool
    #: Why customers may pay before the check has passed: 10 to 500 characters, kept in the audit log.
    skip_check_reason: str


class ConnectionEnableParams(RequestOptions, total=False):
    #: Enable a live connection whose connection check has not passed (needs ``skip_check_reason``).
    skip_check: bool
    #: Why customers may pay before the check has passed: 10 to 500 characters, kept in the audit log.
    skip_check_reason: str


class _ConnectionTestPaymentRequired(TypedDict):
    amount: int
    currency: str


class ConnectionTestPaymentParams(_ConnectionTestPaymentRequired, RequestOptions, total=False):
    pass


class ConnectionUpdateParams(RequestOptions, total=False):
    display_name: str
    enabled_methods: Sequence[str]
    currencies: Sequence[str]
    limits: Mapping[str, Any]
    fees: Sequence[Mapping[str, Any]]
    settings: Mapping[str, Any]
    allow_experimental: bool


class ConnectionListParams(ListParams, total=False):
    provider: str
    status: str
    environment: str


class ConnectionRotateCredentialsParams(RequestOptions, total=False):
    credentials: Mapping[str, str]
    overlap_hours: int


class _HealthOverrideRequired(TypedDict):
    method: str
    state: str


class ConnectionHealthOverrideParams(_HealthOverrideRequired, RequestOptions, total=False):
    pass


class RoutingPolicyCreateParams(RequestOptions, total=False):
    name: str
    description: str
    document: Mapping[str, Any]
    draft: Mapping[str, Any]


RoutingPolicyUpdateParams = RoutingPolicyCreateParams


class _RoutingPolicyRollbackRequired(TypedDict):
    version: int


class RoutingPolicyRollbackParams(_RoutingPolicyRollbackRequired, RequestOptions, total=False):
    pass


class _RoutingSimulateRequired(TypedDict):
    payment: Mapping[str, Any]


class RoutingSimulateParams(_RoutingSimulateRequired, RequestOptions, total=False):
    policy_id: str
    document: Mapping[str, Any]


class RoutingDecisionListParams(ListParams, total=False):
    payment_id: str


class _WebhookEndpointCreateRequired(TypedDict):
    url: str


class WebhookEndpointCreateParams(_WebhookEndpointCreateRequired, RequestOptions, total=False):
    events: Sequence[str]
    api_version: str
    description: str


class WebhookEndpointUpdateParams(RequestOptions, total=False):
    url: str
    events: Sequence[str]
    api_version: str
    description: str


class AlertListParams(ListParams, total=False):
    status: str


class _AlertChannelCreateRequired(TypedDict):
    type: str
    name: str


class AlertChannelCreateParams(_AlertChannelCreateRequired, RequestOptions, total=False):
    email: str
    url: str
    alerts: Sequence[str]


class AlertChannelUpdateParams(RequestOptions, total=False):
    name: str
    alerts: Sequence[str]
    status: str


class _MessageEndpointCreateRequired(TypedDict):
    url: str
    channel: str
    """``sms`` or ``whatsapp``; one endpoint per channel and environment."""
    kinds: Sequence[str]
    """:class:`paymesh.CustomerMessageKind` values."""


class MessageEndpointCreateParams(_MessageEndpointCreateRequired, RequestOptions, total=False):
    pass


class MessageEndpointUpdateParams(RequestOptions, total=False):
    kinds: Sequence[str]
    status: str
    """``active`` or ``paused``."""


class _MessageEndpointTestRequired(TypedDict):
    to: str
    """A phone number in international format, such as ``+919800000000``."""


class MessageEndpointTestParams(_MessageEndpointTestRequired, RequestOptions, total=False):
    pass


class CustomerMessageListParams(ListParams, total=False):
    status: str
    """``queued``, ``sent`` or ``failed``."""
    object_id: str


class _ReportScheduleCreateRequired(TypedDict):
    kind: str
    """``summary`` or ``export``."""
    name: str
    frequency: str
    """``daily``, ``weekly`` or ``monthly``."""
    recipients: Sequence[str]
    """1 to 20 members of the account, by user id (``usr_...``)."""


class ReportScheduleCreateParams(_ReportScheduleCreateRequired, RequestOptions, total=False):
    weekday: int
    """Required for ``weekly``: 1 is Monday, 7 Sunday."""
    month_day: int
    """Required for ``monthly``: 1 to 28."""
    hour: int
    """0 to 23 in the account's time zone. Default 9."""
    currency: str
    """Summary only. Default, the account's currency."""
    objects: Sequence[str]
    """Export only: :class:`paymesh.ExportObject` values (not ``customer_data``)."""
    format: str
    """Export only: ``csv`` (default) or ``jsonl``."""


class _ReportRecipientListRequired(TypedDict):
    kind: str
    """``summary`` or ``export``."""


class ReportRecipientListParams(_ReportRecipientListRequired, RequestOptions, total=False):
    pass


class ReportScheduleUpdateParams(RequestOptions, total=False):
    """Absent fields are kept; the kind never changes. A new ``frequency`` needs its
    ``weekday`` or ``month_day`` in the same request."""

    name: str
    frequency: str
    weekday: int
    month_day: int
    hour: int
    currency: str
    """Summary only. ``""`` goes back to the account's currency."""
    objects: Sequence[str]
    format: str
    recipients: Sequence[str]
    status: str
    """``paused`` stops the reports until it is ``active`` again."""


class WebhookEndpointRotateSecretParams(RequestOptions, total=False):
    overlap_hours: int


class WebhookEndpointTestParams(RequestOptions, total=False):
    event_type: str


class WebhookDeliveryListParams(ListParams, total=False):
    status: str


class _RedeliverRequired(TypedDict):
    endpoint_id: str


class EventRedeliverParams(_RedeliverRequired, RequestOptions, total=False):
    pass


class ApiKeyCreateParams(RequestOptions, total=False):
    name: str
    kind: str
    environment: str
    scopes: Sequence[str]
    ip_allowlist: Sequence[str]
    expires_at: Timestamp
    # Minor units; caps the key's refunds over any 24 hours, per currency. Omit for no limit.
    daily_refund_limit: int


class ApiKeyUpdateParams(RequestOptions, total=False):
    name: str
    # Minor units; None removes the limit. Also applies to the old key of a roll while it works.
    daily_refund_limit: Optional[int]
    # Replaces the allowlist; [] lets the key be used from any address.
    ip_allowlist: Sequence[str]


class ApiKeyRollParams(RequestOptions, total=False):
    # Field name not fixed by the spec (REQ-AUTH-003: old key may live 0-7 days).
    old_key_expires_in_hours: int


class _ReconRunCreateRequired(TypedDict):
    connection_id: str
    source: str


class ReconciliationRunCreateParams(_ReconRunCreateRequired, RequestOptions, total=False):
    period_start: Timestamp
    period_end: Timestamp
    file_id: str


class ReconciliationRunListParams(ListParams, total=False):
    connection_id: str
    status: str


class ReconciliationItemListParams(ListParams, total=False):
    outcome: str


class _ReconResolveRequired(TypedDict):
    resolution: str


class ReconciliationItemResolveParams(_ReconResolveRequired, RequestOptions, total=False):
    note: str


class SettlementListParams(ListParams, total=False):
    connection_id: str
    state: str
    bank_status: str


class _SettlementBankCheckRequired(TypedDict):
    status: str


class SettlementBankCheckParams(_SettlementBankCheckRequired, RequestOptions, total=False):
    note: str


class SettlementSummaryParams(RequestOptions, total=False):
    connection_id: str


class FeeAuditParams(RequestOptions, total=False):
    connection_id: str
    to: Timestamp
    # ``from`` is a Python keyword: pass it as ``**{"from": ...}`` or use ``from_``.
    from_: Timestamp


class AnalyticsParams(RequestOptions, total=False):
    to: Timestamp
    from_: Timestamp
    """Sent as ``from`` (Python keyword)."""
    group_by: Union[str, Sequence[str]]
    connection_id: str
    method: str
    metric: str
    interval: str


class SubscriptionMetricsParams(RequestOptions, total=False):
    interval: str
    """``day``, ``week`` or ``month`` (default). Weeks start on Monday."""
    currency: str
    """ISO 4217 code; the account's default currency when omitted."""
    to: Timestamp
    from_: Timestamp
    """Sent as ``from`` (Python keyword)."""


class AnalyticsRevenueParams(RequestOptions, total=False):
    interval: str
    """``day`` (default), ``week`` or ``month``. Weeks start on Monday."""
    currency: str
    """ISO 4217 code; the account's default currency when omitted."""
    to: Timestamp
    from_: Timestamp
    """Sent as ``from`` (Python keyword). Default range: the last 30 days; at most 366 days."""


class AnalyticsBreakdownParams(RequestOptions, total=False):
    dimension: str
    """A :class:`paymesh.AnalyticsBreakdownDimension` value; default ``method``."""
    currency: str
    """ISO 4217 code; the account's default currency when omitted."""
    limit: int
    """Rows to return, 1–100 (default 20); the rest are summed in ``other``."""
    to: Timestamp
    from_: Timestamp
    """Sent as ``from`` (Python keyword). Default range: the last 30 days; at most 366 days."""


class AnalyticsCustomersParams(RequestOptions, total=False):
    currency: str
    """ISO 4217 code; the account's default currency when omitted."""
    limit: int
    """Top customers to return, 1–100 (default 10)."""
    to: Timestamp
    from_: Timestamp
    """Sent as ``from`` (Python keyword). Default range: the last 30 days; at most 366 days."""


class AnalyticsFunnelParams(RequestOptions, total=False):
    to: Timestamp
    from_: Timestamp
    """Sent as ``from`` (Python keyword). Default range: the last 30 days; at most 366 days."""


class MrrMovementListParams(RequestOptions, total=False):
    limit: int
    starting_after: str
    currency: str
    kind: str
    """A :class:`paymesh.MrrMovementKind` value."""
    subscription_id: str
    to: Timestamp
    from_: Timestamp
    """Sent as ``from`` (Python keyword)."""


__all__ = [name for name in list(globals()) if name.endswith("Params") and not name.startswith("_")] + [
    "RequestOptions",
    "Timestamp",
    "RangeFilter",
]
