#!/usr/bin/env python3
"""Tests of the DemoPay example plugin, standard library only.

    python3 -I adapters/plugin/examples/demopay/test_demopay.py     (from anywhere)

They start the mock provider and the plugin as separate processes, as PayMesh would (a pipe on
the plugin's stdin, the socket and token in its environment), and talk to the plugin over its
Unix socket with the plugin protocol.
"""

from __future__ import annotations

import base64
import hashlib
import hmac
import http.client
import json
import os
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
if HERE not in sys.path:  # python -I does not put the script's directory on sys.path
    sys.path.insert(0, HERE)
sys.dont_write_bytecode = True  # leave no __pycache__ in the source tree

import demopay_plugin  # noqa: E402 - for its pure helpers; importing must have no side effects

PLUGIN = os.path.join(HERE, "demopay_plugin.py")
PROVIDER = os.path.join(HERE, "demopay_provider.py")
MANIFEST = os.path.join(HERE, "manifest.yaml")

API_KEY = "dp_test_" + secrets.token_hex(12)
WEBHOOK_SECRET = "whsec_" + secrets.token_hex(12)
TOKEN = secrets.token_hex(20)

OPTIONAL = ["Capture", "Void", "CancelPending", "CreateMandate", "GetMandate", "ExecuteMandate",
            "RevokeMandate", "ListSettlements", "ListSettlementItems", "ListTransactions", "GetDispute",
            "SubmitEvidence", "AcceptDispute", "ListDisputes", "RemoveMethod", "Probe"]


def rfc3339(t: datetime) -> str:
    return t.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def utcnow() -> datetime:
    return datetime.now(timezone.utc)


def clean_env(**extra) -> dict:
    """The environment PayMesh gives a launched plugin: no proxy here, so the plugin reaches the
    mock directly."""
    env = {k: os.environ[k] for k in ("PATH", "HOME", "LANG", "LC_ALL", "TZ") if k in os.environ}
    env.update(extra)
    return env


class UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, path: str, timeout: float = 30):
        super().__init__("plugin", timeout=timeout)
        self.unix_path = path

    def connect(self):
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.settimeout(self.timeout)
        s.connect(self.unix_path)
        self.sock = s


class Webhooks:
    """A local receiver standing in for PayMesh's inbound webhook endpoint."""

    def __init__(self):
        self.got: list[dict] = []
        self.cond = threading.Condition()
        outer = self

        class H(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *a):
                pass

            def do_POST(self):
                n = int(self.headers.get("Content-Length") or 0)
                body = self.rfile.read(n)
                headers: dict[str, list[str]] = {}
                for k, v in self.headers.items():
                    # Go's http.Header canonical form: Demopay-Signature
                    headers.setdefault("-".join(p.capitalize() for p in k.split("-")), []).append(v)
                with outer.cond:
                    outer.got.append({"path": self.path, "headers": headers, "body": body})
                    outer.cond.notify_all()
                self.send_response(200)
                self.send_header("Content-Length", "0")
                self.end_headers()

        self.srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.srv.daemon_threads = True
        self.url = f"http://127.0.0.1:{self.srv.server_address[1]}/hooks/demopay/conn_test"
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def for_order(self, oid: str, timeout: float = 5) -> dict:
        end = time.monotonic() + timeout
        with self.cond:
            while True:
                for d in self.got:
                    if json.loads(d["body"])["data"]["order"]["id"] == oid:
                        return d
                left = end - time.monotonic()
                if left <= 0:
                    raise AssertionError(f"no webhook for {oid}")
                self.cond.wait(left)


def start_plugin(sock_dir: str, token: str = TOKEN, name: str = "p.sock", stderr=None) -> tuple[subprocess.Popen, str]:
    sock = os.path.join(sock_dir, name)
    proc = subprocess.Popen([sys.executable, "-I", PLUGIN], stdin=subprocess.PIPE,
                            stdout=subprocess.DEVNULL, stderr=stderr or subprocess.DEVNULL,
                            env=clean_env(PAYMESH_PLUGIN_SOCKET=sock, PAYMESH_PLUGIN_TOKEN=token,
                                          PAYMESH_PLUGIN_LAUNCHED="1"))
    end = time.monotonic() + 10
    while True:  # until it accepts connections (a stale socket file may exist before it binds)
        if proc.poll() is not None:
            return proc, sock
        try:
            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as s:
                s.connect(sock)
            return proc, sock
        except OSError:
            pass
        if time.monotonic() > end:
            proc.kill()
            raise AssertionError("the plugin did not listen within 10 s")
        time.sleep(0.02)


# ---- module fixture: one provider, one plugin, one webhook receiver ----

ENV: dict = {}


def setUpModule():
    tmp = tempfile.mkdtemp(prefix="dpt-", dir="/tmp")  # macOS socket paths must stay < 104 bytes
    ENV["tmp"] = tmp
    prov = subprocess.Popen([sys.executable, "-I", PROVIDER, "--port", "0", "--api-key", API_KEY,
                             "--webhook-secret", WEBHOOK_SECRET],
                            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, env=clean_env(), text=True)
    line = prov.stdout.readline().strip()
    if not line.startswith("listening "):
        prov.kill()
        raise RuntimeError(f"provider did not start: {line!r}")
    ENV["provider"], ENV["provider_url"] = prov, line.split()[1]
    ENV["webhooks"] = Webhooks()
    ENV["stderr_path"] = os.path.join(tmp, "plugin.stderr")
    ENV["stderr"] = open(ENV["stderr_path"], "wb")
    ENV["plugin"], ENV["sock"] = start_plugin(tmp, stderr=ENV["stderr"])


def tearDownModule():
    for key in ("plugin", "provider"):
        p = ENV.get(key)
        if p and p.poll() is None:
            p.kill()
            p.wait()
    if ENV.get("provider") and ENV["provider"].stdout:
        ENV["provider"].stdout.close()
    if ENV.get("plugin") and ENV["plugin"].stdin:
        try:
            ENV["plugin"].stdin.close()
        except OSError:
            pass
    if ENV.get("stderr"):
        ENV["stderr"].close()
    if ENV.get("webhooks"):
        ENV["webhooks"].srv.shutdown()
        ENV["webhooks"].srv.server_close()
    shutil.rmtree(ENV.get("tmp", ""), ignore_errors=True)


# ---- helpers ----


def raw_call(method: str, body=b"{}", *, token: str | None = TOKEN, protocol: str | None = "2",
             verb: str = "POST", path: str | None = None, sock: str | None = None,
             conn: UnixHTTPConnection | None = None) -> tuple[int, bytes]:
    c = conn or UnixHTTPConnection(sock or ENV["sock"])
    headers = {"Content-Type": "application/json"}
    if token is not None:
        headers["Authorization"] = "Bearer " + token
    if protocol is not None:
        headers["PayMesh-Plugin-Protocol"] = protocol
    if isinstance(body, (dict, list)):
        body = json.dumps(body).encode()
    c.request(verb, path or "/paymesh.adapter.v2/" + method, body=body, headers=headers)
    r = c.getresponse()
    data = r.read()
    if conn is None:
        c.close()
    return r.status, data


def connection(**over) -> dict:
    c = {"id": "conn_test", "tenant_id": "ten_test", "environment": "test",
         "settings": {"base_url": ENV["provider_url"]}, "notify_url": ENV["webhooks"].url,
         "credentials": {"api_key": API_KEY, "webhook_secret": WEBHOOK_SECRET}, "now": rfc3339(utcnow())}
    c.update(over)
    return c


def call(method: str, request: dict | None = None, *, deadline_s: float = 10, **conn_over) -> dict:
    body = {"connection": connection(**conn_over), "request": request or {},
            "deadline": rfc3339(utcnow() + timedelta(seconds=deadline_s))}
    status, data = raw_call(method, body)
    if status != 200:
        raise AssertionError(f"{method}: HTTP {status}: {data[:200]!r}")
    out = json.loads(data)
    assert ("result" in out) != ("error" in out), out
    return out


def provider_post(path: str, body: dict) -> dict:
    host, port = ENV["provider_url"].removeprefix("http://").split(":")
    c = http.client.HTTPConnection(host, int(port), timeout=10)
    c.request("POST", path, body=json.dumps(body), headers={"Authorization": "Bearer " + API_KEY,
                                                             "Content-Type": "application/json"})
    r = c.getresponse()
    data = json.loads(r.read())
    c.close()
    if r.status != 200:
        raise AssertionError(f"provider {path}: {r.status} {data}")
    return data


def inject(fault: str, **kw) -> None:
    provider_post("/v1/_faults", {"next": fault, **kw})


def new_ref(prefix: str = "att") -> str:
    return f"{prefix}_{secrets.token_hex(8)}"


def payment_request(ref: str | None = None, amount: int = 49900, method: dict | None = None, **over) -> dict:
    ref = ref or new_ref()
    r = {"operation_id": "op_" + ref, "attempt_id": ref, "provider_reference": ref,
         "idempotency_key": "idem_" + ref, "amount": {"amount": amount, "currency": "INR"},
         "method": method or {"type": "card"}, "capture_method": "automatic",
         "description": "Order 1001", "return_url": "https://pay.example/return/" + ref,
         "notify_url": ENV["webhooks"].url}
    r.update(over)
    return r


def sign(body: bytes, t: int, secret: str = WEBHOOK_SECRET) -> str:
    return hmac.new(secret.encode(), str(t).encode() + b"." + body, hashlib.sha256).hexdigest()


def webhook_input(body: bytes, headers: dict, received: datetime | None = None) -> dict:
    return {"raw_body": base64.b64encode(body).decode(), "headers": headers,
            "received_at": rfc3339(received or utcnow())}


def assert_error(tc: unittest.TestCase, out: dict, cls: str, reach: str, **fields) -> dict:
    tc.assertIn("error", out, out)
    e = out["error"]
    tc.assertEqual(e.get("class"), cls, e)
    tc.assertEqual(e.get("reached_provider"), reach, e)
    for k, v in fields.items():
        tc.assertEqual(e.get(k), v, f"{k}: {e}")
    return e


# ---- tests ----


class HelperTest(unittest.TestCase):
    def test_parse_time_accepts_go_times(self):
        t = demopay_plugin.parse_time("2027-01-02T03:04:05.123456789Z")
        self.assertEqual(t, datetime(2027, 1, 2, 3, 4, 5, 123456, tzinfo=timezone.utc))
        self.assertEqual(demopay_plugin.parse_time("2027-01-02T08:34:05+05:30"),
                         datetime(2027, 1, 2, 3, 4, 5, tzinfo=timezone.utc))
        self.assertIsNone(demopay_plugin.parse_time("yesterday"))
        self.assertEqual(demopay_plugin.fmt_time(t), "2027-01-02T03:04:05.123Z")

    def test_prune_leaves_out_zero_values(self):
        self.assertEqual(demopay_plugin.prune({"a": "", "b": 0, "c": False, "d": None, "e": {}, "f": [0], "g": {"h": 0}}),
                         {"e": {}, "f": [0], "g": {}})

    def test_retry_after(self):
        self.assertEqual(demopay_plugin.parse_retry_after("3"), 3000)
        self.assertEqual(demopay_plugin.parse_retry_after("999999999"), 24 * 3600 * 1000)
        self.assertEqual(demopay_plugin.parse_retry_after("soon"), 0)


class TransportTest(unittest.TestCase):
    def test_wrong_or_missing_token_is_401(self):
        for token in (None, "wrong-token-wrong-token", TOKEN[:-1], TOKEN + "x"):
            status, _ = raw_call("GetInfo", token=token)
            self.assertEqual(status, 401, token)

    def test_other_protocol_is_400(self):
        for proto in (None, "1", "3", ""):
            status, _ = raw_call("GetInfo", protocol=proto)
            self.assertEqual(status, 400, proto)

    def test_unknown_method_or_verb_is_404(self):
        self.assertEqual(raw_call("NoSuchMethod")[0], 404)
        self.assertEqual(raw_call("", path="/paymesh.adapter.v1/GetInfo")[0], 404)
        self.assertEqual(raw_call("", path="/")[0], 404)
        self.assertEqual(raw_call("GetInfo", verb="GET", body=None)[0], 404)

    def test_unreadable_body_is_400(self):
        self.assertEqual(raw_call("CreatePayment", body=b"{not json")[0], 400)
        self.assertEqual(raw_call("CreatePayment", body=b"[1,2]")[0], 400)
        self.assertEqual(raw_call("CreatePayment", body={"connection": "x"})[0], 400)
        bad_b64 = {"connection": connection(), "request": {"raw_body": "%%%"}}
        self.assertEqual(raw_call("VerifyWebhook", body=bad_b64)[0], 400)

    def test_keep_alive(self):
        c = UnixHTTPConnection(ENV["sock"])
        try:
            for _ in range(3):
                status, data = raw_call("Health", conn=c)
                self.assertEqual((status, json.loads(data)), (200, {"result": {}}))
            self.assertEqual(raw_call("Nope", conn=c)[0], 404)  # a refusal keeps the connection
            self.assertEqual(raw_call("Health", conn=c)[0], 200)
        finally:
            c.close()

    def test_socket_is_private(self):
        self.assertEqual(os.stat(ENV["sock"]).st_mode & 0o777, 0o600)


class HandshakeTest(unittest.TestCase):
    def test_get_info(self):
        status, data = raw_call("GetInfo")
        self.assertEqual(status, 200)
        res = json.loads(data)["result"]
        with open(MANIFEST, encoding="utf-8") as f:
            self.assertEqual(res["manifest"], f.read())
        self.assertEqual(res.get("implements", []), [])

    def test_health(self):
        status, data = raw_call("Health")
        self.assertEqual((status, json.loads(data)), (200, {"result": {}}))

    def test_capabilities(self):
        caps = call("GetCapabilities")["result"]
        self.assertEqual({(m["type"], tuple(m["flows"])) for m in caps["methods"]},
                         {("card", ("hosted",)), ("upi", ("intent",))})
        for m in caps["methods"]:
            self.assertEqual(m["verified"], "experimental")
        self.assertEqual(caps["currencies"], ["INR"])
        # implements is empty: nothing that needs an optional interface may be declared.
        for k in ("manual_capture", "partial_capture", "void", "cancel_pending", "three_ds", "save_method"):
            self.assertFalse(caps["payment"].get(k), k)
        for k in ("mandates", "settlement", "disputes"):
            self.assertNotIn(k, caps)
        self.assertEqual(caps["payment"]["provider_reference_max_len"], 40)
        self.assertEqual(caps["refund"], {"supported": True, "partial": True, "multiple": True, "status_inquiry": True})
        w = caps["webhooks"]
        self.assertEqual((w["supported"], w["signature_scheme"], w["has_event_id"], w["has_timestamp"], w["replay_window_ms"]),
                         (True, "hmac-sha256", True, True, 300000))
        i = caps["idempotency"]
        self.assertEqual((i["create_payment"], i["create_refund"], i["key_header"]), ("strong", "strong", "Idempotency-Key"))
        self.assertTrue(caps["status"]["by_provider_reference"] and caps["status"]["by_provider_id"])

    def test_unsupported_methods(self):
        for m in OPTIONAL:
            out = call(m, {"operation_id": "op_x"})
            assert_error(self, out, "unsupported", "no", not_processed=True)


class CredentialsTest(unittest.TestCase):
    def test_validate_ok(self):
        self.assertEqual(call("ValidateCredentials"), {"result": {}})

    def test_validate_wrong_key(self):
        out = call("ValidateCredentials", credentials={"api_key": "dp_test_wrong"})
        assert_error(self, out, "authentication", "yes", not_processed=True, provider_http_status=401,
                     provider_code="unauthorized")

    def test_missing_key_is_not_sent(self):
        out = call("CreatePayment", payment_request(), credentials={})
        assert_error(self, out, "authentication", "no", not_processed=True)


class PaymentTest(unittest.TestCase):
    def test_create_redirect_and_idempotent_resend(self):
        req = payment_request()
        first = call("CreatePayment", req)["result"]
        self.assertEqual(first["state"], "requires_action")
        self.assertEqual(first["source"], "sync_response")
        self.assertEqual(first["provider_status_raw"], "created")
        oid = first["provider_order_id"]
        self.assertTrue(oid.startswith("ord_"))
        self.assertEqual(first["next_action"], {"type": "redirect", "redirect": {
            "url": f"{ENV['provider_url']}/checkout/{oid}", "method": "GET"}})
        self.assertIsNotNone(demopay_plugin.parse_time(first["observed_at"]))
        # Same key, same body: the provider returns the same order.
        self.assertEqual(call("CreatePayment", req)["result"]["provider_order_id"], oid)
        # Another key with the same reference: a duplicate the plugin resolves by reference.
        again = dict(req, idempotency_key="idem_other_" + req["provider_reference"])
        self.assertEqual(call("CreatePayment", again)["result"]["provider_order_id"], oid)
        # The same reference for another amount is not this payment.
        other = dict(again, idempotency_key="idem_third", amount={"amount": 100, "currency": "INR"})
        assert_error(self, call("CreatePayment", other), "bad_request", "maybe", provider_code="duplicate_reference")

    def test_upi_intent(self):
        res = call("CreatePayment", payment_request(method={"type": "upi", "upi": {"flow": "intent"}}))["result"]
        self.assertEqual(res["state"], "requires_action")
        self.assertEqual(res["next_action"]["type"], "upi_intent")
        self.assertTrue(res["next_action"]["upi_intent"]["intent_url"].startswith("upi://pay?"))

    def test_refused_before_sending(self):
        cases = [
            (payment_request(method={"type": "card", "card": {"token": "tok_1"}}), "unsupported"),
            (payment_request(method={"type": "netbanking", "netbanking": {"bank_code": "HDFC"}}), "unsupported"),
            (payment_request(ref="bad ref!"), "bad_request"),
            (payment_request(ref="x" * 41), "bad_request"),
            (payment_request(amount=0), "bad_request"),
            (dict(payment_request(), amount={"amount": 100, "currency": "USD"}), "bad_request"),
            (payment_request(return_url=""), "bad_request"),
        ]
        for req, cls in cases:
            assert_error(self, call("CreatePayment", req), cls, "no", not_processed=True)

    def test_get_payment_unknown_is_not_found(self):
        res = call("GetPayment", {"provider_order_id": "ord_missing"})["result"]
        self.assertEqual((res["state"], res["not_found"], res["source"]), ("unknown", True, "status_inquiry"))
        res = call("GetPayment", {"provider_reference": new_ref()})["result"]
        self.assertTrue(res["not_found"])
        assert_error(self, call("GetPayment", {}), "bad_request", "no", not_processed=True)

    def test_paid_webhook_and_refunds(self):
        req = payment_request(amount=49900)
        oid = call("CreatePayment", req)["result"]["provider_order_id"]
        sim = provider_post(f"/v1/orders/{oid}/simulate", {"outcome": "paid"})
        self.assertEqual(sim["webhook_status"], 200)
        hook = ENV["webhooks"].for_order(oid)
        self.assertIn("Demopay-Signature", hook["headers"])

        # VerifyWebhook: valid.
        v = call("VerifyWebhook", webhook_input(hook["body"], hook["headers"]))["result"]
        event = json.loads(hook["body"])
        self.assertEqual(v["dedupe_key"], event["id"])
        self.assertEqual(v["provider_event_id"], event["id"])
        self.assertEqual(v["event_type"], "order.paid")
        self.assertEqual(base64.b64decode(v["raw_body"]), hook["body"])
        self.assertEqual(v["headers"], hook["headers"])
        t = int(hook["headers"]["Demopay-Signature"][0].split(",")[0].removeprefix("t="))
        self.assertEqual(demopay_plugin.parse_time(v["timestamp"]), datetime.fromtimestamp(t, timezone.utc))
        # Header names are matched case-insensitively.
        lower = {"demopay-signature": hook["headers"]["Demopay-Signature"]}
        self.assertIn("result", call("VerifyWebhook", webhook_input(hook["body"], lower)))

        # ParseWebhook.
        obs = call("ParseWebhook", v)["result"]["observations"]
        self.assertEqual(len(obs), 1)
        o = obs[0]
        self.assertEqual((o["kind"], o["event_type"]), ("payment", "order.paid"))
        p = o["payment"]
        self.assertEqual((p["state"], p["source"], p["amount_captured"], p["amount_authorized"], p["provider_order_id"]),
                         ("succeeded", "webhook", 49900, 49900, oid))
        self.assertEqual(o["payment_ref"]["provider_reference"], req["provider_reference"])
        self.assertEqual(o["payment_ref"]["provider_order_id"], oid)

        # GetPayment by id and by reference.
        for ref in ({"provider_order_id": oid}, {"provider_reference": req["provider_reference"]}):
            g = call("GetPayment", ref)["result"]
            self.assertEqual((g["state"], g["source"], g["amount_captured"]), ("succeeded", "status_inquiry", 49900))

        # Refunds: two partial ones, then one too many.
        payment = {"provider_reference": req["provider_reference"], "provider_order_id": oid,
                   "provider_payment_id": oid, "amount": {"amount": 49900, "currency": "INR"}}

        def refund(amount: int, rref: str) -> dict:
            return {"operation_id": "op_" + rref, "refund_id": rref, "provider_reference": rref,
                    "idempotency_key": "idem_" + rref, "payment": payment,
                    "amount": {"amount": amount, "currency": "INR"},
                    "payment_amount": {"amount": 49900, "currency": "INR"}, "speed": "normal"}

        r1 = refund(30000, new_ref("rf"))
        first = call("CreateRefund", r1)["result"]
        self.assertEqual((first["state"], first["source"], first["amount"]),
                         ("succeeded", "sync_response", {"amount": 30000, "currency": "INR"}))
        self.assertTrue(first["provider_refund_id"].startswith("rfd_"))
        self.assertEqual(call("CreateRefund", r1)["result"]["provider_refund_id"], first["provider_refund_id"])
        second = call("CreateRefund", refund(10000, new_ref("rf")))["result"]
        self.assertEqual(second["state"], "succeeded")
        assert_error(self, call("CreateRefund", refund(20000, new_ref("rf"))), "bad_request", "yes",
                     not_processed=True, provider_code="amount_exceeds_paid", provider_http_status=422)

        # GetRefund by id and by reference, and an unknown one.
        for ref in ({"provider_refund_id": first["provider_refund_id"]}, {"provider_reference": r1["provider_reference"]}):
            g = call("GetRefund", ref)["result"]
            self.assertEqual((g["state"], g["source"], g["provider_refund_id"]),
                             ("succeeded", "status_inquiry", first["provider_refund_id"]))
        g = call("GetRefund", {"provider_refund_id": "rfd_missing"})["result"]
        self.assertEqual((g["state"], g["not_found"]), ("unknown", True))

    def test_failed_payment(self):
        req = payment_request()
        oid = call("CreatePayment", req)["result"]["provider_order_id"]
        provider_post(f"/v1/orders/{oid}/simulate", {"outcome": "failed"})
        hook = ENV["webhooks"].for_order(oid)
        v = call("VerifyWebhook", webhook_input(hook["body"], hook["headers"]))["result"]
        o = call("ParseWebhook", v)["result"]["observations"][0]
        self.assertEqual(o["event_type"], "order.failed")
        p = o["payment"]
        self.assertEqual(p["state"], "failed")
        self.assertEqual((p["failure"]["code"], p["failure"]["category"], p["failure"]["provider_code"]),
                         ("card_declined", "declined", "card_declined"))
        self.assertNotIn("amount_captured", p)
        g = call("GetPayment", {"provider_order_id": oid})["result"]
        self.assertEqual((g["state"], g["failure"]["code"]), ("failed", "card_declined"))
        rref = new_ref("rf")
        out = call("CreateRefund", {"operation_id": "op_" + rref, "provider_reference": rref,
                                    "payment": {"provider_order_id": oid}, "amount": {"amount": 100, "currency": "INR"}})
        assert_error(self, out, "bad_request", "yes", not_processed=True, provider_code="order_not_paid")


class WebhookTest(unittest.TestCase):
    def body(self, etype: str = "order.paid") -> bytes:
        order = {"id": "ord_hook", "reference": "att_hook", "amount": 500, "currency": "INR",
                 "status": "paid", "updated_at": rfc3339(utcnow())}
        return json.dumps({"id": "evt_" + secrets.token_hex(4), "type": etype, "created_at": rfc3339(utcnow()),
                           "data": {"order": order}}).encode()

    def headers(self, body: bytes, t: int | None = None, secret: str = WEBHOOK_SECRET) -> dict:
        t = int(time.time()) if t is None else t
        return {"Demopay-Signature": [f"t={t},v1={sign(body, t, secret)}"]}

    def test_valid(self):
        b = self.body()
        self.assertIn("result", call("VerifyWebhook", webhook_input(b, self.headers(b))))

    def test_tampered_body(self):
        b = self.body()
        h = self.headers(b)
        out = call("VerifyWebhook", webhook_input(b.replace(b"500", b"900"), h))
        assert_error(self, out, "protocol", "no", webhook="invalid_signature")

    def test_wrong_secret(self):
        b = self.body()
        out = call("VerifyWebhook", webhook_input(b, self.headers(b, secret="whsec_other")))
        assert_error(self, out, "protocol", "no", webhook="invalid_signature")

    def test_missing_or_malformed_header(self):
        b = self.body()
        for h in ({}, {"Demopay-Signature": ["garbage"]}, {"Demopay-Signature": ["t=1"]},
                  {"Demopay-Signature": ["v1=00"]}):
            assert_error(self, call("VerifyWebhook", webhook_input(b, h)), "protocol", "no", webhook="invalid_signature")

    def test_old_timestamp(self):
        b = self.body()
        old = int(time.time()) - 600
        out = call("VerifyWebhook", webhook_input(b, self.headers(b, t=old)))
        assert_error(self, out, "protocol", "no", webhook="replay_window")
        # Counted from the receive time PayMesh gives, not from the plugin's clock.
        ok = call("VerifyWebhook", webhook_input(b, self.headers(b, t=old), received=utcnow() - timedelta(seconds=590)))
        self.assertIn("result", ok)

    def test_missing_secret(self):
        b = self.body()
        out = call("VerifyWebhook", webhook_input(b, self.headers(b)), credentials={"api_key": API_KEY})
        assert_error(self, out, "protocol", "no", webhook="missing_secret")

    def test_unknown_event_is_ignored(self):
        b = self.body("order.weird")
        v = call("VerifyWebhook", webhook_input(b, self.headers(b)))["result"]
        obs = call("ParseWebhook", v)["result"]["observations"]
        self.assertEqual(obs, [{"event_type": "order.weird", "ignored": True}])
        junk = call("ParseWebhook", {"raw_body": base64.b64encode(b"not json").decode()})["result"]["observations"]
        self.assertTrue(junk[0]["ignored"])


class ProviderFailureTest(unittest.TestCase):
    def test_500_is_provider_unavailable(self):
        inject("500")
        out = call("CreatePayment", payment_request())
        assert_error(self, out, "provider_unavailable", "maybe", provider_http_status=500, retryable_same_op=True)
        self.assertFalse(out["error"].get("not_processed"))

    def test_429_is_rate_limited(self):
        inject("429")
        out = call("GetPayment", {"provider_order_id": "ord_x"})
        assert_error(self, out, "rate_limited", "yes", not_processed=True, retry_after_ms=2000, provider_http_status=429)

    def test_unparseable_2xx_is_protocol_maybe(self):
        inject("garbage")
        out = call("CreatePayment", payment_request())
        assert_error(self, out, "protocol", "maybe", provider_http_status=200)

    def test_timeout_respects_deadline(self):
        inject("timeout", seconds=8)
        started = time.monotonic()
        out = call("CreatePayment", payment_request(), deadline_s=1.5)
        elapsed = time.monotonic() - started
        assert_error(self, out, "timeout", "maybe")
        self.assertLess(elapsed, 4, "the plugin must give up by the call's deadline")

    def test_provider_down_is_connect_no(self):
        s = socket.socket()
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
        s.close()  # nothing listens there now
        out = call("CreatePayment", payment_request(), settings={"base_url": f"http://127.0.0.1:{port}"})
        assert_error(self, out, "connect", "no")

    def test_unresolvable_host_is_connect_no(self):
        out = call("ValidateCredentials", settings={"base_url": "http://demopay.invalid"})
        assert_error(self, out, "connect", "no")

    def test_live_ignores_base_url(self):
        # A live connection never uses base_url; the live host does not exist, so it cannot connect.
        out = call("ValidateCredentials", environment="live")
        assert_error(self, out, "connect", "no")


class LifecycleTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix="dpl-", dir="/tmp")
        self.err = open(os.path.join(self.dir, "stderr"), "wb")

    def tearDown(self):
        self.err.close()
        shutil.rmtree(self.dir, ignore_errors=True)

    def stderr(self) -> bytes:
        self.err.flush()
        with open(os.path.join(self.dir, "stderr"), "rb") as f:
            return f.read()

    def test_exits_when_stdin_closes(self):
        proc, sock = start_plugin(self.dir, stderr=self.err)
        self.assertEqual(raw_call("Health", sock=sock)[0], 200)
        proc.stdin.close()
        self.assertEqual(proc.wait(timeout=5), 0)
        self.assertFalse(os.path.exists(sock), "the socket is removed on exit")
        self.assertIn(b"stdin closed", self.stderr())

    def test_exits_on_sigterm(self):
        proc, sock = start_plugin(self.dir, stderr=self.err)
        self.assertEqual(raw_call("Health", sock=sock)[0], 200)
        proc.send_signal(signal.SIGTERM)
        self.assertEqual(proc.wait(timeout=5), 0)
        proc.stdin.close()
        self.assertIn(b"SIGTERM", self.stderr())

    def test_replaces_stale_socket(self):
        stale = os.path.join(self.dir, "p.sock")
        s = socket.socket(socket.AF_UNIX)
        s.bind(stale)
        s.close()  # leaves the file behind, as a crashed plugin would
        proc, sock = start_plugin(self.dir, stderr=self.err)
        try:
            self.assertEqual(raw_call("Health", sock=sock)[0], 200)
        finally:
            proc.stdin.close()
            proc.wait(timeout=5)

    def test_refuses_short_token(self):
        proc, _ = start_plugin(self.dir, token="short", stderr=self.err)
        self.assertNotEqual(proc.wait(timeout=5), 0)
        proc.stdin.close()
        self.assertIn(b"at least 16 characters", self.stderr())


class ZZLogTest(unittest.TestCase):
    """Runs last (unittest sorts classes by name): scans everything the plugin logged."""

    def test_stderr_has_no_secrets(self):
        ENV["stderr"].flush()
        with open(ENV["stderr_path"], "rb") as f:
            log = f.read()
        self.assertIn(b"method=CreatePayment connection=conn_test outcome=ok", log)
        for secret in (API_KEY, WEBHOOK_SECRET, TOKEN, "dp_test_wrong"):
            self.assertNotIn(secret.encode(), log, "a credential or the token reached the plugin's log")


if __name__ == "__main__":
    unittest.main(verbosity=2)
