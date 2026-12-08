<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\Service\AbstractService;

/** Alerts: things that need attention. */
final class AlertService extends AbstractService
{
    /** GET /v1/admin/alerts — ['status' => 'open'] */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/alerts', $params, $opts);
    }
}
