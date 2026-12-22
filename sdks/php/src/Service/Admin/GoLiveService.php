<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** What the live environment and the server still need before real payments. */
final class GoLiveService extends AbstractService
{
    /** GET /v1/admin/go_live: needs a live secret key, since the report always reads live mode. */
    public function retrieve(array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/go_live', null, $opts);
    }
}
