<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Customers billed for a plan on a schedule. */
final class SubscriptionService extends AbstractService
{
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/subscriptions', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/subscriptions/%s', $id), null, $opts);
    }

    public function update(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/subscriptions/%s', $id), $params, $opts);
    }

    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/subscriptions', $params, $opts);
    }

    public function pause(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/pause', $id), [], $opts);
    }

    public function resume(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/resume', $id), [], $opts);
    }

    /** Bills the next period or retry now (test mode). */
    public function billNow(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/bill_now', $id), [], $opts);
    }

    /** ['at_period_end' => true] cancels on the next billing date instead of now. */
    public function cancel(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/cancel', $id), $params, $opts);
    }

    public function listCharges(string $id, array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/subscriptions/%s/charges', $id), $params, $opts);
    }

    /** Debits an unpaid charge again. */
    public function retryCharge(string $id, string $chargeId, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/charges/%s/retry', $id, $chargeId), [], $opts);
    }

    /** Gives up an unpaid charge, or records that it was paid another way. */
    public function voidCharge(string $id, string $chargeId, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/charges/%s/void', $id, $chargeId), [], $opts);
    }
}
