<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** API request logs. */
final class RequestLogService extends AbstractService
{
    /** GET /v1/admin/request_logs */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/request_logs', $params, $opts);
    }
}
