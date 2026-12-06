<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Installed adapters and their manifests (GET /v1/admin/adapters). */
final class AdapterService extends AbstractService
{
    /** GET /v1/admin/adapters */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/adapters', $params, $opts);
    }
}
