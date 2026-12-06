<?php

declare(strict_types=1);

namespace PayMesh;

/** Metadata of the HTTP response an object was built from. */
final class ApiResponse
{
    /**
     * @param array<string, list<string>> $headers
     */
    public function __construct(
        public readonly int $statusCode,
        public readonly array $headers,
        public readonly string $body,
    ) {
    }

    public function header(string $name): ?string
    {
        foreach ($this->headers as $k => $values) {
            if (strcasecmp((string) $k, $name) === 0) {
                return $values[0] ?? null;
            }
        }

        return null;
    }

    public function requestId(): ?string
    {
        return $this->header('PayMesh-Request-Id');
    }

    /** True when the response was replayed from the idempotency store. */
    public function idempotentReplayed(): bool
    {
        return strtolower((string) $this->header('PayMesh-Idempotent-Replayed')) === 'true';
    }
}
