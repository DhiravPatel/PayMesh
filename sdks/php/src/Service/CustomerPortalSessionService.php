<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/**
 * Customer portal sessions (scope customers:write): a link for a "Manage billing" button.
 * Send the customer to `url`, which only the create response carries (only a hash of its
 * secret is stored). Params: customer (cus_…, required), return_url, expires_in (300–86400 s,
 * default 3600), allow_details_update (let the customer change their name, e-mail, phone, tax
 * number and billing address on the page; off by default).
 */
final class CustomerPortalSessionService extends AbstractService
{
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/customer_portal/sessions', $params, $opts);
    }

    /**
     * A customer's portal links, newest first, without their secrets (scope customers:read).
     * Params: customer (cus_…, required), status ('open' for links that still work), limit,
     * starting_after.
     */
    public function list(array $params, array $opts = []): Collection
    {
        return $this->requestCollection('/v1/customer_portal/sessions', $params, $opts);
    }

    /** The link stops working at once. */
    public function expire(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/customer_portal/sessions/%s/expire', $id), [], $opts);
    }
}
