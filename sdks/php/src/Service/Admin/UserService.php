<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Dashboard users of the current tenant. */
final class UserService extends AbstractService
{
    /** POST /v1/admin/users */
    public function create(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/users', $params, $opts);
    }

    /** GET /v1/admin/users */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/users', $params, $opts);
    }

    /** PATCH /v1/admin/users/{id} */
    public function update(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/admin/users/%s', $id), $params, $opts);
    }

    /** DELETE /v1/admin/users/{id} */
    public function delete(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('DELETE', self::path('/v1/admin/users/%s', $id), null, $opts);
    }
}
