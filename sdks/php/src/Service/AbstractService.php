<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\HttpClient\ApiRequestor;
use PayMesh\PayMeshObject;

/**
 * Base for resource services. Every method takes an optional `$opts` array:
 *  - idempotency_key: string  (default: a UUID v4 generated per call and reused on retries)
 *  - api_version:     string  (PayMesh-Version override)
 *  - tenant:          string  (PayMesh-Tenant: platform act-as, needs platform:act_as)
 *  - timeout:         float   (seconds per attempt; default 10 for reads, 30 for writes)
 *  - expand:          list<string> (adds expand[]=…)
 *  - headers:         array<string,string>
 *  - max_retries:     int
 */
abstract class AbstractService
{
    public function __construct(protected ApiRequestor $requestor)
    {
    }

    /**
     * @param array<string, mixed>|null $params
     * @param array<string, mixed> $opts
     */
    protected function request(string $method, string $path, ?array $params = null, array $opts = []): PayMeshObject
    {
        [$body, $response] = $this->requestor->request($method, $path, $params, $opts);

        return PayMeshObject::constructFrom($body, $response);
    }

    /**
     * @param array<string, mixed>|null $params
     * @param array<string, mixed> $opts
     */
    protected function requestCollection(string $path, ?array $params = null, array $opts = []): Collection
    {
        $params ??= [];
        [$body, $response] = $this->requestor->request('GET', $path, $params, $opts);
        $pageOpts = $opts;
        unset($pageOpts['idempotency_key']);

        return Collection::constructFrom($body, $response)->withPager(
            fn (array $next): Collection => $this->requestCollection($path, $next, $pageOpts),
            $params,
        );
    }

    /**
     * Builds a path, URL-encoding each ID ("/" too): path('/v1/payments/%s/capture', $id).
     * An empty, "." or ".." ID is refused: it would point the request at another route.
     */
    protected static function path(string $format, string ...$ids): string
    {
        foreach ($ids as $id) {
            if ($id === '' || $id === '.' || $id === '..') {
                throw new \InvalidArgumentException(sprintf('Invalid PayMesh ID in the path: "%s"', $id));
            }
        }

        return vsprintf($format, array_map('rawurlencode', $ids));
    }
}
