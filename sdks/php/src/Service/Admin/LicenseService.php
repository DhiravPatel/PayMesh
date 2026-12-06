<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Enterprise licence information. */
final class LicenseService extends AbstractService
{
    /** GET /v1/admin/license */
    public function retrieve(array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/license', null, $opts);
    }
}
