"""Cursor pagination (04 §4.1.4)."""

from __future__ import annotations

from typing import (
    Any,
    AsyncIterator,
    Awaitable,
    Callable,
    Generic,
    Iterator,
    List,
    Mapping,
    Optional,
    Type,
    TypeVar,
)

from ._models import PayMeshObject, construct_object

T = TypeVar("T", bound=PayMeshObject)

__all__ = ["Page", "AsyncPage"]


class _BasePage(Generic[T]):
    object: str
    data: List[T]
    has_more: bool
    next_cursor: Optional[str]

    def __init__(self, raw: Mapping[str, Any], item_cls: Optional[Type[T]]) -> None:
        self.raw = dict(raw)
        self.object = str(raw.get("object", "list"))
        self.data = [construct_object(item, item_cls) for item in (raw.get("data") or [])]
        self.has_more = bool(raw.get("has_more", False))
        cursor = raw.get("next_cursor")
        self.next_cursor = cursor if isinstance(cursor, str) and cursor else None

    def _cursor(self) -> Optional[str]:
        """Cursor for the next page: ``next_cursor``, else the last item's id."""
        if not self.has_more:
            return None
        if self.next_cursor:
            return self.next_cursor
        if self.data:
            last = self.data[-1]
            ident = last.get("id") if isinstance(last, dict) else None
            if isinstance(ident, str) and ident:
                return ident
        return None

    def __iter__(self) -> Iterator[T]:
        """Iterate over the items of *this* page only. Use ``auto_paging_iter()`` for all pages."""
        return iter(self.data)

    def __len__(self) -> int:
        return len(self.data)

    def __getitem__(self, index: int) -> T:
        return self.data[index]

    def __repr__(self) -> str:
        return "<%s items=%d has_more=%s next_cursor=%r>" % (
            type(self).__name__,
            len(self.data),
            self.has_more,
            self.next_cursor,
        )


class Page(_BasePage[T]):
    """One page of a list response; ``auto_paging_iter()`` walks every following page."""

    def __init__(
        self,
        raw: Mapping[str, Any],
        item_cls: Optional[Type[T]],
        fetch_page: Callable[[str], "Page[T]"],
    ) -> None:
        super().__init__(raw, item_cls)
        self._fetch_page = fetch_page

    def has_next_page(self) -> bool:
        return self._cursor() is not None

    def next_page(self) -> Optional["Page[T]"]:
        cursor = self._cursor()
        if cursor is None:
            return None
        return self._fetch_page(cursor)

    def auto_paging_iter(self) -> Iterator[T]:
        page: Optional[Page[T]] = self
        while page is not None:
            for item in page.data:
                yield item
            page = page.next_page()


class AsyncPage(_BasePage[T]):
    """Async variant: ``async for item in page.auto_paging_iter(): ...``."""

    def __init__(
        self,
        raw: Mapping[str, Any],
        item_cls: Optional[Type[T]],
        fetch_page: Callable[[str], Awaitable["AsyncPage[T]"]],
    ) -> None:
        super().__init__(raw, item_cls)
        self._fetch_page = fetch_page

    def has_next_page(self) -> bool:
        return self._cursor() is not None

    async def next_page(self) -> Optional["AsyncPage[T]"]:
        cursor = self._cursor()
        if cursor is None:
            return None
        return await self._fetch_page(cursor)

    async def auto_paging_iter(self) -> AsyncIterator[T]:
        page: Optional[AsyncPage[T]] = self
        while page is not None:
            for item in page.data:
                yield item
            page = await page.next_page()

