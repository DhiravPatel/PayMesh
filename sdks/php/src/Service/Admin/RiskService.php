<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Risk rules and blocklists (04 §4.11.3). */
final class RiskService extends AbstractService
{
    /** GET /v1/admin/risk_rules */
    public function retrieveRules(array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/risk_rules', null, $opts);
    }

    /** PUT /v1/admin/risk_rules */
    public function updateRules(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('PUT', '/v1/admin/risk_rules', $params, $opts);
    }

    /** POST /v1/admin/risk/simulate */
    public function simulate(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/risk/simulate', $params, $opts);
    }

    /** GET /v1/admin/blocklists/{id}/entries */
    public function listBlocklistEntries(string $id, array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/admin/blocklists/%s/entries', $id), $params, $opts);
    }

    /** POST /v1/admin/blocklists/{id}/entries */
    public function createBlocklistEntry(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/blocklists/%s/entries', $id), $params, $opts);
    }

    /** DELETE /v1/admin/blocklists/{id}/entries/{id} */
    public function deleteBlocklistEntry(string $id, string $entryId, array $opts = []): PayMeshObject
    {
        return $this->request('DELETE', self::path('/v1/admin/blocklists/%s/entries/%s', $id, $entryId), null, $opts);
    }
}
