"""Base classes for API resources (sync and async)."""

from __future__ import annotations

from typing import TYPE_CHECKING, Any, Mapping, Type, TypeVar

from ._models import PayMeshObject
from ._pagination import AsyncPage, Page

if TYPE_CHECKING:
    from ._client import AsyncClient, Client

M = TypeVar("M", bound=PayMeshObject)


class SyncResource:
    def __init__(self, client: "Client") -> None:
        self._client = client

    def _request(self, method: str, path: str, params: Mapping[str, Any], cast: Type[M]) -> M:
        return self._client._request(method, path, params, cast)  # type: ignore[no-any-return]

    def _list(
        self, path: str, params: Mapping[str, Any], item: Type[M], method: str = "GET"
    ) -> Page[M]:
        return self._client._list(path, params, item, method)


class AsyncResource:
    def __init__(self, client: "AsyncClient") -> None:
        self._client = client

    async def _request(self, method: str, path: str, params: Mapping[str, Any], cast: Type[M]) -> M:
        return await self._client._request(method, path, params, cast)  # type: ignore[no-any-return]

    async def _list(
        self, path: str, params: Mapping[str, Any], item: Type[M], method: str = "GET"
    ) -> AsyncPage[M]:
        return await self._client._list(path, params, item, method)
