<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Sandbox clock (test environment only). */
final class SandboxService extends AbstractService
{
    /** GET /v1/admin/sandbox/clock */
    public function retrieveClock(array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/sandbox/clock', null, $opts);
    }

    /** POST /v1/admin/sandbox/clock/advance — ['duration' => '10m'] */
    public function advanceClock(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/sandbox/clock/advance', $params, $opts);
    }
}
