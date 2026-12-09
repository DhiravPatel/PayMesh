#!/usr/bin/env python3
"""An in-memory mock of DemoPay's REST API, a fictional payment provider.

DemoPay does not exist: this server stands in for it so that the example plugin
(demopay_plugin.py) and its tests have something to talk to. Standard library only.

    python3 -I demopay_provider.py --port 0 --api-key KEY --webhook-secret SECRET

The first line on stdout is ``listening http://127.0.0.1:<port>``.

API (every request needs ``Authorization: Bearer <api key>``; errors are
``{"error": {"code": "...", "message": "..."}}``):

    GET  /v1/ping                          {"ok": true}
    POST /v1/orders                        create an order (Idempotency-Key header)
    GET  /v1/orders/<id>                   one order
    GET  /v1/orders?reference=<ref>        the order with that reference
    POST /v1/orders/<id>/simulate          {"outcome": "paid"|"failed"}: the customer pays or
                                           is declined; a signed webhook goes to notify_url
    POST /v1/refunds                       refund a paid order (Idempotency-Key header)
    GET  /v1/refunds/<id>                  one refund
    GET  /v1/refunds?reference=<ref>       the refund with that reference
    POST /v1/_faults                       {"next": "500"|"429"|"timeout"|"garbage"}: break the
                                           next request (tests)

Webhooks carry ``DemoPay-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256(secret, "<t>.<body>")>``.
"""

from __future__ import annotations

import argparse
import hashlib
import hmac
import json
import secrets
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

MAX_BODY = 1 << 20


def now_rfc3339() -> str:
    t = datetime.now(timezone.utc)
    return t.strftime("%Y-%m-%dT%H:%M:%S.") + f"{t.microsecond // 1000:03d}Z"


def new_id(prefix: str) -> str:
    return prefix + secrets.token_hex(8)


def canonical(body: dict) -> str:
    return json.dumps(body, sort_keys=True, separators=(",", ":"))


class APIError(Exception):
    def __init__(self, status: int, code: str, message: str = ""):
        super().__init__(code)
        self.status, self.code, self.message = status, code, message


class Store:
    """The provider's state. One lock guards everything: this is a test double, not a database."""

    def __init__(self, base_url: str, webhook_secret: str):
        self.base_url = base_url
        self.webhook_secret = webhook_secret.encode()
        self.lock = threading.Lock()
        self.orders: dict[str, dict] = {}
        self.order_refs: dict[str, str] = {}
        self.refunds: dict[str, dict] = {}
        self.refund_refs: dict[str, str] = {}
        self.idem: dict[tuple[str, str], tuple[str, str]] = {}  # (kind, key) -> (body, object id)
        self.notify: dict[str, str] = {}  # order id -> notify_url
        self.fault: dict | None = None

    # ---- orders ----

    def create_order(self, body: dict, key: str) -> tuple[int, dict]:
        amount = body.get("amount")
        if not isinstance(amount, int) or isinstance(amount, bool) or amount <= 0:
            raise APIError(400, "invalid_amount", "amount must be a positive integer of minor units")
        currency = body.get("currency")
        if currency != "INR":
            raise APIError(400, "invalid_currency", "only INR is supported")
        reference = body.get("reference")
        if not isinstance(reference, str) or not reference or len(reference) > 40:
            raise APIError(400, "invalid_reference", "reference must be 1 to 40 characters")
        method = body.get("method") or "card"
        if method not in ("card", "upi"):
            raise APIError(400, "invalid_method", "method must be card or upi")
        canon = canonical(body)
        with self.lock:
            if key:
                prev = self.idem.get(("order", key))
                if prev is not None:
                    if prev[0] != canon:
                        raise APIError(422, "idempotency_mismatch", "this key was used with another body")
                    return 200, dict(self.orders[prev[1]])
            if reference in self.order_refs:
                raise APIError(409, "duplicate_reference", "an order with this reference exists")
            oid = new_id("ord_")
            ts = now_rfc3339()
            order = {
                "id": oid, "reference": reference, "amount": amount, "currency": currency,
                "method": method, "description": str(body.get("description") or "")[:200],
                "status": "created", "checkout_url": f"{self.base_url}/checkout/{oid}",
                "return_url": str(body.get("return_url") or ""),
                "created_at": ts, "updated_at": ts, "amount_refunded": 0,
            }
            if method == "upi":
                rupees = f"{amount // 100}.{amount % 100:02d}"
                order["upi_intent_url"] = (f"upi://pay?pa=demopay@examplebank&pn=DemoPay&tr={oid}"
                                           f"&am={rupees}&cu={currency}")
            self.orders[oid] = order
            self.order_refs[reference] = oid
            self.notify[oid] = str(body.get("notify_url") or "")
            if key:
                self.idem[("order", key)] = (canon, oid)
            return 201, dict(order)

    def get_order(self, oid: str) -> dict:
        with self.lock:
            o = self.orders.get(oid)
            if o is None:
                raise APIError(404, "not_found", "no such order")
            return dict(o)

    def order_by_reference(self, ref: str) -> dict:
        with self.lock:
            oid = self.order_refs.get(ref)
            if oid is None:
                raise APIError(404, "not_found", "no such order")
            return dict(self.orders[oid])

    def simulate(self, oid: str, body: dict) -> dict:
        outcome = body.get("outcome")
        if outcome not in ("paid", "failed"):
            raise APIError(400, "invalid_outcome", "outcome must be paid or failed")
        with self.lock:
            o = self.orders.get(oid)
            if o is None:
                raise APIError(404, "not_found", "no such order")
            if o["status"] != "created":
                raise APIError(409, "invalid_state", "the order is no longer awaiting payment")
            ts = now_rfc3339()
            o["status"], o["updated_at"] = outcome, ts
            if outcome == "paid":
                o["paid_at"] = ts
            else:
                o["failed_at"] = ts
                o["failure_code"] = "card_declined"
                o["failure_message"] = "The card was declined by the issuer."
            order = dict(o)
            notify = self.notify.get(oid, "")
        event = {"id": new_id("evt_"), "type": "order." + outcome, "created_at": order["updated_at"],
                 "data": {"order": order}}
        status, err = self.deliver(notify, event)
        out = {"order": order, "webhook_status": status}
        if err:
            out["webhook_error"] = err
        return out

    def sign(self, t: int, raw: bytes) -> str:
        return hmac.new(self.webhook_secret, str(t).encode() + b"." + raw, hashlib.sha256).hexdigest()

    def deliver(self, url: str, event: dict) -> tuple[int, str]:
        """POSTs a signed webhook. A failed delivery is reported, never raised."""
        if not url:
            return 0, "the order has no notify_url"
        raw = json.dumps(event, separators=(",", ":")).encode()
        t = int(time.time())
        req = urllib.request.Request(url, data=raw, method="POST", headers={
            "Content-Type": "application/json",
            "DemoPay-Signature": f"t={t},v1={self.sign(t, raw)}",
            "User-Agent": "DemoPay-Webhooks/1",
        })
        try:
            # Webhooks go straight to the receiver, never through a proxy of the environment.
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
            with opener.open(req, timeout=5) as resp:
                return resp.status, ""
        except urllib.error.HTTPError as e:
            return e.code, ""
        except Exception as e:  # noqa: BLE001 - reported to the caller
            return 0, type(e).__name__

    # ---- refunds ----

    def create_refund(self, body: dict, key: str) -> tuple[int, dict]:
        amount = body.get("amount")
        if not isinstance(amount, int) or isinstance(amount, bool) or amount <= 0:
            raise APIError(400, "invalid_amount", "amount must be a positive integer of minor units")
        reference = body.get("reference")
        if not isinstance(reference, str) or not reference or len(reference) > 40:
            raise APIError(400, "invalid_reference", "reference must be 1 to 40 characters")
        oid = body.get("order_id")
        canon = canonical(body)
        with self.lock:
            if key:
                prev = self.idem.get(("refund", key))
                if prev is not None:
                    if prev[0] != canon:
                        raise APIError(422, "idempotency_mismatch", "this key was used with another body")
                    return 200, dict(self.refunds[prev[1]])
            if reference in self.refund_refs:
                raise APIError(409, "duplicate_reference", "a refund with this reference exists")
            o = self.orders.get(oid) if isinstance(oid, str) else None
            if o is None:
                raise APIError(404, "not_found", "no such order")
            if o["status"] != "paid":
                raise APIError(409, "order_not_paid", "only a paid order can be refunded")
            if o["amount_refunded"] + amount > o["amount"]:
                raise APIError(422, "amount_exceeds_paid", "refunds would exceed the amount paid")
            o["amount_refunded"] += amount
            rid = new_id("rfd_")
            ts = now_rfc3339()
            refund = {"id": rid, "order_id": oid, "amount": amount, "currency": o["currency"],
                      "reference": reference, "status": "processed", "created_at": ts, "updated_at": ts}
            self.refunds[rid] = refund
            self.refund_refs[reference] = rid
            if key:
                self.idem[("refund", key)] = (canon, rid)
            return 201, dict(refund)

    def get_refund(self, rid: str) -> dict:
        with self.lock:
            r = self.refunds.get(rid)
            if r is None:
                raise APIError(404, "not_found", "no such refund")
            return dict(r)

    def refund_by_reference(self, ref: str) -> dict:
        with self.lock:
            rid = self.refund_refs.get(ref)
            if rid is None:
                raise APIError(404, "not_found", "no such refund")
            return dict(self.refunds[rid])

    def take_fault(self) -> dict | None:
        with self.lock:
            f, self.fault = self.fault, None
            return f


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "DemoPayMock/1"
    store: Store
    api_key: bytes

    def log_message(self, format, *args):  # noqa: A002 - signature of the base class
        pass  # quiet: the tests read the plugin's stderr, not this one's

    def send_json(self, status: int, obj, headers: dict | None = None) -> None:
        body = json.dumps(obj, separators=(",", ":")).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        for k, v in (headers or {}).items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(body)

    def read_json(self) -> dict:
        n = int(self.headers.get("Content-Length") or 0)
        if n > MAX_BODY:
            raise APIError(413, "body_too_large")
        raw = self.rfile.read(n) if n else b"{}"
        try:
            body = json.loads(raw or b"{}")
        except ValueError:
            raise APIError(400, "invalid_json", "the body is not JSON") from None
        if not isinstance(body, dict):
            raise APIError(400, "invalid_json", "the body must be an object")
        return body

    def do_GET(self):
        self.dispatch("GET")

    def do_POST(self):
        self.dispatch("POST")

    def dispatch(self, method: str) -> None:
        try:
            # Read the body first so that an error answer leaves the connection usable.
            body = self.read_json() if method == "POST" else {}
            auth = self.headers.get("Authorization", "")
            if not hmac.compare_digest(auth.encode(), b"Bearer " + self.api_key):
                raise APIError(401, "unauthorized", "missing or wrong API key")
            url = urllib.parse.urlsplit(self.path)
            path = url.path.rstrip("/")
            query = urllib.parse.parse_qs(url.query)
            if method == "POST" and path == "/v1/_faults":
                nxt = body.get("next")
                if nxt not in ("500", "429", "timeout", "garbage"):
                    raise APIError(400, "invalid_fault")
                with self.store.lock:
                    self.store.fault = {"next": nxt, "seconds": float(body.get("seconds", 30))}
                self.send_json(200, {"ok": True})
                return
            fault = self.store.take_fault()
            if fault:
                kind = fault["next"]
                if kind == "500":
                    raise APIError(500, "internal_error", "injected fault")
                if kind == "429":
                    self.send_json(429, {"error": {"code": "rate_limited", "message": "slow down"}},
                                   {"Retry-After": "2"})
                    return
                if kind == "garbage":
                    junk = b"<html>not json</html>"
                    self.send_response(200)
                    self.send_header("Content-Type", "text/html")
                    self.send_header("Content-Length", str(len(junk)))
                    self.end_headers()
                    self.wfile.write(junk)
                    return
                time.sleep(fault["seconds"])  # timeout: answer late, then process normally
            self.route(method, path, query, body)
        except APIError as e:
            err = {"code": e.code}
            if e.message:
                err["message"] = e.message
            self.send_json(e.status, {"error": err})
        except (BrokenPipeError, ConnectionResetError):
            self.close_connection = True

    def route(self, method: str, path: str, query: dict, body: dict) -> None:
        s = self.store
        key = self.headers.get("Idempotency-Key", "")
        parts = path.split("/")[1:]  # "", "v1", ...
        if method == "GET" and path == "/v1/ping":
            self.send_json(200, {"ok": True})
        elif method == "POST" and path == "/v1/orders":
            status, order = s.create_order(body, key)
            self.send_json(status, order)
        elif method == "GET" and path == "/v1/orders":
            ref = query.get("reference", [""])[0]
            if not ref:
                raise APIError(400, "missing_reference")
            self.send_json(200, s.order_by_reference(ref))
        elif method == "GET" and len(parts) == 3 and parts[:2] == ["v1", "orders"]:
            self.send_json(200, s.get_order(parts[2]))
        elif method == "POST" and len(parts) == 4 and parts[:2] == ["v1", "orders"] and parts[3] == "simulate":
            self.send_json(200, s.simulate(parts[2], body))
        elif method == "POST" and path == "/v1/refunds":
            status, refund = s.create_refund(body, key)
            self.send_json(status, refund)
        elif method == "GET" and path == "/v1/refunds":
            ref = query.get("reference", [""])[0]
            if not ref:
                raise APIError(400, "missing_reference")
            self.send_json(200, s.refund_by_reference(ref))
        elif method == "GET" and len(parts) == 3 and parts[:2] == ["v1", "refunds"]:
            self.send_json(200, s.get_refund(parts[2]))
        else:
            raise APIError(404, "not_found", "no such endpoint")


def serve(host: str, port: int, api_key: str, webhook_secret: str) -> ThreadingHTTPServer:
    srv = ThreadingHTTPServer((host, port), Handler)
    srv.daemon_threads = True
    base = f"http://{host}:{srv.server_address[1]}"
    handler = type("BoundHandler", (Handler,), {"store": Store(base, webhook_secret), "api_key": api_key.encode()})
    srv.RequestHandlerClass = handler
    return srv


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description="In-memory mock of the fictional DemoPay API.")
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=0, help="0 picks a free port")
    ap.add_argument("--api-key", required=True)
    ap.add_argument("--webhook-secret", required=True)
    args = ap.parse_args(argv)
    srv = serve(args.host, args.port, args.api_key, args.webhook_secret)
    print(f"listening http://{args.host}:{srv.server_address[1]}", flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        srv.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
