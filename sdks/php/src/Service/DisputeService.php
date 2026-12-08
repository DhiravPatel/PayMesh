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

    /**
     * Saves evidence: e.g. ['explanation' => '…', 'file_ids' => ['file_…'], 'file_types' => ['file_…' => 'receipt']].
     * With 'submit' => true it is sent to the provider, which is final.
     */
    public function submitEvidence(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/disputes/%s/evidence', $id), $params, $opts);
    }

    /** Concedes the dispute at the provider. This cannot be undone. */
    public function accept(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/disputes/%s/accept', $id), [], $opts);
    }

    /** Records a dispute that was accepted in the provider's dashboard. Nothing is sent. */
    public function recordAccepted(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/disputes/%s/accept', $id), ['handled_externally' => true], $opts);
    }
}
