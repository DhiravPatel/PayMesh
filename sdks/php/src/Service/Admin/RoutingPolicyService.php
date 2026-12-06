<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Routing policies (04 §4.11.2). */
final class RoutingPolicyService extends AbstractService
{
    /** POST /v1/admin/routing_policies */
    public function create(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/routing_policies', $params, $opts);
    }

    /** GET /v1/admin/routing_policies */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/routing_policies', $params, $opts);
    }

    /** GET /v1/admin/routing_policies/{id} */
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/admin/routing_policies/%s', $id), null, $opts);
    }

    /** PUT /v1/admin/routing_policies/{id} */
    public function update(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('PUT', self::path('/v1/admin/routing_policies/%s', $id), $params, $opts);
    }

    /** POST /v1/admin/routing_policies/{id}/validate */
    public function validate(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/routing_policies/%s/validate', $id), [], $opts);
    }

    /** POST /v1/admin/routing_policies/{id}/activate */
    public function activate(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/routing_policies/%s/activate', $id), [], $opts);
    }

    /** POST /v1/admin/routing_policies/{id}/rollback — ['version' => 3] */
    public function rollback(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/routing_policies/%s/rollback', $id), $params, $opts);
    }

    /** GET /v1/admin/routing_policies/{id}/versions */
    public function listVersions(string $id, array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/admin/routing_policies/%s/versions', $id), $params, $opts);
    }
}
