<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/**
 * Coupons: discounts on subscriptions. Give percent_off (basis points: 1000 is 10%), or amount_off with currency.
 * The terms never change.
 */
final class CouponService extends AbstractService
{
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/coupons', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/coupons/%s', $id), null, $opts);
    }

    /** Only name, active and metadata; ['active' => false] stops new redemptions. */
    public function update(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/coupons/%s', $id), $params, $opts);
    }

    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/coupons', $params, $opts);
    }
}
