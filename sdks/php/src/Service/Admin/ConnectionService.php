<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Provider connections (04 §4.11.1). Responses never include credential values. */
final class ConnectionService extends AbstractService
{
    /** POST /v1/admin/connections */
    public function create(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/connections', $params, $opts);
    }

    /** GET /v1/admin/connections */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/connections', $params, $opts);
    }

    /** GET /v1/admin/connections/{id} */
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/admin/connections/%s', $id), null, $opts);
    }

    /** PATCH /v1/admin/connections/{id} */
    public function update(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/admin/connections/%s', $id), $params, $opts);
    }

    /** POST /v1/admin/connections/{id}/validate */
    public function validate(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/connections/%s/validate', $id), [], $opts);
    }

    /** POST /v1/admin/connections/{id}/rotate_credentials */
    public function rotateCredentials(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/connections/%s/rotate_credentials', $id), $params, $opts);
    }

    /** POST /v1/admin/connections/{id}/disable */
    public function disable(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/connections/%s/disable', $id), [], $opts);
    }

    /** POST /v1/admin/connections/{id}/enable (a live connection must have passed its connection check) */
    public function enable(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/connections/%s/enable', $id), [], $opts);
    }

    /**
     * POST /v1/admin/connections/{id}/enable for a live connection whose connection check has not
     * passed. $reason (10 to 500 characters) says why customers may use it now; it is audited.
     */
    public function enableSkippingCheck(string $id, string $reason, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/connections/%s/enable', $id),
            ['skip_check' => true, 'skip_check_reason' => $reason], $opts);
    }

    /** GET /v1/admin/connections/{id}/health */
    public function health(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/admin/connections/%s/health', $id), null, $opts);
    }

    /** GET /v1/admin/connections/{id}/verification: what the connection has proved with real traffic */
    public function verification(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/admin/connections/%s/verification', $id), null, $opts);
    }

    /** POST /v1/admin/connections/{id}/test_payment: ['amount' => 10000, 'currency' => 'INR']. Open the returned url and pay; live mode takes real money. */
    public function testPayment(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/connections/%s/test_payment', $id), $params, $opts);
    }

    /** GET /v1/admin/connections/{id}/capabilities */
    public function capabilities(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/admin/connections/%s/capabilities', $id), null, $opts);
    }

    /** POST /v1/admin/connections/{id}/health/override — ['method' => 'upi', 'state' => 'forced_open'|'forced_closed'|'auto'] */
    public function overrideHealth(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/connections/%s/health/override', $id), $params, $opts);
    }
}
