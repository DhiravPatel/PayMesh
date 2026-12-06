<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Disputes (04 §4.9). */
final class DisputeService extends AbstractService
{
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/disputes/%s', $id), null, $opts);
    }

    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/disputes', $params, $opts);
    }

    /** Evidence references uploaded files: e.g. ['file_ids' => ['file_…'], 'note' => …]. */
    public function submitEvidence(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/disputes/%s/evidence', $id), $params, $opts);
    }

    public function accept(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/disputes/%s/accept', $id), [], $opts);
    }
}
