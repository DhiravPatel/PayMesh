from __future__ import annotations

import paymesh

from .conftest import json_response, make_async_client, make_client


def _page(ids, has_more, cursor=None):  # type: ignore[no-untyped-def]
    return json_response(
        200,
        {
            "object": "list",
            "data": [{"id": i, "object": "payment", "status": "succeeded"} for i in ids],
            "has_more": has_more,
            "next_cursor": cursor,
        },
    )


def test_list_returns_typed_page() -> None:
    client, server, _ = make_client([_page(["pay_1", "pay_2"], True, "pay_2")])
    page = client.payments.list(limit=2, status="succeeded")
    assert isinstance(page, paymesh.Page)
    assert [p.id for p in page] == ["pay_1", "pay_2"]
    assert len(page) == 2
    assert page.has_more is True
    assert page.next_cursor == "pay_2"
    assert all(isinstance(p, paymesh.Payment) for p in page.data)
    assert len(server.requests) == 1  # iterating a page does not fetch more


def test_auto_paging_iter_follows_next_cursor() -> None:
    client, server, _ = make_client(
        [
            _page(["pay_1", "pay_2"], True, "cur_a"),
            _page(["pay_3", "pay_4"], True, "cur_b"),
            _page(["pay_5"], False, None),
        ]
    )
    ids = [p.id for p in client.payments.list(limit=2, status="succeeded").auto_paging_iter()]
    assert ids == ["pay_1", "pay_2", "pay_3", "pay_4", "pay_5"]
    assert len(server.requests) == 3
    assert "starting_after" not in server.requests[0].url.params
    assert server.requests[1].url.params["starting_after"] == "cur_a"
    assert server.requests[2].url.params["starting_after"] == "cur_b"
    # filters are preserved on every page
    assert all(r.url.params["status"] == "succeeded" for r in server.requests)
    assert all(r.url.params["limit"] == "2" for r in server.requests)


def test_auto_paging_falls_back_to_last_id() -> None:
    client, server, _ = make_client([_page(["pay_1", "pay_2"], True, None), _page(["pay_3"], False)])
    ids = [p.id for p in client.payments.list().auto_paging_iter()]
    assert ids == ["pay_1", "pay_2", "pay_3"]
    assert server.requests[1].url.params["starting_after"] == "pay_2"


def test_next_page_none_when_exhausted() -> None:
    client, _, _ = make_client([_page(["pay_1"], False)])
    page = client.payments.list()
    assert page.has_next_page() is False
    assert page.next_page() is None


def test_nested_list_resources() -> None:
    client, server, _ = make_client(
        [
            json_response(200, {"object": "list", "data": [{"id": "pmt_1", "type": "card", "portable": False}], "has_more": False, "next_cursor": None}),
            json_response(200, {"object": "list", "data": [{"id": "whd_1", "status": "failed"}], "has_more": False}),
        ]
    )
    methods = client.customers.list_payment_methods("cus_1")
    assert isinstance(methods.data[0], paymesh.PaymentMethodToken)
    deliveries = client.admin.webhook_endpoints.deliveries("we_1", status="failed")
    assert isinstance(deliveries.data[0], paymesh.WebhookDelivery)
    assert server.requests[1].url.path == "/v1/admin/webhook_endpoints/we_1/deliveries"


def test_invoices_list_filters_and_typed_items() -> None:
    def page(ids, has_more):  # type: ignore[no-untyped-def]
        data = [{"id": i, "object": "invoice", "kind": "credit_note", "status": "issued", "lines": [], "taxes": []} for i in ids]
        return json_response(200, {"object": "list", "data": data, "has_more": has_more, "next_cursor": ids[-1] if has_more else None})

    client, server, _ = make_client([page(["inv_1"], True), page(["inv_2"], False)])
    items = list(client.invoices.list(invoice_id="inv_0", kind="credit_note", expand=["customer_pii"]).auto_paging_iter())
    assert [i.id for i in items] == ["inv_1", "inv_2"]
    assert all(isinstance(i, paymesh.Invoice) for i in items)
    assert items[0].buyer is None and items[0].kind == "credit_note"
    req = server.requests[1]
    assert req.url.path == "/v1/invoices"
    assert req.url.params["invoice_id"] == "inv_0"
    assert req.url.params["kind"] == "credit_note"
    assert req.url.params.get_list("expand[]") == ["customer_pii"]
    assert req.url.params["starting_after"] == "inv_1"


async def test_async_auto_paging() -> None:
    client, server, _ = make_async_client(
        [_page(["pay_1"], True, "c1"), _page(["pay_2"], True, "c2"), _page(["pay_3"], False)]
    )
    page = await client.payments.list(limit=1)
    assert isinstance(page, paymesh.AsyncPage)
    ids = [p.id async for p in page.auto_paging_iter()]
    assert ids == ["pay_1", "pay_2", "pay_3"]
    assert server.requests[2].url.params["starting_after"] == "c2"
    await client.aclose()


async def test_async_coupons_remove_and_auto_paging() -> None:
    client, server, _ = make_async_client(
        [_page(["cpn_1"], True, "cpn_1"), _page(["cpn_2"], False), json_response(200, {"id": "sub_1", "object": "subscription"})]
    )
    page = await client.coupons.list(active=False)
    assert [c.id async for c in page.auto_paging_iter()] == ["cpn_1", "cpn_2"]
    assert server.requests[1].url.path == "/v1/coupons" and server.requests[1].url.params["active"] == "false"
    s = await client.subscriptions.update("sub_1", coupon=None)
    assert s.coupon_id is None and server.requests[2].content == b'{"coupon":null}'
    await client.aclose()
