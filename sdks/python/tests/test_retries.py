from __future__ import annotations

import email.utils
import time

import httpx
import pytest

import paymesh

from .conftest import PAYMENT, error_response, json_response, make_client


def _keys(server) -> list:  # type: ignore[no-untyped-def]
    return [r.headers.get("Idempotency-Key") for r in server.requests]


def test_connection_error_retried_with_same_key() -> None:
    client, server, sleeps = make_client(
        [httpx.ConnectError("refused"), httpx.ReadTimeout("slow"), json_response(201, PAYMENT)]
    )
    payment = client.payments.create(amount=1, currency="INR", order_id="o")
    assert payment.id == "pay_1"
    assert len(server.requests) == 3
    keys = _keys(server)
    assert keys[0] and keys[0] == keys[1] == keys[2]
    assert len(sleeps) == 2


def test_connection_error_exhausts_retries() -> None:
    client, server, sleeps = make_client([httpx.ConnectError("refused")] * 3)
    with pytest.raises(paymesh.ConnectionError) as info:
        client.payments.create(amount=1, currency="INR", order_id="o")
    assert len(server.requests) == 3  # 1 + max 2 retries
    assert info.value.retryable is True
    assert info.value.http_status is None
    assert info.value.code == "connection_error"
    assert len(set(_keys(server))) == 1


def test_timeout_maps_to_connection_error() -> None:
    client, server, _ = make_client([httpx.ReadTimeout("slow")], max_retries=0)
    with pytest.raises(paymesh.ConnectionError) as info:
        client.payments.retrieve("pay_1")
    assert info.value.code == "timeout"
    assert len(server.requests) == 1


def test_409_in_progress_retried_with_same_key() -> None:
    client, server, sleeps = make_client(
        [
            error_response(409, "idempotency_request_in_progress", headers={"Retry-After": "1"}),
            json_response(201, PAYMENT),
        ]
    )
    client.payments.create(amount=1, currency="INR", order_id="o", idempotency_key="key-1")
    assert _keys(server) == ["key-1", "key-1"]
    assert sleeps == [1.0]


def test_409_other_code_not_retried() -> None:
    client, server, _ = make_client([error_response(409, "state_transition_invalid")])
    with pytest.raises(paymesh.InvalidRequestError) as info:
        client.payments.capture("pay_1")
    assert len(server.requests) == 1
    assert info.value.code == "state_transition_invalid"
    assert info.value.retryable is False


def test_429_retried_honouring_retry_after_seconds() -> None:
    client, server, sleeps = make_client(
        [
            error_response(429, "rate_limited", "rate_limit_error", headers={"Retry-After": "3"}),
            json_response(200, PAYMENT),
        ]
    )
    client.payments.retrieve("pay_1")
    assert len(server.requests) == 2
    assert sleeps == [3.0]


def test_retry_after_http_date() -> None:
    when = email.utils.formatdate(time.time() + 5, usegmt=True)
    client, server, sleeps = make_client(
        [
            error_response(429, "rate_limited", "rate_limit_error", headers={"Retry-After": when}),
            json_response(200, PAYMENT),
        ]
    )
    client.payments.retrieve("pay_1")
    assert 3.0 <= sleeps[0] <= 6.0


def test_retry_after_out_of_range_falls_back_to_backoff() -> None:
    client, server, sleeps = make_client(
        [
            error_response(429, "rate_limited", "rate_limit_error", headers={"Retry-After": "3600"}),
            json_response(200, PAYMENT),
        ]
    )
    client.payments.retrieve("pay_1")
    assert 0.0 <= sleeps[0] <= 0.5


@pytest.mark.parametrize("status", [500, 502, 503, 504])
def test_5xx_retried(status: int) -> None:
    client, server, sleeps = make_client(
        [error_response(status, "internal_error", "api_error"), json_response(201, PAYMENT)]
    )
    client.payments.create(amount=1, currency="INR", order_id="o")
    assert len(server.requests) == 2
    assert len(set(_keys(server))) == 1


def test_5xx_exhausts_retries_and_raises_api_error() -> None:
    client, server, sleeps = make_client(
        [error_response(503, "service_unavailable", "api_error", retryable=True)] * 3
    )
    with pytest.raises(paymesh.APIError) as info:
        client.payments.create(amount=1, currency="INR", order_id="o")
    assert len(server.requests) == 3
    assert info.value.http_status == 503
    assert info.value.retryable is True


@pytest.mark.parametrize(
    "status,code",
    [
        (400, "amount_invalid"),
        (400, "idempotency_key_required"),
        (401, "authentication_failed"),
        (403, "permission_denied"),
        (404, "resource_missing"),
        (422, "idempotency_key_reused"),
        (422, "refund_amount_exceeds_refundable"),
    ],
)
def test_4xx_never_retried(status: int, code: str) -> None:
    client, server, sleeps = make_client([error_response(status, code)])
    with pytest.raises(paymesh.PayMeshError):
        client.payments.create(amount=1, currency="INR", order_id="o")
    assert len(server.requests) == 1
    assert sleeps == []


def test_max_retries_configurable_client_and_request() -> None:
    client, server, _ = make_client([error_response(500, "internal_error", "api_error")] * 6, max_retries=4)
    with pytest.raises(paymesh.APIError):
        client.payments.retrieve("pay_1")
    assert len(server.requests) == 5
    with pytest.raises(paymesh.APIError):
        client.payments.retrieve("pay_1", max_retries=0)
    assert len(server.requests) == 6


def test_backoff_is_full_jitter_exponential() -> None:
    client, server, sleeps = make_client(
        [error_response(500, "internal_error", "api_error")] * 3, max_retries=2
    )
    client._random = lambda: 1.0  # upper bound of the jitter window
    with pytest.raises(paymesh.APIError):
        client.payments.retrieve("pay_1")
    assert sleeps == [0.5, 1.0]
    client2, _, sleeps2 = make_client([error_response(500, "internal_error", "api_error")] * 2, max_retries=1)
    client2._random = lambda: 0.0
    with pytest.raises(paymesh.APIError):
        client2.payments.retrieve("pay_1")
    assert sleeps2 == [0.0]


def test_get_requests_retry_without_idempotency_key() -> None:
    client, server, _ = make_client([httpx.ConnectError("x"), json_response(200, PAYMENT)])
    client.payments.retrieve("pay_1")
    assert _keys(server) == [None, None]
