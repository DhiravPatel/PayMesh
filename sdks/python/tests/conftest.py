from __future__ import annotations

import json
from typing import Any, Callable, Dict, List, Optional, Tuple, Union

import httpx
import pytest

import paymesh

Reply = Union[httpx.Response, Exception, Callable[[httpx.Request], httpx.Response]]


def json_response(
    status: int = 200, body: Any = None, headers: Optional[Dict[str, str]] = None
) -> httpx.Response:
    return httpx.Response(status, json=body if body is not None else {}, headers=headers or {})


def error_response(
    status: int,
    code: str,
    type_: str = "invalid_request_error",
    headers: Optional[Dict[str, str]] = None,
    **extra: Any,
) -> httpx.Response:
    err = {"type": type_, "code": code, "message": "%s happened" % code}
    err.update(extra)
    return httpx.Response(status, json={"error": err}, headers=headers or {})


PAYMENT = {
    "id": "pay_1",
    "object": "payment",
    "order_id": "order_12345",
    "amount": 250000,
    "currency": "INR",
    "status": "requires_customer_action",
    "outcome_uncertain": False,
    "payment_method": {"type": "upi", "upi": {"flow": "intent"}},
    "capture_method": "automatic",
    "next_action": {"type": "upi_intent", "upi_intent": {"intent_url": "upi://pay?pa=x"}},
    "checkout_url": "https://checkout.example/cs_1",
    "amount_captured": 0,
    "amount_refunded": 0,
    "refund_status": "none",
    "created_at": "2026-11-29T07:00:00.000Z",
    "livemode": False,
    "metadata": {},
}


class MockServer:
    def __init__(self, replies: List[Reply]) -> None:
        self.replies = list(replies)
        self.requests: List[httpx.Request] = []

    def __call__(self, request: httpx.Request) -> httpx.Response:
        request.read()
        self.requests.append(request)
        if not self.replies:
            raise AssertionError("unexpected request %s %s" % (request.method, request.url))
        reply = self.replies.pop(0)
        if isinstance(reply, Exception):
            raise reply
        if callable(reply) and not isinstance(reply, httpx.Response):
            return reply(request)
        return reply

    def body(self, index: int = -1) -> Any:
        return json.loads(self.requests[index].content)


def make_client(
    replies: List[Reply], **kwargs: Any
) -> Tuple[paymesh.Client, MockServer, List[float]]:
    server = MockServer(replies)
    sleeps: List[float] = []
    client = paymesh.Client(
        api_key="sk_test_123",
        base_url="http://paymesh.test",
        allow_insecure_http=True,
        http_client=httpx.Client(transport=httpx.MockTransport(server)),
        **kwargs,
    )
    client._sleep = sleeps.append
    return client, server, sleeps


def make_async_client(
    replies: List[Reply], **kwargs: Any
) -> Tuple[paymesh.AsyncClient, MockServer, List[float]]:
    server = MockServer(replies)
    sleeps: List[float] = []

    async def fake_sleep(delay: float) -> None:
        sleeps.append(delay)

    client = paymesh.AsyncClient(
        api_key="sk_test_123",
        base_url="http://paymesh.test",
        allow_insecure_http=True,
        http_client=httpx.AsyncClient(transport=httpx.MockTransport(server)),
        **kwargs,
    )
    client._sleep = fake_sleep
    return client, server, sleeps


@pytest.fixture
def payment_body() -> Dict[str, Any]:
    return json.loads(json.dumps(PAYMENT))
