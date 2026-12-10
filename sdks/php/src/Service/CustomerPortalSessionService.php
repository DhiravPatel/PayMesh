<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\PayMeshObject;

/**
 * Customer portal sessions (scope customers:write): a link for a "Manage billing" button.
 * Send the customer to `url`, which only the create response carries (only a hash of its
 * secret is stored). Params: customer (cus_…, required), return_url, expires_in (300–86400 s,
 * default 3600).
 */
final class CustomerPortalSessionService extends AbstractService
{
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/customer_portal/sessions', $params, $opts);
    }

    /** The link stops working at once. */
    public function expire(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/customer_portal/sessions/%s/expire', $id), [], $opts);
    }
}
