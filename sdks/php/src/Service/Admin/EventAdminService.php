<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Event redelivery. */
final class EventAdminService extends AbstractService
{
    /** POST /v1/admin/events/{id}/redeliver — ['endpoint_id' => 'we_…'] */
    public function redeliver(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/events/%s/redeliver', $id), $params, $opts);
    }
}
