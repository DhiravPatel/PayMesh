"""Synchronous API resources.

This file is the source of truth: ``_async_resources.py`` is generated from it by
``scripts/generate_async.py`` (a test fails when the two drift apart).

Every method accepts the request options of :class:`paymesh.RequestOptions` as keyword
arguments (``idempotency_key``, ``paymesh_version``, ``timeout``, ``tenant``,
``extra_headers``, ``max_retries``) in addition to the API parameters.
"""

from __future__ import annotations

from typing import TYPE_CHECKING, Any

from ._base_client import NULL as _NULL
from ._base_client import path_param as _p
from ._models import (
    Alert,
    AlertChannel,
    Adapter,
    AnalyticsBreakdown,
    AnalyticsCustomers,
    AnalyticsFunnel,
    AnalyticsRevenue,
    AnalyticsSummary,
    ApiKey,
    Batch,
    BatchRow,
    CheckoutSession,
    Connection,
    ConnectionHealth,
    Customer,
    CustomerMessage,
    CustomerPortalSession,
    Dispute,
    DisputeDefenseReason,
    Event,
    MessageEndpoint,
    MessageEndpointTest,
    DeletedObject,
    Export,
    Invoice,
    Mandate,
    MrrMovement,
    Coupon,
    Plan,
    PlanChangePreview,
    Subscription,
    SubscriptionCharge,
    SubscriptionCreditRefund,
    SubscriptionMetrics,
    Overview,
    Payment,
    PaymentLink,
    PaymentMethodToken,
    PaymentPage,
    PaymentPageOrder,
    PayMeshObject,
    QRCode,
    ReconciliationItem,
    ReconciliationRun,
    Refund,
    RefundTransferReversal,
    ReportRecipient,
    ReportRun,
    ReportSchedule,
    RoutingDecision,
    RoutingPolicy,
    RoutingPolicyVersion,
    Timeline,
    Timeseries,
    ValidationResult,
    Transfer,
    TransferPlan,
    TransferRecipient,
    TransferEntry,
    TransferReversal,
    TransferTotal,
    VirtualAccount,
    WebhookDelivery,
    WebhookEndpoint,
)
from ._pagination import Page
from ._resource_base import SyncResource

if TYPE_CHECKING:
    from typing_extensions import Unpack

    from ._params import (
        AlertChannelCreateParams,
        AlertChannelUpdateParams,
        AlertListParams,
        CustomerMessageListParams,
        MessageEndpointCreateParams,
        MessageEndpointTestParams,
        MessageEndpointUpdateParams,
        AnalyticsBreakdownParams,
        AnalyticsCustomersParams,
        AnalyticsFunnelParams,
        AnalyticsParams,
        AnalyticsRevenueParams,
        ApiKeyCreateParams,
        ApiKeyRollParams,
        ApiKeyUpdateParams,
        BatchCreateParams,
        BatchListParams,
        BatchRowListParams,
        CheckoutSessionCreateParams,
        ConnectionCreateParams,
        ConnectionHealthOverrideParams,
        ConnectionListParams,
        ConnectionEnableParams,
        ConnectionRotateCredentialsParams,
        ConnectionTestPaymentParams,
        ConnectionUpdateParams,
        CustomerCreateParams,
        CustomerListParams,
        CustomerPortalSessionCreateParams,
        CustomerPortalSessionListParams,
        CustomerRetrieveParams,
        CustomerUpdateParams,
        CreditNoteCreateParams,
        InvoiceCreateParams,
        InvoiceListParams,
        DisputeAcceptParams,
        DisputeEvidenceParams,
        DisputeListParams,
        EventListParams,
        EventRedeliverParams,
        FeeAuditParams,
        ListParams,
        MandateCreateParams,
        MandateExecutionCreateParams,
        MandateListParams,
        MrrMovementListParams,
        CouponCreateParams,
        CouponListParams,
        CouponUpdateParams,
        PlanCreateParams,
        PlanListParams,
        PlanUpdateParams,
        PlanChangePreviewParams,
        SubscriptionCancelParams,
        SubscriptionCreditRefundParams,
        SubscriptionMandateChangeParams,
        SubscriptionCreateParams,
        SubscriptionListParams,
        SubscriptionMetricsParams,
        SubscriptionUpdateParams,
        PaymentCancelParams,
        PaymentCaptureParams,
        PaymentConfirmParams,
        PaymentCreateParams,
        PaymentLinkCreateParams,
        PaymentLinkListParams,
        PaymentLinkUpdateParams,
        PaymentListParams,
        PaymentPageCreateParams,
        PaymentPageListParams,
        PaymentPageOrderListParams,
        PaymentPageOrderRestockParams,
        PaymentPageUpdateParams,
        PaymentReviewParams,
        QRCodeCreateParams,
        QRCodeListParams,
        QRCodeTestPaymentParams,
        ReconciliationItemListParams,
        ReconciliationItemResolveParams,
        ReconciliationRunCreateParams,
        ReconciliationRunListParams,
        RefundCreateParams,
        RefundListParams,
        ReportRecipientListParams,
        ReportScheduleCreateParams,
        ReportScheduleUpdateParams,
        RequestOptions,
        RetrieveParams,
        RoutingDecisionListParams,
        RoutingPolicyCreateParams,
        RoutingPolicyRollbackParams,
        RoutingPolicyUpdateParams,
        RoutingSimulateParams,
        SettlementBankCheckParams,
        SettlementListParams,
        SettlementSummaryParams,
        TransferCreateParams,
        TransferHoldParams,
        TransferEntryListParams,
        TransferListParams,
        TransferRecipientCreateParams,
        TransferRecipientListParams,
        TransferRecipientUpdateParams,
        TransferReversalCreateParams,
        TransferTotalListParams,
        VirtualAccountCreateParams,
        VirtualAccountListParams,
        VirtualAccountTestTransferParams,
        WebhookDeliveryListParams,
        WebhookEndpointCreateParams,
        WebhookEndpointRotateSecretParams,
        WebhookEndpointTestParams,
        WebhookEndpointUpdateParams,
    )


# ============================================================================ merchant API


class Payments(SyncResource):
    def create(self, **params: Unpack[PaymentCreateParams]) -> Payment:
        """``POST /v1/payments``. A decline is a payment ``status``, not an exception."""
        return self._request("POST", "/v1/payments", params, Payment)

    def retrieve(self, id: str, **params: Unpack[RetrieveParams]) -> Payment:
        """``GET /v1/payments/{id}``; pass ``expand=["attempts", "refunds"]`` to inline them."""
        return self._request("GET", "/v1/payments/%s" % _p(id), params, Payment)

    def list(self, **params: Unpack[PaymentListParams]) -> Page[Payment]:
        """``GET /v1/payments``. Filters: status, order_id, created={"gte": ...}, amount={"lte": ...}..."""
        return self._list("/v1/payments", params, Payment)

    def confirm(self, id: str, **params: Unpack[PaymentConfirmParams]) -> Payment:
        return self._request("POST", "/v1/payments/%s/confirm" % _p(id), params, Payment)

    def capture(self, id: str, **params: Unpack[PaymentCaptureParams]) -> Payment:
        return self._request("POST", "/v1/payments/%s/capture" % _p(id), params, Payment)

    def cancel(self, id: str, **params: Unpack[PaymentCancelParams]) -> Payment:
        return self._request("POST", "/v1/payments/%s/cancel" % _p(id), params, Payment)

    def sync(self, id: str, **params: Unpack[RequestOptions]) -> Payment:
        """Force a provider status inquiry (rate limited to 1 per payment per 10 s)."""
        return self._request("POST", "/v1/payments/%s/sync" % _p(id), params, Payment)

    def review(self, id: str, **params: Unpack[PaymentReviewParams]) -> Payment:
        """``decision="approve" | "reject"`` for payments in ``requires_review``."""
        return self._request("POST", "/v1/payments/%s/review" % _p(id), params, Payment)

    def timeline(self, id: str, **params: Unpack[RequestOptions]) -> Timeline:
        return self._request("GET", "/v1/payments/%s/timeline" % _p(id), params, Timeline)


class CheckoutSessions(SyncResource):
    def create(self, **params: Unpack[CheckoutSessionCreateParams]) -> CheckoutSession:
        """``POST /v1/checkout/sessions``; ``client_secret`` is only present in this response."""
        return self._request("POST", "/v1/checkout/sessions", params, CheckoutSession)

    def retrieve(self, id: str, **params: Unpack[RetrieveParams]) -> CheckoutSession:
        return self._request("GET", "/v1/checkout/sessions/%s" % _p(id), params, CheckoutSession)

    def expire(self, id: str, **params: Unpack[RequestOptions]) -> CheckoutSession:
        return self._request(
            "POST", "/v1/checkout/sessions/%s/expire" % _p(id), params, CheckoutSession
        )


class Checkout(SyncResource):
    def __init__(self, client: Any) -> None:
        super().__init__(client)
        self.sessions = CheckoutSessions(client)


class Refunds(SyncResource):
    def create(self, **params: Unpack[RefundCreateParams]) -> Refund:
        """``POST /v1/refunds``; ``amount`` defaults to the remaining refundable amount."""
        return self._request("POST", "/v1/refunds", params, Refund)

    def retrieve(self, id: str, **params: Unpack[RetrieveParams]) -> Refund:
        return self._request("GET", "/v1/refunds/%s" % _p(id), params, Refund)

    def list(self, **params: Unpack[RefundListParams]) -> Page[Refund]:
        return self._list("/v1/refunds", params, Refund)

    def sync(self, id: str, **params: Unpack[RequestOptions]) -> Refund:
        return self._request("POST", "/v1/refunds/%s/sync" % _p(id), params, Refund)

    def cancel(self, id: str, **params: Unpack[RequestOptions]) -> Refund:
        return self._request("POST", "/v1/refunds/%s/cancel" % _p(id), params, Refund)

    def transfer_reversal(self, id: str, **params: Unpack[RequestOptions]) -> RefundTransferReversal:
        """``GET /v1/refunds/{id}/transfer_reversal``: how a refund created with ``reverse_transfers``
        took the payment's transfers back: ``pending``, ``reversing``, ``done`` (``reversal_ids``),
        ``failed`` (``failure_message``) or ``skipped``. 404 for a refund without ``reverse_transfers``.
        """
        return self._request(
            "GET", "/v1/refunds/%s/transfer_reversal" % _p(id), params, RefundTransferReversal
        )


class Customers(SyncResource):
    def create(self, **params: Unpack[CustomerCreateParams]) -> Customer:
        return self._request("POST", "/v1/customers", params, Customer)

    def retrieve(self, id: str, **params: Unpack[CustomerRetrieveParams]) -> Customer:
        """Pass ``expand=["customer_pii"]`` (scope ``customers:read_pii``) for unmasked PII."""
        return self._request("GET", "/v1/customers/%s" % _p(id), params, Customer)

    def update(self, id: str, **params: Unpack[CustomerUpdateParams]) -> Customer:
        return self._request("PATCH", "/v1/customers/%s" % _p(id), params, Customer)

    def delete(self, id: str, **params: Unpack[RequestOptions]) -> Customer:
        """Anonymises the customer; payments are retained."""
        return self._request("DELETE", "/v1/customers/%s" % _p(id), params, Customer)

    def list(self, **params: Unpack[CustomerListParams]) -> Page[Customer]:
        return self._list("/v1/customers", params, Customer)

    def list_payment_methods(
        self, id: str, **params: Unpack[ListParams]
    ) -> Page[PaymentMethodToken]:
        return self._list(
            "/v1/customers/%s/payment_methods" % _p(id), params, PaymentMethodToken
        )

    def delete_payment_method(
        self, id: str, payment_method_id: str, **params: Unpack[RequestOptions]
    ) -> PaymentMethodToken:
        return self._request(
            "DELETE",
            "/v1/customers/%s/payment_methods/%s" % (_p(id), _p(payment_method_id)),
            params,
            PaymentMethodToken,
        )

    def export_data(self, id: str, **params: Unpack[RequestOptions]) -> Export:
        """Queue an export of everything PayMesh holds about the customer, in clear, for a data
        subject's access request (``objects`` ``["customer_data"]``, ``format`` ``json``).

        Needs the ``exports:write`` and ``customers:read_pii`` scopes. Download the file with
        ``GET /v1/admin/exports/{id}/download`` once the export is ``completed``.
        """
        return self._request("POST", "/v1/customers/%s/data_export" % _p(id), params, Export)



class CustomerPortalSessions(SyncResource):
    def create(self, **params: Unpack[CustomerPortalSessionCreateParams]) -> CustomerPortalSession:
        """``POST /v1/customer_portal/sessions``; ``url`` is only present in this response."""
        return self._request(
            "POST", "/v1/customer_portal/sessions", params, CustomerPortalSession
        )

    def list(self, **params: Unpack[CustomerPortalSessionListParams]) -> Page[CustomerPortalSession]:
        """A customer's portal links, newest first, without their secrets (``customer=`` is required)."""
        return self._list("/v1/customer_portal/sessions", params, CustomerPortalSession)

    def expire(self, id: str, **params: Unpack[RequestOptions]) -> CustomerPortalSession:
        """The link stops working at once."""
        return self._request(
            "POST",
            "/v1/customer_portal/sessions/%s/expire" % _p(id),
            params,
            CustomerPortalSession,
        )


class CustomerPortal(SyncResource):
    def __init__(self, client: Any) -> None:
        super().__init__(client)
        self.sessions = CustomerPortalSessions(client)

_PAYMENT_LINK_CLEARABLE = (
    "expires_at",
    "max_uses",
    "customer_notify",
    "reference",
    "min_partial_amount",
    "reminder_days",
    "min_amount",
    "max_amount",
    "presets",
    "transfers",
)


class PaymentLinks(SyncResource):
    def create(self, **params: Unpack[PaymentLinkCreateParams]) -> PaymentLink:
        return self._request("POST", "/v1/payment_links", params, PaymentLink)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> PaymentLink:
        return self._request("GET", "/v1/payment_links/%s" % _p(id), params, PaymentLink)

    def list(self, **params: Unpack[PaymentLinkListParams]) -> Page[PaymentLink]:
        return self._list("/v1/payment_links", params, PaymentLink)

    def update(self, id: str, **params: Unpack[PaymentLinkUpdateParams]) -> PaymentLink:
        """Change a link that is not ``completed``; absent fields are kept.

        ``None`` clears ``expires_at``, ``max_uses``, ``customer_notify``, ``reference``,
        ``min_partial_amount``, ``reminder_days``, ``min_amount``, ``max_amount`` and
        ``presets``, and ends the split plan (``transfers``). The amount, currency, methods and ``return_url`` never change.
        """
        body: Any = dict(params)
        for key in _PAYMENT_LINK_CLEARABLE:
            if key in body and body[key] is None:
                body[key] = _NULL
        return self._request("PATCH", "/v1/payment_links/%s" % _p(id), body, PaymentLink)

    def deactivate(self, id: str, **params: Unpack[RequestOptions]) -> PaymentLink:
        return self._request(
            "POST", "/v1/payment_links/%s/deactivate" % _p(id), params, PaymentLink
        )

    def activate(self, id: str, **params: Unpack[RequestOptions]) -> PaymentLink:
        """Let a deactivated link take payments again (``409`` once it expired or completed)."""
        return self._request(
            "POST", "/v1/payment_links/%s/activate" % _p(id), params, PaymentLink
        )

    def send(self, id: str, **params: Unpack[RequestOptions]) -> PaymentLink:
        """E-mail an active live link to its ``customer_notify.email`` again."""
        return self._request("POST", "/v1/payment_links/%s/send" % _p(id), params, PaymentLink)


class PaymentPages(SyncResource):
    def create(self, **params: Unpack[PaymentPageCreateParams]) -> PaymentPage:
        """Create a public page with things to pay for; share its ``url``."""
        return self._request("POST", "/v1/payment_pages", params, PaymentPage)

    def retrieve(self, id: str, **params: Unpack[RetrieveParams]) -> PaymentPage:
        """Pass ``expand=["qr_code"]`` for a QR code of the page's address as an SVG image."""
        return self._request("GET", "/v1/payment_pages/%s" % _p(id), params, PaymentPage)

    def list(self, **params: Unpack[PaymentPageListParams]) -> Page[PaymentPage]:
        return self._list("/v1/payment_pages", params, PaymentPage)

    def update(self, id: str, **params: Unpack[PaymentPageUpdateParams]) -> PaymentPage:
        """Absent fields are kept, ``""`` clears an optional text and ``None`` clears ``expires_at``
        or ends the split plan (``transfers``).

        ``items`` and ``fields`` replace the whole list. The currency never changes, and customers
        who already continued to the payment keep what they chose.
        """
        body: Any = dict(params)
        for key in ("expires_at", "transfers"):
            if key in body and body[key] is None:
                body[key] = _NULL
        return self._request("PATCH", "/v1/payment_pages/%s" % _p(id), body, PaymentPage)

    def activate(self, id: str, **params: Unpack[RequestOptions]) -> PaymentPage:
        """Open a deactivated page again."""
        return self._request(
            "POST", "/v1/payment_pages/%s/activate" % _p(id), params, PaymentPage
        )

    def deactivate(self, id: str, **params: Unpack[RequestOptions]) -> PaymentPage:
        """Close the page. A payment already waiting for the customer may still complete."""
        return self._request(
            "POST", "/v1/payment_pages/%s/deactivate" % _p(id), params, PaymentPage
        )


class PaymentPageOrders(SyncResource):
    def retrieve(self, id: str, **params: Unpack[RetrieveParams]) -> PaymentPageOrder:
        """Pass ``expand=["customer_pii"]`` (scope ``customers:read_pii``; audited) for the
        unmasked customer and their ``answers``."""
        return self._request(
            "GET", "/v1/payment_page_orders/%s" % _p(id), params, PaymentPageOrder
        )

    def list(self, **params: Unpack[PaymentPageOrderListParams]) -> Page[PaymentPageOrder]:
        """Newest first. Filters: payment_page_id, payment_id, status, created={"gte": ..., "lt": ...}.

        Unpaid orders are kept.
        """
        return self._list("/v1/payment_page_orders", params, PaymentPageOrder)

    def restock(self, id: str, **params: Unpack[PaymentPageOrderRestockParams]) -> PaymentPageOrder:
        """Puts items of a paid order back into their stock, for example after a refund: each item's
        ``sold`` goes down and the order's lines count what went back (``restocked``), so nothing goes
        back twice. Without ``lines``, everything not back yet goes back."""
        return self._request(
            "POST", "/v1/payment_page_orders/%s/restock" % _p(id), params, PaymentPageOrder
        )


class Batches(SyncResource):
    def create(self, **params: Unpack[BatchCreateParams]) -> Batch:
        """Make up to 1,000 payment links or refunds in the background.

        Every row is checked first: if any has a mistake, nothing is made and the error's
        ``details["rows"]`` lists them.
        """
        return self._request("POST", "/v1/batches", params, Batch)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> Batch:
        return self._request("GET", "/v1/batches/%s" % _p(id), params, Batch)

    def list(self, **params: Unpack[BatchListParams]) -> Page[Batch]:
        return self._list("/v1/batches", params, Batch)

    def list_rows(self, id: str, **params: Unpack[BatchRowListParams]) -> Page[BatchRow]:
        """The rows in the order of the request, with what each made or why it was not made."""
        return self._list("/v1/batches/%s/rows" % _p(id), params, BatchRow)

    def cancel(self, id: str, **params: Unpack[RequestOptions]) -> Batch:
        """Skip the rows not made yet. What was made stays."""
        return self._request("POST", "/v1/batches/%s/cancel" % _p(id), params, Batch)


class QRCodes(SyncResource):
    """UPI QR codes customers scan to pay. Each payment is a payment with ``qr_code_id``."""

    def create(self, **params: Unpack[QRCodeCreateParams]) -> QRCode:
        """Make a code at a connection that makes them (Razorpay, or the sandbox in test mode).

        Usually ``active`` in the answer, with ``svg`` and/or ``image_url``; ``creating`` for a
        minute or two when the provider did not answer, ``failed`` when it refused the code.
        """
        return self._request("POST", "/v1/qr_codes", params, QRCode)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> QRCode:
        """With the image of the code: ``svg`` when PayMesh can draw it, ``image_url`` when the
        provider hosts it."""
        return self._request("GET", "/v1/qr_codes/%s" % _p(id), params, QRCode)

    def list(self, **params: Unpack[QRCodeListParams]) -> Page[QRCode]:
        """Newest first. Codes in a list have no ``svg``; retrieve a code for its image."""
        return self._list("/v1/qr_codes", params, QRCode)

    def close(self, id: str, **params: Unpack[RequestOptions]) -> QRCode:
        """The code takes no more payments; a printed copy stops working.

        Closing a closed or failed code changes nothing; a code still ``creating`` cannot be closed
        yet (409).
        """
        return self._request("POST", "/v1/qr_codes/%s/close" % _p(id), params, QRCode)

    def test_payment(self, id: str, **params: Unpack[QRCodeTestPaymentParams]) -> QRCode:
        """Test mode only: pay a sandbox code as a customer scanning it would.

        ``amount`` is needed for a code without a fixed amount. Returns the code; the payment
        arrives through the sandbox's webhook.
        """
        return self._request("POST", "/v1/qr_codes/%s/test_payment" % _p(id), params, QRCode)


class VirtualAccounts(SyncResource):
    """Bank account numbers (with IFSC) and UPI IDs customers pay into. Each credit is a payment
    with ``virtual_account_id``."""

    def create(self, **params: Unpack[VirtualAccountCreateParams]) -> VirtualAccount:
        """Open an account at a connection that opens them (Razorpay Smart Collect, or the sandbox
        in test mode).

        Usually ``active`` in the answer, with ``bank_account`` and/or ``vpa``; ``creating`` for a
        minute or two when the provider did not answer, ``failed`` when it refused the account.
        """
        return self._request("POST", "/v1/virtual_accounts", params, VirtualAccount)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> VirtualAccount:
        return self._request(
            "GET", "/v1/virtual_accounts/%s" % _p(id), params, VirtualAccount
        )

    def list(self, **params: Unpack[VirtualAccountListParams]) -> Page[VirtualAccount]:
        """Newest first."""
        return self._list("/v1/virtual_accounts", params, VirtualAccount)

    def close(self, id: str, **params: Unpack[RequestOptions]) -> VirtualAccount:
        """The account takes no more money; the provider returns later transfers to the payer.

        Closing a closed or failed account changes nothing; an account still ``creating`` cannot
        be closed yet (409).
        """
        return self._request(
            "POST", "/v1/virtual_accounts/%s/close" % _p(id), params, VirtualAccount
        )

    def test_transfer(
        self, id: str, **params: Unpack[VirtualAccountTestTransferParams]
    ) -> VirtualAccount:
        """Test mode only: send money to a sandbox account as a customer's bank would.

        Returns the account; the credit arrives as a payment through the sandbox's webhook.
        """
        return self._request(
            "POST", "/v1/virtual_accounts/%s/test_transfer" % _p(id), params, VirtualAccount
        )


class TransferRecipients(SyncResource):
    """Accounts at the provider that payments can be transferred to (Razorpay Route linked
    accounts, or any id on the sandbox)."""

    def create(self, **params: Unpack[TransferRecipientCreateParams]) -> TransferRecipient:
        """Add an account you opened and verified at the provider. Needs ``connections:write``."""
        return self._request("POST", "/v1/transfer_recipients", params, TransferRecipient)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> TransferRecipient:
        return self._request(
            "GET", "/v1/transfer_recipients/%s" % _p(id), params, TransferRecipient
        )

    def list(self, **params: Unpack[TransferRecipientListParams]) -> Page[TransferRecipient]:
        """Newest first."""
        return self._list("/v1/transfer_recipients", params, TransferRecipient)

    def update(
        self, id: str, **params: Unpack[TransferRecipientUpdateParams]
    ) -> TransferRecipient:
        """Rename it, change its metadata, or disable it (no new transfers) and enable it again."""
        return self._request(
            "PATCH", "/v1/transfer_recipients/%s" % _p(id), params, TransferRecipient
        )


class Transfers(SyncResource):
    """Parts of captured payments sent on to recipient accounts (split payments)."""

    def create(self, payment_id: str, **params: Unpack[TransferCreateParams]) -> Page[Transfer]:
        """``POST /v1/payments/{id}/transfers``: send parts of a captured payment to recipients
        of the connection that captured it (up to 10 at once).

        Returns the transfers made, in a complete list. Each is ``pending`` or ``processed``,
        ``failed`` if the provider refused it, or ``creating`` when the provider did not answer
        (PayMesh then looks for it and never sends it again).
        """
        return self._list(
            "/v1/payments/%s/transfers" % _p(payment_id), params, Transfer, method="POST"
        )

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> Transfer:
        return self._request("GET", "/v1/transfers/%s" % _p(id), params, Transfer)

    def list(self, **params: Unpack[TransferListParams]) -> Page[Transfer]:
        """Newest first."""
        return self._list("/v1/transfers", params, Transfer)

    def reverse(self, id: str, **params: Unpack[TransferReversalCreateParams]) -> TransferReversal:
        """Take money back from the recipient: all that is left by default, or ``amount``.

        Only a ``processed`` (or ``partially_reversed``) transfer. The reversal is ``succeeded``,
        ``failed`` (e.g. the recipient's balance is too low) or ``creating``.
        """
        return self._request(
            "POST", "/v1/transfers/%s/reversals" % _p(id), params, TransferReversal
        )

    def list_reversals(
        self, id: str, **params: Unpack[RequestOptions]
    ) -> Page[TransferReversal]:
        """The reversals of a transfer, oldest first (one list, not paginated)."""
        return self._list("/v1/transfers/%s/reversals" % _p(id), params, TransferReversal)

    def hold(self, id: str, **params: Unpack[TransferHoldParams]) -> Transfer:
        """The provider holds the money until you release it, or until ``hold_until``."""
        return self._request("POST", "/v1/transfers/%s/hold" % _p(id), params, Transfer)

    def release(self, id: str, **params: Unpack[RequestOptions]) -> Transfer:
        """Release a held transfer; the provider's settlement schedule still applies."""
        return self._request("POST", "/v1/transfers/%s/release" % _p(id), params, Transfer)

    def list_entries(self, **params: Unpack[TransferEntryListParams]) -> Page[TransferEntry]:
        """What reached recipients and what was taken back, newest first: the lines of their
        statements (``from_=``/``to=``). The entries of a period that is over do not change."""
        return self._list("/v1/transfer_entries", params, TransferEntry)

    def list_totals(self, **params: Unpack[TransferTotalListParams]) -> Page[TransferTotal]:
        """What each recipient received in a period (``from_=`` and ``to=``, a row per currency),
        or with ``group_by="currency"`` what all of them did."""
        return self._list("/v1/transfer_totals", params, TransferTotal)

    def retrieve_plan(self, payment_id: str, **params: Unpack[RequestOptions]) -> TransferPlan:
        """``GET /v1/payments/{id}/transfer_plan``: the split plan the payment was created with
        (directly, or through its checkout session or payment link) and what became of it:
        ``pending``, ``done`` (``transfer_ids``), ``failed`` (``failure_message``) or ``skipped``.
        """
        return self._request(
            "GET", "/v1/payments/%s/transfer_plan" % _p(payment_id), params, TransferPlan
        )


class Mandates(SyncResource):
    def create(self, **params: Unpack[MandateCreateParams]) -> Mandate:
        return self._request("POST", "/v1/mandates", params, Mandate)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> Mandate:
        return self._request("GET", "/v1/mandates/%s" % _p(id), params, Mandate)

    def list(self, **params: Unpack[MandateListParams]) -> Page[Mandate]:
        return self._list("/v1/mandates", params, Mandate)

    def create_execution(
        self, id: str, **params: Unpack[MandateExecutionCreateParams]
    ) -> Payment:
        """``POST /v1/mandates/{id}/executions``: creates a mandate payment."""
        return self._request("POST", "/v1/mandates/%s/executions" % _p(id), params, Payment)

    def pause(self, id: str, **params: Unpack[RequestOptions]) -> Mandate:
        return self._request("POST", "/v1/mandates/%s/pause" % _p(id), params, Mandate)

    def resume(self, id: str, **params: Unpack[RequestOptions]) -> Mandate:
        return self._request("POST", "/v1/mandates/%s/resume" % _p(id), params, Mandate)

    def revoke(self, id: str, **params: Unpack[RequestOptions]) -> Mandate:
        return self._request("POST", "/v1/mandates/%s/revoke" % _p(id), params, Mandate)


class Plans(SyncResource):
    def create(self, **params: Unpack[PlanCreateParams]) -> Plan:
        return self._request("POST", "/v1/plans", params, Plan)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> Plan:
        return self._request("GET", "/v1/plans/%s" % _p(id), params, Plan)

    def update(self, id: str, **params: Unpack[PlanUpdateParams]) -> Plan:
        """The price of a plan never changes."""
        return self._request("PATCH", "/v1/plans/%s" % _p(id), params, Plan)

    def list(self, **params: Unpack[PlanListParams]) -> Page[Plan]:
        return self._list("/v1/plans", params, Plan)


class Coupons(SyncResource):
    def create(self, **params: Unpack[CouponCreateParams]) -> Coupon:
        """Give ``percent_off`` (basis points), or ``amount_off`` with ``currency``."""
        return self._request("POST", "/v1/coupons", params, Coupon)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> Coupon:
        return self._request("GET", "/v1/coupons/%s" % _p(id), params, Coupon)

    def update(self, id: str, **params: Unpack[CouponUpdateParams]) -> Coupon:
        """Only the name, ``active``, ``applies_to`` and metadata.

        ``active=False`` stops new redemptions; ``applies_to`` replaces the list.
        """
        return self._request("PATCH", "/v1/coupons/%s" % _p(id), params, Coupon)

    def list(self, **params: Unpack[CouponListParams]) -> Page[Coupon]:
        return self._list("/v1/coupons", params, Coupon)


class Subscriptions(SyncResource):
    def create(self, **params: Unpack[SubscriptionCreateParams]) -> Subscription:
        """Give ``method`` to ask the customer for a new mandate, or ``mandate_id``."""
        return self._request("POST", "/v1/subscriptions", params, Subscription)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> Subscription:
        return self._request("GET", "/v1/subscriptions/%s" % _p(id), params, Subscription)

    def update(self, id: str, **params: Unpack[SubscriptionUpdateParams]) -> Subscription:
        """A new plan applies from the next billing date.

        With ``proration="next_payment"``, the price difference for the rest of the period is
        added to the next payment (a credit when the plan is cheaper). ``coupon`` (id or code)
        replaces the coupon from the next payment; ``coupon=None`` takes it away.
        ``transfers`` replaces the split plan for payments that start from now on; ``transfers=None`` ends it.
        """
        body: Any = dict(params)
        for key in ("coupon", "transfers"):
            if key in body and body[key] is None:
                body[key] = _NULL
        return self._request("PATCH", "/v1/subscriptions/%s" % _p(id), body, Subscription)

    def preview_plan_change(
        self, id: str, **params: Unpack[PlanChangePreviewParams]
    ) -> PlanChangePreview:
        """What ``update(plan_id=..., proration="next_payment")`` would add to the next payment."""
        path = "/v1/subscriptions/%s/plan_change_preview" % _p(id)
        return self._request("GET", path, params, PlanChangePreview)

    def pause(self, id: str, **params: Unpack[RequestOptions]) -> Subscription:
        return self._request("POST", "/v1/subscriptions/%s/pause" % _p(id), params, Subscription)

    def resume(self, id: str, **params: Unpack[RequestOptions]) -> Subscription:
        return self._request("POST", "/v1/subscriptions/%s/resume" % _p(id), params, Subscription)

    def cancel(self, id: str, **params: Unpack[SubscriptionCancelParams]) -> Subscription:
        """Cancels now, or with ``at_period_end=True`` on the next billing date."""
        return self._request("POST", "/v1/subscriptions/%s/cancel" % _p(id), params, Subscription)

    def bill_now(self, id: str, **params: Unpack[RequestOptions]) -> Subscription:
        """Bills the next period or retry now (test mode)."""
        return self._request("POST", "/v1/subscriptions/%s/bill_now" % _p(id), params, Subscription)

    def change_mandate(
        self, id: str, **params: Unpack[SubscriptionMandateChangeParams]
    ) -> Subscription:
        """Moves the subscription to another mandate of the customer, or asks the customer to
        approve a new one (``method``). It debits its current mandate until the new one is active.
        """
        path = "/v1/subscriptions/%s/mandate_change" % _p(id)
        return self._request("POST", path, params, Subscription)

    def refund_credit(
        self, id: str, **params: Unpack[SubscriptionCreditRefundParams]
    ) -> SubscriptionCreditRefund:
        """Refunds the credit a cancelled or completed subscription had left from its paid
        charges, newest first. The refunds count toward the key's refund limits."""
        path = "/v1/subscriptions/%s/refund_credit" % _p(id)
        return self._request("POST", path, params, SubscriptionCreditRefund)

    def cancel_mandate_change(self, id: str, **params: Unpack[RequestOptions]) -> Subscription:
        """Drops a waiting mandate move; the subscription stays on its current mandate."""
        path = "/v1/subscriptions/%s/mandate_change/cancel" % _p(id)
        return self._request("POST", path, params, Subscription)

    def list_charges(self, id: str, **params: Unpack[ListParams]) -> Page[SubscriptionCharge]:
        return self._list("/v1/subscriptions/%s/charges" % _p(id), params, SubscriptionCharge)

    def retry_charge(
        self, id: str, charge_id: str, **params: Unpack[RequestOptions]
    ) -> SubscriptionCharge:
        """Debits an unpaid charge again."""
        path = "/v1/subscriptions/%s/charges/%s/retry" % (_p(id), _p(charge_id))
        return self._request("POST", path, params, SubscriptionCharge)

    def void_charge(
        self, id: str, charge_id: str, **params: Unpack[RequestOptions]
    ) -> SubscriptionCharge:
        """Gives up an unpaid charge, or records that it was paid another way."""
        path = "/v1/subscriptions/%s/charges/%s/void" % (_p(id), _p(charge_id))
        return self._request("POST", path, params, SubscriptionCharge)

    def list(self, **params: Unpack[SubscriptionListParams]) -> Page[Subscription]:
        return self._list("/v1/subscriptions", params, Subscription)


class Invoices(SyncResource):
    """Tax invoices of payments and credit notes. Prices include tax."""

    def create(self, payment_id: str, **params: Unpack[InvoiceCreateParams]) -> Invoice:
        """``POST /v1/payments/{id}/invoice``: issues the invoice of a succeeded payment now."""
        return self._request("POST", "/v1/payments/%s/invoice" % _p(payment_id), params, Invoice)

    def retrieve(self, id: str, **params: Unpack[RetrieveParams]) -> Invoice:
        """Pass ``expand=["customer_pii"]`` (scope ``customers:read_pii``) for the unmasked buyer."""
        return self._request("GET", "/v1/invoices/%s" % _p(id), params, Invoice)

    def list(self, **params: Unpack[InvoiceListParams]) -> Page[Invoice]:
        return self._list("/v1/invoices", params, Invoice)

    def create_credit_note(self, id: str, **params: Unpack[CreditNoteCreateParams]) -> Invoice:
        """For money returned outside PayMesh; refunds get their credit notes automatically."""
        return self._request("POST", "/v1/invoices/%s/credit_notes" % _p(id), params, Invoice)


class Disputes(SyncResource):
    def list(self, **params: Unpack[DisputeListParams]) -> Page[Dispute]:
        return self._list("/v1/disputes", params, Dispute)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> Dispute:
        return self._request("GET", "/v1/disputes/%s" % _p(id), params, Dispute)

    def submit_evidence(self, id: str, **params: Unpack[DisputeEvidenceParams]) -> Dispute:
        """``POST /v1/disputes/{id}/evidence``: saves a draft; ``submit=True`` sends it to the provider for good."""
        return self._request("POST", "/v1/disputes/%s/evidence" % _p(id), params, Dispute)

    def list_defense_reasons(self, id: str, **params: Unpack[RequestOptions]) -> Page[DisputeDefenseReason]:
        """``GET /v1/disputes/{id}/defense_reasons``: the provider's defence reasons, where the
        dispute's ``answer.defense_reasons`` is true (Adyen). Other providers answer
        ``capability_not_supported``."""
        return self._list("/v1/disputes/%s/defense_reasons" % _p(id), params, DisputeDefenseReason)

    def accept(self, id: str, **params: Unpack[DisputeAcceptParams]) -> Dispute:
        """Concedes the dispute at the provider. ``handled_externally=True`` only records that it was accepted there."""
        return self._request("POST", "/v1/disputes/%s/accept" % _p(id), params, Dispute)


class Events(SyncResource):
    def list(self, **params: Unpack[EventListParams]) -> Page[Event]:
        """``GET /v1/events?type=payment.succeeded&created[gte]=...`` (recover missed webhooks)."""
        return self._list("/v1/events", params, Event)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> Event:
        return self._request("GET", "/v1/events/%s" % _p(id), params, Event)


# ============================================================================ administration API


class AdminAdapters(SyncResource):
    def list(self, **params: Unpack[ListParams]) -> Page[Adapter]:
        return self._list("/v1/admin/adapters", params, Adapter)


class AdminConnections(SyncResource):
    def create(self, **params: Unpack[ConnectionCreateParams]) -> Connection:
        return self._request("POST", "/v1/admin/connections", params, Connection)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> Connection:
        return self._request("GET", "/v1/admin/connections/%s" % _p(id), params, Connection)

    def list(self, **params: Unpack[ConnectionListParams]) -> Page[Connection]:
        return self._list("/v1/admin/connections", params, Connection)

    def update(self, id: str, **params: Unpack[ConnectionUpdateParams]) -> Connection:
        return self._request("PATCH", "/v1/admin/connections/%s" % _p(id), params, Connection)

    def validate(self, id: str, **params: Unpack[RequestOptions]) -> PayMeshObject:
        """Calls the adapter's ``ValidateCredentials``."""
        return self._request(
            "POST", "/v1/admin/connections/%s/validate" % _p(id), params, PayMeshObject
        )

    def rotate_credentials(
        self, id: str, **params: Unpack[ConnectionRotateCredentialsParams]
    ) -> Connection:
        return self._request(
            "POST", "/v1/admin/connections/%s/rotate_credentials" % _p(id), params, Connection
        )

    def disable(self, id: str, **params: Unpack[RequestOptions]) -> Connection:
        return self._request(
            "POST", "/v1/admin/connections/%s/disable" % _p(id), params, Connection
        )

    def enable(self, id: str, **params: Unpack[ConnectionEnableParams]) -> Connection:
        """A live connection must have passed its connection check (``connection_not_verified``),
        unless ``skip_check=True`` and ``skip_check_reason`` are given."""
        return self._request(
            "POST", "/v1/admin/connections/%s/enable" % _p(id), params, Connection
        )

    def health(self, id: str, **params: Unpack[RequestOptions]) -> ConnectionHealth:
        return self._request(
            "GET", "/v1/admin/connections/%s/health" % _p(id), params, ConnectionHealth
        )

    def override_health(
        self, id: str, **params: Unpack[ConnectionHealthOverrideParams]
    ) -> ConnectionHealth:
        """``state``: ``forced_open`` | ``forced_closed`` | ``auto``."""
        return self._request(
            "POST",
            "/v1/admin/connections/%s/health/override" % _p(id),
            params,
            ConnectionHealth,
        )

    def verification(self, id: str, **params: Unpack[RequestOptions]) -> PayMeshObject:
        """What the connection has proved with real traffic."""
        return self._request(
            "GET", "/v1/admin/connections/%s/verification" % _p(id), params, PayMeshObject
        )

    def test_payment(
        self, id: str, **params: Unpack[ConnectionTestPaymentParams]
    ) -> CheckoutSession:
        """A checkout session whose payment can only use this connection: open its url and pay.

        Live mode takes real money.
        """
        return self._request(
            "POST", "/v1/admin/connections/%s/test_payment" % _p(id), params, CheckoutSession
        )

    def capabilities(self, id: str, **params: Unpack[RequestOptions]) -> PayMeshObject:
        return self._request(
            "GET", "/v1/admin/connections/%s/capabilities" % _p(id), params, PayMeshObject
        )


class AdminRoutingPolicies(SyncResource):
    def create(self, **params: Unpack[RoutingPolicyCreateParams]) -> RoutingPolicy:
        return self._request("POST", "/v1/admin/routing_policies", params, RoutingPolicy)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> RoutingPolicy:
        return self._request(
            "GET", "/v1/admin/routing_policies/%s" % _p(id), params, RoutingPolicy
        )

    def list(self, **params: Unpack[ListParams]) -> Page[RoutingPolicy]:
        return self._list("/v1/admin/routing_policies", params, RoutingPolicy)

    def update(self, id: str, **params: Unpack[RoutingPolicyUpdateParams]) -> RoutingPolicy:
        """``PUT``: replaces the draft policy document."""
        return self._request(
            "PUT", "/v1/admin/routing_policies/%s" % _p(id), params, RoutingPolicy
        )

    def validate(self, id: str, **params: Unpack[RequestOptions]) -> ValidationResult:
        return self._request(
            "POST", "/v1/admin/routing_policies/%s/validate" % _p(id), params, ValidationResult
        )

    def activate(self, id: str, **params: Unpack[RequestOptions]) -> RoutingPolicy:
        """Creates an immutable version from the draft."""
        return self._request(
            "POST", "/v1/admin/routing_policies/%s/activate" % _p(id), params, RoutingPolicy
        )

    def rollback(self, id: str, **params: Unpack[RoutingPolicyRollbackParams]) -> RoutingPolicy:
        return self._request(
            "POST", "/v1/admin/routing_policies/%s/rollback" % _p(id), params, RoutingPolicy
        )

    def versions(self, id: str, **params: Unpack[ListParams]) -> Page[RoutingPolicyVersion]:
        return self._list(
            "/v1/admin/routing_policies/%s/versions" % _p(id), params, RoutingPolicyVersion
        )

    def simulate(self, **params: Unpack[RoutingSimulateParams]) -> RoutingDecision:
        """``POST /v1/admin/routing/simulate``: routing decision without persistence."""
        return self._request("POST", "/v1/admin/routing/simulate", params, RoutingDecision)


class AdminRoutingDecisions(SyncResource):
    def list(self, **params: Unpack[RoutingDecisionListParams]) -> Page[RoutingDecision]:
        return self._list("/v1/admin/routing/decisions", params, RoutingDecision)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> RoutingDecision:
        return self._request(
            "GET", "/v1/admin/routing/decisions/%s" % _p(id), params, RoutingDecision
        )

    def replay(self, id: str, **params: Unpack[RequestOptions]) -> RoutingDecision:
        return self._request(
            "POST", "/v1/admin/routing/decisions/%s/replay" % _p(id), params, RoutingDecision
        )


class AdminAlerts(SyncResource):
    def list(self, **params: Unpack[AlertListParams]) -> Page[Alert]:
        return self._list("/v1/admin/alerts", params, Alert)


class AdminAlertChannels(SyncResource):
    def create(self, **params: Unpack[AlertChannelCreateParams]) -> AlertChannel:
        """A ``webhook`` channel returns ``secret`` (``whsec_...``) once."""
        return self._request("POST", "/v1/admin/alert_channels", params, AlertChannel)

    def list(self, **params: Unpack[ListParams]) -> Page[AlertChannel]:
        return self._list("/v1/admin/alert_channels", params, AlertChannel)

    def update(self, id: str, **params: Unpack[AlertChannelUpdateParams]) -> AlertChannel:
        return self._request(
            "PATCH", "/v1/admin/alert_channels/%s" % _p(id), params, AlertChannel
        )

    def delete(self, id: str, **params: Unpack[RequestOptions]) -> AlertChannel:
        return self._request(
            "DELETE", "/v1/admin/alert_channels/%s" % _p(id), params, AlertChannel
        )

    def test(self, id: str, **params: Unpack[RequestOptions]) -> PayMeshObject:
        """``sent`` is false, with the reason in ``error``, when the receiver refused it."""
        return self._request(
            "POST", "/v1/admin/alert_channels/%s/test" % _p(id), params, PayMeshObject
        )


class AdminMessageEndpoints(SyncResource):
    """Your https endpoint per channel (``sms``, ``whatsapp``) for messages to customers: PayMesh
    posts each message there, signed like a webhook, and it sends them with your own provider."""

    def create(self, **params: Unpack[MessageEndpointCreateParams]) -> MessageEndpoint:
        """Returns ``secret`` (``whsec_...``) once."""
        return self._request("POST", "/v1/admin/message_endpoints", params, MessageEndpoint)

    def list(self, **params: Unpack[RequestOptions]) -> Page[MessageEndpoint]:
        """The endpoints of this environment (at most one per channel)."""
        return self._list("/v1/admin/message_endpoints", params, MessageEndpoint)

    def update(self, id: str, **params: Unpack[MessageEndpointUpdateParams]) -> MessageEndpoint:
        """Change ``kinds``, or pause (``status="paused"``) and resume (``"active"``)."""
        return self._request(
            "PATCH", "/v1/admin/message_endpoints/%s" % _p(id), params, MessageEndpoint
        )

    def delete(self, id: str, **params: Unpack[RequestOptions]) -> MessageEndpoint:
        """Messages still queued for it are given up."""
        return self._request(
            "DELETE", "/v1/admin/message_endpoints/%s" % _p(id), params, MessageEndpoint
        )

    def test(self, id: str, **params: Unpack[MessageEndpointTestParams]) -> MessageEndpointTest:
        """Sends a ``test`` message to ``to`` now; ``delivered`` is false, with the reason in
        ``error``, when your endpoint refused it. At most 20 an hour."""
        return self._request(
            "POST", "/v1/admin/message_endpoints/%s/test" % _p(id), params, MessageEndpointTest
        )


class AdminCustomerMessages(SyncResource):
    def list(self, **params: Unpack[CustomerMessageListParams]) -> Page[CustomerMessage]:
        """Messages sent to customers, newest first (masked number, no text): ``status=``,
        ``object_id=``."""
        return self._list("/v1/admin/customer_messages", params, CustomerMessage)


class AdminReportSchedules(SyncResource):
    """A summary of the business, or an export of the records, e-mailed to members of the
    account every day, week or month. At most 20 schedules in each mode (test and live), whatever their kind."""

    def create(self, **params: Unpack[ReportScheduleCreateParams]) -> ReportSchedule:
        return self._request("POST", "/v1/admin/report_schedules", params, ReportSchedule)

    def list(self, **params: Unpack[ListParams]) -> Page[ReportSchedule]:
        """Newest first."""
        return self._list("/v1/admin/report_schedules", params, ReportSchedule)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> ReportSchedule:
        return self._request(
            "GET", "/v1/admin/report_schedules/%s" % _p(id), params, ReportSchedule
        )

    def update(self, id: str, **params: Unpack[ReportScheduleUpdateParams]) -> ReportSchedule:
        """Absent fields are kept; pause with ``status="paused"`` and resume with ``"active"``."""
        return self._request(
            "PATCH", "/v1/admin/report_schedules/%s" % _p(id), params, ReportSchedule
        )

    def delete(self, id: str, **params: Unpack[RequestOptions]) -> DeletedObject:
        """The reports it sent are deleted with it."""
        return self._request(
            "DELETE", "/v1/admin/report_schedules/%s" % _p(id), params, DeletedObject
        )

    def send(self, id: str, **params: Unpack[RequestOptions]) -> ReportRun:
        """Sends the report of the last complete period now, besides the schedule. At most 10
        an hour for each account."""
        return self._request(
            "POST", "/v1/admin/report_schedules/%s/send" % _p(id), params, ReportRun
        )

    def list_runs(self, id: str, **params: Unpack[ListParams]) -> Page[ReportRun]:
        """The reports it sent, newest first."""
        return self._list("/v1/admin/report_schedules/%s/runs" % _p(id), params, ReportRun)

    def list_recipients(self, **params: Unpack[ReportRecipientListParams]) -> Page[ReportRecipient]:
        """The active members who may receive a ``kind=`` of report, for choosing
        ``recipients``."""
        return self._list("/v1/admin/report_recipients", params, ReportRecipient)


class AdminWebhookEndpoints(SyncResource):
    def create(self, **params: Unpack[WebhookEndpointCreateParams]) -> WebhookEndpoint:
        """Returns ``secret`` (``whsec_...``) once."""
        return self._request("POST", "/v1/admin/webhook_endpoints", params, WebhookEndpoint)

    def retrieve(self, id: str, **params: Unpack[RequestOptions]) -> WebhookEndpoint:
        return self._request(
            "GET", "/v1/admin/webhook_endpoints/%s" % _p(id), params, WebhookEndpoint
        )

    def list(self, **params: Unpack[ListParams]) -> Page[WebhookEndpoint]:
        return self._list("/v1/admin/webhook_endpoints", params, WebhookEndpoint)

    def update(self, id: str, **params: Unpack[WebhookEndpointUpdateParams]) -> WebhookEndpoint:
        return self._request(
            "PATCH", "/v1/admin/webhook_endpoints/%s" % _p(id), params, WebhookEndpoint
        )

    def delete(self, id: str, **params: Unpack[RequestOptions]) -> WebhookEndpoint:
        return self._request(
            "DELETE", "/v1/admin/webhook_endpoints/%s" % _p(id), params, WebhookEndpoint
        )

    def rotate_secret(
        self, id: str, **params: Unpack[WebhookEndpointRotateSecretParams]
    ) -> WebhookEndpoint:
        """The old secret keeps signing (second ``v1=``) for ``overlap_hours``."""
        return self._request(
            "POST",
            "/v1/admin/webhook_endpoints/%s/rotate_secret" % _p(id),
            params,
            WebhookEndpoint,
        )

    def test(self, id: str, **params: Unpack[WebhookEndpointTestParams]) -> PayMeshObject:
        return self._request(
            "POST", "/v1/admin/webhook_endpoints/%s/test" % _p(id), params, PayMeshObject
        )

    def pause(self, id: str, **params: Unpack[RequestOptions]) -> WebhookEndpoint:
        return self._request(
            "POST", "/v1/admin/webhook_endpoints/%s/pause" % _p(id), params, WebhookEndpoint
        )

    def resume(self, id: str, **params: Unpack[RequestOptions]) -> WebhookEndpoint:
        return self._request(
            "POST", "/v1/admin/webhook_endpoints/%s/resume" % _p(id), params, WebhookEndpoint
        )

    def deliveries(
        self, id: str, **params: Unpack[WebhookDeliveryListParams]
    ) -> Page[WebhookDelivery]:
        return self._list(
            "/v1/admin/webhook_endpoints/%s/deliveries" % _p(id), params, WebhookDelivery
        )


class AdminEvents(SyncResource):
    def redeliver(self, id: str, **params: Unpack[EventRedeliverParams]) -> PayMeshObject:
        """Redeliver event ``id`` to ``endpoint_id`` (same event id)."""
        return self._request(
            "POST", "/v1/admin/events/%s/redeliver" % _p(id), params, PayMeshObject
        )


class AdminApiKeys(SyncResource):
    def create(self, **params: Unpack[ApiKeyCreateParams]) -> ApiKey:
        """Returns ``secret`` once."""
        return self._request("POST", "/v1/admin/api_keys", params, ApiKey)

    def list(self, **params: Unpack[ListParams]) -> Page[ApiKey]:
        return self._list("/v1/admin/api_keys", params, ApiKey)

    def update(self, id: str, **params: Unpack[ApiKeyUpdateParams]) -> ApiKey:
        """Rename a key or change its refund limit and IP allowlist; absent fields are kept.

        ``daily_refund_limit=None`` removes the limit. Scopes and kind never change.
        """
        body: Any = dict(params)
        if "daily_refund_limit" in body and body["daily_refund_limit"] is None:
            body["daily_refund_limit"] = _NULL
        return self._request("PATCH", "/v1/admin/api_keys/%s" % _p(id), body, ApiKey)

    def roll(self, id: str, **params: Unpack[ApiKeyRollParams]) -> ApiKey:
        return self._request("POST", "/v1/admin/api_keys/%s/roll" % _p(id), params, ApiKey)

    def delete(self, id: str, **params: Unpack[RequestOptions]) -> ApiKey:
        return self._request("DELETE", "/v1/admin/api_keys/%s" % _p(id), params, ApiKey)


class AdminReconciliation(SyncResource):
    def create_run(self, **params: Unpack[ReconciliationRunCreateParams]) -> ReconciliationRun:
        return self._request(
            "POST", "/v1/admin/reconciliation/runs", params, ReconciliationRun
        )

    def list_runs(self, **params: Unpack[ReconciliationRunListParams]) -> Page[ReconciliationRun]:
        return self._list("/v1/admin/reconciliation/runs", params, ReconciliationRun)

    def retrieve_run(self, id: str, **params: Unpack[RequestOptions]) -> ReconciliationRun:
        return self._request(
            "GET", "/v1/admin/reconciliation/runs/%s" % _p(id), params, ReconciliationRun
        )

    def list_items(
        self, run_id: str, **params: Unpack[ReconciliationItemListParams]
    ) -> Page[ReconciliationItem]:
        return self._list(
            "/v1/admin/reconciliation/runs/%s/items" % _p(run_id), params, ReconciliationItem
        )

    def resolve_item(
        self, item_id: str, **params: Unpack[ReconciliationItemResolveParams]
    ) -> ReconciliationItem:
        return self._request(
            "POST",
            "/v1/admin/reconciliation/items/%s/resolve" % _p(item_id),
            params,
            ReconciliationItem,
        )

    def list_settlements(self, **params: Unpack[SettlementListParams]) -> Page[PayMeshObject]:
        """Provider payouts, newest first."""
        return self._list("/v1/admin/settlements", params, PayMeshObject)

    def retrieve_settlement(self, id: str, **params: Unpack[RequestOptions]) -> PayMeshObject:
        return self._request("GET", "/v1/admin/settlements/%s" % _p(id), params, PayMeshObject)

    def list_settlement_transactions(
        self, id: str, **params: Unpack[ListParams]
    ) -> Page[PayMeshObject]:
        return self._list(
            "/v1/admin/settlements/%s/transactions" % _p(id), params, PayMeshObject
        )

    def check_settlement_bank(
        self, id: str, **params: Unpack[SettlementBankCheckParams]
    ) -> PayMeshObject:
        """Records whether the payout reached your bank account."""
        return self._request(
            "POST", "/v1/admin/settlements/%s/bank_check" % _p(id), params, PayMeshObject
        )

    def settlement_summary(self, **params: Unpack[SettlementSummaryParams]) -> PayMeshObject:
        """Payouts of the last 30 days, and the payments waiting for one."""
        return self._request("GET", "/v1/admin/settlements/summary", params, PayMeshObject)

    def fee_audit(self, **params: Unpack[FeeAuditParams]) -> PayMeshObject:
        """``GET /v1/admin/reconciliation/fee_audit?connection_id=&from=&to=`` (pass ``from_=``)."""
        return self._request(
            "GET", "/v1/admin/reconciliation/fee_audit", params, PayMeshObject
        )


class AdminAnalytics(SyncResource):
    def overview(self, **params: Unpack[RequestOptions]) -> Overview:
        return self._request("GET", "/v1/admin/analytics/overview", params, Overview)

    def summary(self, **params: Unpack[AnalyticsParams]) -> AnalyticsSummary:
        """``from_=``/``to=``, ``group_by="connection,method"``."""
        return self._request("GET", "/v1/admin/analytics/summary", params, AnalyticsSummary)

    def timeseries(self, **params: Unpack[AnalyticsParams]) -> Timeseries:
        """``metric="success_rate"``, ``interval="hour"``, ``connection_id=...``."""
        return self._request("GET", "/v1/admin/analytics/timeseries", params, Timeseries)

    def subscription_metrics(self, **params: Unpack[SubscriptionMetricsParams]) -> SubscriptionMetrics:
        """MRR now and its movements per period: ``interval="month"``, ``currency="INR"``,
        ``from_=``/``to=``."""
        return self._request(
            "GET", "/v1/admin/analytics/subscriptions", params, SubscriptionMetrics
        )

    def list_mrr_movements(self, **params: Unpack[MrrMovementListParams]) -> Page[MrrMovement]:
        """Every change of a subscription's MRR, newest first: ``kind=``, ``subscription_id=``,
        ``currency=``, ``from_=``/``to=``."""
        return self._list("/v1/admin/analytics/subscriptions/movements", params, MrrMovement)

    def revenue(self, **params: Unpack[AnalyticsRevenueParams]) -> AnalyticsRevenue:
        """Gross and net volume, refunds, disputes, fees and average order value, compared with the
        period before: ``interval="week"``, ``currency="INR"``, ``from_=``/``to=``."""
        return self._request("GET", "/v1/admin/analytics/revenue", params, AnalyticsRevenue)

    def breakdown(self, **params: Unpack[AnalyticsBreakdownParams]) -> AnalyticsBreakdown:
        """Payments split by a dimension: ``dimension="card_network"``, ``limit=10``,
        ``currency=``, ``from_=``/``to=``."""
        return self._request("GET", "/v1/admin/analytics/breakdown", params, AnalyticsBreakdown)

    def customers(self, **params: Unpack[AnalyticsCustomersParams]) -> AnalyticsCustomers:
        """Paying, new, returning and repeat customers and the top ones: ``limit=10``,
        ``currency=``, ``from_=``/``to=``."""
        return self._request("GET", "/v1/admin/analytics/customers", params, AnalyticsCustomers)

    def funnel(self, **params: Unpack[AnalyticsFunnelParams]) -> AnalyticsFunnel:
        """Conversion funnels of checkout sessions, payments and payment links: ``from_=``/``to=``."""
        return self._request("GET", "/v1/admin/analytics/funnel", params, AnalyticsFunnel)


class AdminGoLive(SyncResource):
    def get(self, **params: Unpack[RequestOptions]) -> PayMeshObject:
        """The go-live report: what the live environment and the server still need before real payments.

        Needs a live secret key; the report always reads live mode.
        """
        return self._request("GET", "/v1/admin/go_live", params, PayMeshObject)


class Admin(SyncResource):
    """Administration API (``/v1/admin``); requires the matching scopes."""

    def __init__(self, client: Any) -> None:
        super().__init__(client)
        self.adapters = AdminAdapters(client)
        self.connections = AdminConnections(client)
        self.routing_policies = AdminRoutingPolicies(client)
        self.routing_decisions = AdminRoutingDecisions(client)
        self.alerts = AdminAlerts(client)
        self.alert_channels = AdminAlertChannels(client)
        self.message_endpoints = AdminMessageEndpoints(client)
        self.customer_messages = AdminCustomerMessages(client)
        self.report_schedules = AdminReportSchedules(client)
        self.webhook_endpoints = AdminWebhookEndpoints(client)
        self.events = AdminEvents(client)
        self.api_keys = AdminApiKeys(client)
        self.reconciliation = AdminReconciliation(client)
        self.analytics = AdminAnalytics(client)
        self.go_live = AdminGoLive(client)
