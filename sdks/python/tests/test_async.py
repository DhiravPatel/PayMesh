from __future__ import annotations

import re

import httpx
import pytest

import paymesh

from .conftest import PAYMENT, error_response, json_response, make_async_client


async def test_async_create_and_headers() -> None:
    client, server, _ = make_async_client([json_response(201, PAYMENT)])
    async with client:
        payment = await client.payments.create(
            amount=250000,
            currency="INR",
            order_id="order_12345",
            payment_method={"type": "upi", "upi": {"flow": "intent"}},
        )
    assert isinstance(payment, paymesh.Payment)
    assert payment.status == "requires_customer_action"
    h = server.requests[0].headers
    assert h["User-Agent"] == "paymesh-python/0.1.0"
    assert h["PayMesh-Client"] == "python/0.1.0"
    assert h["PayMesh-Version"] == "2026-12-01"
    assert re.match(r"^[0-9a-f-]{36}$", h["Idempotency-Key"])
    assert server.requests[0].extensions["timeout"]["read"] == 30.0


async def test_async_retry_reuses_key() -> None:
    client, server, sleeps = make_async_client(
        [
            httpx.ConnectError("refused"),
            error_response(409, "idempotency_request_in_progress", headers={"Retry-After": "1"}),
            json_response(201, PAYMENT),
        ]
    )
    await client.refunds.create(payment_id="pay_1")
    keys = {r.headers["Idempotency-Key"] for r in server.requests}
    assert len(server.requests) == 3 and len(keys) == 1
    assert sleeps[1] == 1.0


async def test_async_errors() -> None:
    client, server, _ = make_async_client([error_response(422, "idempotency_key_reused")])
    with pytest.raises(paymesh.IdempotencyError) as info:
        await client.payments.create(amount=1, currency="INR", order_id="o", idempotency_key="k")
    assert info.value.code == "idempotency_key_reused"
    assert len(server.requests) == 1


async def test_async_connection_error() -> None:
    client, server, _ = make_async_client([httpx.ConnectError("x")] * 3)
    with pytest.raises(paymesh.ConnectionError):
        await client.payments.retrieve("pay_1")
    assert len(server.requests) == 3


async def test_async_namespaces() -> None:
    client, server, _ = make_async_client(
        [json_response(200, {"id": "cs_1", "object": "checkout_session", "status": "open"}),
         json_response(200, {"connection_id": "conn_1", "methods": [{"method": "upi", "state": "closed", "window": {"requests": 3}}]})]
    )
    session = await client.checkout.sessions.retrieve("cs_1")
    assert isinstance(session, paymesh.CheckoutSession)
    health = await client.admin.connections.health("conn_1")
    assert isinstance(health, paymesh.ConnectionHealth)
    assert health.methods[0].window.requests == 3
    assert server.requests[1].url.path == "/v1/admin/connections/conn_1/health"


async def test_async_payment_link_update_and_activate() -> None:
    link = {"id": "plink_1", "object": "payment_link", "status": "active", "amount_paid": 0}
    client, server, _ = make_async_client([json_response(200, link)] * 2)
    async with client:
        updated = await client.payment_links.update("plink_1", expires_at=None, reference="INV-7")
        await client.payment_links.activate("plink_1")
    assert isinstance(updated, paymesh.PaymentLink) and updated.amount_paid == 0
    assert server.requests[0].method == "PATCH"
    assert server.requests[0].url.path == "/v1/payment_links/plink_1"
    assert server.body(0) == {"expires_at": None, "reference": "INV-7"}
    assert server.requests[1].method == "POST"
    assert server.requests[1].url.path == "/v1/payment_links/plink_1/activate"


def test_async_resources_are_generated_and_current() -> None:
    import importlib.util
    from pathlib import Path

    script = Path(__file__).resolve().parent.parent / "scripts" / "generate_async.py"
    spec = importlib.util.spec_from_file_location("generate_async", script)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    expected = module.generate(module.SOURCE.read_text(encoding="utf-8"))
    assert module.TARGET.read_text(encoding="utf-8") == expected, "run scripts/generate_async.py"


def test_sync_and_async_surfaces_match() -> None:
    import inspect

    sync = paymesh.Client(api_key="sk_test_x")
    asy = paymesh.AsyncClient(api_key="sk_test_x")

    def surface(obj, prefix=""):  # type: ignore[no-untyped-def]
        out = set()
        for name, value in vars(obj).items():
            if name.startswith("_"):
                continue
            if hasattr(value, "_client"):
                out.add(prefix + name)
                out |= surface(value, prefix + name + ".")
                for meth, fn in inspect.getmembers(type(value), inspect.isfunction):
                    if not meth.startswith("_"):
                        out.add("%s%s.%s()" % (prefix, name, meth))
        return out

    assert surface(sync) == surface(asy)
    assert "admin.routing_policies.simulate()" in surface(sync)
    assert "checkout.sessions.expire()" in surface(sync)
