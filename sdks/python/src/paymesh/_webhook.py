"""Webhook signature verification (spec 07 §7.2.2).

``PayMesh-Signature: v1=<hex HMAC-SHA256(secret, timestamp + "." + raw_body)>`` (several
``v1=`` values separated by ``, `` while a secret is being rotated) and
``PayMesh-Timestamp: <unix seconds>``.
"""

from __future__ import annotations

import hashlib
import hmac
import json
import re
import time
from typing import Dict, List, Optional, Union

from ._errors import SignatureVerificationError
from ._models import CustomerMessagePayload, Event

DEFAULT_TOLERANCE = 300

SIGNATURE_HEADER = "PayMesh-Signature"
TIMESTAMP_HEADER = "PayMesh-Timestamp"
EVENT_ID_HEADER = "PayMesh-Event-Id"

Payload = Union[bytes, bytearray, memoryview, str]

_INT_RE = re.compile(r"\A-?[0-9]{1,15}\Z")


def _to_bytes(value: Payload) -> bytes:
    if isinstance(value, str):
        return value.encode("utf-8")
    return bytes(value)


def _header_str(value: Union[str, bytes, None]) -> str:
    if value is None:
        return ""
    if isinstance(value, (bytes, bytearray)):
        return bytes(value).decode("utf-8", "replace")
    return str(value)


class Webhook:
    """Webhook helpers. All methods are static: ``paymesh.Webhook.construct_event(...)``."""

    DEFAULT_TOLERANCE = DEFAULT_TOLERANCE
    SIGNATURE_HEADER = SIGNATURE_HEADER
    TIMESTAMP_HEADER = TIMESTAMP_HEADER
    EVENT_ID_HEADER = EVENT_ID_HEADER

    @staticmethod
    def parse_signature_header(header: Union[str, bytes, None]) -> List[str]:
        """Return every non-empty ``v1=`` value of a ``PayMesh-Signature`` header."""
        values = []
        for part in _header_str(header).split(","):
            part = part.strip()
            if part.startswith("v1="):
                sig = part[3:].strip()
                if sig:
                    values.append(sig)
        return values

    @staticmethod
    def generate_signature(payload: Payload, secret: str, timestamp: Union[int, str]) -> str:
        """Hex HMAC-SHA256(secret, f"{timestamp}.{payload}")."""
        message = str(timestamp).encode("utf-8") + b"." + _to_bytes(payload)
        return hmac.new(secret.encode("utf-8"), message, hashlib.sha256).hexdigest()

    @staticmethod
    def generate_test_headers(
        payload: Payload,
        secret: Union[str, List[str]],
        timestamp: Optional[int] = None,
        event_id: Optional[str] = None,
    ) -> Dict[str, str]:
        """Headers a PayMesh delivery would carry (for tests). Pass several secrets to simulate
        rotation (one ``v1=`` per secret)."""
        ts = int(time.time()) if timestamp is None else int(timestamp)
        secrets = [secret] if isinstance(secret, str) else list(secret)
        signature = ", ".join("v1=" + Webhook.generate_signature(payload, s, ts) for s in secrets)
        headers = {SIGNATURE_HEADER: signature, TIMESTAMP_HEADER: str(ts)}
        if event_id:
            headers[EVENT_ID_HEADER] = event_id
        return headers

    @staticmethod
    def verify_signature(
        payload: Payload,
        sig_header: Union[str, bytes, None],
        timestamp_header: Union[str, bytes, int, None],
        secret: str,
        tolerance: Optional[int] = DEFAULT_TOLERANCE,
    ) -> None:
        """Raise :class:`SignatureVerificationError` unless the signature is valid and fresh."""
        if not secret:
            raise SignatureVerificationError("Webhook secret is empty")
        sig_text = _header_str(sig_header)
        signatures = Webhook.parse_signature_header(sig_text)
        if not signatures:
            raise SignatureVerificationError(
                "No v1 signatures found in PayMesh-Signature header", sig_header=sig_text
            )

        ts_text = (
            str(timestamp_header)
            if isinstance(timestamp_header, int)
            else _header_str(timestamp_header).strip()
        )
        if not _INT_RE.match(ts_text):
            raise SignatureVerificationError(
                "PayMesh-Timestamp header is missing or not an integer", sig_header=sig_text
            )
        timestamp = int(ts_text)
        if tolerance is not None and abs(int(time.time()) - timestamp) > tolerance:
            raise SignatureVerificationError(
                "Timestamp outside the tolerance zone (%ss)" % tolerance, sig_header=sig_text
            )

        expected = Webhook.generate_signature(payload, secret, ts_text)
        matched = False
        for candidate in signatures:
            # Compare every candidate (no early exit) in constant time.
            if hmac.compare_digest(expected.encode("ascii"), candidate.encode("utf-8", "replace")):
                matched = True
        if not matched:
            raise SignatureVerificationError(
                "No signature matches the expected signature for the payload",
                sig_header=sig_text,
            )

    @staticmethod
    def construct_event(
        payload: Payload,
        sig_header: Union[str, bytes, None],
        timestamp_header: Union[str, bytes, int, None],
        secret: str,
        tolerance: Optional[int] = DEFAULT_TOLERANCE,
    ) -> Event:
        """Verify a webhook delivery and return the parsed :class:`Event`.

        ``payload`` must be the raw request body (bytes as received), not re-serialised JSON.
        Raises :class:`paymesh.SignatureVerificationError` on any failure.
        """
        Webhook.verify_signature(payload, sig_header, timestamp_header, secret, tolerance)
        try:
            data = json.loads(_to_bytes(payload).decode("utf-8"))
        except (ValueError, UnicodeDecodeError) as exc:
            raise SignatureVerificationError("Webhook payload is not valid JSON") from exc
        if not isinstance(data, dict):
            raise SignatureVerificationError("Webhook payload is not a JSON object")
        return Event(data)

    @staticmethod
    def construct_customer_message(
        payload: Payload,
        sig_header: Union[str, bytes, None],
        timestamp_header: Union[str, bytes, int, None],
        secret: str,
        tolerance: Optional[int] = DEFAULT_TOLERANCE,
    ) -> CustomerMessagePayload:
        """Verify a customer message posted to your message endpoint and return its payload.

        Messages are signed exactly like webhooks, with the message endpoint's secret
        (``PayMesh-Event-Id`` carries the message id). Arguments as for :meth:`construct_event`.
        Raises :class:`paymesh.SignatureVerificationError` on any failure.
        """
        Webhook.verify_signature(payload, sig_header, timestamp_header, secret, tolerance)
        try:
            data = json.loads(_to_bytes(payload).decode("utf-8"))
        except (ValueError, UnicodeDecodeError) as exc:
            raise SignatureVerificationError("Message payload is not valid JSON") from exc
        if not isinstance(data, dict):
            raise SignatureVerificationError("Message payload is not a JSON object")
        return CustomerMessagePayload(data)
