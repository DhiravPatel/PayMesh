<?php

declare(strict_types=1);

namespace PayMesh;

/**
 * Read-only view over a decoded API object. Fields are available as properties
 * ($payment->status), array offsets ($payment['status']) and via toArray().
 * Nested objects are wrapped as well; unknown fields are kept as-is (spec 04 §4.1:
 * clients must ignore unknown fields and tolerate unknown enum values).
 *
 * @implements \ArrayAccess<string, mixed>
 * @implements \IteratorAggregate<string, mixed>
 */
class PayMeshObject implements \ArrayAccess, \IteratorAggregate, \Countable, \JsonSerializable
{
    /** @var array<string, mixed> */
    protected array $values;

    /** @param array<string, mixed> $values */
    public function __construct(array $values = [], protected ?ApiResponse $lastResponse = null)
    {
        $this->values = $values;
    }

    /** @param array<string, mixed> $values */
    public static function constructFrom(array $values, ?ApiResponse $response = null): static
    {
        return new static($values, $response);
    }

    public function __get(string $name): mixed
    {
        return self::wrap($this->values[$name] ?? null);
    }

    public function __isset(string $name): bool
    {
        return isset($this->values[$name]);
    }

    public function __set(string $name, mixed $value): void
    {
        throw new \LogicException('PayMesh objects are read-only; pass changes to the API instead');
    }

    public function offsetExists(mixed $offset): bool
    {
        return isset($this->values[$offset]);
    }

    public function offsetGet(mixed $offset): mixed
    {
        return self::wrap($this->values[$offset] ?? null);
    }

    public function offsetSet(mixed $offset, mixed $value): void
    {
        throw new \LogicException('PayMesh objects are read-only');
    }

    public function offsetUnset(mixed $offset): void
    {
        throw new \LogicException('PayMesh objects are read-only');
    }

    public function getIterator(): \Iterator
    {
        foreach ($this->values as $k => $v) {
            yield $k => self::wrap($v);
        }
    }

    public function count(): int
    {
        return count($this->values);
    }

    /** @return array<string, mixed> */
    public function toArray(): array
    {
        return $this->values;
    }

    public function jsonSerialize(): mixed
    {
        return $this->values === [] ? new \stdClass() : $this->values;
    }

    /** HTTP response metadata (request ID, idempotent replay flag); null for nested objects. */
    public function getLastResponse(): ?ApiResponse
    {
        return $this->lastResponse;
    }

    private static function wrap(mixed $v): mixed
    {
        if (!is_array($v)) {
            return $v;
        }
        if ($v === [] || array_is_list($v)) {
            return array_map([self::class, 'wrap'], $v);
        }

        return new PayMeshObject($v);
    }
}
