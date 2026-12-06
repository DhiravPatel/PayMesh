"""Official Python SDK for the PayMesh payment orchestration API.

>>> import paymesh
>>> client = paymesh.Client(api_key="sk_test_...", base_url="http://localhost:8080")
>>> payment = client.payments.create(
...     amount=250000, currency="INR", order_id="order_12345",
...     payment_method={"type": "upi", "upi": {"flow": "intent"}},
...     return_url="https://merchant.example/payment-result",
... )
"""

from __future__ import annotations

from ._base_client import DEFAULT_API_VERSION, DEFAULT_BASE_URL
from ._client import AsyncClient, Client
from ._errors import (
    APIError,
    AuthenticationError,
    ConnectionError,
    IdempotencyError,
    InvalidRequestError,
    PayMeshError,
    PaymentError,
    PermissionError,
    RateLimitError,
    SignatureVerificationError,
)
from ._models import *  # noqa: F401,F403
from ._models import __all__ as _models_all
from ._pagination import AsyncPage, Page
from ._params import *  # noqa: F401,F403
from ._params import __all__ as _params_all
from ._version import __version__
from ._webhook import Webhook

API_VERSION = DEFAULT_API_VERSION

__all__ = [
    "__version__",
    "API_VERSION",
    "DEFAULT_BASE_URL",
    "Client",
    "AsyncClient",
    "Webhook",
    "Page",
    "AsyncPage",
    "PayMeshError",
    "InvalidRequestError",
    "AuthenticationError",
    "PermissionError",
    "RateLimitError",
    "IdempotencyError",
    "PaymentError",
    "APIError",
    "ConnectionError",
    "SignatureVerificationError",
    *_models_all,
    *_params_all,
]
