from __future__ import annotations

import json
import time
from typing import Any, Dict

import paymesh

from .conftest import PAYMENT, json_response, make_async_client, make_client


def account_body(id_: str = "vacc_1", **extra: Any) -> Dict[str, Any]:
    body: Dict[str, Any] = {
        "id": id_,
        "object": "virtual_account",
        "status": "active",
        "receivers": ["bank_account"],
        "bank_account": {"account_number": "1112220061746877", "ifsc": "RATN0VAAPIS"},
        "currency": "INR",
        "connection_id": "conn_1",
        "provider": "sandbox",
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


CLOSED: Dict[str, Any] = account_body(
    status="closed", receivers=["bank_account", "vpa"],
    bank_account={"account_number": "1112220061746877", "ifsc": "RATN0VAAPIS", "bank_name": "RBL Bank",
                  "beneficiary_name": "Acme Traders"},
    vpa="rpy.payto00000468657501@icici", name="Acme Traders", description="Invoices", reference="ACME-2026",
    customer_id="cus_1", provider="razorpay", expires_at="2027-01-31T00:00:00.000Z", close_reason="idle",
    closed_at="2026-12-15T00:00:00.000Z", payments_count=3, amount_received=2600000, metadata={"region": "west"},
    livemode=True,
)

CREDIT: Dict[str, Any] = dict(
    PAYMENT,
    virtual_account_id="vacc_1",
    payment_method={
        "type": "bank_transfer",
        "details": {
            "bank_transfer": {"mode": "IMPS", "payer_account_last4": "1234", "payer_ifsc": "HDFC0000001"},
            "transfer_mode": "IMPS",
            "payer_account_last4": "1234",
            "payer_ifsc": "HDFC0000001",
        },
    },
)


def list_body(*data: Dict[str, Any], more: bool = False) -> Dict[str, Any]:
    return {"object": "list", "data": list(data), "has_more": more, "next_cursor": data[-1]["id"] if data else None}


def test_virtual_accounts() -> None:
    client, server, _ = make_client(
        [json_response(201, CLOSED), json_response(201, account_body()), json_response(200, CLOSED),
         json_response(200, list_body(account_body("vacc_2"), more=True)), json_response(200, list_body(account_body())),
         json_response(200, CLOSED), json_response(200, account_body()), json_response(200, account_body())]
    )
    acc = client.virtual_accounts.create(
        receivers=[paymesh.VirtualAccountReceiver.BANK_ACCOUNT, paymesh.VirtualAccountReceiver.VPA], currency="INR",
        name="Acme Traders", description="Invoices", reference="ACME-2026", customer_id="cus_1",
        connection_id="conn_1", expires_at="2027-01-31T00:00:00.000Z", metadata={"region": "west"},
    )
    assert isinstance(acc, paymesh.VirtualAccount)
    assert acc.status == paymesh.VirtualAccountStatus.CLOSED
    assert acc.close_reason == paymesh.VirtualAccountCloseReason.IDLE
    assert acc.receivers == ["bank_account", "vpa"] and acc.vpa == "rpy.payto00000468657501@icici"
    assert isinstance(acc.bank_account, paymesh.VirtualBankAccount)
    assert acc.bank_account.account_number == "1112220061746877" and acc.bank_account.ifsc == "RATN0VAAPIS"
    assert acc.bank_account.bank_name == "RBL Bank" and acc.bank_account.beneficiary_name == "Acme Traders"
    assert (acc.name, acc.description, acc.reference, acc.customer_id) == ("Acme Traders", "Invoices", "ACME-2026", "cus_1")
    assert (acc.connection_id, acc.provider, acc.currency, acc.livemode) == ("conn_1", "razorpay", "INR", True)
    assert acc.expires_at == "2027-01-31T00:00:00.000Z" and acc.closed_at == "2026-12-15T00:00:00.000Z"
    assert acc.payments_count == 3 and acc.amount_received == 2600000 and acc.failure_message is None
    assert acc.metadata == {"region": "west"} and acc.created_at and acc.updated_at
    assert acc.to_dict() == CLOSED
    client.virtual_accounts.create(idempotency_key="va-1")
    assert client.virtual_accounts.retrieve("vacc_1").closed_at == "2026-12-15T00:00:00.000Z"
    listed = list(
        client.virtual_accounts.list(status="active", customer_id="cus_1", reference="ACME-2026", limit=1).auto_paging_iter()
    )
    assert [a.id for a in listed] == ["vacc_2", "vacc_1"]
    assert listed[0].expires_at is None and listed[0].vpa is None and listed[0].bank_account.bank_name is None
    client.virtual_accounts.close("vacc_1")
    client.virtual_accounts.test_transfer(
        "vacc_1", amount=2500000, mode=paymesh.BankTransferMode.RTGS, idempotency_key="credit-1"
    )
    client.virtual_accounts.test_transfer("vacc_1", amount=100)
    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/virtual_accounts"),
        ("POST", "/v1/virtual_accounts"),
        ("GET", "/v1/virtual_accounts/vacc_1"),
        ("GET", "/v1/virtual_accounts"),
        ("GET", "/v1/virtual_accounts"),
        ("POST", "/v1/virtual_accounts/vacc_1/close"),
        ("POST", "/v1/virtual_accounts/vacc_1/test_transfer"),
        ("POST", "/v1/virtual_accounts/vacc_1/test_transfer"),
    ]
    assert server.body(0) == {
        "receivers": ["bank_account", "vpa"], "currency": "INR", "name": "Acme Traders", "description": "Invoices",
        "reference": "ACME-2026", "customer_id": "cus_1", "connection_id": "conn_1",
        "expires_at": "2027-01-31T00:00:00.000Z", "metadata": {"region": "west"},
    }
    assert server.body(1) == {}
    assert dict(r[3].url.params) == {"status": "active", "customer_id": "cus_1", "reference": "ACME-2026", "limit": "1"}
    assert dict(r[4].url.params) == {
        "status": "active", "customer_id": "cus_1", "reference": "ACME-2026", "limit": "1", "starting_after": "vacc_2",
    }
    assert server.body(5) == {}
    assert server.body(6) == {"amount": 2500000, "mode": "RTGS"} and server.body(7) == {"amount": 100}
    assert ["Idempotency-Key" in x.headers for x in r] == [True, True, False, False, False, True, True, True]
    assert r[1].headers["Idempotency-Key"] == "va-1" and r[6].headers["Idempotency-Key"] == "credit-1"


def test_failed_account_and_credits_of_an_account() -> None:
    client, server, _ = make_client(
        [json_response(200, account_body(status="failed", receivers=["vpa"], bank_account=None,
                                         failure_message="Smart Collect is not enabled")),
         json_response(200, list_body(CREDIT))]
    )
    failed = client.virtual_accounts.retrieve("vacc_1")
    assert failed.status == paymesh.VirtualAccountStatus.FAILED and failed.failure_message == "Smart Collect is not enabled"
    assert failed.bank_account is None
    payments = client.payments.list(virtual_account_id="vacc_1")
    credit = payments.data[0]
    assert isinstance(credit, paymesh.Payment) and credit.virtual_account_id == "vacc_1"
    assert server.requests[1].url.path == "/v1/payments"
    assert dict(server.requests[1].url.params) == {"virtual_account_id": "vacc_1"}
    details = credit.payment_method.details
    assert isinstance(details, paymesh.ReportedMethodDetails)
    assert isinstance(details.bank_transfer, paymesh.BankTransferDetails)
    assert details.bank_transfer.mode == paymesh.BankTransferMode.IMPS
    assert details.bank_transfer.payer_account_last4 == "1234" and details.bank_transfer.payer_ifsc == "HDFC0000001"
    assert (details.transfer_mode, details.payer_account_last4, details.payer_ifsc) == ("IMPS", "1234", "HDFC0000001")
    assert paymesh.Payment(PAYMENT).virtual_account_id is None


async def test_async_virtual_accounts() -> None:
    client, server, _ = make_async_client(
        [json_response(201, account_body()), json_response(200, list_body(account_body("vacc_2"), more=True)),
         json_response(200, list_body(account_body())), json_response(200, CLOSED), json_response(200, CLOSED),
         json_response(200, account_body())]
    )
    async with client:
        made = await client.virtual_accounts.create(receivers=["vpa"], customer_id="cus_1")
        page = await client.virtual_accounts.list(customer_id="cus_1")
        assert [a.id async for a in page.auto_paging_iter()] == ["vacc_2", "vacc_1"]
        closed = await client.virtual_accounts.close("vacc_1")
        await client.virtual_accounts.retrieve("vacc_1")
        await client.virtual_accounts.test_transfer("vacc_1", amount=100, mode="UPI")
    assert isinstance(made, paymesh.VirtualAccount) and made.expires_at is None
    assert isinstance(closed, paymesh.VirtualAccount) and closed.close_reason == "idle"
    assert [(x.method, x.url.path) for x in server.requests] == [
        ("POST", "/v1/virtual_accounts"),
        ("GET", "/v1/virtual_accounts"),
        ("GET", "/v1/virtual_accounts"),
        ("POST", "/v1/virtual_accounts/vacc_1/close"),
        ("GET", "/v1/virtual_accounts/vacc_1"),
        ("POST", "/v1/virtual_accounts/vacc_1/test_transfer"),
    ]
    assert server.body(0) == {"receivers": ["vpa"], "customer_id": "cus_1"}
    assert dict(server.requests[2].url.params) == {"customer_id": "cus_1", "starting_after": "vacc_2"}
    assert server.body(5) == {"amount": 100, "mode": "UPI"}
    assert server.requests[0].headers["Idempotency-Key"] and server.requests[3].headers["Idempotency-Key"]
    assert server.requests[5].headers["Idempotency-Key"] and "Idempotency-Key" not in server.requests[4].headers


def test_virtual_account_events() -> None:
    assert paymesh.EventType.VIRTUAL_ACCOUNT_CREATED == "virtual_account.created"
    assert paymesh.EventType.VIRTUAL_ACCOUNT_CLOSED == "virtual_account.closed"

    def deliver(type_: str, obj: Dict[str, Any]) -> Any:
        raw = json.dumps({"id": "evt_1", "object": "event", "type": type_, "data": {"object": obj}})
        h = paymesh.Webhook.generate_test_headers(raw, "whsec_x", int(time.time()))
        return paymesh.Webhook.construct_event(raw, h["PayMesh-Signature"], h["PayMesh-Timestamp"], "whsec_x")

    created = deliver("virtual_account.created", account_body())
    assert created.type == paymesh.EventType.VIRTUAL_ACCOUNT_CREATED
    assert isinstance(created.data.object, paymesh.VirtualAccount)
    assert created.data.object.bank_account.ifsc == "RATN0VAAPIS"
    closed = deliver("virtual_account.closed", CLOSED)
    assert isinstance(closed.data.object, paymesh.VirtualAccount) and closed.data.object.close_reason == "idle"
