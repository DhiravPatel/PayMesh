<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Current tenant and platform sub-tenants. */
final class TenantService extends AbstractService
{
    /** GET /v1/admin/tenant */
    public function retrieveCurrent(array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/tenant', null, $opts);
    }

    /** PATCH /v1/admin/tenant */
    public function updateCurrent(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', '/v1/admin/tenant', $params, $opts);
    }

    /** POST /v1/admin/tenants */
    public function create(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/tenants', $params, $opts);
    }

    /** GET /v1/admin/tenants */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/tenants', $params, $opts);
    }
}
