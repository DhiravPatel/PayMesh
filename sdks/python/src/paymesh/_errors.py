"""Typed errors raised by the PayMesh SDK.

Note: ``PermissionError`` and ``ConnectionError`` intentionally shadow the Python builtins
inside the ``paymesh`` namespace (spec 13.1). Refer to them as ``paymesh.PermissionError`` /
``paymesh.ConnectionError``.
"""

from __future__ import annotations

from typing import Any, Dict, Mapping, Optional, Type

IDEMPOTENCY_CODES = frozenset(
    {"idempotency_key_reused", "idempotency_request_in_progress", "idempotency_key_required"}
)


class PayMeshError(Exception):
    """Base class for every error raised by the SDK."""

    def __init__(
        self,
        message: str,
        *,
        type: Optional[str] = None,
        code: Optional[str] = None,
        param: Optional[str] = None,
        request_id: Optional[str] = None,
        retryable: bool = False,
        http_status: Optional[int] = None,
        doc_url: Optional[str] = None,
        provider: Optional[Dict[str, Any]] = None,
        details: Optional[Any] = None,
        http_body: Optional[str] = None,
        json_body: Optional[Any] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> None:
        super().__init__(message)
        self.message = message
        self.type = type
        self.code = code
        self.param = param
        self.request_id = request_id
        self.retryable = retryable
        self.http_status = http_status
        self.doc_url = doc_url
        self.provider = provider
        self.details = details
        self.http_body = http_body
        self.json_body = json_body
        self.headers: Dict[str, str] = dict(headers or {})

    @property
    def status_code(self) -> Optional[int]:
        """Alias of :attr:`http_status`."""
        return self.http_status

    def __str__(self) -> str:
        parts = []
        if self.http_status is not None:
            parts.append("status=%d" % self.http_status)
        if self.code:
            parts.append("code=%s" % self.code)
        if self.param:
            parts.append("param=%s" % self.param)
        if self.request_id:
            parts.append("request_id=%s" % self.request_id)
        if parts:
            return "%s (%s)" % (self.message, ", ".join(parts))
        return self.message

    def __repr__(self) -> str:
        return "%s(message=%r, code=%r, http_status=%r, request_id=%r)" % (
            self.__class__.__name__,
            self.message,
            self.code,
            self.http_status,
            self.request_id,
        )


class InvalidRequestError(PayMeshError):
    """400/404/409/413/422 ``invalid_request_error``: fix the request; never retried."""


class IdempotencyError(InvalidRequestError):
    """Idempotency failures: ``idempotency_key_reused`` (422), ``idempotency_request_in_progress``
    (409, retried automatically with the same key) and ``idempotency_key_required`` (400)."""


class AuthenticationError(PayMeshError):
    """401: bad, expired or revoked API key (``authentication_failed``, ``mfa_required``)."""


class PermissionError(PayMeshError):  # noqa: A001 - spec name
    """403: the key lacks a scope or the user lacks a role."""


class RateLimitError(PayMeshError):
    """429 ``rate_limited``. Retried automatically, honouring ``Retry-After``."""


class PaymentError(PayMeshError):
    """402 ``payment_error`` (for example ``risk_blocked``)."""


class APIError(PayMeshError):
    """5xx ``api_error`` / ``provider_error`` or an unexpected response."""


class ConnectionError(PayMeshError):  # noqa: A001 - spec name
    """Network failure or timeout: no HTTP response was received."""


class SignatureVerificationError(PayMeshError):
    """Webhook signature, timestamp or payload verification failed."""

    def __init__(self, message: str, *, sig_header: Optional[str] = None) -> None:
        super().__init__(message)
        self.sig_header = sig_header


def error_class_for(status: int, type_: Optional[str], code: Optional[str]) -> Type[PayMeshError]:
    """Map an HTTP status and error envelope to the SDK error class."""
    if code in IDEMPOTENCY_CODES:
        return IdempotencyError
    if status == 401 or type_ == "authentication_error":
        return AuthenticationError
    if status == 403 or type_ == "permission_error":
        return PermissionError
    if status == 429 or type_ == "rate_limit_error":
        return RateLimitError
    if status == 402 or type_ == "payment_error":
        return PaymentError
    if status in (400, 404, 409, 413, 422) or type_ == "invalid_request_error":
        return InvalidRequestError
    return APIError
