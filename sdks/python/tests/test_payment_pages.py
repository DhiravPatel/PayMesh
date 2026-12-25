from __future__ import annotations

import json
import time
from typing import Any, Dict

import pytest

import paymesh

from .conftest import error_response, json_response, make_async_client, make_client


def page_body(id_: str = "ppg_1") -> Dict[str, Any]:
    return {
        "id": id_,
        "object": "payment_page",
        "url": "https://pay.example/page/fair",
        "slug": "fair",
        "status": "active",
        "title": "Fair",
        "currency": "INR",
        "items": [
            {"id": "ppi_1", "name": "Ticket", "amount_type": "fixed", "amount": 50000, "required": True,
             "max_quantity": 5, "stock": 100, "sold": 7},
            {"id": "ppi_2", "name": "Donation", "amount_type": "customer_choice", "amount": 10000,
             "min_amount": 1000, "required": False, "max_quantity": 1, "stock": None, "sold": 0},
        ],
        "customer_fields": {"name": "required", "email": "required", "phone": "off"},
        "fields": [{"key": "size", "label": "Size", "type": "select", "required": True, "options": ["S", "M"]}],
        "metadata": {},
        "expires_at": None,
        "orders_paid": 7,
        "amount_paid": 350000,
        "livemode": False,
        "created_at": "2026-12-10T00:00:00.000Z",
        "updated_at": "2026-12-10T00:00:00.000Z",
    }


def order_body(id_: str) -> Dict[str, Any]:
    return {
        "id": id_,
        "object": "payment_page_order",
        "payment_page_id": "ppg_1",
        "checkout_session_id": "cs_1",
        "payment_id": "pay_1",
        "status": "paid",
        "amount": 100000,
        "currency": "INR",
        "lines": [{"item_id": "ppi_1", "name": "Ticket", "unit_amount": 50000, "quantity": 2, "amount": 100000}],
        "customer": {"name": "Asha", "email": "asha@example.com"},
        "answers": [{"key": "size", "label": "Size", "value": "M"}],
        "paid_at": "2026-12-10T00:05:00.000Z",
        "livemode": False,
        "created_at": "2026-12-10T00:00:00.000Z",
    }


BATCH: Dict[str, Any] = {
    "id": "bat_1",
    "object": "batch",
    "type": "refunds",
    "status": "running",
    "total": 2,
    "pending": 1,
    "created": 0,
    "failed": 1,
    "skipped": 0,
    "livemode": False,
    "created_at": "2026-12-10T00:00:00.000Z",
    "completed_at": None,
}


def list_body(*data: Dict[str, Any], more: bool = False) -> Dict[str, Any]:
    return {"object": "list", "data": list(data), "has_more": more, "next_cursor": data[-1]["id"] if data else None}


def test_payment_pages() -> None:
    client, server, _ = make_client(
        [json_response(201, page_body()), json_response(200, dict(page_body(), qr_code="<svg/>")),
         json_response(200, list_body(page_body("ppg_2"), more=True)), json_response(200, list_body(page_body()))]
        + [json_response(200, page_body())] * 2
    )
    items = [
        {"name": "Ticket", "amount": 50000, "required": True, "max_quantity": 5, "stock": 0},
        {"name": "Donation", "amount_type": paymesh.PaymentPageItemAmountType.CUSTOMER_CHOICE, "amount": 10000, "min_amount": 1000},
    ]
    fields = [{"key": "size", "label": "Size", "type": paymesh.PaymentPageFieldType.SELECT, "options": ["S", "M"]}]
    page = client.payment_pages.create(
        title="Fair", currency="INR", slug="fair", items=items, fields=fields,
        customer_fields={"name": "required", "email": "off"}, theme_color="#112233",
    )
    assert isinstance(page, paymesh.PaymentPage)
    assert page.status == paymesh.PaymentPageStatus.ACTIVE and page.expires_at is None and page.button_text is None
    ticket, donation = page["items"]
    assert isinstance(ticket, paymesh.PaymentPageItem) and ticket.stock == 100 and ticket.sold == 7
    assert donation.stock is None and donation.max_amount is None
    assert isinstance(page.customer_fields, paymesh.PaymentPageCustomerFields) and page.customer_fields.phone == "off"
    assert isinstance(page.fields[0], paymesh.PaymentPageField) and page.fields[0].options == ["S", "M"]
    assert page.to_dict() == page_body()
    assert client.payment_pages.retrieve("ppg_1", expand=["qr_code"]).qr_code == "<svg/>"
    assert [p.id for p in client.payment_pages.list(status="active", limit=1).auto_paging_iter()] == ["ppg_2", "ppg_1"]
    client.payment_pages.activate("ppg_1")
    client.payment_pages.deactivate("ppg_1", idempotency_key="off-1")
    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/payment_pages"),
        ("GET", "/v1/payment_pages/ppg_1"),
        ("GET", "/v1/payment_pages"),
        ("GET", "/v1/payment_pages"),
        ("POST", "/v1/payment_pages/ppg_1/activate"),
        ("POST", "/v1/payment_pages/ppg_1/deactivate"),
    ]
    assert json.loads(r[0].content) == {
        "title": "Fair", "currency": "INR", "slug": "fair", "items": items, "fields": fields,
        "customer_fields": {"name": "required", "email": "off"}, "theme_color": "#112233",
    }
    assert r[1].url.params.get_list("expand[]") == ["qr_code"]
    assert dict(r[2].url.params) == {"status": "active", "limit": "1"}
    assert dict(r[3].url.params) == {"status": "active", "limit": "1", "starting_after": "ppg_2"}
    assert json.loads(r[4].content) == {}
    assert ["Idempotency-Key" in x.headers for x in r] == [True, False, False, False, True, True]
    assert r[5].headers["Idempotency-Key"] == "off-1"


def test_payment_page_update() -> None:
    client, server, _ = make_client([json_response(200, page_body())] * 4)
    client.payment_pages.update("ppg_1", title="Winter fair")
    client.payment_pages.update(
        "ppg_1", expires_at=None, fields=[], allowed_methods=[], metadata={}, description="", button_text="",
        success_message="", theme_color="", return_url="",
    )
    items = [{"id": "ppi_1", "name": "Ticket", "amount": 60000, "stock": None}, {"name": "Poster", "amount": 100}]
    client.payment_pages.update("ppg_1", items=items, customer_fields={"email": "required"})
    client.payment_pages.update("ppg_1", expires_at="2027-01-31T00:00:00.000Z", idempotency_key="page-1")
    assert {(x.method, x.url.path) for x in server.requests} == {("PATCH", "/v1/payment_pages/ppg_1")}
    assert server.body(0) == {"title": "Winter fair"}
    assert server.body(1) == {
        "expires_at": None, "fields": [], "allowed_methods": [], "metadata": {}, "description": "",
        "button_text": "", "success_message": "", "theme_color": "", "return_url": "",
    }
    assert server.body(2) == {"items": items, "customer_fields": {"email": "required"}}
    assert server.body(3) == {"expires_at": "2027-01-31T00:00:00.000Z"}
    assert all(x.headers["Idempotency-Key"] for x in server.requests)
    assert server.requests[3].headers["Idempotency-Key"] == "page-1"


def test_payment_page_orders() -> None:
    masked = {"id": "ppo_3", "object": "payment_page_order", "status": "open", "customer": {"email": "a***@example.com"}, "paid_at": None}
    client, server, _ = make_client(
        [json_response(200, list_body(order_body("ppo_2"), more=True)), json_response(200, list_body(order_body("ppo_1"))),
         json_response(200, order_body("ppo_1")), json_response(200, masked)]
    )
    orders = list(
        client.payment_page_orders.list(
            payment_page_id="ppg_1", payment_id="pay_1", status=paymesh.PaymentPageOrderStatus.PAID,
            created={"gte": "2026-12-01T00:00:00Z", "lt": "2026-12-11T00:00:00Z"}, expand=["customer_pii"],
        ).auto_paging_iter()
    )
    assert [o.id for o in orders] == ["ppo_2", "ppo_1"]
    assert isinstance(orders[0], paymesh.PaymentPageOrder)
    assert isinstance(orders[0].lines[0], paymesh.PaymentPageOrderLine) and orders[0].lines[0].quantity == 2
    assert isinstance(orders[0].answers[0], paymesh.PaymentPageAnswer) and orders[0].answers[0].value == "M"
    assert orders[0].customer.email == "asha@example.com"
    client.payment_page_orders.retrieve("ppo_1", expand=["customer_pii"])
    order = client.payment_page_orders.retrieve("ppo_3")
    assert order.answers is None and order.paid_at is None and order.payment_id is None
    r = server.requests
    assert [x.url.path for x in r] == ["/v1/payment_page_orders"] * 2 + ["/v1/payment_page_orders/ppo_1", "/v1/payment_page_orders/ppo_3"]
    filters = {
        "payment_page_id": "ppg_1", "payment_id": "pay_1", "status": "paid", "expand[]": "customer_pii",
        "created[gte]": "2026-12-01T00:00:00Z", "created[lt]": "2026-12-11T00:00:00Z",
    }
    assert dict(r[0].url.params) == filters
    assert dict(r[1].url.params) == dict(filters, starting_after="ppo_2")
    assert dict(r[2].url.params) == {"expand[]": "customer_pii"} and dict(r[3].url.params) == {}


def test_batches() -> None:
    made = {"id": "batr_1", "object": "batch_row", "row_number": 1, "status": "created", "object_id": "plink_1",
            "url": "https://pay.example/pay/x", "amount": 100, "currency": "INR", "reference": "INV-1"}
    failed = {"id": "batr_2", "object": "batch_row", "row_number": 2, "status": "failed", "payment_id": "pay_2",
              "error": {"code": "refund_amount_exceeds", "param": "amount", "message": "too much"}}
    client, server, _ = make_client(
        [json_response(201, BATCH)] * 2
        + [json_response(200, BATCH), json_response(200, list_body(BATCH)),
           json_response(200, list_body(made, more=True)), json_response(200, list_body(failed)),
           json_response(200, list_body()), json_response(200, BATCH)]
    )
    links = [{"amount": 100, "currency": "INR", "reference": "INV-1"}, {"amount": 200, "currency": "INR", "reminder_days": [3]}]
    batch = client.batches.create(type=paymesh.BatchType.PAYMENT_LINKS, name="December", rows=links)
    assert isinstance(batch, paymesh.Batch)
    assert batch.status == paymesh.BatchStatus.RUNNING and batch.failed == 1 and batch.wait_until is None
    refunds = [{"payment_id": "pay_1"}, {"order_id": "order_2", "amount": 500, "refund_reference": "R-2"}]
    client.batches.create(type="refunds", rows=refunds, idempotency_key="refunds-1")
    client.batches.retrieve("bat_1")
    assert [b.id for b in client.batches.list(type="refunds", status="running").auto_paging_iter()] == ["bat_1"]
    rows = list(client.batches.list_rows("bat_1").auto_paging_iter())
    assert [row.row_number for row in rows] == [1, 2]
    assert isinstance(rows[0], paymesh.BatchRow) and rows[0].object_id == "plink_1" and rows[0].error is None
    assert isinstance(rows[1].error, paymesh.BatchRowError) and rows[1].error.code == "refund_amount_exceeds"
    assert client.batches.list_rows("bat_1", status="failed", limit=100).data == []
    client.batches.cancel("bat_1")
    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/batches"),
        ("POST", "/v1/batches"),
        ("GET", "/v1/batches/bat_1"),
        ("GET", "/v1/batches"),
        ("GET", "/v1/batches/bat_1/rows"),
        ("GET", "/v1/batches/bat_1/rows"),
        ("GET", "/v1/batches/bat_1/rows"),
        ("POST", "/v1/batches/bat_1/cancel"),
    ]
    assert server.body(0) == {"type": "payment_links", "name": "December", "rows": links}
    assert server.body(1) == {"type": "refunds", "rows": refunds}
    assert dict(r[3].url.params) == {"type": "refunds", "status": "running"}
    assert dict(r[4].url.params) == {} and dict(r[5].url.params) == {"starting_after": "batr_1"}
    assert dict(r[6].url.params) == {"status": "failed", "limit": "100"}
    assert server.body(7) == {}
    assert r[0].headers["Idempotency-Key"] and r[1].headers["Idempotency-Key"] == "refunds-1" and r[7].headers["Idempotency-Key"]


def test_batch_with_a_mistake() -> None:
    client, _, _ = make_client(
        [error_response(400, "invalid_request", param="rows[1].amount",
                        details={"invalid_rows": 1, "rows": [{"row": 2, "param": "amount", "message": "amount is required"}]})]
    )
    with pytest.raises(paymesh.InvalidRequestError) as info:
        client.batches.create(type="refunds", rows=[{"payment_id": "pay_1"}])
    assert info.value.details["rows"][0]["row"] == 2


async def test_async_payment_pages_and_batches() -> None:
    row = {"id": "batr_1", "object": "batch_row", "row_number": 1, "status": "failed"}
    client, server, _ = make_async_client(
        [json_response(200, page_body()), json_response(200, list_body(order_body("ppo_1"))),
         json_response(200, list_body(row, more=True)), json_response(200, list_body(dict(row, id="batr_2")))]
    )
    async with client:
        page = await client.payment_pages.update("ppg_1", expires_at=None, fields=[], button_text="")
        orders = await client.payment_page_orders.list(status="paid")
        rows = await client.batches.list_rows("bat_1", status="failed")
        assert [x.id async for x in rows.auto_paging_iter()] == ["batr_1", "batr_2"]
    assert isinstance(page, paymesh.PaymentPage) and isinstance(orders.data[0], paymesh.PaymentPageOrder)
    assert server.requests[0].method == "PATCH"
    assert server.body(0) == {"expires_at": None, "fields": [], "button_text": ""}
    assert server.requests[3].url.path == "/v1/batches/bat_1/rows"
    assert dict(server.requests[3].url.params) == {"status": "failed", "starting_after": "batr_1"}


def test_events_and_checkout_session() -> None:
    assert paymesh.EventType.PAYMENT_PAGE_ORDER_PAID == "payment_page_order.paid"
    assert paymesh.EventType.BATCH_COMPLETED == "batch.completed"

    def deliver(type_: str, obj: Dict[str, Any]) -> Any:
        raw = json.dumps({"id": "evt_1", "object": "event", "type": type_, "data": {"object": obj}})
        h = paymesh.Webhook.generate_test_headers(raw, "whsec_x", int(time.time()))
        return paymesh.Webhook.construct_event(raw, h["PayMesh-Signature"], h["PayMesh-Timestamp"], "whsec_x").data.object

    assert isinstance(deliver("payment_page_order.paid", order_body("ppo_1")), paymesh.PaymentPageOrder)
    assert isinstance(deliver("batch.completed", BATCH), paymesh.Batch)
    session = paymesh.CheckoutSession({"id": "cs_1", "payment_page_id": "ppg_1"})
    assert session.payment_page_id == "ppg_1" and session.payment_link_id is None


def test_discount_codes() -> None:
    coupon = {"id": "cpn_1", "object": "coupon", "code": "FAIR10", "name": "Fair", "percent_off": 1000, "duration": "once",
              "times_redeemed": 0, "active": True, "applies_to": ["subscriptions", "payment_pages"]}
    discounted = dict(order_body("ppo_1"), amount=90000, discount={"coupon_id": "cpn_1", "code": "FAIR10", "amount": 10000})
    client, server, _ = make_client(
        [json_response(201, coupon), json_response(200, coupon), json_response(201, dict(page_body(), allow_coupons=True))]
        + [json_response(200, dict(page_body(), allow_coupons=False))] * 2
        + [json_response(200, discounted), json_response(200, order_body("ppo_2"))]
    )
    c = client.coupons.create(
        code="fair10", name="Fair", percent_off=1000, duration="once",
        applies_to=[paymesh.CouponAppliesTo.SUBSCRIPTIONS, paymesh.CouponAppliesTo.PAYMENT_PAGES],
    )
    assert c.applies_to == ["subscriptions", "payment_pages"]
    client.coupons.update("cpn_1", applies_to=["payment_pages"])
    page = client.payment_pages.create(title="Fair", currency="INR", items=[{"name": "Ticket", "amount": 50000}], allow_coupons=True)
    assert page.allow_coupons is True
    assert client.payment_pages.update("ppg_1", allow_coupons=False).allow_coupons is False
    client.payment_pages.update("ppg_1", title="Fair")
    order = client.payment_page_orders.retrieve("ppo_1")
    assert isinstance(order.discount, paymesh.PaymentPageOrderDiscount)
    assert (order.discount.coupon_id, order.discount.code, order.discount.amount) == ("cpn_1", "FAIR10", 10000)
    assert order.amount + order.discount.amount == order.lines[0].amount
    assert client.payment_page_orders.retrieve("ppo_2").discount is None
    assert server.body(0) == {"code": "fair10", "name": "Fair", "percent_off": 1000, "duration": "once",
                              "applies_to": ["subscriptions", "payment_pages"]}
    assert (server.requests[1].method, server.body(1)) == ("PATCH", {"applies_to": ["payment_pages"]})
    assert server.body(2) == {"title": "Fair", "currency": "INR", "items": [{"name": "Ticket", "amount": 50000}], "allow_coupons": True}
    assert (server.requests[3].method, server.body(3)) == ("PATCH", {"allow_coupons": False})
    assert server.body(4) == {"title": "Fair"}

    raw = json.dumps({"id": "evt_1", "object": "event", "type": "payment_page_order.paid", "data": {"object": discounted}})
    h = paymesh.Webhook.generate_test_headers(raw, "whsec_x", int(time.time()))
    paid = paymesh.Webhook.construct_event(raw, h["PayMesh-Signature"], h["PayMesh-Timestamp"], "whsec_x").data.object
    assert isinstance(paid.discount, paymesh.PaymentPageOrderDiscount) and paid.discount.code == "FAIR10"


async def test_async_discount_codes() -> None:
    client, server, _ = make_async_client([json_response(200, page_body()), json_response(200, {"id": "cpn_1", "object": "coupon"})])
    async with client:
        await client.payment_pages.update("ppg_1", allow_coupons=False)
        await client.coupons.update("cpn_1", applies_to=["subscriptions"])
    assert server.body(0) == {"allow_coupons": False}
    assert server.body(1) == {"applies_to": ["subscriptions"]}


def test_payment_page_order_restock() -> None:
    back = {"id": "ppo_1", "object": "payment_page_order", "status": "paid",
            "lines": [{"item_id": "ppi_1", "name": "Ticket", "unit_amount": 50000, "quantity": 2, "amount": 100000, "restocked": 1}]}
    client, server, _ = make_client([json_response(200, back), json_response(200, back)])
    order = client.payment_page_orders.restock("ppo_1", lines=[{"item_id": "ppi_1", "quantity": 1}], idempotency_key="rs-1")
    assert order.lines[0].restocked == 1
    client.payment_page_orders.restock("ppo_1")
    assert [(x.method, x.url.path) for x in server.requests] == [("POST", "/v1/payment_page_orders/ppo_1/restock")] * 2
    assert server.body(0) == {"lines": [{"item_id": "ppi_1", "quantity": 1}]}
    assert server.requests[0].headers["Idempotency-Key"] == "rs-1"
    assert server.body(1) == {}
