from __future__ import annotations

import json
import re
from typing import Any, Dict

import pytest

import paymesh

from .conftest import json_response, make_async_client, make_client

UUID4 = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")


def schedule_body(**overrides: Any) -> Dict[str, Any]:
    body: Dict[str, Any] = {
        "id": "rps_1",
        "object": "report_schedule",
        "kind": "summary",
        "name": "Weekly sales",
        "frequency": "weekly",
        "weekday": 1,
        "hour": 9,
        "currency": "INR",
        "recipients": ["usr_1"],
        "status": "active",
        "next_run_at": "2026-12-21T03:30:00Z",
        "livemode": False,
        "created_at": "2026-12-14T00:00:00Z",
        "updated_at": "2026-12-14T00:00:00Z",
    }
    body.update(overrides)
    return body


def run_body(id_: str, **overrides: Any) -> Dict[str, Any]:
    body: Dict[str, Any] = {
        "id": id_,
        "object": "report_run",
        "schedule_id": "rps_1",
        "period_from": "2026-12-07T00:00:00Z",
        "period_to": "2026-12-14T00:00:00Z",
        "manual": False,
        "status": "sent",
        "recipients": 1,
        "created_at": "2026-12-14T03:30:00Z",
        "sent_at": "2026-12-14T03:30:05Z",
    }
    body.update(overrides)
    return body


def runs_page(*runs: Dict[str, Any], has_more: bool) -> Dict[str, Any]:
    return {"object": "list", "data": list(runs), "has_more": has_more, "next_cursor": runs[-1]["id"]}


@pytest.mark.parametrize(
    "call,method,path,body",
    [
        (
            lambda c: c.admin.report_schedules.create(
                kind="summary", name="Weekly sales", frequency="weekly", weekday=1, hour=8, currency="INR", recipients=["usr_1", "usr_2"]
            ),
            "POST",
            "/v1/admin/report_schedules",
            {"kind": "summary", "name": "Weekly sales", "frequency": "weekly", "weekday": 1, "hour": 8, "currency": "INR", "recipients": ["usr_1", "usr_2"]},
        ),
        (
            lambda c: c.admin.report_schedules.create(
                kind="export", name="Month end", frequency="monthly", month_day=1, objects=["payments", "refunds"], format="jsonl", recipients=["usr_1"]
            ),
            "POST",
            "/v1/admin/report_schedules",
            {"kind": "export", "name": "Month end", "frequency": "monthly", "month_day": 1, "objects": ["payments", "refunds"], "format": "jsonl", "recipients": ["usr_1"]},
        ),
        (lambda c: c.admin.report_schedules.list(), "GET", "/v1/admin/report_schedules", None),
        (lambda c: c.admin.report_schedules.retrieve("rps_1"), "GET", "/v1/admin/report_schedules/rps_1", None),
        (
            lambda c: c.admin.report_schedules.update("rps_1", status="paused"),
            "PATCH",
            "/v1/admin/report_schedules/rps_1",
            {"status": "paused"},
        ),
        (
            lambda c: c.admin.report_schedules.update(
                "rps_1", name="Daily", frequency="daily", weekday=3, month_day=15, hour=0, currency="USD",
                objects=["invoices"], format="csv", recipients=["usr_3"], status="active",
            ),
            "PATCH",
            "/v1/admin/report_schedules/rps_1",
            {"name": "Daily", "frequency": "daily", "weekday": 3, "month_day": 15, "hour": 0, "currency": "USD",
             "objects": ["invoices"], "format": "csv", "recipients": ["usr_3"], "status": "active"},
        ),
        (
            lambda c: c.admin.report_schedules.update("rps_1", currency=""),
            "PATCH",
            "/v1/admin/report_schedules/rps_1",
            {"currency": ""},
        ),
        (lambda c: c.admin.report_schedules.list_recipients(kind="export"), "GET", "/v1/admin/report_recipients", None),
        (lambda c: c.admin.report_schedules.delete("rps_1"), "DELETE", "/v1/admin/report_schedules/rps_1", None),
        (lambda c: c.admin.report_schedules.send("rps_1"), "POST", "/v1/admin/report_schedules/rps_1/send", {}),
        (lambda c: c.admin.report_schedules.list_runs("rps_1"), "GET", "/v1/admin/report_schedules/rps_1/runs", None),
    ],
)
def test_report_schedule_routes(call, method, path, body) -> None:  # type: ignore[no-untyped-def]
    client, server, _ = make_client([json_response(200, {"id": "x"})])
    call(client)
    req = server.requests[0]
    assert req.method == method
    assert req.url.path == path
    assert req.headers["Authorization"] == "Bearer sk_test_123"
    if method == "GET":
        assert "Idempotency-Key" not in req.headers
        assert req.content == b""
    else:
        assert UUID4.match(req.headers["Idempotency-Key"])
    if method == "DELETE":
        assert req.content == b""
    if body is not None:
        assert req.headers["Content-Type"] == "application/json"
        assert json.loads(req.content) == body


def test_report_schedules_flow() -> None:
    client, server, _ = make_client(
        [
            json_response(201, schedule_body()),
            json_response(200, {"object": "list", "data": [schedule_body()], "has_more": False, "next_cursor": None}),
            json_response(200, schedule_body(status="paused", next_run_at=None)),
            json_response(201, run_body("rpr_3", manual=True, status="pending", sent_at=None)),
            json_response(200, runs_page(run_body("rpr_2"), has_more=True)),
            json_response(200, runs_page(run_body("rpr_1", status="failed", recipients=0, error="no recipient may see it"), has_more=False)),
            json_response(200, {"id": "rps_1", "object": "report_schedule", "deleted": True}),
        ]
    )
    s = client.admin.report_schedules.create(
        kind=paymesh.ReportScheduleKind.SUMMARY, name="Weekly sales", frequency=paymesh.ReportScheduleFrequency.WEEKLY,
        weekday=1, recipients=["usr_1"], idempotency_key="idem-rps",
    )
    assert isinstance(s, paymesh.ReportSchedule) and s.weekday == 1 and s.month_day is None
    page = client.admin.report_schedules.list(limit=20)
    assert isinstance(page.data[0], paymesh.ReportSchedule) and not page.has_next_page()
    paused = client.admin.report_schedules.update("rps_1", status=paymesh.ReportScheduleStatus.PAUSED)
    assert paused.status == "paused" and paused.next_run_at is None
    run = client.admin.report_schedules.send("rps_1", idempotency_key="idem-send")
    assert isinstance(run, paymesh.ReportRun)
    assert run.manual is True and run.status == paymesh.ReportRunStatus.PENDING and run.sent_at is None and run.export_id is None
    runs = list(client.admin.report_schedules.list_runs("rps_1", limit=1).auto_paging_iter())
    assert [r.id for r in runs] == ["rpr_2", "rpr_1"]
    assert all(isinstance(r, paymesh.ReportRun) for r in runs)
    assert runs[1].error == "no recipient may see it" and runs[1].recipients == 0
    d = client.admin.report_schedules.delete("rps_1")
    assert isinstance(d, paymesh.DeletedObject)
    assert d.deleted is True and d.id == "rps_1" and d.object == "report_schedule"

    r = server.requests
    assert [(x.method, x.url.path) for x in r] == [
        ("POST", "/v1/admin/report_schedules"),
        ("GET", "/v1/admin/report_schedules"),
        ("PATCH", "/v1/admin/report_schedules/rps_1"),
        ("POST", "/v1/admin/report_schedules/rps_1/send"),
        ("GET", "/v1/admin/report_schedules/rps_1/runs"),
        ("GET", "/v1/admin/report_schedules/rps_1/runs"),
        ("DELETE", "/v1/admin/report_schedules/rps_1"),
    ]
    assert r[0].headers["Idempotency-Key"] == "idem-rps"
    assert json.loads(r[0].content) == {"kind": "summary", "name": "Weekly sales", "frequency": "weekly", "weekday": 1, "recipients": ["usr_1"]}
    assert r[1].url.params["limit"] == "20"
    assert json.loads(r[2].content) == {"status": "paused"}
    assert UUID4.match(r[2].headers["Idempotency-Key"])
    assert r[3].headers["Idempotency-Key"] == "idem-send" and r[3].content == b"{}"
    assert r[4].url.params["limit"] == "1" and "starting_after" not in r[4].url.params
    assert r[5].url.params["starting_after"] == "rpr_2" and r[5].url.params["limit"] == "1"
    assert r[6].content == b"" and UUID4.match(r[6].headers["Idempotency-Key"])


def test_report_recipients() -> None:
    client, server, _ = make_client(
        [
            json_response(200, {"object": "list", "data": [
                {"id": "usr_1", "object": "report_recipient", "name": "Asha", "email": "asha@example.com", "role": "owner"},
                {"id": "usr_2", "object": "report_recipient", "email": "ravi@example.com", "role": "finance"},
            ], "has_more": False, "next_cursor": None}),
        ]
    )
    page = client.admin.report_schedules.list_recipients(kind="summary")
    assert [r.id for r in page] == ["usr_1", "usr_2"]
    assert isinstance(page.data[0], paymesh.ReportRecipient) and page.data[0].name == "Asha"
    assert page.data[1].name is None and page.data[1].role == "finance"
    r = server.requests[0]
    assert (r.method, r.url.path, dict(r.url.params)) == ("GET", "/v1/admin/report_recipients", {"kind": "summary"})
    assert "Idempotency-Key" not in r.headers


async def test_async_report_schedules() -> None:
    client, server, _ = make_async_client(
        [
            json_response(200, schedule_body(status="paused", next_run_at=None)),
            json_response(201, run_body("rpr_3", manual=True)),
            json_response(200, runs_page(run_body("rpr_2"), has_more=True)),
            json_response(200, runs_page(run_body("rpr_1"), has_more=False)),
            json_response(200, {"id": "rps_1", "object": "report_schedule", "deleted": True}),
        ]
    )
    async with client:
        paused = await client.admin.report_schedules.update("rps_1", status="paused")
        assert isinstance(paused, paymesh.ReportSchedule) and paused.status == "paused"
        run = await client.admin.report_schedules.send("rps_1")
        assert isinstance(run, paymesh.ReportRun) and run.manual is True
        page = await client.admin.report_schedules.list_runs("rps_1")
        ids = [r.id async for r in page.auto_paging_iter()]
        assert ids == ["rpr_2", "rpr_1"]
        d = await client.admin.report_schedules.delete("rps_1")
        assert isinstance(d, paymesh.DeletedObject) and d.deleted is True
    r = server.requests
    assert json.loads(r[0].content) == {"status": "paused"}
    assert (r[1].method, r[1].url.path) == ("POST", "/v1/admin/report_schedules/rps_1/send")
    assert r[1].headers.get("Idempotency-Key")
    assert r[3].url.params["starting_after"] == "rpr_2"
    assert (r[4].method, r[4].url.path) == ("DELETE", "/v1/admin/report_schedules/rps_1")
