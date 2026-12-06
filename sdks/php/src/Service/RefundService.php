<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Refunds (04 §4.5). */
final class RefundService extends AbstractService
{
    /** ['payment_id' => …, 'amount' => …, 'reason' => …, 'speed' => 'normal'|'instant', …] */
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/refunds', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/refunds/%s', $id), null, $opts);
    }

    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/refunds', $params, $opts);
    }

    public function sync(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/refunds/%s/sync', $id), [], $opts);
    }

    public function cancel(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/refunds/%s/cancel', $id), [], $opts);
    }
}
