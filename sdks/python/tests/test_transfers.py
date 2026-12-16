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
