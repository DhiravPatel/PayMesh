"""Transport-independent request building, retry policy and response handling.

Shared by :class:`paymesh.Client` (sync) and :class:`paymesh.AsyncClient` (async).
"""

from __future__ import annotations

import email.utils
import json
import keyword
import os
import random
import uuid
from datetime import date, datetime, timezone
from typing import Any, Callable, Dict, List, Mapping, Optional, Tuple, Type
from urllib.parse import quote, urlsplit

import httpx

from . import _errors as errors
from ._models import PayMeshObject, construct_object
from ._version import __version__

DEFAULT_BASE_URL = "http://localhost:8080"
DEFAULT_API_VERSION = "2026-12-01"
DEFAULT_MAX_RETRIES = 2
DEFAULT_READ_TIMEOUT = 10.0
DEFAULT_WRITE_TIMEOUT = 30.0
MAX_RETRY_AFTER = 60.0
BACKOFF_BASE = 0.5
BACKOFF_CAP = 8.0

OPTION_KEYS = frozenset(
    {"idempotency_key", "paymesh_version", "timeout", "tenant", "extra_headers", "max_retries"}
)
MUTATING_METHODS = frozenset({"POST", "PUT", "PATCH", "DELETE"})
BODY_METHODS = frozenset({"POST", "PUT", "PATCH"})

# Network failures that are safe to retry (the Idempotency-Key makes replays safe).
RETRYABLE_TRANSPORT_ERRORS: Tuple[Type[Exception], ...] = (
    httpx.TimeoutException,
    httpx.NetworkError,
    httpx.RemoteProtocolError,
)


def path_param(value: str) -> str:
    """URL-encode one path segment ("/" too). "." and ".." are refused: they would change the path."""
    if not isinstance(value, str) or not value:
        raise ValueError("path parameters must be non-empty strings, got %r" % (value,))
    if value in (".", ".."):
        raise ValueError("path parameters must not be %r" % (value,))
    return quote(value, safe="")


_LOCAL_HOSTS = frozenset({"localhost", "127.0.0.1", "::1"})


def check_base_url(url: str, allow_insecure_http: bool) -> None:
    """Refuse plain http:// for a remote host unless ``allow_insecure_http`` is set."""
    try:
        parsed = urlsplit(url)
        scheme, host = parsed.scheme, parsed.hostname
    except ValueError:
        scheme, host = "", None
    if scheme not in ("http", "https") or not host:
        raise ValueError("invalid base_url %r" % (url,))
    if scheme == "http" and not allow_insecure_http and host not in _LOCAL_HOSTS:
        raise ValueError(
            "base_url %r uses plain http for a remote host; use https "
            "(or allow_insecure_http=True)" % (url,)
        )


def _wire_key(key: str) -> str:
    # ``from_`` -> ``from`` (Python keywords cannot be keyword arguments).
    if key.endswith("_") and keyword.iskeyword(key[:-1]):
        return key[:-1]
    return key


class _Null:
    """Sent as JSON ``null``, for a field the request clears (``None`` values are left out)."""

    def __repr__(self) -> str:
        return "NULL"


NULL: Any = _Null()


def format_timestamp(value: datetime) -> str:
    if value.tzinfo is None:
        value = value.replace(tzinfo=timezone.utc)
    value = value.astimezone(timezone.utc)
    return value.strftime("%Y-%m-%dT%H:%M:%S.") + "%03dZ" % (value.microsecond // 1000)


def _json_default(value: Any) -> Any:
    if value is NULL:
        return None
    if isinstance(value, datetime):
        return format_timestamp(value)
    if isinstance(value, date):
        return value.isoformat()
    if isinstance(value, (set, frozenset, tuple)):
        return list(value)
    raise TypeError("Object of type %s is not JSON serializable" % type(value).__name__)


def _scalar(value: Any) -> str:
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, datetime):
        return format_timestamp(value)
    if isinstance(value, date):
        return value.isoformat()
    return str(value)


def encode_query(params: Mapping[str, Any]) -> List[Tuple[str, str]]:
    """Encode query params: ``expand[]=a``, ``created[gte]=...``, booleans as true/false."""
    out: List[Tuple[str, str]] = []

    def walk(prefix: str, value: Any) -> None:
        if value is None:
            return
        if isinstance(value, Mapping):
            for k, v in value.items():
                walk("%s[%s]" % (prefix, _wire_key(str(k))), v)
        elif isinstance(value, (list, tuple, set, frozenset)):
            for v in value:
                walk(prefix + "[]", v)
        else:
            out.append((prefix, _scalar(value)))

    for key, value in params.items():
        walk(_wire_key(key), value)
    return out


def encode_body(params: Mapping[str, Any]) -> bytes:
    body = {_wire_key(k): v for k, v in params.items() if v is not None}
    return json.dumps(body, default=_json_default, separators=(",", ":")).encode("utf-8")


def split_options(params: Mapping[str, Any]) -> Tuple[Dict[str, Any], Dict[str, Any]]:
    """Split request options from API parameters (without mutating ``params``)."""
    options = {k: v for k, v in params.items() if k in OPTION_KEYS}
    rest = {k: v for k, v in params.items() if k not in OPTION_KEYS}
    return options, rest


def parse_retry_after(value: Optional[str]) -> Optional[float]:
    """Parse ``Retry-After`` (delta-seconds or HTTP-date). Returns None if absent/out of range."""
    if not value:
        return None
    value = value.strip()
    seconds: Optional[float]
    try:
        seconds = float(value)
    except ValueError:
        try:
            when = email.utils.parsedate_to_datetime(value)
        except (TypeError, ValueError, IndexError):
            return None
        if when is None:
            return None
        if when.tzinfo is None:
            when = when.replace(tzinfo=timezone.utc)
        seconds = (when - datetime.now(timezone.utc)).total_seconds()
        seconds = max(seconds, 0.0)
    if seconds != seconds or seconds < 0 or seconds > MAX_RETRY_AFTER:  # NaN / out of range
        return None
    return seconds


class FinalRequest:
    __slots__ = ("method", "url", "headers", "params", "content", "timeout", "max_retries")

    def __init__(
        self,
        method: str,
        url: str,
        headers: Dict[str, str],
        params: List[Tuple[str, str]],
        content: Optional[bytes],
        timeout: float,
        max_retries: int,
    ) -> None:
        self.method = method
        self.url = url
        self.headers = headers
        self.params = params
        self.content = content
        self.timeout = timeout
        self.max_retries = max_retries


class BaseClient:
    """Configuration and request/response logic shared by the sync and async clients."""

    LANG = "python"

    def __init__(
        self,
        api_key: Optional[str] = None,
        *,
        base_url: Optional[str] = None,
        api_version: str = DEFAULT_API_VERSION,
        max_retries: int = DEFAULT_MAX_RETRIES,
        read_timeout: float = DEFAULT_READ_TIMEOUT,
        write_timeout: float = DEFAULT_WRITE_TIMEOUT,
        tenant: Optional[str] = None,
        default_headers: Optional[Mapping[str, str]] = None,
        allow_insecure_http: bool = False,
    ) -> None:
        if api_key is None:
            api_key = os.environ.get("PAYMESH_SECRET_KEY")
        if not api_key:
            raise ValueError(
                "No API key provided. Pass api_key=... or set PAYMESH_SECRET_KEY."
            )
        if max_retries < 0:
            raise ValueError("max_retries must be >= 0")
        self.api_key = api_key
        self.base_url = self._normalise_base_url(base_url or DEFAULT_BASE_URL)
        check_base_url(self.base_url, allow_insecure_http)
        self.api_version = api_version
        self.max_retries = max_retries
        self.read_timeout = read_timeout
        self.write_timeout = write_timeout
        self.tenant = tenant
        self.default_headers: Dict[str, str] = dict(default_headers or {})
        self._random: Callable[[], float] = random.random

    @staticmethod
    def _normalise_base_url(url: str) -> str:
        url = url.rstrip("/")
        if url.endswith("/v1"):
            url = url[: -len("/v1")]
        return url.rstrip("/")

    @property
    def user_agent(self) -> str:
        return "paymesh-%s/%s" % (self.LANG, __version__)

    # ------------------------------------------------------------------ request building

    def _build_request(self, method: str, path: str, params: Mapping[str, Any]) -> FinalRequest:
        method = method.upper()
        options, api_params = split_options(params)

        headers: Dict[str, str] = {
            "Authorization": "Bearer %s" % self.api_key,
            "User-Agent": self.user_agent,
            "PayMesh-Client": "%s/%s" % (self.LANG, __version__),
            "PayMesh-Version": options.get("paymesh_version") or self.api_version,
            "Accept": "application/json",
        }
        tenant = options.get("tenant") or self.tenant
        if tenant:
            headers["PayMesh-Tenant"] = tenant
        if method in MUTATING_METHODS:
            # Generated once per logical call and reused for every retry of that call.
            headers["Idempotency-Key"] = options.get("idempotency_key") or str(uuid.uuid4())

        query: List[Tuple[str, str]] = []
        content: Optional[bytes] = None
        if method in BODY_METHODS:
            content = encode_body(api_params)
            headers["Content-Type"] = "application/json"
        else:
            query = encode_query(api_params)

        headers.update(self.default_headers)
        headers.update(options.get("extra_headers") or {})

        timeout = options.get("timeout")
        if timeout is None:
            timeout = self.write_timeout if method in MUTATING_METHODS else self.read_timeout
        max_retries = options.get("max_retries")
        if max_retries is None:
            max_retries = self.max_retries

        return FinalRequest(
            method=method,
            url=self.base_url + path,
            headers=headers,
            params=query,
            content=content,
            timeout=float(timeout),
            max_retries=int(max_retries),
        )

    # ------------------------------------------------------------------ retry policy

    @staticmethod
    def _error_envelope(response: httpx.Response) -> Tuple[Optional[Any], Dict[str, Any]]:
        try:
            body = response.json()
        except (ValueError, UnicodeDecodeError):
            return None, {}
        env = body.get("error") if isinstance(body, dict) else None
        return body, env if isinstance(env, dict) else {}

    def _should_retry_response(self, response: httpx.Response) -> bool:
        status = response.status_code
        if status == 429 or status >= 500:
            return True
        if status == 409:
            _, env = self._error_envelope(response)
            return env.get("code") == "idempotency_request_in_progress"
        return False

    def _retry_delay(self, retry_index: int, response: Optional[httpx.Response]) -> float:
        if response is not None:
            retry_after = parse_retry_after(response.headers.get("Retry-After"))
            if retry_after is not None:
                return retry_after
        ceiling = min(BACKOFF_CAP, BACKOFF_BASE * (2.0 ** retry_index))
        return self._random() * ceiling  # full jitter

    # ------------------------------------------------------------------ responses

    def _process_response(self, response: httpx.Response, cast: Optional[Type[PayMeshObject]]) -> Any:
        if 200 <= response.status_code < 300:
            if not response.content:
                data: Any = {}
            else:
                try:
                    data = response.json()
                except (ValueError, UnicodeDecodeError) as exc:
                    raise errors.APIError(
                        "Invalid JSON in API response",
                        http_status=response.status_code,
                        http_body=response.text,
                        request_id=response.headers.get("PayMesh-Request-Id"),
                        headers=response.headers,
                    ) from exc
            if cast is None:
                return data
            return construct_object(data, cast)
        raise self._make_api_error(response)

    def _make_api_error(self, response: httpx.Response) -> errors.PayMeshError:
        status = response.status_code
        body, env = self._error_envelope(response)
        type_ = env.get("type") if isinstance(env.get("type"), str) else None
        code = env.get("code") if isinstance(env.get("code"), str) else None
        message = env.get("message") if isinstance(env.get("message"), str) else None
        if not message:
            message = "PayMesh API returned HTTP %d" % status
        request_id = env.get("request_id") or response.headers.get("PayMesh-Request-Id")
        retryable = env.get("retryable")
        if not isinstance(retryable, bool):
            retryable = (
                status == 429
                or status >= 500
                or (status == 409 and code == "idempotency_request_in_progress")
            )
        cls = errors.error_class_for(status, type_, code)
        try:
            text = response.text
        except Exception:  # pragma: no cover - undecodable body
            text = None
        return cls(
            message,
            type=type_,
            code=code,
            param=env.get("param"),
            request_id=request_id,
            retryable=retryable,
            http_status=status,
            doc_url=env.get("doc_url"),
            provider=env.get("provider"),
            details=env.get("details"),
            http_body=text,
            json_body=body,
            headers=response.headers,
        )

    @staticmethod
    def _connection_error(exc: Exception, request: FinalRequest) -> errors.ConnectionError:
        if isinstance(exc, httpx.TimeoutException):
            message = "Request to PayMesh timed out after %.1fs (%s %s)" % (
                request.timeout,
                request.method,
                request.url,
            )
            code = "timeout"
        else:
            message = "Could not connect to PayMesh (%s %s): %s" % (
                request.method,
                request.url,
                exc,
            )
            code = "connection_error"
        return errors.ConnectionError(message, code=code, retryable=True)

