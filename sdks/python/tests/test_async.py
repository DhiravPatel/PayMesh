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


async def test_async_payment_link_clears_amount_bounds() -> None:
    link = {"id": "plink_2", "object": "payment_link", "amount_type": "customer_choice", "presets": [500]}
    client, server, _ = make_async_client([json_response(200, link)])
    async with client:
        updated = await client.payment_links.update("plink_2", min_amount=None, max_amount=None, presets=[500])
    assert updated.amount_type == paymesh.PaymentLinkAmountType.CUSTOMER_CHOICE and updated.presets == [500]
    assert server.body(0) == {"min_amount": None, "max_amount": None, "presets": [500]}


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
    assert "customer_portal.sessions.create()" in surface(sync)
    assert "customer_portal.sessions.expire()" in surface(sync)
    assert "customer_portal.sessions.list()" in surface(sync)
    assert "customers.export_data()" in surface(sync)


async def test_async_subscription_metrics_and_movements() -> None:
    from .test_requests import MRR_MOVEMENT, SUBSCRIPTION_METRICS

    client, server, _ = make_async_client(
        [json_response(200, SUBSCRIPTION_METRICS),
         json_response(200, {"object": "list", "data": [MRR_MOVEMENT], "has_more": True, "next_cursor": "mrrm_1"}),
         json_response(200, {"object": "list", "data": [], "has_more": False, "next_cursor": None})]
    )
    async with client:
        m = await client.admin.analytics.subscription_metrics(interval="week")
        page = await client.admin.analytics.list_mrr_movements(kind="churn")
        moves = [x async for x in page.auto_paging_iter()]
    assert isinstance(m, paymesh.SubscriptionMetrics) and m.periods[1].churn == -50000
    assert m.periods[0].revenue_churn_rate is None
    assert server.requests[0].url.path == "/v1/admin/analytics/subscriptions"
    assert server.requests[0].url.params["interval"] == "week"
    assert [x.id for x in moves] == ["mrrm_1"] and isinstance(moves[0], paymesh.MrrMovement)
    assert server.requests[2].url.params["starting_after"] == "mrrm_1"


async def test_async_business_analytics() -> None:
    from .test_requests import ANALYTICS_BREAKDOWN, ANALYTICS_CUSTOMERS, ANALYTICS_FUNNEL, ANALYTICS_REVENUE

    client, server, _ = make_async_client(
        [json_response(200, ANALYTICS_REVENUE), json_response(200, ANALYTICS_BREAKDOWN),
         json_response(200, ANALYTICS_CUSTOMERS), json_response(200, ANALYTICS_FUNNEL)]
    )
    async with client:
        r = await client.admin.analytics.revenue(interval="month")
        b = await client.admin.analytics.breakdown(dimension="hour_of_day", limit=24)
        c = await client.admin.analytics.customers(limit=5)
        f = await client.admin.analytics.funnel()
    assert isinstance(r, paymesh.AnalyticsRevenue) and r.change.net_volume is None
    assert isinstance(b, paymesh.AnalyticsBreakdown) and isinstance(b.other, paymesh.AnalyticsBreakdownRow)
    assert isinstance(c, paymesh.AnalyticsCustomers) and c.top_customers[0].customer_id == "cus_1"
    assert isinstance(f, paymesh.AnalyticsFunnel) and f.checkout[1].count == 6
    assert [q.url.path for q in server.requests] == [
        "/v1/admin/analytics/revenue", "/v1/admin/analytics/breakdown",
        "/v1/admin/analytics/customers", "/v1/admin/analytics/funnel",
    ]
    assert server.requests[0].url.params["interval"] == "month"
    assert dict(server.requests[1].url.params) == {"dimension": "hour_of_day", "limit": "24"}
    assert server.requests[2].url.params["limit"] == "5"


async def test_async_customer_portal_sessions() -> None:
    from .test_requests import PORTAL_SESSION

    client, server, _ = make_async_client([json_response(201, PORTAL_SESSION), json_response(200, PORTAL_SESSION)])
    async with client:
        s = await client.customer_portal.sessions.create(customer="cus_1", expires_in=3600)
        await client.customer_portal.sessions.expire("cps_1")
    assert isinstance(s, paymesh.CustomerPortalSession) and s.url is not None
    assert server.body(0) == {"customer": "cus_1", "expires_in": 3600}
    assert server.requests[1].url.path == "/v1/customer_portal/sessions/cps_1/expire"


async def test_async_customer_portal_sessions_list() -> None:
    from .test_requests import PORTAL_SESSION

    page = {"object": "list", "data": [dict(PORTAL_SESSION, url=None, status="open")], "has_more": False}
    client, server, _ = make_async_client([json_response(200, page)])
    async with client:
        listed = await client.customer_portal.sessions.list(customer="cus_1", status="open", limit=5)
    assert [s.status for s in listed.data] == ["open"]
    assert dict(server.requests[0].url.params) == {"customer": "cus_1", "status": "open", "limit": "5"}


async def test_async_customer_export_data() -> None:
    from .test_requests import CUSTOMER_DATA_EXPORT

    client, server, _ = make_async_client([json_response(201, CUSTOMER_DATA_EXPORT)])
    async with client:
        e = await client.customers.export_data("cus_1")
    assert isinstance(e, paymesh.Export) and e.objects == ["customer_data"] and e.format == "json"
    assert server.requests[0].method == "POST"
    assert server.requests[0].url.path == "/v1/customers/cus_1/data_export"


async def test_async_message_endpoints_and_customer_messages() -> None:
    ep = {"id": "mep_1", "object": "message_endpoint", "channel": "sms", "target": "hooks.example.com", "kinds": ["receipt"], "status": "active", "livemode": False, "created_at": "2026-12-01T00:00:00Z"}
    msg = {"id": "msg_1", "object": "customer_message", "endpoint_id": "mep_1", "channel": "sms", "kind": "receipt", "object_type": "payment", "object_id": "pay_1", "to": "+91******0000", "status": "sent", "attempts": 1, "livemode": False, "created_at": "2026-12-01T00:00:00Z"}
    client, server, _ = make_async_client(
        [json_response(201, dict(ep, secret="whsec_abc")),
         json_response(200, {"object": "message_endpoint_test", "message_id": "msg_9", "delivered": True, "error": ""}),
         json_response(200, {"object": "list", "data": [msg], "has_more": True, "next_cursor": "msg_1"}),
         json_response(200, {"object": "list", "data": [], "has_more": False, "next_cursor": None})]
    )
    async with client:
        e = await client.admin.message_endpoints.create(url="https://hooks.example.com/sms", channel="sms", kinds=["receipt"])
        t = await client.admin.message_endpoints.test("mep_1", to="+919800000000")
        page = await client.admin.customer_messages.list(status="sent")
        msgs = [x async for x in page.auto_paging_iter()]
    assert isinstance(e, paymesh.MessageEndpoint) and e.secret == "whsec_abc"
    assert isinstance(t, paymesh.MessageEndpointTest) and t.delivered is True
    assert [x.id for x in msgs] == ["msg_1"] and isinstance(msgs[0], paymesh.CustomerMessage)
    assert server.requests[1].url.path == "/v1/admin/message_endpoints/mep_1/test"
    assert server.requests[3].url.params["starting_after"] == "msg_1"
    assert server.requests[3].url.params["status"] == "sent"


async def test_async_api_key_update() -> None:
    client, server, _ = make_async_client([json_response(200, {"id": "key_1", "object": "api_key"})])
    async with client:
        await client.admin.api_keys.update("key_1", daily_refund_limit=None)
    assert server.requests[0].method == "PATCH"
    assert server.requests[0].url.path == "/v1/admin/api_keys/key_1"
    assert server.body(0) == {"daily_refund_limit": None}
