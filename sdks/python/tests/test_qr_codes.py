from __future__ import annotations

import json
import time
from typing import Any, Dict

import paymesh

from .conftest import PAYMENT, json_response, make_async_client, make_client


def code_body(id_: str = "qrc_1", **extra: Any) -> Dict[str, Any]:
    body: Dict[str, Any] = {
        "id": id_,
        "object": "qr_code",
        "status": "active",
        "usage": "multiple_use",
        "amount": None,
        "currency": "INR",
        "name": "Counter 1",
        "reference": "COUNTER-1",
        "connection_id": "conn_1",
        "provider": "sandbox",
        "upi_uri": "upi://pay?pa=x",
        "expires_at": None,
        "payments_count": 2,
        "amount_received": 50000,
        "metadata": {},
        "livemode": False,
        "created_at": "2026-12-14T00:00:00.000Z",
        "updated_at": "2026-12-14T00:00:00.000Z",
    }
    body.update(extra)
    return body


CLOSED: Dict[str, Any] = code_body(
    status="closed", usage="single_use", amount=25000, description="Invoice 7", customer_id="cus_1",
    image_url="https://rzp.example/qr.png", svg="<svg/>", expires_at="2026-12-15T00:00:00.000Z",
    close_reason="paid", closed_at="2026-12-14T00:05:00.000Z", payments_count=1, amount_received=25000,
    metadata={"till": "1"},
)


def list_body(*data: Dict[str, Any], more: bool = False) -> Dict[str, Any]:
    return {"object": "list", "data": list(data), "has_more": more, "next_cursor": data[-1]["id"] if data else None}


def test_qr_codes() -> None:
    client, server, _ = make_client(
        [json_response(201, CLOSED), json_response(201, code_body()), json_response(200, CLOSED),
         json_response(200, list_body(code_body("qrc_2"), more=True)), json_response(200, list_body(code_body())),
         json_response(200, CLOSED), json_response(200, code_body()), json_response(200, code_body())]
    )
    code = client.qr_codes.create(
        usage=paymesh.QRCodeUsage.SINGLE_USE, amount=25000, currency="INR", name="Counter 1",
        description="Invoice 7", reference="COUNTER-1", customer_id="cus_1", connection_id="conn_1",
        expires_at="2027-01-31T00:00:00.000Z", metadata={"till": "1"},
    )
    assert isinstance(code, paymesh.QRCode)
    assert code.status == paymesh.QRCodeStatus.CLOSED and code.close_reason == paymesh.QRCodeCloseReason.PAID
    assert code.amount == 25000 and code.svg == "<svg/>" and code.image_url == "https://rzp.example/qr.png"
    assert code.payments_count == 1 and code.amount_received == 25000 and code.failure_message is None
    assert code.to_dict() == CLOSED
    client.qr_codes.create(currency="INR", idempotency_key="qr-1")
    assert client.qr_codes.retrieve("qrc_1").closed_at == "2026-12-14T00:05:00.000Z"
    listed = list(client.qr_codes.list(status="active", usage="multiple_use", reference="COUNTER-1", limit=1).auto_paging_iter())
    assert [c.id for c in listed] == ["qrc_2", "qrc_1"]
    assert listed[0].amount is None and listed[0].expires_at is None and listed[0].svg is None
    client.qr_codes.close("qrc_1")
    client.qr_codes.test_payment("qrc_1", amount=25000, idempotency_key="pay-1")
    client.qr_codes.test_payment("qrc_1")
    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/qr_codes"),
        ("POST", "/v1/qr_codes"),
        ("GET", "/v1/qr_codes/qrc_1"),
        ("GET", "/v1/qr_codes"),
        ("GET", "/v1/qr_codes"),
        ("POST", "/v1/qr_codes/qrc_1/close"),
        ("POST", "/v1/qr_codes/qrc_1/test_payment"),
        ("POST", "/v1/qr_codes/qrc_1/test_payment"),
    ]
    assert server.body(0) == {
        "usage": "single_use", "amount": 25000, "currency": "INR", "name": "Counter 1", "description": "Invoice 7",
        "reference": "COUNTER-1", "customer_id": "cus_1", "connection_id": "conn_1",
        "expires_at": "2027-01-31T00:00:00.000Z", "metadata": {"till": "1"},
    }
    assert server.body(1) == {"currency": "INR"}
    assert dict(r[3].url.params) == {"status": "active", "usage": "multiple_use", "reference": "COUNTER-1", "limit": "1"}
    assert dict(r[4].url.params) == {
        "status": "active", "usage": "multiple_use", "reference": "COUNTER-1", "limit": "1", "starting_after": "qrc_2",
    }
    assert server.body(5) == {} and server.body(6) == {"amount": 25000} and server.body(7) == {}
    assert ["Idempotency-Key" in x.headers for x in r] == [True, True, False, False, False, True, True, True]
    assert r[1].headers["Idempotency-Key"] == "qr-1" and r[6].headers["Idempotency-Key"] == "pay-1"


def test_failed_code_and_payments_of_a_code() -> None:
    client, server, _ = make_client(
        [json_response(200, code_body(status="failed", failure_message="QR codes are not enabled")),
         json_response(200, list_body(dict(PAYMENT, qr_code_id="qrc_1")))]
    )
    failed = client.qr_codes.retrieve("qrc_1")
    assert failed.status == paymesh.QRCodeStatus.FAILED and failed.failure_message == "QR codes are not enabled"
    payments = client.payments.list(qr_code_id="qrc_1")
    assert isinstance(payments.data[0], paymesh.Payment) and payments.data[0].qr_code_id == "qrc_1"
    assert server.requests[1].url.path == "/v1/payments"
    assert dict(server.requests[1].url.params) == {"qr_code_id": "qrc_1"}
    assert paymesh.Payment(PAYMENT).qr_code_id is None


async def test_async_qr_codes() -> None:
    client, server, _ = make_async_client(
        [json_response(201, code_body()), json_response(200, list_body(code_body("qrc_2"), more=True)),
         json_response(200, list_body(code_body())), json_response(200, CLOSED), json_response(200, CLOSED),
         json_response(200, code_body())]
    )
    async with client:
        made = await client.qr_codes.create(currency="INR", name="Counter 1")
        page = await client.qr_codes.list(usage="multiple_use")
        assert [c.id async for c in page.auto_paging_iter()] == ["qrc_2", "qrc_1"]
        closed = await client.qr_codes.close("qrc_1")
        await client.qr_codes.retrieve("qrc_1")
        await client.qr_codes.test_payment("qrc_1", amount=100)
    assert isinstance(made, paymesh.QRCode) and made.amount is None
    assert isinstance(closed, paymesh.QRCode) and closed.close_reason == "paid"
    assert [(x.method, x.url.path) for x in server.requests] == [
        ("POST", "/v1/qr_codes"),
        ("GET", "/v1/qr_codes"),
        ("GET", "/v1/qr_codes"),
        ("POST", "/v1/qr_codes/qrc_1/close"),
        ("GET", "/v1/qr_codes/qrc_1"),
        ("POST", "/v1/qr_codes/qrc_1/test_payment"),
    ]
    assert server.body(0) == {"currency": "INR", "name": "Counter 1"}
    assert dict(server.requests[2].url.params) == {"usage": "multiple_use", "starting_after": "qrc_2"}
    assert server.body(5) == {"amount": 100}
    assert server.requests[0].headers["Idempotency-Key"] and server.requests[3].headers["Idempotency-Key"]


def test_qr_code_events() -> None:
    assert paymesh.EventType.QR_CODE_CREATED == "qr_code.created"
    assert paymesh.EventType.QR_CODE_CLOSED == "qr_code.closed"

    def deliver(type_: str, obj: Dict[str, Any]) -> Any:
        raw = json.dumps({"id": "evt_1", "object": "event", "type": type_, "data": {"object": obj}})
        h = paymesh.Webhook.generate_test_headers(raw, "whsec_x", int(time.time()))
        return paymesh.Webhook.construct_event(raw, h["PayMesh-Signature"], h["PayMesh-Timestamp"], "whsec_x")

    created = deliver("qr_code.created", code_body())
    assert created.type == paymesh.EventType.QR_CODE_CREATED
    assert isinstance(created.data.object, paymesh.QRCode) and created.data.object.amount is None
    closed = deliver("qr_code.closed", CLOSED)
    assert isinstance(closed.data.object, paymesh.QRCode) and closed.data.object.close_reason == "paid"
