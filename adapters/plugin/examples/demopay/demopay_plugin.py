#!/usr/bin/env python3
"""DemoPay: an example PayMesh adapter plugin in Python, standard library only.

It implements the plugin protocol (docs/reference/plugin-protocol.md) for DemoPay, a fictional
provider whose API is mocked by demopay_provider.py. PayMesh launches it with:

    PAYMESH_PLUGIN_SOCKET  the Unix socket to listen on (created here, mode 0600)
    PAYMESH_PLUGIN_TOKEN   the bearer token every request carries (at least 16 characters)

    PAYMESH_PLUGIN_LAUNCHED  "1": PayMesh holds stdin open; end-of-file there means PayMesh is gone

and the plugin then exits when stdin closes. It also exits on SIGTERM and SIGINT. Run by hand (or as
a sidecar on a socket you choose) without PAYMESH_PLUGIN_LAUNCHED, stdin is ignored; --sidecar
ignores it in any case.

It implements the required methods of the adapter contract and none of the optional interfaces:
every optional method answers ``unsupported`` without reaching the provider.

Logs go to stderr, one line per call. Credentials, tokens and bodies are never logged.
"""

from __future__ import annotations

import base64
import binascii
import hashlib
import hmac
import http.client
import json
import os
import re
import signal
import socket
import socketserver
import stat
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timedelta, timezone
from email.utils import parsedate_to_datetime
from http.server import BaseHTTPRequestHandler

HERE = os.path.dirname(os.path.abspath(__file__))
MANIFEST_PATH = os.path.join(HERE, "manifest.yaml")

CODE = "demopay"
VERSION = "0.1.0"
PROTOCOL = "2"
PATH_PREFIX = "/paymesh.adapter.v2/"
MAX_BODY = 40 << 20  # the protocol's limit for a request body
MAX_PROVIDER_BODY = 1 << 20
ENV_SOCKET = "PAYMESH_PLUGIN_SOCKET"
ENV_TOKEN = "PAYMESH_PLUGIN_TOKEN"

DEFAULT_BASE_URLS = {"test": "https://sandbox.demopay.example", "live": "https://api.demopay.example"}
REFERENCE_MAX_LEN = 40
REFERENCE_CHARSET = r"^[A-Za-z0-9_-]{1,40}$"
REFERENCE_RE = re.compile(REFERENCE_CHARSET)
IDEMPOTENCY_KEY_MAX_LEN = 64
REPLAY_WINDOW_S = 300
SIGNATURE_HEADER = "demopay-signature"
EVENTS = ["order.paid", "order.failed"]
MIN_TIMEOUT_S, MAX_TIMEOUT_S = 1.0, 30.0

# The optional interfaces of the contract and their methods. This plugin implements none.
IMPLEMENTS: list[str] = []
OPTIONAL_METHODS = {
    "Capture", "Void", "CancelPending", "CreateMandate", "GetMandate", "ExecuteMandate",
    "RevokeMandate", "ListSettlements", "ListSettlementItems", "ListTransactions", "GetDispute",
    "SubmitEvidence", "AcceptDispute", "ListDisputes", "RemoveMethod", "Probe",
}

# ---- normalized values (Go constants of adapters/sdk/types.go) ----

PAYMENT_STATES = {  # DemoPay order status -> AttemptState
    "created": "requires_action",
    "paid": "succeeded",
    "failed": "failed",
}
REFUND_STATES = {  # DemoPay refund status -> RefundState
    "pending": "processing",
    "processed": "succeeded",
    "failed": "failed",
}
FAILURE_CODES = {  # DemoPay failure_code -> FailureCode
    "card_declined": "card_declined",
    "insufficient_funds": "insufficient_funds",
    "expired_card": "expired_card",
    "authentication_failed": "authentication_failed",
    "upi_declined": "upi_customer_declined",
}
FAILURE_CATEGORIES = {  # FailureCode -> FailureCategory (sdk failureCategories)
    "card_declined": "declined", "insufficient_funds": "declined", "expired_card": "declined",
    "authentication_failed": "authentication_failed", "upi_customer_declined": "customer_abandoned",
    "processing_error": "provider_error", "unknown": "provider_error",
}


def log(msg: str) -> None:
    sys.stderr.write(f"demopay-plugin: {msg}\n")
    sys.stderr.flush()


# ---- encoding helpers ----

_TIME_RE = re.compile(r"^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?([Zz]|[+-]\d{2}:\d{2})$")


def parse_time(s) -> datetime | None:
    """Parses an RFC 3339 time (Go sends up to nine fraction digits). None when absent or bad."""
    if not isinstance(s, str) or not s:
        return None
    m = _TIME_RE.match(s)
    if not m:
        return None
    y, mo, d, h, mi, sec, frac, off = m.groups()
    micro = int((frac or "0")[:6].ljust(6, "0"))
    if off in ("Z", "z"):
        tz = timezone.utc
    else:
        sign = 1 if off[0] == "+" else -1
        tz = timezone(sign * timedelta(hours=int(off[1:3]), minutes=int(off[4:6])))
    try:
        return datetime(int(y), int(mo), int(d), int(h), int(mi), int(sec), micro, tzinfo=tz)
    except ValueError:
        return None


def fmt_time(t: datetime) -> str:
    """RFC 3339 in UTC with milliseconds, as PayMesh renders times."""
    t = t.astimezone(timezone.utc)
    return t.strftime("%Y-%m-%dT%H:%M:%S.") + f"{t.microsecond // 1000:03d}Z"


def prune(v):
    """Leaves out zero values (None, "", 0, False) of objects, as the protocol asks. Empty objects
    and arrays stay: a present empty object is not the same as a missing one."""
    if isinstance(v, dict):
        out = {}
        for k, x in v.items():
            x = prune(x)
            if x is None or x is False or x == "" or (isinstance(x, (int, float)) and not isinstance(x, bool) and x == 0):
                continue
            out[k] = x
        return out
    if isinstance(v, list):
        return [prune(x) for x in v]
    return v


_PAN_RE = re.compile(r"\d[\d -]{10,}\d")


def safe_text(s, limit: int = 200) -> str:
    """Provider text for messages and failures: no card-number-like digit runs, bounded."""
    if not isinstance(s, str):
        return ""
    return _PAN_RE.sub("[redacted]", s.strip())[:limit]


_CODE_RE = re.compile(r"^[A-Za-z0-9_.-]{1,64}$")


def safe_code(s) -> str:
    return s if isinstance(s, str) and _CODE_RE.match(s) else ""


# ---- errors ----


class BadInput(Exception):
    """A request body PayMesh sent that cannot be read: HTTP 400, the adapter did not run."""


class PluginError(Exception):
    """An adapter error, answered as {"error": {...}} with HTTP 200."""

    def __init__(self, cls: str, reach: str, message: str, *, not_processed: bool = False,
                 retryable: bool = False, retry_after_ms: int = 0, http_status: int = 0,
                 provider_code: str = "", webhook: str = ""):
        super().__init__(message)
        self.wire = prune({
            "class": cls, "reached_provider": reach, "message": message[:1000],
            "not_processed": not_processed, "retryable_same_op": retryable,
            "retry_after_ms": retry_after_ms, "provider_http_status": http_status,
            "provider_code": provider_code, "webhook": webhook,
        })


def bad_request(msg: str) -> PluginError:
    """A request this plugin refuses to send: it never reached the provider."""
    return PluginError("bad_request", "no", f"{CODE}: {msg}", not_processed=True)


def unsupported(msg: str) -> PluginError:
    return PluginError("unsupported", "no", f"{CODE}: {msg}", not_processed=True)


def webhook_error(kind: str, msg: str) -> PluginError:
    # Verifying a webhook never calls the provider.
    return PluginError("protocol", "no", f"{CODE}: {msg}", webhook=kind)


def parse_retry_after(h: str | None) -> int:
    """Retry-After in milliseconds (seconds or an HTTP date), capped at 24 h."""
    if not h:
        return 0
    h = h.strip()
    cap = 24 * 3600 * 1000
    if h.isdigit():
        return min(int(h) * 1000, cap)
    try:
        when = parsedate_to_datetime(h)
    except (TypeError, ValueError):
        return 0
    if when.tzinfo is None:
        when = when.replace(tzinfo=timezone.utc)
    ms = int((when - datetime.now(timezone.utc)).total_seconds() * 1000)
    return max(0, min(ms, cap))


def http_status_error(status: int, code: str, retry_after_ms: int, op: str) -> PluginError:
    """The default mapping of a non-2xx provider answer (sdk.HTTPStatusError, 05 §5.3.2)."""
    msg = f"{CODE} {op}: provider answered HTTP {status}" + (f" ({code})" if code else "")
    kw = {"http_status": status, "provider_code": code}
    if status == 429:
        return PluginError("rate_limited", "yes", msg, not_processed=True, retryable=True,
                           retry_after_ms=retry_after_ms, **kw)
    if status in (401, 403):
        return PluginError("authentication", "yes", msg, not_processed=True, **kw)
    if status == 404:
        return PluginError("not_found", "yes", msg, not_processed=True, **kw)
    if status == 409 and code == "duplicate_reference":
        # The original request may have been processed: not definitive.
        return PluginError("bad_request", "maybe", msg, **kw)
    if 400 <= status < 500:
        return PluginError("bad_request", "yes", msg, not_processed=True, **kw)
    if status >= 500:
        return PluginError("provider_unavailable", "maybe", msg, retryable=True, **kw)
    return PluginError("protocol", "maybe", msg, **kw)


# ---- input readers: a body of the wrong shape is a 400 (the adapter did not run) ----


def obj(v, name: str) -> dict:
    if v is None:
        return {}
    if not isinstance(v, dict):
        raise BadInput(f"{name} must be an object")
    return v


def string(o: dict, key: str) -> str:
    v = o.get(key)
    if v is None:
        return ""
    if not isinstance(v, str):
        raise BadInput(f"{key} must be a string")
    return v


def integer(o: dict, key: str) -> int:
    v = o.get(key)
    if v is None:
        return 0
    if not isinstance(v, int) or isinstance(v, bool):
        raise BadInput(f"{key} must be an integer")
    return v


def str_map(v, name: str) -> dict:
    o = obj(v, name)
    for k, x in o.items():
        if not isinstance(x, str):
            raise BadInput(f"{name}.{k} must be a string")
    return o


def headers_map(v) -> dict:
    o = obj(v, "headers")
    for k, x in o.items():
        if not isinstance(x, list) or not all(isinstance(i, str) for i in x):
            raise BadInput(f"headers.{k} must be an array of strings")
    return o


def b64(o: dict, key: str) -> bytes:
    v = string(o, key)
    try:
        return base64.b64decode(v, validate=True)
    except (binascii.Error, ValueError):
        raise BadInput(f"{key} is not base64") from None


# ---- one call ----


class Call:
    """The connection, deadline and clock of one call. Credentials live only as long as it."""

    def __init__(self, body: dict):
        conn = obj(body.get("connection"), "connection")
        self.request = obj(body.get("request"), "request")
        self.conn_id = string(conn, "id")
        self.environment = string(conn, "environment")
        self.settings = str_map(conn.get("settings"), "settings")
        self.notify_url = string(conn, "notify_url")
        self._credentials = str_map(conn.get("credentials"), "credentials")
        self._now = parse_time(string(conn, "now"))
        self._start = time.monotonic()
        deadline = parse_time(string(body, "deadline"))
        self.deadline = deadline.timestamp() if deadline else None

    def credential(self, name: str) -> str:
        return self._credentials.get(name, "")

    def now(self) -> datetime:
        """PayMesh's clock for the connection (it can run ahead of the wall clock in a sandbox)."""
        if self._now is None:
            return datetime.now(timezone.utc)
        return self._now + timedelta(seconds=time.monotonic() - self._start)

    def timeout(self) -> float:
        """Seconds to wait for the provider: give up a little before PayMesh does."""
        if self.deadline is None:
            return MAX_TIMEOUT_S
        left = self.deadline - time.time() - 0.25
        return max(MIN_TIMEOUT_S, min(MAX_TIMEOUT_S, left))

    def base_url(self) -> str:
        if self.environment not in DEFAULT_BASE_URLS:
            raise bad_request(f"unknown environment {self.environment!r}")
        url = DEFAULT_BASE_URLS[self.environment]
        if self.environment == "test" and self.settings.get("base_url"):
            url = self.settings["base_url"]
            parts = urllib.parse.urlsplit(url)
            if parts.scheme not in ("http", "https") or not parts.hostname:
                raise bad_request("the base_url setting is not an http(s) URL")
        return url.rstrip("/")

    # ---- provider HTTP ----

    def provider(self, op: str, method: str, path: str, body: dict | None = None,
                 idem_key: str = "") -> tuple[int, dict]:
        """One authenticated JSON request to DemoPay. Returns (status, object) for a 2xx answer;
        raises PluginError with the right reach for anything else."""
        api_key = self.credential("api_key")
        if not api_key:
            raise PluginError("authentication", "no", f"{CODE}: credential api_key not configured",
                              not_processed=True)
        data = None
        headers = {"Authorization": "Bearer " + api_key, "Accept": "application/json",
                   "User-Agent": f"PayMesh-plugin/{CODE}/{VERSION}"}
        if body is not None:
            data = json.dumps(body, separators=(",", ":")).encode()
            headers["Content-Type"] = "application/json"
        if idem_key:
            headers["Idempotency-Key"] = idem_key
        req = urllib.request.Request(self.base_url() + path, data=data, method=method, headers=headers)
        state = {"connected": False}
        try:
            # urllib honours HTTPS_PROXY / HTTP_PROXY, which PayMesh points at its egress proxy.
            resp = _opener(state).open(req, timeout=self.timeout())
        except urllib.error.HTTPError as e:
            try:
                raw = e.read(MAX_PROVIDER_BODY)
            except Exception:  # noqa: BLE001 - the status alone decides
                raw = b""
            finally:
                e.close()
            code = ""
            try:
                code = safe_code(json.loads(raw)["error"]["code"])
            except Exception:  # noqa: BLE001 - an error body is optional
                pass
            raise http_status_error(e.code, code, parse_retry_after(e.headers.get("Retry-After")), op) from None
        except Exception as e:  # noqa: BLE001 - classified below
            raise transport_error(op, e, state["connected"]) from None
        with resp:
            try:
                raw = resp.read(MAX_PROVIDER_BODY + 1)
            except Exception as e:  # noqa: BLE001 - the provider answered 2xx: it may have acted
                if _is_timeout(e):
                    raise PluginError("timeout", "maybe", f"{CODE} {op}: reading the provider's answer timed out") from None
                raise PluginError("protocol", "maybe", f"{CODE} {op}: reading the provider's answer failed",
                                  http_status=resp.status) from None
            status = resp.status
        if len(raw) > MAX_PROVIDER_BODY:
            raise PluginError("protocol", "maybe", f"{CODE} {op}: provider answer too large", http_status=status)
        if not 200 <= status <= 299:
            raise http_status_error(status, "", 0, op)
        try:
            out = json.loads(raw)
        except ValueError:
            out = None
        if not isinstance(out, dict):
            raise PluginError("protocol", "maybe", f"{CODE} {op}: provider answered HTTP {status} with no JSON object",
                              http_status=status)
        return status, out


def _is_timeout(e: BaseException) -> bool:
    return isinstance(e, (TimeoutError, socket.timeout))


def transport_error(op: str, e: BaseException, connected: bool) -> PluginError:
    """A request that got no HTTP answer. Before the connection was up (refused, DNS, the proxy
    refusing the tunnel, TLS) the provider cannot have seen it; after, it may have."""
    reason = e.reason if isinstance(e, urllib.error.URLError) and isinstance(e.reason, BaseException) else e
    what = type(reason).__name__
    if not connected:
        return PluginError("connect", "no", f"{CODE} {op}: could not connect to the provider ({what})")
    if _is_timeout(reason):
        return PluginError("timeout", "maybe", f"{CODE} {op}: no answer from the provider in time")
    return PluginError("timeout", "maybe", f"{CODE} {op}: the connection to the provider broke ({what})")


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None  # a redirect is answered as the HTTP error it is; never follow one with credentials


def _opener(state: dict) -> urllib.request.OpenerDirector:
    """An opener whose connections record when they are up, so that a failure can say whether
    the request may have reached the provider."""

    class Conn(http.client.HTTPConnection):
        def connect(self):
            super().connect()
            state["connected"] = True

    class TLSConn(http.client.HTTPSConnection):
        def connect(self):
            super().connect()  # includes the proxy tunnel and the TLS handshake
            state["connected"] = True

    class Plain(urllib.request.HTTPHandler):
        def http_open(self, req):
            return self.do_open(Conn, req)

    class TLS(urllib.request.HTTPSHandler):
        def https_open(self, req):
            return self.do_open(TLSConn, req, context=self._context)

    return urllib.request.build_opener(Plain, TLS, _NoRedirect)


# ---- mapping DemoPay objects ----


def observed_at(o: dict, call: Call) -> str:
    for k in ("updated_at", "created_at"):
        t = parse_time(o.get(k))
        if t is not None:
            return fmt_time(t)
    return fmt_time(call.now())


def failure(code_raw, message) -> dict:
    code = FAILURE_CODES.get(code_raw if isinstance(code_raw, str) else "", "unknown")
    return {"code": code, "category": FAILURE_CATEGORIES.get(code, "provider_error"),
            "provider_code": safe_code(code_raw), "message": safe_text(message)}


def order_amount(o: dict) -> int:
    a = o.get("amount")
    if not isinstance(a, int) or isinstance(a, bool) or a <= 0:
        raise PluginError("protocol", "maybe", f"{CODE}: order without a valid amount")
    return a


def payment_observation(o: dict, source: str, call: Call) -> dict:
    """Maps a DemoPay order. A decline is a failed observation, never an error."""
    oid, status = o.get("id"), o.get("status")
    if not isinstance(oid, str) or not oid or not isinstance(status, str):
        raise PluginError("protocol", "maybe", f"{CODE}: order without id or status")
    state = PAYMENT_STATES.get(status, "unknown")
    obs = {"state": state, "provider_order_id": oid, "provider_payment_id": oid,
           "provider_status_raw": status, "source": source, "observed_at": observed_at(o, call)}
    if state == "succeeded":
        amt = order_amount(o)
        obs["amount_authorized"] = amt
        obs["amount_captured"] = amt
    elif state == "failed":
        obs["failure"] = failure(o.get("failure_code"), o.get("failure_message"))
    elif state == "requires_action":
        obs["next_action"] = next_action(o)
    return obs


def next_action(o: dict) -> dict:
    """What the customer must do. Never carries secrets."""
    if o.get("method") == "upi":
        intent = o.get("upi_intent_url")
        if isinstance(intent, str) and intent.startswith("upi://"):
            return {"type": "upi_intent", "upi_intent": {"intent_url": intent}}
        raise PluginError("protocol", "maybe", f"{CODE}: UPI order without a upi:// intent URL")
    url = o.get("checkout_url")
    if not isinstance(url, str) or not url.startswith(("https://", "http://")):
        raise PluginError("protocol", "maybe", f"{CODE}: order awaiting payment without a checkout URL")
    return {"type": "redirect", "redirect": {"url": url, "method": "GET"}}


def refund_observation(r: dict, source: str, call: Call) -> dict:
    rid, status = r.get("id"), r.get("status")
    if not isinstance(rid, str) or not rid or not isinstance(status, str):
        raise PluginError("protocol", "maybe", f"{CODE}: refund without id or status")
    state = REFUND_STATES.get(status, "unknown")
    obs = {"state": state, "provider_refund_id": rid, "provider_status_raw": status,
           "source": source, "observed_at": observed_at(r, call)}
    amt, cur = r.get("amount"), r.get("currency")
    if isinstance(amt, int) and not isinstance(amt, bool) and isinstance(cur, str):
        obs["amount"] = {"amount": amt, "currency": cur}
    if state == "failed":
        f = failure("", r.get("failure_message"))
        f.update(code="processing_error", category="provider_error",
                 provider_code=safe_code(r.get("failure_code")) or "refund_failed")
        obs["failure"] = f
    return obs


def idempotency_key(req: dict) -> str:
    key = string(req, "idempotency_key") or string(req, "operation_id")
    if len(key) > IDEMPOTENCY_KEY_MAX_LEN:  # deterministic, so a resend sends the same key
        key = hashlib.sha256(key.encode()).hexdigest()
    return key


def quote(s: str) -> str:
    return urllib.parse.quote(s, safe="")


def method_flow(m: dict) -> tuple[str, str]:
    """The method type and flow, as sdk.PaymentMethod.Flow computes it."""
    t = string(m, "type")
    if t == "upi":
        return t, string(obj(m.get("upi"), "upi"), "flow") or "intent"
    if t == "card":
        c = obj(m.get("card"), "card")
        flow = string(c, "flow")
        if not flow:
            flow = "token" if string(c, "token") else "hosted"
        return t, flow
    return t, ""


# ---- methods ----


def capabilities() -> dict:
    """What DemoPay supports. It must agree with IMPLEMENTS (no manual_capture, void,
    cancel_pending, mandates, settlement or disputes: those need optional interfaces)."""
    return {
        "methods": [
            {"type": "card", "flows": ["hosted"], "verified": "experimental"},
            {"type": "upi", "flows": ["intent"], "verified": "experimental"},
        ],
        "currencies": ["INR"],
        "countries": ["IN"],
        "payment": {"provider_reference_max_len": REFERENCE_MAX_LEN,
                    "provider_reference_charset": REFERENCE_CHARSET},
        "refund": {"supported": True, "partial": True, "multiple": True, "status_inquiry": True},
        "webhooks": {"supported": True, "signature_scheme": "hmac-sha256", "has_event_id": True,
                     "has_timestamp": True, "replay_window_ms": REPLAY_WINDOW_S * 1000, "events": EVENTS},
        "idempotency": {"create_payment": "strong", "create_refund": "strong",
                        "key_header": "Idempotency-Key", "key_max_len": IDEMPOTENCY_KEY_MAX_LEN},
        "status": {"by_provider_reference": True, "by_provider_id": True, "refund_status": True},
        "sandbox": True,
    }


def m_get_capabilities(call: Call) -> dict:
    return capabilities()


def m_validate_credentials(call: Call) -> dict:
    call.provider("validate_credentials", "GET", "/v1/ping")
    return {}


def m_create_payment(call: Call) -> dict:
    req = call.request
    ref = string(req, "provider_reference")
    if not REFERENCE_RE.match(ref):
        raise bad_request(f"provider_reference must match {REFERENCE_CHARSET}")
    money = obj(req.get("amount"), "amount")
    amount, currency = integer(money, "amount"), string(money, "currency")
    if amount <= 0:
        raise bad_request("amount must be positive")
    if currency != "INR":
        raise bad_request(f"currency {currency!r} is not supported")
    mtype, flow = method_flow(obj(req.get("method"), "method"))
    if (mtype, flow) not in (("card", "hosted"), ("upi", "intent")):
        raise unsupported(f"method {mtype or '(none)'} flow {flow or '(none)'} is not supported")
    return_url = string(req, "return_url")
    if mtype == "card" and not return_url:
        raise bad_request("a return URL is required for the hosted card page")
    body = {"amount": amount, "currency": currency, "reference": ref, "method": mtype,
            "description": safe_text(string(req, "description")), "return_url": return_url,
            "notify_url": string(req, "notify_url") or call.notify_url}
    try:
        _, order = call.provider("create_payment", "POST", "/v1/orders", body, idempotency_key(req))
    except PluginError as e:
        if e.wire.get("provider_code") != "duplicate_reference":
            raise
        # Another request with this reference exists (the answer to an earlier one was lost). The
        # reference is this attempt's own, so that order is this attempt's payment.
        order = existing("create_payment", call, "/v1/orders?reference=" + quote(ref), e)
        if order.get("amount") != amount or order.get("currency") != currency:
            raise e from None
    if order.get("reference") != ref:
        raise PluginError("protocol", "maybe", f"{CODE}: the order does not echo our reference")
    return payment_observation(order, "sync_response", call)


def existing(op: str, call: Call, path: str, original: PluginError) -> dict:
    try:
        _, o = call.provider(op, "GET", path)
        return o
    except PluginError:
        raise original from None


def m_get_payment(call: Call) -> dict:
    ref = call.request
    oid = string(ref, "provider_order_id") or string(ref, "provider_payment_id")
    reference = string(ref, "provider_reference")
    if oid:
        path = "/v1/orders/" + quote(oid)
    elif reference:
        path = "/v1/orders?reference=" + quote(reference)
    else:
        raise bad_request("the payment ref has neither a provider id nor a reference")
    try:
        _, order = call.provider("get_payment", "GET", path)
    except PluginError as e:
        if e.wire.get("class") == "not_found":
            # Not an error: the core applies the visibility delay before it believes it.
            return {"state": "unknown", "not_found": True, "source": "status_inquiry",
                    "observed_at": fmt_time(call.now())}
        raise
    return payment_observation(order, "status_inquiry", call)


def m_create_refund(call: Call) -> dict:
    req = call.request
    ref = string(req, "provider_reference")
    if not REFERENCE_RE.match(ref):
        raise bad_request(f"provider_reference must match {REFERENCE_CHARSET}")
    money = obj(req.get("amount"), "amount")
    amount = integer(money, "amount")
    if amount <= 0:
        raise bad_request("refund amount must be positive")
    payment = obj(req.get("payment"), "payment")
    oid = string(payment, "provider_order_id") or string(payment, "provider_payment_id")
    pay_ref = string(payment, "provider_reference")
    key = idempotency_key(req)
    if not oid:
        if not pay_ref:
            raise bad_request("the refund names no payment")
        _, order = call.provider("create_refund", "GET", "/v1/orders?reference=" + quote(pay_ref))
        oid = order.get("id") if isinstance(order.get("id"), str) else ""
        if not oid:
            raise PluginError("protocol", "yes", f"{CODE}: order without id", not_processed=True)
    body = {"order_id": oid, "amount": amount, "reference": ref}
    try:
        _, refund = call.provider("create_refund", "POST", "/v1/refunds", body, key)
    except PluginError as e:
        if e.wire.get("provider_code") != "duplicate_reference":
            raise
        refund = existing("create_refund", call, "/v1/refunds?reference=" + quote(ref), e)
        if refund.get("order_id") != oid or refund.get("amount") != amount:
            raise e from None
    return refund_observation(refund, "sync_response", call)


def m_get_refund(call: Call) -> dict:
    ref = call.request
    rid, reference = string(ref, "provider_refund_id"), string(ref, "provider_reference")
    if rid:
        path = "/v1/refunds/" + quote(rid)
    elif reference:
        path = "/v1/refunds?reference=" + quote(reference)
    else:
        raise bad_request("the refund ref has neither a provider id nor a reference")
    try:
        _, refund = call.provider("get_refund", "GET", path)
    except PluginError as e:
        if e.wire.get("class") == "not_found":
            return {"state": "unknown", "not_found": True, "source": "status_inquiry",
                    "observed_at": fmt_time(call.now())}
        raise
    return refund_observation(refund, "status_inquiry", call)


def signature_parts(headers: dict) -> tuple[str, list[str]]:
    """t and the v1 values of DemoPay-Signature (header names compared case-insensitively)."""
    t, sigs = "", []
    for name, values in headers.items():
        if name.lower() != SIGNATURE_HEADER:
            continue
        for value in values:
            for item in value.split(","):
                k, _, v = item.strip().partition("=")
                if k == "t" and not t:
                    t = v.strip()
                elif k == "v1":
                    sigs.append(v.strip().lower())
    return t, sigs


def m_verify_webhook(call: Call) -> dict:
    """Checks authenticity only. The order matters: a missing secret or a wrong signature lets
    PayMesh retry with the previous secret during rotation; the timestamp is checked last."""
    req = call.request
    raw = b64(req, "raw_body")
    headers = headers_map(req.get("headers"))
    received = parse_time(string(req, "received_at"))
    secret = call.credential("webhook_secret")
    if not secret:
        raise webhook_error("missing_secret", "webhook secret not configured")
    t, sigs = signature_parts(headers)
    if not t or not sigs:
        raise webhook_error("invalid_signature", "missing or malformed DemoPay-Signature header")
    want = hmac.new(secret.encode(), t.encode() + b"." + raw, hashlib.sha256).hexdigest().encode()
    ok = False
    for s in sigs:  # compare every candidate: constant time, no early exit on the first match
        ok |= hmac.compare_digest(want, s.encode("utf-8", "replace"))
    if not ok:
        raise webhook_error("invalid_signature", "webhook signature invalid")
    if not t.isdigit() or int(t) <= 0:
        raise webhook_error("invalid_signature", "bad signature timestamp")
    signed_at = datetime.fromtimestamp(int(t), timezone.utc)
    now = received or call.now()
    if abs((now - signed_at).total_seconds()) > REPLAY_WINDOW_S:
        raise webhook_error("replay_window", "webhook timestamp outside the replay window")
    # The body is signed, so its event id is a safe dedupe key.
    event_id, event_type = "", ""
    try:
        ev = json.loads(raw)
        if isinstance(ev, dict):
            event_id = ev.get("id") if isinstance(ev.get("id"), str) else ""
            event_type = ev.get("type") if isinstance(ev.get("type"), str) else ""
    except ValueError:
        pass
    dedupe = event_id or hashlib.sha256(CODE.encode() + b"\x1f" + raw).hexdigest()
    return {"dedupe_key": dedupe, "provider_event_id": event_id, "event_type": event_type,
            "timestamp": fmt_time(signed_at), "raw_body": base64.b64encode(raw).decode(),
            "headers": headers}


def m_parse_webhook(call: Call) -> dict:
    """Unknown or unreadable events are ignored observations, never errors."""
    req = call.request
    raw = b64(req, "raw_body")
    try:
        ev = json.loads(raw)
    except ValueError:
        ev = None
    if not isinstance(ev, dict):
        return {"observations": [{"event_type": "unparseable", "ignored": True}]}
    etype = ev.get("type") if isinstance(ev.get("type"), str) else ""
    ignored = {"observations": [{"event_type": etype, "ignored": True}]}
    data = ev.get("data")
    order = data.get("order") if isinstance(data, dict) else None
    if etype not in EVENTS or not isinstance(order, dict):
        return ignored
    try:
        obs = payment_observation(order, "webhook", call)
    except PluginError:
        return ignored
    if obs["state"] == "unknown":
        return ignored
    pref = {"provider_reference": order.get("reference") if isinstance(order.get("reference"), str) else "",
            "provider_order_id": obs["provider_order_id"], "provider_payment_id": obs["provider_payment_id"]}
    if isinstance(order.get("amount"), int) and isinstance(order.get("currency"), str):
        pref["amount"] = {"amount": order["amount"], "currency": order["currency"]}
    return {"observations": [{"kind": "payment", "event_type": etype, "payment": obs, "payment_ref": pref}]}


CONNECTION_METHODS = {
    "GetCapabilities": m_get_capabilities,
    "ValidateCredentials": m_validate_credentials,
    "CreatePayment": m_create_payment,
    "GetPayment": m_get_payment,
    "CreateRefund": m_create_refund,
    "GetRefund": m_get_refund,
    "VerifyWebhook": m_verify_webhook,
    "ParseWebhook": m_parse_webhook,
}
KNOWN_METHODS = set(CONNECTION_METHODS) | OPTIONAL_METHODS | {"GetInfo", "Health"}


# ---- the server ----


class Plugin:
    def __init__(self, token: str, manifest: str):
        self.token = ("Bearer " + token).encode()
        self.manifest = manifest
        self.active = 0
        self.active_lock = threading.Lock()

    def run(self, name: str, body: dict) -> dict:
        """Runs one method and returns the Result object. BadInput propagates (HTTP 400)."""
        if name == "GetInfo":
            return {"result": {"manifest": self.manifest, "implements": IMPLEMENTS}}
        if name == "Health":
            return {"result": {}}
        call = Call(body)  # may raise BadInput
        started = time.monotonic()
        outcome = "ok"
        try:
            if name in OPTIONAL_METHODS:
                raise unsupported("not implemented by this plugin")
            result = {"result": prune(CONNECTION_METHODS[name](call))}
        except BadInput:
            raise
        except PluginError as e:
            outcome = f"error class={e.wire.get('class')} reached={e.wire.get('reached_provider')}"
            if e.wire.get("webhook"):
                outcome += f" webhook={e.wire['webhook']}"
            result = {"error": e.wire}
        except Exception as e:  # noqa: BLE001 - a crash may have reached the provider
            outcome = f"error class=protocol reached=maybe exception={type(e).__name__}"
            result = {"error": {"class": "protocol", "reached_provider": "maybe",
                                "message": f"{CODE}: the adapter failed unexpectedly"}}
        ms = int((time.monotonic() - started) * 1000)
        log(f"method={name} connection={call.conn_id or '-'} outcome={outcome} duration_ms={ms}")
        return result


class RequestHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = f"demopay-plugin/{VERSION}"
    timeout = 120  # idle keep-alive connections close after 2 minutes
    plugin: Plugin

    def address_string(self) -> str:
        return "unix"

    def log_message(self, format, *args):  # noqa: A002 - signature of the base class
        pass  # one line per call is logged by Plugin.run; never request lines or bodies

    def reply(self, status: int, body: bytes, ctype: str = "text/plain; charset=utf-8") -> None:
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        if self.close_connection:
            self.send_header("Connection", "close")
        self.end_headers()
        self.wfile.write(body)

    def refuse(self, status: int, text: str, drain: bool = True) -> None:
        # Read (and drop) the body so that the connection can carry the next request.
        if drain and not self.drain():
            self.close_connection = True
        self.reply(status, (text + "\n").encode())

    def drain(self) -> bool:
        try:
            n = int(self.headers.get("Content-Length") or 0)
        except ValueError:
            return False
        if self.headers.get("Transfer-Encoding") or n < 0 or n > MAX_BODY:
            return False
        while n > 0:
            chunk = self.rfile.read(min(n, 65536))
            if not chunk:
                return False
            n -= len(chunk)
        return True

    def read_body(self) -> bytes | None:
        """The request body, or None when it is over the limit."""
        te = (self.headers.get("Transfer-Encoding") or "").lower()
        if te:
            if te != "chunked":
                raise BadInput("unsupported transfer encoding")
            out = bytearray()
            while True:
                line = self.rfile.readline(1024)
                try:
                    size = int(line.split(b";")[0].strip(), 16)
                except ValueError:
                    raise BadInput("bad chunk") from None
                if size == 0:
                    while self.rfile.readline(1024) not in (b"\r\n", b"\n", b""):
                        pass
                    return bytes(out)
                if len(out) + size > MAX_BODY:
                    self.close_connection = True
                    return None
                out += self.rfile.read(size)
                self.rfile.readline(1024)
        try:
            n = int(self.headers.get("Content-Length") or 0)
        except ValueError:
            raise BadInput("bad Content-Length") from None
        if n < 0:
            raise BadInput("bad Content-Length")
        if n > MAX_BODY:
            self.close_connection = True
            return None
        data = self.rfile.read(n)
        if len(data) != n:
            self.close_connection = True
            raise BadInput("short body")
        return data

    def handle_any(self) -> None:
        p = self.plugin
        if self.command != "POST":
            self.close_connection = True  # no body to frame (HEAD); answer and close
        auth = (self.headers.get("Authorization") or "").encode("utf-8", "replace")
        if not hmac.compare_digest(auth, p.token):
            self.refuse(401, "unauthorized")
            return
        if self.headers.get("PayMesh-Plugin-Protocol") != PROTOCOL:
            self.refuse(400, f"protocol {PROTOCOL} expected")
            return
        path = urllib.parse.urlsplit(self.path).path
        name = path[len(PATH_PREFIX):] if path.startswith(PATH_PREFIX) else ""
        if self.command != "POST" or name not in KNOWN_METHODS:
            self.refuse(404, "404 page not found")
            return
        with p.active_lock:
            p.active += 1
        try:
            try:
                raw = self.read_body()
                if raw is None:
                    self.reply(413, b"request body unreadable or too large\n")
                    return
                try:
                    body = json.loads(raw) if raw.strip() else {}
                except ValueError:
                    raise BadInput("the body is not JSON") from None
                body = obj(body, "body")
                result = p.run(name, body)
            except BadInput as e:
                self.reply(400, (f"plugin wire: {e}\n").encode())
                return
            out = json.dumps(result, separators=(",", ":")).encode()
            self.reply(200, out, "application/json")
        finally:
            with p.active_lock:
                p.active -= 1

    do_POST = do_GET = do_PUT = do_DELETE = do_PATCH = do_HEAD = do_OPTIONS = handle_any


class UnixHTTPServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True

    def get_request(self):
        sock, _ = self.socket.accept()
        # BaseHTTPRequestHandler expects a (host, port) client address.
        return sock, ("unix", 0)


def listen(path: str, handler) -> UnixHTTPServer:
    """Binds the Unix socket with mode 0600, replacing a stale socket (never another file)."""
    try:
        st = os.lstat(path)
    except FileNotFoundError:
        pass
    else:
        if not stat.S_ISSOCK(st.st_mode):
            raise SystemExit(f"demopay-plugin: {path} exists and is not a socket")
        os.unlink(path)
    old = os.umask(0o177)
    try:
        srv = UnixHTTPServer(path, handler)
    finally:
        os.umask(old)
    os.chmod(path, 0o600)
    return srv


def main(argv: list[str] | None = None) -> int:
    argv = sys.argv[1:] if argv is None else argv
    sidecar = "--sidecar" in argv
    unknown = [a for a in argv if a != "--sidecar"]
    if unknown:
        log(f"unknown arguments {unknown}; usage: demopay_plugin.py [--sidecar]")
        return 2
    sock_path = os.environ.get(ENV_SOCKET, "")
    token = os.environ.get(ENV_TOKEN, "")
    if not sock_path:
        log(f"{ENV_SOCKET} must be set")
        return 2
    if len(token) < 16:
        log(f"the plugin token ({ENV_TOKEN}) must be set and at least 16 characters long")
        return 2
    with open(MANIFEST_PATH, encoding="utf-8") as f:
        manifest = f.read()
    plugin = Plugin(token, manifest)
    del token
    handler = type("BoundRequestHandler", (RequestHandler,), {"plugin": plugin})
    srv = listen(sock_path, handler)

    stop = threading.Event()
    why = {"reason": ""}

    def shutdown(reason: str) -> None:
        if not why["reason"]:
            why["reason"] = reason
        stop.set()

    signal.signal(signal.SIGTERM, lambda *_: shutdown("SIGTERM"))
    signal.signal(signal.SIGINT, lambda *_: shutdown("SIGINT"))

    if not sidecar and os.environ.get("PAYMESH_PLUGIN_LAUNCHED") == "1":
        # PayMesh launched this process and holds its stdin open: end-of-file means PayMesh is gone.
        # os.read on the descriptor, not sys.stdin: a daemon thread blocked inside the buffered
        # reader holds its lock and makes the interpreter abort at exit.
        def watch_stdin() -> None:
            try:
                while os.read(0, 65536):
                    pass
            except OSError:
                pass
            shutdown("stdin closed")

        threading.Thread(target=watch_stdin, name="stdin-watch", daemon=True).start()

    server_thread = threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.2},
                                     name="serve", daemon=True)
    server_thread.start()
    log(f"listening on {sock_path} (protocol {PROTOCOL}, {CODE} {VERSION})")
    while not stop.wait(0.5):
        pass
    srv.shutdown()
    # Let calls in flight finish; PayMesh sends SIGKILL 5 s after SIGTERM.
    end = time.monotonic() + 4
    while plugin.active and time.monotonic() < end:
        time.sleep(0.05)
    srv.server_close()
    try:
        os.unlink(sock_path)
    except FileNotFoundError:
        pass
    log(f"stopped ({why['reason']})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
