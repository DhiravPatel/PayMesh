"""Response models.

Every model is a ``dict`` subclass with attribute access:

* ``payment.status`` and ``payment["status"]`` are equivalent;
* declared optional fields that the API omitted read as ``None``;
* unknown fields returned by newer API versions are kept and reachable both ways;
* enum-like fields are plain ``str`` so unknown enum values never raise. The constant classes
  below (``PaymentStatus`` etc.) list the values known to this SDK version.
"""

from __future__ import annotations

import json
from typing import Any, ClassVar, Dict, FrozenSet, List, Mapping, Optional, Set, Type

__all__ = [
    "PayMeshObject",
    "NextAction",
    "RedirectAction",
    "UpiIntentAction",
    "UpiQrAction",
    "UpiCollectPendingAction",
    "SdkHandoffAction",
    "DisplayBankTransferAction",
    "AwaitOtpAction",
    "PaymentMethodDetails",
    "ReportedMethodDetails",
    "BankTransferDetails",
    "PaymentAttempt",
    "Payment",
    "Refund",
    "CheckoutSession",
    "Customer",
    "CustomerPortalSession",
    "PaymentMethodToken",
    "Export",
    "PaymentLink",
    "PaymentPage",
    "PaymentPageItem",
    "PaymentPageCustomerFields",
    "PaymentPageField",
    "PaymentPageOrder",
    "PaymentPageOrderLine",
    "PaymentPageOrderDiscount",
    "PaymentPageOrderCustomer",
    "PaymentPageAnswer",
    "Batch",
    "BatchRow",
    "BatchRowError",
    "QRCode",
    "VirtualAccount",
    "VirtualBankAccount",
    "TransferRecipient",
    "Transfer",
    "TransferReversal",
    "TransferEntry",
    "TransferTotal",
    "TransferPlanItem",
    "TransferPlan",
    "RefundTransferReversal",
    "Mandate",
    "Plan",
    "Coupon",
    "Subscription",
    "SubscriptionLine",
    "SubscriptionPendingMandate",
    "SubscriptionCharge",
    "PlanChangePreview",
    "Invoice",
    "Dispute",
    "DisputeEvidence",
    "DisputeAnswer",
    "DisputeDefenseReason",
    "DisputeDefenseReasonDocument",
    "EventData",
    "Event",
    "AdapterRef",
    "Connection",
    "HealthWindow",
    "MethodHealth",
    "ConnectionHealth",
    "Adapter",
    "RoutingPolicyVersion",
    "RoutingPolicy",
    "ValidationIssue",
    "ValidationResult",
    "RoutingDecision",
    "Alert",
    "AlertChannel",
    "MessageEndpoint",
    "MessageEndpointTest",
    "CustomerMessage",
    "CustomerMessagePayload",
    "CustomerMessageKind",
    "ReportSchedule",
    "ReportRun",
    "ReportRecipient",
    "DeletedObject",
    "WebhookEndpoint",
    "WebhookDelivery",
    "ApiKey",
    "ReconciliationSummary",
    "ReconciliationRun",
    "ReconciliationItem",
    "AnalyticsSummaryRow",
    "AnalyticsSummary",
    "TimeseriesPoint",
    "Timeseries",
    "Overview",
    "SubscriptionMetricsCurrent",
    "SubscriptionMetricsPeriod",
    "SubscriptionMetrics",
    "MrrMovement",
    "AnalyticsRevenueKPIs",
    "AnalyticsRevenueChange",
    "AnalyticsRevenuePeriod",
    "AnalyticsRevenue",
    "AnalyticsBreakdownRow",
    "AnalyticsBreakdown",
    "AnalyticsTopCustomer",
    "AnalyticsCustomers",
    "AnalyticsFunnelStep",
    "AnalyticsFunnel",
    "TimelineEntry",
    "Timeline",
    "PaymentStatus",
    "AttemptStatus",
    "RefundStatus",
    "CheckoutSessionStatus",
    "MandateStatus",
    "SubscriptionStatus",
    "MrrMovementKind",
    "AnalyticsBreakdownDimension",
    "PaymentLinkStatus",
    "PaymentLinkAmountType",
    "PaymentPageStatus",
    "PaymentPageItemAmountType",
    "PaymentPageFieldType",
    "PaymentPageOrderStatus",
    "CouponAppliesTo",
    "BatchType",
    "BatchStatus",
    "BatchRowStatus",
    "QRCodeStatus",
    "QRCodeUsage",
    "QRCodeCloseReason",
    "VirtualAccountStatus",
    "VirtualAccountReceiver",
    "VirtualAccountCloseReason",
    "BankTransferMode",
    "TransferRecipientStatus",
    "TransferStatus",
    "TransferReversalStatus",
    "TransferPlanStatus",
    "RefundTransferReversalStatus",
    "ReportScheduleKind",
    "ReportScheduleFrequency",
    "ReportScheduleStatus",
    "ReportRunStatus",
    "PaymentMethodTokenStatus",
    "ExportStatus",
    "ExportObject",
    "ExportFormat",
    "InvoiceStatus",
    "DisputeStatus",
    "DisputeDocumentRequirement",
    "NextActionType",
    "PaymentMethodType",
    "CaptureMethod",
    "ConnectionStatus",
    "WebhookEndpointStatus",
    "WebhookDeliveryStatus",
    "ReconciliationRunStatus",
    "ReconciliationRunOrigin",
    "ApiKeyKind",
    "EventType",
    "construct_object",
]

_OBJECT_REGISTRY: Dict[str, Type["PayMeshObject"]] = {}
_FIELDS_CACHE: Dict[type, FrozenSet[str]] = {}


def _convert(value: Any, hint: Optional[Type["PayMeshObject"]]) -> Any:
    if isinstance(value, PayMeshObject):
        return value
    if isinstance(value, dict):
        if hint is not None:
            return hint(value)
        obj_name = value.get("object")
        if isinstance(obj_name, str) and obj_name in _OBJECT_REGISTRY:
            return _OBJECT_REGISTRY[obj_name](value)
        return PayMeshObject(value)
    if isinstance(value, list):
        return [_convert(v, hint) for v in value]
    return value


def construct_object(value: Any, cls: Optional[Type["PayMeshObject"]] = None) -> Any:
    """Convert decoded JSON into SDK models (resolving ``object`` names when ``cls`` is None)."""
    return _convert(value, cls)


class PayMeshObject(Dict[str, Any]):
    """A JSON object returned by the API, with attribute access."""

    OBJECT_NAME: ClassVar[Optional[str]] = None
    _nested: ClassVar[Dict[str, Type["PayMeshObject"]]] = {}

    def __init_subclass__(cls, **kwargs: Any) -> None:
        super().__init_subclass__(**kwargs)
        name = cls.__dict__.get("OBJECT_NAME")
        if name:
            _OBJECT_REGISTRY[name] = cls

    def __init__(self, values: Optional[Mapping[str, Any]] = None, **kwargs: Any) -> None:
        super().__init__()
        data: Dict[str, Any] = dict(values or {})
        data.update(kwargs)
        nested = type(self)._nested
        for key, val in data.items():
            dict.__setitem__(self, key, _convert(val, nested.get(key)))

    @classmethod
    def _declared_fields(cls) -> FrozenSet[str]:
        cached = _FIELDS_CACHE.get(cls)
        if cached is None:
            names: Set[str] = set()
            for klass in cls.__mro__:
                names.update(getattr(klass, "__annotations__", {}).keys())
            cached = frozenset(n for n in names if not n.startswith("_") and n.upper() != n)
            _FIELDS_CACHE[cls] = cached
        return cached

    def __getattr__(self, name: str) -> Any:
        if name.startswith("__"):
            raise AttributeError(name)
        try:
            return self[name]
        except KeyError:
            if name in type(self)._declared_fields():
                return None
            raise AttributeError(
                "%r object has no attribute %r" % (type(self).__name__, name)
            ) from None

    def __setattr__(self, name: str, value: Any) -> None:
        if name.startswith("_"):
            object.__setattr__(self, name, value)
        else:
            self[name] = value

    def __delattr__(self, name: str) -> None:
        try:
            del self[name]
        except KeyError:
            raise AttributeError(name) from None

    def to_dict(self) -> Dict[str, Any]:
        """Return a deep copy as plain ``dict``/``list`` values."""
        return json.loads(json.dumps(self))  # type: ignore[no-any-return]

    def __repr__(self) -> str:
        ident = self.get("id")
        head = "<%s%s>" % (type(self).__name__, " id=%s" % ident if ident else "")
        return "%s %s" % (head, json.dumps(self, indent=2, sort_keys=True, default=str))


# --------------------------------------------------------------------------------------------
# Next actions (03 §3.8)


class RedirectAction(PayMeshObject):
    url: str
    method: str
    form_fields: Optional[Dict[str, str]]


class UpiIntentAction(PayMeshObject):
    intent_url: str
    app_specific_urls: Optional[Dict[str, str]]


class UpiQrAction(PayMeshObject):
    qr_payload: str
    qr_image_url: Optional[str]
    expires_at: Optional[str]


class UpiCollectPendingAction(PayMeshObject):
    vpa_masked: str
    expires_at: Optional[str]


class SdkHandoffAction(PayMeshObject):
    provider: str
    client_payload: Any
    sdk_min_version: Optional[str]


class DisplayBankTransferAction(PayMeshObject):
    account_number: str
    ifsc: Optional[str]
    routing: Optional[str]
    reference: Optional[str]
    expires_at: Optional[str]


class AwaitOtpAction(PayMeshObject):
    otp_length: int
    resend_after: Optional[int]


class NextAction(PayMeshObject):
    """``type`` says which sibling field is populated, e.g. ``{"type": "upi_intent", "upi_intent": {...}}``."""

    type: str
    redirect: Optional[RedirectAction]
    upi_intent: Optional[UpiIntentAction]
    upi_qr: Optional[UpiQrAction]
    upi_collect_pending: Optional[UpiCollectPendingAction]
    sdk_handoff: Optional[SdkHandoffAction]
    display_bank_transfer: Optional[DisplayBankTransferAction]
    await_otp: Optional[AwaitOtpAction]

    _nested = {
        "redirect": RedirectAction,
        "upi_intent": UpiIntentAction,
        "upi_qr": UpiQrAction,
        "upi_collect_pending": UpiCollectPendingAction,
        "sdk_handoff": SdkHandoffAction,
        "display_bank_transfer": DisplayBankTransferAction,
        "await_otp": AwaitOtpAction,
    }

    @property
    def details(self) -> Optional[PayMeshObject]:
        """The type-specific sub-object (``self[self.type]``), if present."""
        value = self.get(self.get("type") or "")
        return value if isinstance(value, PayMeshObject) else None


# --------------------------------------------------------------------------------------------
# Payments


class BankTransferDetails(PayMeshObject):
    """A credit to a virtual account. The payer's name and full account number are not kept."""

    mode: Optional[str]
    """``NEFT``, ``RTGS``, ``IMPS`` or ``UPI`` (see :class:`BankTransferMode`)."""
    payer_account_last4: Optional[str]
    payer_ifsc: Optional[str]


class ReportedMethodDetails(PayMeshObject):
    """Provider-reported, masked method details (never a full card number or VPA).

    Fields the provider does not report are absent; the flat fields repeat the nested ones.
    """

    bank_transfer: Optional[BankTransferDetails]
    transfer_mode: Optional[str]
    """Same as ``bank_transfer.mode``."""
    payer_account_last4: Optional[str]
    """Same as ``bank_transfer.payer_account_last4``."""
    payer_ifsc: Optional[str]
    """Same as ``bank_transfer.payer_ifsc``."""

    _nested = {"bank_transfer": BankTransferDetails}


class PaymentMethodDetails(PayMeshObject):
    """Payment method as echoed on a payment (VPA masked as ``upi.payer_vpa_masked``)."""

    type: str
    upi: Optional[PayMeshObject]
    card: Optional[PayMeshObject]
    netbanking: Optional[PayMeshObject]
    wallet: Optional[PayMeshObject]
    emi: Optional[PayMeshObject]
    bnpl: Optional[PayMeshObject]
    bank_transfer: Optional[PayMeshObject]
    details: Optional[ReportedMethodDetails]

    _nested = {"details": ReportedMethodDetails}


class PaymentAttempt(PayMeshObject):
    OBJECT_NAME = "payment_attempt"
    id: str
    object: str
    sequence: int
    provider: str
    connection_id: str
    status: str
    reached_provider: str
    reached_customer: Optional[str]
    failure_code: Optional[str]
    failure_category: Optional[str]
    failover_reason: Optional[str]
    three_ds_requested: Optional[bool]
    reattempt_reason: Optional[str]
    provider_payment_id: Optional[str]
    provider_order_id: Optional[str]
    duplicate_capture: Optional[bool]
    duplicate_provider_payment_ids: Optional[List[str]]
    provider_reference: Optional[str]
    rrn: Optional[str]
    utr: Optional[str]
    arn: Optional[str]
    created_at: str
    request_sent_at: Optional[str]
    completed_at: Optional[str]


class Refund(PayMeshObject):
    OBJECT_NAME = "refund"
    id: str
    object: str
    payment_id: str
    amount: int
    currency: str
    status: str
    provider: Optional[str]
    provider_refund_id: Optional[str]
    provider_payment_id: Optional[str]
    speed_requested: Optional[str]
    speed_processed: Optional[str]
    arn: Optional[str]
    utr: Optional[str]
    rrn: Optional[str]
    reason: Optional[str]
    refund_reference: Optional[str]
    failure_code: Optional[str]
    origin: Optional[str]
    metadata: Optional[Dict[str, str]]
    livemode: bool
    created_at: str
    updated_at: Optional[str]


class Payment(PayMeshObject):
    OBJECT_NAME = "payment"
    id: str
    object: str
    order_id: str
    amount: int
    currency: str
    status: str
    outcome_uncertain: bool
    payment_method: Optional[PaymentMethodDetails]
    capture_method: str
    provider: Optional[str]
    connection_id: Optional[str]
    next_action: Optional[NextAction]
    receipt_url: Optional[str]
    checkout_url: Optional[str]
    amount_capturable: int
    amount_captured: int
    amount_refunded: int
    amount_refund_pending: int
    refund_status: str
    late_success: bool
    capture_failed: Optional[bool]
    duplicate_detected: Optional[bool]
    failure_code: Optional[str]
    failure_message: Optional[str]
    customer_id: Optional[str]
    mandate_id: Optional[str]
    checkout_session_id: Optional[str]
    qr_code_id: Optional[str]
    """The UPI QR code the customer paid with; the customer started the payment."""
    virtual_account_id: Optional[str]
    """The virtual account the customer paid into (bank transfer or UPI); the customer started the
    payment."""
    description: Optional[str]
    return_url: Optional[str]
    expires_at: Optional[str]
    simulated: Optional[bool]
    attempts: Optional[List[PaymentAttempt]]
    refunds: Optional[List[Refund]]
    metadata: Dict[str, str]
    livemode: bool
    created_at: str
    updated_at: Optional[str]

    _nested = {
        "payment_method": PaymentMethodDetails,
        "next_action": NextAction,
        "attempts": PaymentAttempt,
        "refunds": Refund,
    }


class TimelineEntry(PayMeshObject):
    at: str
    kind: str
    attempt_id: Optional[str]
    message: str
    details: Any


class Timeline(PayMeshObject):
    payment_id: str
    entries: List[TimelineEntry]

    _nested = {"entries": TimelineEntry}


# --------------------------------------------------------------------------------------------
# Checkout, customers, links, mandates, disputes, events


class TransferPlanItem(PayMeshObject):
    """One transfer of a split plan, made once the payment is captured: ``amount`` (minor units)
    or ``percent`` of the captured amount (a ``float``, at most two decimals). With ``on_hold`` the
    transfer is released ``hold_days`` days after it is made (``None`` or 0: until released)."""

    recipient_id: str
    amount: Optional[int]
    percent: Optional[float]
    on_hold: Optional[bool]
    hold_days: Optional[int]
    description: Optional[str]


class CheckoutSession(PayMeshObject):
    OBJECT_NAME = "checkout_session"
    id: str
    object: str
    status: str
    amount: int
    currency: str
    order_id: str
    allowed_methods: List[str]
    method_order: List[str]
    url: str
    client_secret: Optional[str]
    payment_id: Optional[str]
    #: The payment link or payment page that opened the session.
    payment_link_id: Optional[str]
    payment_page_id: Optional[str]
    return_url: Optional[str]
    ui: Optional[PayMeshObject]
    expires_at: str
    created_at: str
    livemode: bool
    #: The session's split plan, passed to its payment.
    transfers: Optional[List[TransferPlanItem]]

    _nested = {"transfers": TransferPlanItem}


class Customer(PayMeshObject):
    OBJECT_NAME = "customer"
    id: str
    object: str
    reference: Optional[str]
    name: Optional[str]
    email: Optional[str]
    phone: Optional[str]
    tax_id: Optional[str]
    address: Optional[PayMeshObject]
    metadata: Dict[str, str]
    anonymised: bool
    created_at: str
    livemode: bool


class CustomerPortalSession(PayMeshObject):
    """A link to one customer's portal (``cps_...``).

    ``url`` carries the link's secret and is present only in the response that created the
    session; ``revoked_at`` is set once the session was expired.
    """

    OBJECT_NAME = "customer_portal_session"
    id: str
    object: str
    customer_id: str
    url: Optional[str]
    return_url: Optional[str]
    expires_at: str
    revoked_at: Optional[str]
    status: Optional[str]
    """``open`` while the link works, then ``expired`` or ``revoked``."""
    allow_details_update: Optional[bool]
    """The customer can change their details on the page."""
    last_used_at: Optional[str]
    livemode: bool
    created_at: str


class PaymentMethodToken(PayMeshObject):
    """A saved payment method (``pmt_``); ``object`` is ``payment_method`` on the wire.

    ``status`` is ``detached`` only in the ``payment_method.detached`` event: the method can no
    longer be used. See ``PaymentMethodTokenStatus``.
    """

    OBJECT_NAME = "payment_method"
    id: str
    type: str
    customer_id: Optional[str]
    card: Optional[PayMeshObject]
    connection_id: str
    provider_token_kind: str
    portable: bool
    status: Optional[str]
    livemode: Optional[bool]
    created_at: Optional[str]


class Export(PayMeshObject):
    """A data export (``exp_``). Download its file with ``GET /v1/admin/exports/{id}/download``
    once ``status`` is ``completed``.

    A customer data export (``customers.export_data``) has ``objects`` ``["customer_data"]``,
    ``format`` ``json`` and ``filters.customer_id``.
    """

    OBJECT_NAME = "export"
    id: str
    object: str
    objects: List[str]
    format: str
    # ``from`` is a Python keyword: read it as ``export["from"]``.
    to: str
    status: str
    row_count: Optional[int]
    file_id: Optional[str]
    pii_included: Optional[bool]
    filters: Optional[PayMeshObject]
    failure_message: Optional[str]
    livemode: Optional[bool]
    created_at: str
    completed_at: Optional[str]
    expires_at: Optional[str]


class PaymentLink(PayMeshObject):
    """A link customers pay through a hosted checkout page.

    ``accept_partial`` links are paid in parts: ``amount_paid`` adds up the successful payments
    and ``amount_due`` is what is left (only on such links). ``status`` becomes ``completed``
    once ``max_uses`` payments succeeded or a link paid in parts is paid in full.
    ``reminder_days`` (days after creation) and ``remind_before_expiry`` e-mail an unpaid live
    link to ``customer_notify.email`` again; ``next_reminder_at`` is ``None`` when none is left.
    With ``amount_type`` ``customer_choice`` the customer chooses the amount: ``amount`` is the
    suggestion, within the optional ``min_amount`` and ``max_amount``, and ``presets`` (smallest
    first) are offered as buttons.
    """

    OBJECT_NAME = "payment_link"
    id: str
    object: str
    url: str
    amount: int
    currency: str
    description: Optional[str]
    expires_at: Optional[str]
    max_uses: Optional[int]
    use_count: int
    uses: int
    active: bool
    status: Optional[str]
    customer_notify: Optional[PayMeshObject]
    emailed_at: Optional[str]
    qr_code: Optional[str]
    allowed_methods: Optional[List[str]]
    return_url: Optional[str]
    metadata: Dict[str, str]
    reference: Optional[str]
    accept_partial: bool
    min_partial_amount: Optional[int]
    amount_paid: int
    amount_due: Optional[int]
    reminder_days: Optional[List[int]]
    remind_before_expiry: bool
    next_reminder_at: Optional[str]
    reminders_sent: int
    amount_type: str
    min_amount: Optional[int]
    max_amount: Optional[int]
    presets: Optional[List[int]]
    #: The link's split plan, passed to every payment made with it.
    transfers: Optional[List[TransferPlanItem]]
    created_at: str
    livemode: bool

    _nested = {"transfers": TransferPlanItem}


class PaymentPageItem(PayMeshObject):
    """Something to pay for on a payment page.

    ``stock`` is how many can be sold in all (``None`` for no limit) and ``sold`` how many were.
    ``min_amount`` and ``max_amount`` are there when ``amount_type`` is ``customer_choice``.
    ``transfers`` is the item's own split plan; without one the page's applies.
    """

    id: str
    name: str
    description: Optional[str]
    amount_type: str
    amount: int
    min_amount: Optional[int]
    max_amount: Optional[int]
    required: bool
    max_quantity: int
    stock: Optional[int]
    sold: int
    transfers: Optional[List[TransferPlanItem]]

    _nested = {"transfers": TransferPlanItem}


class PaymentPageCustomerFields(PayMeshObject):
    """Which contact details a payment page asks for: ``required``, ``optional`` or ``off``."""

    name: str
    email: str
    phone: str


class PaymentPageField(PayMeshObject):
    """One of your own questions on a payment page; ``options`` are the choices of a ``select``."""

    key: str
    label: str
    type: str
    required: bool
    options: Optional[List[str]]


class PaymentPage(PayMeshObject):
    """A public page with one or more things to pay for; share its ``url``.

    Models are dicts, so read the items as ``page["items"]`` (a list of ``PaymentPageItem``):
    ``page.items`` is the ``dict`` method. ``amount_paid`` adds up the paid orders, refunds not
    deducted. ``qr_code`` (an SVG image) is only there with ``retrieve(id, expand=["qr_code"])``.
    With ``allow_coupons`` the page asks for a discount code: one of the account's coupons whose
    ``applies_to`` lists ``payment_pages``.
    """

    OBJECT_NAME = "payment_page"
    id: str
    object: str
    url: str
    slug: str
    status: str
    title: str
    description: Optional[str]
    currency: str
    customer_fields: PaymentPageCustomerFields
    fields: List[PaymentPageField]
    button_text: Optional[str]
    success_message: Optional[str]
    theme_color: Optional[str]
    allow_coupons: Optional[bool]
    allowed_methods: Optional[List[str]]
    return_url: Optional[str]
    metadata: Dict[str, str]
    expires_at: Optional[str]
    orders_paid: int
    amount_paid: int
    #: Splits every order's payment; ``None`` without a plan.
    transfers: Optional[List[TransferPlanItem]]
    qr_code: Optional[str]
    livemode: bool
    created_at: str
    updated_at: str

    _nested = {
        "items": PaymentPageItem,
        "customer_fields": PaymentPageCustomerFields,
        "fields": PaymentPageField,
        "transfers": TransferPlanItem,
    }


class PaymentPageOrderLine(PayMeshObject):
    """What was ordered of one item, as it was then."""

    item_id: str
    name: str
    unit_amount: int
    quantity: int
    amount: int
    restocked: int
    """How many of ``quantity`` were put back into the item's stock."""


class PaymentPageOrderDiscount(PayMeshObject):
    """What a discount code took off an order. The order's ``amount`` is after it."""

    coupon_id: str
    code: str
    amount: int


class PaymentPageOrderCustomer(PayMeshObject):
    name: Optional[str]
    email: Optional[str]
    phone: Optional[str]


class PaymentPageAnswer(PayMeshObject):
    """A customer's answer to one of your questions."""

    key: str
    label: str
    value: str


class PaymentPageOrder(PayMeshObject):
    """What one customer ordered on a payment page.

    ``customer`` is masked and ``answers`` is ``None`` without ``expand=["customer_pii"]``; events
    carry neither. The customer of an ``open`` order may still be paying, or may have left.
    ``discount`` is there when the customer used a discount code; ``amount`` is after it.
    """

    OBJECT_NAME = "payment_page_order"
    id: str
    object: str
    payment_page_id: str
    checkout_session_id: str
    payment_id: Optional[str]
    status: str
    amount: int
    currency: str
    lines: List[PaymentPageOrderLine]
    discount: Optional[PaymentPageOrderDiscount]
    customer: Optional[PaymentPageOrderCustomer]
    answers: Optional[List[PaymentPageAnswer]]
    paid_at: Optional[str]
    livemode: bool
    created_at: str

    _nested = {
        "lines": PaymentPageOrderLine,
        "discount": PaymentPageOrderDiscount,
        "customer": PaymentPageOrderCustomer,
        "answers": PaymentPageAnswer,
    }


class Batch(PayMeshObject):
    """Many payment links or refunds made in the background.

    ``created`` counts the rows whose payment link or refund exists (a refund may still fail at the
    provider) and ``skipped`` those not made because the batch was cancelled. ``error`` says why
    PayMesh stopped the batch. One that waits for a limit has ``wait_until`` and ``wait_reason``.
    """

    OBJECT_NAME = "batch"
    id: str
    object: str
    type: str
    name: Optional[str]
    status: str
    error: Optional[str]
    total: int
    pending: int
    created: int
    failed: int
    skipped: int
    wait_until: Optional[str]
    wait_reason: Optional[str]
    livemode: bool
    created_at: str
    completed_at: Optional[str]


class BatchRowError(PayMeshObject):
    code: str
    param: Optional[str]
    message: str


class BatchRow(PayMeshObject):
    """One row of a batch: ``object_id`` is the payment link or refund it made, or ``error`` says
    why it was not made. ``row_number`` is its place in the request, from 1."""

    OBJECT_NAME = "batch_row"
    id: str
    object: str
    row_number: int
    status: str
    object_id: Optional[str]
    url: Optional[str]
    error: Optional[BatchRowError]
    amount: Optional[int]
    currency: Optional[str]
    reference: Optional[str]
    payment_id: Optional[str]
    order_id: Optional[str]

    _nested = {"error": BatchRowError}


class QRCode(PayMeshObject):
    """A UPI QR code that customers scan to pay. Its payments are payments with ``qr_code_id``.

    ``amount`` is the fixed amount in minor units, ``None`` when the customer types the amount.
    ``svg`` is an SVG image drawn by PayMesh from ``upi_uri`` (not in lists: retrieve the code for
    it); ``image_url`` is the provider's image when it hosts one. ``payments_count`` and
    ``amount_received`` add up the code's payments, before refunds. A closed code has
    ``close_reason`` and ``closed_at``; a failed one ``failure_message``.
    """

    OBJECT_NAME = "qr_code"
    id: str
    object: str
    status: str
    usage: str
    amount: Optional[int]
    currency: str
    name: Optional[str]
    description: Optional[str]
    reference: Optional[str]
    customer_id: Optional[str]
    connection_id: str
    provider: Optional[str]
    image_url: Optional[str]
    upi_uri: Optional[str]
    svg: Optional[str]
    expires_at: Optional[str]
    close_reason: Optional[str]
    closed_at: Optional[str]
    failure_message: Optional[str]
    payments_count: int
    amount_received: int
    metadata: Dict[str, str]
    livemode: bool
    created_at: str
    updated_at: str


class VirtualBankAccount(PayMeshObject):
    """Where customers send a bank transfer. Give it to your customer; it is not secret."""

    account_number: str
    ifsc: str
    bank_name: Optional[str]
    beneficiary_name: Optional[str]


class VirtualAccount(PayMeshObject):
    """A bank account number (and IFSC), or a UPI ID, that customers pay into. Its credits are
    payments with ``virtual_account_id``.

    ``bank_account`` is set for a ``bank_account`` receiver, ``vpa`` (the UPI ID) for a ``vpa``
    one. ``expires_at`` is ``None`` when the account stays open until closed. ``payments_count``
    and ``amount_received`` add up the credits, before refunds. A closed account has
    ``close_reason`` and ``closed_at``; a failed one ``failure_message``.
    """

    OBJECT_NAME = "virtual_account"
    id: str
    object: str
    status: str
    receivers: List[str]
    bank_account: Optional[VirtualBankAccount]
    vpa: Optional[str]
    currency: str
    name: Optional[str]
    description: Optional[str]
    reference: Optional[str]
    customer_id: Optional[str]
    connection_id: str
    provider: Optional[str]
    expires_at: Optional[str]
    close_reason: Optional[str]
    closed_at: Optional[str]
    failure_message: Optional[str]
    payments_count: int
    amount_received: int
    metadata: Dict[str, str]
    livemode: bool
    created_at: str
    updated_at: str

    _nested = {"bank_account": VirtualBankAccount}


class TransferRecipient(PayMeshObject):
    """An account at the provider that payments can be transferred to (a Razorpay Route linked
    account ``acc_...``, or any id on the sandbox). PayMesh keeps only the provider's id and your
    label."""

    OBJECT_NAME = "transfer_recipient"
    id: str
    object: str
    connection_id: str
    provider_account_id: str
    """The provider's id of the account, e.g. Razorpay's ``acc_...``."""
    name: str
    reference: Optional[str]
    status: str
    """``active`` or ``disabled`` (see :class:`TransferRecipientStatus`)."""
    metadata: Dict[str, str]
    livemode: bool
    created_at: str
    updated_at: str


class Transfer(PayMeshObject):
    """Part of a payment sent on to a recipient account.

    ``status`` is ``creating`` until the provider confirms it. ``hold_until`` is ``None`` when the
    transfer is not held or held until released. ``settlement_status`` is the provider's own state
    of the recipient's money (``pending``, ``on_hold``, ``settled``). A failed transfer has
    ``failure_code`` and ``failure_message``.
    """

    OBJECT_NAME = "transfer"
    id: str
    object: str
    payment_id: str
    recipient_id: str
    amount: int
    currency: str
    status: str
    amount_reversed: int
    on_hold: bool
    hold_until: Optional[str]
    settlement_status: Optional[str]
    failure_code: Optional[str]
    failure_message: Optional[str]
    description: Optional[str]
    metadata: Dict[str, str]
    livemode: bool
    created_at: str
    processed_at: Optional[str]


class TransferEntry(PayMeshObject):
    """One movement of a recipient's money: a line of their statement.

    ``type`` is ``transfer`` (it reached the recipient) or ``reversal`` (it was taken back, with a
    negative ``amount``). ``reversal_id`` is missing for one made in the provider's dashboard.
    """

    OBJECT_NAME = "transfer_entry"
    id: str
    object: str
    type: str
    recipient_id: str
    transfer_id: str
    payment_id: str
    order_id: Optional[str]
    reversal_id: Optional[str]
    refund_id: Optional[str]
    amount: int
    currency: str
    description: Optional[str]
    livemode: bool
    created_at: str


class TransferTotal(PayMeshObject):
    """What moved in a period for one recipient and currency, or (by currency) for all recipients.

    ``net`` is ``transferred`` less ``reversed`` and may be negative.
    """

    OBJECT_NAME = "transfer_total"
    id: str
    object: str
    recipient_id: Optional[str]
    recipient_name: Optional[str]
    recipient_reference: Optional[str]
    currency: str
    transferred: int
    transfer_count: int
    reversed: int
    reversal_count: int
    net: int
    livemode: bool


class TransferReversal(PayMeshObject):
    """Money taken back from a transfer's recipient."""

    OBJECT_NAME = "transfer_reversal"
    id: str
    object: str
    transfer_id: str
    amount: int
    status: str
    """``creating``, ``succeeded`` or ``failed`` (see :class:`TransferReversalStatus`)."""
    failure_message: Optional[str]
    refund_id: Optional[str]
    """The refund that took this back (``reverse_transfers``)."""
    livemode: bool
    created_at: str


class TransferPlan(PayMeshObject):
    """The split plan of a payment and what became of it.

    ``status`` is ``pending`` until the payment is captured, ``done`` once its transfers were made
    (``transfer_ids``), ``failed`` when they could not be (``failure_message``) and ``skipped``
    when the payment was not captured (see :class:`TransferPlanStatus`).
    """

    OBJECT_NAME = "transfer_plan"
    object: str
    payment_id: str
    status: str
    transfers: List[TransferPlanItem]
    transfer_ids: List[str]
    failure_message: Optional[str]
    livemode: bool
    created_at: str
    updated_at: str

    _nested = {"transfers": TransferPlanItem}


class RefundTransferReversal(PayMeshObject):
    """How a refund created with ``reverse_transfers`` took the payment's transfers back.

    ``status`` is ``pending`` until the refund succeeds, ``reversing`` while its reversals are being
    made, ``done`` once every one succeeded (``reversal_ids``), ``failed`` when one could not be made
    (``failure_message``; reverse the rest yourself) and ``skipped`` when the refund did not succeed
    (see :class:`RefundTransferReversalStatus`).
    """

    OBJECT_NAME = "refund_transfer_reversal"
    object: str
    refund_id: str
    payment_id: str
    status: str
    reversal_ids: List[str]
    """The reversals made, one per transfer with something to give back."""
    failure_message: Optional[str]
    livemode: bool
    created_at: str
    updated_at: str


class Mandate(PayMeshObject):
    OBJECT_NAME = "mandate"
    id: str
    object: str
    customer_id: str
    connection_id: str
    provider: str
    method: PayMeshObject
    status: str
    amount_rule: str
    max_amount: int
    currency: str
    frequency: str
    start_at: Optional[str]
    end_at: Optional[str]
    provider_mandate_id: Optional[str]
    next_action: Optional[NextAction]
    checkout_url: Optional[str]
    approve_by: Optional[str]
    revoke_requested_at: Optional[str]
    failure_code: Optional[str]
    failure_message: Optional[str]
    created_at: str
    livemode: bool

    _nested = {"next_action": NextAction}


class Plan(PayMeshObject):
    """What a subscription costs and how often it is billed."""

    OBJECT_NAME = "plan"
    id: str
    object: str
    name: str
    description: str
    amount: int
    currency: str
    frequency: str
    trial_days: int
    active: bool
    metadata: PayMeshObject
    livemode: bool
    created_at: str


class Coupon(PayMeshObject):
    """A discount on the plan's price of subscriptions. Its terms never change.

    ``percent_off`` is in basis points (1000 is 10%); or ``amount_off`` in ``currency``. ``duration``
    is ``once``, ``repeating`` (``duration_periods`` payments) or ``forever``. ``applies_to`` lists
    where it can be used (``CouponAppliesTo``); ``payment_pages`` needs a ``code``.
    """

    OBJECT_NAME = "coupon"
    id: str
    object: str
    code: Optional[str]
    name: str
    percent_off: Optional[int]
    amount_off: Optional[int]
    currency: Optional[str]
    duration: str
    duration_periods: Optional[int]
    max_redemptions: Optional[int]
    redeem_by: Optional[str]
    times_redeemed: int
    active: bool
    applies_to: Optional[List[str]]
    metadata: PayMeshObject
    livemode: bool
    created_at: str


class SubscriptionLine(PayMeshObject):
    """One part of a subscription payment. A credit is negative; ``period_end`` is exclusive."""

    description: str
    amount: int
    period_start: Optional[str]
    period_end: Optional[str]


class SubscriptionCreditRefund(PayMeshObject):
    """The answer of ``refund_credit``: the refunds made, what they pay back (``amount``) and the
    credit still left to refund (``refundable_credit``)."""

    subscription_id: str
    amount: int
    currency: str
    refunds: List[Refund]
    refundable_credit: int


class SubscriptionPendingMandate(PayMeshObject):
    """A mandate move waiting for the customer's approval; until then the subscription debits
    ``mandate_id``. The move is dropped at ``approve_by``. ``checkout_url`` is the page where the
    customer approves the mandate (returned for one subscription)."""

    id: str
    approve_by: str
    checkout_url: Optional[str]


class Subscription(PayMeshObject):
    """A customer who is billed for a plan on a schedule.

    ``pending_amount`` is added to the next payment by prorated plan changes (negative: a credit,
    which carries over); ``pending_lines`` say why. ``coupon_id`` reduces the next
    ``coupon_periods_left`` payments (``None``: all).
    """

    OBJECT_NAME = "subscription"
    id: str
    object: str
    customer_id: str
    plan_id: str
    plan_name: str
    mandate_id: str
    status: str
    amount: int
    currency: str
    frequency: str
    start_at: Optional[str]
    trial_days: int
    current_period_start: Optional[str]
    current_period_end: Optional[str]
    next_billing_at: Optional[str]
    total_cycles: Optional[int]
    cycles: int
    cancel_at_period_end: bool
    cancelled_at: Optional[str]
    cancellation_reason: Optional[str]
    pause_reason: Optional[str]
    notify_customer: bool
    manage_url: Optional[str]
    checkout_url: Optional[str]
    pending_amount: int
    pending_lines: List[SubscriptionLine]
    #: The credit an ended subscription had left that is not refunded yet; 0 while it lives.
    refundable_credit: int
    coupon_id: Optional[str]
    coupon_periods_left: Optional[int]
    #: Splits every payment; ``None`` without a plan.
    transfers: Optional[List[TransferPlanItem]]
    #: The mandate the subscription moves to once the customer approves it; ``None``: no move waits.
    pending_mandate: Optional[SubscriptionPendingMandate]
    metadata: PayMeshObject
    livemode: bool
    created_at: str
    updated_at: str

    _nested = {
        "pending_lines": SubscriptionLine,
        "transfers": TransferPlanItem,
        "pending_mandate": SubscriptionPendingMandate,
    }


class SubscriptionCharge(PayMeshObject):
    """One billed period of a subscription.

    ``lines`` add up to ``amount``: the plan, and what plan changes owe or credit (empty for older
    charges). ``amount`` 0: a credit paid it; it is ``paid`` with no ``payment_id``.
    """

    OBJECT_NAME = "subscription_charge"
    id: str
    object: str
    subscription_id: str
    plan_id: str
    cycle: int
    period_start: str
    period_end: str
    amount: int
    currency: str
    lines: List[SubscriptionLine]
    status: str
    attempts: int
    next_attempt_at: Optional[str]
    payment_id: Optional[str]
    duplicate_payment_id: Optional[str]
    pay_url: Optional[str]
    failure_code: Optional[str]
    failure_message: Optional[str]
    paid_at: Optional[str]
    livemode: bool
    created_at: str

    _nested = {"lines": SubscriptionLine}


class PlanChangePreview(PayMeshObject):
    """What a change of plan with proration would add to the next payment.

    ``proration`` credits the unused time and charges the rest of the period; it is empty when no
    period is running.
    """

    OBJECT_NAME = "plan_change_preview"
    object: str
    plan_id: str
    proration: List[SubscriptionLine]
    proration_amount: int
    next_payment_amount: int
    currency: str
    next_billing_at: Optional[str]
    #: The frequency after the change; another one starts a new schedule at ``next_billing_at``.
    frequency: str

    _nested = {"proration": SubscriptionLine}


class Invoice(PayMeshObject):
    """A tax invoice of a payment, or a credit note against one (``kind``).

    Prices include tax. An issued document never changes; refunds get credit notes
    automatically. A draft waits for what ``draft_reason`` names; the customer can complete it
    at ``url``. ``buyer`` is masked unless ``expand=["customer_pii"]``.
    """

    OBJECT_NAME = "invoice"
    id: str
    object: str
    kind: str
    status: str
    draft_reason: Optional[str]
    number: Optional[str]
    title: Optional[str]
    issued_at: Optional[str]
    issue_date: Optional[str]
    payment_id: str
    order_id: Optional[str]
    customer_id: Optional[str]
    invoice_id: Optional[str]
    refund_id: Optional[str]
    currency: str
    amount: int
    taxable_amount: int
    tax_amount: int
    amount_credited: int
    lines: List[PayMeshObject]
    taxes: List[PayMeshObject]
    seller: PayMeshObject
    buyer: Optional[PayMeshObject]
    place_of_supply: Optional[PayMeshObject]
    reason: Optional[str]
    note: Optional[str]
    url: Optional[str]
    livemode: bool
    created_at: str


class DisputeEvidence(PayMeshObject):
    """Saved or submitted evidence."""

    file_ids: List[str]
    file_types: Optional[Dict[str, str]]
    evidence: Dict[str, str]
    # The provider's defence reason chosen for this answer.
    defense_reason: Optional[str]
    # The provider's document type of each file, by file ID.
    document_types: Optional[Dict[str, str]]
    handled_externally: Optional[bool]
    submitted_by: Optional[str]
    accepted_by: Optional[str]
    submission_pending_since: Optional[str]
    accept_pending_since: Optional[str]


class DisputeAnswer(PayMeshObject):
    """How a dispute can be answered through PayMesh."""

    evidence: bool
    accept: bool
    file_types: List[str]
    one_file_per_type: bool
    file_required: bool
    max_text: int
    max_file_bytes: int
    # The evidence needs a ``defense_reason`` from ``disputes.list_defense_reasons`` and a
    # document type for each file (``document_types``).
    defense_reasons: Optional[bool]
    # The provider takes documents only; evidence text is refused.
    no_text: Optional[bool]
    # File content types the provider takes. Empty means every type PayMesh accepts.
    content_types: Optional[List[str]]


class DisputeDefenseReasonDocument(PayMeshObject):
    # The provider's document type, used in ``document_types``.
    code: str
    # See ``DisputeDocumentRequirement``.
    requirement: str
    # The provider already holds such a document for this dispute.
    available: Optional[bool]


class DisputeDefenseReason(PayMeshObject):
    """A dispute's defence reason (Adyen). A ``required`` or ``one_or_more`` document must be
    sent unless it is ``available`` or the reason is ``satisfied``."""

    OBJECT_NAME = "defense_reason"
    object: str
    # The provider's code, sent as ``defense_reason``.
    code: str
    # The provider already has what this reason needs.
    satisfied: bool
    documents: List[DisputeDefenseReasonDocument]

    _nested = {"documents": DisputeDefenseReasonDocument}


class Dispute(PayMeshObject):
    OBJECT_NAME = "dispute"
    id: str
    object: str
    payment_id: str
    attempt_id: str
    connection_id: str
    provider: str
    provider_dispute_id: str
    amount: int
    currency: str
    reason: str
    network_reason_code: Optional[str]
    status: str
    evidence_due_by: Optional[str]
    evidence_submitted_at: Optional[str]
    evidence: Optional[DisputeEvidence]
    answer: Optional[DisputeAnswer]
    closed_at: Optional[str]
    created_at: str
    updated_at: str
    livemode: bool

    _nested = {"evidence": DisputeEvidence, "answer": DisputeAnswer}


class EventData(PayMeshObject):
    """``object`` is resolved to the matching model (``Payment``, ``Refund``...) by its ``object`` field."""

    object: Any
    previous_attributes: Optional[Dict[str, Any]]
    attempt: Optional[PaymentAttempt]
    changed_fields: Optional[List[str]]
    """``customer.updated``: the fields that changed; the customer in ``object`` is masked."""
    via: Optional[str]
    """``customer.updated``: ``api`` or ``customer_portal`` (the customer)."""

    _nested = {"attempt": PaymentAttempt}


class Event(PayMeshObject):
    OBJECT_NAME = "event"
    id: str
    object: str
    type: str
    api_version: str
    created_at: str
    livemode: bool
    tenant_id: str
    data: EventData
    sequence: int

    _nested = {"data": EventData}


# --------------------------------------------------------------------------------------------
# Administration


class AdapterRef(PayMeshObject):
    code: str
    version: str
    maturity: str


class Connection(PayMeshObject):
    OBJECT_NAME = "provider_connection"
    id: str
    object: str
    provider: str
    display_name: str
    environment: str
    status: str
    enabled_methods: List[str]
    currencies: List[str]
    limits: Dict[str, Any]
    fees: List[PayMeshObject]
    settings: Dict[str, Any]
    allow_experimental: bool
    credential_fingerprint: str
    webhook_url: str
    adapter: AdapterRef
    verified_at: Optional[str]
    created_at: str
    updated_at: str

    _nested = {"adapter": AdapterRef}


class HealthWindow(PayMeshObject):
    requests: int
    provider_failures: int
    failure_ratio: float
    p95_ms: int


class MethodHealth(PayMeshObject):
    method: str
    state: str
    opened_at: Optional[str]
    window: HealthWindow
    updated_at: str

    _nested = {"window": HealthWindow}


class ConnectionHealth(PayMeshObject):
    connection_id: str
    methods: List[MethodHealth]

    _nested = {"methods": MethodHealth}


class Adapter(PayMeshObject):
    code: str
    display_name: str
    version: str
    maturity: str
    docs_url: Optional[str]
    credentials: List[PayMeshObject]
    settings_schema: Any
    methods: List[PayMeshObject]
    currencies: List[str]
    live_allowed: bool
    setup: List[str]
    """What to do in the provider's dashboard, in order."""
    webhook_events: List[str]
    """The events to choose for the webhook in the provider's dashboard."""
    plugin: Optional[PayMeshObject]
    """Set for an out-of-process adapter plugin: kind, state (up, down, starting), since, restarts."""


class RoutingPolicyVersion(PayMeshObject):
    version: int
    created_by: str
    created_at: str
    document_sha256: str


class RoutingPolicy(PayMeshObject):
    OBJECT_NAME = "routing_policy"
    id: str
    object: str
    name: str
    description: Optional[str]
    active_version: Optional[int]
    draft: Dict[str, Any]
    versions: List[RoutingPolicyVersion]
    created_at: str

    _nested = {"versions": RoutingPolicyVersion}


class ValidationIssue(PayMeshObject):
    path: str
    code: str
    message: str


class ValidationResult(PayMeshObject):
    valid: bool
    issues: List[ValidationIssue]

    _nested = {"issues": ValidationIssue}


class RoutingDecision(PayMeshObject):
    """Routing decision (spec 06 §6.11). Fields beyond ``id``/``payment_id`` are passed through."""

    OBJECT_NAME = "routing_decision"
    id: Optional[str]
    object: str
    payment_id: Optional[str]
    created_at: Optional[str]


class Alert(PayMeshObject):
    OBJECT_NAME = "alert"
    id: str
    object: str
    kind: str
    severity: str
    status: str
    summary: str
    details: Dict[str, Any]
    url: str
    opened_at: str
    ended_at: Optional[str]
    livemode: bool


class AlertChannel(PayMeshObject):
    OBJECT_NAME = "alert_channel"
    id: str
    object: str
    type: str
    name: str
    target: str
    alerts: List[str]
    status: str
    last_sent_at: Optional[str]
    last_error: Optional[str]
    last_error_at: Optional[str]
    secret: Optional[str]
    livemode: bool
    created_at: str


class CustomerMessageKind:
    """Kinds of customer message a message endpoint can ask for (``TEST`` is only sent by
    ``message_endpoints.test``)."""

    PAYMENT_LINK = "payment_link"
    PAYMENT_LINK_REMINDER = "payment_link_reminder"
    SUBSCRIPTION_APPROVAL = "subscription_approval"
    SUBSCRIPTION_STARTED = "subscription_started"
    SUBSCRIPTION_PAYMENT_FAILED = "subscription_payment_failed"
    SUBSCRIPTION_CANCELLED = "subscription_cancelled"
    SUBSCRIPTION_CONTINUES = "subscription_continues"
    SUBSCRIPTION_PRICE_CHANGE = "subscription_price_change"
    RECEIPT = "receipt"
    TEST = "test"


class MessageEndpoint(PayMeshObject):
    """Your https endpoint for SMS or WhatsApp messages to customers. PayMesh posts each message
    there (:class:`CustomerMessagePayload`, signed like a webhook) and your endpoint sends it with
    your own provider. ``secret`` is only in the create response."""

    OBJECT_NAME = "message_endpoint"
    id: str
    object: str
    channel: str
    target: str
    kinds: List[str]
    status: str
    last_sent_at: Optional[str]
    last_error: Optional[str]
    last_error_at: Optional[str]
    secret: Optional[str]
    deleted: Optional[bool]
    livemode: bool
    created_at: str


class MessageEndpointTest(PayMeshObject):
    OBJECT_NAME = "message_endpoint_test"
    object: str
    message_id: str
    delivered: bool
    error: Optional[str]


class CustomerMessage(PayMeshObject):
    """A message sent to a customer: ``to`` is masked and the text is not kept."""

    OBJECT_NAME = "customer_message"
    id: str
    object: str
    endpoint_id: str
    channel: str
    kind: str
    object_type: str
    object_id: str
    to: str
    status: str
    attempts: int
    last_error: Optional[str]
    livemode: bool
    created_at: str
    sent_at: Optional[str]


class CustomerMessagePayload(PayMeshObject):
    """What a message endpoint receives (``Webhook.construct_customer_message``). ``text`` is
    ready to send as SMS; for WhatsApp use ``template`` (the kind) and ``variables``. Dedupe on
    ``id``."""

    id: str
    object: str
    kind: str
    channel: str
    to: str
    text: str
    template: str
    variables: Dict[str, str]
    object_type: str
    object_id: str
    livemode: bool
    created_at: str


class ReportSchedule(PayMeshObject):
    """A report e-mailed to members of the account for the last day, week or month in the
    account's time zone: a ``summary`` of the business, or an ``export`` of the records (a link
    to it in the dashboard). ``weekday`` is for ``weekly`` (1 Monday, 7 Sunday), ``month_day``
    for ``monthly``; ``currency`` is for summaries, ``objects`` and ``format`` for exports.
    ``next_run_at`` is ``None`` while paused."""

    OBJECT_NAME = "report_schedule"
    id: str
    object: str
    kind: str
    name: str
    frequency: str
    weekday: Optional[int]
    month_day: Optional[int]
    hour: int
    currency: Optional[str]
    objects: Optional[List[str]]
    format: Optional[str]
    recipients: List[str]
    status: str
    next_run_at: Optional[str]
    livemode: bool
    created_at: str
    updated_at: str


class ReportRun(PayMeshObject):
    """One report sent by a schedule. ``manual`` is true when sent with
    ``report_schedules.send``; ``recipients`` is how many members it was e-mailed to;
    ``export_id`` is for export reports and ``error`` says why it was not sent."""

    OBJECT_NAME = "report_run"
    id: str
    object: str
    schedule_id: str
    period_from: str
    period_to: str
    manual: bool
    status: str
    export_id: Optional[str]
    recipients: int
    error: Optional[str]
    created_at: str
    sent_at: Optional[str]


class ReportRecipient(PayMeshObject):
    """An active member of the account who may receive a kind of report
    (``report_schedules.list_recipients``); put ``id`` in ``recipients``."""

    OBJECT_NAME = "report_recipient"
    id: str
    object: str
    name: Optional[str]
    email: str
    role: str


class DeletedObject(PayMeshObject):
    """The response of a delete that returns no object: ``id``, ``object`` and ``deleted``."""

    id: str
    object: str
    deleted: bool


class WebhookEndpoint(PayMeshObject):
    OBJECT_NAME = "webhook_endpoint"
    id: str
    object: str
    url: str
    events: List[str]
    api_version: str
    description: Optional[str]
    status: str
    secret: Optional[str]
    created_at: str


class WebhookDelivery(PayMeshObject):
    OBJECT_NAME = "webhook_delivery"
    id: str
    endpoint_id: str
    event_id: str
    event_type: str
    status: str
    attempt_count: int
    next_attempt_at: Optional[str]
    last_status_code: Optional[int]
    last_error: Optional[str]
    last_response_excerpt: Optional[str]
    delivered_at: Optional[str]
    created_at: str


class ApiKey(PayMeshObject):
    OBJECT_NAME = "api_key"
    id: str
    object: str
    name: str
    kind: str
    environment: str
    scopes: List[str]
    ip_allowlist: List[str]
    prefix: str
    secret: Optional[str]
    expires_at: Optional[str]
    last_used_at: Optional[str]
    revoked_at: Optional[str]
    created_at: str
    # Minor units over any 24 hours, per currency; None when the key has no limit.
    daily_refund_limit: Optional[int]


class ReconciliationSummary(PayMeshObject):
    counts: Dict[str, int]
    amounts: Dict[str, int]
    fees_actual: int
    fees_estimated: int
    net_settled: int


class ReconciliationRun(PayMeshObject):
    OBJECT_NAME = "reconciliation_run"
    id: str
    object: str
    connection_id: str
    source: str
    file_id: Optional[str]
    period_start: str
    period_end: str
    status: str
    summary: Optional[ReconciliationSummary]
    # See ``ReconciliationRunOrigin``.
    origin: Optional[str]
    created_at: str
    completed_at: Optional[str]

    _nested = {"summary": ReconciliationSummary}


class ReconciliationItem(PayMeshObject):
    OBJECT_NAME = "reconciliation_item"
    id: str
    run_id: str
    outcome: str
    paymesh_object_type: Optional[str]
    paymesh_object_id: Optional[str]
    details: Any
    resolution: Optional[str]
    resolved_by: Optional[str]
    resolved_at: Optional[str]
    note: Optional[str]


class AnalyticsSummaryRow(PayMeshObject):
    connection_id: Optional[str]
    provider: Optional[str]
    method: Optional[str]
    attempts: int
    succeeded: int
    failed: int
    abandoned: int
    success_rate: float
    success_rate_ci: List[float]
    enough_data: bool
    latency_p50_ms: int
    latency_p95_ms: int
    amount_succeeded: int
    estimated_fees: int


class AnalyticsSummary(PayMeshObject):
    """``from`` is a Python keyword: read it as ``summary["from"]``."""

    to: str
    rows: List[AnalyticsSummaryRow]

    _nested = {"rows": AnalyticsSummaryRow}


class TimeseriesPoint(PayMeshObject):
    t: str
    value: float
    n: int


class Timeseries(PayMeshObject):
    metric: str
    interval: str
    points: List[TimeseriesPoint]

    _nested = {"points": TimeseriesPoint}


class Overview(PayMeshObject):
    today: PayMeshObject
    by_method: List[PayMeshObject]
    breakers_open: List[PayMeshObject]
    unknown_outcomes: int
    webhook_health: PayMeshObject
    reconciliation_discrepancies: int


class SubscriptionMetricsCurrent(PayMeshObject):
    """MRR at the moment of the request, in minor units. ``arr`` is ``mrr`` × 12; ``arpu`` is MRR
    per customer, rounded down; ``subscriptions`` counts those that count in MRR."""

    mrr: int
    arr: int
    subscriptions: int
    customers: int
    arpu: int


class SubscriptionMetricsPeriod(PayMeshObject):
    """One day, week or month. Amounts in minor units; ``contraction`` and ``churn`` are negative
    and ``net_new`` is the sum of the five movements. Rates are fractions (0.05 is 5 %), ``None``
    when the period started with nothing to lose."""

    start: str
    end: str
    mrr_start: int
    mrr_end: int
    new: int
    expansion: int
    reactivation: int
    contraction: int
    churn: int
    net_new: int
    subscriptions_start: int
    subscriptions_end: int
    new_subscriptions: int
    churned_subscriptions: int
    subscription_churn_rate: Optional[float]
    revenue_churn_rate: Optional[float]


class SubscriptionMetrics(PayMeshObject):
    """Monthly recurring revenue in one currency, with periods in the account's time zone.

    ``from`` is a Python keyword: read it as ``metrics["from"]``.
    """

    OBJECT_NAME = "subscription_metrics"
    object: str
    currency: str
    timezone: str
    interval: str
    to: str
    current: SubscriptionMetricsCurrent
    periods: List[SubscriptionMetricsPeriod]

    _nested = {"current": SubscriptionMetricsCurrent, "periods": SubscriptionMetricsPeriod}


class MrrMovement(PayMeshObject):
    """One change of a subscription's MRR. ``kind`` is a :class:`MrrMovementKind` value;
    ``subscriber_delta`` is 1 when the subscription starts counting, -1 when it stops."""

    OBJECT_NAME = "mrr_movement"
    id: str
    object: str
    subscription_id: str
    customer_id: str
    plan_id: str
    currency: str
    kind: str
    mrr_delta: int
    mrr_after: int
    subscriber_delta: int
    status: str
    occurred_at: str
    livemode: bool


class AnalyticsRevenueKPIs(PayMeshObject):
    """The totals of a period, amounts in minor units. ``success_rate`` is succeeded / payments
    that reached a provider and ended; ``refund_rate`` is refunded_amount / gross_volume;
    ``dispute_rate`` is disputes / succeeded; ``net_volume`` is gross_volume − refunded_amount −
    disputes_lost_amount. ``estimated_fees`` come from the connections' fee schedules."""

    payments: int
    succeeded: int
    failed: int
    success_rate: float
    gross_volume: int
    average_order_value: int
    refunds: int
    refunded_amount: int
    refund_rate: float
    disputes: int
    disputed_amount: int
    disputes_lost_amount: int
    dispute_rate: float
    net_volume: int
    fees_reported: int
    estimated_fees: int
    customers: int


class AnalyticsRevenueChange(PayMeshObject):
    """Changes of amounts and counts are fractions (0.12 is 12 % more), ``None`` when the period
    before had none; changes of rates are differences."""

    gross_volume: Optional[float]
    net_volume: Optional[float]
    succeeded: Optional[float]
    average_order_value: Optional[float]
    customers: Optional[float]
    success_rate: float
    refund_rate: float
    dispute_rate: float


class AnalyticsRevenuePeriod(PayMeshObject):
    """One day, week or month of the revenue series. Amounts in minor units."""

    start: str
    end: str
    payments: int
    succeeded: int
    success_rate: float
    gross_volume: int
    refunded_amount: int
    disputes_lost_amount: int
    net_volume: int
    average_order_value: int


class AnalyticsRevenue(PayMeshObject):
    """Revenue of a range in one currency, compared with the period of the same length before it
    (``previous``), and per day, week or month in the account's time zone.

    ``from`` is a Python keyword: read it as ``revenue["from"]``.
    """

    OBJECT_NAME = "analytics_revenue"
    object: str
    currency: str
    timezone: str
    interval: str
    to: str
    current: AnalyticsRevenueKPIs
    previous: AnalyticsRevenueKPIs
    change: AnalyticsRevenueChange
    periods: List[AnalyticsRevenuePeriod]
    label: str

    _nested = {
        "current": AnalyticsRevenueKPIs,
        "previous": AnalyticsRevenueKPIs,
        "change": AnalyticsRevenueChange,
        "periods": AnalyticsRevenuePeriod,
    }


class AnalyticsBreakdownRow(PayMeshObject):
    """One value of the dimension. ``key`` is empty when the payments have none; ``label`` names
    it where there is a name (a connection's display name, a weekday); ``provider`` is set on
    connection rows. Shares are fractions of all payments (failed payments for failure
    dimensions) and of the gross volume."""

    key: str
    label: Optional[str]
    provider: Optional[str]
    payments: int
    succeeded: int
    failed: int
    success_rate: float
    gross_volume: int
    failed_amount: int
    average_order_value: int
    payment_share: float
    volume_share: float


class AnalyticsBreakdown(PayMeshObject):
    """Payments of a range split by a dimension (an :class:`AnalyticsBreakdownDimension` value).
    ``other`` sums the rows past the limit, ``None`` when there are none.

    ``from`` is a Python keyword: read it as ``breakdown["from"]``.
    """

    OBJECT_NAME = "analytics_breakdown"
    object: str
    dimension: str
    currency: str
    timezone: str
    to: str
    rows: List[AnalyticsBreakdownRow]
    other: Optional[AnalyticsBreakdownRow]
    label: str

    _nested = {"rows": AnalyticsBreakdownRow, "other": AnalyticsBreakdownRow}


class AnalyticsTopCustomer(PayMeshObject):
    """A customer by what they paid in the range; ``lifetime_value`` counts all their succeeded
    payments to date in the currency."""

    customer_id: str
    reference: Optional[str]
    payments: int
    gross_volume: int
    lifetime_value: int
    first_paid_at: str
    last_paid_at: str


class AnalyticsCustomers(PayMeshObject):
    """Who paid in a range. Paying customers had a succeeded payment in it: new ones their first,
    returning ones had paid before; repeat customers paid more than once. Guest payments
    succeeded without a customer. Per-customer averages are rounded down.

    ``from`` is a Python keyword: read it as ``customers["from"]``.
    """

    OBJECT_NAME = "analytics_customers"
    object: str
    currency: str
    timezone: str
    to: str
    paying_customers: int
    new_customers: int
    returning_customers: int
    repeat_customers: int
    repeat_rate: float
    customers_created: int
    revenue_per_customer: int
    payments_per_customer: float
    average_lifetime_value: int
    guest_payments: int
    guest_volume: int
    customer_volume: int
    top_customers: List[AnalyticsTopCustomer]
    label: str

    _nested = {"top_customers": AnalyticsTopCustomer}


class AnalyticsFunnelStep(PayMeshObject):
    """One step of a funnel; ``rate`` is its count over the first step's."""

    step: str
    count: int
    rate: float


class AnalyticsFunnel(PayMeshObject):
    """Where payments are lost in a range, counts of every currency: ``checkout`` (created,
    payment_started, completed), ``payments`` (created, reached_provider, succeeded) and
    ``payment_links`` (created, paid, completed). ``failed``, ``abandoned`` and ``pending`` are the
    drop-offs of payments that reached a provider; ``recovered_by_retry`` counts successes that
    needed more than one attempt.

    ``from`` is a Python keyword: read it as ``funnel["from"]``.
    """

    OBJECT_NAME = "analytics_funnel"
    object: str
    to: str
    checkout: List[AnalyticsFunnelStep]
    checkout_closed: int
    payments: List[AnalyticsFunnelStep]
    failed: int
    abandoned: int
    pending: int
    recovered_by_retry: int
    payment_links: List[AnalyticsFunnelStep]
    label: str

    _nested = {
        "checkout": AnalyticsFunnelStep,
        "payments": AnalyticsFunnelStep,
        "payment_links": AnalyticsFunnelStep,
    }


# --------------------------------------------------------------------------------------------
# Known enum values. Fields are typed ``str``: compare against these constants, and always
# handle values not listed here (the API may add new ones).


class PaymentStatus:
    CREATED = "created"
    REQUIRES_REVIEW = "requires_review"
    REQUIRES_CUSTOMER_ACTION = "requires_customer_action"
    PROCESSING = "processing"
    AUTHORIZED = "authorized"
    SUCCEEDED = "succeeded"
    FAILED = "failed"
    CANCELLED = "cancelled"
    EXPIRED = "expired"


class AttemptStatus:
    INITIALIZED = "initialized"
    REQUEST_SENT = "request_sent"
    REQUIRES_ACTION = "requires_action"
    PROCESSING = "processing"
    AUTHORIZED = "authorized"
    SUCCEEDED = "succeeded"
    FAILED = "failed"
    CANCELLED = "cancelled"
    EXPIRED = "expired"
    UNKNOWN = "unknown"


class RefundStatus:
    PENDING = "pending"
    PROCESSING = "processing"
    SUCCEEDED = "succeeded"
    FAILED = "failed"
    UNKNOWN = "unknown"
    CANCELLED = "cancelled"


class CheckoutSessionStatus:
    OPEN = "open"
    COMPLETE = "complete"
    EXPIRED = "expired"
    CANCELLED = "cancelled"


class MandateStatus:
    CREATED = "created"
    REQUIRES_CUSTOMER_ACTION = "requires_customer_action"
    PENDING_CONFIRMATION = "pending_confirmation"
    ACTIVE = "active"
    PAUSED = "paused"
    REVOKED = "revoked"
    EXPIRED = "expired"
    FAILED = "failed"


class SubscriptionStatus:
    INCOMPLETE = "incomplete"
    ACTIVE = "active"
    PAST_DUE = "past_due"
    UNPAID = "unpaid"
    PAUSED = "paused"
    CANCELLED = "cancelled"
    COMPLETED = "completed"


class MrrMovementKind:
    NEW = "new"
    EXPANSION = "expansion"
    CONTRACTION = "contraction"
    CHURN = "churn"
    """Cancelled, completed, unpaid or paused."""
    REACTIVATION = "reactivation"
    """Counts again after a churn."""


class AnalyticsBreakdownDimension:
    """What ``admin.analytics.breakdown(dimension=...)`` splits payments by."""

    METHOD = "method"
    PROVIDER = "provider"
    CONNECTION = "connection"
    SOURCE = "source"
    """``subscription``, ``mandate``, ``payment_link``, ``payment_page``, ``checkout``, ``saved_method`` or
    ``api``."""
    CHANNEL = "channel"
    CARD_NETWORK = "card_network"
    CARD_TYPE = "card_type"
    CARD_COUNTRY = "card_country"
    UPI_APP = "upi_app"
    BANK = "bank"
    WALLET = "wallet"
    FAILURE_CODE = "failure_code"
    """Failed payments only."""
    FAILURE_CATEGORY = "failure_category"
    """Failed payments only."""
    HOUR_OF_DAY = "hour_of_day"
    """Local hour 0–23; every key is returned, in order."""
    DAY_OF_WEEK = "day_of_week"
    """1 Monday – 7 Sunday; every key is returned, in order."""
    WEEKDAY_HOUR = "weekday_hour"
    """``<day>-<hour>``; every key is returned, in order."""


class PaymentLinkStatus:
    ACTIVE = "active"
    INACTIVE = "inactive"
    EXPIRED = "expired"
    COMPLETED = "completed"


class PaymentMethodTokenStatus:
    ACTIVE = "active"
    DETACHED = "detached"
    """Only in the ``payment_method.detached`` event: the method can no longer be used."""


class ExportStatus:
    QUEUED = "queued"
    RUNNING = "running"
    COMPLETED = "completed"
    FAILED = "failed"


class ExportObject:
    PAYMENTS = "payments"
    REFUNDS = "refunds"
    ATTEMPTS = "attempts"
    EVENTS = "events"
    DISPUTES = "disputes"
    CUSTOMERS = "customers"
    RECONCILIATION_ITEMS = "reconciliation_items"
    INVOICES = "invoices"
    TRANSFERS = "transfers"
    TRANSFER_ENTRIES = "transfer_entries"
    CUSTOMER_DATA = "customer_data"
    """The only object of a customer data export (``customers.export_data``)."""


class ExportFormat:
    CSV = "csv"
    JSONL = "jsonl"
    JSON = "json"
    """Only for a customer data export."""


class PaymentLinkAmountType:
    FIXED = "fixed"
    CUSTOMER_CHOICE = "customer_choice"
    """The customer chooses the amount; ``amount`` is the suggestion."""


class PaymentPageStatus:
    ACTIVE = "active"
    INACTIVE = "inactive"
    EXPIRED = "expired"


class PaymentPageItemAmountType:
    FIXED = "fixed"
    CUSTOMER_CHOICE = "customer_choice"
    """The customer types the amount; ``amount`` is the suggestion."""


class PaymentPageFieldType:
    TEXT = "text"
    TEXTAREA = "textarea"
    NUMBER = "number"
    DATE = "date"
    SELECT = "select"
    CHECKBOX = "checkbox"


class PaymentPageOrderStatus:
    OPEN = "open"
    PAID = "paid"


class CouponAppliesTo:
    """Where a coupon can be used (``Coupon.applies_to``)."""

    SUBSCRIPTIONS = "subscriptions"
    PAYMENT_PAGES = "payment_pages"
    """Customers type its ``code`` on payment pages with ``allow_coupons``."""


class BatchType:
    PAYMENT_LINKS = "payment_links"
    REFUNDS = "refunds"


class BatchStatus:
    PENDING = "pending"
    RUNNING = "running"
    COMPLETED = "completed"
    """Every row was tried; some may have failed."""
    CANCELLED = "cancelled"


class BatchRowStatus:
    PENDING = "pending"
    CREATED = "created"
    FAILED = "failed"
    SKIPPED = "skipped"
    """The batch was cancelled first."""


class QRCodeStatus:
    CREATING = "creating"
    """The provider has not confirmed the code yet."""
    ACTIVE = "active"
    CLOSED = "closed"
    FAILED = "failed"
    """The provider refused the code (``failure_message``)."""


class QRCodeUsage:
    SINGLE_USE = "single_use"
    """One payment of a fixed amount, then the code closes."""
    MULTIPLE_USE = "multiple_use"


class QRCodeCloseReason:
    PAID = "paid"
    CLOSED = "closed"
    EXPIRED = "expired"


class VirtualAccountStatus:
    CREATING = "creating"
    """The provider has not confirmed the account yet."""
    ACTIVE = "active"
    CLOSED = "closed"
    FAILED = "failed"
    """The provider refused the account (``failure_message``)."""


class VirtualAccountReceiver:
    BANK_ACCOUNT = "bank_account"
    """An account number with IFSC."""
    VPA = "vpa"
    """A UPI ID."""


class VirtualAccountCloseReason:
    CLOSED = "closed"
    EXPIRED = "expired"
    IDLE = "idle"
    """The provider closed it after long without credits."""


class BankTransferMode:
    NEFT = "NEFT"
    RTGS = "RTGS"
    IMPS = "IMPS"
    UPI = "UPI"


class TransferRecipientStatus:
    ACTIVE = "active"
    DISABLED = "disabled"
    """No new transfers."""


class TransferStatus:
    CREATING = "creating"
    """The provider did not answer in time; PayMesh looks for the transfer and never sends it
    again (it fails after a day if the provider never shows it)."""
    PENDING = "pending"
    PROCESSED = "processed"
    """The money reached the recipient's account at the provider."""
    FAILED = "failed"
    """The provider refused it or it failed there (``failure_code``, ``failure_message``)."""
    REVERSED = "reversed"
    PARTIALLY_REVERSED = "partially_reversed"


class TransferReversalStatus:
    CREATING = "creating"
    SUCCEEDED = "succeeded"
    FAILED = "failed"


class TransferPlanStatus:
    PENDING = "pending"
    """The payment is not captured yet."""
    DONE = "done"
    """Its transfers were made (``transfer_ids``; see each transfer's own status)."""
    FAILED = "failed"
    """They could not be made (``failure_message``)."""
    SKIPPED = "skipped"
    """The payment was not captured (failed, expired, cancelled, or not captured within 30 days)."""


class RefundTransferReversalStatus:
    PENDING = "pending"
    """The refund has not succeeded yet; nothing is taken back before."""
    REVERSING = "reversing"
    """Its reversals are being made."""
    DONE = "done"
    """Every reversal succeeded (``reversal_ids``), or nothing was left to take back."""
    FAILED = "failed"
    """One could not be made (``failure_message``); reverse the rest yourself."""
    SKIPPED = "skipped"
    """The refund did not succeed."""


class ReportScheduleKind:
    SUMMARY = "summary"
    """Sales, refunds, disputes, customers, payment methods and failures."""
    EXPORT = "export"
    """An export of the records, linked in the e-mail."""


class ReportScheduleFrequency:
    DAILY = "daily"
    WEEKLY = "weekly"
    MONTHLY = "monthly"


class ReportScheduleStatus:
    ACTIVE = "active"
    PAUSED = "paused"


class ReportRunStatus:
    PENDING = "pending"
    SENT = "sent"
    FAILED = "failed"


class InvoiceStatus:
    DRAFT = "draft"
    ISSUED = "issued"


class DisputeStatus:
    NEEDS_RESPONSE = "needs_response"
    UNDER_REVIEW = "under_review"
    WON = "won"
    LOST = "lost"
    ACCEPTED = "accepted"
    WARNING_NEEDS_RESPONSE = "warning_needs_response"
    WARNING_CLOSED = "warning_closed"


class DisputeDocumentRequirement:
    """How a defence reason needs a document type: ``REQUIRED`` and ``OPTIONAL`` take one
    file, ``ONE_OR_MORE`` several."""

    REQUIRED = "required"
    ONE_OR_MORE = "one_or_more"
    OPTIONAL = "optional"
    ALTERNATIVE = "alternative"


class NextActionType:
    REDIRECT = "redirect"
    UPI_INTENT = "upi_intent"
    UPI_QR = "upi_qr"
    UPI_COLLECT_PENDING = "upi_collect_pending"
    SDK_HANDOFF = "sdk_handoff"
    DISPLAY_BANK_TRANSFER = "display_bank_transfer"
    AWAIT_OTP = "await_otp"


class PaymentMethodType:
    UPI = "upi"
    CARD = "card"
    NETBANKING = "netbanking"
    WALLET = "wallet"
    EMI = "emi"
    BNPL = "bnpl"
    BANK_TRANSFER = "bank_transfer"
    PAYLATER = "paylater"
    INTERNATIONAL_APM = "international_apm"


class CaptureMethod:
    AUTOMATIC = "automatic"
    MANUAL = "manual"


class ConnectionStatus:
    ACTIVE = "active"
    DISABLED_FOR_NEW_PAYMENTS = "disabled_for_new_payments"
    DISABLED = "disabled"


class WebhookEndpointStatus:
    ACTIVE = "active"
    PAUSED = "paused"
    DISABLED = "disabled"


class WebhookDeliveryStatus:
    PENDING = "pending"
    SUCCEEDED = "succeeded"
    FAILED = "failed"
    DEAD = "dead"


class ReconciliationRunStatus:
    QUEUED = "queued"
    RUNNING = "running"
    COMPLETED = "completed"
    FAILED = "failed"


class ReconciliationRunOrigin:
    """Who started a reconciliation run."""

    MANUAL = "manual"
    SCHEDULED = "scheduled"
    # A report the provider announced, downloaded and imported by PayMesh.
    PROVIDER_REPORT = "provider_report"


class ApiKeyKind:
    SECRET = "secret"
    RESTRICTED = "restricted"
    PUBLISHABLE = "publishable"


class EventType:
    PAYMENT_CREATED = "payment.created"
    PAYMENT_REQUIRES_REVIEW = "payment.requires_review"
    PAYMENT_REQUIRES_ACTION = "payment.requires_action"
    PAYMENT_PROCESSING = "payment.processing"
    PAYMENT_AUTHORIZED = "payment.authorized"
    PAYMENT_SUCCEEDED = "payment.succeeded"
    PAYMENT_FAILED = "payment.failed"
    PAYMENT_ATTEMPT_FAILED = "payment.attempt_failed"
    PAYMENT_CANCELLED = "payment.cancelled"
    PAYMENT_EXPIRED = "payment.expired"
    PAYMENT_CAPTURE_FAILED = "payment.capture_failed"
    PAYMENT_DUPLICATE_DETECTED = "payment.duplicate_detected"
    REFUND_CREATED = "refund.created"
    REFUND_PROCESSING = "refund.processing"
    REFUND_SUCCEEDED = "refund.succeeded"
    REFUND_FAILED = "refund.failed"
    REFUND_REVERSED = "refund.reversed"
    MANDATE_REQUIRES_ACTION = "mandate.requires_action"
    MANDATE_ACTIVE = "mandate.active"
    MANDATE_PAUSED = "mandate.paused"
    MANDATE_REVOKED = "mandate.revoked"
    MANDATE_EXPIRED = "mandate.expired"
    MANDATE_FAILED = "mandate.failed"
    SUBSCRIPTION_CREATED = "subscription.created"
    SUBSCRIPTION_ACTIVE = "subscription.active"
    SUBSCRIPTION_PAST_DUE = "subscription.past_due"
    SUBSCRIPTION_UNPAID = "subscription.unpaid"
    SUBSCRIPTION_PAUSED = "subscription.paused"
    SUBSCRIPTION_CANCELLED = "subscription.cancelled"
    SUBSCRIPTION_COMPLETED = "subscription.completed"
    SUBSCRIPTION_UPDATED = "subscription.updated"
    SUBSCRIPTION_CHARGE_PAID = "subscription_charge.paid"
    SUBSCRIPTION_CHARGE_FAILED = "subscription_charge.failed"
    SUBSCRIPTION_CHARGE_DUPLICATE_PAYMENT = "subscription_charge.duplicate_payment"
    INVOICE_ISSUED = "invoice.issued"
    CREDIT_NOTE_ISSUED = "credit_note.issued"
    DISPUTE_CREATED = "dispute.created"
    DISPUTE_UPDATED = "dispute.updated"
    DISPUTE_CLOSED = "dispute.closed"
    DISPUTE_EVIDENCE_DUE_SOON = "dispute.evidence_due_soon"
    CHECKOUT_SESSION_COMPLETED = "checkout_session.completed"
    CHECKOUT_SESSION_EXPIRED = "checkout_session.expired"
    PAYMENT_LINK_PAID = "payment_link.paid"
    PAYMENT_LINK_COMPLETED = "payment_link.completed"
    PAYMENT_LINK_EXPIRED = "payment_link.expired"
    PAYMENT_PAGE_ORDER_PAID = "payment_page_order.paid"
    BATCH_COMPLETED = "batch.completed"
    QR_CODE_CREATED = "qr_code.created"
    QR_CODE_CLOSED = "qr_code.closed"
    VIRTUAL_ACCOUNT_CREATED = "virtual_account.created"
    VIRTUAL_ACCOUNT_CLOSED = "virtual_account.closed"
    TRANSFER_PROCESSED = "transfer.processed"
    TRANSFER_FAILED = "transfer.failed"
    TRANSFER_REVERSED = "transfer.reversed"
    TRANSFER_PLAN_FAILED = "transfer_plan.failed"
    REFUND_TRANSFER_REVERSAL_FAILED = "refund_transfer_reversal.failed"
    PAYMENT_METHOD_ATTACHED = "payment_method.attached"
    PAYMENT_METHOD_DETACHED = "payment_method.detached"
    CUSTOMER_UPDATED = "customer.updated"
    CONNECTION_HEALTH_CHANGED = "connection.health_changed"
    CONNECTION_CREDENTIALS_INVALID = "connection.credentials_invalid"
    RECONCILIATION_COMPLETED = "reconciliation.completed"
    RECONCILIATION_DISCREPANCY_DETECTED = "reconciliation.discrepancy_detected"
    SETTLEMENT_REPORTED = "settlement.reported"
