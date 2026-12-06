from __future__ import annotations

import builtins

import httpx
import pytest

import paymesh

from .conftest import error_response, make_client


@pytest.mark.parametrize(
    "status,type_,code,cls",
    [
        (400, "invalid_request_error", "amount_invalid", paymesh.InvalidRequestError),
        (404, "invalid_request_error", "resource_missing", paymesh.InvalidRequestError),
        (413, "invalid_request_error", "payload_too_large", paymesh.InvalidRequestError),
        (422, "invalid_request_error", "routing_no_eligible_provider", paymesh.InvalidRequestError),
        (400, "invalid_request_error", "idempotency_key_required", paymesh.IdempotencyError),
        (422, "invalid_request_error", "idempotency_key_reused", paymesh.IdempotencyError),
        (409, "invalid_request_error", "idempotency_request_in_progress", paymesh.IdempotencyError),
        (401, "authentication_error", "authentication_failed", paymesh.AuthenticationError),
        (401, "authentication_error", "mfa_required", paymesh.AuthenticationError),
        (403, "permission_error", "permission_denied", paymesh.PermissionError),
        (403, "permission_error", "reauthentication_required", paymesh.PermissionError),
        (429, "rate_limit_error", "rate_limited", paymesh.RateLimitError),
        (402, "payment_error", "risk_blocked", paymesh.PaymentError),
        (500, "api_error", "internal_error", paymesh.APIError),
        (503, "provider_error", "provider_unavailable", paymesh.APIError),
        (504, "provider_error", "provider_timeout", paymesh.APIError),
    ],
)
def test_error_mapping(status: int, type_: str, code: str, cls: type) -> None:
    client, _, _ = make_client([error_response(status, code, type_)], max_retries=0)
    with pytest.raises(cls) as info:
        client.payments.retrieve("pay_1")
    err = info.value
    assert type(err) is cls
    assert isinstance(err, paymesh.PayMeshError)
    assert err.http_status == status
    assert err.status_code == status
    assert err.code == code
    assert err.type == type_


def test_idempotency_error_is_invalid_request_error() -> None:
    assert issubclass(paymesh.IdempotencyError, paymesh.InvalidRequestError)


def test_error_fields_exposed() -> None:
    body = {
        "error": {
            "type": "invalid_request_error",
            "code": "amount_invalid",
            "message": "amount must be a positive integer in minor units",
            "param": "amount",
            "request_id": "req_body",
            "retryable": False,
            "doc_url": "https://docs.paymesh.example/errors#amount_invalid",
            "provider": None,
            "details": {"min": 1},
        }
    }
    client, _, _ = make_client(
        [httpx.Response(400, json=body, headers={"PayMesh-Request-Id": "req_header"})]
    )
    with pytest.raises(paymesh.InvalidRequestError) as info:
        client.payments.create(amount=-1, currency="INR", order_id="o")
    err = info.value
    assert err.message == "amount must be a positive integer in minor units"
    assert err.param == "amount"
    assert err.request_id == "req_body"
    assert err.retryable is False
    assert err.doc_url.endswith("#amount_invalid")
    assert err.details == {"min": 1}
    assert err.json_body == body
    assert "amount_invalid" in err.http_body
    assert err.headers["paymesh-request-id"] == "req_header"
    assert "code=amount_invalid" in str(err)
    assert "request_id=req_body" in str(err)


def test_request_id_falls_back_to_header() -> None:
    client, _, _ = make_client(
        [
            httpx.Response(
                404,
                json={"error": {"type": "invalid_request_error", "code": "resource_missing", "message": "x"}},
                headers={"PayMesh-Request-Id": "req_hdr"},
            )
        ]
    )
    with pytest.raises(paymesh.InvalidRequestError) as info:
        client.payments.retrieve("pay_missing")
    assert info.value.request_id == "req_hdr"


def test_non_json_error_body() -> None:
    client, _, _ = make_client([httpx.Response(502, text="<html>bad gateway</html>")], max_retries=0)
    with pytest.raises(paymesh.APIError) as info:
        client.payments.retrieve("pay_1")
    assert info.value.http_status == 502
    assert info.value.http_body == "<html>bad gateway</html>"
    assert info.value.json_body is None
    assert info.value.retryable is True


def test_invalid_json_success_body() -> None:
    client, _, _ = make_client([httpx.Response(200, text="not json")])
    with pytest.raises(paymesh.APIError):
        client.payments.retrieve("pay_1")


def test_retryable_derived_when_absent() -> None:
    client, _, _ = make_client([error_response(429, "rate_limited", "rate_limit_error")], max_retries=0)
    with pytest.raises(paymesh.RateLimitError) as info:
        client.payments.retrieve("pay_1")
    assert info.value.retryable is True


def test_spec_names_do_not_break_builtins() -> None:
    assert paymesh.PermissionError is not builtins.PermissionError
    assert paymesh.ConnectionError is not builtins.ConnectionError
    assert issubclass(paymesh.SignatureVerificationError, paymesh.PayMeshError)
