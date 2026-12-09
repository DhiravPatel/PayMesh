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
     * Where the dispute's answer.defense_reasons is true (Adyen), also send 'defense_reason' (a code from
     * listDefenseReasons(); '' removes the saved one) and 'document_types' => ['file_…' => '<document type>'].
     * With 'submit' => true it is sent to the provider, which is final.
     */
    public function submitEvidence(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/disputes/%s/evidence', $id), $params, $opts);
    }

    /**
     * GET /v1/disputes/{id}/defense_reasons: the provider's defence reasons, where the dispute's
     * answer.defense_reasons is true (Adyen). Each has a 'code', 'satisfied' and 'documents'
     * (['code', 'requirement' => required|one_or_more|optional|alternative, 'available']).
     * Other providers answer capability_not_supported.
     */
    public function listDefenseReasons(string $id, array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/disputes/%s/defense_reasons', $id), null, $opts);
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
