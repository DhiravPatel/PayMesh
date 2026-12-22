<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** API keys. The secret is returned only on create/roll. */
final class ApiKeyService extends AbstractService
{
    /** POST /v1/admin/api_keys */
    public function create(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/api_keys', $params, $opts);
    }

    /** GET /v1/admin/api_keys */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/api_keys', $params, $opts);
    }

    /**
     * PATCH /v1/admin/api_keys/{id} — name, daily_refund_limit (null removes it), ip_allowlist ([] removes it).
     * Absent keys are kept; scopes and kind never change.
     */
    public function update(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/admin/api_keys/%s', $id), $params, $opts);
    }

    /** POST /v1/admin/api_keys/{id}/roll — e.g. ['expires_in_hours' => 24] for the old key */
    public function roll(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/api_keys/%s/roll', $id), $params, $opts);
    }

    /** DELETE /v1/admin/api_keys/{id} */
    public function delete(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('DELETE', self::path('/v1/admin/api_keys/%s', $id), null, $opts);
    }
}
