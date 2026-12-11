from __future__ import annotations

import hashlib
import hmac
import json
import time

import pytest

import paymesh
from paymesh import SignatureVerificationError, Webhook

SECRET = "whsec_test_secret"
OLD_SECRET = "whsec_old_secret"
EVENT = {
    "id": "evt_1",
    "object": "event",
    "type": "payment.succeeded",
    "api_version": "2026-12-01",
    "created_at": "2026-11-29T07:00:00.000Z",
    "livemode": False,
    "tenant_id": "ten_1",
    "data": {
        "object": {"id": "pay_1", "object": "payment", "order_id": "order_12345", "status": "succeeded"},
        "previous_attributes": {"status": "requires_customer_action"},
    },
    "sequence": 4,
}
RAW = json.dumps(EVENT, separators=(",", ":")).encode()


def _sign(payload: bytes, secret: str, ts: int) -> str:
    return hmac.new(secret.encode(), str(ts).encode() + b"." + payload, hashlib.sha256).hexdigest()


def test_valid_signature_returns_event() -> None:
    ts = int(time.time())
    event = Webhook.construct_event(RAW, "v1=" + _sign(RAW, SECRET, ts), str(ts), SECRET)
    assert isinstance(event, paymesh.Event)
    assert event.id == "evt_1"
    assert event.type == paymesh.EventType.PAYMENT_SUCCEEDED
    assert isinstance(event.data.object, paymesh.Payment)
    assert event.data.object.order_id == "order_12345"
    assert event.data.previous_attributes == {"status": "requires_customer_action"}


def test_str_payload_and_client_alias() -> None:
    ts = int(time.time())
    text = RAW.decode()
    headers = Webhook.generate_test_headers(text, SECRET, ts)
    event = paymesh.Client(api_key="sk_test_x").webhooks.construct_event(
        text, headers["PayMesh-Signature"], headers["PayMesh-Timestamp"], SECRET
    )
    assert event.id == "evt_1"


def test_generate_signature_matches_reference() -> None:
    assert Webhook.generate_signature(RAW, SECRET, 1764399600) == _sign(RAW, SECRET, 1764399600)


def test_tampered_body_rejected() -> None:
    ts = int(time.time())
    sig = "v1=" + _sign(RAW, SECRET, ts)
    tampered = RAW.replace(b"order_12345", b"order_99999")
    with pytest.raises(SignatureVerificationError):
        Webhook.construct_event(tampered, sig, str(ts), SECRET)


def test_tampered_timestamp_rejected() -> None:
    ts = int(time.time())
    sig = "v1=" + _sign(RAW, SECRET, ts)
    with pytest.raises(SignatureVerificationError):
        Webhook.construct_event(RAW, sig, str(ts + 1), SECRET)


def test_wrong_secret_rejected() -> None:
    ts = int(time.time())
    with pytest.raises(SignatureVerificationError):
        Webhook.construct_event(RAW, "v1=" + _sign(RAW, "whsec_other", ts), str(ts), SECRET)


@pytest.mark.parametrize("offset", [301, -301, 3600])
def test_expired_or_future_timestamp_rejected(offset: int) -> None:
    ts = int(time.time()) - offset
    with pytest.raises(SignatureVerificationError, match="tolerance"):
        Webhook.construct_event(RAW, "v1=" + _sign(RAW, SECRET, ts), str(ts), SECRET)


def test_custom_tolerance() -> None:
    ts = int(time.time()) - 400
    sig = "v1=" + _sign(RAW, SECRET, ts)
    assert Webhook.construct_event(RAW, sig, str(ts), SECRET, tolerance=600).id == "evt_1"
    with pytest.raises(SignatureVerificationError):
        Webhook.construct_event(RAW, sig, str(ts), SECRET, tolerance=100)


def test_multiple_v1_during_rotation() -> None:
    ts = int(time.time())
    header = "v1=%s, v1=%s" % (_sign(RAW, SECRET, ts), _sign(RAW, OLD_SECRET, ts))
    # Both the new and the old secret verify.
    assert Webhook.construct_event(RAW, header, str(ts), SECRET).id == "evt_1"
    assert Webhook.construct_event(RAW, header, str(ts), OLD_SECRET).id == "evt_1"
    # Spaces and ordering do not matter; unknown schemes are ignored.
    header2 = "  v0=deadbeef ,v1=%s,   v1=%s  " % (_sign(RAW, OLD_SECRET, ts), _sign(RAW, SECRET, ts))
    assert Webhook.construct_event(RAW, header2, str(ts), SECRET).id == "evt_1"
    assert Webhook.parse_signature_header(header2) == [_sign(RAW, OLD_SECRET, ts), _sign(RAW, SECRET, ts)]


def test_generate_test_headers_with_rotation() -> None:
    ts = int(time.time())
    headers = Webhook.generate_test_headers(RAW, [SECRET, OLD_SECRET], ts, event_id="evt_1")
    assert headers["PayMesh-Signature"].count("v1=") == 2
    assert ", " in headers["PayMesh-Signature"]
    assert headers["PayMesh-Event-Id"] == "evt_1"
    assert Webhook.construct_event(RAW, headers["PayMesh-Signature"], headers["PayMesh-Timestamp"], OLD_SECRET)


@pytest.mark.parametrize("header", ["", None, "v0=abc", "t=123", "v1=", "v1= ,"])
def test_missing_v1_rejected(header) -> None:  # type: ignore[no-untyped-def]
    with pytest.raises(SignatureVerificationError):
        Webhook.construct_event(RAW, header, str(int(time.time())), SECRET)


@pytest.mark.parametrize("ts", ["", None, "abc", "12.5", "1e9", "١٢٣"])
def test_non_numeric_timestamp_rejected(ts) -> None:  # type: ignore[no-untyped-def]
    with pytest.raises(SignatureVerificationError):
        Webhook.construct_event(RAW, "v1=" + _sign(RAW, SECRET, 0), ts, SECRET)


def test_invalid_json_rejected_even_if_signed() -> None:
    ts = int(time.time())
    body = b"not json"
    with pytest.raises(SignatureVerificationError):
        Webhook.construct_event(body, "v1=" + _sign(body, SECRET, ts), str(ts), SECRET)


def test_bytes_headers_accepted() -> None:
    ts = int(time.time())
    sig = ("v1=" + _sign(RAW, SECRET, ts)).encode()
    assert Webhook.construct_event(bytearray(RAW), sig, str(ts).encode(), SECRET).id == "evt_1"


MESSAGE = json.dumps(
    {
        "id": "msg_1",
        "object": "customer_message",
        "kind": "payment_link",
        "channel": "sms",
        "to": "+919800000000",
        "text": "Pay 250.00 to Acme: https://pay.example/l/1",
        "template": "payment_link",
        "variables": {"merchant": "Acme", "amount": "250.00", "url": "https://pay.example/l/1"},
        "object_type": "payment_link",
        "object_id": "plink_1",
        "livemode": False,
        "created_at": "2026-12-01T07:00:00Z",
    },
    separators=(",", ":"),
).encode()


def test_customer_message_with_a_valid_signature() -> None:
    ts = int(time.time())
    headers = Webhook.generate_test_headers(MESSAGE, SECRET, ts, event_id="msg_1")
    m = Webhook.construct_customer_message(MESSAGE, headers["PayMesh-Signature"], headers["PayMesh-Timestamp"], SECRET)
    assert isinstance(m, paymesh.CustomerMessagePayload)
    assert m.id == "msg_1" and m.channel == "sms" and m.to == "+919800000000"
    assert m.variables["amount"] == "250.00"


def test_customer_message_with_a_wrong_signature_is_rejected() -> None:
    ts = int(time.time())
    with pytest.raises(SignatureVerificationError):
        Webhook.construct_customer_message(MESSAGE, "v1=" + _sign(MESSAGE, "whsec_other", ts), str(ts), SECRET)
    with pytest.raises(SignatureVerificationError):
        Webhook.construct_customer_message(MESSAGE + b" ", "v1=" + _sign(MESSAGE, SECRET, ts), str(ts), SECRET)
