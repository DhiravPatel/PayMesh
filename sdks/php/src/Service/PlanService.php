<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/**
 * Plans of subscriptions. The price of a plan never changes. frequency: daily, weekly, monthly,
 * quarterly, half_yearly or yearly; a daily plan paid by UPI uses an as_presented mandate.
 */
final class PlanService extends AbstractService
{
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/plans', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/plans/%s', $id), null, $opts);
    }

    public function update(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/plans/%s', $id), $params, $opts);
    }

    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/plans', $params, $opts);
    }
}
