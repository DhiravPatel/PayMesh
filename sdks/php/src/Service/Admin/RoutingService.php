<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Routing simulation and decisions. */
final class RoutingService extends AbstractService
{
    /** POST /v1/admin/routing/simulate */
    public function simulate(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/routing/simulate', $params, $opts);
    }

    /** GET /v1/admin/routing/decisions — e.g. ['payment_id' => 'pay_…'] */
    public function listDecisions(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/routing/decisions', $params, $opts);
    }

    /** GET /v1/admin/routing/decisions/{id} */
    public function retrieveDecision(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/admin/routing/decisions/%s', $id), null, $opts);
    }

    /** POST /v1/admin/routing/decisions/{id}/replay */
    public function replayDecision(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/routing/decisions/%s/replay', $id), [], $opts);
    }
}
