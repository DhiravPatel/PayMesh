<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Analytics (04 §4.11.6). */
final class AnalyticsService extends AbstractService
{
    /** GET /v1/admin/analytics/overview */
    public function overview(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/analytics/overview', $params, $opts);
    }

    /** GET /v1/admin/analytics/summary — e.g. ['from' => …, 'to' => …, 'group_by' => 'connection,method'] */
    public function summary(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/analytics/summary', $params, $opts);
    }

    /** GET /v1/admin/analytics/timeseries */
    public function timeseries(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/analytics/timeseries', $params, $opts);
    }
}
