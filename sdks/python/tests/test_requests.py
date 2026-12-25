from __future__ import annotations

import json
import re
import uuid
from datetime import datetime, timezone

import pytest

import paymesh

from .conftest import PAYMENT, json_response, make_client

UUID4 = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")


def test_create_payment_spec_example() -> None:
    client, server, _ = make_client([json_response(201, PAYMENT)])
    payment = client.payments.create(
        amount=250000,
        currency="INR",
        order_id="order_12345",
        payment_method={"type": "upi", "upi": {"flow": "intent"}},
        customer={"name": "Customer", "email": "customer@example.com"},
        return_url="https://merchant.example/payment-result",
    )
    req = server.requests[0]
    assert req.method == "POST"
    assert str(req.url) == "http://paymesh.test/v1/payments"
    assert server.body() == {
        "amount": 250000,
        "currency": "INR",
        "order_id": "order_12345",
        "payment_method": {"type": "upi", "upi": {"flow": "intent"}},
        "customer": {"name": "Customer", "email": "customer@example.com"},
        "return_url": "https://merchant.example/payment-result",
    }
    assert req.headers["Content-Type"] == "application/json"
    assert isinstance(payment, paymesh.Payment)
    assert payment.status == paymesh.PaymentStatus.REQUIRES_CUSTOMER_ACTION
    assert payment.next_action.type == "upi_intent"
    assert payment.next_action.upi_intent.intent_url == "upi://pay?pa=x"
    assert payment.checkout_url == "https://checkout.example/cs_1"


def test_standard_headers() -> None:
    client, server, _ = make_client([json_response(200, PAYMENT)])
    client.payments.retrieve("pay_1")
    h = server.requests[0].headers
    assert h["Authorization"] == "Bearer sk_test_123"
    assert h["User-Agent"] == "paymesh-python/0.1.0"
    assert h["PayMesh-Client"] == "python/0.1.0"
    assert h["PayMesh-Version"] == "2026-12-01"
    assert h["Accept"] == "application/json"
    assert "PayMesh-Tenant" not in h
    assert "Idempotency-Key" not in h  # reads never carry a key


def test_api_version_override_client_and_request() -> None:
    client, server, _ = make_client(
        [json_response(200, PAYMENT), json_response(200, PAYMENT)], api_version="2027-01-01"
    )
    client.payments.retrieve("pay_1")
    client.payments.retrieve("pay_1", paymesh_version="2027-06-01")
    assert server.requests[0].headers["PayMesh-Version"] == "2027-01-01"
    assert server.requests[1].headers["PayMesh-Version"] == "2027-06-01"


def test_tenant_and_extra_headers() -> None:
    client, server, _ = make_client(
        [json_response(200, PAYMENT), json_response(200, PAYMENT)],
        tenant="ten_default",
        default_headers={"X-Default": "1"},
    )
    client.payments.retrieve("pay_1")
    client.payments.retrieve(
        "pay_1", tenant="ten_other", extra_headers={"X-Request-Id": "abc"}
    )
    assert server.requests[0].headers["PayMesh-Tenant"] == "ten_default"
    assert server.requests[0].headers["X-Default"] == "1"
    assert server.requests[1].headers["PayMesh-Tenant"] == "ten_other"
    assert server.requests[1].headers["X-Request-Id"] == "abc"


def test_options_are_not_sent_as_params() -> None:
    client, server, _ = make_client([json_response(201, {"id": "rfd_1", "object": "refund"})])
    client.refunds.create(
        payment_id="pay_1",
        amount=100,
        idempotency_key="k1",
        timeout=5,
        tenant="ten_1",
        extra_headers={"X-A": "b"},
        max_retries=0,
        paymesh_version="2026-12-01",
    )
    assert server.body() == {"payment_id": "pay_1", "amount": 100}


def test_idempotency_key_generated_uuid4_for_mutations() -> None:
    client, server, _ = make_client([json_response(201, PAYMENT), json_response(201, PAYMENT)])
    client.payments.create(amount=1, currency="INR", order_id="o1")
    client.payments.create(amount=1, currency="INR", order_id="o2")
    k1 = server.requests[0].headers["Idempotency-Key"]
    k2 = server.requests[1].headers["Idempotency-Key"]
    assert UUID4.match(k1) and UUID4.match(k2)
    assert uuid.UUID(k1).version == 4
    assert k1 != k2


def test_caller_idempotency_key_honoured() -> None:
    client, server, _ = make_client([json_response(201, PAYMENT)])
    client.payments.create(
        amount=1, currency="INR", order_id="o1", idempotency_key="order_12345-attempt-1"
    )
    assert server.requests[0].headers["Idempotency-Key"] == "order_12345-attempt-1"


@pytest.mark.parametrize(
    "call,method",
    [
        (lambda c: c.customers.update("cus_1", name="A"), "PATCH"),
        (lambda c: c.customers.delete("cus_1"), "DELETE"),
        (lambda c: c.admin.routing_policies.update("rtp_1", name="x"), "PUT"),
        (lambda c: c.payments.sync("pay_1"), "POST"),
    ],
)
def test_idempotency_key_on_all_mutating_methods(call, method) -> None:  # type: ignore[no-untyped-def]
    client, server, _ = make_client([json_response(200, {"id": "x"})])
    call(client)
    assert server.requests[0].method == method
    assert UUID4.match(server.requests[0].headers["Idempotency-Key"])


def test_post_without_params_sends_empty_object_and_delete_sends_no_body() -> None:
    client, server, _ = make_client([json_response(200, PAYMENT), json_response(200, {})])
    client.payments.sync("pay_1")
    client.customers.delete("cus_1")
    assert server.requests[0].content == b"{}"
    assert server.requests[1].content == b""


def test_default_timeouts_read_10_write_30() -> None:
    client, server, _ = make_client([json_response(200, PAYMENT), json_response(201, PAYMENT)])
    client.payments.retrieve("pay_1")
    client.payments.create(amount=1, currency="INR", order_id="o")
    assert server.requests[0].extensions["timeout"]["read"] == 10.0
    assert server.requests[0].extensions["timeout"]["connect"] == 10.0
    assert server.requests[1].extensions["timeout"]["read"] == 30.0


def test_timeouts_configurable() -> None:
    client, server, _ = make_client(
        [json_response(200, PAYMENT), json_response(201, PAYMENT), json_response(200, PAYMENT)],
        read_timeout=2.0,
        write_timeout=4.0,
    )
    client.payments.retrieve("pay_1")
    client.payments.capture("pay_1")
    client.payments.retrieve("pay_1", timeout=1.5)
    assert server.requests[0].extensions["timeout"]["read"] == 2.0
    assert server.requests[1].extensions["timeout"]["read"] == 4.0
    assert server.requests[2].extensions["timeout"]["read"] == 1.5


def test_query_encoding() -> None:
    client, server, _ = make_client(
        [json_response(200, PAYMENT), json_response(200, {"object": "list", "data": []})]
    )
    client.payments.retrieve("pay_1", expand=["attempts", "refunds"])
    client.payments.list(
        limit=50,
        status="succeeded",
        created={"gte": "2026-12-01T00:00:00Z", "lt": datetime(2026, 12, 2, tzinfo=timezone.utc)},
        outcome_uncertain=False,
    )
    q0 = server.requests[0].url.params
    assert q0.get_list("expand[]") == ["attempts", "refunds"]
    q1 = server.requests[1].url.params
    assert q1["limit"] == "50"
    assert q1["status"] == "succeeded"
    assert q1["created[gte]"] == "2026-12-01T00:00:00Z"
    assert q1["created[lt]"] == "2026-12-02T00:00:00.000Z"
    assert q1["outcome_uncertain"] == "false"


def test_keyword_param_from_underscore() -> None:
    client, server, _ = make_client([json_response(200, {"to": "x", "rows": []})])
    summary = client.admin.analytics.summary(from_="2026-11-01T00:00:00Z", to="2026-12-01T00:00:00Z", group_by="connection,method")
    q = server.requests[0].url.params
    assert q["from"] == "2026-11-01T00:00:00Z"
    assert q["to"] == "2026-12-01T00:00:00Z"
    assert str(server.requests[0].url.path) == "/v1/admin/analytics/summary"
    assert isinstance(summary, paymesh.AnalyticsSummary)


def test_base_url_normalisation_and_path_escaping() -> None:
    client, server, _ = make_client([json_response(200, PAYMENT)])
    client.base_url = client._normalise_base_url("http://paymesh.test/v1/")
    client.payments.retrieve("pay/../x")
    assert server.requests[0].url.raw_path == b"/v1/payments/pay%2F..%2Fx"


def test_empty_path_param_rejected() -> None:
    client, server, _ = make_client([])
    with pytest.raises(ValueError):
        client.payments.retrieve("")
    for bad in (".", ".."):
        with pytest.raises(ValueError):
            client.payments.retrieve(bad)
        with pytest.raises(ValueError):
            client.subscriptions.retry_charge("sub_1", bad)
    assert server.requests == []


def test_plain_http_refused_for_remote_hosts() -> None:
    for url in ("http://payments.example.com", "http://10.0.0.5:8080/v1", "ftp://x", "payments.example.com"):
        with pytest.raises(ValueError):
            paymesh.Client(api_key="sk_test_123", base_url=url)
        with pytest.raises(ValueError):
            paymesh.AsyncClient(api_key="sk_test_123", base_url=url)
    for url in ("http://localhost:8080", "http://127.0.0.1:9", "http://[::1]:8080", "https://payments.example.com"):
        assert paymesh.Client(api_key="sk_test_123", base_url=url).base_url == url
    client = paymesh.Client(api_key="sk_test_123", base_url="http://payments.internal", allow_insecure_http=True)
    assert client.base_url == "http://payments.internal"


def test_subscription_mandate_change() -> None:
    sub = {
        "id": "sub_1",
        "object": "subscription",
        "mandate_id": "mdt_1",
        "pending_mandate": {"id": "mdt_2", "approve_by": "2027-01-07T00:00:00Z", "checkout_url": "https://checkout.example/cs_2"},
    }
    client, server, _ = make_client([json_response(200, sub), json_response(200, {"id": "sub_1", "object": "subscription"})])
    s = client.subscriptions.change_mandate("sub_1", method={"type": "upi"}, max_amount=50000, return_url="https://m.example/done")
    assert isinstance(s.pending_mandate, paymesh.SubscriptionPendingMandate)
    assert s.pending_mandate.id == "mdt_2"
    assert s.pending_mandate.checkout_url == "https://checkout.example/cs_2"
    client.subscriptions.cancel_mandate_change("sub_1")
    first, second = server.requests
    assert first.method == "POST" and first.url.path == "/v1/subscriptions/sub_1/mandate_change"
    assert json.loads(first.content) == {"method": {"type": "upi"}, "max_amount": 50000, "return_url": "https://m.example/done"}
    assert first.headers["Idempotency-Key"]
    assert second.method == "POST" and second.url.path == "/v1/subscriptions/sub_1/mandate_change/cancel"


def test_api_key_from_env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("PAYMESH_SECRET_KEY", "sk_test_env")
    client = paymesh.Client()
    assert client.api_key == "sk_test_env"
    assert client.base_url == "http://localhost:8080"
    monkeypatch.delenv("PAYMESH_SECRET_KEY")
    with pytest.raises(ValueError):
        paymesh.Client()


@pytest.mark.parametrize(
    "call,method,path",
    [
        (lambda c: c.checkout.sessions.create(amount=1, currency="INR", order_id="o"), "POST", "/v1/checkout/sessions"),
        (lambda c: c.checkout.sessions.expire("cs_1"), "POST", "/v1/checkout/sessions/cs_1/expire"),
        (lambda c: c.customer_portal.sessions.create(customer="cus_1"), "POST", "/v1/customer_portal/sessions"),
        (lambda c: c.customer_portal.sessions.expire("cps_1"), "POST", "/v1/customer_portal/sessions/cps_1/expire"),
        (lambda c: c.payments.confirm("pay_1"), "POST", "/v1/payments/pay_1/confirm"),
        (lambda c: c.payments.cancel("pay_1", reason="duplicate"), "POST", "/v1/payments/pay_1/cancel"),
        (lambda c: c.payments.review("pay_1", decision="approve"), "POST", "/v1/payments/pay_1/review"),
        (lambda c: c.payments.timeline("pay_1"), "GET", "/v1/payments/pay_1/timeline"),
        (lambda c: c.refunds.cancel("rfd_1"), "POST", "/v1/refunds/rfd_1/cancel"),
        (lambda c: c.customers.delete_payment_method("cus_1", "pmt_1"), "DELETE", "/v1/customers/cus_1/payment_methods/pmt_1"),
        (lambda c: c.customers.export_data("cus_1"), "POST", "/v1/customers/cus_1/data_export"),
        (lambda c: c.payment_links.deactivate("plink_1"), "POST", "/v1/payment_links/plink_1/deactivate"),
        (lambda c: c.payment_links.send("plink_1"), "POST", "/v1/payment_links/plink_1/send"),
        (lambda c: c.mandates.create_execution("mdt_1", amount=100), "POST", "/v1/mandates/mdt_1/executions"),
        (lambda c: c.mandates.revoke("mdt_1"), "POST", "/v1/mandates/mdt_1/revoke"),
        (lambda c: c.plans.create(name="Milk", amount=4900, currency="INR", frequency="daily"), "POST", "/v1/plans"),
        (lambda c: c.plans.update("plan_1", active=False), "PATCH", "/v1/plans/plan_1"),
        (lambda c: c.subscriptions.create(customer_id="cus_1", plan_id="plan_1", mandate_id="mdt_1"), "POST", "/v1/subscriptions"),
        (lambda c: c.subscriptions.cancel("sub_1", at_period_end=True), "POST", "/v1/subscriptions/sub_1/cancel"),
        (lambda c: c.subscriptions.retry_charge("sub_1", "sch_1"), "POST", "/v1/subscriptions/sub_1/charges/sch_1/retry"),
        (lambda c: c.subscriptions.change_mandate("sub_1", mandate_id="mdt_2"), "POST", "/v1/subscriptions/sub_1/mandate_change"),
        (lambda c: c.subscriptions.cancel_mandate_change("sub_1"), "POST", "/v1/subscriptions/sub_1/mandate_change/cancel"),
        (lambda c: c.subscriptions.refund_credit("sub_1", amount=1000), "POST", "/v1/subscriptions/sub_1/refund_credit"),
        (lambda c: c.subscriptions.preview_plan_change("sub_1", plan_id="plan_2"), "GET", "/v1/subscriptions/sub_1/plan_change_preview"),
        (lambda c: c.invoices.create("pay_1"), "POST", "/v1/payments/pay_1/invoice"),
        (lambda c: c.invoices.create("pay_1", place_of_supply="KA", buyer={"name": "Asha"}), "POST", "/v1/payments/pay_1/invoice"),
        (lambda c: c.invoices.retrieve("inv_1", expand=["customer_pii"]), "GET", "/v1/invoices/inv_1"),
        (lambda c: c.invoices.create_credit_note("inv_1", amount=500, reason="Discount"), "POST", "/v1/invoices/inv_1/credit_notes"),
        (lambda c: c.disputes.submit_evidence("dp_1", explanation="x", file_ids=["file_1"], file_types={"file_1": "receipt"}), "POST", "/v1/disputes/dp_1/evidence"),
        (lambda c: c.disputes.accept("dp_1"), "POST", "/v1/disputes/dp_1/accept"),
        (lambda c: c.disputes.accept("dp_1", handled_externally=True), "POST", "/v1/disputes/dp_1/accept"),
        (lambda c: c.events.retrieve("evt_1"), "GET", "/v1/events/evt_1"),
        (lambda c: c.admin.connections.override_health("conn_1", method="upi", state="forced_open"), "POST", "/v1/admin/connections/conn_1/health/override"),
        (lambda c: c.admin.connections.rotate_credentials("conn_1"), "POST", "/v1/admin/connections/conn_1/rotate_credentials"),
        (lambda c: c.admin.routing_policies.simulate(payment={"amount": 1}), "POST", "/v1/admin/routing/simulate"),
        (lambda c: c.admin.routing_policies.rollback("rtp_1", version=3), "POST", "/v1/admin/routing_policies/rtp_1/rollback"),
        (lambda c: c.admin.routing_decisions.replay("rd_1"), "POST", "/v1/admin/routing/decisions/rd_1/replay"),
        (lambda c: c.admin.webhook_endpoints.rotate_secret("we_1", overlap_hours=24), "POST", "/v1/admin/webhook_endpoints/we_1/rotate_secret"),
        (lambda c: c.admin.connections.enable("conn_1", skip_check=True, skip_check_reason="Took payments for years"), "POST", "/v1/admin/connections/conn_1/enable"),
        (lambda c: c.admin.connections.verification("conn_1"), "GET", "/v1/admin/connections/conn_1/verification"),
        (lambda c: c.admin.go_live.get(), "GET", "/v1/admin/go_live"),
        (lambda c: c.admin.connections.test_payment("conn_1", amount=100, currency="INR"), "POST", "/v1/admin/connections/conn_1/test_payment"),
        (lambda c: c.admin.alerts.list(status="open"), "GET", "/v1/admin/alerts"),
        (lambda c: c.admin.alert_channels.create(type="email", name="Ops", email="ops@example.com"), "POST", "/v1/admin/alert_channels"),
        (lambda c: c.admin.alert_channels.update("alc_1", status="paused"), "PATCH", "/v1/admin/alert_channels/alc_1"),
        (lambda c: c.admin.alert_channels.delete("alc_1"), "DELETE", "/v1/admin/alert_channels/alc_1"),
        (lambda c: c.admin.alert_channels.test("alc_1"), "POST", "/v1/admin/alert_channels/alc_1/test"),
        (lambda c: c.admin.message_endpoints.list(), "GET", "/v1/admin/message_endpoints"),
        (lambda c: c.admin.message_endpoints.update("mep_1", status="paused"), "PATCH", "/v1/admin/message_endpoints/mep_1"),
        (lambda c: c.admin.message_endpoints.delete("mep_1"), "DELETE", "/v1/admin/message_endpoints/mep_1"),
        (lambda c: c.admin.customer_messages.list(status="failed"), "GET", "/v1/admin/customer_messages"),
        (lambda c: c.admin.events.redeliver("evt_1", endpoint_id="we_1"), "POST", "/v1/admin/events/evt_1/redeliver"),
        (lambda c: c.admin.api_keys.roll("key_1"), "POST", "/v1/admin/api_keys/key_1/roll"),
        (lambda c: c.admin.reconciliation.resolve_item("ri_1", resolution="accepted"), "POST", "/v1/admin/reconciliation/items/ri_1/resolve"),
        (lambda c: c.admin.reconciliation.check_settlement_bank("stl_1", status="received"), "POST", "/v1/admin/settlements/stl_1/bank_check"),
        (lambda c: c.admin.reconciliation.fee_audit(connection_id="conn_1"), "GET", "/v1/admin/reconciliation/fee_audit"),
        (lambda c: c.admin.analytics.overview(), "GET", "/v1/admin/analytics/overview"),
        (lambda c: c.admin.analytics.timeseries(metric="success_rate", interval="hour"), "GET", "/v1/admin/analytics/timeseries"),
        (lambda c: c.admin.analytics.revenue(), "GET", "/v1/admin/analytics/revenue"),
        (lambda c: c.admin.analytics.breakdown(), "GET", "/v1/admin/analytics/breakdown"),
        (lambda c: c.admin.analytics.customers(), "GET", "/v1/admin/analytics/customers"),
        (lambda c: c.admin.analytics.funnel(), "GET", "/v1/admin/analytics/funnel"),
    ],
)
def test_routes(call, method, path) -> None:  # type: ignore[no-untyped-def]
    client, server, _ = make_client([json_response(200, {"id": "x"})])
    call(client)
    assert server.requests[0].method == method
    assert server.requests[0].url.path == path


def test_subscription_proration() -> None:
    preview = {
        "object": "plan_change_preview",
        "plan_id": "plan_2",
        "proration": [{"description": "Unused time on Gold", "amount": -24145}, {"description": "Remaining time on Platinum", "amount": 38710}],
        "proration_amount": 14565,
        "next_payment_amount": 94565,
        "currency": "INR",
    }
    sub = {"id": "sub_1", "object": "subscription", "pending_amount": 14565, "pending_lines": preview["proration"]}
    client, server, _ = make_client([json_response(200, preview), json_response(200, sub)])
    p = client.subscriptions.preview_plan_change("sub_1", plan_id="plan_2")
    assert isinstance(p, paymesh.PlanChangePreview)
    assert isinstance(p.proration[0], paymesh.SubscriptionLine)
    assert p.proration[0].amount == -24145 and p.next_payment_amount == 94565
    assert server.requests[0].url.params["plan_id"] == "plan_2"
    s = client.subscriptions.update("sub_1", plan_id="plan_2", proration="next_payment")
    assert isinstance(s.pending_lines[1], paymesh.SubscriptionLine) and s.pending_amount == 14565
    assert json.loads(server.requests[1].content) == {"plan_id": "plan_2", "proration": "next_payment"}


def test_message_endpoints_and_customer_messages() -> None:
    ep = {"id": "mep_1", "object": "message_endpoint", "channel": "whatsapp", "target": "hooks.example.com", "kinds": ["payment_link"], "status": "active", "last_sent_at": None, "last_error": None, "last_error_at": None, "livemode": False, "created_at": "2026-12-01T00:00:00Z"}

    def msg(id_: str) -> "dict[str, object]":
        return {"id": id_, "object": "customer_message", "endpoint_id": "mep_1", "channel": "whatsapp", "kind": "payment_link", "object_type": "payment_link", "object_id": "plink_1", "to": "+91******0000", "status": "failed", "attempts": 3, "last_error": "HTTP 500", "livemode": False, "created_at": "2026-12-01T00:00:00Z", "sent_at": None}

    client, server, _ = make_client(
        [
            json_response(201, dict(ep, secret="whsec_abc")),
            json_response(200, dict(ep, kinds=["payment_link", "receipt"])),
            json_response(200, {"object": "message_endpoint_test", "message_id": "msg_9", "delivered": False, "error": "HTTP 500"}),
            json_response(200, {"object": "list", "data": [msg("msg_2")], "has_more": True, "next_cursor": "msg_2"}),
            json_response(200, {"object": "list", "data": [msg("msg_1")], "has_more": False, "next_cursor": "msg_1"}),
        ]
    )
    e = client.admin.message_endpoints.create(
        url="https://hooks.example.com/wa", channel="whatsapp", kinds=[paymesh.CustomerMessageKind.PAYMENT_LINK]
    )
    assert isinstance(e, paymesh.MessageEndpoint) and e.secret == "whsec_abc" and e.last_sent_at is None
    e = client.admin.message_endpoints.update("mep_1", kinds=["payment_link", "receipt"])
    assert e.kinds == ["payment_link", "receipt"]
    t = client.admin.message_endpoints.test("mep_1", to="+919800000000")
    assert isinstance(t, paymesh.MessageEndpointTest) and t.delivered is False and t.error == "HTTP 500"
    page = client.admin.customer_messages.list(status="failed", object_id="plink_1")
    items = list(page.auto_paging_iter())
    assert [m.id for m in items] == ["msg_2", "msg_1"]
    assert isinstance(items[0], paymesh.CustomerMessage) and items[1].to == "+91******0000"
    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/admin/message_endpoints"),
        ("PATCH", "/v1/admin/message_endpoints/mep_1"),
        ("POST", "/v1/admin/message_endpoints/mep_1/test"),
        ("GET", "/v1/admin/customer_messages"),
        ("GET", "/v1/admin/customer_messages"),
    ]
    assert json.loads(r[0].content) == {"url": "https://hooks.example.com/wa", "channel": "whatsapp", "kinds": ["payment_link"]}
    assert r[0].headers.get("Idempotency-Key")
    assert json.loads(r[1].content) == {"kinds": ["payment_link", "receipt"]}
    assert json.loads(r[2].content) == {"to": "+919800000000"}
    assert r[3].url.params["status"] == "failed" and "starting_after" not in r[3].url.params
    assert r[4].url.params["starting_after"] == "msg_2" and r[4].url.params["object_id"] == "plink_1"


def test_coupons() -> None:
    coupon = {"id": "cpn_1", "object": "coupon", "code": "WELCOME10", "name": "Welcome", "percent_off": 1000, "duration": "repeating", "duration_periods": 2, "times_redeemed": 0, "active": True}
    page = {"object": "list", "data": [coupon], "has_more": False, "next_cursor": None}
    sub = {"id": "sub_1", "object": "subscription", "coupon_id": "cpn_1", "coupon_periods_left": 2}
    client, server, _ = make_client(
        [json_response(201, coupon), json_response(200, coupon), json_response(200, page), json_response(200, coupon)]
        + [json_response(200, sub)] * 3
    )
    c = client.coupons.create(code="welcome10", name="Welcome", percent_off=1000, duration="repeating", duration_periods=2)
    assert isinstance(c, paymesh.Coupon) and c.percent_off == 1000 and c.amount_off is None
    client.coupons.retrieve("cpn_1")
    assert [x.id for x in client.coupons.list(active=True, code="welcome10").auto_paging_iter()] == ["cpn_1"]
    client.coupons.update("cpn_1", active=False)
    s = client.subscriptions.create(customer_id="cus_1", plan_id="plan_1", mandate_id="mdt_1", coupon="WELCOME10")
    assert s.coupon_id == "cpn_1" and s.coupon_periods_left == 2
    client.subscriptions.update("sub_1", coupon="cpn_2")
    client.subscriptions.update("sub_1", coupon=None, metadata={"k": "v"})
    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/coupons"),
        ("GET", "/v1/coupons/cpn_1"),
        ("GET", "/v1/coupons"),
        ("PATCH", "/v1/coupons/cpn_1"),
        ("POST", "/v1/subscriptions"),
        ("PATCH", "/v1/subscriptions/sub_1"),
        ("PATCH", "/v1/subscriptions/sub_1"),
    ]
    assert json.loads(r[0].content) == {"code": "welcome10", "name": "Welcome", "percent_off": 1000, "duration": "repeating", "duration_periods": 2}
    assert r[2].url.params["active"] == "true" and r[2].url.params["code"] == "welcome10"
    assert json.loads(r[3].content) == {"active": False}
    assert json.loads(r[4].content)["coupon"] == "WELCOME10"
    assert json.loads(r[5].content) == {"coupon": "cpn_2"}
    assert json.loads(r[6].content) == {"coupon": None, "metadata": {"k": "v"}}


def test_payment_links() -> None:
    link = {
        "id": "plink_1",
        "object": "payment_link",
        "url": "http://paymesh.test/pay/abc",
        "amount": 100000,
        "currency": "INR",
        "status": "active",
        "reference": "INV-42",
        "accept_partial": True,
        "min_partial_amount": 10000,
        "amount_paid": 25000,
        "amount_due": 75000,
        "reminder_days": [3, 7],
        "remind_before_expiry": True,
        "next_reminder_at": "2026-12-13T07:00:00.000Z",
        "reminders_sent": 0,
        "created_at": "2026-12-10T07:00:00.000Z",
        "livemode": True,
    }
    page = {"object": "list", "data": [link], "has_more": False, "next_cursor": None}
    client, server, _ = make_client(
        [json_response(201, link), json_response(200, page)] + [json_response(200, link)] * 3
    )
    created = client.payment_links.create(
        amount=100000,
        currency="INR",
        expires_at="2026-12-31T00:00:00.000Z",
        customer_notify={"email": "asha@example.com"},
        reference="INV-42",
        accept_partial=True,
        min_partial_amount=10000,
        reminder_days=[3, 7],
        remind_before_expiry=True,
    )
    assert isinstance(created, paymesh.PaymentLink)
    assert created.amount_due == 75000 and created.amount_paid == 25000
    assert created.reminder_days == [3, 7] and created.reminders_sent == 0
    assert created.max_uses is None and created.customer_notify is None
    listed = client.payment_links.list(
        status=paymesh.PaymentLinkStatus.ACTIVE,
        reference="INV-42",
        accept_partial=True,
        created={"gte": "2026-12-01T00:00:00Z", "lt": "2027-01-01T00:00:00Z"},
    )
    assert [x.id for x in listed.auto_paging_iter()] == ["plink_1"]
    client.payment_links.update(
        "plink_1", description="December rent", max_uses=None, expires_at=None,
        reference=None, min_partial_amount=None, reminder_days=None, customer_notify=None,
        remind_before_expiry=False,
    )
    client.payment_links.update(
        "plink_1", reminder_days=[5], customer_notify={"email": "b@example.com"}, metadata={"k": "v"}
    )
    client.payment_links.activate("plink_1")
    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/payment_links"),
        ("GET", "/v1/payment_links"),
        ("PATCH", "/v1/payment_links/plink_1"),
        ("PATCH", "/v1/payment_links/plink_1"),
        ("POST", "/v1/payment_links/plink_1/activate"),
    ]
    assert json.loads(r[0].content) == {
        "amount": 100000,
        "currency": "INR",
        "expires_at": "2026-12-31T00:00:00.000Z",
        "customer_notify": {"email": "asha@example.com"},
        "reference": "INV-42",
        "accept_partial": True,
        "min_partial_amount": 10000,
        "reminder_days": [3, 7],
        "remind_before_expiry": True,
    }
    q = r[1].url.params
    assert q["status"] == "active" and q["reference"] == "INV-42" and q["accept_partial"] == "true"
    assert q["created[gte]"] == "2026-12-01T00:00:00Z" and q["created[lt]"] == "2027-01-01T00:00:00Z"
    assert json.loads(r[2].content) == {
        "description": "December rent",
        "max_uses": None,
        "expires_at": None,
        "reference": None,
        "min_partial_amount": None,
        "reminder_days": None,
        "customer_notify": None,
        "remind_before_expiry": False,
    }
    assert json.loads(r[3].content) == {
        "reminder_days": [5],
        "customer_notify": {"email": "b@example.com"},
        "metadata": {"k": "v"},
    }
    assert r[4].content == b"" or json.loads(r[4].content) == {}
    assert "Idempotency-Key" in r[2].headers and "Idempotency-Key" in r[4].headers
    assert paymesh.EventType.PAYMENT_LINK_PAID == "payment_link.paid"
    assert paymesh.EventType.PAYMENT_LINK_COMPLETED == "payment_link.completed"
    assert paymesh.EventType.PAYMENT_LINK_EXPIRED == "payment_link.expired"


def test_payment_link_customer_choice() -> None:
    link = {
        "id": "plink_2",
        "object": "payment_link",
        "url": "http://paymesh.test/pay/def",
        "amount": 50000,
        "currency": "INR",
        "status": "active",
        "accept_partial": False,
        "amount_paid": 0,
        "amount_type": "customer_choice",
        "min_amount": 10000,
        "max_amount": 500000,
        "presets": [25000, 50000, 100000],
        "created_at": "2026-12-10T07:00:00.000Z",
        "livemode": False,
    }
    client, server, _ = make_client([json_response(201, link)] + [json_response(200, link)] * 2)
    created = client.payment_links.create(
        amount=50000,
        currency="INR",
        max_uses=100,
        amount_type=paymesh.PaymentLinkAmountType.CUSTOMER_CHOICE,
        min_amount=10000,
        max_amount=500000,
        presets=[100000, 25000, 50000],
    )
    assert isinstance(created, paymesh.PaymentLink)
    assert created.amount_type == paymesh.PaymentLinkAmountType.CUSTOMER_CHOICE
    assert created.min_amount == 10000 and created.max_amount == 500000
    assert created.presets == [25000, 50000, 100000]
    client.payment_links.update("plink_2", min_amount=20000, max_amount=400000, presets=[30000])
    client.payment_links.update("plink_2", min_amount=None, max_amount=None, presets=None)
    r = server.requests
    assert json.loads(r[0].content) == {
        "amount": 50000,
        "currency": "INR",
        "max_uses": 100,
        "amount_type": "customer_choice",
        "min_amount": 10000,
        "max_amount": 500000,
        "presets": [100000, 25000, 50000],
    }
    assert json.loads(r[1].content) == {"min_amount": 20000, "max_amount": 400000, "presets": [30000]}
    assert json.loads(r[2].content) == {"min_amount": None, "max_amount": None, "presets": None}
    assert paymesh.PaymentLinkAmountType.FIXED == "fixed"


def test_dispute_defense_reasons() -> None:
    dispute = {
        "id": "dsp_1",
        "object": "dispute",
        "status": "needs_response",
        "evidence": {"file_ids": ["file_1"], "evidence": {}, "defense_reason": "SupplyDefenseMaterial", "document_types": {"file_1": "DefenseMaterial"}},
        "answer": {"evidence": True, "accept": True, "file_types": [], "one_file_per_type": False, "file_required": True, "max_text": 0, "max_file_bytes": 2000000, "defense_reasons": True, "no_text": True, "content_types": ["application/pdf", "image/jpeg", "image/tiff"]},
    }
    reasons = {
        "object": "list",
        "data": [
            {"object": "defense_reason", "code": "SupplyDefenseMaterial", "satisfied": False, "documents": [{"code": "GoodsOrServicesProvided", "requirement": "required", "available": True}, {"code": "DefenseMaterial", "requirement": "one_or_more"}]},
            {"object": "defense_reason", "code": "WithdrawalOfTheDispute", "satisfied": True, "documents": []},
        ],
        "has_more": False,
        "next_cursor": None,
    }
    run = {"id": "rr_1", "object": "reconciliation_run", "origin": "provider_report"}
    client, server, _ = make_client(
        [json_response(200, dispute), json_response(200, reasons), json_response(200, dispute), json_response(200, dispute), json_response(200, run)]
    )
    d = client.disputes.retrieve("dsp_1")
    assert isinstance(d.answer, paymesh.DisputeAnswer) and isinstance(d.evidence, paymesh.DisputeEvidence)
    assert d.answer.defense_reasons is True and d.answer.no_text is True
    assert d.answer.content_types == ["application/pdf", "image/jpeg", "image/tiff"]
    assert d.evidence.defense_reason == "SupplyDefenseMaterial" and d.evidence.document_types["file_1"] == "DefenseMaterial"
    assert d.evidence.handled_externally is None
    page = client.disputes.list_defense_reasons("dsp_1")
    assert [r.code for r in page.data] == ["SupplyDefenseMaterial", "WithdrawalOfTheDispute"]
    first = page.data[0]
    assert isinstance(first, paymesh.DisputeDefenseReason) and isinstance(first.documents[0], paymesh.DisputeDefenseReasonDocument)
    assert first.documents[0].requirement == paymesh.DisputeDocumentRequirement.REQUIRED and first.documents[0].available is True
    assert first.documents[1].requirement == paymesh.DisputeDocumentRequirement.ONE_OR_MORE and first.documents[1].available is None
    assert page.data[1].satisfied is True and not page.has_more
    client.disputes.submit_evidence("dsp_1", file_ids=["file_1"], defense_reason="SupplyDefenseMaterial", document_types={"file_1": "DefenseMaterial"})
    client.disputes.submit_evidence("dsp_1", defense_reason="")
    r = client.admin.reconciliation.retrieve_run("rr_1")
    assert r.origin == paymesh.ReconciliationRunOrigin.PROVIDER_REPORT
    reqs = server.requests
    assert [(x.method, x.url.path) for x in reqs] == [
        ("GET", "/v1/disputes/dsp_1"),
        ("GET", "/v1/disputes/dsp_1/defense_reasons"),
        ("POST", "/v1/disputes/dsp_1/evidence"),
        ("POST", "/v1/disputes/dsp_1/evidence"),
        ("GET", "/v1/admin/reconciliation/runs/rr_1"),
    ]
    assert json.loads(reqs[2].content) == {"file_ids": ["file_1"], "defense_reason": "SupplyDefenseMaterial", "document_types": {"file_1": "DefenseMaterial"}}
    assert json.loads(reqs[3].content) == {"defense_reason": ""}


SUBSCRIPTION_METRICS = {
    "object": "subscription_metrics",
    "currency": "INR",
    "timezone": "Asia/Kolkata",
    "interval": "month",
    "from": "2026-10-31T18:30:00Z",
    "to": "2026-12-31T18:30:00Z",
    "current": {"mrr": 150000, "arr": 1800000, "subscriptions": 3, "customers": 2, "arpu": 75000},
    "periods": [
        {"start": "2026-10-31T18:30:00Z", "end": "2026-11-30T18:30:00Z", "mrr_start": 0, "mrr_end": 200000, "new": 200000,
         "expansion": 0, "reactivation": 0, "contraction": 0, "churn": 0, "net_new": 200000, "subscriptions_start": 0,
         "subscriptions_end": 4, "new_subscriptions": 4, "churned_subscriptions": 0, "subscription_churn_rate": None,
         "revenue_churn_rate": None},
        {"start": "2026-11-30T18:30:00Z", "end": "2026-12-31T18:30:00Z", "mrr_start": 200000, "mrr_end": 150000, "new": 0,
         "expansion": 10000, "reactivation": 0, "contraction": -10000, "churn": -50000, "net_new": -50000,
         "subscriptions_start": 4, "subscriptions_end": 3, "new_subscriptions": 0, "churned_subscriptions": 1,
         "subscription_churn_rate": 0.25, "revenue_churn_rate": 0.3},
    ],
}

MRR_MOVEMENT = {
    "id": "mrrm_1", "object": "mrr_movement", "subscription_id": "sub_1", "customer_id": "cus_1", "plan_id": "plan_1",
    "currency": "INR", "kind": "churn", "mrr_delta": -50000, "mrr_after": 0, "subscriber_delta": -1, "status": "cancelled",
    "occurred_at": "2026-12-05T10:00:00Z", "livemode": False,
}


def test_subscription_metrics() -> None:
    client, server, _ = make_client([json_response(200, SUBSCRIPTION_METRICS)])
    m = client.admin.analytics.subscription_metrics(
        interval="month", currency="INR", from_="2026-11-01T00:00:00Z", to=datetime(2026, 12, 31, tzinfo=timezone.utc)
    )
    req = server.requests[0]
    assert req.method == "GET" and req.url.path == "/v1/admin/analytics/subscriptions"
    assert dict(req.url.params) == {
        "interval": "month", "currency": "INR", "from": "2026-11-01T00:00:00Z", "to": "2026-12-31T00:00:00.000Z",
    }
    assert isinstance(m, paymesh.SubscriptionMetrics)
    assert isinstance(m.current, paymesh.SubscriptionMetricsCurrent)
    assert m.current.mrr == 150000 and m.current.arr == 1800000 and m.current.arpu == 75000
    assert m["from"] == "2026-10-31T18:30:00Z" and m.timezone == "Asia/Kolkata"
    first, second = m.periods
    assert isinstance(second, paymesh.SubscriptionMetricsPeriod)
    assert first.subscription_churn_rate is None and first.revenue_churn_rate is None
    assert second.churn == -50000 and second.contraction == -10000 and second.net_new == -50000
    assert second.subscription_churn_rate == 0.25 and second.revenue_churn_rate == 0.3


def test_list_mrr_movements() -> None:
    page1 = {"object": "list", "data": [MRR_MOVEMENT], "has_more": True, "next_cursor": "mrrm_1"}
    page2 = {"object": "list", "data": [dict(MRR_MOVEMENT, id="mrrm_2", kind="new", mrr_delta=50000, mrr_after=50000, subscriber_delta=1)],
             "has_more": False, "next_cursor": "mrrm_2"}
    client, server, _ = make_client([json_response(200, page1), json_response(200, page2)])
    page = client.admin.analytics.list_mrr_movements(
        limit=1, kind=paymesh.MrrMovementKind.CHURN, subscription_id="sub_1", currency="INR", from_="2026-12-01T00:00:00Z"
    )
    assert isinstance(page.data[0], paymesh.MrrMovement)
    assert page.data[0].mrr_delta == -50000 and page.data[0].kind == "churn"
    items = list(page.auto_paging_iter())
    assert [x.id for x in items] == ["mrrm_1", "mrrm_2"]
    r = server.requests
    assert r[0].url.path == "/v1/admin/analytics/subscriptions/movements"
    assert dict(r[0].url.params) == {
        "limit": "1", "kind": "churn", "subscription_id": "sub_1", "currency": "INR", "from": "2026-12-01T00:00:00Z",
    }
    assert r[1].url.params["starting_after"] == "mrrm_1" and r[1].url.params["kind"] == "churn"


_REVENUE_KPIS = {
    "payments": 10, "succeeded": 8, "failed": 2, "success_rate": 0.8, "gross_volume": 800000, "average_order_value": 100000,
    "refunds": 1, "refunded_amount": 50000, "refund_rate": 0.0625, "disputes": 1, "disputed_amount": 100000,
    "disputes_lost_amount": 100000, "dispute_rate": 0.125, "net_volume": 650000, "fees_reported": 16000,
    "estimated_fees": 18000, "customers": 5,
}

ANALYTICS_REVENUE = {
    "object": "analytics_revenue", "currency": "INR", "timezone": "Asia/Kolkata", "interval": "week",
    "from": "2026-11-30T18:30:00.000Z", "to": "2026-12-07T18:30:00.000Z",
    "current": _REVENUE_KPIS, "previous": dict(_REVENUE_KPIS, payments=0, succeeded=0, gross_volume=0, customers=0),
    "change": {"gross_volume": None, "net_volume": None, "succeeded": None, "average_order_value": None, "customers": None,
               "success_rate": 0.8, "refund_rate": 0.0625, "dispute_rate": 0.125},
    "periods": [{"start": "2026-11-30T18:30:00.000Z", "end": "2026-12-07T18:30:00.000Z", "payments": 10, "succeeded": 8,
                 "success_rate": 0.8, "gross_volume": 800000, "refunded_amount": 50000, "disputes_lost_amount": 100000,
                 "net_volume": 650000, "average_order_value": 100000}],
    "label": "PayMesh records, not bank settlement, until reconciled.",
}


def _breakdown_row(key: str, **extra: object) -> dict:  # type: ignore[type-arg]
    return dict({"key": key, "payments": 4, "succeeded": 3, "failed": 1, "success_rate": 0.75, "gross_volume": 300000,
                 "failed_amount": 100000, "average_order_value": 100000, "payment_share": 0.4, "volume_share": 0.5}, **extra)


ANALYTICS_BREAKDOWN = {
    "object": "analytics_breakdown", "dimension": "connection", "currency": "INR", "timezone": "Asia/Kolkata",
    "from": "2026-11-10T00:00:00.000Z", "to": "2026-12-10T00:00:00.000Z",
    "rows": [_breakdown_row("conn_1", label="Razorpay live", provider="razorpay")], "other": _breakdown_row(""),
    "label": "PayMesh records",
}

ANALYTICS_CUSTOMERS = {
    "object": "analytics_customers", "currency": "INR", "timezone": "Asia/Kolkata",
    "from": "2026-11-10T00:00:00.000Z", "to": "2026-12-10T00:00:00.000Z",
    "paying_customers": 3, "new_customers": 2, "returning_customers": 1, "repeat_customers": 1, "repeat_rate": 0.3333,
    "customers_created": 4, "revenue_per_customer": 150000, "payments_per_customer": 1.5, "average_lifetime_value": 200000,
    "guest_payments": 2, "guest_volume": 40000, "customer_volume": 450000,
    "top_customers": [
        {"customer_id": "cus_1", "reference": "USR-1", "payments": 2, "gross_volume": 300000, "lifetime_value": 400000,
         "first_paid_at": "2026-10-01T00:00:00.000Z", "last_paid_at": "2026-12-09T00:00:00.000Z"},
        {"customer_id": "cus_2", "payments": 1, "gross_volume": 100000, "lifetime_value": 100000,
         "first_paid_at": "2026-12-01T00:00:00.000Z", "last_paid_at": "2026-12-01T00:00:00.000Z"},
    ],
    "label": "PayMesh records",
}


def _steps(*steps: tuple) -> list:  # type: ignore[type-arg]
    return [{"step": s, "count": n, "rate": r} for s, n, r in steps]


ANALYTICS_FUNNEL = {
    "object": "analytics_funnel", "from": "2026-11-10T00:00:00.000Z", "to": "2026-12-10T00:00:00.000Z",
    "checkout": _steps(("created", 10, 1.0), ("payment_started", 6, 0.6), ("completed", 5, 0.5)), "checkout_closed": 3,
    "payments": _steps(("created", 20, 1.0), ("reached_provider", 18, 0.9), ("succeeded", 15, 0.75)),
    "failed": 2, "abandoned": 1, "pending": 0, "recovered_by_retry": 2,
    "payment_links": _steps(("created", 4, 1.0), ("paid", 2, 0.5), ("completed", 1, 0.25)),
    "label": "PayMesh records",
}


def test_analytics_revenue() -> None:
    client, server, _ = make_client([json_response(200, ANALYTICS_REVENUE)])
    r = client.admin.analytics.revenue(
        interval="week", currency="INR", from_="2026-12-01T00:00:00Z", to=datetime(2026, 12, 8, tzinfo=timezone.utc)
    )
    req = server.requests[0]
    assert req.method == "GET" and req.url.path == "/v1/admin/analytics/revenue"
    assert dict(req.url.params) == {
        "interval": "week", "currency": "INR", "from": "2026-12-01T00:00:00Z", "to": "2026-12-08T00:00:00.000Z",
    }
    assert "Idempotency-Key" not in req.headers
    assert isinstance(r, paymesh.AnalyticsRevenue)
    assert isinstance(r.current, paymesh.AnalyticsRevenueKPIs) and isinstance(r.previous, paymesh.AnalyticsRevenueKPIs)
    assert isinstance(r.change, paymesh.AnalyticsRevenueChange)
    assert isinstance(r.periods[0], paymesh.AnalyticsRevenuePeriod)
    assert r.current.net_volume == 650000 and r.previous.gross_volume == 0
    assert r.change.gross_volume is None and r.change.customers is None and r.change.success_rate == 0.8
    assert r.periods[0].disputes_lost_amount == 100000
    assert r["from"] == "2026-11-30T18:30:00.000Z" and r.label.startswith("PayMesh records")


def test_analytics_breakdown() -> None:
    no_other = dict(ANALYTICS_BREAKDOWN, dimension="method", rows=[_breakdown_row("upi")])
    del no_other["other"]
    client, server, _ = make_client([json_response(200, ANALYTICS_BREAKDOWN), json_response(200, no_other)])
    b = client.admin.analytics.breakdown(dimension=paymesh.AnalyticsBreakdownDimension.CONNECTION, currency="INR", limit=1)
    req = server.requests[0]
    assert req.method == "GET" and req.url.path == "/v1/admin/analytics/breakdown"
    assert dict(req.url.params) == {"dimension": "connection", "currency": "INR", "limit": "1"}
    assert isinstance(b, paymesh.AnalyticsBreakdown)
    assert isinstance(b.rows[0], paymesh.AnalyticsBreakdownRow) and isinstance(b.other, paymesh.AnalyticsBreakdownRow)
    assert b.rows[0].label == "Razorpay live" and b.rows[0].provider == "razorpay"
    assert b.other.key == "" and b.other.payment_share == 0.4
    m = client.admin.analytics.breakdown(dimension="method")
    assert m.other is None and m.rows[0].label is None and m.rows[0].provider is None


def test_analytics_customers_and_funnel() -> None:
    client, server, _ = make_client([json_response(200, ANALYTICS_CUSTOMERS), json_response(200, ANALYTICS_FUNNEL)])
    c = client.admin.analytics.customers(currency="INR", limit=2, from_="2026-11-10T00:00:00Z")
    r = server.requests
    assert r[0].method == "GET" and r[0].url.path == "/v1/admin/analytics/customers"
    assert dict(r[0].url.params) == {"currency": "INR", "limit": "2", "from": "2026-11-10T00:00:00Z"}
    assert isinstance(c, paymesh.AnalyticsCustomers)
    assert isinstance(c.top_customers[0], paymesh.AnalyticsTopCustomer)
    assert c.payments_per_customer == 1.5 and c.repeat_rate == 0.3333
    assert c.top_customers[0].reference == "USR-1" and c.top_customers[1].reference is None
    f = client.admin.analytics.funnel(from_="2026-11-10T00:00:00Z", to="2026-12-10T00:00:00Z")
    assert r[1].method == "GET" and r[1].url.path == "/v1/admin/analytics/funnel"
    assert dict(r[1].url.params) == {"from": "2026-11-10T00:00:00Z", "to": "2026-12-10T00:00:00Z"}
    assert isinstance(f, paymesh.AnalyticsFunnel)
    assert isinstance(f.payments[2], paymesh.AnalyticsFunnelStep)
    assert f.payments[2].step == "succeeded" and f.payments[2].rate == 0.75
    assert f.recovered_by_retry == 2 and len(f.payment_links) == 3 and f.checkout_closed == 3


PORTAL_SESSION = {
    "id": "cps_1",
    "object": "customer_portal_session",
    "customer_id": "cus_1",
    "url": "https://pay.example/portal/cps_1?token=tok",
    "return_url": "https://shop.example/account",
    "expires_at": "2026-12-10T01:00:00.000Z",
    "revoked_at": None,
    "livemode": False,
    "created_at": "2026-12-10T00:00:00.000Z",
}


def test_customer_portal_sessions_create_and_expire() -> None:
    expired = {k: v for k, v in PORTAL_SESSION.items() if k != "url"}
    expired["revoked_at"] = "2026-12-10T00:05:00.000Z"
    client, server, _ = make_client([json_response(201, PORTAL_SESSION), json_response(200, expired)])
    s = client.customer_portal.sessions.create(
        customer="cus_1", return_url="https://shop.example/account", expires_in=86400
    )
    req = server.requests[0]
    assert req.method == "POST" and req.url.path == "/v1/customer_portal/sessions"
    assert server.body(0) == {
        "customer": "cus_1",
        "return_url": "https://shop.example/account",
        "expires_in": 86400,
    }
    assert UUID4.match(req.headers["Idempotency-Key"])
    assert isinstance(s, paymesh.CustomerPortalSession)
    assert s.url == "https://pay.example/portal/cps_1?token=tok"
    assert s.revoked_at is None and s.livemode is False

    e = client.customer_portal.sessions.expire("cps_1")
    req = server.requests[1]
    assert req.method == "POST" and req.url.path == "/v1/customer_portal/sessions/cps_1/expire"
    assert server.body(1) == {}
    assert isinstance(e, paymesh.CustomerPortalSession)
    assert e.url is None
    assert e.revoked_at == "2026-12-10T00:05:00.000Z"


CUSTOMER_DATA_EXPORT = {
    "id": "exp_1",
    "object": "export",
    "objects": ["customer_data"],
    "format": "json",
    "from": "1970-01-01T00:00:00.000Z",
    "to": "2026-12-10T00:00:00.000Z",
    "status": "queued",
    "pii_included": True,
    "filters": {"customer_id": "cus_1"},
    "livemode": False,
    "created_at": "2026-12-10T00:00:00.000Z",
}


def test_customer_export_data() -> None:
    client, server, _ = make_client([json_response(201, CUSTOMER_DATA_EXPORT)])
    e = client.customers.export_data("cus_1")
    req = server.requests[0]
    assert req.method == "POST" and req.url.path == "/v1/customers/cus_1/data_export"
    assert req.content == b"" or server.body(0) == {}
    assert UUID4.match(req.headers["Idempotency-Key"])
    assert isinstance(e, paymesh.Export)
    assert e.objects == [paymesh.ExportObject.CUSTOMER_DATA]
    assert e.format == paymesh.ExportFormat.JSON
    assert e.status == paymesh.ExportStatus.QUEUED
    assert e.filters is not None and e.filters.customer_id == "cus_1"
    assert e["from"] == "1970-01-01T00:00:00.000Z" and e.pii_included is True
    assert e.completed_at is None


def test_payment_method_events_resolve_the_token() -> None:
    assert paymesh.EventType.PAYMENT_METHOD_ATTACHED == "payment_method.attached"
    assert paymesh.EventType.PAYMENT_METHOD_DETACHED == "payment_method.detached"
    event = paymesh.Event(
        {
            "id": "evt_1",
            "object": "event",
            "type": "payment_method.detached",
            "data": {
                "object": {
                    "id": "pmt_1",
                    "object": "payment_method",
                    "type": "card",
                    "customer_id": "cus_1",
                    "card": {"brand": "visa", "last4": "4242"},
                    "connection_id": "conn_1",
                    "provider_token_kind": "provider_token",
                    "portable": False,
                    "status": "detached",
                    "livemode": True,
                }
            },
            "sequence": 2,
        }
    )
    pm = event.data.object
    assert isinstance(pm, paymesh.PaymentMethodToken)
    assert pm.status == paymesh.PaymentMethodTokenStatus.DETACHED
    assert pm.customer_id == "cus_1" and pm.card is not None and pm.card.last4 == "4242"


def test_api_key_update_sends_null_to_remove_the_limit() -> None:
    key = {"id": "key_1", "object": "api_key", "daily_refund_limit": None, "ip_allowlist": []}
    client, server, _ = make_client([json_response(200, key)] * 2)
    updated = client.admin.api_keys.update("key_1", name="Support", daily_refund_limit=None, ip_allowlist=[])
    client.admin.api_keys.update("key_1", daily_refund_limit=5000)
    assert isinstance(updated, paymesh.ApiKey) and updated.daily_refund_limit is None
    assert [(x.method, x.url.path) for x in server.requests] == [("PATCH", "/v1/admin/api_keys/key_1")] * 2
    assert server.body(0) == {"name": "Support", "daily_refund_limit": None, "ip_allowlist": []}
    assert server.body(1) == {"daily_refund_limit": 5000}


def test_customer_portal_list_and_details() -> None:
    page = {"object": "list", "data": [{"id": "cps_2", "object": "customer_portal_session", "customer_id": "cus_1",
            "status": "open", "allow_details_update": True}], "has_more": False, "next_cursor": None}
    client, server, _ = make_client([json_response(201, {"id": "cps_2", "object": "customer_portal_session"}), json_response(200, page)])
    client.customer_portal.sessions.create(customer="cus_1", allow_details_update=True)
    listed = client.customer_portal.sessions.list(customer="cus_1", status="open")
    assert [(s.id, s.status, s.allow_details_update) for s in listed.data] == [("cps_2", "open", True)]
    assert server.body(0) == {"customer": "cus_1", "allow_details_update": True}
    assert server.requests[1].method == "GET" and server.requests[1].url.path == "/v1/customer_portal/sessions"
    assert dict(server.requests[1].url.params) == {"customer": "cus_1", "status": "open"}


def test_customer_updated_event_fields() -> None:
    import time

    raw = json.dumps({"id": "evt_1", "object": "event", "type": "customer.updated", "data": {
        "object": {"id": "cus_1", "object": "customer", "email": "a***@example.com"},
        "changed_fields": ["email"], "via": "customer_portal"}})
    h = paymesh.Webhook.generate_test_headers(raw, "whsec_x", int(time.time()))
    ev = paymesh.Webhook.construct_event(raw, h["PayMesh-Signature"], h["PayMesh-Timestamp"], "whsec_x")
    assert ev.type == paymesh.EventType.CUSTOMER_UPDATED == "customer.updated"
    assert isinstance(ev.data.object, paymesh.Customer)
    assert ev.data.changed_fields == ["email"] and ev.data.via == "customer_portal"
