<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Recurring mandates (04 §4.8). */
final class MandateService extends AbstractService
{
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/mandates', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/mandates/%s', $id), null, $opts);
    }

    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/mandates', $params, $opts);
    }

    /** ['amount' => …, 'debit_at' => …, 'order_id' => …, 'transfers' => …] — creates a mandate payment; transfers split it. */
    public function createExecution(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/mandates/%s/executions', $id), $params, $opts);
    }

    public function pause(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/mandates/%s/pause', $id), [], $opts);
    }

    public function resume(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/mandates/%s/resume', $id), [], $opts);
    }

    public function revoke(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/mandates/%s/revoke', $id), [], $opts);
    }
}
