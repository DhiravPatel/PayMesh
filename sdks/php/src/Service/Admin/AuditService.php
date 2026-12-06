<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Append-only audit log. */
final class AuditService extends AbstractService
{
    /** GET /v1/admin/audit_events */
    public function listEvents(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/audit_events', $params, $opts);
    }

    /** POST /v1/admin/audit/verify */
    public function verify(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/audit/verify', $params, $opts);
    }
}
