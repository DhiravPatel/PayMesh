<?php

declare(strict_types=1);

namespace PayMesh;

/**
 * One page of a cursor-paginated list: {object:"list", data, has_more, next_cursor}.
 * Use autoPagingIterator() to walk every item across pages.
 */
final class Collection extends PayMeshObject
{
    /** @var (\Closure(array<string, mixed>): Collection)|null */
    private ?\Closure $fetchPage = null;

    /** @var array<string, mixed> */
    private array $params = [];

    /**
     * @internal
     * @param \Closure(array<string, mixed>): Collection $fetchPage
     * @param array<string, mixed> $params
     */
    public function withPager(\Closure $fetchPage, array $params): self
    {
        $this->fetchPage = $fetchPage;
        $this->params = $params;

        return $this;
    }

    /** @return list<PayMeshObject> */
    public function getData(): array
    {
        return array_map(
            static fn ($item) => is_array($item) ? new PayMeshObject($item) : $item,
            $this->values['data'] ?? [],
        );
    }

    public function hasMore(): bool
    {
        return (bool) ($this->values['has_more'] ?? false);
    }

    public function getNextCursor(): ?string
    {
        $c = $this->values['next_cursor'] ?? null;
        if (is_string($c) && $c !== '') {
            return $c;
        }
        $data = $this->values['data'] ?? [];
        $last = $data === [] ? null : $data[count($data) - 1];

        return is_array($last) && isset($last['id']) ? (string) $last['id'] : null;
    }

    public function getIterator(): \Iterator
    {
        yield from $this->getData();
    }

    public function count(): int
    {
        return count($this->values['data'] ?? []);
    }

    /**
     * Iterates every item, fetching subsequent pages with starting_after=<next_cursor>.
     *
     * @return \Generator<int, PayMeshObject>
     */
    public function autoPagingIterator(): \Generator
    {
        $page = $this;
        while (true) {
            foreach ($page->getData() as $item) {
                yield $item;
            }
            $cursor = $page->getNextCursor();
            if (!$page->hasMore() || $cursor === null || $page->fetchPage === null) {
                return;
            }
            $params = $page->params;
            $params['starting_after'] = $cursor;
            $page = ($page->fetchPage)($params);
        }
    }
}
