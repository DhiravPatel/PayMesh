from __future__ import annotations

import json
import time
from datetime import datetime, timezone
from typing import Any, Dict

import pytest

import paymesh

from .conftest import json_response, make_async_client, make_client


def recipient_body(id_: str = "trcp_1", **extra: Any) -> Dict[str, Any]:
    body: Dict[str, Any] = {
        "id": id_,
        "object": "transfer_recipient",
        "connection_id": "conn_1",
        "provider_account_id": "acc_GRWKk7qQsLnDjX",
        "name": "Seller A",
        "status": "active",
        "metadata": {},
        "livemode": False,
        "created_at": "2026-12-14T00:00:00.000Z",
        "updated_at": "2026-12-14T00:00:00.000Z",
    }
    body.update(extra)
    return body


def transfer_body(id_: str = "xfr_1", **extra: Any) -> Dict[str, Any]:
    body: Dict[str, Any] = {
        "id": id_,
        "object": "transfer",
        "payment_id": "pay_1",
        "recipient_id": "trcp_1",
        "amount": 60000,
        "currency": "INR",
        "status": "pending",
        "amount_reversed": 0,
        "on_hold": False,
        "hold_until": None,
        "metadata": {},
        "livemode": False,
        "created_at": "2026-12-14T00:00:00.000Z",
    }
    body.update(extra)
    return body


def reversal_body(id_: str = "xfrv_1", **extra: Any) -> Dict[str, Any]:
    body: Dict[str, Any] = {
        "id": id_,
        "object": "transfer_reversal",
        "transfer_id": "xfr_1",
        "amount": 20000,
        "status": "succeeded",
        "livemode": False,
        "created_at": "2026-12-15T00:00:00.000Z",
    }
    body.update(extra)
    return body


FULL_RECIPIENT: Dict[str, Any] = recipient_body(
    reference="seller-a", status="disabled", metadata={"region": "west"}, livemode=True
)

FULL_TRANSFER: Dict[str, Any] = transfer_body(
    status="partially_reversed", amount_reversed=20000, on_hold=True, hold_until="2027-01-31T00:00:00.000Z",
    settlement_status="on_hold", failure_code="insufficient_balance", failure_message="Balance too low",
    description="Order 1042", metadata={"order": "1042"}, livemode=True, processed_at="2026-12-14T00:01:00.000Z",
)


def list_body(*data: Dict[str, Any], more: bool = False) -> Dict[str, Any]:
    return {"object": "list", "data": list(data), "has_more": more, "next_cursor": data[-1]["id"] if data else None}


def test_transfer_recipients() -> None:
    client, server, _ = make_client(
        [json_response(201, FULL_RECIPIENT), json_response(201, recipient_body()), json_response(200, FULL_RECIPIENT),
         json_response(200, list_body(recipient_body("trcp_2"), more=True)), json_response(200, list_body(recipient_body())),
         json_response(200, FULL_RECIPIENT), json_response(200, recipient_body())]
    )
    rec = client.transfer_recipients.create(
        provider_account_id="acc_GRWKk7qQsLnDjX", name="Seller A", connection_id="conn_1", reference="seller-a",
        metadata={"region": "west"},
    )
    assert isinstance(rec, paymesh.TransferRecipient)
    assert rec.status == paymesh.TransferRecipientStatus.DISABLED
    assert (rec.id, rec.object, rec.connection_id) == ("trcp_1", "transfer_recipient", "conn_1")
    assert (rec.provider_account_id, rec.name, rec.reference) == ("acc_GRWKk7qQsLnDjX", "Seller A", "seller-a")
    assert rec.metadata == {"region": "west"} and rec.livemode is True and rec.created_at and rec.updated_at
    assert rec.to_dict() == FULL_RECIPIENT
    plain = client.transfer_recipients.create(provider_account_id="acc_X", name="B", idempotency_key="rcp-1")
    assert plain.reference is None and plain.status == paymesh.TransferRecipientStatus.ACTIVE
    assert client.transfer_recipients.retrieve("trcp_1").reference == "seller-a"
    listed = list(
        client.transfer_recipients.list(status="active", reference="seller-a", limit=1).auto_paging_iter()
    )
    assert [x.id for x in listed] == ["trcp_2", "trcp_1"]
    assert all(isinstance(x, paymesh.TransferRecipient) for x in listed)
    client.transfer_recipients.update("trcp_1", status="disabled", name="Seller A2", metadata={"region": "east"})
    client.transfer_recipients.update("trcp_1", status="active", idempotency_key="enable-1")
    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/transfer_recipients"),
        ("POST", "/v1/transfer_recipients"),
        ("GET", "/v1/transfer_recipients/trcp_1"),
        ("GET", "/v1/transfer_recipients"),
        ("GET", "/v1/transfer_recipients"),
        ("PATCH", "/v1/transfer_recipients/trcp_1"),
        ("PATCH", "/v1/transfer_recipients/trcp_1"),
    ]
    assert server.body(0) == {
        "provider_account_id": "acc_GRWKk7qQsLnDjX", "name": "Seller A", "connection_id": "conn_1",
        "reference": "seller-a", "metadata": {"region": "west"},
    }
    assert server.body(1) == {"provider_account_id": "acc_X", "name": "B"}
    assert dict(r[3].url.params) == {"status": "active", "reference": "seller-a", "limit": "1"}
    assert dict(r[4].url.params) == {"status": "active", "reference": "seller-a", "limit": "1", "starting_after": "trcp_2"}
    assert server.body(5) == {"status": "disabled", "name": "Seller A2", "metadata": {"region": "east"}}
    assert server.body(6) == {"status": "active"}
    assert ["Idempotency-Key" in x.headers for x in r] == [True, True, False, False, False, True, True]
    assert r[1].headers["Idempotency-Key"] == "rcp-1" and r[6].headers["Idempotency-Key"] == "enable-1"
    assert r[0].headers["Idempotency-Key"] != r[5].headers["Idempotency-Key"]


def test_transfers() -> None:
    made = list_body(transfer_body(), transfer_body("xfr_2", recipient_id="trcp_2", amount=30000, on_hold=True,
                                                    status="creating"))
    client, server, _ = make_client(
        [json_response(201, made), json_response(201, list_body(transfer_body())), json_response(200, FULL_TRANSFER),
         json_response(200, list_body(transfer_body("xfr_3"), more=True)), json_response(200, list_body(transfer_body())),
         json_response(201, reversal_body()), json_response(201, reversal_body("xfrv_2", status="creating")),
         json_response(200, list_body(reversal_body(), reversal_body("xfrv_2", status="failed",
                                                                      failure_message="Balance too low"))),
         json_response(200, FULL_TRANSFER), json_response(200, transfer_body(on_hold=True)),
         json_response(200, transfer_body(settlement_status="pending"))]
    )
    page = client.transfers.create(
        "pay_1",
        transfers=[
            {"recipient_id": "trcp_1", "amount": 60000, "description": "Order 1042", "metadata": {"order": "1042"}},
            {"recipient_id": "trcp_2", "amount": 30000, "on_hold": True,
             "hold_until": datetime(2027, 1, 31, tzinfo=timezone.utc)},
        ],
    )
    assert isinstance(page, paymesh.Page) and page.has_more is False and not page.has_next_page()
    assert [t.id for t in page] == ["xfr_1", "xfr_2"]
    assert all(isinstance(t, paymesh.Transfer) for t in page.data)
    assert page.data[1].status == paymesh.TransferStatus.CREATING and page.data[1].on_hold is True
    assert page.data[0].hold_until is None and page.data[0].settlement_status is None
    assert page.data[0].processed_at is None and page.data[0].failure_code is None
    client.transfers.create("pay_1", transfers=[{"recipient_id": "trcp_1", "amount": 100}], idempotency_key="split-1")

    t = client.transfers.retrieve("xfr_1")
    assert isinstance(t, paymesh.Transfer)
    assert t.status == paymesh.TransferStatus.PARTIALLY_REVERSED and t.amount_reversed == 20000
    assert (t.payment_id, t.recipient_id, t.amount, t.currency) == ("pay_1", "trcp_1", 60000, "INR")
    assert t.on_hold is True and t.hold_until == "2027-01-31T00:00:00.000Z" and t.settlement_status == "on_hold"
    assert (t.failure_code, t.failure_message) == ("insufficient_balance", "Balance too low")
    assert t.description == "Order 1042" and t.metadata == {"order": "1042"} and t.livemode is True
    assert t.processed_at == "2026-12-14T00:01:00.000Z" and t.created_at and t.object == "transfer"
    assert t.to_dict() == FULL_TRANSFER

    listed = list(
        client.transfers.list(payment_id="pay_1", recipient_id="trcp_1", status="processed", limit=1).auto_paging_iter()
    )
    assert [x.id for x in listed] == ["xfr_3", "xfr_1"]

    rev = client.transfers.reverse("xfr_1", amount=20000)
    assert isinstance(rev, paymesh.TransferReversal)
    assert (rev.id, rev.object, rev.transfer_id, rev.amount) == ("xfrv_1", "transfer_reversal", "xfr_1", 20000)
    assert rev.status == paymesh.TransferReversalStatus.SUCCEEDED and rev.failure_message is None
    assert rev.livemode is False and rev.created_at == "2026-12-15T00:00:00.000Z"
    assert client.transfers.reverse("xfr_1", idempotency_key="rev-1").status == paymesh.TransferReversalStatus.CREATING
    reversals = client.transfers.list_reversals("xfr_1")
    assert [x.id for x in reversals] == ["xfrv_1", "xfrv_2"]
    assert isinstance(reversals.data[1], paymesh.TransferReversal)
    assert reversals.data[1].status == paymesh.TransferReversalStatus.FAILED
    assert reversals.data[1].failure_message == "Balance too low"

    assert client.transfers.hold("xfr_1", hold_until="2027-01-31T00:00:00.000Z").on_hold is True
    client.transfers.hold("xfr_1", idempotency_key="hold-1")
    assert client.transfers.release("xfr_1", idempotency_key="release-1").settlement_status == "pending"

    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/payments/pay_1/transfers"),
        ("POST", "/v1/payments/pay_1/transfers"),
        ("GET", "/v1/transfers/xfr_1"),
        ("GET", "/v1/transfers"),
        ("GET", "/v1/transfers"),
        ("POST", "/v1/transfers/xfr_1/reversals"),
        ("POST", "/v1/transfers/xfr_1/reversals"),
        ("GET", "/v1/transfers/xfr_1/reversals"),
        ("POST", "/v1/transfers/xfr_1/hold"),
        ("POST", "/v1/transfers/xfr_1/hold"),
        ("POST", "/v1/transfers/xfr_1/release"),
    ]
    assert server.body(0) == {
        "transfers": [
            {"recipient_id": "trcp_1", "amount": 60000, "description": "Order 1042", "metadata": {"order": "1042"}},
            {"recipient_id": "trcp_2", "amount": 30000, "on_hold": True, "hold_until": "2027-01-31T00:00:00.000Z"},
        ]
    }
    assert server.body(1) == {"transfers": [{"recipient_id": "trcp_1", "amount": 100}]}
    assert dict(r[0].url.params) == {}
    assert dict(r[3].url.params) == {"payment_id": "pay_1", "recipient_id": "trcp_1", "status": "processed", "limit": "1"}
    assert dict(r[4].url.params) == {
        "payment_id": "pay_1", "recipient_id": "trcp_1", "status": "processed", "limit": "1", "starting_after": "xfr_3",
    }
    assert server.body(5) == {"amount": 20000} and server.body(6) == {}
    assert dict(r[7].url.params) == {}
    assert server.body(8) == {"hold_until": "2027-01-31T00:00:00.000Z"} and server.body(9) == {}
    assert server.body(10) == {}
    assert ["Idempotency-Key" in x.headers for x in r] == [
        True, True, False, False, False, True, True, False, True, True, True,
    ]
    keys = {i: r[i].headers["Idempotency-Key"] for i in (1, 6, 9, 10)}
    assert keys == {1: "split-1", 6: "rev-1", 9: "hold-1", 10: "release-1"}


def test_created_transfers_list_is_complete() -> None:
    client, server, _ = make_client([json_response(201, list_body(transfer_body(), more=True))])
    page = client.transfers.create("pay_1", transfers=[{"recipient_id": "trcp_1", "amount": 100}])
    with pytest.raises(RuntimeError):
        page.next_page()
    assert len(server.requests) == 1


async def test_async_transfers() -> None:
    client, server, _ = make_async_client(
        [json_response(201, recipient_body()), json_response(200, list_body(recipient_body("trcp_2"), more=True)),
         json_response(200, list_body(recipient_body())), json_response(200, recipient_body(status="disabled")),
         json_response(201, list_body(transfer_body())), json_response(200, list_body(transfer_body("xfr_2"), more=True)),
         json_response(200, list_body(transfer_body())), json_response(200, transfer_body()),
         json_response(201, reversal_body()), json_response(200, list_body(reversal_body())),
         json_response(200, transfer_body(on_hold=True)), json_response(200, transfer_body())]
    )
    async with client:
        rec = await client.transfer_recipients.create(provider_account_id="acc_1", name="Seller A")
        page = await client.transfer_recipients.list(status="active")
        assert [x.id async for x in page.auto_paging_iter()] == ["trcp_2", "trcp_1"]
        disabled = await client.transfer_recipients.update("trcp_1", status="disabled")
        made = await client.transfers.create("pay_1", transfers=[{"recipient_id": "trcp_1", "amount": 60000}])
        tpage = await client.transfers.list(payment_id="pay_1")
        assert [x.id async for x in tpage.auto_paging_iter()] == ["xfr_2", "xfr_1"]
        await client.transfers.retrieve("xfr_1")
        rev = await client.transfers.reverse("xfr_1", amount=20000)
        revs = await client.transfers.list_reversals("xfr_1")
        held = await client.transfers.hold("xfr_1")
        await client.transfers.release("xfr_1")
    assert isinstance(rec, paymesh.TransferRecipient) and disabled.status == "disabled"
    assert isinstance(made, paymesh.AsyncPage) and isinstance(made.data[0], paymesh.Transfer)
    assert isinstance(rev, paymesh.TransferReversal) and isinstance(revs.data[0], paymesh.TransferReversal)
    assert held.on_hold is True
    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/transfer_recipients"),
        ("GET", "/v1/transfer_recipients"),
        ("GET", "/v1/transfer_recipients"),
        ("PATCH", "/v1/transfer_recipients/trcp_1"),
        ("POST", "/v1/payments/pay_1/transfers"),
        ("GET", "/v1/transfers"),
        ("GET", "/v1/transfers"),
        ("GET", "/v1/transfers/xfr_1"),
        ("POST", "/v1/transfers/xfr_1/reversals"),
        ("GET", "/v1/transfers/xfr_1/reversals"),
        ("POST", "/v1/transfers/xfr_1/hold"),
        ("POST", "/v1/transfers/xfr_1/release"),
    ]
    assert server.body(0) == {"provider_account_id": "acc_1", "name": "Seller A"}
    assert dict(r[2].url.params) == {"status": "active", "starting_after": "trcp_2"}
    assert server.body(3) == {"status": "disabled"}
    assert server.body(4) == {"transfers": [{"recipient_id": "trcp_1", "amount": 60000}]}
    assert dict(r[6].url.params) == {"payment_id": "pay_1", "starting_after": "xfr_2"}
    assert server.body(8) == {"amount": 20000}
    assert ["Idempotency-Key" in x.headers for x in r] == [
        True, False, False, True, True, False, False, False, True, False, True, True,
    ]


def test_transfer_events() -> None:
    assert paymesh.EventType.TRANSFER_PROCESSED == "transfer.processed"
    assert paymesh.EventType.TRANSFER_FAILED == "transfer.failed"
    assert paymesh.EventType.TRANSFER_REVERSED == "transfer.reversed"

    def deliver(type_: str, obj: Dict[str, Any]) -> Any:
        raw = json.dumps({"id": "evt_1", "object": "event", "type": type_, "data": {"object": obj}})
        h = paymesh.Webhook.generate_test_headers(raw, "whsec_x", int(time.time()))
        return paymesh.Webhook.construct_event(raw, h["PayMesh-Signature"], h["PayMesh-Timestamp"], "whsec_x")

    processed = deliver("transfer.processed", transfer_body(status="processed"))
    assert processed.type == paymesh.EventType.TRANSFER_PROCESSED
    assert isinstance(processed.data.object, paymesh.Transfer) and processed.data.object.status == "processed"
    failed = deliver("transfer.failed", transfer_body(status="failed", failure_code="provider_unconfirmed"))
    assert isinstance(failed.data.object, paymesh.Transfer)
    assert failed.data.object.failure_code == "provider_unconfirmed"
    reversed_ = deliver("transfer.reversed", FULL_TRANSFER)
    assert isinstance(reversed_.data.object, paymesh.Transfer) and reversed_.data.object.amount_reversed == 20000


def plan_body(**extra: Any) -> Dict[str, Any]:
    body: Dict[str, Any] = {
        "object": "transfer_plan",
        "payment_id": "pay_1",
        "status": "done",
        "transfers": [
            {"recipient_id": "trcp_1", "percent": 87.5, "description": "Seller share"},
            {"recipient_id": "trcp_2", "amount": 2000, "on_hold": True, "hold_days": 7},
        ],
        "transfer_ids": ["xfr_1", "xfr_2"],
        "livemode": False,
        "created_at": "2026-12-14T00:00:00.000Z",
        "updated_at": "2026-12-14T00:01:00.000Z",
    }
    body.update(extra)
    return body


PLAN = [
    {"recipient_id": "trcp_1", "percent": 87.5, "description": "Seller share"},
    {"recipient_id": "trcp_2", "amount": 2000, "on_hold": True, "hold_days": 7},
]


def test_split_plans_on_payments_sessions_and_links() -> None:
    session = {"id": "cs_1", "object": "checkout_session", "status": "open", "amount": 100000, "currency": "INR",
               "order_id": "o", "url": "https://pay/cs_1", "transfers": [{"recipient_id": "trcp_1", "percent": 12.25}]}
    link = {"id": "plink_1", "object": "payment_link", "url": "https://pay/l/1", "amount": 50000, "currency": "INR",
            "transfers": PLAN}
    client, server, _ = make_client(
        [json_response(201, {"id": "pay_1", "object": "payment", "status": "requires_action"}),
         json_response(201, session), json_response(201, link)]
    )
    client.payments.create(amount=100000, currency="INR", order_id="o", transfers=PLAN)
    s = client.checkout.sessions.create(
        amount=100000, currency="INR", order_id="o", return_url="https://m/r",
        transfers=[{"recipient_id": "trcp_1", "percent": 12.25}, {"recipient_id": "trcp_2", "amount": 60000,
                                                                 "on_hold": True, "hold_days": 0}],
    )
    pl = client.payment_links.create(amount=50000, currency="INR", description="Handmade lamp", transfers=PLAN)

    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/payments"), ("POST", "/v1/checkout/sessions"), ("POST", "/v1/payment_links"),
    ]
    assert server.body(0) == {"amount": 100000, "currency": "INR", "order_id": "o", "transfers": PLAN}
    assert server.body(1)["transfers"] == [
        {"recipient_id": "trcp_1", "percent": 12.25},
        {"recipient_id": "trcp_2", "amount": 60000, "on_hold": True, "hold_days": 0},
    ]
    assert server.body(2) == {"amount": 50000, "currency": "INR", "description": "Handmade lamp", "transfers": PLAN}
    # percentages are JSON numbers, never strings
    assert b'"percent":87.5,' in r[0].content and b'"percent":12.25}' in r[1].content
    assert isinstance(server.body(0)["transfers"][0]["percent"], float)

    assert isinstance(s, paymesh.CheckoutSession) and isinstance(s.transfers[0], paymesh.TransferPlanItem)
    assert s.transfers[0].percent == 12.25 and s.transfers[0].amount is None
    assert isinstance(pl, paymesh.PaymentLink) and isinstance(pl.transfers[1], paymesh.TransferPlanItem)
    assert (pl.transfers[1].amount, pl.transfers[1].on_hold, pl.transfers[1].hold_days) == (2000, True, 7)
    assert pl.to_dict()["transfers"] == PLAN


def test_retrieve_plan() -> None:
    client, server, _ = make_client(
        [json_response(200, plan_body()),
         json_response(200, plan_body(status="failed", transfer_ids=[],
                                      failure_message="The recipient trcp_2 is disabled"))]
    )
    plan = client.transfers.retrieve_plan("pay_1")
    assert isinstance(plan, paymesh.TransferPlan)
    assert (plan.object, plan.payment_id, plan.status) == ("transfer_plan", "pay_1", paymesh.TransferPlanStatus.DONE)
    assert plan.transfer_ids == ["xfr_1", "xfr_2"] and plan.failure_message is None and plan.livemode is False
    assert (plan.created_at, plan.updated_at) == ("2026-12-14T00:00:00.000Z", "2026-12-14T00:01:00.000Z")
    assert all(isinstance(t, paymesh.TransferPlanItem) for t in plan.transfers)
    first, second = plan.transfers
    assert (first.recipient_id, first.amount, first.percent, first.on_hold, first.hold_days, first.description) == (
        "trcp_1", None, 87.5, None, None, "Seller share")
    assert (second.recipient_id, second.amount, second.percent, second.on_hold, second.hold_days) == (
        "trcp_2", 2000, None, True, 7)
    assert plan.to_dict() == plan_body()

    failed = client.transfers.retrieve_plan("pay_1")
    assert failed.status == paymesh.TransferPlanStatus.FAILED and failed.transfer_ids == []
    assert failed.failure_message == "The recipient trcp_2 is disabled"
    assert [(x.method, x.url.path) for x in server.requests] == [
        ("GET", "/v1/payments/pay_1/transfer_plan"), ("GET", "/v1/payments/pay_1/transfer_plan"),
    ]
    assert server.requests[0].content == b""


def test_split_plans_of_subscriptions_pages_and_mandate_debits() -> None:
    split = [{"recipient_id": "trcp_1", "percent": 87.5}]
    sub = {"id": "sub_1", "object": "subscription"}
    page = {"id": "ppage_1", "object": "payment_page"}
    client, server, _ = make_client(
        [json_response(201, {**sub, "transfers": split}), json_response(200, sub),
         json_response(201, {"id": "pay_1", "object": "payment"}),
         json_response(201, {**page, "transfers": split}), json_response(200, page)]
    )
    s = client.subscriptions.create(customer_id="cus_1", plan_id="plan_1", mandate_id="mdt_1", transfers=split)
    assert isinstance(s.transfers[0], paymesh.TransferPlanItem) and s.transfers[0].percent == 87.5
    assert client.subscriptions.update("sub_1", transfers=None).transfers is None
    client.mandates.create_execution(
        "mdt_1", amount=50000, order_id="o", transfers=[{"recipient_id": "trcp_1", "amount": 2000}]
    )
    p = client.payment_pages.create(
        title="T", currency="INR", items=[{"name": "A", "amount": 100}], transfers=split
    )
    assert isinstance(p.transfers[0], paymesh.TransferPlanItem) and p.transfers[0].percent == 87.5
    assert client.payment_pages.update("ppage_1", transfers=None).transfers is None
    assert [(x.method, x.url.path, server.body(i)["transfers"]) for i, x in enumerate(server.requests)] == [
        ("POST", "/v1/subscriptions", split),
        ("PATCH", "/v1/subscriptions/sub_1", None),
        ("POST", "/v1/mandates/mdt_1/executions", [{"recipient_id": "trcp_1", "amount": 2000}]),
        ("POST", "/v1/payment_pages", split),
        ("PATCH", "/v1/payment_pages/ppage_1", None),
    ]


async def test_async_split_plans() -> None:
    client, server, _ = make_async_client(
        [json_response(201, {"id": "pay_1", "object": "payment"}), json_response(200, plan_body(status="pending",
                                                                                                transfer_ids=[]))]
    )
    async with client:
        await client.payments.create(amount=100000, currency="INR", order_id="o", transfers=PLAN)
        plan = await client.transfers.retrieve_plan("pay_1")
    assert isinstance(plan, paymesh.TransferPlan) and plan.status == paymesh.TransferPlanStatus.PENDING
    assert isinstance(plan.transfers[0], paymesh.TransferPlanItem) and plan.transfers[0].percent == 87.5
    assert server.body(0)["transfers"] == PLAN
    assert [(x.method, x.url.path) for x in server.requests] == [
        ("POST", "/v1/payments"), ("GET", "/v1/payments/pay_1/transfer_plan"),
    ]


def test_transfer_plan_failed_event() -> None:
    assert paymesh.EventType.TRANSFER_PLAN_FAILED == "transfer_plan.failed"
    obj = plan_body(status="failed", transfer_ids=[], failure_message="The recipient trcp_2 is disabled")
    raw = json.dumps({"id": "evt_1", "object": "event", "type": "transfer_plan.failed", "data": {"object": obj}})
    h = paymesh.Webhook.generate_test_headers(raw, "whsec_x", int(time.time()))
    ev = paymesh.Webhook.construct_event(raw, h["PayMesh-Signature"], h["PayMesh-Timestamp"], "whsec_x")
    assert ev.type == paymesh.EventType.TRANSFER_PLAN_FAILED
    plan = ev.data.object
    assert isinstance(plan, paymesh.TransferPlan) and plan.status == paymesh.TransferPlanStatus.FAILED
    assert plan.failure_message == "The recipient trcp_2 is disabled" and plan.payment_id == "pay_1"
    assert isinstance(plan.transfers[1], paymesh.TransferPlanItem) and plan.transfers[1].hold_days == 7


def refund_reversal_body(**extra: Any) -> Dict[str, Any]:
    body: Dict[str, Any] = {
        "object": "refund_transfer_reversal",
        "refund_id": "rfd_1",
        "payment_id": "pay_1",
        "status": "done",
        "reversal_ids": ["xfrv_1", "xfrv_2"],
        "livemode": False,
        "created_at": "2026-12-14T00:00:00.000Z",
        "updated_at": "2026-12-14T00:01:00.000Z",
    }
    body.update(extra)
    return body


def test_refund_reverse_transfers_and_transfer_reversal() -> None:
    refund = {"id": "rfd_1", "object": "refund", "payment_id": "pay_1", "amount": 25000, "currency": "INR",
              "status": "pending"}
    reversals = {"object": "list", "has_more": False, "next_cursor": None, "data": [
        {"id": "xfrv_1", "object": "transfer_reversal", "transfer_id": "xfr_1", "amount": 15000,
         "status": "succeeded", "refund_id": "rfd_1", "livemode": False, "created_at": "2026-12-14T00:01:00.000Z"},
    ]}
    client, server, _ = make_client(
        [json_response(201, refund), json_response(200, refund_reversal_body()),
         json_response(200, refund_reversal_body(status="failed", reversal_ids=["xfrv_1"],
                                                 failure_message="Insufficient balance at the recipient")),
         json_response(200, reversals)]
    )
    r = client.refunds.create(payment_id="pay_1", amount=25000, reverse_transfers=True)
    assert isinstance(r, paymesh.Refund)
    assert server.body(0) == {"payment_id": "pay_1", "amount": 25000, "reverse_transfers": True}

    rev = client.refunds.transfer_reversal("rfd_1")
    assert isinstance(rev, paymesh.RefundTransferReversal)
    assert (rev.object, rev.refund_id, rev.payment_id, rev.status) == (
        "refund_transfer_reversal", "rfd_1", "pay_1", paymesh.RefundTransferReversalStatus.DONE)
    assert rev.reversal_ids == ["xfrv_1", "xfrv_2"] and rev.failure_message is None and rev.livemode is False
    assert (rev.created_at, rev.updated_at) == ("2026-12-14T00:00:00.000Z", "2026-12-14T00:01:00.000Z")
    assert rev.to_dict() == refund_reversal_body()

    failed = client.refunds.transfer_reversal("rfd_1")
    assert failed.status == paymesh.RefundTransferReversalStatus.FAILED and failed.reversal_ids == ["xfrv_1"]
    assert failed.failure_message == "Insufficient balance at the recipient"

    page = client.transfers.list_reversals("xfr_1")
    assert isinstance(page.data[0], paymesh.TransferReversal) and page.data[0].refund_id == "rfd_1"
    assert [(x.method, x.url.path) for x in server.requests] == [
        ("POST", "/v1/refunds"), ("GET", "/v1/refunds/rfd_1/transfer_reversal"),
        ("GET", "/v1/refunds/rfd_1/transfer_reversal"), ("GET", "/v1/transfers/xfr_1/reversals"),
    ]
    assert server.requests[1].content == b"" and "idempotency-key" not in server.requests[1].headers


async def test_async_refund_transfer_reversal() -> None:
    client, server, _ = make_async_client([json_response(200, refund_reversal_body(status="reversing",
                                                                                    reversal_ids=[]))])
    async with client:
        rev = await client.refunds.transfer_reversal("rfd_1")
    assert isinstance(rev, paymesh.RefundTransferReversal)
    assert rev.status == paymesh.RefundTransferReversalStatus.REVERSING and rev.reversal_ids == []
    assert [(x.method, x.url.path) for x in server.requests] == [("GET", "/v1/refunds/rfd_1/transfer_reversal")]


def test_refund_transfer_reversal_failed_event() -> None:
    assert paymesh.EventType.REFUND_TRANSFER_REVERSAL_FAILED == "refund_transfer_reversal.failed"
    obj = refund_reversal_body(status="failed", reversal_ids=["xfrv_1"],
                               failure_message="Insufficient balance at the recipient")
    raw = json.dumps({"id": "evt_1", "object": "event", "type": "refund_transfer_reversal.failed",
                      "data": {"object": obj}})
    h = paymesh.Webhook.generate_test_headers(raw, "whsec_x", int(time.time()))
    ev = paymesh.Webhook.construct_event(raw, h["PayMesh-Signature"], h["PayMesh-Timestamp"], "whsec_x")
    assert ev.type == paymesh.EventType.REFUND_TRANSFER_REVERSAL_FAILED
    rev = ev.data.object
    assert isinstance(rev, paymesh.RefundTransferReversal)
    assert rev.status == paymesh.RefundTransferReversalStatus.FAILED and rev.refund_id == "rfd_1"
    assert rev.failure_message == "Insufficient balance at the recipient" and rev.reversal_ids == ["xfrv_1"]


ENTRY = {'id': 'xfe_1', 'object': 'transfer_entry', 'type': 'reversal', 'recipient_id': 'trcp_1', 'transfer_id': 'xfr_1', 'payment_id': 'pay_1', 'order_id': 'ORDER-1', 'reversal_id': 'xfrv_1', 'refund_id': 'rfd_1', 'amount': -15000, 'currency': 'INR', 'description': 'Lamp', 'livemode': False, 'created_at': '2026-12-14T00:01:00.000Z'}  # noqa: E501
TOTAL = {'id': 'trcp_1:INR', 'object': 'transfer_total', 'recipient_id': 'trcp_1', 'recipient_name': 'Seller A', 'recipient_reference': 'seller-a', 'currency': 'INR', 'transferred': 60000, 'transfer_count': 2, 'reversed': 15000, 'reversal_count': 1, 'net': 45000, 'livemode': False}  # noqa: E501


def _page(item: dict, cursor: str) -> dict:
    return {"object": "list", "data": [item], "has_more": True, "next_cursor": cursor}


def test_transfer_statements() -> None:
    last = json_response(200, {"object": "list", "data": [], "has_more": False, "next_cursor": None})
    client, server, _ = make_client([json_response(200, _page(ENTRY, "xfe_1")), last,
                                     json_response(200, _page(TOTAL, "trcp_1:INR")), last])
    entries = list(client.transfers.list_entries(from_="2026-12-01T00:00:00Z", recipient_id="trcp_1").auto_paging_iter())
    assert len(entries) == 1 and isinstance(entries[0], paymesh.TransferEntry) and entries[0].to_dict() == ENTRY
    totals = list(client.transfers.list_totals(from_="2026-12-01T00:00:00Z", to="2027-01-01T00:00:00Z",
                                               group_by="recipient").auto_paging_iter())
    assert len(totals) == 1 and isinstance(totals[0], paymesh.TransferTotal) and totals[0].net == 45000
    assert [(x.url.path, x.url.params.get("from"), x.url.params.get("starting_after")) for x in server.requests] == [
        ("/v1/transfer_entries", "2026-12-01T00:00:00Z", None), ("/v1/transfer_entries", "2026-12-01T00:00:00Z", "xfe_1"),
        ("/v1/transfer_totals", "2026-12-01T00:00:00Z", None), ("/v1/transfer_totals", "2026-12-01T00:00:00Z", "trcp_1:INR"),
    ]


async def test_async_transfer_statements() -> None:
    client, server, _ = make_async_client([json_response(200, _page(ENTRY, "xfe_1")), json_response(200, _page(TOTAL, "x"))])
    async with client:
        assert (await client.transfers.list_entries()).data[0].amount == -15000
        assert (await client.transfers.list_totals(from_="a", to="b")).data[0].reversal_count == 1


def test_split_plans_of_links_items_and_batch_refunds() -> None:
    split = [{"recipient_id": "trcp_1", "percent": 87.5}]
    item = {"id": "ppi_1", "name": "Pot", "amount": 100, "transfers": split}
    client, server, _ = make_client(
        [json_response(200, {"id": "plink_1", "object": "payment_link"}),
         json_response(200, {"id": "ppage_1", "object": "payment_page", "items": [item, {"id": "ppi_2"}]}),
         json_response(201, {"id": "batch_1", "object": "batch"})]
    )
    assert client.payment_links.update("plink_1", transfers=None).transfers is None
    page = client.payment_pages.update("ppage_1", items=[item, {"id": "ppi_2", "name": "Lid", "amount": 5, "transfers": None}])
    first, second = page["items"]
    assert isinstance(first.transfers[0], paymesh.TransferPlanItem) and first.transfers[0].percent == 87.5
    assert second.transfers is None
    client.batches.create(type="refunds", rows=[{"payment_id": "pay_1", "reverse_transfers": True}])
    assert [server.body(i) for i in range(3)] == [
        {"transfers": None},
        {"items": [item, {"id": "ppi_2", "name": "Lid", "amount": 5, "transfers": None}]},
        {"type": "refunds", "rows": [{"payment_id": "pay_1", "reverse_transfers": True}]},
    ]
