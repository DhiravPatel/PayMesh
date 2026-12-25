"""``paymesh.Client`` (sync) and ``paymesh.AsyncClient`` (async)."""

from __future__ import annotations

import asyncio
import time
from types import TracebackType
from typing import Any, Awaitable, Callable, Mapping, Optional, Type

import httpx

from ._async_resources import (
    AsyncAdmin,
    AsyncBatches,
    AsyncCheckout,
    AsyncCustomerPortal,
    AsyncCustomers,
    AsyncDisputes,
    AsyncEvents,
    AsyncInvoices,
    AsyncMandates,
    AsyncCoupons,
    AsyncPlans,
    AsyncSubscriptions,
    AsyncPaymentLinks,
    AsyncPaymentPageOrders,
    AsyncPaymentPages,
    AsyncPayments,
    AsyncQRCodes,
    AsyncRefunds,
    AsyncTransferRecipients,
    AsyncTransfers,
    AsyncVirtualAccounts,
)
from ._base_client import (
    DEFAULT_API_VERSION,
    DEFAULT_MAX_RETRIES,
    DEFAULT_READ_TIMEOUT,
    DEFAULT_WRITE_TIMEOUT,
    RETRYABLE_TRANSPORT_ERRORS,
    BaseClient,
)
from ._models import PayMeshObject
from ._pagination import AsyncPage, Page
from ._resources import (
    Admin,
    Batches,
    Checkout,
    CustomerPortal,
    Customers,
    Disputes,
    Events,
    Invoices,
    Mandates,
    Coupons,
    Plans,
    Subscriptions,
    PaymentLinks,
    PaymentPageOrders,
    PaymentPages,
    Payments,
    QRCodes,
    Refunds,
    TransferRecipients,
    Transfers,
    VirtualAccounts,
)
from ._webhook import Webhook

__all__ = ["Client", "AsyncClient"]


class Client(BaseClient):
    """Synchronous PayMesh client.

    >>> client = paymesh.Client(api_key="sk_test_...", base_url="http://localhost:8080")
    >>> payment = client.payments.create(amount=250000, currency="INR", order_id="order_1")
    """

    webhooks = Webhook

    def __init__(
        self,
        api_key: Optional[str] = None,
        *,
        base_url: Optional[str] = None,
        api_version: str = DEFAULT_API_VERSION,
        max_retries: int = DEFAULT_MAX_RETRIES,
        read_timeout: float = DEFAULT_READ_TIMEOUT,
        write_timeout: float = DEFAULT_WRITE_TIMEOUT,
        tenant: Optional[str] = None,
        default_headers: Optional[Mapping[str, str]] = None,
        http_client: Optional[httpx.Client] = None,
        allow_insecure_http: bool = False,
    ) -> None:
        super().__init__(
            api_key,
            base_url=base_url,
            api_version=api_version,
            max_retries=max_retries,
            read_timeout=read_timeout,
            write_timeout=write_timeout,
            tenant=tenant,
            default_headers=default_headers,
            allow_insecure_http=allow_insecure_http,
        )
        self._owns_http = http_client is None
        self._http = http_client if http_client is not None else httpx.Client()
        self._sleep: Callable[[float], Any] = time.sleep

        self.payments = Payments(self)
        self.checkout = Checkout(self)
        self.refunds = Refunds(self)
        self.customers = Customers(self)
        self.customer_portal = CustomerPortal(self)
        self.payment_links = PaymentLinks(self)
        self.payment_pages = PaymentPages(self)
        self.payment_page_orders = PaymentPageOrders(self)
        self.batches = Batches(self)
        self.qr_codes = QRCodes(self)
        self.virtual_accounts = VirtualAccounts(self)
        self.transfer_recipients = TransferRecipients(self)
        self.transfers = Transfers(self)
        self.mandates = Mandates(self)
        self.plans = Plans(self)
        self.coupons = Coupons(self)
        self.subscriptions = Subscriptions(self)
        self.invoices = Invoices(self)
        self.disputes = Disputes(self)
        self.events = Events(self)
        self.admin = Admin(self)

    def _request(
        self,
        method: str,
        path: str,
        params: Mapping[str, Any],
        cast: Optional[Type[PayMeshObject]],
    ) -> Any:
        request = self._build_request(method, path, params)
        retries = 0
        while True:
            try:
                response = self._http.request(
                    request.method,
                    request.url,
                    params=tuple(request.params),
                    content=request.content,
                    headers=request.headers,
                    timeout=httpx.Timeout(request.timeout),
                )
            except RETRYABLE_TRANSPORT_ERRORS as exc:
                if retries < request.max_retries:
                    self._sleep(self._retry_delay(retries, None))
                    retries += 1
                    continue
                raise self._connection_error(exc, request) from exc
            except httpx.HTTPError as exc:
                raise self._connection_error(exc, request) from exc

            if (
                not 200 <= response.status_code < 300
                and retries < request.max_retries
                and self._should_retry_response(response)
            ):
                delay = self._retry_delay(retries, response)
                response.close()
                self._sleep(delay)
                retries += 1
                continue
            return self._process_response(response, cast)

    def _list(
        self, path: str, params: Mapping[str, Any], item: Any, method: str = "GET"
    ) -> Page[Any]:
        """A list response. Only a ``GET`` list fetches further pages; the list a ``POST``
        answers (e.g. the transfers it made) is complete."""
        raw = self._request(method, path, params, None)

        def fetch(cursor: str) -> Page[Any]:
            if method != "GET":
                raise RuntimeError("%s %s answers a complete list" % (method, path))
            next_params = dict(params)
            next_params["starting_after"] = cursor
            return self._list(path, next_params, item)

        return Page(raw if isinstance(raw, dict) else {}, item, fetch)

    def close(self) -> None:
        """Close the underlying HTTP client (only if the SDK created it)."""
        if self._owns_http:
            self._http.close()

    def __enter__(self) -> "Client":
        return self

    def __exit__(
        self,
        exc_type: Optional[Type[BaseException]],
        exc: Optional[BaseException],
        tb: Optional[TracebackType],
    ) -> None:
        self.close()


class AsyncClient(BaseClient):
    """Asynchronous PayMesh client (same surface as :class:`Client`, methods are coroutines).

    >>> async with paymesh.AsyncClient(api_key="sk_test_...") as client:
    ...     payment = await client.payments.retrieve("pay_...")
    """

    webhooks = Webhook

    def __init__(
        self,
        api_key: Optional[str] = None,
        *,
        base_url: Optional[str] = None,
        api_version: str = DEFAULT_API_VERSION,
        max_retries: int = DEFAULT_MAX_RETRIES,
        read_timeout: float = DEFAULT_READ_TIMEOUT,
        write_timeout: float = DEFAULT_WRITE_TIMEOUT,
        tenant: Optional[str] = None,
        default_headers: Optional[Mapping[str, str]] = None,
        http_client: Optional[httpx.AsyncClient] = None,
        allow_insecure_http: bool = False,
    ) -> None:
        super().__init__(
            api_key,
            base_url=base_url,
            api_version=api_version,
            max_retries=max_retries,
            read_timeout=read_timeout,
            write_timeout=write_timeout,
            tenant=tenant,
            default_headers=default_headers,
            allow_insecure_http=allow_insecure_http,
        )
        self._owns_http = http_client is None
        self._http = http_client if http_client is not None else httpx.AsyncClient()
        self._sleep: Callable[[float], Awaitable[Any]] = asyncio.sleep

        self.payments = AsyncPayments(self)
        self.checkout = AsyncCheckout(self)
        self.refunds = AsyncRefunds(self)
        self.customers = AsyncCustomers(self)
        self.customer_portal = AsyncCustomerPortal(self)
        self.payment_links = AsyncPaymentLinks(self)
        self.payment_pages = AsyncPaymentPages(self)
        self.payment_page_orders = AsyncPaymentPageOrders(self)
        self.batches = AsyncBatches(self)
        self.qr_codes = AsyncQRCodes(self)
        self.virtual_accounts = AsyncVirtualAccounts(self)
        self.transfer_recipients = AsyncTransferRecipients(self)
        self.transfers = AsyncTransfers(self)
        self.mandates = AsyncMandates(self)
        self.plans = AsyncPlans(self)
        self.coupons = AsyncCoupons(self)
        self.subscriptions = AsyncSubscriptions(self)
        self.invoices = AsyncInvoices(self)
        self.disputes = AsyncDisputes(self)
        self.events = AsyncEvents(self)
        self.admin = AsyncAdmin(self)

    async def _request(
        self,
        method: str,
        path: str,
        params: Mapping[str, Any],
        cast: Optional[Type[PayMeshObject]],
    ) -> Any:
        request = self._build_request(method, path, params)
        retries = 0
        while True:
            try:
                response = await self._http.request(
                    request.method,
                    request.url,
                    params=tuple(request.params),
                    content=request.content,
                    headers=request.headers,
                    timeout=httpx.Timeout(request.timeout),
                )
            except RETRYABLE_TRANSPORT_ERRORS as exc:
                if retries < request.max_retries:
                    await self._sleep(self._retry_delay(retries, None))
                    retries += 1
                    continue
                raise self._connection_error(exc, request) from exc
            except httpx.HTTPError as exc:
                raise self._connection_error(exc, request) from exc

            if (
                not 200 <= response.status_code < 300
                and retries < request.max_retries
                and self._should_retry_response(response)
            ):
                delay = self._retry_delay(retries, response)
                await response.aclose()
                await self._sleep(delay)
                retries += 1
                continue
            return self._process_response(response, cast)

    async def _list(
        self, path: str, params: Mapping[str, Any], item: Any, method: str = "GET"
    ) -> AsyncPage[Any]:
        """A list response. Only a ``GET`` list fetches further pages; the list a ``POST``
        answers (e.g. the transfers it made) is complete."""
        raw = await self._request(method, path, params, None)

        async def fetch(cursor: str) -> AsyncPage[Any]:
            if method != "GET":
                raise RuntimeError("%s %s answers a complete list" % (method, path))
            next_params = dict(params)
            next_params["starting_after"] = cursor
            return await self._list(path, next_params, item)

        return AsyncPage(raw if isinstance(raw, dict) else {}, item, fetch)

    async def aclose(self) -> None:
        """Close the underlying HTTP client (only if the SDK created it)."""
        if self._owns_http:
            await self._http.aclose()

    async def close(self) -> None:
        await self.aclose()

    async def __aenter__(self) -> "AsyncClient":
        return self

    async def __aexit__(
        self,
        exc_type: Optional[Type[BaseException]],
        exc: Optional[BaseException],
        tb: Optional[TracebackType],
    ) -> None:
        await self.aclose()
